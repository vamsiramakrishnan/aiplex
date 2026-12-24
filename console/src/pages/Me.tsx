import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import { describeApiError } from '../api/errors'
import {
  createMeTopUpRequest,
  getMeBudgets,
  getMeUsage,
  listMeTopUpRequests,
  type MeBudget,
  type MeBudgetCategoryRollup,
  type MeUsageFilter,
  type TopUpRequest,
  type TopUpStatus,
  type TopUpSurveyQuestion,
} from '../api/me'
import {
  UNKNOWN,
  formatCount,
  formatTotal,
  presetSince,
  toBig,
  type Bucket,
  type SummaryGroup,
  type TimePreset,
} from '../api/usage'
import ShortId from '../components/ShortId'
import { useToast } from '../components/Toast'
import { UsageTruncationNotice } from '../components/UsageTruncationNotice'
import {
  Badge,
  Button,
  Code,
  EmptyState,
  Field,
  FieldError,
  FilterBar,
  Loading,
  LoadError,
  Notice,
  Page,
  PageHeader,
  Panel,
  ReloadButton,
  Section,
  Stat,
  StatusBadge,
  Table,
  Tabs,
  Td,
  Th,
  Meter,
  Time,
  TimeRangeField,
  inputClass,
  selectClass,
  textareaClass,
  type Tone,
} from '../components/ui'

const TIER_LABELS: Record<string, string> = {
  '1p_pool': '1P pool',
  '1p_payg': '1P PAYG',
  '3p_payg': '3P PAYG',
  included_pool: '1P included pool',
  shared: 'Shared',
  unknown: 'Unclassified',
}

const LOOP_LABELS: Record<string, string> = {
  inner_loop: 'Inner loop',
  outer_loop: 'Outer loop',
  unknown: 'Unclassified',
}

function tierLabel(tier: string | undefined): string {
  if (!tier) return 'Unclassified'
  return TIER_LABELS[tier] ?? tier
}

function loopLabel(loop: string | undefined): string {
  if (!loop) return 'Unclassified'
  return LOOP_LABELS[loop] ?? loop
}

function topUpTone(status: string): Tone {
  switch (status) {
    case 'approved':
      return 'ok'
    case 'pending':
    case 'approving':
      return 'warning'
    case 'rejected':
      return 'denied'
    default:
      return 'unknown'
  }
}

function formatBudgetAmount(value: string | null | undefined, unit: string, currency?: string): string {
  if (value === null || value === undefined || value.trim() === '') return UNKNOWN
  if (unit === 'cost' || currency) return `${currency ?? 'USD'} ${value}`
  return unit ? `${value} ${unit}` : value
}

function formatUsdOrUnknown(value: string | null | undefined): string {
  if (value === null || value === undefined || value.trim() === '') return UNKNOWN
  return `USD ${value}`
}

function meterRatio(
  spent: string | null | undefined,
  held: string | null | undefined,
  limit: string | null | undefined,
): { total: number; spentPct: number; heldPct: number } | null {
  if (spent == null || limit == null || spent === '' || limit === '') return null
  const s = Number(spent)
  const h = held != null && held !== '' ? Number(held) : 0
  const l = Number(limit)
  if (!Number.isFinite(s) || !Number.isFinite(h) || !Number.isFinite(l) || l <= 0) return null
  const spentPct = Math.max(0, Math.min(100, (s / l) * 100))
  const heldPct = Math.max(0, Math.min(100, (h / l) * 100))
  const total = Math.max(0, Math.min(100, ((s + h) / l) * 100))
  return { total, spentPct, heldPct }
}

function formatGroupCost(g: SummaryGroup): string {
  if (g.cost.length === 0) return Number(g.unknown_cost_records) > 0 ? UNKNOWN : '—'
  const parts = g.cost.map((c) => formatTotal(c))
  if (BigInt(g.unknown_cost_records ?? 0) > 0n) {
    parts.push(`+ ${formatCount(g.unknown_cost_records)} unknown`)
  }
  return parts.join(', ')
}

function formatGroupGrossNet(g: SummaryGroup): string {
  const gross = g.gross_cost_usd
  const net = g.net_cost_usd
  const unkGross = toBig(g.unknown_gross_cost_records ?? 0)
  const unkNet = toBig(g.unknown_net_cost_records ?? 0)
  const maxUnk = unkGross > unkNet ? unkGross : unkNet
  if (!gross && !net) {
    if (maxUnk > 0n) {
      return `${UNKNOWN} (${formatCount(maxUnk.toString())} unknown)`
    }
    return '—'
  }
  const grossText = gross ? `USD ${gross}` : UNKNOWN
  const netText = net ? `USD ${net}` : UNKNOWN
  const suffix = maxUnk > 0n ? ` (+ ${formatCount(maxUnk.toString())} unknown)` : ''
  return `${grossText} / ${netText}${suffix}`
}

type MeTab = 'budgets' | 'usage'

interface TopUpFormState {
  budgetId: string
  windowId: string
  requestedAmount: string
  justification: string
  surveyResponses: Record<string, string>
}

