import { Fragment, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { exportAuditNDJSON, getAuditCheckpoint, listAuditEvents, type AuditEvent, type AuditFilter } from '../api/audit'
import { parseAuditExportNDJSON } from '../api/auditExport'
import { describeApiError } from '../api/errors'
import { ErrorNotice } from '../components/Forbidden'
import {
  Button, Code, CopyButton, DescriptionList, EmptyState, Field, FilterBar, Loading, Page, PageHeader, Panel, Section,
  Notice, Pager, StatusBadge, Table, Td, Th, Time, inputClass, selectClass, type Tone,
  ReloadButton,
} from '../components/ui'
import { useAccess } from '../hooks/useAccess'
import ShortId from '../components/ShortId'

/** The resource kinds and action verbs the server records (pkg/audit ClassifyMutation); the filter matches them exactly. */
export const RESOURCE_KINDS = [
  'access_point', 'access_policy', 'agent', 'agent_connection', 'agent_identity', 'alert_webhook', 'budget',
  'client_destination', 'client_registration', 'consent', 'delegation', 'deployment_intent', 'deployment_plan',
  'deployment_provider', 'elevation_request', 'envoylite_bundle', 'execution_run', 'hook_policy',
  'iam_validation', 'instance', 'llm_provider', 'llm_route', 'llm_usage', 'mdm_bundle', 'memory_namespace',
  'model_price', 'model_surface', 'native_governance_binding', 'native_governance_plan', 'network_profile',
  'oauth_profile', 'oidc_discovery', 'policy_denial', 'price_catalog', 'quota', 'quota_loan', 'quota_policy',
  'quota_reconciliation', 'role_binding', 'shared_agent', 'skill', 'skill_invocation', 'tenant', 'token_hook',
  'tool_authorization', 'tool_connection', 'tool_oauth_registration', 'usage_backfill', 'usage_feedback',
  'user_identity_provider', 'user_scopes', 'workspace_attestation',
]
export const ACTIONS = [
  'create', 'upsert', 'update', 'delete', 'test', 'verify', 'plan', 'preview', 'validate', 'render', 'import',
  'purge', 'return', 'apply', 'approve', 'deny', 'revoke', 'explain', 'project', 'execute', 'observe',
  'invalidate', 'redrive', 'reconcile', 'cancel', 'signal', 'compensate', 'compact', 'feedback',
]
const WORDS: Record<string, string> = { llm: 'LLM', mdm: 'MDM' }
const kindLabel = (k: string) => {
  const words = k.split('_').map((w) => WORDS[w] ?? w)
  const text = words.join(' ')
  return text.charAt(0).toUpperCase() + text.slice(1)
}

function codeTone(code: number): Tone {
  if (code >= 500) return 'denied'
  if (code >= 400) return 'warning'
  return 'ok'
}

export default function AuditLog() {
  const access = useAccess()
  const [filter, setFilter] = useState<AuditFilter>({ limit: 50 })
  const [cursors, setCursors] = useState<string[]>([])
  const [expanded, setExpanded] = useState<string | null>(null)
  const [exporting, setExporting] = useState(false)
  const [exportResult, setExportResult] = useState<{ tone: Tone; text: string } | null>(null)

  const query = useQuery({
    queryKey: ['audit-events', filter],
    queryFn: () => listAuditEvents(filter),
    retry: false,
  })

  const checkpointQuery = useQuery({
    queryKey: ['audit-checkpoint'],
    queryFn: () => (typeof getAuditCheckpoint === 'function' ? getAuditCheckpoint() : Promise.resolve(null)),
    retry: false,
  })

  async function handleExport() {
    setExporting(true)
    setExportResult(null)
    try {
      const ndjson = await exportAuditNDJSON({ ...filter, cursor: undefined, limit: undefined })
      const parsed = parseAuditExportNDJSON(ndjson)
      if (parsed.status === 'error') {
        const detail = parsed.trailer?.error || 'audit store read failed'
        const cursorHint = parsed.trailer?.next_cursor ? ` (resume cursor: ${parsed.trailer.next_cursor})` : ''
        setExportResult({
          tone: 'denied',
          text: `SIEM audit export failed after ${parsed.trailer?.events ?? parsed.events.length} event(s): ${detail}${cursorHint}.`,
        })
        return
      }
      const blob = new Blob([ndjson], { type: 'application/x-ndjson' })
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = `aiplex-audit-${new Date().toISOString().slice(0, 10)}.ndjson`
      a.click()
      URL.revokeObjectURL(url)
      if (parsed.status === 'truncated' && parsed.trailer) {
        const cursorHint = parsed.trailer.next_cursor ? ` Resume from cursor ${parsed.trailer.next_cursor}.` : ''
        setExportResult({
          tone: 'warning',
          text: `SIEM audit export truncated at ${parsed.trailer.events} event(s); the download is partial.${cursorHint}`,
        })
      } else if (parsed.status === 'complete' && parsed.trailer) {
        setExportResult({
          tone: 'ok',
          text: `Exported ${parsed.trailer.events} SIEM audit event(s) (NDJSON, complete).`,
        })
      } else {
        setExportResult({
          tone: 'warning',
          text: `Exported ${parsed.events.length} SIEM audit event(s) (NDJSON), without a completion trailer to confirm completeness.`,
        })
      }
    } catch (err) {
      setExportResult({ tone: 'denied', text: describeApiError(err, { action: 'export audit log' }).summary })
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
    <Page>
      <PageHeader
        title="Audit log"
        description="A content-free record of control-plane changes, each tied to its principal, tenant, request ID and trace ID; secrets and prompts are never logged."
        actions={<>
          <ReloadButton onClick={() => { void query.refetch(); void checkpointQuery.refetch() }} fetching={query.isFetching || checkpointQuery.isFetching} />
          <Button variant="secondary" disabled={exporting} disabledReason={access.reason('admin')} onClick={handleExport}>
            {exporting ? 'Exporting…' : 'Export SIEM NDJSON'}
          </Button>
        </>}
      />

      {exportResult && <Notice tone={exportResult.tone} role={exportResult.tone === 'denied' ? 'alert' : 'status'}>{exportResult.text}</Notice>}

      <Section title="Signed checkpoint">
        {checkpointQuery.isError ? (
          <p className="text-sm text-muted">Signed checkpoint unavailable.</p>
        ) : !checkpointQuery.data ? (
          <p className="text-sm text-muted">No signed audit checkpoint reported.</p>
        ) : (
          <Panel className="space-y-3">
            <DescriptionList
              items={[
                { term: 'Tenant ID', detail: <Code>{checkpointQuery.data.tenant_id}</Code> },
                { term: 'Chain sequence', detail: <Code>{String(checkpointQuery.data.chain_seq)}</Code> },
                { term: 'Event count', detail: <Code>{String(checkpointQuery.data.event_count)}</Code> },
                {
                  term: 'Head hash',
                  detail: checkpointQuery.data.head_hash ? (
                    <span className="inline-flex flex-wrap items-center gap-2">
                      <Code>{checkpointQuery.data.head_hash}</Code>
                      <CopyButton text={checkpointQuery.data.head_hash} label="Copy head hash" />
                    </span>
                  ) : '—',
                },
                { term: 'Key ID', detail: checkpointQuery.data.key_id ? <Code>{checkpointQuery.data.key_id}</Code> : '—' },
                { term: 'Algorithm', detail: checkpointQuery.data.algorithm || '—' },
                { term: 'Signature', detail: checkpointQuery.data.signature ? <Code>{checkpointQuery.data.signature}</Code> : '—' },
                { term: 'Generated', detail: <Time value={checkpointQuery.data.generated_at} /> },
              ]}
            />
          </Panel>
        )}
      </Section>

      <FilterBar label="Audit filters">
        <Field label="Resource kind">
          {(control) => (
            <select {...control} value={filter.resource_kind ?? ''} className={selectClass}
              onChange={(e) => { setCursors([]); setFilter((f) => ({ ...f, resource_kind: e.target.value || undefined, cursor: undefined })) }}>
              <option value="">All resources</option>
              {RESOURCE_KINDS.map((k) => <option key={k} value={k}>{kindLabel(k)}</option>)}
            </select>
          )}
        </Field>
        <Field label="Action">
          {(control) => (
            <select {...control} value={filter.action ?? ''} className={selectClass}
              onChange={(e) => { setCursors([]); setFilter((f) => ({ ...f, action: e.target.value || undefined, cursor: undefined })) }}>
              <option value="">All actions</option>
              {ACTIONS.map((a) => <option key={a} value={a}>{a}</option>)}
            </select>
          )}
        </Field>
        <Field label="Search path, resource, or principal">
          {(control) => (
            <input {...control} type="search" value={filter.q ?? ''} placeholder="/api/v1/budgets or principal…" className={inputClass}
              onChange={(e) => { setCursors([]); setFilter((f) => ({ ...f, q: e.target.value || undefined, cursor: undefined })) }} />
          )}
        </Field>
      </FilterBar>

      <Section title="Events">
        {query.isError ? (
          <ErrorNotice error={query.error} need="operator" what="audit events" onRetry={() => void query.refetch()} />
        ) : !query.data ? (
          <Loading label="Loading audit events" />
        ) : events.length === 0 ? (
          // An empty page with a cursor is a scan that stopped early; the pager below continues it.
          <EmptyState>{query.data.next_cursor ? 'No events matched in the part of the log searched so far; choose Older to keep searching.' : cursors.length > 0 ? 'No older events match this filter.' : 'No control-plane changes are recorded for this filter.'}</EmptyState>
        ) : (
          <Table caption="Audit events">
            <thead>
              <tr>
                <Th>Time</Th>
                <Th>Action</Th>
                <Th>Resource</Th>
                <Th>Principal</Th>
                <Th>Status</Th>
                <Th align="right">Duration</Th>
              </tr>
            </thead>
            <tbody>
              {events.map((ev) => {
                const isOpen = expanded === ev.id
                const detailId = `audit-detail-${ev.id}`
                const details = [
                  { term: 'Path', detail: <Code>{ev.path}</Code> },
                  ...(ev.resource_id ? [{ term: 'Resource ID', detail: <Code>{ev.resource_id}</Code> }] : []),
                  ...(ev.canonical_uri ? [{ term: 'Canonical URI', detail: <Code>{ev.canonical_uri}</Code> }] : []),
                  ...(typeof ev.chain_seq === 'number' && ev.chain_seq > 0 ? [{ term: 'Chain sequence', detail: <Code>{String(ev.chain_seq)}</Code> }] : []),
                  ...(ev.entry_hash ? [{ term: 'Entry hash', detail: <Code>{ev.entry_hash}</Code> }] : []),
                  { term: 'Tenant ID', detail: <Code>{ev.tenant_id}</Code> },
                  { term: 'Audit ID', detail: <Code>{ev.id}</Code> },
                  { term: 'Request ID', detail: ev.request_id ? <Code>{ev.request_id}</Code> : 'unknown' },
                  { term: 'Trace ID', detail: ev.trace_id ? <Code>{ev.trace_id}</Code> : 'unknown' },
                  ...(ev.actor_id ? [{ term: 'Actor ID', detail: <Code>{ev.actor_id}</Code> }] : []),
                ]
                return (
                  <Fragment key={ev.id}>
                    <tr>
                      <Td className="whitespace-nowrap tabular-nums"><Time value={ev.timestamp} /></Td>
                      <Td>
                        <span className="font-mono text-xs font-medium">{ev.method}</span>
                        <span className="ml-1.5 text-muted">{ev.action}</span>
                      </Td>
                      <Td>
                        <Button variant="link" aria-expanded={isOpen} aria-controls={detailId} onClick={() => setExpanded(isOpen ? null : ev.id)}>{ev.resource_kind}</Button>
                        {ev.resource_id && <span className="ml-1.5"><Code nowrap><ShortId value={ev.resource_id} /></Code></span>}
                      </Td>
                      <Td mono><ShortId value={ev.principal_id} /></Td>
                      <Td><StatusBadge status={String(ev.status_code)} tone={codeTone(ev.status_code)} /></Td>
                      <Td numeric mono muted>{ev.duration_ms} ms</Td>
                    </tr>
                    {isOpen && (
                      <tr id={detailId}>
                        <Td colSpan={6} className="bg-surface">
                          <DescriptionList items={details} />
                        </Td>
                      </tr>
                    )}
                  </Fragment>
                )
              })}
            </tbody>
          </Table>
        )}
        {query.data && !query.isError && (
          <Pager
            page={cursors.length + 1}
            hasPrevious={cursors.length > 0}
            hasNext={!!query.data.next_cursor}
            previousLabel="Newer"
            nextLabel="Older"
            onPrevious={prevPage}
            onNext={() => nextPage(query.data!.next_cursor!)}
            disabled={query.isFetching}
            summary={events.length > 0 ? `${events.length} ${events.length === 1 ? 'event' : 'events'} on this page` : undefined}
          />
        )}
      </Section>
    </Page>
  )
}
