import type { ReactNode } from 'react'
import { Button } from './Button'

/** Previous and next under a table, left-aligned. The ends are disabled with a reason, never hidden. */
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
  return (
    <nav aria-label="Pagination" className="flex flex-wrap items-center gap-2">
      <Button size="sm" onClick={onPrevious} disabled={disabled} disabledReason={hasPrevious ? undefined : 'This is the first page'}>{previousLabel}</Button>
      <span className="text-xs text-muted">Page {page}</span>
      <Button size="sm" onClick={onNext} disabled={disabled} disabledReason={hasNext ? undefined : 'No more records'}>{nextLabel}</Button>
      {summary && <span className="text-xs text-muted">{summary}</span>}
    </nav>
  )
}
