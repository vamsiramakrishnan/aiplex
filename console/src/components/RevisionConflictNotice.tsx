import { REVISION_CONFLICT_MESSAGE, describeApiError } from '../api/errors'
import { Button, Notice } from './ui'

export interface RevisionConflictNoticeProps {
  error: unknown
  onReload: () => void
  loading?: boolean
  resource?: string
}

export function RevisionConflictNotice({
  error,
  onReload,
  loading = false,
  resource,
}: RevisionConflictNoticeProps) {
  const described = describeApiError(error)
  const heading = described.isRevisionRequired ? 'Revision required' : 'Revision conflict'
  const detail = resource
    ? `${REVISION_CONFLICT_MESSAGE} for ${resource}.`
    : `${REVISION_CONFLICT_MESSAGE}.`

  return (
    <Notice tone="warning" role="alert">
      <p className="font-medium">{heading}</p>
      <p className="mt-1">{detail}</p>
      {described.hint && <p className="mt-1 text-xs">{described.hint}</p>}
      {(described.requestId || described.upstreamRequestId) && (
        <p className="mt-1 font-mono text-xs">
          {described.requestId && <span>Request ID: {described.requestId}</span>}
          {described.requestId && described.upstreamRequestId && <span> · </span>}
          {described.upstreamRequestId && <span>Upstream request ID: {described.upstreamRequestId}</span>}
        </p>
      )}
      <div className="mt-2">
        <Button size="sm" variant="secondary" disabled={loading} onClick={onReload}>
          Reload latest version
        </Button>
      </div>
    </Notice>
  )
}
