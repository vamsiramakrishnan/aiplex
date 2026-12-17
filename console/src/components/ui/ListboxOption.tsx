import type { ReactNode } from 'react'

/**
 * A row of a listbox (the command palette). The selected row has a brand bar and heavier text, not only a tint.
 * `children` are the option's name; `detail` is extra visible text (a purpose) that describes the option without being
 * part of its name, so the name never needs an aria-label that would differ from what is shown (WCAG 2.5.3).
 */
export function ListboxOption({ id, selected, detail, onSelect, onHover, children }: {
  id: string
  selected: boolean
  detail?: ReactNode
  onSelect: () => void
  onHover?: () => void
  children: ReactNode
}) {
  return (
    <div
      id={id}
      role="option"
      aria-selected={selected}
      aria-describedby={detail ? `${id}-detail` : undefined}
      onClick={onSelect}
      onMouseEnter={onHover}
      className={'flex min-h-9 cursor-pointer items-center justify-between gap-3 rounded-md border-l-4 px-3 text-sm text-fg '
        + (selected ? 'border-brand-600 bg-surface font-medium' : 'border-transparent')}
    >
      <span>{children}</span>
      {detail && <span id={`${id}-detail`} aria-hidden="true" className="max-w-48 text-right text-xs text-muted">{detail}</span>}
    </div>
  )
}
