import * as api from '../api/usage'
import { LoadError, Notice } from './ui'

/** A failed usage load: "Could not load {what}: reason" with Retry, through the shared LoadError. A refusal says so and offers no retry. */
export function ErrorPanel({ error, what, onRetry }: { error: unknown; what: string; onRetry?: () => void }) {
  const status = api.errorStatus(error)
  if (status === 403) return <Notice tone="denied" role="alert">You do not have access to {what}.</Notice>
  const reason = status === 503 ? new Error('the usage ledger is not configured on this server') : error
  return <LoadError what={what} error={reason} onRetry={onRetry} />
}
