import { useId } from 'react'
import { inputClass } from './Field'

/** The one search box, placed above the list it filters. The caller hides it when the list is empty. */
export function SearchField({ label, value, onChange, placeholder, className }: {
  label: string
  value: string
  onChange: (value: string) => void
  placeholder?: string
  className?: string
}) {
  const id = useId()
  return (
    <div className={'max-w-sm space-y-1.5 ' + (className ?? '')}>
      <label htmlFor={id} className="block text-sm font-medium text-fg">{label}</label>
      <input id={id} type="search" value={value} placeholder={placeholder} onChange={(e) => onChange(e.target.value)} className={inputClass} />
    </div>
  )
}
