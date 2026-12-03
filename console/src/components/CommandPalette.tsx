import { useState, useEffect, useCallback, useId, useRef } from 'react'
import { useNavigate } from 'react-router-dom'
import { useNavigation } from './navigation'
import { useFocusTrap } from '../hooks/useFocusTrap'

interface Command {
  id: string
  label: string
  section: string
  purpose?: string
  action: () => void
}

export default function CommandPalette() {
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [selected, setSelected] = useState(0)
  const inputRef = useRef<HTMLInputElement>(null)
  const resultId = useId()
  const listId = `${resultId}-list`
  const dialogRef = useFocusTrap<HTMLDivElement>(open, () => setOpen(false))
  const navigate = useNavigate()
  // The same list, role filter and module filter as the side navigation. An entry the
  // navigation shows as unavailable (admin only, for an operator) is not offered here.
  const { openable, access } = useNavigation()

  const commands: Command[] = [
    ...openable.map((item) => ({ id: `nav-${item.to}`, label: `Go to ${item.label}`, section: item.group, purpose: item.purpose, action: () => navigate(item.to) })),
    ...(access.isOperator ? [{ id: 'action-deploy', label: 'Deploy new instance', section: 'Actions', action: () => navigate('/deploy') }] : []),
  ]

  const search = query.trim().toLowerCase()
  const filtered = search
    ? commands.filter((c) => [c.label, c.purpose].some((text) => text?.toLowerCase().includes(search)))
    : commands

  const run = useCallback(
    (cmd: Command) => {
      setOpen(false)
      setQuery('')
      cmd.action()
    },
    [],
  )

  useEffect(() => {
    function onKeyDown(e: KeyboardEvent) {
      if ((e.metaKey || e.ctrlKey) && e.key === 'k') {
        e.preventDefault()
        setOpen((prev) => !prev)
        setQuery('')
        setSelected(0)
      }
    }
    document.addEventListener('keydown', onKeyDown)
    return () => document.removeEventListener('keydown', onKeyDown)
  }, [])

  useEffect(() => {
    if (open) inputRef.current?.focus()
  }, [open])

  useEffect(() => {
    setSelected(0)
  }, [query])

  // Keep the option that Enter will run in view when the list scrolls.
  useEffect(() => {
    if (open) document.getElementById(`${resultId}-opt-${selected}`)?.scrollIntoView?.({ block: 'nearest' })
  }, [open, selected, resultId])

  function handleKeyDown(e: React.KeyboardEvent) {
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      setSelected((prev) => Math.min(prev + 1, filtered.length - 1))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setSelected((prev) => Math.max(prev - 1, 0))
    } else if (e.key === 'Enter' && filtered[selected]) {
      e.preventDefault()
      run(filtered[selected])
    }
  }

  if (!open) return null

  const sections = Array.from(new Set(filtered.map((c) => c.section)))

  return (
    <div className="fixed inset-0 z-50 flex items-start justify-center px-4 pt-24">
      {/* Backdrop */}
      <div className="absolute inset-0 scrim" onClick={() => setOpen(false)} />

      {/* Palette */}
      <div ref={dialogRef} role="dialog" aria-modal="true" aria-label="Command palette" className="relative w-full max-w-lg overflow-hidden rounded-md border border-line bg-raised shadow-lg">
        {/* Search input */}
        <div className="flex items-center border-b border-line px-4">
          <input
            ref={inputRef}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={handleKeyDown}
            role="combobox"
            aria-expanded="true"
            aria-controls={listId}
            aria-autocomplete="list"
            aria-activedescendant={filtered[selected] ? `${resultId}-opt-${selected}` : undefined}
            aria-label="Command" placeholder="Type a command…"
            className="h-11 flex-1 bg-transparent text-sm text-fg placeholder:text-muted focus:outline-none"
          />
          <kbd className="hidden rounded-md bg-surface px-1.5 py-0.5 font-mono text-xs text-muted sm:inline-block">
            Esc
          </kbd>
        </div>

        {/* Results */}
        <div id={listId} role="listbox" aria-label="Commands" className="max-h-72 overflow-y-auto p-2">
          {filtered.length === 0 ? (
            <p className="px-2 py-6 text-center text-sm text-muted">No matching commands.</p>
          ) : (
            sections.map((section) => {
              const items = filtered.filter((c) => c.section === section)
              return (
                <div key={section} role="group" aria-label={section}>
                  <p aria-hidden="true" className="px-2 pb-1 pt-2 text-xs font-medium text-muted">
                    {section}
                  </p>
                  {items.map((cmd) => {
                    const idx = filtered.indexOf(cmd)
                    const purposeId = cmd.purpose ? `${resultId}-${idx}-purpose` : undefined
                    return (
                      <div
                        key={cmd.id}
                        id={`${resultId}-opt-${idx}`}
                        role="option"
                        aria-selected={idx === selected}
                        aria-label={cmd.label}
                        aria-describedby={purposeId}
                        onClick={() => run(cmd)}
                        onMouseEnter={() => setSelected(idx)}
                        className={`flex min-h-9 cursor-pointer items-center justify-between gap-3 rounded-md border-l-2 px-3 text-sm text-fg ${idx === selected ? 'border-brand-600 bg-surface' : 'border-transparent'}`}
                      >
                        <span>{cmd.label}</span>
                        {cmd.purpose && <span id={purposeId} className="text-right text-xs text-muted">{cmd.purpose}</span>}
                      </div>
                    )
                  })}
                </div>
              )
            })
          )}
        </div>
      </div>
    </div>
  )
}
