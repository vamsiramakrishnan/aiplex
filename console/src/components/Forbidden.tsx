import type { ReactNode } from 'react'
import { useAccess, ADMIN_REASON, OPERATOR_REASON } from '../hooks/useAccess'
import { LoadError, Notice, Page, PageHeader } from './ui'

export type Need = 'admin' | 'operator'

export const isForbidden = (error: unknown): boolean => (error as { status?: unknown } | null)?.status === 403

const roleText = (need: Need) => (need === 'admin' ? 'the admin role' : 'the admin or deployer role')

/** The state shown when the caller's roles do not allow a screen or action. Never a spinner, never a raw error. */
export function ForbiddenNotice({ need = 'admin', what }: { need?: Need; what?: string }) {
  const access = useAccess()
  return (
    <div role="alert" aria-label="Access denied">
      <Page>
        <PageHeader
          title={`You need ${roleText(need)} for this`}
          back={{ to: '/overview', label: 'Back to your home' }}
          description={<>
            {what ? `${what} is ` : 'This is '}limited to people with {roleText(need)}.
            {access.roles.length ? ` You have: ${access.roles.join(', ')}.` : ' You are signed in without a role.'} Ask an administrator to grant it, then sign in again.
          </>}
        />
      </Page>
    </div>
  )
}

/** Route guard: renders its children only for callers with the role. */
export function RequireRole({ need, what, children }: { need: Need; what?: string; children: ReactNode }) {
  const access = useAccess()
  const allowed = need === 'admin' ? access.isAdmin : access.isOperator
  return allowed ? <>{children}</> : <ForbiddenNotice need={need} what={what} />
}

/**
 * Tenant and current-authority refusals retain the reason and correlation ID.
 * Failed reads can offer a retry.
 */
export function ErrorNotice({ error, need = 'operator', what, onRetry }: { error: unknown; need?: Need; what?: string; onRetry?: () => void }) {
  const refusal = error as { code?: string; requestId?: string; message?: string } | null
  if (isForbidden(error) && (refusal?.code?.startsWith('TENANT_') || refusal?.code?.startsWith('AUTHORIZATION_'))) {
    return <Notice tone="unknown" role="alert">
      {refusal.message || refusal.code}{refusal.requestId ? ` · Request ID: ${refusal.requestId}` : ''}
    </Notice>
  }
  if (isForbidden(error)) {
    return (
      <Notice tone="unknown" role="alert">
        {need === 'admin' ? ADMIN_REASON : OPERATOR_REASON}{what ? ` (${what})` : ''}
      </Notice>
    )
  }
  return <LoadError what={what ?? 'this'} error={error instanceof Error ? error : 'Request failed.'} onRetry={onRetry} />
}
