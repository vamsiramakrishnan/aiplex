import type { AnchorHTMLAttributes } from 'react'
import { Link } from 'react-router-dom'
import type { LinkProps } from 'react-router-dom'

// Underlined at rest: colour alone does not tell a link from the text around it (WCAG 1.4.1, axe link-in-text-block).
export const textLinkClass = 'text-brand-600 underline underline-offset-2 hover:decoration-2'
/** For a link inside a Notice: the Notice's colour, underlined, so it reads in every tone. */
const INHERIT_CLASS = 'font-medium underline underline-offset-2'

type Tone = { tone?: 'brand' | 'inherit' }

/** The one inline link. Give `to` for a route in the Console, or `href` for an external address (it opens in the same tab with rel="noreferrer"). `tone="inherit"` takes the colour of the text around it (inside a Notice). */
export function TextLink(props: ((LinkProps & { href?: never }) | (AnchorHTMLAttributes<HTMLAnchorElement> & { to?: never; href: string })) & Tone) {
  const { className, tone, ...rest } = props
  const cls = (tone === 'inherit' ? INHERIT_CLASS : textLinkClass) + (className ? ' ' + className : '')
  if ('to' in rest && rest.to !== undefined) return <Link {...(rest as LinkProps)} className={cls} />
  return <a rel="noreferrer" {...(rest as AnchorHTMLAttributes<HTMLAnchorElement>)} className={cls} />
}
