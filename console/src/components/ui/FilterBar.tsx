import type { FormEvent, ReactNode } from 'react'
import { TIME_PRESETS } from '../../api/usage'
import type { TimePreset } from '../../api/usage'
import { Button } from './Button'
import { Field, selectClass } from './Field'
import { Panel } from './Panel'

/**
 * Filters above a list: a Panel holding a grid of Fields. `onApply` adds an "Apply filters" button (and submits on
 * Enter); `applyLabel` renames it for a form that runs something ("Reconcile"), and `applyDisabledReason` disables it,
 * and Enter, with the reason. `onReset` adds "Reset fields"; `actions` adds more buttons after them. `label` names
 * the form.
 */
export function FilterBar({ label, children, onApply, applyLabel = 'Apply filters', applyDisabledReason, onReset, actions }: {
  label: string
  children: ReactNode
  onApply?: () => void
  applyLabel?: string
  applyDisabledReason?: string
  onReset?: () => void
  actions?: ReactNode
}) {
  const submit = (e: FormEvent) => { e.preventDefault(); if (!applyDisabledReason) onApply?.() }
  return (
    <form aria-label={label} onSubmit={submit}>
      <Panel className="space-y-4">
        <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">{children}</div>
        {(onApply || onReset || actions) && (
          <div className="flex flex-wrap items-center gap-3">
            {onApply && <Button type="submit" variant="primary" disabledReason={applyDisabledReason}>{applyLabel}</Button>}
            {onReset && <Button variant="ghost" onClick={onReset}>Reset fields</Button>}
            {actions}
          </div>
        )}
      </Panel>
    </form>
  )
}

/** The time-range select, built from TIME_PRESETS. `presets` picks a subset (in the order of TIME_PRESETS). */
export function TimeRangeField({ value, onChange, presets, className }: {
  value: TimePreset
  onChange: (next: TimePreset) => void
  presets?: readonly TimePreset[]
  className?: string
}) {
  const options = presets ? TIME_PRESETS.filter((p) => presets.includes(p.id)) : TIME_PRESETS
  return (
    <Field label="Time range" className={className}>
      {(c) => (
        <select {...c} className={selectClass} value={value} onChange={(e) => onChange(e.target.value as TimePreset)}>
          {options.map((p) => <option key={p.id} value={p.id}>{p.label}</option>)}
        </select>
      )}
    </Field>
  )
}
