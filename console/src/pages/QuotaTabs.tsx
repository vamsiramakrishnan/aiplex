import type { ReactNode } from 'react'
import QuotaPlex from './QuotaPlex'
import Budgets, { NamedBudgetAdjustments } from './Budgets'
import OrganizationQuotaPanel from '../components/OrganizationQuotaPanel'
import { RequireRole } from '../components/Forbidden'
import { Notice, Page, PageHeader, TabNav } from '../components/ui'
import { DEPLOYMENT_ADMIN_REASON, scopeAllowed, useAccess } from '../hooks/useAccess'
import { useOptionalAuth } from '../hooks/useAuth'
import { metaOf } from '../moduleMeta'

// The usage ledger is the Workspace "Usage" screen (/usage); /quotaplex/usage redirects there.
const OPERATOR_SECTIONS = [
  { to: '/quotaplex', label: 'Overview', end: true },
  { to: '/quotaplex/budgets', label: 'Budgets' },
] as const
const SECTIONS = [
  ...OPERATOR_SECTIONS,
  { to: '/quotaplex/organization', label: 'Organization' },
] as const

function useOrganizationRestriction() {
  const access = useAccess()
  const actor = useOptionalAuth()?.user?.actor_id
  if (!access.isAdmin || !access.isDeploymentScoped) return DEPLOYMENT_ADMIN_REASON
  if (actor) return 'Sign in directly as an administrator to manage organization allocations. Delegated sessions cannot access them.'
  if (!scopeAllowed(access.scopes, 'aiplex:quota:organization:read')) return 'Ask an administrator for aiplex:quota:organization:read to see organization allocations.'
}

// QuotaPlex sections share one header and tab strip: allocations and budgets. The tabs are direct children of the page, as on every tabbed screen.
function QuotaTabs({ children }: { children: ReactNode }) {
  const restricted = useOrganizationRestriction()
  return <Page>
    <PageHeader title="QuotaPlex" module="quotaplex" description={metaOf('quotaplex').description} />
    <TabNav label="QuotaPlex sections" items={restricted ? OPERATOR_SECTIONS : SECTIONS} />
    {children}
  </Page>
}

export function QuotaOverview() { return <QuotaTabs><QuotaPlex /></QuotaTabs> }
export function QuotaBudgets() {
  const access = useAccess()
  if (access.isOperator) return <QuotaTabs><Budgets /></QuotaTabs>
  return <Page>
    <PageHeader title="Budget adjustments" module="quotaplex" description="Manage top-ups and limit overrides for your assigned budgets." />
    <NamedBudgetAdjustments key={access.tenantId} ids={access.adjustmentBudgetIds} tenantId={access.tenantId} />
  </Page>
}
export function QuotaOrganization() {
  const restricted = useOrganizationRestriction()
  return <RequireRole need="admin" what="Organization quota">
    <QuotaTabs>{restricted ? <Notice tone="denied" role="alert">{restricted}</Notice> : <OrganizationQuotaPanel />}</QuotaTabs>
  </RequireRole>
}
