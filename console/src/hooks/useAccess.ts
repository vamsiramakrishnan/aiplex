import type { PlatformPosture } from '../api/client'
import { useOptionalAuth } from './useAuth'

/** What the caller may do, from the server-verified `GET /api/v1/iam/whoami` (read once at sign-in). */
export interface Access {
  roles: string[]
  scopes: string[]
  adjustmentBudgetIds: string[]
  isAdmin: boolean
  /** admin or deployer: may read configuration. */
  isOperator: boolean
  /** finops_viewer: may read masked tenant usage, discounts and FinOps exports. */
  isFinOpsViewer: boolean
  /** admin, deployer, or finops_viewer: may inspect tenant-wide usage summaries. */
  canReadTenantUsage: boolean
  /** True when the verified identity may administer deployment-wide state (home tenant or platform-scoped). */
  isDeploymentScoped: boolean
  /** Verified active tenant ID from identity claim or deployment default. */
  tenantId?: string
  homeTenant?: string
  tenancyMode: 'single' | 'multi' | 'unknown'
  platform?: PlatformPosture
  /** Why an action is unavailable, for a disabled control's title. Undefined when allowed. */
  reason: (need: 'admin' | 'operator') => string | undefined
}

// Matches scopeAllowed in internal/api/connected.go.
export function scopeAllowed(scopes: readonly string[], required: string) {
  return scopes.some(s => s === required || (typeof s === 'string' && s.endsWith(':*') && required.startsWith(s.slice(0, -1))))
}

// RequireRunsScope("read") applies to every role.
// A more specific cross-tenant grant does not grant read access on its own.
export function canReadRuns(scopes: readonly string[]) {
  return scopeAllowed(scopes, 'aiplex:runs:read')
}

export const ADMIN_REASON = 'You need the admin role for this.'
export const OPERATOR_REASON = 'You need the admin or deployer role for this.'
export const DEPLOYMENT_ADMIN_REASON = 'This screen manages deployment-wide state and is limited to platform administrators.'

export function accessFrom(
  roles: readonly string[] = [],
  scopes: readonly string[] = [],
  meta?: { delegated?: boolean; tenantId?: string; homeTenant?: string; deploymentScoped?: boolean; tenancyMode?: string; platform?: PlatformPosture },
): Access {
  const isAdmin = roles.includes('admin')
  const isOperator = isAdmin || roles.includes('deployer')
  const isFinOpsViewer = roles.includes('finops_viewer')
  const canReadTenantUsage = isOperator || isFinOpsViewer
  const isDeploymentScoped = meta?.deploymentScoped ?? true
  // Navigation hints only. The server checks the binding behind each named
  // grant when reading the budget and again on every adjustment operation.
  const candidates = new Set<string>()
  if (!meta?.delegated && meta?.tenantId && roles.includes('budget_adjuster')) {
    for (const scope of scopes) {
      const match = typeof scope === 'string' && /^aiplex:budget:adjust:([a-z0-9][a-z0-9._-]{0,62}):([A-Za-z0-9][A-Za-z0-9._-]{0,63})$/.exec(scope)
      if (match && match[1] === meta.tenantId) candidates.add(match[2])
    }
  }
  return {
    adjustmentBudgetIds: [...candidates].sort(),
    roles: [...roles],
    scopes: [...scopes],
    isAdmin,
    isOperator,
    isFinOpsViewer,
    canReadTenantUsage,
    isDeploymentScoped,
    tenantId: meta?.tenantId,
    homeTenant: meta?.homeTenant,
    tenancyMode: meta?.tenancyMode === 'multi' || meta?.tenancyMode === 'single' ? meta.tenancyMode : 'unknown',
    platform: meta?.platform,
    reason: (need) => (need === 'admin' ? (isAdmin ? undefined : ADMIN_REASON) : isOperator ? undefined : OPERATOR_REASON),
  }
}

export function useAccess(): Access {
  const auth = useOptionalAuth()
  // Without a session provider (a screen rendered alone in a test) nothing is gated:
  // the server remains the authority and answers 403 where it must.
  if (!auth) return accessFrom(['admin'], [])
  return accessFrom(auth.user?.roles, auth.user?.scopes, {
    delegated: !!auth.user?.actor_id,
    tenantId: auth.user?.tenant_id,
    homeTenant: auth.user?.home_tenant,
    deploymentScoped: auth.user?.deployment_scoped,
    tenancyMode: auth.user?.tenancy_mode,
    platform: auth.user?.platform,
  })
}