export default function Me() {
  const qc = useQueryClient()
  const toast = useToast()
  const [searchParams, setSearchParams] = useSearchParams()

  const requestTopupParam = searchParams.get('request_topup')
  const urlBudgetId = searchParams.get('budget_id')?.trim() ?? ''
  const wantsDeepLink = requestTopupParam === '1' || requestTopupParam === 'true'

  const [tab, setTab] = useState<MeTab>('budgets')
  const [topupOpen, setTopupOpen] = useState<boolean>(wantsDeepLink)
  const [deepLinkApplied, setDeepLinkApplied] = useState(false)
  const [form, setForm] = useState<TopUpFormState>({
    budgetId: urlBudgetId,
    windowId: '',
    requestedAmount: '',
    justification: '',
    surveyResponses: {},
  })
  const [formError, setFormError] = useState<string | null>(null)
  const [statusFilter, setStatusFilter] = useState<TopUpStatus | ''>('')

  // Personal usage filter draft/applied
  const [preset, setPreset] = useState<TimePreset>('24h')
  const [bucket, setBucket] = useState<Bucket>('')
  const [billingTier, setBillingTier] = useState('')
  const [workflowLoop, setWorkflowLoop] = useState('')
  const [source, setSource] = useState('')
  const [modelFilter, setModelFilter] = useState('')
  const [appliedUsageFilter, setAppliedUsageFilter] = useState<MeUsageFilter>(() => ({
    since: presetSince('24h'),
  }))

  const budgetsQuery = useQuery({
    queryKey: ['me-budgets'],
    queryFn: () => getMeBudgets(),
    retry: false,
  })

  const topupsQuery = useQuery({
    queryKey: ['me-top-up-requests', statusFilter],
    queryFn: () => listMeTopUpRequests({ status: statusFilter }),
    retry: false,
  })

  const usageQuery = useQuery({
    queryKey: ['me-usage', appliedUsageFilter],
    queryFn: () => getMeUsage(appliedUsageFilter),
    retry: false,
  })

  const budgets = useMemo(() => budgetsQuery.data?.budgets ?? [], [budgetsQuery.data?.budgets])
  const rollups = useMemo(() => budgetsQuery.data?.summary ?? [], [budgetsQuery.data?.summary])
  const surveyQuestions = useMemo(
    () => budgetsQuery.data?.survey_questions ?? [],
    [budgetsQuery.data?.survey_questions],
  )
  const eligibleBudgets = useMemo(
    () => budgets.filter((b) => b.can_request_top_up),
    [budgets],
  )

  useEffect(() => {
    if (wantsDeepLink) {
      setTab('budgets')
      setTopupOpen(true)
    }
  }, [wantsDeepLink])

  useEffect(() => {
    if (deepLinkApplied && form.budgetId) return
    if (urlBudgetId) {
      const matched = budgets.find((b) => b.id === urlBudgetId)
      const resolvedWindow = matched?.window_id ?? matched?.windows?.[0]?.id ?? ''
      setForm((prev) => ({
        ...prev,
        budgetId: urlBudgetId,
        windowId: resolvedWindow || prev.windowId,
      }))
      if (matched || budgetsQuery.isSuccess) setDeepLinkApplied(true)
      return
    }
    if (!form.budgetId && eligibleBudgets.length > 0) {
      const first = eligibleBudgets[0]
      setForm((prev) => ({
        ...prev,
        budgetId: first.id,
        windowId: first.window_id ?? first.windows?.[0]?.id ?? '',
      }))
      setDeepLinkApplied(true)
    }
  }, [budgets, eligibleBudgets, urlBudgetId, deepLinkApplied, form.budgetId, budgetsQuery.isSuccess])

  const selectedBudget = useMemo(
    () => budgets.find((b) => b.id === form.budgetId) ?? null,
    [budgets, form.budgetId],
  )

  const submitTopUp = useMutation({
    mutationFn: () => {
      const survey: Record<string, string> = {}
      for (const q of surveyQuestions) {
        const val = (form.surveyResponses[q.key] ?? '').trim()
        if (val) survey[q.key] = val
      }
      return createMeTopUpRequest({
        budget_id: form.budgetId,
        window_id: form.windowId || undefined,
        requested_amount: form.requestedAmount,
        justification: form.justification,
        survey_responses: Object.keys(survey).length > 0 ? survey : undefined,
      })
    },
    onSuccess: (created) => {
      setFormError(null)
      setForm((prev) => ({
        ...prev,
        requestedAmount: '',
        justification: '',
        surveyResponses: {},
      }))
      setTopupOpen(false)
      if (wantsDeepLink || urlBudgetId) {
        const next = new URLSearchParams(searchParams)
        next.delete('request_topup')
        next.delete('budget_id')
        setSearchParams(next, { replace: true })
      }
      toast.success(`Top-up request ${created.id} submitted for review.`)
      void qc.invalidateQueries({ queryKey: ['me-top-up-requests'] })
      void qc.invalidateQueries({ queryKey: ['me-budgets'] })
    },
    onError: (err) => {
      setFormError(describeApiError(err, { action: 'submit top-up request' }).summary)
    },
  })

  function openTopUpForBudget(b: MeBudget) {
    setForm((prev) => ({
      ...prev,
      budgetId: b.id,
      windowId: b.window_id ?? b.windows?.[0]?.id ?? '',
    }))
    setFormError(null)
    setTopupOpen(true)
  }

  function handleSubmitTopUp() {
    if (!form.budgetId.trim()) {
      setFormError('Select a budget before submitting a top-up request.')
      return
    }
    if (!form.requestedAmount.trim()) {
      setFormError('Enter the requested top-up amount.')
      return
    }
    if (!form.justification.trim()) {
      setFormError('Provide a justification for the top-up request.')
      return
    }
    for (const q of surveyQuestions) {
      if (q.required && !(form.surveyResponses[q.key] ?? '').trim()) {
        setFormError(`Answer the required question: ${q.prompt}`)
        return
      }
    }
    setFormError(null)
    submitTopUp.mutate()
  }

  function applyUsageFilters() {
    setAppliedUsageFilter({
      since: presetSince(preset),
      bucket,
      billing_tier: billingTier || undefined,
      workflow_loop: workflowLoop || undefined,
      source: source || undefined,
      model_id: modelFilter.trim() || undefined,
    })
  }

  function resetUsageFilters() {
    setPreset('24h')
    setBucket('')
    setBillingTier('')
    setWorkflowLoop('')
    setSource('')
    setModelFilter('')
    setAppliedUsageFilter({ since: presetSince('24h') })
  }

  const budgetsReloading = budgetsQuery.isFetching || topupsQuery.isFetching
  const callerLabel = budgetsQuery.data?.principal_display || budgetsQuery.data?.principal_id || usageQuery.data?.principal_display || usageQuery.data?.principal_id

  const budgetOptions = useMemo(() => {
    const map = new Map<string, MeBudget>()
    for (const b of eligibleBudgets) map.set(b.id, b)
    if (form.budgetId && !map.has(form.budgetId)) {
      const existing = budgets.find((b) => b.id === form.budgetId)
      if (existing) map.set(existing.id, existing)
    }
    return [...map.values()]
  }, [eligibleBudgets, budgets, form.budgetId])

  return (
    <Page>
      <PageHeader
        title="My quotas"
        description={callerLabel ? `Personal quota tiers, live spend meters, and self-service top-up requests for ${callerLabel}.` : 'Personal quota tiers, live spend meters, and self-service top-up requests.'}
        actions={
          <>
            <Button
              variant="primary"
              disabledReason={eligibleBudgets.length === 0 && !urlBudgetId && budgetsQuery.isSuccess ? 'No self-service top-up budgets are eligible for your account.' : undefined}
              onClick={() => {
                setTab('budgets')
                setFormError(null)
                setTopupOpen((v) => !v)
              }}
            >
              {topupOpen ? 'Hide top-up form' : 'Request top-up'}
            </Button>
            <ReloadButton
              onClick={() => {
                void budgetsQuery.refetch()
                void topupsQuery.refetch()
                void usageQuery.refetch()
              }}
              fetching={budgetsReloading || usageQuery.isFetching}
            />
          </>
        }
      />

      <Tabs
        label="Self-service sections"
        value={tab}
        onChange={setTab}
        items={[
          { id: 'budgets', label: 'Budgets & top-ups', count: budgets.length },
          { id: 'usage', label: 'Personal usage' },
        ]}
      >
        {tab === 'budgets' ? (
          <div className="space-y-8">
            {/* A URL supplies only a budget ID. Wait for the verified response
                and its window selection before accepting form edits. */}
            {topupOpen && budgetsQuery.isSuccess && (!urlBudgetId || deepLinkApplied) && (
              <TopUpRequestForm
                budgets={budgetOptions}
                selectedBudget={selectedBudget}
                urlBudgetId={urlBudgetId}
                surveyQuestions={surveyQuestions}
                form={form}
                error={formError}
                pending={submitTopUp.isPending}
                onChange={(next) => {
                  setForm(next)
                  setFormError(null)
                }}
                onSubmit={handleSubmitTopUp}
                onCancel={() => {
                  setTopupOpen(false)
                  setFormError(null)
                }}
              />
            )}

            <Section
              title="Quota tier rollups"
              description={budgetsQuery.data?.as_of ? <>As of <Time value={budgetsQuery.data.as_of} />. Unavailable or missing counters stay marked unknown rather than zero.</> : 'Grouped across 1P included pool, 1P PAYG, 3P PAYG, and shared budgets.'}
            >
              {budgetsQuery.isPending ? (
                <Loading label="Loading personal budgets" />
              ) : budgetsQuery.isError ? (
                <LoadError what="personal budgets" error={budgetsQuery.error} onRetry={() => void budgetsQuery.refetch()} />
              ) : rollups.length === 0 ? (
                <EmptyState>No personal quota tier rollups apply to your account.</EmptyState>
              ) : (
                <div className="space-y-4">
                  <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
                    {rollups.map((r, idx) => (
                      <RollupCard key={`${r.tier_category}-${r.unit}-${r.currency ?? ''}-${idx}`} rollup={r} />
                    ))}
                  </div>
                  <Table caption="Tier rollup summary">
                    <thead>
                      <tr>
                        <Th>Tier</Th>
                        <Th align="right">Budgets</Th>
                        <Th align="right">Limit</Th>
                        <Th align="right">Spent</Th>
                        <Th align="right">Held</Th>
                        <Th align="right">Remaining</Th>
                        <Th>Completeness</Th>
                      </tr>
                    </thead>
                    <tbody>
                      {rollups.map((r, idx) => (
                        <tr key={`${r.tier_category}-${r.unit}-${r.currency ?? ''}-${idx}`}>
                          <Td>{tierLabel(r.tier_category)}</Td>
                          <Td numeric mono>{formatCount(r.budget_count)}</Td>
                          <Td numeric mono>{formatBudgetAmount(r.limit, r.unit, r.currency)}</Td>
                          <Td numeric mono>{formatBudgetAmount(r.spent, r.unit, r.currency)}</Td>
                          <Td numeric mono>{formatBudgetAmount(r.held, r.unit, r.currency)}</Td>
                          <Td numeric mono>{formatBudgetAmount(r.remaining, r.unit, r.currency)}</Td>
                          <Td>{r.has_unknown ? <StatusBadge status="unknown" tone="unknown" /> : <Badge>complete</Badge>}</Td>
                        </tr>
                      ))}
                    </tbody>
                  </Table>
                </div>
              )}
            </Section>

            <Section
              title="Personal budgets"
              description="Individual limits that govern your requests, active expiring top-ups, and remaining headroom."
            >
              {budgetsQuery.isPending ? (
                <Loading label="Loading budgets" />
              ) : budgetsQuery.isError ? (
                <LoadError what="personal budgets" error={budgetsQuery.error} onRetry={() => void budgetsQuery.refetch()} />
              ) : budgets.length === 0 ? (
                <EmptyState>No personal or team budgets currently apply to your principal.</EmptyState>
              ) : (
                <div className="space-y-4">
                  {budgetsQuery.data.unknown_incomplete && (
                    <Notice tone="unknown">Not every unresolved request could be read. More may be held by unresolved requests than shown here.</Notice>
                  )}
                  <div className="grid gap-4 lg:grid-cols-2">
                    {budgets.map((b) => (
                      <BudgetMeterCard key={b.id} budget={b} onRequestTopUp={() => openTopUpForBudget(b)} />
                    ))}
                  </div>
                </div>
              )}
            </Section>

            <Section
              title="My top-up requests"
              description="Submitted self-service quota top-up requests and approval receipts."
              actions={
                <select
                  aria-label="Filter top-up request status"
                  className={selectClass}
                  value={statusFilter}
                  onChange={(e) => setStatusFilter(e.target.value as TopUpStatus | '')}
                >
                  <option value="">All statuses</option>
                  <option value="pending">pending</option>
                  <option value="approved">approved</option>
                  <option value="rejected">rejected</option>
                  <option value="expired">expired</option>
                  <option value="canceled">canceled</option>
                </select>
              }
            >
              {topupsQuery.isPending ? (
                <Loading label="Loading top-up requests" />
              ) : topupsQuery.isError ? (
                <LoadError what="your top-up requests" error={topupsQuery.error} onRetry={() => void topupsQuery.refetch()} />
              ) : (topupsQuery.data?.length ?? 0) === 0 ? (
                <EmptyState>No top-up requests found.</EmptyState>
              ) : (
                <TopUpHistoryTable rows={topupsQuery.data ?? []} />
              )}
            </Section>
          </div>
        ) : (
          <div className="space-y-6">
            <FilterBar
              label="Personal usage filters"
              onApply={applyUsageFilters}
              onReset={resetUsageFilters}
            >
              <TimeRangeField value={preset} onChange={setPreset} />
              <Field label="Bucket">
                {(c) => (
                  <select {...c} className={selectClass} value={bucket} onChange={(e) => setBucket(e.target.value as Bucket)}>
                    <option value="">Totals</option>
                    <option value="hour">Hourly</option>
                    <option value="day">Daily</option>
                  </select>
                )}
              </Field>
              <Field label="Billing tier">
                {(c) => (
                  <select {...c} className={selectClass} value={billingTier} onChange={(e) => setBillingTier(e.target.value)}>
                    <option value="">All tiers</option>
                    <option value="included_pool">1P included pool</option>
                    <option value="1p_payg">1P PAYG</option>
                    <option value="3p_payg">3P PAYG</option>
                    <option value="unknown">unknown</option>
                  </select>
                )}
              </Field>
              <Field label="Workflow loop">
                {(c) => (
                  <select {...c} className={selectClass} value={workflowLoop} onChange={(e) => setWorkflowLoop(e.target.value)}>
                    <option value="">All loops</option>
                    <option value="inner_loop">Inner loop</option>
                    <option value="outer_loop">Outer loop</option>
                    <option value="unknown">unknown</option>
                  </select>
                )}
              </Field>
              <Field label="Source">
                {(c) => (
                  <select {...c} className={selectClass} value={source} onChange={(e) => setSource(e.target.value)}>
                    <option value="">Any source</option>
                    <option value="managed">managed</option>
                    <option value="reported">reported</option>
                    <option value="egress_callout">egress callout</option>
                  </select>
                )}
              </Field>
              <Field label="Model">
                {(c) => (
                  <input
                    {...c}
                    className={inputClass}
                    value={modelFilter}
                    placeholder="e.g. gemini-2.5-flash"
                    onChange={(e) => setModelFilter(e.target.value)}
                  />
                )}
              </Field>
            </FilterBar>

            {usageQuery.isPending ? (
              <Loading label="Loading personal usage" />
            ) : usageQuery.isError ? (
              <LoadError what="personal usage" error={usageQuery.error} onRetry={() => void usageQuery.refetch()} />
            ) : usageQuery.data ? (
              <div className="space-y-6">
                <UsageTruncationNotice
                  truncated={usageQuery.data.truncated}
                  recordsScanned={usageQuery.data.records_scanned}
                  completeness={usageQuery.data.completeness}
                  subject="Personal usage"
                />

                <PersonalUsageStats totals={usageQuery.data.totals} recordsScanned={usageQuery.data.records_scanned} />

                <UsageBreakdownSection
                  title="Spend by billing tier"
                  caption="Personal spend by billing tier"
                  dimensionHeader="Billing tier"
                  rows={usageQuery.data.by_billing_tier}
                  keyFormatter={(g) => tierLabel(g.key.billing_tier)}
                  emptyText="No billing-tier usage recorded in this range."
                />

                <UsageBreakdownSection
                  title="Spend by workflow loop"
                  caption="Personal spend by workflow loop"
                  dimensionHeader="Workflow loop"
                  rows={usageQuery.data.by_workflow_loop}
                  keyFormatter={(g) => loopLabel(g.key.workflow_loop)}
                  emptyText="No workflow-loop usage recorded in this range."
                />

                <UsageBreakdownSection
                  title="Spend by model"
                  caption="Personal spend by model"
                  dimensionHeader="Model"
                  rows={usageQuery.data.by_model}
                  keyFormatter={(g) => g.key.model_id || g.key.provider || '(no model)'}
                  emptyText="No model usage recorded in this range."
                />

                {usageQuery.data.by_window.length > 0 && (
                  <UsageBreakdownSection
                    title="Spend by window"
                    caption="Personal spend by time window"
                    dimensionHeader="Window start"
                    rows={usageQuery.data.by_window}
                    keyFormatter={(g) => (g.bucket_start ? <Time value={g.bucket_start} /> : '—')}
                    emptyText="No windowed usage recorded in this range."
                  />
                )}
              </div>
            ) : (
              <EmptyState>No personal usage returned.</EmptyState>
            )}
          </div>
        )}
      </Tabs>
    </Page>
  )
}

