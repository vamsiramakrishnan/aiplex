import { Fragment, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { exportAuditNDJSON, listAuditEvents, type AuditEvent, type AuditFilter } from '../api/audit'
import { ErrorNotice } from '../components/Forbidden'
import { useToast } from '../components/Toast'
import { useAccess } from '../hooks/useAccess'

const RESOURCE_KINDS = [
  '',
  'access-point',
  'budget',
  'model-surface',
  'tool-connection',
  'agent-connection',
  'hook-policy',
  'alert-webhook',
  'model-price',
  'role-binding',
  'tenant',
  'user-provider',
  'agent-identity',
  'quota-policy',
]

function statusTone(code: number): string {
  if (code >= 500) return 'bg-status-denied-bg text-status-denied-fg'
  if (code >= 400) return 'bg-status-warning-bg text-status-warning-fg'
  return 'bg-status-ok-bg text-status-ok-fg'
}

export default function AuditLog() {
  const access = useAccess()
  const toast = useToast()
  const [filter, setFilter] = useState<AuditFilter>({ limit: 50 })
  const [cursors, setCursors] = useState<string[]>([])
  const [expanded, setExpanded] = useState<string | null>(null)
  const [exporting, setExporting] = useState(false)

  const query = useQuery({
    queryKey: ['audit-events', filter],
    queryFn: () => listAuditEvents(filter),
    retry: false,
  })

  async function handleExport() {
    setExporting(true)
    try {
      const ndjson = await exportAuditNDJSON({ ...filter, cursor: undefined, limit: undefined })
      const blob = new Blob([ndjson], { type: 'application/x-ndjson' })
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = `aiplex-audit-${new Date().toISOString().slice(0, 10)}.ndjson`
      a.click()
      URL.revokeObjectURL(url)
      toast.success('Exported SIEM audit log (NDJSON).')
    } catch (err) {
      toast.error(err instanceof Error ? err.message : 'SIEM export failed.')
    } finally {
      setExporting(false)
    }
  }

  function nextPage(cursor: string) {
    setCursors((prev) => [...prev, filter.cursor ?? ''])
    setFilter((f) => ({ ...f, cursor }))
  }

  function prevPage() {
    setCursors((prev) => {
      const copy = [...prev]
      const last = copy.pop()
      setFilter((f) => ({ ...f, cursor: last || undefined }))
      return copy
    })
  }

  const events: AuditEvent[] = query.data?.events ?? []

  return (
    <div className="space-y-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="space-y-1">
          <h1 className="text-2xl font-bold tracking-tight">Audit log</h1>
          <p className="text-sm text-gray-600 dark:text-gray-400">
            Persistent, content-free record of control-plane mutations bound to verified principal, tenant, request ID, and W3C trace ID. Secrets and prompt payloads are never logged.
          </p>
        </div>
        {access.isAdmin && (
          <button
            type="button"
            disabled={exporting}
            onClick={handleExport}
            className="rounded-lg border border-gray-300 dark:border-gray-700 bg-white dark:bg-gray-900 px-3.5 py-2 text-sm font-medium hover:bg-gray-50 dark:hover:bg-gray-800 disabled:opacity-60"
          >
            {exporting ? 'Exporting…' : 'Export SIEM NDJSON'}
          </button>
        )}
      </header>

      {/* Filters */}
      <section aria-label="Audit filters" className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-4 flex flex-wrap items-end gap-3">
        <div>
          <label htmlFor="audit-kind" className="block text-xs font-medium text-gray-600 dark:text-gray-400 mb-1">Resource kind</label>
          <select
            id="audit-kind"
            value={filter.resource_kind ?? ''}
            onChange={(e) => { setCursors([]); setFilter((f) => ({ ...f, resource_kind: e.target.value || undefined, cursor: undefined })) }}
            className="rounded-lg border border-gray-300 dark:border-gray-700 bg-white dark:bg-gray-900 px-2.5 py-1.5 text-sm"
          >
            {RESOURCE_KINDS.map((k) => <option key={k || 'all'} value={k}>{k || 'All resources'}</option>)}
          </select>
        </div>
        <div>
          <label htmlFor="audit-action" className="block text-xs font-medium text-gray-600 dark:text-gray-400 mb-1">Action</label>
          <select
            id="audit-action"
            value={filter.action ?? ''}
            onChange={(e) => { setCursors([]); setFilter((f) => ({ ...f, action: e.target.value || undefined, cursor: undefined })) }}
            className="rounded-lg border border-gray-300 dark:border-gray-700 bg-white dark:bg-gray-900 px-2.5 py-1.5 text-sm"
          >
            <option value="">All actions</option>
            <option value="create">create</option>
            <option value="upsert">upsert</option>
            <option value="update">update</option>
            <option value="delete">delete</option>
          </select>
        </div>
        <div className="flex-1 min-w-[200px]">
          <label htmlFor="audit-q" className="block text-xs font-medium text-gray-600 dark:text-gray-400 mb-1">Search path, resource, or principal</label>
          <input
            id="audit-q"
            type="search"
            value={filter.q ?? ''}
            onChange={(e) => { setCursors([]); setFilter((f) => ({ ...f, q: e.target.value || undefined, cursor: undefined })) }}
            placeholder="/api/v1/budgets or principal…"
            className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm"
          />
        </div>
        <button
          type="button"
          onClick={() => query.refetch()}
          className="rounded-lg border border-gray-300 dark:border-gray-700 px-3 py-1.5 text-sm hover:bg-gray-50 dark:hover:bg-gray-800"
        >
          Refresh
        </button>
      </section>

      {query.isError && <ErrorNotice error={query.error} need="operator" what="audit log" onRetry={() => query.refetch()} />}

      <section className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 overflow-hidden">
        {query.isLoading ? (
          <p role="status" className="p-6 text-sm text-gray-500">Loading audit events…</p>
        ) : events.length === 0 ? (
          <p className="p-6 text-sm text-gray-500">No control-plane mutations recorded yet for this filter.</p>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-sm">
              <thead className="border-b border-gray-200 dark:border-gray-800 bg-gray-50 dark:bg-gray-950/50 text-xs font-medium text-gray-500 dark:text-gray-400">
                <tr>
                  <th className="px-4 py-2.5">Time (UTC)</th>
                  <th className="px-4 py-2.5">Action</th>
                  <th className="px-4 py-2.5">Resource</th>
                  <th className="px-4 py-2.5">Principal</th>
                  <th className="px-4 py-2.5">Status</th>
                  <th className="px-4 py-2.5 text-right">Duration</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-gray-200 dark:divide-gray-800">
                {events.map((ev) => {
                  const isOpen = expanded === ev.id
                  return (
                    <Fragment key={ev.id}>
                      <tr
                        onClick={() => setExpanded(isOpen ? null : ev.id)}
                        className="cursor-pointer hover:bg-gray-50 dark:hover:bg-gray-800/40"
                      >
                        <td className="px-4 py-2.5 font-mono text-xs text-gray-600 dark:text-gray-400 whitespace-nowrap tabular-nums">
                          {ev.timestamp.replace('T', ' ').slice(0, 19)}
                        </td>
                        <td className="px-4 py-2.5">
                          <span className="font-mono text-xs font-medium">{ev.method}</span>
                          <span className="ml-1.5 text-xs text-gray-500">{ev.action}</span>
                        </td>
                        <td className="px-4 py-2.5">
                          <span className="text-xs font-medium text-gray-900 dark:text-gray-100">{ev.resource_kind}</span>
                          {ev.resource_id && <code className="ml-1.5 font-mono text-xs text-gray-500">{ev.resource_id}</code>}
                        </td>
                        <td className="px-4 py-2.5 font-mono text-xs text-gray-700 dark:text-gray-300 max-w-[200px] truncate" title={ev.principal_id}>
                          {ev.principal_id}
                        </td>
                        <td className="px-4 py-2.5">
                          <span className={`inline-flex rounded-full px-2 py-0.5 text-xs font-medium tabular-nums ${statusTone(ev.status_code)}`}>
                            {ev.status_code}
                          </span>
                        </td>
                        <td className="px-4 py-2.5 text-right font-mono text-xs tabular-nums text-gray-500">
                          {ev.duration_ms} ms
                        </td>
                      </tr>
                      {isOpen && (
                        <tr className="bg-gray-50/70 dark:bg-gray-950/60">
                          <td colSpan={6} className="px-4 py-3 text-xs font-mono space-y-1 text-gray-600 dark:text-gray-400">
                            <div><span className="text-gray-400">path:</span> {ev.path}</div>
                            <div><span className="text-gray-400">tenant_id:</span> {ev.tenant_id} · <span className="text-gray-400">audit_id:</span> {ev.id}</div>
                            <div><span className="text-gray-400">request_id:</span> {ev.request_id || '—'} · <span className="text-gray-400">trace_id:</span> {ev.trace_id || '—'}</div>
                            {ev.actor_id && <div><span className="text-gray-400">actor_id:</span> {ev.actor_id}</div>}
                          </td>
                        </tr>
                      )}
                    </Fragment>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
        <div className="flex items-center justify-between border-t border-gray-200 dark:border-gray-800 px-4 py-2.5 text-xs text-gray-500">
          <span>Showing {events.length} event(s)</span>
          <div className="flex gap-2">
            {cursors.length > 0 && (
              <button type="button" onClick={prevPage} className="rounded border border-gray-300 dark:border-gray-700 px-2.5 py-1 hover:bg-gray-50 dark:hover:bg-gray-800">Newer</button>
            )}
            {query.data?.next_cursor && (
              <button type="button" onClick={() => nextPage(query.data!.next_cursor!)} className="rounded border border-gray-300 dark:border-gray-700 px-2.5 py-1 hover:bg-gray-50 dark:hover:bg-gray-800">Older</button>
            )}
          </div>
        </div>
      </section>
    </div>
  )
}
