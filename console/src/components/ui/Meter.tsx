/**
 * A horizontal meter for a share of a limit, such as a budget consumed. `label` names what is measured; it is the
 * progress bar's accessible name, so a screen reader hears "Team budget consumed, 40%". `value` is 0 to 100. `over`
 * marks a meter past its limit. A meter whose value is unknown is not drawn: say so in text instead.
 */
export function Meter({ label, value, over = false }: { label: string; value: number; over?: boolean }) {
  const pct = Math.max(0, Math.min(100, Math.round(value)))
  return (
    <div className="h-2 w-full overflow-hidden rounded-md bg-surface" role="progressbar" aria-label={label} aria-valuenow={pct} aria-valuemin={0} aria-valuemax={100}>
      <div className={over ? 'h-full bg-fg' : 'h-full bg-brand-600'} style={{ width: `${pct}%` }} />
    </div>
  )
}
