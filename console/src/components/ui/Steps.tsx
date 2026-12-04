export interface StepItem { id: string; label: string }

/** A wizard's step list: "1. Identity (done)". The current step carries aria-current="step". */
export function Steps({ label, steps, current }: { label: string; steps: StepItem[]; current: string }) {
  const at = steps.findIndex((s) => s.id === current)
  return (
    <ol aria-label={label} className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
      {steps.map((s, i) => {
        const isCurrent = i === at
        const done = at >= 0 && i < at
        return (
          <li key={s.id} aria-current={isCurrent ? 'step' : undefined} className={isCurrent ? 'font-medium text-fg' : 'text-muted'}>
            {i + 1}. {s.label}{done ? ' (done)' : ''}
          </li>
        )
      })}
    </ol>
  )
}