function RollupCard({ rollup }: { rollup: MeBudgetCategoryRollup }) {
  return (
    <Stat
      label={tierLabel(rollup.tier_category)}
      value={formatBudgetAmount(rollup.spent, rollup.unit, rollup.currency)}
      detail={
        <div className="space-y-1">
          <div>
            Limit: {formatBudgetAmount(rollup.limit, rollup.unit, rollup.currency)} · Remaining:{' '}
            {formatBudgetAmount(rollup.remaining, rollup.unit, rollup.currency)}
          </div>
          <div className="flex flex-wrap items-center gap-1.5">
            <span>{rollup.budget_count} {rollup.budget_count === 1 ? 'budget' : 'budgets'}</span>
            {rollup.has_unknown && <StatusBadge status="unknown" tone="unknown" />}
          </div>
        </div>
      }
    />
  )
}

function BudgetMeterCard({ budget: b, onRequestTopUp }: { budget: MeBudget; onRequestTopUp: () => void }) {
  const ratio = b.counters === 'available' ? meterRatio(b.spent, b.held, b.limit) : null
  const statusLabel = b.counters !== 'available' ? 'unavailable' : b.over_limit ? 'over limit' : 'active'
  const statusTone: Tone = b.counters !== 'available' ? 'unknown' : b.over_limit ? 'denied' : 'ok'
  const hasUnknownHolds = (b.unknown_attempts ?? 0) > 0
  return (
    <Panel className="space-y-3">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div>
          <p className="text-sm font-medium text-fg">{b.display_name || b.id}</p>
          <p className="font-mono text-xs text-muted">{b.id}</p>
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          <Badge>{tierLabel(b.tier_category)}</Badge>
          {b.override_group && <Badge>override: {b.override_group}</Badge>}
          <StatusBadge status={statusLabel} tone={statusTone} />
        </div>
      </div>

      {b.counters !== 'available' && (
        <Notice tone="unknown">Live counter balances are unavailable right now and are reported as unknown rather than zero.</Notice>
      )}

      {hasUnknownHolds && (
        <Notice tone="warning">
          {formatBudgetAmount(b.unknown_held, b.unit, b.currency)} is currently held by {b.unknown_attempts}{' '}
          {b.unknown_attempts === 1 ? 'unresolved request' : 'unresolved requests'} (such as interrupted streams) awaiting settlement or reconciliation.
        </Notice>
      )}

      {ratio !== null ? (
        <div className="space-y-1">
          <Meter label={`${b.display_name || b.id} used`} value={ratio.total} over={b.over_limit} />
          <p className="text-xs text-muted">
            {ratio.heldPct > 0
              ? `${Math.round(ratio.total)}% committed (${Math.round(ratio.spentPct)}% spent + ${Math.round(ratio.heldPct)}% held)`
              : `${Math.round(ratio.total)}% consumed`}
          </p>
        </div>
      ) : (
        <p className="text-xs text-muted">Usage meter unavailable (unknown remaining or limit).</p>
      )}

      <dl className="grid grid-cols-2 gap-2 text-xs sm:grid-cols-4">
        <div>
          <dt className="text-muted">Limit</dt>
          <dd className="font-mono text-fg">{formatBudgetAmount(b.limit, b.unit, b.currency)}</dd>
        </div>
        <div>
          <dt className="text-muted">Spent</dt>
          <dd className="font-mono text-fg">
            {formatBudgetAmount(b.spent, b.unit, b.currency)}
            {(b.estimated_requests ?? 0) > 0 && (
              <span className="block text-xs text-muted" title="These requests ended without a usage report, for example because they were cancelled.">
                {b.estimated_requests} estimated {b.estimated_requests === 1 ? 'request' : 'requests'}
              </span>
            )}
          </dd>
        </div>
        <div>
          <dt className="text-muted">Held</dt>
          <dd className="font-mono text-fg">
            {formatBudgetAmount(b.held, b.unit, b.currency)}
            {hasUnknownHolds && (
              <span className="block text-xs text-muted">
                {formatBudgetAmount(b.unknown_held, b.unit, b.currency)} unresolved ({b.unknown_attempts})
              </span>
            )}
          </dd>
        </div>
        <div>
          <dt className="text-muted">Remaining</dt>
          <dd className="font-mono text-fg">{formatBudgetAmount(b.remaining, b.unit, b.currency)}</dd>
        </div>
      </dl>

      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-line pt-2 text-xs text-muted">
        <div>
          {b.window_start || b.window_end ? (
            <span>
              Window: <Time value={b.window_start} /> – <Time value={b.window_end} />
            </span>
          ) : (
            <span>Window: <span className="text-muted">unknown</span></span>
          )}
        </div>
        <Button
          size="sm"
          disabledReason={!b.can_request_top_up ? 'Top-up requests are not enabled for this budget.' : undefined}
          onClick={onRequestTopUp}
        >
          Request top-up
        </Button>
      </div>

      {b.windows && b.windows.length > 0 && (
        <div className="space-y-1 border-t border-line pt-2">
          <p className="text-xs font-medium text-muted">Windows</p>
          <ul className="space-y-1 text-xs">
            {b.windows.map((w, i) => (
              <li key={w.id ?? i} className="flex flex-wrap justify-between gap-2 text-muted">
                <span>
                  <Code>{w.id ?? `window-${i + 1}`}</Code> (<Time value={w.window_start} /> – <Time value={w.window_end} />)
                </span>
                <span className="font-mono text-fg">
                  {formatBudgetAmount(w.spent, b.unit, b.currency)} / {formatBudgetAmount(w.limit, b.unit, b.currency)}
                </span>
              </li>
            ))}
          </ul>
        </div>
      )}

      {b.active_top_ups && b.active_top_ups.length > 0 && (
        <div className="space-y-1 border-t border-line pt-2">
          <p className="text-xs font-medium text-muted">Active top-ups</p>
          <ul className="space-y-1 text-xs">
            {b.active_top_ups.map((t) => (
              <li key={t.id} className="flex flex-wrap items-center justify-between gap-2">
                <span>
                  <Badge>+{formatBudgetAmount(t.amount, t.unit, t.currency)}</Badge>{' '}
                  {t.model && <Code>{t.model}</Code>} {t.reason || ''}
                </span>
                <span className="text-muted">Expires <Time value={t.expires_at} /></span>
              </li>
            ))}
          </ul>
        </div>
      )}
    </Panel>
  )
}

