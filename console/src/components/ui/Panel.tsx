import type { ReactNode } from 'react'

export function Panel({ children, padding = 'md', className, as: Tag = 'div' }: {
  children: ReactNode
  padding?: 'md' | 'none'
  className?: string
  as?: 'div' | 'section'
}) {
  const cls = 'rounded-md border border-line bg-canvas' + (padding === 'none' ? '' : ' p-4') + (className ? ' ' + className : '')
  return <Tag className={cls}>{children}</Tag>
}
