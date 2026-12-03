import { useState } from 'react'
import { Button, Code, Field, Panel, Section, checkboxClass, inputClass } from './ui'

interface ScopeSelectorProps {
  available?: string[]
  selected: string[]
  onChange: (scopes: string[]) => void
  disabled?: boolean
}

function groupByPlane(scopes: string[]): Record<string, string[]> {
  const groups: Record<string, string[]> = {}
  for (const scope of scopes) {
    const plane = scope.startsWith('mcp:') ? 'MCPlex'
      : scope.startsWith('a2a:') ? 'A2APlex'
      : scope.startsWith('llm:') ? 'LLMPlex'
      : scope.startsWith('skill:') ? 'SkillsPlex'
      : 'Other'
    if (!groups[plane]) groups[plane] = []
    groups[plane].push(scope)
  }
  return groups
}

function scopeLabel(scope: string): string {
  const parts = scope.split(':')
  return parts[parts.length - 1]
}

export default function ScopeSelector({ available, selected, onChange, disabled = false }: ScopeSelectorProps) {
  const [search, setSearch] = useState('')
  const [customScope, setCustomScope] = useState('')

  const allScopes = available ?? []
  // Include any selected scopes that aren't in the available list
  const merged = [...new Set([...allScopes, ...selected])]
  const groups = groupByPlane(merged)

  const toggle = (scope: string) => {
    if (selected.includes(scope)) {
      onChange(selected.filter((s) => s !== scope))
    } else {
      onChange([...selected, scope])
    }
  }

  const toggleAll = (scopes: string[]) => {
    const allSelected = scopes.every((s) => selected.includes(s))
    if (allSelected) {
      onChange(selected.filter((s) => !scopes.includes(s)))
    } else {
      onChange([...new Set([...selected, ...scopes])])
    }
  }

  const addCustom = () => {
    const scope = customScope.trim()
    if (scope && !selected.includes(scope)) {
      onChange([...selected, scope])
      setCustomScope('')
    }
  }

  const filtered = search
    ? Object.fromEntries(
        Object.entries(groups).map(([plane, scopes]) => [
          plane,
          scopes.filter((s) => s.toLowerCase().includes(search.toLowerCase())),
        ]).filter(([, scopes]) => (scopes as string[]).length > 0)
      )
    : groups

  return (
    <fieldset disabled={disabled} className="min-w-0 space-y-4">
      <Field label="Filter scopes">
        {(c) => <input {...c} type="text" placeholder="Filter scopes" value={search} onChange={(e) => setSearch(e.target.value)} className={inputClass} />}
      </Field>

      {Object.entries(filtered).map(([plane, scopes]) => (
        <Panel key={plane}>
          <Section
            level={3}
            title={plane}
            actions={
              <Button variant="link" onClick={() => toggleAll(scopes as string[])}>
                {(scopes as string[]).every((s) => selected.includes(s)) ? 'Deselect all' : 'Select all'}
              </Button>
            }
          >
            <div className="space-y-1">
              {(scopes as string[]).map((scope) => (
                <label key={scope} className="flex cursor-pointer items-center gap-2 text-sm">
                  <input type="checkbox" checked={selected.includes(scope)} onChange={() => toggle(scope)} className={checkboxClass} />
                  <Code>{scopeLabel(scope)}</Code>
                  <span className="break-all text-xs text-muted">{scope}</span>
                </label>
              ))}
            </div>
          </Section>
        </Panel>
      ))}

      <Field label="Add custom scope" hint="For example mcp:tools:my_tool. Press Enter or choose Add scope.">
        {(c) => (
          <div className="flex gap-2">
            <input
              {...c}
              type="text"
              placeholder="mcp:tools:my_tool"
              value={customScope}
              onChange={(e) => setCustomScope(e.target.value)}
              onKeyDown={(e) => e.key === 'Enter' && addCustom()}
              className={inputClass + ' flex-1 font-mono text-xs'}
            />
            <Button onClick={addCustom} disabled={!customScope.trim()}>Add scope</Button>
          </div>
        )}
      </Field>

      <p className="text-xs text-muted">
        {selected.length} scope{selected.length !== 1 ? 's' : ''} selected
      </p>
    </fieldset>
  )
}