function TopUpRequestForm({
  budgets,
  selectedBudget,
  urlBudgetId,
  surveyQuestions,
  form,
  error,
  pending,
  onChange,
  onSubmit,
  onCancel,
}: {
  budgets: MeBudget[]
  selectedBudget: MeBudget | null
  urlBudgetId: string
  surveyQuestions: TopUpSurveyQuestion[]
  form: TopUpFormState
  error: string | null
  pending: boolean
  onChange: (next: TopUpFormState) => void
  onSubmit: () => void
  onCancel: () => void
}) {
  const unitHint = selectedBudget
    ? selectedBudget.unit === 'cost' || selectedBudget.currency
      ? `Amount in ${selectedBudget.currency ?? 'USD'} (for example 25.00).`
      : `Amount in ${selectedBudget.unit} (for example 500).`
    : 'Enter a positive numeric amount for the selected budget unit.'
  const windows = selectedBudget?.windows ?? []
  return (
    <Panel className="space-y-4">
      <Section
        as="div"
        level={3}
        title="Request a top-up"
        description="Submit a temporary quota top-up request for manager or operator approval."
      >
        {error && <FieldError>{error}</FieldError>}

        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="Budget">
            {(c) => (
              <select
                {...c}
                className={selectClass}
                value={form.budgetId}
                disabled={pending}
                onChange={(e) => {
                  const id = e.target.value
                  const match = budgets.find((b) => b.id === id)
                  onChange({
                    ...form,
                    budgetId: id,
                    windowId: match?.window_id ?? match?.windows?.[0]?.id ?? '',
                  })
                }}
              >
                <option value="">Select a budget…</option>
                {budgets.map((b) => (
                  <option key={b.id} value={b.id}>
                    {b.display_name ? `${b.display_name} (${b.id})` : b.id}
                  </option>
                ))}
                {urlBudgetId && !budgets.some((b) => b.id === urlBudgetId) && (
                  <option value={urlBudgetId}>{urlBudgetId}</option>
                )}
              </select>
            )}
          </Field>

          <Field label="Requested amount" hint={unitHint}>
            {(c) => (
              <input
                {...c}
                type="text"
                className={inputClass}
                value={form.requestedAmount}
                disabled={pending}
                placeholder={selectedBudget?.unit === 'cost' ? '25.00' : '100'}
                onChange={(e) => onChange({ ...form, requestedAmount: e.target.value })}
              />
            )}
          </Field>
        </div>

        {windows.length > 0 && (
          <Field label="Budget window" hint="Optional; defaults to the budget's current window.">
            {(c) => (
              <select
                {...c}
                className={selectClass}
                value={form.windowId}
                disabled={pending}
                onChange={(e) => onChange({ ...form, windowId: e.target.value })}
              >
                <option value="">Current active window</option>
                {windows.map((w, i) => (
                  <option key={w.id ?? i} value={w.id ?? ''}>
                    {w.id ?? `window-${i + 1}`}
                  </option>
                ))}
              </select>
            )}
          </Field>
        )}

        <Field label="Justification">
          {(c) => (
            <textarea
              {...c}
              rows={2}
              className={textareaClass}
              value={form.justification}
              disabled={pending}
              placeholder="Explain why additional quota is needed (project, release, incident, etc.)"
              onChange={(e) => onChange({ ...form, justification: e.target.value })}
            />
          )}
        </Field>

        {surveyQuestions.length > 0 && (
          <div className="space-y-3 border-t border-line pt-3">
            <p className="text-xs font-medium text-muted">Top-up survey</p>
            <div className="grid gap-4 sm:grid-cols-2">
              {surveyQuestions.map((q) => (
                <Field key={q.key} label={q.required ? `${q.prompt} (required)` : q.prompt}>
                  {(c) =>
                    q.allowed_values && q.allowed_values.length > 0 ? (
                      <select
                        {...c}
                        className={selectClass}
                        value={form.surveyResponses[q.key] ?? ''}
                        disabled={pending}
                        onChange={(e) =>
                          onChange({
                            ...form,
                            surveyResponses: { ...form.surveyResponses, [q.key]: e.target.value },
                          })
                        }
                      >
                        <option value="">Select…</option>
                        {q.allowed_values.map((opt) => (
                          <option key={opt} value={opt}>
                            {opt}
                          </option>
                        ))}
                      </select>
                    ) : (
                      <input
                        {...c}
                        type="text"
                        className={inputClass}
                        value={form.surveyResponses[q.key] ?? ''}
                        disabled={pending}
                        onChange={(e) =>
                          onChange({
                            ...form,
                            surveyResponses: { ...form.surveyResponses, [q.key]: e.target.value },
                          })
                        }
                      />
                    )
                  }
                </Field>
              ))}
            </div>
          </div>
        )}

        <div className="flex flex-wrap gap-2">
          <Button variant="primary" disabled={pending} onClick={onSubmit}>
            {pending ? 'Submitting…' : 'Submit top-up request'}
          </Button>
          <Button disabled={pending} onClick={onCancel}>
            Cancel
          </Button>
        </div>
      </Section>
    </Panel>
  )
}

