import { Notice } from '../StatusBadge'
import { Button } from './Button'

export function Loading({ label }: { label: string }) {
  return <p role="status" className="text-sm text-muted">{label.endsWith('…') ? label : label + '…'}</p>
}

export function LoadError({ what, error, onRetry }: { what: string; error: unknown; onRetry?: () => void }) {
  const message = error instanceof Error ? error.message : typeof error === 'string' ? error : 'unknown error'
  return (
    <Notice tone="denied" role="alert">
      Could not load {what}: {message}
      {onRetry && <>{' '}<Button variant="link" onClick={onRetry}>Retry</Button></>}
    </Notice>
  )
}
