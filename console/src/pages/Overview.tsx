import { useId, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { useQueries, useQuery } from '@tanstack/react-query'
import {
  SINCE_PRESETS,
  SUBJECT_KINDS,
  firstTabWithRows,
  listAllOverviewAccessPoints,
  listSubjects,
  type SincePreset,
  type SubjectKind,
} from '../api/overview'
import { listTenants } from '../api/tenants'
import AccessPointStrip from '../components/AccessPointStrip'
import SubjectDetailPanel from '../components/SubjectDetailPanel'
import SubjectsPanel from '../components/SubjectsPanel'
import { useAccess } from '../hooks/useAccess'
import Home from './Home'

const TAB_LABEL: Record<SubjectKind, string> = { agent: 'Agents', user: 'Users', client: 'Clients' }

/** Landing page: single-pane-of-glass command center for single- & multi-tenant AIPlex systems. */
export default function Overview() {
  const access = useAccess()
  return access.isOperator ? <OperatorOverview /> : <Home />
}

function OperatorOverview() {
  const uid = useId()
  const access = useAccess()
  const [chosen, setChosen] = useState<SubjectKind | null>(null)
  const [since, setSince] = useState<SincePreset>('24h')

  // Open on the first tab that has rows (Users, Agents, Clients). The queries
  // share their cache keys with SubjectsPanel, so the chosen tab renders from
  // cache; until they answer the panel says it is loading rather than flashing
  // an empty tab. A failed query counts as no rows; the tab shows its own error.
  const probes = useQueries({
    queries: SUBJECT_KINDS.map((k) => ({
      queryKey: ['overview-subjects', k, since, ''],
      queryFn: () => listSubjects(k, since, ''),
      retry: false,
    })),
  })
  const counts = Object.fromEntries(
    SUBJECT_KINDS.map((k, i) => [k, probes[i].isError ? 0 : probes[i].data?.subjects.length]),
  ) as Partial<Record<SubjectKind, number | undefined>>

  const apOverviewQuery = useQuery({
    queryKey: ['overview-access-point-list'],
    queryFn: listAllOverviewAccessPoints,
    retry: false,
  })

  const tenantsQuery = useQuery({
    queryKey: ['overview-tenants-fleet'],
    queryFn: listTenants,
    enabled: access.isAdmin && access.isDeploymentScoped && access.tenancyMode === 'multi',
    retry: false,
  })

  // Decide once per range: the chosen tab's own query refetching must not flip the answer back to "loading".
  const decided = useRef<{ since: string; kind: SubjectKind } | null>(null)
  const computed = firstTabWithRows(counts)
  if (computed && decided.current?.since !== since) decided.current = { since, kind: computed }
  const kind: SubjectKind | null = chosen ?? (decided.current?.since === since ? decided.current.kind : null)
  const [open, setOpen] = useState<{ kind: SubjectKind; id: string } | null>(null)

  // Derive honest single-pane KPI metrics without ever coercing unknown cost/usage to zero.
  const toNum = (v: number | string | null | undefined): number => {
    const n = typeof v === 'number' ? v : typeof v === 'string' ? Number(v) : 0
    return Number.isFinite(n) ? n : 0
  }
  const allLoadedSubjects = probes.flatMap((p) => p.data?.subjects ?? [])
  const probesReady = probes.every((p) => !p.isLoading)
  const totalCallers = allLoadedSubjects.length
  const totalRequests = allLoadedSubjects.reduce((sum, s) => sum + toNum(s.usage?.requests), 0)
  const totalDenied = allLoadedSubjects.reduce((sum, s) => sum + toNum(s.usage?.denied), 0)
  const totalErrors = allLoadedSubjects.reduce((sum, s) => sum + toNum(s.usage?.errors), 0)
  const unpricedRecords = allLoadedSubjects.reduce((sum, s) => sum + toNum(s.usage?.unknown_cost_records), 0)

  const apRows = apOverviewQuery.data ?? []
  const uncoveredAPs = apRows.filter((r) => r.quota_coverage?.state === 'uncovered')
  const coveredAPs = apRows.filter((r) => r.quota_coverage?.state === 'covered')

  const attentionItems: Array<{ tone: 'warning' | 'denied'; text: string; to: string; cta: string }> = []
  if (uncoveredAPs.length > 0) {
    attentionItems.push({
      tone: 'warning',
      text: `${uncoveredAPs.length} access point${uncoveredAPs.length === 1 ? '' : 's'} without active quota coverage (${uncoveredAPs.slice(0, 3).map((a) => a.id).join(', ')}).`,
      to: '/access-points',
      cta: 'Review coverage',
    })
  }
  if (unpricedRecords > 0) {
    attentionItems.push({
      tone: 'warning',
      text: `${unpricedRecords} usage record${unpricedRecords === 1 ? '' : 's'} in this window have unknown cost.`,
      to: '/usage',
      cta: 'Import prices',
    })
  }
  if (totalDenied > 0) {
    attentionItems.push({
      tone: 'denied',
      text: `${totalDenied} request${totalDenied === 1 ? '' : 's'} denied in this window across tracked callers.`,
      to: '/audit',
      cta: 'Inspect audit log',
    })
  }

  return (
    <div className="space-y-6">
      <header className="flex flex-wrap items-end justify-between gap-3">
        <div className="space-y-1">
          <div className="flex flex-wrap items-center gap-2.5">
            <h1 className="text-2xl font-bold tracking-tight">Overview</h1>
            {access.tenantId && (
              <span className="rounded-md border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 px-2 py-0.5 text-xs font-mono text-gray-600 dark:text-gray-300">
                {access.tenancyMode === 'multi' ? `Multi-tenant · ${access.tenantId}` : `Tenant · ${access.tenantId}`}
              </span>
            )}
          </div>
          <p className="text-sm text-gray-600 dark:text-gray-400">
            Single pane of glass across caller identities, access points, quota coverage, and recorded usage.
          </p>
        </div>
        <div className="flex items-end gap-3">
          <div>
            <label htmlFor={`${uid}-since`} className="block text-xs text-gray-600 dark:text-gray-400 mb-1">Time range</label>
            <select
              id={`${uid}-since`}
              value={since}
              onChange={(e) => setSince(e.target.value as SincePreset)}
              className="rounded-lg border border-gray-300 bg-white dark:bg-gray-900 px-2.5 py-1.5 text-sm dark:border-gray-700"
            >
              {SINCE_PRESETS.map((p) => <option key={p.id} value={p.id}>{p.label}</option>)}
            </select>
          </div>
        </div>
      </header>

      {/* Executive KPI Strip */}
      <section aria-label="Control plane summary" className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3.5">
        <div className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-4">
          <p className="text-xs font-medium text-gray-500 dark:text-gray-400">Tracked callers</p>
          <p className="mt-1 text-2xl font-semibold tabular-nums">{probesReady ? totalCallers.toLocaleString() : '—'}</p>
          <p className="mt-1 text-xs text-gray-500 dark:text-gray-400 tabular-nums">
            {counts.agent ?? '—'} agents · {counts.user ?? '—'} users · {counts.client ?? '—'} clients
          </p>
        </div>
        <div className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-4">
          <p className="text-xs font-medium text-gray-500 dark:text-gray-400">Access points</p>
          <p className="mt-1 text-2xl font-semibold tabular-nums">{apOverviewQuery.isLoading ? '—' : apRows.length}</p>
          <p className="mt-1 text-xs text-gray-500 dark:text-gray-400 tabular-nums">
            {coveredAPs.length} covered · {uncoveredAPs.length} uncovered
          </p>
        </div>
        <div className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-4">
          <p className="text-xs font-medium text-gray-500 dark:text-gray-400">Managed traffic ({since})</p>
          <p className="mt-1 text-2xl font-semibold tabular-nums">{probesReady ? totalRequests.toLocaleString() : '—'}</p>
          <p className="mt-1 text-xs text-gray-500 dark:text-gray-400 tabular-nums">
            {totalDenied} denied · {totalErrors} errors
          </p>
        </div>
        <div className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-4">
          <p className="text-xs font-medium text-gray-500 dark:text-gray-400">Cost completeness</p>
          <p className="mt-1 text-2xl font-semibold tabular-nums">
            {!probesReady ? '—' : unpricedRecords === 0 ? 'Complete' : `${unpricedRecords} unknown`}
          </p>
          <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">
            {access.platform?.storage_backend ? `Store: ${access.platform.storage_backend}` : 'Unknown cost never shown as $0'}
          </p>
        </div>
      </section>

      {/* Actionable Attention Queue */}
      {attentionItems.length > 0 && (
        <section aria-label="Attention queue" className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 divide-y divide-gray-200 dark:divide-gray-800">
          {attentionItems.map((item, idx) => (
            <div key={idx} className="flex flex-wrap items-center justify-between gap-2 px-4 py-2.5 text-xs">
              <div className="flex items-center gap-2">
                <span className={`inline-block w-2 h-2 rounded-full shrink-0 ${item.tone === 'denied' ? 'bg-status-denied-fg' : 'bg-status-warning-fg'}`} aria-hidden="true" />
                <span className="text-gray-700 dark:text-gray-300">{item.text}</span>
              </div>
              <Link to={item.to} className="font-medium text-brand-600 hover:underline shrink-0">{item.cta} →</Link>
            </div>
          ))}
        </section>
      )}

      {/* Multi-Tenant Fleet Strip (visible to deployment-scoped admins in multi-tenant mode) */}
      {tenantsQuery.data && tenantsQuery.data.tenants.length > 1 && (
        <section aria-label="Multi-tenant fleet" className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-4 space-y-3">
          <div className="flex items-center justify-between gap-2">
            <div>
              <h2 className="text-sm font-semibold">Multi-tenant fleet ({tenantsQuery.data.tenants.length})</h2>
              <p className="text-xs text-gray-500">Registered tenants and 24h traffic across this deployment.</p>
            </div>
            <Link to="/tenants" className="text-xs font-medium text-brand-600 hover:underline">Manage tenants →</Link>
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-2.5">
            {tenantsQuery.data.tenants.slice(0, 8).map((t) => (
              <Link
                key={t.id}
                to="/tenants"
                className="rounded-lg border border-gray-200 dark:border-gray-800 bg-gray-50/70 dark:bg-gray-950/50 p-3 hover:border-brand-500 transition-colors"
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-semibold truncate">{t.spec.display_name || t.id}</span>
                  <span className={`rounded-full px-1.5 py-0.5 text-[10px] font-medium ${t.spec.status === 'suspended' ? 'bg-status-denied-bg text-status-denied-fg' : 'bg-status-ok-bg text-status-ok-fg'}`}>
                    {t.spec.status || 'active'}
                  </span>
                </div>
                <p className="mt-1 font-mono text-[11px] text-gray-500 truncate">{t.id} · {t.spec.isolation_tier}</p>
                <p className="mt-1.5 text-xs text-gray-600 dark:text-gray-400 tabular-nums">
                  {t.counts.access_points} APs · {t.usage_24h ? `${t.usage_24h.requests.toLocaleString()} reqs/24h` : '—'}
                </p>
              </Link>
            ))}
          </div>
        </section>
      )}

      {/* Quick Launchpad */}
      <section aria-label="Quick operations" className="flex flex-wrap items-center gap-2 text-xs">
        <span className="text-gray-500 dark:text-gray-400 font-medium mr-1">Quick studios:</span>
        <Link to="/integrations?tab=mdm" className="rounded-lg border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 px-3 py-1.5 font-medium hover:border-brand-500 transition-colors">MDM Fleet Export</Link>
        <Link to="/integrations?tab=envoylite" className="rounded-lg border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 px-3 py-1.5 font-medium hover:border-brand-500 transition-colors">EnvoyLite Edge</Link>
        <Link to="/integrations?tab=wif" className="rounded-lg border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 px-3 py-1.5 font-medium hover:border-brand-500 transition-colors">WIF &amp; IAP Setup</Link>
        <Link to="/alerts" className="rounded-lg border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 px-3 py-1.5 font-medium hover:border-brand-500 transition-colors">Budget Webhooks</Link>
        <Link to="/audit" className="rounded-lg border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 px-3 py-1.5 font-medium hover:border-brand-500 transition-colors">Audit &amp; SIEM</Link>
      </section>

      {/* Callers Matrix */}
      <section aria-label="Callers" className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-5 space-y-4">
        <div role="tablist" aria-label="Caller kind" className="flex gap-6 border-b border-gray-200 dark:border-gray-800">
          {SUBJECT_KINDS.map((k) => (
            <button
              key={k}
              role="tab"
              id={`${uid}-tab-${k}`}
              aria-selected={kind === k}
              aria-controls={`${uid}-panel`}
              type="button"
              onClick={() => { setChosen(k); setOpen(null) }}
              className={`border-b-2 px-1 pb-2.5 text-sm transition-colors ${kind === k ? 'border-brand-600 font-medium text-gray-900 dark:text-white' : 'border-transparent text-gray-600 dark:text-gray-400 hover:text-gray-900 dark:hover:text-gray-200'}`}
            >
              {TAB_LABEL[k]}
            </button>
          ))}
        </div>
        <div role="tabpanel" id={`${uid}-panel`} aria-labelledby={kind ? `${uid}-tab-${kind}` : undefined} className="space-y-4">
          {kind === null ? <p role="status">Loading callers…</p> : <SubjectsPanel kind={kind} since={since} onOpen={(s) => setOpen({ kind: s.kind, id: s.id })} />}
          {open && <SubjectDetailPanel key={`${open.kind}:${open.id}`} kind={open.kind} id={open.id} since={since} onClose={() => setOpen(null)} />}
        </div>
      </section>

      <AccessPointStrip />
    </div>
  )
}