function TopUpHistoryTable({ rows }: { rows: TopUpRequest[] }) {
  return (
    <Table caption="My top-up requests">
      <thead>
        <tr>
          <Th>Request</Th>
          <Th>Status</Th>
          <Th>Budget</Th>
          <Th align="right">Requested</Th>
          <Th align="right">Approved</Th>
          <Th>Justification</Th>
          <Th>Expires</Th>
          <Th>Decision</Th>
        </tr>
      </thead>
      <tbody>
        {rows.map((req) => (
          <tr key={req.id}>
            <Td mono><ShortId value={req.id} /></Td>
            <Td><StatusBadge status={req.status} tone={topUpTone(req.status)} /></Td>
            <Td mono wrap>{req.budget_id}</Td>
            <Td numeric mono>{formatBudgetAmount(req.requested_amount, req.unit, req.currency)}</Td>
            <Td numeric mono>{req.approved_amount ? formatBudgetAmount(req.approved_amount, req.unit, req.currency) : '—'}</Td>
            <Td wrap>{req.justification || '—'}</Td>
            <Td><Time value={req.window_end ?? req.expires_at} /></Td>
            <Td wrap>
              <div className="space-y-0.5 text-xs">
                {req.approver_note && <div>{req.approver_note}</div>}
                {req.receipt && (
                  <div className="text-muted">
                    Receipt: {req.receipt.signed ? 'signed' : 'unsigned'}
                  </div>
                )}
                {!req.approver_note && !req.receipt && '—'}
              </div>
            </Td>
          </tr>
        ))}
      </tbody>
    </Table>
  )
}

