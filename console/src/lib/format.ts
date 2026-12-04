/** Shown wherever a value is missing or cannot be read. Unknown is never zero or blank. */
export const UNKNOWN_TIME = 'unknown'

/** The local date and time of an ISO timestamp, or "unknown" when it is missing or unparseable. */
export function formatTime(iso: string | null | undefined): string {
  if (!iso) return UNKNOWN_TIME
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? UNKNOWN_TIME : d.toLocaleString()
}

/** The same instant as an ISO UTC string (for a title), or undefined when it is missing or unparseable. */
export function isoTime(iso: string | null | undefined): string | undefined {
  if (!iso) return undefined
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString()
}
