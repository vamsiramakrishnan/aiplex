import { useMemo, useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  getMarketplaceAnalytics,
  listMarketplaceCatalog,
  policyPostureSummary,
  trustTierTone,
  type MarketplaceAnalyticsRow,
  type MarketplaceCatalogEntry,
  type MarketplacePlane,
  type MarketplaceVisibility,
  type TrustTier,
} from '../api/marketplace'
import { explainPolicy, type AccessPolicyExplainRequest, type AccessPolicyStackDecision } from '../api/policies'
import { describeApiError } from '../api/errors'
import { formatCount, formatTotal, presetSince, UNKNOWN, type CostTotal, type TimePreset } from '../api/usage'
import { ErrorNotice } from '../components/Forbidden'
import {
  Badge,
  Button,
  Code,
  DescriptionList,
  EmptyState,
  Field,
  FilterBar,
  Loading,
  Notice,
  Page,
  PageHeader,
  Panel,
  ReloadButton,
  SearchField,
  Section,
  StatusBadge,
  Table,
  Tabs,
  Td,
  Th,
  TimeRangeField,
  checkboxClass,
  inputClass,
  selectClass,
} from '../components/ui'
import { useAccess } from '../hooks/useAccess'
import { useAuth } from '../hooks/useAuth'

type MarketplaceTab = 'catalog' | 'analytics'

const PLANES: readonly { id: '' | MarketplacePlane; label: string }[] = [
  { id: '', label: 'All planes' },
  { id: 'model', label: 'Models' },
  { id: 'tool', label: 'Tools' },
  { id: 'skill', label: 'Skills' },
  { id: 'agent', label: 'Agents' },
  { id: 'memory', label: 'Memory' },
]

const TRUST_TIERS: readonly { id: '' | TrustTier; label: string }[] = [
  { id: '', label: 'Any trust tier' },
  { id: 'verified', label: 'Verified' },
  { id: 'trusted', label: 'Trusted' },
  { id: 'provisional', label: 'Provisional' },
  { id: 'unverified', label: 'Unverified' },
]

const VISIBILITIES: readonly { id: '' | MarketplaceVisibility; label: string }[] = [
  { id: '', label: 'Any visibility' },
  { id: 'private', label: 'Private' },
  { id: 'tenant', label: 'Tenant' },
  { id: 'shared', label: 'Shared' },
]

const ANALYTICS_PRESETS = ['1h', '24h', '7d', '30d', 'all'] as const satisfies readonly TimePreset[]

function formatOwner(entry: MarketplaceCatalogEntry): string {
  if (entry.owner?.principal_id) return entry.owner.principal_id
  if (entry.owner?.agent_id) return entry.owner.agent_id
  if (entry.owner?.group) return entry.owner.group
  return UNKNOWN
}

function formatScore(value: number | null | undefined): string {
  if (typeof value !== 'number' || !Number.isFinite(value)) return UNKNOWN
  return value.toFixed(2)
}

function formatRate(value: number | null | undefined): string {
  if (typeof value !== 'number' || !Number.isFinite(value)) return UNKNOWN
  return `${(value * 100).toFixed(1)}%`
}

function formatLatencyPair(p50: number | null | undefined, p95: number | null | undefined): string {
  const s50 = typeof p50 === 'number' && Number.isFinite(p50) ? `${p50} ms` : UNKNOWN
  const s95 = typeof p95 === 'number' && Number.isFinite(p95) ? `${p95} ms` : UNKNOWN
  return `${s50} / ${s95}`
}

function formatCostTotals(
  cost: readonly CostTotal[] | null | undefined,
  unknownCostCount: number,
  invocations: number,
): string {
  const parts: string[] = []
  if (Array.isArray(cost) && cost.length > 0) {
    for (const total of cost) {
      const basis = total.basis || 'unknown'
      const recs = typeof total.records === 'number' ? `, ${formatCount(total.records)} ${total.records === 1 ? 'record' : 'records'}` : ''
      parts.push(`${formatTotal(total)} (${basis}${recs})`)
    }
  }
  if (unknownCostCount > 0) {
    parts.push(parts.length > 0 ? `+ ${formatCount(unknownCostCount)} unpriced` : `${UNKNOWN} (${formatCount(unknownCostCount)} unpriced)`)
  }
  if (parts.length > 0) return parts.join(' · ')
  return invocations > 0 ? UNKNOWN : 'no recorded charges'
}

