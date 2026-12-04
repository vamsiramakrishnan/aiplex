import { formatTime, isoTime } from '../../lib/format'

/** A timestamp in local date and time, with the ISO UTC value in `title`. Missing or unparseable reads "unknown". */
export function Time({ value }: { value: string | null | undefined }) {
  const iso = isoTime(value)
  if (!iso) return <span>{formatTime(value)}</span>
  return <time dateTime={iso} title={iso}>{formatTime(value)}</time>
}
