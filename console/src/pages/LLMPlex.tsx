import { useEffect, useRef, useState } from 'react'
import { metaOf } from '../moduleMeta'
import type { KeyboardEvent } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useToast } from '../components/Toast'
import LedgerCosts from '../components/LedgerCosts'
import { getCatalog, listInstances, putLLMRoute, deleteLLMRoute, authenticatedRequest, type LLMBackend, type LLMRouteConfig, type UsageBudget } from '../api/client'
import { Badge, Button, ConfirmAction, EmptyState, Field, LinkButton, Loading, Notice, Page, PageHeader, Panel, Section, StatusBadge, Table, Tabs, Td, TextLink, Th, type TabItem, checkboxClass, inputClass, selectClass } from '../components/ui'
import { ErrorNotice } from '../components/Forbidden'
import { RevisionConflictNotice } from '../components/RevisionConflictNotice'
import ModelSurfacesPanel from '../components/ModelSurfacesPanel'
import OpenBatches from '../components/OpenBatches'
import { describeApiError, isRevisionConflict, isRevisionRequired } from '../api/errors'
import { formatCount, formatMoney, formatTotal, UNKNOWN } from '../api/usage'
import { PROVIDER_IDS, PROVIDER_LABELS, type ProviderId } from '../api/modelSurfaces'

/** Proper names for provider ids the catalog uses that are not surface providers. */
const EXTRA_PROVIDER_LABELS: Record<string, string> = { google: 'Google' }
const providerLabel = (id: string) => PROVIDER_LABELS[id as ProviderId] ?? EXTRA_PROVIDER_LABELS[id] ?? id

type TabId = 'providers' | 'routes' | 'costs' | 'surfaces' | 'batches'

const getRoutes = () => authenticatedRequest<LLMRouteConfig[]>('/api/v1/llm/routes')

function budgetDailyCostInput(b?: UsageBudget): string {
  if (b?.max_daily_cost?.amount != null) return formatMoney(b.max_daily_cost.amount, b.max_daily_cost.scale)
  if (b?.max_daily_cost_usd != null) return String(b.max_daily_cost_usd)
  return ''
}

function formatRouteBudgetThresholds(b: UsageBudget): string {
  const parts: string[] = []
  if (b.max_daily_cost) {
    parts.push(`${formatTotal(b.max_daily_cost)}/day`)
  } else if (b.max_daily_cost_usd != null) {
    parts.push(`$${b.max_daily_cost_usd}/day`)
  } else {
    parts.push('no daily threshold')
  }
  if (b.max_monthly_cost) {
    parts.push(`${formatTotal(b.max_monthly_cost)}/month`)
  } else if (b.max_monthly_cost_usd != null) {
    parts.push(`$${b.max_monthly_cost_usd}/month`)
  }
  if (b.max_daily_tokens != null) {
    parts.push(`${formatCount(b.max_daily_tokens)} tokens/day`)
  }
  const alertSuffix = (b.alert_threshold_pct ?? 0) > 0 ? ` (alert at ${b.alert_threshold_pct}%)` : ''
  return `${parts.join(', ')}${alertSuffix} — reporting threshold (warning only)`
}

interface RouteFormData {
  model_id: string
  backends: LLMBackend[]
  fallbacks: string[]
  /** The cost is the text typed: empty means no daily threshold, so a typed 0 can be refused instead of dropped. */
  budget: {
    max_daily_cost_usd: string
    alert_threshold_pct: number
  }
}

