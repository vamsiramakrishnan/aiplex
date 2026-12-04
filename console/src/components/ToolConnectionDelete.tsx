import { useState } from 'react'
import { deleteToolConnection, errorWithCode, errorStatus, knownRevision } from '../api/toolConnections'
import { isRevisionConflict, type ToolConnectionRecord } from '../api/toolAuth'
import { Button, ConfirmAction, Notice } from './ui'

/** Confirmation before deleting a connection, with the revision it will be checked against. A conflict names what to do; nothing is retried. */
export default function ToolConnectionDelete({ record, onDeleted, onReload, onCancel }: {
  record: ToolConnectionRecord
  onDeleted: () => void
  onReload: () => Promise<void>
  onCancel: () => void
}) {
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState<string | null>(null)
  const [conflict, setConflict] = useState<'changed' | 'gone' | null>(null)
  const known = knownRevision(record.revision)

  const confirm = async () => {
    if (busy || !known) return
    setBusy(true)
    setFailure(null)
    try {
      await deleteToolConnection(record.id, record.revision)
      onDeleted()
    } catch (e) {
      if (errorStatus(e) === 404) setConflict('gone')
      else if (isRevisionConflict(e) || errorStatus(e) === 412) setConflict('changed')
      else setFailure(errorWithCode(e))
    } finally { setBusy(false) }
  }
  const reload = async () => {
    setBusy(true)
    try { await onReload(); setConflict(null) } catch (e) { setFailure(errorWithCode(e)) } finally { setBusy(false) }
  }

  const failureNotice = failure && <Notice tone="denied" role="alert" className="whitespace-pre-wrap">Could not delete: {failure}</Notice>
  if (conflict) {
    return (
      <div className="space-y-3">
        <Notice tone="warning" role="alert" className="space-y-2">
          <p className="font-medium">{conflict === 'gone' ? 'This connection no longer exists. Nothing was deleted.' : 'This connection was changed by someone else. Nothing was deleted.'}</p>
          {conflict === 'changed' && <p>Reload the latest version, review it, then delete again if you still want to.</p>}
          <Button onClick={reload} disabled={busy}>Reload latest version</Button>
        </Notice>
        {failureNotice}
        <Button onClick={onCancel} disabled={busy}>Cancel</Button>
      </div>
    )
  }
  if (!known) {
    return (
      <div className="space-y-3">
        <Notice tone="denied" role="alert">The revision is unknown, so the delete cannot be checked against it. Reload first.</Notice>
        <Button onClick={onCancel}>Cancel</Button>
      </div>
    )
  }
  return (
    <ConfirmAction
      message={<>Delete tool connection <strong>{record.id}</strong> (revision {record.revision})? Access points that use it stop offering its tools. This cannot be undone.</>}
      pending={busy}
      pendingLabel="Deleting…"
      onConfirm={() => void confirm()}
      onCancel={onCancel}
      error={failure ? <span className="whitespace-pre-wrap">Could not delete: {failure}</span> : undefined}
    />
  )
}
