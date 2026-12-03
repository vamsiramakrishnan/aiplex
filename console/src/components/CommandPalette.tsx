import { useState, useEffect, useCallback, useId, useRef } from 'react'
import { useNavigate } from 'react-router-dom'
import { useNavigation } from './navigation'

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
      if (e.key === 'Escape') {
        setOpen(false)
      }
    }
    document.addEventListener('keydown', onKeyDown)
    return () => document.removeEventListener('keydown', onKeyDown)
  }, [])

  useEffect(() => {
    if (open) {
      setTimeout(() => inputRef.current?.focus(), 0)
    }
  }, [open])

  useEffect(() => {
    setSelected(0)
  }, [query])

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
    <div className="fixed inset-0 z-50 flex items-start justify-center pt-[20vh]">
      {/* Backdrop */}
      <div className="absolute inset-0 scrim" onClick={() => setOpen(false)} />

      {/* Palette */}
      <div className="relative w-full max-w-lg bg-canvas rounded-md shadow-2xl overflow-hidden">
        {/* Search input */}
        <div className="flex items-center border-b border-line px-4">
          <svg className="w-5 h-5 text-muted" fill="none" stroke="currentColor" viewBox="0 0 24 24">
            <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M21 21l-6-6m2-5a7 7 0 11-14 0 7 7 0 0114 0z" />
          </svg>
          <input
            ref={inputRef}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={handleKeyDown}
            aria-label="Command" placeholder="Type a command..."
            className="flex-1 px-3 py-3 text-sm bg-transparent text-fg placeholder:text-muted focus:outline-none"
          />
          <kbd className="hidden sm:inline-block px-1.5 py-0.5 text-xs bg-surface text-muted rounded-md">
            Esc
          </kbd>
        </div>

        {/* Results */}
        <div className="max-h-72 overflow-y-auto py-2">
          {filtered.length === 0 ? (
            <p className="px-4 py-6 text-sm text-muted text-center">No matching commands.</p>
          ) : (
            sections.map((section) => {
              const items = filtered.filter((c) => c.section === section)
              return (
                <div key={section}>
                  <p className="px-4 pt-2 pb-1 text-xs font-semibold text-muted">
                    {section}
                  </p>
                  {items.map((cmd) => {
                    const idx = filtered.indexOf(cmd)
                    const purposeId = cmd.purpose ? `${resultId}-${idx}-purpose` : undefined
                    return (
                      <button
                        key={cmd.id}
                        type="button"
                        aria-label={cmd.label}
                        aria-describedby={purposeId}
                        onClick={() => run(cmd)}
                        onMouseEnter={() => setSelected(idx)}
                        className={`flex w-full items-baseline justify-between gap-3 px-4 py-2 text-left text-sm transition-colors ${
                          idx === selected
                            ? 'bg-brand-600 text-brand-contrast'
                            : 'text-fg hover:bg-surface'
                        }`}
                      >
                        <span>{cmd.label}</span>
                        {cmd.purpose && <span id={purposeId} className="text-right text-xs">{cmd.purpose}</span>}
                      </button>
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
