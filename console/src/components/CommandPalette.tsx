import { useState, useEffect, useCallback, useId, useRef } from 'react'
import { useNavigate } from 'react-router-dom'
import { useNavigation } from './navigation'
import { Button } from './ui'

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
    <div className="fixed inset-0 z-50 flex items-start justify-center px-4 pt-24">
      {/* Backdrop */}
      <div className="absolute inset-0 scrim" onClick={() => setOpen(false)} />

      {/* Palette */}
      <div role="dialog" aria-modal="true" aria-label="Command palette" className="relative w-full max-w-lg overflow-hidden rounded-md border border-line bg-raised shadow-lg">
        {/* Search input */}
        <div className="flex items-center border-b border-line px-4">
          <input
            ref={inputRef}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={handleKeyDown}
            aria-label="Command" placeholder="Type a command…"
            className="h-11 flex-1 bg-transparent text-sm text-fg placeholder:text-muted focus:outline-none"
          />
          <kbd className="hidden rounded-md bg-surface px-1.5 py-0.5 font-mono text-xs text-muted sm:inline-block">
            Esc
          </kbd>
        </div>

        {/* Results */}
        <div className="max-h-72 overflow-y-auto p-2">
          {filtered.length === 0 ? (
            <p className="px-2 py-6 text-center text-sm text-muted">No matching commands.</p>
          ) : (
            sections.map((section) => {
              const items = filtered.filter((c) => c.section === section)
              return (
                <div key={section}>
                  <p className="px-2 pb-1 pt-2 text-xs font-medium text-muted">
                    {section}
                  </p>
                  {items.map((cmd) => {
                    const idx = filtered.indexOf(cmd)
                    const purposeId = cmd.purpose ? `${resultId}-${idx}-purpose` : undefined
                    return (
                      <Button
                        key={cmd.id}
                        variant="ghost"
                        aria-label={cmd.label}
                        aria-describedby={purposeId}
                        onClick={() => run(cmd)}
                        onMouseEnter={() => setSelected(idx)}
                        className={`w-full !justify-between font-normal ${idx === selected ? '!bg-surface' : ''}`}
                      >
                        <span>{cmd.label}</span>
                        {cmd.purpose && <span id={purposeId} className="text-right text-xs text-muted">{cmd.purpose}</span>}
                      </Button>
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
