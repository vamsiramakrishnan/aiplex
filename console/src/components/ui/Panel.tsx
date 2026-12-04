import type { ReactNode } from 'react'

export function Panel({ children, padding = 'md', className, as: Tag = 'div' }: {
  children: ReactNode
  padding?: 'md' | 'lg' | 'none'
  className?: string
  as?: 'div' | 'section'
}) {
  const cls = 'rounded-md border border-line bg-canvas' + (padding === 'none' ? '' : padding === 'lg' ? ' p-8' : ' p-4') + (className ? ' ' + className : '')
  return <Tag className={cls}>{children}</Tag>
}