export default function LLMPlex() {
  const [tab, setTab] = useState<TabId>('providers')
  const [showRouteForm, setShowRouteForm] = useState(false)
  const [editingRoute, setEditingRoute] = useState<LLMRouteConfig | null>(null)
  const [formData, setFormData] = useState<RouteFormData>({
    model_id: '',
    backends: [],
    fallbacks: [],
    budget: { max_daily_cost_usd: '', alert_threshold_pct: 80 }
  })
  const [fallbackDraft, setFallbackDraft] = useState('')
  const [formError, setFormError] = useState('')
  const [formMutationError, setFormMutationError] = useState<unknown>(null)
  const [deleteConfirm, setDeleteConfirm] = useState<string | null>(null)
  const [deleteError, setDeleteError] = useState<unknown>(null)

  const queryClient = useQueryClient()
  const toast = useToast()
  // The form opens inline; focus goes to its first field, and back to whatever opened it when it closes.
  const formRef = useRef<HTMLFormElement>(null)
  const opener = useRef<HTMLElement | null>(null)
  const catalog = useQuery({ queryKey: ['catalog', 'llmplex'], queryFn: () => getCatalog('llmplex') })
  const instances = useQuery({ queryKey: ['instances', 'llmplex'], queryFn: () => listInstances('llmplex') })
  const routes = useQuery({ queryKey: ['llm-routes'], queryFn: getRoutes })
  const ownTab = tab === 'surfaces' || tab === 'batches' // these tabs load and report their own data
  const activeLoading = ownTab ? false : tab === 'providers' ? catalog.isLoading || instances.isLoading : tab === 'routes' ? routes.isLoading : false
  const activeError = ownTab ? null : tab === 'providers' ? catalog.error ?? instances.error : tab === 'routes' ? routes.error : null

  const closeRouteForm = () => {
    setShowRouteForm(false)
    setEditingRoute(null)
    setFormError('')
    setFormMutationError(null)
    const el = opener.current
    opener.current = null
    if (el?.isConnected) setTimeout(() => el.focus(), 0)
  }
  useEffect(() => {
    if (showRouteForm) formRef.current?.querySelector<HTMLElement>('input:not([disabled])')?.focus()
  }, [showRouteForm, editingRoute])

  const putRouteMutation = useMutation({
    mutationFn: ({ modelId, config }: { modelId: string; config: Partial<LLMRouteConfig> }) =>
      putLLMRoute(modelId, config),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['llm-routes'] })
      toast.success('Route saved.')
      closeRouteForm()
    },
    onError: (error: unknown) => {
      setFormError('')
      setFormMutationError(error)
    },
  })

  const deleteRouteMutation = useMutation({
    mutationFn: (modelId: string) => deleteLLMRoute(modelId, routes.data?.find(route => route.model_id === modelId)?.revision),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['llm-routes'] })
      toast.success('Route deleted.')
      setDeleteError(null)
      setDeleteConfirm(null)
    },
    onError: (error: unknown) => setDeleteError(error),
  })

  const openNewRouteForm = (event: { currentTarget: HTMLElement }) => {
    opener.current = event.currentTarget
    setFormData({
      model_id: '',
      backends: [],
      fallbacks: [],
      budget: { max_daily_cost_usd: '', alert_threshold_pct: 80 }
    })
    setFallbackDraft('')
    setFormError('')
    setFormMutationError(null)
    setEditingRoute(null)
    setShowRouteForm(true)
  }

  const populateEditForm = (route: LLMRouteConfig) => {
    setFormData({
      model_id: route.model_id,
      backends: route.backends,
      fallbacks: route.fallbacks || [],
      budget: route.budget
        ? { max_daily_cost_usd: budgetDailyCostInput(route.budget), alert_threshold_pct: route.budget.alert_threshold_pct ?? 80 }
        : { max_daily_cost_usd: '', alert_threshold_pct: 80 }
    })
    setFallbackDraft('')
    setFormError('')
    setFormMutationError(null)
    setEditingRoute(route)
    setShowRouteForm(true)
  }

  const openEditRouteForm = (route: LLMRouteConfig, event: { currentTarget: HTMLElement }) => {
    opener.current = event.currentTarget
    populateEditForm(route)
  }

  const addBackend = () => {
    setFormData({
      ...formData,
      backends: [
        ...formData.backends,
        { provider: PROVIDER_IDS[0], model_id: '', weight: 100, enabled: true }
      ]
    })
  }

  const updateBackend = (index: number, field: keyof LLMBackend, value: string | number | boolean) => {
    const updated = [...formData.backends]
    updated[index] = { ...updated[index], [field]: value }
    setFormData({ ...formData, backends: updated })
  }

  const removeBackend = (index: number) => {
    setFormData({
      ...formData,
      backends: formData.backends.filter((_, i) => i !== index)
    })
  }

  const addFallback = () => {
    const fallback = fallbackDraft.trim()
    if (!fallback) return
    if (!formData.fallbacks.includes(fallback)) setFormData({ ...formData, fallbacks: [...formData.fallbacks, fallback] })
    setFallbackDraft('')
  }

  const removeFallback = (index: number) => {
    setFormData({
      ...formData,
      fallbacks: formData.fallbacks.filter((_, i) => i !== index)
    })
  }

  const saveRoute = () => {
    if (!formData.model_id) {
      setFormError('Model ID is required.')
      setFormMutationError(null)
      return
    }
    if (formData.backends.length === 0) {
      setFormError('At least one backend is required.')
      setFormMutationError(null)
      return
    }

    // An empty cost means no daily threshold. A typed 0 would be dropped by the API (omitempty) and read as "no threshold", so it is refused.
    const costText = formData.budget.max_daily_cost_usd.trim()
    const storedBudget = editingRoute?.budget ? { ...editingRoute.budget } : undefined
    const dailyCostUnchanged = !!editingRoute && costText === budgetDailyCostInput(editingRoute.budget)
    let budget: UsageBudget | undefined
    if (costText !== '') {
      const cost = Number(costText)
      if (!Number.isFinite(cost) || cost <= 0) {
        setFormError('Max daily cost must be greater than 0. Leave it empty for no daily threshold.')
        setFormMutationError(null)
        return
      }
      if (dailyCostUnchanged && storedBudget) {
        budget = { ...storedBudget, alert_threshold_pct: formData.budget.alert_threshold_pct }
      } else {
        const nextBudget: UsageBudget = {
          ...(storedBudget ?? {}),
          max_daily_cost_usd: cost,
          alert_threshold_pct: formData.budget.alert_threshold_pct,
        }
        delete nextBudget.max_daily_cost
        budget = nextBudget
      }
    } else if (storedBudget) {
      const nextBudget: UsageBudget = { ...storedBudget }
      delete nextBudget.max_daily_cost
      delete nextBudget.max_daily_cost_usd
      const hasOtherThresholds =
        nextBudget.max_monthly_cost != null ||
        nextBudget.max_monthly_cost_usd != null ||
        nextBudget.max_daily_tokens != null
      if (hasOtherThresholds) {
        nextBudget.alert_threshold_pct = formData.budget.alert_threshold_pct
        budget = nextBudget
      }
    }
    setFormError('')
    setFormMutationError(null)

    const nextConfig: Partial<LLMRouteConfig> = {
      ...(editingRoute ?? {}),
      revision: editingRoute?.revision ?? 0,
      model_id: formData.model_id,
      backends: formData.backends,
      ...(formData.fallbacks.length > 0 ? { fallbacks: formData.fallbacks } : {}),
      ...(budget ? { budget } : {}),
    }
    if (formData.fallbacks.length === 0) delete nextConfig.fallbacks
    if (!budget) delete nextConfig.budget

    putRouteMutation.mutate({
      modelId: formData.model_id,
      config: nextConfig,
    })
  }

  const retryActive = () => { if (tab === 'providers') { void catalog.refetch(); void instances.refetch() } else void routes.refetch() }
  const templates = catalog.data?.templates ?? []
  const tabs: readonly TabItem<TabId>[] = [
    { id: 'providers', label: 'Models', count: catalog.data?.total },
    { id: 'routes', label: 'Routes', count: routes.data?.length },
    { id: 'costs', label: 'Costs' },
    { id: 'surfaces', label: 'Surfaces' },
    { id: 'batches', label: 'Batches' },
  ]

  return (
    <Page>
      <PageHeader
        module="llmplex"
        title="LLMPlex"
        description={metaOf('llmplex').description}
        actions={<LinkButton variant="primary" to="/deploy?plane=llmplex">Deploy LLM instance</LinkButton>}
      />

      <Tabs label="LLMPlex views" items={tabs} value={tab} onChange={setTab}>
        {activeLoading && <Loading label={tab === 'routes' ? 'Loading routes' : 'Loading providers'} />}
        {activeError && <ErrorNotice error={activeError} what={tab === 'routes' ? 'routes' : 'providers'} onRetry={retryActive} />}

        {tab === 'surfaces' && <ModelSurfacesPanel />}
        {tab === 'batches' && <OpenBatches />}

        {tab === 'providers' && !activeLoading && !activeError && (
          <div className="space-y-8">
            <Section title="Model catalog" description="Templates you can deploy as LLM instances, with list prices per million tokens.">
              {templates.length > 0 ? (
                <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
                  {templates.map((t) => (
                    <Panel key={t.id} className="space-y-2">
                      <div className="flex items-start justify-between gap-2">
                        <p className="font-medium text-fg">{t.name}</p>
                        <span className="text-xs text-muted">{t.provider ? providerLabel(t.provider) : UNKNOWN}</span>
                      </div>
                      <p className="text-sm text-muted">{t.description}</p>
                      {t.pricing && (
                        <p className="text-xs text-muted">
                          {t.pricing.input == null ? UNKNOWN : `$${t.pricing.input}`}/M input &middot; {t.pricing.output == null ? UNKNOWN : `$${t.pricing.output}`}/M output
                        </p>
                      )}
                      {t.capabilities && t.capabilities.length > 0 && (
                        <div className="flex flex-wrap gap-1">
                          {t.capabilities.map((cap) => <Badge key={cap}>{cap}</Badge>)}
                        </div>
                      )}
                    </Panel>
                  ))}
                </div>
              ) : (
                <EmptyState>The catalog has no model templates.</EmptyState>
              )}
            </Section>

            <Section title="Deployed LLM instances">
              {instances.data && instances.data.length > 0 ? (
                <Table caption="Deployed LLM instances">
                  <thead>
                    <tr>
                      <Th>Model</Th>
                      <Th>Template</Th>
                      <Th>Status</Th>
                    </tr>
                  </thead>
                  <tbody>
                    {instances.data.map((inst) => (
                      <tr key={inst.id}>
                        <Td><TextLink to={`/instances/${encodeURIComponent(inst.id)}`} className="font-medium">{inst.display_name || inst.id}</TextLink></Td>
                        <Td muted>{inst.template_id}</Td>
                        <Td><StatusBadge status={inst.status} /></Td>
                      </tr>
                    ))}
                  </tbody>
                </Table>
              ) : (
                <EmptyState action={<LinkButton to="/deploy?plane=llmplex">Deploy LLM instance</LinkButton>}>
                  No LLM instances are deployed. Deploying one needs a template from the catalog and the admin or deployer role.
                </EmptyState>
              )}
            </Section>
          </div>
        )}

        {tab === 'routes' && !activeLoading && !activeError && (
          <Section
            title="Routing rules"
            description="Each rule sends requests for a model to weighted backends, with optional fallbacks and warning-only reporting thresholds."
            actions={<Button variant="primary" onClick={openNewRouteForm}>Add route</Button>}
          >
            {showRouteForm && (
              <form
                ref={formRef}
                aria-label={editingRoute ? `Edit route ${editingRoute.model_id}` : 'Add route'}
                noValidate
                onSubmit={(e) => { e.preventDefault(); saveRoute() }}
                onKeyDown={(e: KeyboardEvent) => { if (e.key === 'Escape') closeRouteForm() }}
              >
                <Panel className="max-w-2xl space-y-5">
                  <Section as="div" level={3} title={editingRoute ? `Edit route ${editingRoute.model_id}` : 'Add route'} />

                  <Field label="Model ID" hint={editingRoute ? 'The model ID of an existing route cannot be changed.' : undefined}>
                    {(c) => (
                      <input
                        {...c}
                        type="text"
                        value={formData.model_id}
                        onChange={(e) => setFormData({ ...formData, model_id: e.target.value })}
                        disabled={!!editingRoute}
                        className={inputClass}
                        placeholder="e.g., gemini-2.5-flash"
                      />
                    )}
                  </Field>

                  <Section
                    level={4}
                    title="Backends"
                    actions={<Button size="sm" onClick={addBackend}>Add backend</Button>}
                  >
                    {formData.backends.map((backend, idx) => (
                      <div key={idx} className="flex flex-wrap items-end gap-2 rounded-md border border-line p-3">
                        <Field label="Provider" className="w-48">
                          {(c) => (
                            <select
                              {...c}
                              value={backend.provider}
                              onChange={(e) => updateBackend(idx, 'provider', e.target.value)}
                              className={selectClass}
                            >
                              {!(PROVIDER_IDS as readonly string[]).includes(backend.provider) && <option value={backend.provider}>{backend.provider}</option>}
                              {PROVIDER_IDS.map(p => <option key={p} value={p}>{providerLabel(p)}</option>)}
                            </select>
                          )}
                        </Field>
                        <Field label="Backend model ID" className="min-w-40 flex-1">
                          {(c) => (
                            <input
                              {...c}
                              type="text"
                              value={backend.model_id}
                              onChange={(e) => updateBackend(idx, 'model_id', e.target.value)}
                              className={inputClass}
                            />
                          )}
                        </Field>
                        <Field label="Weight (%)" className="w-24">
                          {(c) => (
                            <input
                              {...c}
                              type="number"
                              value={backend.weight}
                              onChange={(e) => updateBackend(idx, 'weight', parseInt(e.target.value) || 0)}
                              className={inputClass}
                            />
                          )}
                        </Field>
                        <label className="flex h-9 items-center gap-1.5 text-sm text-fg">
                          <input
                            type="checkbox"
                            className={checkboxClass}
                            checked={backend.enabled}
                            onChange={(e) => updateBackend(idx, 'enabled', e.target.checked)}
                          />
                          Enabled
                        </label>
                        <Button size="sm" variant="danger" aria-label={`Remove backend ${idx + 1}`} onClick={() => removeBackend(idx)}>Remove</Button>
                      </div>
                    ))}
                    {formData.backends.length === 0 && (
                      <EmptyState>No backends yet. Add one to say where this model&rsquo;s requests go.</EmptyState>
                    )}
                  </Section>

                  <Section level={4} title="Fallback models (optional)">
                    <Field label="Fallback model ID" hint="Press Enter or choose Add fallback.">
                      {(c) => (
                        <div className="flex gap-2">
                          <input
                            {...c}
                            type="text"
                            value={fallbackDraft}
                            onChange={(e) => setFallbackDraft(e.target.value)}
                            onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); addFallback() } }}
                            className={inputClass}
                          />
                          <Button onClick={addFallback}>Add fallback</Button>
                        </div>
                      )}
                    </Field>
                    {formData.fallbacks.length > 0 && (
                      <ul className="space-y-1">
                        {formData.fallbacks.map((fb, idx) => (
                          <li key={idx} className="flex items-center gap-2 text-sm">
                            <span className="text-muted">{fb}</span>
                            <Button variant="link" aria-label={`Remove fallback ${fb}`} onClick={() => removeFallback(idx)}>Remove</Button>
                          </li>
                        ))}
                      </ul>
                    )}
                  </Section>

                  <Section level={4} title="Reporting threshold (warning only, optional)">
                    <div className="grid gap-3 sm:grid-cols-2">
                      <Field label="Max daily cost (USD)" hint="Warning-only reporting threshold (does not enforce a hard cap). Leave empty for no daily threshold.">
                        {(c) => (
                          <input
                            {...c}
                            type="number"
                            value={formData.budget.max_daily_cost_usd}
                            onChange={(e) => setFormData({
                              ...formData,
                              budget: { ...formData.budget, max_daily_cost_usd: e.target.value }
                            })}
                            className={inputClass}
                            step="0.01"
                          />
                        )}
                      </Field>
                      <Field label="Alert threshold (%)">
                        {(c) => (
                          <input
                            {...c}
                            type="number"
                            value={formData.budget.alert_threshold_pct}
                            onChange={(e) => setFormData({
                              ...formData,
                              budget: { ...formData.budget, alert_threshold_pct: parseInt(e.target.value) || 0 }
                            })}
                            className={inputClass}
                          />
                        )}
                      </Field>
                    </div>
                    {editingRoute && (
                      <p className="text-xs text-muted">
                        Existing route settings outside this form (monthly thresholds, token thresholds, cache TTL, and rate limits) are preserved when saving.
                      </p>
                    )}
                  </Section>

                  {formError && <Notice tone="denied" role="alert">{formError}</Notice>}
                  {formMutationError != null && (
                    isRevisionConflict(formMutationError) || isRevisionRequired(formMutationError) ? (
                      <RevisionConflictNotice
                        error={formMutationError}
                        loading={routes.isFetching}
                        resource={editingRoute ? `LLM route ${editingRoute.model_id}` : 'LLM route'}
                        onReload={async () => {
                          const refreshed = await routes.refetch()
                          const latest = refreshed.data?.find((r) => r.model_id === (editingRoute?.model_id ?? formData.model_id))
                          if (latest) populateEditForm(latest)
                          else setFormMutationError(null)
                        }}
                      />
                    ) : (
                      <Notice tone="denied" role="alert">{describeApiError(formMutationError, { action: 'save LLM route' }).summary}</Notice>
                    )
                  )}

                  <div className="flex gap-2">
                    <Button type="submit" variant="primary" disabled={putRouteMutation.isPending}>
                      {putRouteMutation.isPending ? 'Saving…' : 'Save route'}
                    </Button>
                    <Button onClick={closeRouteForm}>Cancel</Button>
                  </div>
                </Panel>
              </form>
            )}

            {routes.data && routes.data.length > 0 ? (
              <div className="space-y-4">
                {routes.data.map((rc) => (
                  <Panel key={rc.model_id} className="space-y-3">
                    <div className="flex items-start justify-between gap-3">
                      <p className="min-w-0 break-words font-medium text-fg">{rc.model_id}</p>
                      <div className="flex shrink-0 gap-2">
                        <Button size="sm" aria-label={`Edit route ${rc.model_id}`} onClick={(e) => openEditRouteForm(rc, e)}>Edit</Button>
                        <Button size="sm" variant="danger" aria-label={`Delete route ${rc.model_id}`} onClick={() => { setDeleteError(null); setDeleteConfirm(rc.model_id) }}>Delete</Button>
                      </div>
                    </div>
                    <div className="space-y-2">
                      {rc.backends.map((b, i) => (
                        <div key={i} className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
                          <StatusBadge status={b.enabled ? 'enabled' : 'disabled'} />
                          <span className="font-medium text-fg">{providerLabel(b.provider)}</span>
                          <span className="text-muted">{b.model_id}</span>
                          <div className="hidden min-w-16 flex-1 sm:block">
                            <div className="h-1.5 rounded-full bg-surface">
                              <div className="h-1.5 rounded-full bg-fg" style={{ width: `${b.weight ?? 0}%` }} />
                            </div>
                          </div>
                          <span className="ml-auto w-12 text-right tabular-nums text-muted sm:ml-0">{b.weight == null ? UNKNOWN : `${b.weight}%`}</span>
                        </div>
                      ))}
                    </div>
                    {rc.fallbacks && rc.fallbacks.length > 0 && (
                      <p className="text-xs text-muted">
                        Fallback: {rc.fallbacks.join(' → ')}
                      </p>
                    )}
                    {rc.budget && (
                      <p className="text-xs text-muted">
                        Budget: {formatRouteBudgetThresholds(rc.budget)}
                      </p>
                    )}
                    {(rc.cache_ttl_seconds != null || rc.rate_limit != null) && (
                      <p className="text-xs text-muted">
                        {rc.cache_ttl_seconds != null && `Cache TTL: ${formatCount(rc.cache_ttl_seconds)} s`}
                        {rc.cache_ttl_seconds != null && rc.rate_limit != null && ' · '}
                        {rc.rate_limit != null && [
                          rc.rate_limit.requests_per_minute != null ? `${formatCount(rc.rate_limit.requests_per_minute)} req/min` : null,
                          rc.rate_limit.tokens_per_minute != null ? `${formatCount(rc.rate_limit.tokens_per_minute)} tok/min` : null,
                          typeof rc.rate_limit.burst_size === 'number' ? `burst ${formatCount(rc.rate_limit.burst_size)}` : null,
                        ].filter(Boolean).join(', ')}
                      </p>
                    )}
                    {deleteConfirm === rc.model_id && (
                      <ConfirmAction
                        message={<>Delete the route for <strong>{rc.model_id}</strong>? Requests for this model are no longer routed by it. This cannot be undone.</>}
                        pending={deleteRouteMutation.isPending}
                        pendingLabel="Deleting…"
                        error={deleteError == null ? undefined : (
                          isRevisionConflict(deleteError) || isRevisionRequired(deleteError) ? (
                            <RevisionConflictNotice
                              error={deleteError}
                              loading={routes.isFetching}
                              resource={`LLM route ${rc.model_id}`}
                              onReload={async () => { await routes.refetch(); setDeleteError(null) }}
                            />
                          ) : describeApiError(deleteError, { action: 'delete LLM route' }).summary
                        )}
                        onConfirm={() => deleteRouteMutation.mutate(rc.model_id)}
                        onCancel={() => { setDeleteError(null); setDeleteConfirm(null) }}
                      />
                    )}
                  </Panel>
                ))}
              </div>
            ) : (
              <EmptyState>No routing rules are configured. Add a route to send a model's requests to one or more backends.</EmptyState>
            )}

          </Section>
        )}

        {tab === 'costs' && <LedgerCosts />}
      </Tabs>
    </Page>
  )
}