function PersonalUsageStats({ totals, recordsScanned }: { totals: SummaryGroup; recordsScanned: number | string }) {
  const inputTokens = totals.tokens.input_tokens
  const outputTokens = totals.tokens.output_tokens
  const costText = formatGroupCost(totals)
  const grossText = formatUsdOrUnknown(totals.gross_cost_usd)
  const netText = formatUsdOrUnknown(totals.net_cost_usd)
  const unkGross = toBig(totals.unknown_gross_cost_records ?? 0)
  const unkNet = toBig(totals.unknown_net_cost_records ?? 0)
  const maxUnk = unkGross > unkNet ? unkGross : unkNet
  const prod = totals.productivity
  return (
    <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
      <Stat
        label="Requests"
        value={formatCount(totals.requests)}
        detail={`${formatCount(totals.errors)} errors · ${formatCount(totals.denied)} denied · scanned ${formatCount(recordsScanned)}`}
      />
      <Stat
        label="Tokens"
        lines={[
          `In: ${inputTokens === undefined ? UNKNOWN : formatCount(inputTokens)}`,
          `Out: ${outputTokens === undefined ? UNKNOWN : formatCount(outputTokens)}`,
        ]}
        detail={BigInt(totals.unknown_usage_records ?? 0) > 0n ? `${formatCount(totals.unknown_usage_records)} unknown usage records` : undefined}
      />
      <Stat
        label="Cost"
        value={costText}
        detail={`Gross: ${grossText} · Net: ${netText}${maxUnk > 0n ? ` · + ${formatCount(maxUnk.toString())} unknown` : ''}`}
      />
      <Stat
        label="Productivity"
        value={prod ? `${formatCount(prod.tool_calls_accepted)} accepted` : '—'}
        detail={
          prod
            ? `${formatCount(prod.tool_calls_modified)} modified · ${formatCount(prod.tool_calls_rejected)} rejected · ${formatCount(prod.pr_correlated_events)} PR events`
            : 'No productivity telemetry reported'
        }
      />
    </div>
  )
}