function buildExplainRequest(
  entry: MarketplaceCatalogEntry,
  caller: {
    principal?: string
    subject?: string
    groups_known: boolean
    groups: string[]
    roles: string[]
    scopes: string[]
    tenantId?: string
  },
): AccessPolicyExplainRequest {
  const plane = entry.plane === 'model' || entry.plane === 'tool' || entry.plane === 'skill' || entry.plane === 'agent' || entry.plane === 'memory'
    ? entry.plane
    : 'skill'
  const base: AccessPolicyExplainRequest = {
    input: {
      plane,
      caller: {
        principal: caller.principal,
        subject: caller.subject,
        kind: 'user',
        groups_known: caller.groups_known,
        groups: caller.groups,
        roles: caller.roles,
        scopes: caller.scopes,
      },
      request: caller.tenantId ? { tenant_id: caller.tenantId } : undefined,
    },
  }
  const hasMetrics = entry.sample_count !== undefined && entry.sample_count !== null
  const trustFacts = {
    available: true,
    verified: entry.trust_tier === 'verified',
    tier: entry.trust_tier,
    digest: entry.latest_digest,
    attested: entry.trust_tier === 'verified',
    quarantined: entry.trust_tier === 'quarantined',
    has_metrics: hasMetrics,
    deduplicated_uses: typeof entry.sample_count === 'number' ? entry.sample_count : 0,
    distinct_principals: typeof entry.distinct_principals === 'number' ? entry.distinct_principals : 0,
    distinct_non_owner_principals: 0,
    distinct_groups: entry.distinct_groups ?? undefined,
    trust_score: entry.trust_score ?? undefined,
  }
  if (plane === 'model') {
    base.input.model = { id: entry.id, surface_id: entry.id }
    base.input.surface = { id: entry.id }
  } else if (plane === 'tool') {
    base.input.tool = { connection_id: entry.id }
  } else if (plane === 'skill') {
    base.input.skill = {
      id: entry.id,
      name: entry.name,
      visibility: entry.visibility,
      trust: trustFacts,
    }
  } else if (plane === 'agent') {
    base.input.agent = {
      id: entry.id,
      name: entry.name,
      visibility: entry.visibility,
      trust: trustFacts,
    }
  } else if (plane === 'memory') {
    base.input.memory = {
      namespace: entry.id,
      visibility: entry.visibility,
    }
  }
  return base
}

