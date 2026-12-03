import { useState } from 'react'
import type { ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { Link } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useFocusTrap } from '../hooks/useFocusTrap'
import LedgerCosts from '../components/LedgerCosts'
import { getCatalog, listInstances, putLLMRoute, deleteLLMRoute, authenticatedRequest, type LLMBackend } from '../api/client'
import { Badge, Button, EmptyState, Field, LinkButton, Loading, LoadError, Notice, Page, PageHeader, Panel, Section, StatusBadge, Table, Tabs, Td, Th, checkboxClass, inputClass, selectClass } from '../components/ui'
import ModelSurfacesPanel from '../components/ModelSurfacesPanel'
import OpenBatches from '../components/OpenBatches'
import { UNKNOWN } from '../api/usage'
import { PROVIDER_IDS, PROVIDER_LABELS, type ProviderId } from '../api/modelSurfaces'

/** Proper names for provider ids the catalog uses that are not surface providers. */
const EXTRA_PROVIDER_LABELS: Record<string, string> = { google: 'Google' }
const providerLabel = (id: string) => PROVIDER_LABELS[id as ProviderId] ?? EXTRA_PROVIDER_LABELS[id] ?? id

type TabId = 'providers' | 'routes' | 'costs' | 'surfaces' | 'batches'
const TABS = [
  { id: 'providers', label: 'Providers' },
  { id: 'routes', label: 'Routes' },
  { id: 'costs', label: 'Costs' },
  { id: 'surfaces', label: 'Surfaces' },
  { id: 'batches', label: 'Batches' },
] as const

interface RouteConfig {
 revision?: number
  model_id: string
  backends: { provider: string; model_id: string; weight: number; enabled: boolean }[]
  fallbacks?: string[]
  cache_ttl_seconds?: number
  budget?: { max_daily_cost_usd?: number; max_monthly_cost_usd?: number; max_daily_tokens?: number; alert_threshold_pct?: number }
}


/** A modal dialog: portalled to the body so nothing stays clickable above the scrim, with focus kept inside until Escape or Cancel. */
function Modal({ label, onClose, scroll, children }: { label: string; onClose: () => void; scroll?: boolean; children: ReactNode }) {
  const ref = useFocusTrap<HTMLDivElement>(true, onClose)
  return createPortal(
    <div ref={ref} tabIndex={-1} role="dialog" aria-modal="true" aria-label={label} className={'fixed inset-0 z-50 flex justify-center scrim ' + (scroll ? 'items-start overflow-y-auto' : 'items-center')}>
      {children}
    </div>,
    document.body,
  )
}

const getRoutes = () => authenticatedRequest<RouteConfig[]>('/api/v1/llm/routes')

interface RouteFormData {
  model_id: string
  backends: LLMBackend[]
  fallbacks: string[]
  /** The cost is the text typed: empty means no budget, so a typed 0 can be refused instead of dropped. */
  budget: {
    max_daily_cost_usd: string
    alert_threshold_pct: number
  }
}

