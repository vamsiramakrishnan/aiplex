import { forwardRef, useId } from 'react'
import type { ButtonHTMLAttributes } from 'react'
import { Link } from 'react-router-dom'
import type { LinkProps } from 'react-router-dom'

export type ButtonVariant = 'primary' | 'secondary' | 'danger' | 'ghost' | 'link' | 'ink' | 'bare'
export type ButtonSize = 'md' | 'sm'

// A primary-to-secondary toggle swaps light and dark foregrounds. Cross-fading
// both colors makes the label disappear partway through the transition.
const BASE = 'inline-flex items-center justify-center gap-1.5 rounded-md font-medium whitespace-nowrap disabled:cursor-not-allowed disabled:opacity-50'
const SIZE: Record<ButtonSize, string> = { md: 'h-9 px-3.5 text-sm', sm: 'h-7 px-2.5 text-xs' }
const VARIANT: Record<ButtonVariant, string> = {
  primary: 'bg-brand-600 text-brand-contrast hover:bg-brand-700',
  secondary: 'border border-line bg-canvas text-fg hover:bg-surface',
  danger: 'border border-line bg-canvas text-status-denied-fg hover:bg-status-denied-bg',
  ghost: 'text-fg hover:bg-surface',
  link: 'text-brand-600 underline-offset-2 hover:underline',
  // On the dark navigation bar: ink roles, and a focus ring that is light on bg-ink in both themes.
  ink: 'text-ink-muted hover:bg-ink-raised hover:text-ink-fg focus-visible:outline-ink-fg',
  // Inherits the surrounding text colour (a toast's Dismiss): no fill, underline on hover.
  bare: 'text-current underline-offset-2 hover:underline',
}

export function buttonClass(variant: ButtonVariant = 'secondary', size: ButtonSize = 'md', extra = ''): string {
  const sizing = variant === 'link' || variant === 'bare' ? 'text-sm' : SIZE[size]
  return [BASE, sizing, VARIANT[variant], extra].filter(Boolean).join(' ')
}

export const Button = forwardRef<HTMLButtonElement, ButtonHTMLAttributes<HTMLButtonElement> & {
  variant?: ButtonVariant
  size?: ButtonSize
  disabledReason?: string
}>(function Button({ variant, size, disabledReason, className, type = 'button', disabled, title, 'aria-describedby': describedBy, children, ...rest }, ref) {
  const reasonId = useId()
  const describedByAll = [describedBy, disabledReason ? reasonId : undefined].filter(Boolean).join(' ') || undefined
  return (
    <>
      <button
        {...rest}
        ref={ref}
        type={type}
        disabled={disabled || !!disabledReason}
        title={disabledReason ?? title}
        aria-describedby={describedByAll}
        className={buttonClass(variant, size, className)}
      >
        {children}
      </button>
      {disabledReason && <span id={reasonId} className="sr-only">{disabledReason}</span>}
    </>
  )
})

export function LinkButton({ variant, size, className, ...rest }: LinkProps & { variant?: ButtonVariant; size?: ButtonSize }) {
  return <Link {...rest} className={buttonClass(variant, size, className)} />
}
