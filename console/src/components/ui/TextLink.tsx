import type { AnchorHTMLAttributes } from 'react'
import { Link } from 'react-router-dom'
import type { LinkProps } from 'react-router-dom'

export const textLinkClass = 'text-brand-600 underline-offset-2 hover:underline'

/** The one inline link. Give `to` for a route in the Console, or `href` for an external address (it opens in the same tab with rel="noreferrer"). */
export function TextLink(props: (LinkProps & { href?: never }) | (AnchorHTMLAttributes<HTMLAnchorElement> & { to?: never; href: string })) {
  const { className, ...rest } = props
  const cls = textLinkClass + (className ? ' ' + className : '')
  if ('to' in rest && rest.to !== undefined) return <Link {...(rest as LinkProps)} className={cls} />
  return <a rel="noreferrer" {...(rest as AnchorHTMLAttributes<HTMLAnchorElement>)} className={cls} />
}
