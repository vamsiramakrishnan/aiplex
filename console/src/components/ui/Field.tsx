import { useId } from 'react'
import type { ReactNode } from 'react'

export const inputClass = 'h-9 w-full rounded-md border border-line bg-canvas px-3 text-sm text-fg placeholder:text-muted disabled:cursor-not-allowed disabled:opacity-50'
export const selectClass = inputClass + ' pr-8'
export const textareaClass = 'w-full rounded-md border border-line bg-canvas px-3 py-2 font-mono text-xs text-fg placeholder:text-muted disabled:cursor-not-allowed disabled:opacity-50'
export const checkboxClass = 'h-4 w-4 rounded-md border-line accent-[var(--aiplex-color-primary)]'
export const radioClass = 'h-4 w-4 rounded-full border-line accent-[var(--aiplex-color-primary)]'

export function Field({ label, hint, error, children, className }: {
  label: string
  hint?: ReactNode
  error?: ReactNode
  className?: string
  children: (control: { id: string; 'aria-describedby'?: string; 'aria-invalid'?: true }) => ReactNode
}) {
  const id = useId()
  const hintId = `${id}-hint`
  const errorId = `${id}-error`
  const describedBy = [hint ? hintId : '', error ? errorId : ''].filter(Boolean).join(' ') || undefined
  return (
    <div className={'space-y-1.5 ' + (className ?? '')}>
      <label htmlFor={id} className="block text-sm font-medium text-fg">{label}</label>
      {children({ id, 'aria-describedby': describedBy, 'aria-invalid': error ? true : undefined })}
      {hint && <p id={hintId} className="text-xs text-muted">{hint}</p>}
      {error && <p id={errorId} className="text-xs text-status-denied-fg">{error}</p>}
    </div>
  )
}