function UsageBreakdownSection({
  title,
  caption,
  dimensionHeader,
  rows,
  keyFormatter,
  emptyText,
}: {
  title: string
  caption: string
  dimensionHeader: string
  rows: SummaryGroup[]
  keyFormatter: (g: SummaryGroup) => ReactNode
  emptyText: string
}) {
  return (
    <Section title={title}>
      {rows.length === 0 ? (
        <EmptyState>{emptyText}</EmptyState>
      ) : (
        <Table caption={caption}>
          <thead>
            <tr>
              <Th>{dimensionHeader}</Th>
              <Th align="right">Requests</Th>
              <Th align="right">Input tokens</Th>
              <Th align="right">Output tokens</Th>
              <Th align="right">Cost</Th>
              <Th align="right">Gross / net USD</Th>
            </tr>
          </thead>
          <tbody>
            {rows.map((g, idx) => (
              <tr key={idx}>
                <Td>{keyFormatter(g)}</Td>
                <Td numeric mono>{formatCount(g.requests)}</Td>
                <Td numeric mono>{g.tokens.input_tokens === undefined ? UNKNOWN : formatCount(g.tokens.input_tokens)}</Td>
                <Td numeric mono>{g.tokens.output_tokens === undefined ? UNKNOWN : formatCount(g.tokens.output_tokens)}</Td>
                <Td numeric mono>{formatGroupCost(g)}</Td>
                <Td numeric mono>{formatGroupGrossNet(g)}</Td>
              </tr>
            ))}
          </tbody>
        </Table>
      )}
    </Section>
  )
}
