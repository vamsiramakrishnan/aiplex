import { useId, useRef } from 'react'
import type { KeyboardEvent, ReactNode } from 'react'
import { NavLink } from 'react-router-dom'

export interface TabItem<T extends string> { id: T; label: string; count?: number | null }

const TAB_BASE = '-mb-px inline-flex items-center gap-1.5 whitespace-nowrap border-b-2 px-0.5 py-2 text-sm '
const tabClass = (selected: boolean) =>
  TAB_BASE + (selected ? 'border-brand-600 font-medium text-fg' : 'border-transparent text-muted hover:text-fg')

export function Tabs<T extends string>({ label, items, value, onChange, children, className }: {
  label: string
  items: readonly TabItem<T>[]
  value: T
  onChange: (id: T) => void
  children?: ReactNode
  className?: string
}) {
  const base = useId()
  const refs = useRef<Record<string, HTMLButtonElement | null>>({})
  // Picking a tab keeps it in view when the strip scrolls sideways on a narrow screen.
  const choose = (id: T, focus: boolean) => {
    onChange(id)
    const el = refs.current[id]
    if (focus) el?.focus()
    el?.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
  }
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (items.length === 0) return
    const current = Math.max(0, items.findIndex((i) => i.id === value))
    let next: number
    switch (e.key) {
      case 'ArrowRight': next = (current + 1) % items.length; break
      case 'ArrowLeft': next = (current - 1 + items.length) % items.length; break
      case 'Home': next = 0; break
      case 'End': next = items.length - 1; break
      default: return
    }
    e.preventDefault()
    choose(items[next].id, true)
  }
  return (
    <div className={className}>
      <div role="tablist" aria-label={label} onKeyDown={onKeyDown} className="flex gap-4 overflow-x-auto border-b border-line sm:gap-6">
        {items.map((item) => {
          const selected = item.id === value
          return (
            <button
              key={item.id}
              ref={(el) => { refs.current[item.id] = el }}
              role="tab"
              type="button"
              id={`${base}-tab-${item.id}`}
              aria-selected={selected}
              aria-controls={`${base}-panel`}
              tabIndex={selected ? 0 : -1}
              onClick={() => choose(item.id, false)}
              className={tabClass(selected)}
            >
              {item.label}
              {/* The name comes from the content, "Models (3)", so it holds the visible label (WCAG 2.5.3). */}
              {typeof item.count === 'number' && <>
                <span aria-hidden="true" className="rounded-md bg-surface px-1.5 text-xs tabular-nums text-muted">{item.count}</span>
                {' '}<span className="sr-only">({item.count})</span>
              </>}
            </button>
          )
        })}
      </div>
      <div role="tabpanel" id={`${base}-panel`} aria-labelledby={`${base}-tab-${value}`} tabIndex={0} className="pt-6">{children}</div>
    </div>
  )
}

export function TabNav({ label, items }: { label: string; items: readonly { to: string; label: string; end?: boolean }[] }) {
  return (
    <nav aria-label={label}>
      <ul className="flex gap-4 overflow-x-auto border-b border-line sm:gap-6">
        {items.map((item) => (
          <li key={item.to}>
            <NavLink to={item.to} end={item.end} className={({ isActive }) => tabClass(isActive)}>{item.label}</NavLink>
          </li>
        ))}
      </ul>
    </nav>
  )
}
