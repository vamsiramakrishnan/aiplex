import * as api from '../api/usage'
import { describeApiError } from '../api/errors'
import { LoadError, Notice } from './ui'

/** A failed usage load: code-specific explanation, correlation IDs, and Retry-After via describeApiError. A refusal says so and offers no retry. */
export function ErrorPanel({ error, what, onRetry }: { error: unknown; what: string; onRetry?: () => void }) {
  const described = describeApiError(error)
  const meta = [
    described.requestId ? `Request ID: ${described.requestId}` : '',
    described.upstreamRequestId ? `Upstream request ID: ${described.upstreamRequestId}` : '',
    described.retryAfter ? `Retry after ${described.retryAfter}` : '',
    described.code ? `Code: ${described.code}` : '',
  ].filter(Boolean)

  if (described.isForbidden || api.errorStatus(error) === 403) {
    const showGenericIntro = !described.code || described.code === 'FORBIDDEN'
    return (
      <Notice tone="denied" role="alert">
        <p>{showGenericIntro ? `You do not have access to ${what}.` : described.message}</p>
        {showGenericIntro && described.message && (
          <p className="mt-1 text-xs">
            <span className="sr-only"> · </span>
            {described.message}
          </p>
        )}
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

  return <LoadError what={what} error={new Error(described.summary)} onRetry={onRetry} />
}
