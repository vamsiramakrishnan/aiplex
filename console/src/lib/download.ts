/** Offers text as a file download. Returns false when the browser cannot (no object URLs), so the caller can say so. */
export function downloadText(content: string, filename: string, type = 'application/json;charset=utf-8'): boolean {
  if (typeof URL.createObjectURL !== 'function' || typeof document === 'undefined') return false
  const href = URL.createObjectURL(new Blob([content], { type }))
  const link = document.createElement('a')
  link.href = href
  link.download = filename
  document.body.appendChild(link)
  link.click()
  document.body.removeChild(link)
  URL.revokeObjectURL?.(href)
  return true
}
