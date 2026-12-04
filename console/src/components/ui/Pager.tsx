import type { ReactNode } from 'react'
import { Button } from './Button'

/**
 * Previous and next under a list (a table or its EmptyState), left-aligned. One rule: it renders nothing when there is only one page
 * (`hasPrevious` and `hasNext` both false). Pass `disabled` while a page loads. Draw it whenever there is a previous page or a next cursor, including below an EmptyState (an empty page with a cursor is a scan that stopped early).
 * Within several pages an end is disabled with a reason, never hidden.
 */
export function Pager({ page, onPrevious, onNext, hasPrevious, hasNext, previousLabel = 'Previous', nextLabel = 'Next', summary, disabled }: {
  page: number
  onPrevious: () => void
  onNext: () => void
  hasPrevious: boolean
  hasNext: boolean
  previousLabel?: string
  nextLabel?: string
  summary?: ReactNode
  /** True while a page loads. */
  disabled?: boolean
}) {
  if (!hasPrevious && !hasNext) return null
  return (
    <nav aria-label="Pagination" className="flex flex-wrap items-center gap-2">
      <Button size="sm" onClick={onPrevious} disabled={disabled} disabledReason={hasPrevious ? undefined : 'This is the first page'}>{previousLabel}</Button>
      <span className="text-xs text-muted">Page {page}</span>
      <Button size="sm" onClick={onNext} disabled={disabled} disabledReason={hasNext ? undefined : 'No more records'}>{nextLabel}</Button>
      {summary && <span className="text-xs text-muted">{summary}</span>}
    </nav>
  )
}
