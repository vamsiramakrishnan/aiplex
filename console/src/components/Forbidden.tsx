import type { ReactNode } from 'react'
import { describeApiError } from '../api/errors'
import { useAccess, ADMIN_REASON, OPERATOR_REASON } from '../hooks/useAccess'
import { LoadError, Notice, Page, PageHeader } from './ui'

export type Need = 'admin' | 'operator' | 'budgets'

export const isForbidden = (error: unknown): boolean => (error as { status?: unknown } | null)?.status === 403

const roleText = (need: Need) => (need === 'admin' ? 'the admin role' : need === 'budgets' ? 'an operator role or a named budget adjustment grant' : 'the admin or deployer role')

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
  const allowed = need === 'admin' ? access.isAdmin : access.isOperator || (need === 'budgets' && access.adjustmentBudgetIds.length > 0)
  return allowed ? <>{children}</> : <ForbiddenNotice need={need} what={what} />
}

/**
 * Code-keyed refusal and unavailability presentation retaining Request ID,
 * Upstream Request ID, and Retry-After. Never guesses role requirements when
 * the server sends a specific error code. Failed reads offer retry.
 */
export function ErrorNotice({ error, need = 'operator', what, onRetry }: { error: unknown; need?: Need; what?: string; onRetry?: () => void }) {
  const described = describeApiError(error)
  const meta = [
    described.requestId ? `Request ID: ${described.requestId}` : '',
    described.upstreamRequestId ? `Upstream request ID: ${described.upstreamRequestId}` : '',
    described.retryAfter ? `Retry after ${described.retryAfter}` : '',
    described.code ? `Code: ${described.code}` : '',
  ].filter(Boolean)

  if (described.isForbidden || isForbidden(error)) {
    const rawMsg = error instanceof Error ? error.message.trim().toLowerCase() : ''
    const uncodedRoleFallback =
      !described.code &&
      (!rawMsg ||
        rawMsg === 'forbidden' ||
        rawMsg === 'insufficient role' ||
        rawMsg === 'admin_required' ||
        rawMsg === 'operator_required' ||
        rawMsg === 'unauthorized' ||
        described.message === 'Your roles or grants do not permit this action.' ||
        described.message === 'Your credentials could not be verified.')
    const headline = uncodedRoleFallback
      ? `${need === 'admin' ? ADMIN_REASON : OPERATOR_REASON}${what ? ` (${what})` : ''}`
      : described.message
    return (
      <Notice tone="unknown" role="alert">
        <p>{headline}</p>
        {described.hint && (
          <p className="mt-1 text-xs">
            <span className="sr-only"> · </span>
            {described.hint}
          </p>
        )}
        {meta.length > 0 && (
          <p className="mt-1 font-mono text-xs">
            <span className="sr-only"> · </span>
            {meta.join(' · ')}
          </p>
        )}
      </Notice>
    )
  }

  return <LoadError what={what ?? 'this'} error={new Error(described.summary)} onRetry={onRetry} />
}
