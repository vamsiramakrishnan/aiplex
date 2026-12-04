import type { ReactNode } from 'react'

/** A row of a listbox (the command palette). The selected row has a brand bar and heavier text, not only a tint. */
export function ListboxOption({ id, selected, label, describedBy, onSelect, onHover, children }: {
  id: string
  selected: boolean
  /** The accessible name when the visible content has more than the name. */
  label?: string
  describedBy?: string
  onSelect: () => void
  onHover?: () => void
  children: ReactNode
}) {
  return (
    <div
      id={id}
      role="option"
      aria-selected={selected}
      aria-label={label}
      aria-describedby={describedBy}
      onClick={onSelect}
      onMouseEnter={onHover}
      className={'flex min-h-9 cursor-pointer items-center justify-between gap-3 rounded-md border-l-4 px-3 text-sm text-fg '
        + (selected ? 'border-brand-600 bg-surface font-medium' : 'border-transparent')}
    >
      {children}
    </div>
  )
}