function CatalogTab() {
  const access = useAccess()
  const auth = useAuth()
  const [plane, setPlane] = useState<'' | MarketplacePlane>('')
  const [q, setQ] = useState('')
  const [tag, setTag] = useState('')
  const [minTrustTier, setMinTrustTier] = useState<'' | TrustTier>('')
  const [visibility, setVisibility] = useState<'' | MarketplaceVisibility>('')
  const [includeUnadmitted, setIncludeUnadmitted] = useState(false)
  const [offset, setOffset] = useState(0)
  const limit = 25

  const [applied, setApplied] = useState({
    plane: '' as '' | MarketplacePlane,
    q: '',
    tag: '',
    min_trust_tier: '' as '' | TrustTier,
    visibility: '' as '' | MarketplaceVisibility,
    include_unadmitted: false,
  })
  const [selected, setSelected] = useState<MarketplaceCatalogEntry | null>(null)
  const [policyDecision, setPolicyDecision] = useState<{ entryKey: string; decision: AccessPolicyStackDecision } | null>(null)

  const catalog = useQuery({
    queryKey: ['marketplace-catalog', applied, limit, offset],
    queryFn: () => listMarketplaceCatalog({ ...applied, limit, offset }),
  })

  const explain = useMutation({
    mutationFn: async (entry: MarketplaceCatalogEntry) => {
      const req = buildExplainRequest(entry, {
        principal: auth.user?.sub,
        subject: auth.user?.subject,
        groups_known: auth.user?.groups_known ?? false,
        groups: auth.user?.groups ?? [],
        roles: access.roles,
        scopes: access.scopes,
        tenantId: access.tenantId,
      })
      const decision = await explainPolicy(req)
      return { entryKey: `${entry.plane}:${entry.resource_kind}:${entry.id}`, decision }
    },
    onSuccess: (res) => setPolicyDecision(res),
  })

  const applyFilters = () => {
    setOffset(0)
    setApplied({
      plane,
      q,
      tag,
      min_trust_tier: minTrustTier,
      visibility,
      include_unadmitted: access.isOperator ? includeUnadmitted : false,
    })
  }

  const resetFilters = () => {
    setPlane('')
    setQ('')
    setTag('')
    setMinTrustTier('')
    setVisibility('')
    setIncludeUnadmitted(false)
    setOffset(0)
    setApplied({ plane: '', q: '', tag: '', min_trust_tier: '', visibility: '', include_unadmitted: false })
  }

  const entries = catalog.data?.entries ?? []
  const total = catalog.data?.total ?? 0
  const hasPrev = offset > 0
  const hasNext = offset + entries.length < total

  return (
    <div className="space-y-6">
      <FilterBar
        label="Catalog filters"
        onApply={applyFilters}
        onReset={resetFilters}
        actions={
          <ReloadButton onClick={() => void catalog.refetch()} fetching={catalog.isFetching} label="Reload catalog" />
        }
      >
        <SearchField label="Search" value={q} onChange={setQ} placeholder="Name, ID, or description…" />
        <Field label="Plane">
          {(c) => (
            <select {...c} className={selectClass} value={plane} onChange={(e) => setPlane(e.target.value as '' | MarketplacePlane)}>
              {PLANES.map((p) => <option key={p.id} value={p.id}>{p.label}</option>)}
            </select>
          )}
        </Field>
        <Field label="Minimum trust tier">
          {(c) => (
            <select {...c} className={selectClass} value={minTrustTier} onChange={(e) => setMinTrustTier(e.target.value as '' | TrustTier)}>
              {TRUST_TIERS.map((t) => <option key={t.id} value={t.id}>{t.label}</option>)}
            </select>
          )}
        </Field>
        <Field label="Visibility">
          {(c) => (
            <select {...c} className={selectClass} value={visibility} onChange={(e) => setVisibility(e.target.value as '' | MarketplaceVisibility)}>
              {VISIBILITIES.map((v) => <option key={v.id} value={v.id}>{v.label}</option>)}
            </select>
          )}
        </Field>
        <Field label="Tag filter" hint="Matches key or key=value.">
          {(c) => <input {...c} className={inputClass} value={tag} onChange={(e) => setTag(e.target.value)} placeholder="domain=ops" />}
        </Field>
        {access.isOperator && (
          <div className="flex items-end pb-2">
            <label className="flex items-center gap-2 text-sm text-fg">
              <input
                type="checkbox"
                className={checkboxClass}
                checked={includeUnadmitted}
                onChange={(e) => setIncludeUnadmitted(e.target.checked)}
              />
              Include unadmitted entries
            </label>
          </div>
        )}
      </FilterBar>

      {catalog.isPending && <Loading label="Loading marketplace catalog…" />}
      {catalog.isError && (
        <ErrorNotice error={catalog.error} what="marketplace catalog" onRetry={() => void catalog.refetch()} />
      )}

      {catalog.data && entries.length === 0 && (
        <EmptyState>No marketplace entries matched the active filters.</EmptyState>
      )}

      {entries.length > 0 && (
        <div className="space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted">
            <span>
              Showing {entries.length} of {formatCount(total)} entries
            </span>
            <div className="flex items-center gap-2">
              <Button size="sm" disabled={!hasPrev} onClick={() => setOffset(Math.max(0, offset - limit))}>
                Previous
              </Button>
              <Button size="sm" disabled={!hasNext} onClick={() => setOffset(offset + limit)}>
                Next
              </Button>
            </div>
          </div>
          <Table caption="Marketplace catalog">
            <thead>
              <tr>
                <Th>Asset</Th>
                <Th>Plane</Th>
                <Th>Trust</Th>
                <Th>Policy posture</Th>
                <Th align="right">Trust score</Th>
                <Th align="right">Principals</Th>
                <Th align="right">Workforce users</Th>
                <Th align="right">Samples</Th>
                <Th><span className="sr-only">Inspect</span></Th>
              </tr>
            </thead>
            <tbody>
              {entries.map((entry) => {
                const key = `${entry.plane}:${entry.resource_kind}:${entry.id}`
                const posture = policyPostureSummary(entry, applied.include_unadmitted)
                return (
                  <tr key={key}>
                    <Td>
                      <div className="font-medium text-fg">{entry.name || entry.id}</div>
                      <div className="text-xs text-muted">
                        <Code nowrap>{entry.id}</Code>
                        {entry.latest_version ? ` · v${entry.latest_version}` : ''}
                      </div>
                      {entry.description && <div className="mt-1 text-xs text-muted">{entry.description}</div>}
                    </Td>
                    <Td>
                      <Badge>{entry.plane}</Badge>
                      <div className="mt-1 text-xs text-muted">{entry.visibility || UNKNOWN}</div>
                    </Td>
                    <Td>
                      <StatusBadge status={entry.trust_tier || UNKNOWN} tone={trustTierTone(entry.trust_tier)} />
                    </Td>
                    <Td>
                      <StatusBadge status={posture.label} tone={posture.tone} />
                    </Td>
                    <Td numeric>{formatScore(entry.trust_score)}</Td>
                    <Td numeric>{formatCount(entry.distinct_principals)}</Td>
                    <Td numeric>{formatCount(entry.distinct_workforce_users)}</Td>
                    <Td numeric>{formatCount(entry.sample_count)}</Td>
                    <Td>
                      <Button
                        size="sm"
                        aria-label={`Inspect ${entry.id}`}
                        onClick={() => {
                          setSelected(entry)
                          explain.reset()
                        }}
                      >
                        Inspect
                      </Button>
                    </Td>
                  </tr>
                )
              })}
            </tbody>
          </Table>
        </div>
      )}

      {selected && (
        <Section
          title={`Asset detail: ${selected.name || selected.id}`}
          actions={<Button size="sm" variant="ghost" onClick={() => setSelected(null)}>Close</Button>}
        >
          <Panel className="space-y-4">
            <DescriptionList
              items={[
                { term: 'ID', detail: <Code>{selected.id}</Code> },
                { term: 'Plane', detail: selected.plane },
                { term: 'Resource kind', detail: <Code>{selected.resource_kind}</Code> },
                { term: 'Visibility', detail: selected.visibility || UNKNOWN },
                { term: 'Owner', detail: <Code>{formatOwner(selected)}</Code> },
                { term: 'Version / digest', detail: selected.latest_version || selected.latest_digest ? `${selected.latest_version || '—'} · ${selected.latest_digest || '—'}` : UNKNOWN },
                { term: 'Trust tier', detail: <StatusBadge status={selected.trust_tier || UNKNOWN} tone={trustTierTone(selected.trust_tier)} /> },
                { term: 'Trust score', detail: formatScore(selected.trust_score) },
                { term: 'Adoption', detail: `${formatCount(selected.distinct_principals)} principals · ${formatCount(selected.distinct_workforce_users)} workforce users · ${formatCount(selected.distinct_groups)} groups` },
                { term: 'Policy posture', detail: policyPostureSummary(selected, applied.include_unadmitted).detail },
                ...(selected.capabilities?.length ? [{ term: 'Capabilities', detail: selected.capabilities.join(', ') }] : []),
                ...(selected.tags && Object.keys(selected.tags).length ? [{ term: 'Tags', detail: Object.entries(selected.tags).map(([k, v]) => `${k}=${v}`).join(', ') }] : []),
              ]}
            />
            {access.isOperator && (
              <div className="space-y-3 border-t border-line pt-3">
                <div className="flex flex-wrap items-center gap-3">
                  <Button
                    size="sm"
                    disabled={explain.isPending}
                    onClick={() => explain.mutate(selected)}
                  >
                    {explain.isPending ? 'Evaluating policy…' : 'Explain policy'}
                  </Button>
                </div>
                {explain.isError && (
                  <Notice tone="denied" role="alert">
                    Could not evaluate access policy: {describeApiError(explain.error).summary}
                  </Notice>
                )}
                {policyDecision && policyDecision.entryKey === `${selected.plane}:${selected.resource_kind}:${selected.id}` && (
                  <Notice
                    tone={policyDecision.decision.allowed ? 'ok' : 'denied'}
                    role="status"
                  >
                    <p className="font-medium">
                      Policy decision: {policyDecision.decision.decision || (policyDecision.decision.allowed ? 'allow' : 'deny')} ({policyDecision.decision.reason || 'evaluated'})
                    </p>
                    {policyDecision.decision.message && <p className="mt-1 text-xs">{policyDecision.decision.message}</p>}
                    {policyDecision.decision.policy_id && (
                      <p className="mt-1 text-xs">
                        Matched rule: {policyDecision.decision.policy_id}
                        {policyDecision.decision.rule_id ? ` / ${policyDecision.decision.rule_id}` : ''}
                      </p>
                    )}
                    {!!policyDecision.decision.matched?.length && (
                      <ul className="mt-2 ml-5 list-disc text-xs">
                        {policyDecision.decision.matched.map((m, idx) => (
                          <li key={idx}>
                            {m.decision}: {m.reason}
                            {m.policy_id ? ` (${m.policy_id}${m.rule_id ? `/${m.rule_id}` : ''})` : ''}
                          </li>
                        ))}
                      </ul>
                    )}
                  </Notice>
                )}
              </div>
            )}
          </Panel>
        </Section>
      )}
    </div>
  )
}

