import type { AuditEvent } from './audit'

export type AuditExportStatus = 'complete' | 'truncated' | 'error'

export interface AuditExportTrailer {
  export_status: AuditExportStatus
  events: number
  next_cursor?: string
  error?: string
}

export interface ParsedAuditExport {
  events: AuditEvent[]
  trailer: AuditExportTrailer | null
  status: AuditExportStatus | 'unverified'
}

export function isAuditExportTrailer(value: unknown): value is AuditExportTrailer {
  if (!value || typeof value !== 'object') return false
  const rec = value as Record<string, unknown>
  return (
    (rec.export_status === 'complete' ||
      rec.export_status === 'truncated' ||
      rec.export_status === 'error') &&
    typeof rec.events === 'number'
  )
}

/**
 * Parses an `application/x-ndjson` audit export payload (events + trailing
 * `ExportTrailer` line matching `pkg/audit.WriteExportNDJSON`).
 */
export function parseAuditExportNDJSON(ndjson: string): ParsedAuditExport {
  const lines = ndjson
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter(Boolean)

  const events: AuditEvent[] = []
  let trailer: AuditExportTrailer | null = null

  for (const line of lines) {
    let parsed: unknown
    try {
      parsed = JSON.parse(line)
    } catch {
      throw new Error('Malformed NDJSON record in audit export.')
    }
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      throw new Error('Unexpected non-object NDJSON record in audit export.')
    }
    if (trailer) {
      throw new Error('Unexpected audit export record after completion trailer.')
    }
    const obj = parsed as Record<string, unknown>
    if ('export_status' in obj) {
      if (!isAuditExportTrailer(obj)) {
        throw new Error('Malformed completion trailer in audit export.')
      }
      trailer = {
        export_status: obj.export_status,
        events: obj.events,
        ...(typeof obj.next_cursor === 'string' && obj.next_cursor ? { next_cursor: obj.next_cursor } : {}),
        ...(typeof obj.error === 'string' && obj.error ? { error: obj.error } : {}),
      }
    } else {
      events.push(parsed as AuditEvent)
    }
  }

  return {
    events,
    trailer,
    status: trailer ? trailer.export_status : 'unverified',
  }
}
