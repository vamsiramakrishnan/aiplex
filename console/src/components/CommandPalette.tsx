import { useState, useEffect, useId, useRef } from 'react'
import { useNavigate } from 'react-router-dom'
import { useNavigation } from './navigation'
import { ListboxOption } from './ui'
import { useFocusTrap } from '../hooks/useFocusTrap'

interface Command {
  id: string
  label: string
  section: string
  purpose?: string
  to: string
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

  const commands: Command[] = openable.map(item => ({
    id: item.to, to: item.to, label: `Go to ${item.label}`, section: item.group, purpose: item.purpose,
  }))
  const action = (label: string, to: string, purpose: string) => {
    commands.push({ id: to, to, label, section: 'Actions', purpose })
  }
  if (access.isAdmin) action('Create access point', '/access-points/new', 'Add a team endpoint')
  if (access.isOperator) {
    action('Deploy new instance', '/deploy', 'Choose a deployment')
    action('Inspect enrolled devices', '/fleet/devices', 'Fleet')
    action('Manage rollout rings', '/fleet/rings', 'Fleet')
    action('Review OAuth profiles', '/identity/oauth-profiles', 'User identity')
    action('Review agent federation', '/identity/agents', 'Agent identity')
    if (openable.some(item => item.to === '/quotaplex')) {
      action('Manage budgets', '/quotaplex/budgets', 'QuotaPlex')
      if (access.isAdmin) action('Review organization quotas', '/quotaplex/organization', 'QuotaPlex')
    }
  }

  // A query may combine a section, purpose, label and route in any order.
  // Filter the already-authorized list, keeping keyboard and visual order identical.
  const words = query.toLowerCase().split(/[\s/_.-]+/).filter(Boolean)
  const filtered = words.length ? commands.filter(c => {
    const text = [c.label, c.section, c.purpose, c.to].join(' ').toLowerCase()
    return words.every(word => text.includes(word))
  }) : commands
  const current = Math.min(selected, Math.max(0, filtered.length - 1))

  function run(cmd: Command) {
    setOpen(false)
    setQuery('')
    navigate(cmd.to)
  }

  useEffect(() => {
    function onKeyDown(e: KeyboardEvent) {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k' && !e.repeat && !e.isComposing) {
        // Never stack independent focus traps on top of a wizard or drawer.
        if (!open && document.querySelector('[aria-modal="true"]')) return
        e.preventDefault()
        setOpen((prev) => !prev)
        setQuery('')
        setSelected(0)
      }
    }
    document.addEventListener('keydown', onKeyDown)
    return () => document.removeEventListener('keydown', onKeyDown)
  }, [open])

  useEffect(() => {
    if (open) inputRef.current?.focus()
  }, [open])

  // Keep the option that Enter will run in view when the list scrolls.
  useEffect(() => {
    if (open) document.getElementById(`${resultId}-opt-${current}`)?.scrollIntoView?.({ block: 'nearest' })
  }, [open, current, resultId, query])

  function handleKeyDown(e: React.KeyboardEvent) {
    if (e.nativeEvent.isComposing || !filtered.length) return
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      setSelected((current + 1) % filtered.length)
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setSelected((current + filtered.length - 1) % filtered.length)
    } else if (e.key === 'Enter' && filtered[current]) {
      e.preventDefault()
      run(filtered[current])
    }
  }

  if (!open) return null

  const sections = Array.from(new Set(filtered.map((c) => c.section)))

  return (
    <div className="fixed inset-0 z-50 flex items-start justify-center p-4 sm:pt-16">
      {/* Backdrop */}
      <div className="absolute inset-0 scrim" onClick={() => setOpen(false)} />

      {/* Palette */}
      <div ref={dialogRef} role="dialog" aria-modal="true" aria-label="Command palette" className="relative flex max-h-full w-full max-w-xl flex-col overflow-hidden rounded-md border border-line bg-raised shadow-lg">
        {/* Search input */}
        <div className="flex shrink-0 items-center border-b border-line px-4">
          <input
            ref={inputRef}
            value={query}
            onChange={(e) => { setQuery(e.target.value); setSelected(0) }}
            onKeyDown={handleKeyDown}
            role="combobox"
            aria-expanded="true"
            aria-controls={listId}
            aria-autocomplete="list"
            aria-activedescendant={filtered[current] ? `${resultId}-opt-${current}` : undefined}
            aria-label="Command" placeholder="Find a screen or action…"
            className="h-12 min-w-0 flex-1 bg-transparent text-sm text-fg placeholder:text-muted focus:outline-none"
          />
          <kbd className="hidden rounded-md bg-surface px-1.5 py-0.5 font-mono text-xs text-muted sm:inline-block">
            Esc
          </kbd>
        </div>

        {/* Results */}
        <div id={listId} role="listbox" aria-label="Commands" className="max-h-96 overflow-y-auto p-2">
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
                      <ListboxOption
                        key={cmd.id}
                        id={`${resultId}-opt-${idx}`}
                        selected={idx === current}
                        label={cmd.label}
                        describedBy={purposeId}
                        onSelect={() => run(cmd)}
                        onHover={() => setSelected(idx)}
                      >
                        <span>{cmd.label}</span>
                        {cmd.purpose && <span id={purposeId} className="max-w-48 text-right text-xs text-muted">{cmd.purpose}</span>}
                      </ListboxOption>
                    )
                  })}
                </div>
              )
            })
          )}
        </div>
        <div className="flex shrink-0 items-center justify-between border-t border-line bg-surface px-4 py-2 text-xs text-muted">
          <span role="status">{filtered.length} {filtered.length === 1 ? 'result' : 'results'}</span>
          <span className="hidden sm:inline">↑ ↓ to move · Enter to open · Esc to close</span>
        </div>
      </div>
    </div>
  )
}
