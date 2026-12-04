import { useEffect, useId, useRef } from 'react'
import type { KeyboardEvent, ReactNode } from 'react'
import { Button } from './Button'

/**
 * The inline confirm step for a destructive action. `message` names the object and the consequence.
 * Focus moves to the confirm button on mount; Escape cancels. Give `colSpan` to render it as a full-width table row.
 */
export function ConfirmAction({ message, confirmLabel = 'Confirm delete', pendingLabel = 'Working…', onConfirm, onCancel, pending, disabledReason, error, colSpan }: {
  message: ReactNode
  confirmLabel?: string
  pendingLabel?: string
  onConfirm: () => void
  onCancel: () => void
  pending?: boolean
  /** Disable confirmation while allowing the operator to dismiss it. */
  disabledReason?: string
  /** A failure or conflict notice, shown under the buttons. */
  error?: ReactNode
  /** Inside a table: the number of columns to span. Renders <tr><td>. */
  colSpan?: number
}) {
  const messageId = useId()
  const confirmRef = useRef<HTMLButtonElement>(null)
  // Focus the confirm button, and give focus back to whatever had it (normally the button that opened this) when
  // the confirm closes, so a keyboard user is not dropped at the top of the page.
  useEffect(() => {
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null
    confirmRef.current?.focus()
    return () => { if (opener?.isConnected && !opener.hasAttribute('disabled')) opener.focus() }
  }, [])
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === 'Escape') { e.stopPropagation(); onCancel() }
  }
  const body = (
    <div role="alertdialog" aria-labelledby={messageId} onKeyDown={onKeyDown} className="space-y-2 rounded-md border border-line bg-surface p-3">
      <p id={messageId} className="text-sm text-fg">{message}</p>
      <div className="flex flex-wrap items-center justify-start gap-2">
        <Button ref={confirmRef} variant="danger" size="sm" onClick={onConfirm} disabled={pending} disabledReason={disabledReason}>{pending ? pendingLabel : confirmLabel}</Button>
        <Button size="sm" onClick={onCancel} disabled={pending}>Cancel</Button>
      </div>
      {error && <div role="alert" className="text-sm text-status-denied-fg">{error}</div>}
    </div>
  )
  if (colSpan === undefined) return body
  return <tr><td colSpan={colSpan} className="border-b border-line px-3 py-2">{body}</td></tr>
}
