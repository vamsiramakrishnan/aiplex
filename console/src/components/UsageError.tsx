import * as api from '../api/usage'
import { Button, Notice } from './ui'

export function ErrorPanel({ error, what, onRetry }: { error: unknown; what: string; onRetry?: () => void }) {
  const status = api.errorStatus(error)
  const message = status === 403 ? `You do not have access to ${what}.`
    : status === 503 ? 'The usage ledger is not configured on this server.'
    : error instanceof Error ? error.message : String(error)
  return <Notice tone="denied" role="alert">
    <p>{message}</p>
    {status !== 403 && onRetry && <p className="mt-2"><Button variant="link" onClick={onRetry}>Retry</Button></p>}
  </Notice>
}