export default function LLMPlex() {
  const [tab, setTab] = useState<TabId>('providers')
  const [showRouteForm, setShowRouteForm] = useState(false)
  const [editingRoute, setEditingRoute] = useState<RouteConfig | null>(null)
  const [formData, setFormData] = useState<RouteFormData>({
    model_id: '',
    backends: [],
    fallbacks: [],
    budget: { max_daily_cost_usd: '', alert_threshold_pct: 80 }
  })
  const [fallbackDraft, setFallbackDraft] = useState('')
  const [formError, setFormError] = useState('')
  const [feedback, setFeedback] = useState<{ type: 'success' | 'error', message: string } | null>(null)
  const [deleteConfirm, setDeleteConfirm] = useState<string | null>(null)
  const [deleteError, setDeleteError] = useState('')

  const queryClient = useQueryClient()
  const catalog = useQuery({ queryKey: ['catalog', 'llmplex'], queryFn: () => getCatalog('llmplex') })
  const instances = useQuery({ queryKey: ['instances', 'llmplex'], queryFn: () => listInstances('llmplex') })
  const routes = useQuery({ queryKey: ['llm-routes'], queryFn: getRoutes })
  const ownTab = tab === 'surfaces' || tab === 'batches' // these tabs load and report their own data
  const activeLoading = ownTab ? false : tab === 'providers' ? catalog.isLoading || instances.isLoading : tab === 'routes' ? routes.isLoading : false
  const activeError = ownTab ? null : tab === 'providers' ? catalog.error ?? instances.error : tab === 'routes' ? routes.error : null

  const putRouteMutation = useMutation({
    mutationFn: ({ modelId, config }: { modelId: string; config: Partial<RouteConfig> }) =>
      putLLMRoute(modelId, config),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['llm-routes'] })
      setFeedback({ type: 'success', message: 'Route saved.' })
      setShowRouteForm(false)
      setEditingRoute(null)
      setTimeout(() => setFeedback(null), 3000)
    },
    onError: (error: Error) => setFormError(error.message),
  })

  const deleteRouteMutation = useMutation({
    mutationFn: (modelId: string) => deleteLLMRoute(modelId, routes.data?.find(route => route.model_id === modelId)?.revision),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['llm-routes'] })
      setFeedback({ type: 'success', message: 'Route deleted.' })
      setDeleteConfirm(null)
      setTimeout(() => setFeedback(null), 3000)
    },
    onError: (error: Error) => setDeleteError(error.message),
  })

  const openNewRouteForm = () => {
    setFormData({
      model_id: '',
      backends: [],
      fallbacks: [],
      budget: { max_daily_cost_usd: '', alert_threshold_pct: 80 }
    })
    setFallbackDraft('')
    setFormError('')
    setEditingRoute(null)
    setShowRouteForm(true)
  }

  const openEditRouteForm = (route: RouteConfig) => {
    setFormData({
      model_id: route.model_id,
      backends: route.backends,
      fallbacks: route.fallbacks || [],
      budget: route.budget
        ? { max_daily_cost_usd: route.budget.max_daily_cost_usd == null ? '' : String(route.budget.max_daily_cost_usd), alert_threshold_pct: route.budget.alert_threshold_pct ?? 80 }
        : { max_daily_cost_usd: '', alert_threshold_pct: 80 }
    })
    setFallbackDraft('')
    setFormError('')
    setEditingRoute(route)
    setShowRouteForm(true)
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
      return
    }
    if (formData.backends.length === 0) {
      setFormError('At least one backend is required.')
      return
    }

    // An empty cost means no budget. A typed 0 would be dropped by the API (omitempty) and read as "no cap", so it is refused.
    const costText = formData.budget.max_daily_cost_usd.trim()
    let budget: { max_daily_cost_usd: number; alert_threshold_pct: number } | undefined
    if (costText !== '') {
      const cost = Number(costText)
      if (!Number.isFinite(cost) || cost <= 0) {
        setFormError('Max daily cost must be greater than 0. Leave it empty for no budget.')
        return
      }
      budget = { max_daily_cost_usd: cost, alert_threshold_pct: formData.budget.alert_threshold_pct }
    }
    setFormError('')

    putRouteMutation.mutate({
      modelId: formData.model_id,
      config: {
        revision: editingRoute?.revision ?? 0,
        model_id: formData.model_id,
        backends: formData.backends,
        fallbacks: formData.fallbacks.length > 0 ? formData.fallbacks : undefined,
        budget
      }
    })
  }

  const retryActive = () => { if (tab === 'providers') { void catalog.refetch(); void instances.refetch() } else void routes.refetch() }
  const templates = catalog.data?.templates ?? []

  return (
    <Page>
      <PageHeader
        module="llmplex"
        title="LLMPlex"
        description="Model providers behind AIPlex: which models are available, how requests are routed to them, and what they cost."
      />

      <Tabs label="LLMPlex views" items={TABS} value={tab} onChange={setTab}>
        {activeLoading && <Loading label={tab === 'routes' ? 'Loading routes' : 'Loading providers'} />}
        {activeError && <LoadError what={tab === 'routes' ? 'routes' : 'providers'} error={activeError} onRetry={retryActive} />}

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
                        <Td><Link to={`/instances/${encodeURIComponent(inst.id)}`} className="font-medium text-brand-600 hover:underline">{inst.display_name || inst.id}</Link></Td>
                        <Td muted>{inst.template_id}</Td>
                        <Td><StatusBadge status={inst.status} /></Td>
                      </tr>
                    ))}
                  </tbody>
                </Table>
              ) : (
                <EmptyState action={<LinkButton to="/deploy">Deploy an instance</LinkButton>}>
                  No LLM instances are deployed. Deploying one needs a template from the catalog and the admin or deployer role.
                </EmptyState>
              )}
            </Section>
          </div>
        )}

        {tab === 'routes' && !activeLoading && !activeError && (
          <Section
            title="Routing rules"
            description="Each rule sends requests for a model to weighted backends, with optional fallbacks and a daily budget."
            actions={<Button variant="primary" onClick={openNewRouteForm}>Add route</Button>}
          >
            {feedback && <Notice tone={feedback.type === 'success' ? 'ok' : 'denied'} role="status">{feedback.message}</Notice>}

            {routes.data && routes.data.length > 0 ? (
              <div className="space-y-4">
                {routes.data.map((rc) => (
                  <Panel key={rc.model_id} className="space-y-3">
                    <div className="flex items-start justify-between gap-3">
                      <p className="min-w-0 break-words font-medium text-fg">{rc.model_id}</p>
                      <div className="flex shrink-0 gap-2">
                        <Button size="sm" aria-label={`Edit route ${rc.model_id}`} onClick={() => openEditRouteForm(rc)}>Edit</Button>
                        <Button size="sm" variant="danger" aria-label={`Delete route ${rc.model_id}`} onClick={() => { setDeleteError(''); setDeleteConfirm(rc.model_id) }}>Delete</Button>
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
                        Budget: {rc.budget.max_daily_cost_usd == null ? 'no daily cap' : `$${rc.budget.max_daily_cost_usd}/day`}
                        {rc.budget.max_monthly_cost_usd != null && `, $${rc.budget.max_monthly_cost_usd}/month`}
                        {rc.budget.max_daily_tokens != null && `, ${rc.budget.max_daily_tokens} tokens/day`}
                        {(rc.budget.alert_threshold_pct ?? 0) > 0 && ` (alert at ${rc.budget.alert_threshold_pct}%)`}
                      </p>
                    )}
                  </Panel>
                ))}
              </div>
            ) : (
              <EmptyState>No routing rules are configured. Add a route to send a model's requests to one or more backends.</EmptyState>
            )}

            {deleteConfirm && (
              <Modal label="Delete route" onClose={() => setDeleteConfirm(null)}>
                <Panel className="mx-4 w-full max-w-md space-y-4">
                  <Section level={3} title="Delete route" description={<>Delete the route for <strong>{deleteConfirm}</strong>? This cannot be undone.</>} />
                  {deleteError && <Notice tone="denied" role="alert">{deleteError}</Notice>}
                  <div className="flex gap-2">
                    <Button variant="danger" onClick={() => deleteRouteMutation.mutate(deleteConfirm)} disabled={deleteRouteMutation.isPending}>
                      {deleteRouteMutation.isPending ? 'Deleting…' : 'Delete route'}
                    </Button>
                    <Button onClick={() => setDeleteConfirm(null)}>Cancel</Button>
                  </div>
                </Panel>
              </Modal>
            )}

            {showRouteForm && (
              <Modal label={editingRoute ? `Edit route ${editingRoute.model_id}` : 'Add route'} scroll onClose={() => { setShowRouteForm(false); setEditingRoute(null) }}>
                <Panel className="mx-4 my-8 w-full max-w-2xl space-y-5">
                  <Section level={3} title={editingRoute ? `Edit route ${editingRoute.model_id}` : 'Add route'} />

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
                    level={3}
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
                      <p className="text-sm text-muted">No backends yet. Add one to say where this model's requests go.</p>
                    )}
                  </Section>

                  <Section level={3} title="Fallback models (optional)">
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

                  <Section level={3} title="Budget (optional)">
                    <div className="grid gap-3 sm:grid-cols-2">
                      <Field label="Max daily cost (USD)" hint="Leave empty for no budget.">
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
                  </Section>

                  {formError && <Notice tone="denied" role="alert">{formError}</Notice>}

                  <div className="flex gap-2">
                    <Button variant="primary" onClick={saveRoute} disabled={putRouteMutation.isPending}>
                      {putRouteMutation.isPending ? 'Saving…' : 'Save route'}
                    </Button>
                    <Button
                      onClick={() => {
                        setShowRouteForm(false)
                        setEditingRoute(null)
                      }}
                    >
                      Cancel
                    </Button>
                  </div>
                </Panel>
              </Modal>
            )}
          </Section>
        )}

        {tab === 'costs' && <LedgerCosts />}
      </Tabs>
    </Page>
  )
}