function ActivationSummary({ row }: { row: MarketplaceAnalyticsRow }) {
  const act = row.activations
  if (!act) return <span className="text-muted">—</span>
  return (
    <div className="space-y-1 text-xs">
      <div>
        <strong>{formatCount(act.corroborated_activations)}</strong>/{formatCount(act.reported_activations)} corroborated
      </div>
      <div className="text-muted">
        {formatCount(act.corroborated_traces)} traces · {formatCount(act.corroborated_principals)} principals
      </div>
      <div className="text-muted">
        Triggers: explicit {formatCount(act.trigger_explicit)} ({formatCount(act.corroborated_explicit)} corrob.), proactive {formatCount(act.trigger_proactive)} ({formatCount(act.corroborated_proactive)} corrob.), nested {formatCount(act.trigger_nested)} ({formatCount(act.corroborated_nested)} corrob.), unknown {formatCount(act.trigger_unknown)}
      </div>
      {!!act.managed_cost?.length && (
        <div className="text-muted">
          Attributed LLM cost (overlapping across co-activated skills): {formatCostTotals(act.managed_cost, act.managed_unknown_cost_records ?? 0, act.managed_llm_records ?? 0)}
        </div>
      )}
    </div>
  )
}

function AnalyticsTab() {
  const access = useAccess()
  const [plane, setPlane] = useState<'' | MarketplacePlane>('')
  const [resourceId, setResourceId] = useState('')
  const [sincePreset, setSincePreset] = useState<TimePreset>('7d')
  const [includeReported, setIncludeReported] = useState(true)
  const [limit, setLimit] = useState(50)

  const [applied, setApplied] = useState({
    plane: '' as '' | MarketplacePlane,
    resource_id: '',
    sincePreset: '7d' as TimePreset,
    include_reported: true,
    limit: 50,
  })

  const sinceIso = useMemo(() => presetSince(applied.sincePreset), [applied.sincePreset])

  const analytics = useQuery({
    queryKey: ['marketplace-analytics', applied, sinceIso],
    queryFn: () =>
      getMarketplaceAnalytics({
        plane: applied.plane,
        resource_id: applied.resource_id,
        since: sinceIso,
        include_reported: applied.include_reported,
        limit: applied.limit,
      }),
    enabled: access.isOperator,
    retry: false,
  })

  if (!access.isOperator) {
    return (
      <Notice tone="denied" role="alert">
        Marketplace analytics require an operator role. Use the Catalog tab to browse admitted assets.
      </Notice>
    )
  }

  const applyFilters = () => {
    setApplied({ plane, resource_id: resourceId, sincePreset, include_reported: includeReported, limit })
  }

  const resetFilters = () => {
    setPlane('')
    setResourceId('')
    setSincePreset('7d')
    setIncludeReported(true)
    setLimit(50)
    setApplied({ plane: '', resource_id: '', sincePreset: '7d', include_reported: true, limit: 50 })
  }

  const rows = analytics.data?.rows ?? []
  const deltas = analytics.data?.deltas ?? []

  return (
    <div className="space-y-6">
      <FilterBar
        label="Analytics filters"
        onApply={applyFilters}
        onReset={resetFilters}
        actions={
          <ReloadButton onClick={() => void analytics.refetch()} fetching={analytics.isFetching} label="Reload analytics" />
        }
      >
        <Field label="Plane">
          {(c) => (
            <select {...c} className={selectClass} value={plane} onChange={(e) => setPlane(e.target.value as '' | MarketplacePlane)}>
              {PLANES.map((p) => <option key={p.id} value={p.id}>{p.label}</option>)}
            </select>
          )}
        </Field>
        <Field label="Resource ID">
          {(c) => <input {...c} className={inputClass} value={resourceId} onChange={(e) => setResourceId(e.target.value)} placeholder="Filter by resource ID…" />}
        </Field>
        <TimeRangeField value={sincePreset} onChange={setSincePreset} presets={ANALYTICS_PRESETS} />
        <Field label="Row limit">
          {(c) => (
            <select {...c} className={selectClass} value={String(limit)} onChange={(e) => setLimit(Number(e.target.value))}>
              <option value="25">25 rows</option>
              <option value="50">50 rows</option>
              <option value="100">100 rows</option>
              <option value="200">200 rows</option>
            </select>
          )}
        </Field>
        <div className="flex items-end pb-2">
          <label className="flex items-center gap-2 text-sm text-fg">
            <input
              type="checkbox"
              className={checkboxClass}
              checked={includeReported}
              onChange={(e) => setIncludeReported(e.target.checked)}
            />
            Include advisory reported telemetry & corroborated skill activations
          </label>
        </div>
      </FilterBar>

      {analytics.isPending && <Loading label="Loading marketplace analytics…" />}
      {analytics.isError && (
        <ErrorNotice error={analytics.error} need="operator" what="marketplace analytics" onRetry={() => void analytics.refetch()} />
      )}

      {analytics.data?.truncated && (
        <Notice tone="warning" role="status">
          Analytics results are truncated at the configured limit or ledger scan bound. Reported totals represent a lower bound; missing rows or counters are never treated as zero.
        </Notice>
      )}

      {analytics.data && rows.length === 0 && (
        <EmptyState>No marketplace usage recorded in the selected window.</EmptyState>
      )}

      {rows.length > 0 && (
        <Table caption="Marketplace usage analytics">
          <thead>
            <tr>
              <Th>Asset</Th>
              <Th>Plane</Th>
              <Th>Version</Th>
              <Th align="right">Invocations</Th>
              <Th align="right">Success rate</Th>
              <Th align="right">Principals</Th>
              <Th align="right">Latency (p50 / p95)</Th>
              <Th align="right">Cost</Th>
              <Th>Corroborated activations</Th>
            </tr>
          </thead>
          <tbody>
            {rows.map((row, idx) => (
              <tr key={`${row.plane}:${row.resource_kind}:${row.resource_id}:${row.version ?? ''}:${idx}`}>
                <Td>
                  <div className="font-medium text-fg"><Code nowrap>{row.resource_id}</Code></div>
                  <div className="text-xs text-muted">{row.resource_kind}</div>
                </Td>
                <Td><Badge>{row.plane}</Badge></Td>
                <Td mono>{row.version || UNKNOWN}</Td>
                <Td numeric>
                  <div>{formatCount(row.invocations)}</div>
                  <div className="text-xs text-muted">
                    {formatCount(row.ok_count)} ok · {formatCount(row.error_count)} err · {formatCount(row.denied_count)} denied
                  </div>
                  {row.reported_count != null && (
                    <div className="text-xs text-muted">{formatCount(row.reported_count)} reported (advisory)</div>
                  )}
                </Td>
                <Td numeric>{formatRate(row.success_rate)}</Td>
                <Td numeric>
                  <div>{formatCount(row.unique_principals)} managed</div>
                  {row.reported_unique_principals !== undefined && (
                    <div className="text-xs text-muted">
                      {formatCount(row.reported_unique_principals)} reported
                    </div>
                  )}
                </Td>
                <Td numeric>{formatLatencyPair(row.latency_p50_ms, row.latency_p95_ms)}</Td>
                <Td numeric>{formatCostTotals(row.cost, row.unknown_cost_count, row.invocations)}</Td>
                <Td><ActivationSummary row={row} /></Td>
              </tr>
            ))}
          </tbody>
        </Table>
      )}

      {deltas.length > 0 && (
        <Section title="Version deltas" description="Observed quality and latency changes between consecutive versions.">
          <Table caption="Version deltas">
            <thead>
              <tr>
                <Th>Asset</Th>
                <Th>From</Th>
                <Th>To</Th>
                <Th align="right">Success rate delta</Th>
                <Th align="right">Latency p95</Th>
                <Th>Notes</Th>
              </tr>
            </thead>
            <tbody>
              {deltas.map((delta, idx) => (
                <tr key={`${delta.asset_id}:${delta.from_version}:${delta.to_version}:${idx}`}>
                  <Td>
                    <Code nowrap>{delta.asset_id}</Code>
                    <div className="text-xs text-muted">{delta.plane}</div>
                  </Td>
                  <Td mono>{delta.from_version || UNKNOWN}</Td>
                  <Td mono>{delta.to_version || UNKNOWN}</Td>
                  <Td numeric>
                    {typeof delta.success_rate_delta === 'number' && Number.isFinite(delta.success_rate_delta)
                      ? `${delta.success_rate_delta >= 0 ? '+' : ''}${(delta.success_rate_delta * 100).toFixed(1)} pp`
                      : UNKNOWN}
                  </Td>
                  <Td numeric>
                    {delta.from_p95_ms != null ? `${delta.from_p95_ms} ms` : UNKNOWN} → {delta.to_p95_ms != null ? `${delta.to_p95_ms} ms` : UNKNOWN}
                  </Td>
                  <Td>{delta.notes || '—'}</Td>
                </tr>
              ))}
            </tbody>
          </Table>
        </Section>
      )}
    </div>
  )
}

export default function Marketplace() {
  const [tab, setTab] = useState<MarketplaceTab>('catalog')
  return (
    <Page>
      <PageHeader
        title="Marketplace"
        description="Unified tenant catalog and usage analytics across models, tools, skills, and agents. Unknown counts and costs stay unknown, never zero."
      />
      <Tabs
        label="Marketplace views"
        items={[
          { id: 'catalog', label: 'Catalog' },
          { id: 'analytics', label: 'Analytics' },
        ]}
        value={tab}
        onChange={setTab}
      >
        {tab === 'catalog' ? <CatalogTab /> : <AnalyticsTab />}
      </Tabs>
    </Page>
  )
}
