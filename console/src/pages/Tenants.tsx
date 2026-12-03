import { useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  deleteTenant,
  getTenantSummary,
  listTenants,
  putTenant,
  type IsolationTier,
  type TenantStatus,
  type TenantView,
} from '../api/tenants'
import { formatTotal } from '../api/usage'
import { ErrorNotice } from '../components/Forbidden'
import { useToast } from '../components/Toast'
import { useAccess } from '../hooks/useAccess'

const ISOLATION_LABELS: Record<IsolationTier, { label: string; hint: string }> = {
  shared: { label: 'Shared tables', hint: 'Partitioned by verified tenant_id column' },
  'dedicated-schema': { label: 'Dedicated schema', hint: 'Isolated PostgreSQL schema per tenant' },
  'dedicated-db': { label: 'Dedicated database', hint: 'Separate database / Cloud SQL instance' },
}

const EMPTY_FORM = {
  id: '',
  display_name: '',
  description: '',
  status: 'active' as TenantStatus,
  isolation_tier: 'shared' as IsolationTier,
  allowed_domains: '',
  default_budget_usd: '',
  contact_email: '',
}

export default function Tenants() {
  const qc = useQueryClient()
  const toast = useToast()
  const access = useAccess()
  const [editing, setEditing] = useState<TenantView | null>(null)
  const [showForm, setShowForm] = useState(false)
  const [form, setForm] = useState(EMPTY_FORM)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [search, setSearch] = useState('')

  const query = useQuery({
    queryKey: ['tenants'],
    queryFn: listTenants,
    retry: false,
  })

  const summaryQuery = useQuery({
    queryKey: ['tenant-summary', selectedId],
    queryFn: () => getTenantSummary(selectedId!),
    enabled: !!selectedId,
    retry: false,
  })

  const saveMut = useMutation({
    mutationFn: async () => {
      const id = (editing ? editing.id : form.id).trim().toLowerCase()
      const domains = form.allowed_domains
        .split(',')
        .map((d) => d.trim())
        .filter(Boolean)
      const budget = form.default_budget_usd.trim() ? Number(form.default_budget_usd) : undefined
      return putTenant(
        id,
        {
          display_name: form.display_name.trim(),
          description: form.description.trim() || undefined,
          status: form.status,
          isolation_tier: form.isolation_tier,
          allowed_domains: domains.length ? domains : undefined,
          default_budget_usd: Number.isFinite(budget) ? budget : undefined,
          contact_email: form.contact_email.trim() || undefined,
        },
        editing?.revision,
      )
    },
    onSuccess: (saved) => {
      qc.invalidateQueries({ queryKey: ['tenants'] })
      toast.success(`Tenant "${saved.id}" saved.`)
      setShowForm(false)
      setEditing(null)
      setForm(EMPTY_FORM)
    },
    onError: (err) => toast.error(err instanceof Error ? err.message : 'Failed to save tenant.'),
  })

  const delMut = useMutation({
    mutationFn: (t: TenantView) => deleteTenant(t.id, t.revision),
    onSuccess: (_, t) => {
      qc.invalidateQueries({ queryKey: ['tenants'] })
      if (selectedId === t.id) setSelectedId(null)
      toast.success(`Tenant "${t.id}" deleted.`)
    },
    onError: (err) => toast.error(err instanceof Error ? err.message : 'Failed to delete tenant.'),
  })

  function openCreate() {
    setEditing(null)
    setForm(EMPTY_FORM)
    setShowForm(true)
  }

  function openEdit(t: TenantView) {
    setEditing(t)
    setForm({
      id: t.id,
      display_name: t.spec.display_name || t.id,
      description: t.spec.description || '',
      status: t.spec.status || 'active',
      isolation_tier: t.spec.isolation_tier || 'shared',
      allowed_domains: (t.spec.allowed_domains ?? []).join(', '),
      default_budget_usd: t.spec.default_budget_usd ? String(t.spec.default_budget_usd) : '',
      contact_email: t.spec.contact_email || '',
    })
    setShowForm(true)
  }

  function handleSubmit(e: FormEvent) {
    e.preventDefault()
    saveMut.mutate()
  }

  const data = query.data
  const tenants = (data?.tenants ?? []).filter((t) => {
    if (!search.trim()) return true
    const q = search.toLowerCase()
    return (
      t.id.toLowerCase().includes(q) ||
      (t.spec.display_name ?? '').toLowerCase().includes(q) ||
      (t.spec.allowed_domains ?? []).some((d) => d.toLowerCase().includes(q))
    )
  })
  const totalAPs = tenants.reduce((s, t) => s + t.counts.access_points, 0)
  const totalBudgets = tenants.reduce((s, t) => s + t.counts.budgets, 0)
  const total24hReqs = tenants.reduce((s, t) => s + (t.usage_24h?.requests ?? 0), 0)

  return (
    <div className="space-y-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="space-y-1">
          <div className="flex items-center gap-2.5">
            <h1 className="text-2xl font-bold tracking-tight">Tenants</h1>
            <span className="inline-flex items-center rounded-md border border-line bg-surface px-2 py-0.5 text-xs font-medium text-fg">
              {data?.tenancy_mode === 'multi' ? 'Multi-tenant mode' : 'Single-tenant mode'}
            </span>
          </div>
          <p className="text-sm text-muted">
            Manage single-tenant and multi-tenant isolation posture from one pane of glass. Tenant boundaries are always enforced from verified <code className="font-mono text-xs">aiplex:tenant:&lt;id&gt;</code> identity claims — never from untrusted headers.
          </p>
        </div>
        <button
          type="button"
          onClick={openCreate}
          className="rounded-md bg-brand-600 px-4 py-2 text-sm font-medium text-brand-contrast hover:bg-brand-700 transition-colors"
        >
          Register tenant
        </button>
      </header>

      {/* Fleet KPI strip */}
      <section aria-label="Tenant fleet summary" className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4">
        <div className="rounded-md border border-line bg-canvas p-4">
          <p className="text-xs font-medium text-muted">Active tenants</p>
          <p className="mt-1 text-2xl font-semibold tabular-nums">{data ? data.tenants.length : '—'}</p>
          <p className="mt-1 text-xs text-muted">
            Home tenant: <code className="font-mono">{data?.home_tenant || access.homeTenant || 'default'}</code>
          </p>
        </div>
        <div className="rounded-md border border-line bg-canvas p-4">
          <p className="text-xs font-medium text-muted">Access points (fleet)</p>
          <p className="mt-1 text-2xl font-semibold tabular-nums">{data ? totalAPs : '—'}</p>
          <p className="mt-1 text-xs text-muted">Across all visible tenants</p>
        </div>
        <div className="rounded-md border border-line bg-canvas p-4">
          <p className="text-xs font-medium text-muted">Configured budgets</p>
          <p className="mt-1 text-2xl font-semibold tabular-nums">{data ? totalBudgets : '—'}</p>
          <p className="mt-1 text-xs text-muted">QuotaPlex cost &amp; rate guardrails</p>
        </div>
        <div className="rounded-md border border-line bg-canvas p-4">
          <p className="text-xs font-medium text-muted">Requests (24h)</p>
          <p className="mt-1 text-2xl font-semibold tabular-nums">{data ? total24hReqs.toLocaleString() : '—'}</p>
          <p className="mt-1 text-xs text-muted">Verified ledger traffic</p>
        </div>
      </section>

      {showForm && (
        <form
          onSubmit={handleSubmit}
          aria-label={editing ? 'Edit tenant' : 'Register tenant'}
          className="rounded-md border border-line bg-canvas p-5 space-y-4"
        >
          <div className="flex items-center justify-between">
            <h2 className="text-base font-semibold">{editing ? `Edit tenant: ${editing.id}` : 'Register new tenant'}</h2>
            <button type="button" onClick={() => setShowForm(false)} className="text-xs text-muted hover:text-fg">Cancel</button>
          </div>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            <div>
              <label htmlFor="tenant-id" className="block text-xs font-medium text-fg mb-1">Tenant ID</label>
              <input
                id="tenant-id"
                type="text"
                required
                disabled={!!editing}
                value={form.id}
                onChange={(e) => setForm({ ...form, id: e.target.value })}
                placeholder="payments-org"
                className="w-full rounded-md border border-line bg-transparent px-3 py-1.5 text-sm font-mono disabled:opacity-60"
              />
            </div>
            <div>
              <label htmlFor="tenant-name" className="block text-xs font-medium text-fg mb-1">Display name</label>
              <input
                id="tenant-name"
                type="text"
                required
                value={form.display_name}
                onChange={(e) => setForm({ ...form, display_name: e.target.value })}
                placeholder="Payments Engineering"
                className="w-full rounded-md border border-line bg-transparent px-3 py-1.5 text-sm"
              />
            </div>
            <div>
              <label htmlFor="tenant-isolation" className="block text-xs font-medium text-fg mb-1">Isolation tier</label>
              <select
                id="tenant-isolation"
                value={form.isolation_tier}
                onChange={(e) => setForm({ ...form, isolation_tier: e.target.value as IsolationTier })}
                className="w-full rounded-md border border-line bg-canvas px-3 py-1.5 text-sm"
              >
                {Object.entries(ISOLATION_LABELS).map(([k, v]) => (
                  <option key={k} value={k}>{v.label} — {v.hint}</option>
                ))}
              </select>
            </div>
            <div>
              <label htmlFor="tenant-status" className="block text-xs font-medium text-fg mb-1">Status</label>
              <select
                id="tenant-status"
                value={form.status}
                onChange={(e) => setForm({ ...form, status: e.target.value as TenantStatus })}
                className="w-full rounded-md border border-line bg-canvas px-3 py-1.5 text-sm"
              >
                <option value="active">Active</option>
                <option value="suspended">Suspended</option>
              </select>
            </div>
            <div>
              <label htmlFor="tenant-domains" className="block text-xs font-medium text-fg mb-1">Allowed IdP domains (comma-separated)</label>
              <input
                id="tenant-domains"
                type="text"
                value={form.allowed_domains}
                onChange={(e) => setForm({ ...form, allowed_domains: e.target.value })}
                placeholder="payments.example.com"
                className="w-full rounded-md border border-line bg-transparent px-3 py-1.5 text-sm font-mono"
              />
            </div>
            <div>
              <label htmlFor="tenant-budget" className="block text-xs font-medium text-fg mb-1">Default monthly budget hint (USD, optional)</label>
              <input
                id="tenant-budget"
                type="number"
                min="0"
                step="0.01"
                value={form.default_budget_usd}
                onChange={(e) => setForm({ ...form, default_budget_usd: e.target.value })}
                placeholder="5000"
                className="w-full rounded-md border border-line bg-transparent px-3 py-1.5 text-sm tabular-nums"
              />
            </div>
            <div className="md:col-span-2">
              <label htmlFor="tenant-desc" className="block text-xs font-medium text-fg mb-1">Description</label>
              <input
                id="tenant-desc"
                type="text"
                value={form.description}
                onChange={(e) => setForm({ ...form, description: e.target.value })}
                placeholder="PCI-scoped AI coding & agent workloads"
                className="w-full rounded-md border border-line bg-transparent px-3 py-1.5 text-sm"
              />
            </div>
          </div>
          <div className="flex justify-end gap-2">
            <button type="button" onClick={() => setShowForm(false)} className="rounded-md border border-line px-3 py-1.5 text-sm">Cancel</button>
            <button
              type="submit"
              disabled={saveMut.isPending}
              className="rounded-md bg-brand-600 px-4 py-1.5 text-sm font-medium text-brand-contrast hover:bg-brand-700 disabled:opacity-60"
            >
              {saveMut.isPending ? 'Saving…' : editing ? 'Update tenant' : 'Create tenant'}
            </button>
          </div>
        </form>
      )}

      {query.isError && <ErrorNotice error={query.error} need="admin" what="tenant directory" onRetry={() => query.refetch()} />}

      <section className="rounded-md border border-line bg-canvas overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-line px-4 py-3">
          <h2 className="text-sm font-semibold">Tenant directory</h2>
          <input
            type="search"
            aria-label="Filter tenants"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="Filter by ID, name, or domain…"
            className="w-64 rounded-md border border-line bg-transparent px-3 py-1 text-sm"
          />
        </div>
        {query.isLoading ? (
          <p role="status" className="p-6 text-sm text-muted">Loading tenants…</p>
        ) : tenants.length === 0 ? (
          <p className="p-6 text-sm text-muted">No tenants match the current filter.</p>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-sm">
              <thead className="border-b border-line bg-surface text-xs font-medium text-muted">
                <tr>
                  <th className="px-4 py-2.5">Tenant</th>
                  <th className="px-4 py-2.5">Status</th>
                  <th className="px-4 py-2.5">Isolation</th>
                  <th className="px-4 py-2.5 text-right">APs</th>
                  <th className="px-4 py-2.5 text-right">Budgets</th>
                  <th className="px-4 py-2.5 text-right">24h Requests</th>
                  <th className="px-4 py-2.5 text-right">24h Spend</th>
                  <th className="px-4 py-2.5 text-right">Actions</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {tenants.map((t) => {
                  const costs = t.usage_24h?.cost_totals ?? []
                  const unknownCosts = t.usage_24h?.unknown_cost_records ?? 0
                  return (
                    <tr key={t.id} className="hover:bg-surface">
                      <td className="px-4 py-3">
                        <button
                          type="button"
                          onClick={() => setSelectedId(selectedId === t.id ? null : t.id)}
                          className="text-left group"
                        >
                          <div className="flex items-center gap-2">
                            <span className="font-medium text-fg group-hover:text-brand-600">{t.spec.display_name || t.id}</span>
                            {t.is_home && (
                              <span className="rounded-md bg-brand-50 px-1.5 py-0.5 text-[11px] font-medium text-brand-700">Home</span>
                            )}
                          </div>
                          <span className="block font-mono text-xs text-muted">{t.id}</span>
                        </button>
                      </td>
                      <td className="px-4 py-3">
                        <span className={`inline-flex rounded-full px-2 py-0.5 text-xs font-medium ${t.spec.status === 'suspended' ? 'bg-status-denied-bg text-status-denied-fg' : 'bg-status-ok-bg text-status-ok-fg'}`}>
                          {t.spec.status || 'active'}
                        </span>
                      </td>
                      <td className="px-4 py-3 text-xs text-muted">
                        {ISOLATION_LABELS[t.spec.isolation_tier]?.label ?? t.spec.isolation_tier}
                      </td>
                      <td className="px-4 py-3 text-right tabular-nums">{t.counts.access_points}</td>
                      <td className="px-4 py-3 text-right tabular-nums">{t.counts.budgets}</td>
                      <td className="px-4 py-3 text-right tabular-nums">{t.usage_24h ? t.usage_24h.requests.toLocaleString() : '—'}</td>
                      <td className="px-4 py-3 text-right tabular-nums text-xs">
                        {costs.length > 0 ? costs.map((c, i) => <div key={i}>{formatTotal(c)}</div>) : unknownCosts > 0 ? <span className="text-status-warning-fg">unknown ({unknownCosts})</span> : <span className="text-muted">—</span>}
                      </td>
                      <td className="px-4 py-3 text-right space-x-2 whitespace-nowrap">
                        <button type="button" onClick={() => setSelectedId(t.id)} className="text-xs text-brand-600 hover:underline">Inspect</button>
                        <button type="button" onClick={() => openEdit(t)} className="text-xs text-muted hover:underline">Edit</button>
                        {!t.is_home && t.registered && (
                          <button
                            type="button"
                            onClick={() => delMut.mutate(t)}
                            disabled={delMut.isPending}
                            className="text-xs text-status-denied-fg hover:underline"
                          >
                            Delete
                          </button>
                        )}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {selectedId && (
        <section aria-label="Tenant summary detail" className="rounded-md border border-line bg-canvas p-5 space-y-4">
          <div className="flex items-center justify-between">
            <div>
              <h2 className="text-base font-semibold">Tenant inspection: <code className="font-mono">{selectedId}</code></h2>
              <p className="text-xs text-muted">Resource footprint, 24h ledger rollups, and recent control-plane mutations.</p>
            </div>
            <button type="button" onClick={() => setSelectedId(null)} className="text-xs text-muted hover:text-fg">Close</button>
          </div>
          {summaryQuery.isLoading ? (
            <p role="status" className="text-sm text-muted">Loading tenant summary…</p>
          ) : summaryQuery.isError ? (
            <ErrorNotice error={summaryQuery.error} need="admin" />
          ) : summaryQuery.data ? (
            <div className="space-y-4">
              <div className="grid grid-cols-2 sm:grid-cols-4 lg:grid-cols-7 gap-2 text-center">
                {[
                  ['Access points', summaryQuery.data.tenant.counts.access_points],
                  ['Budgets', summaryQuery.data.tenant.counts.budgets],
                  ['Models', summaryQuery.data.tenant.counts.model_surfaces],
                  ['Tools', summaryQuery.data.tenant.counts.tool_connections],
                  ['Agents', summaryQuery.data.tenant.counts.agent_connections],
                  ['Hooks', summaryQuery.data.tenant.counts.hook_policies],
                  ['Alerts', summaryQuery.data.tenant.counts.alert_webhooks],
                ].map(([label, val]) => (
                  <div key={String(label)} className="rounded-md border border-line p-2.5">
                    <p className="text-[11px] text-muted">{label}</p>
                    <p className="mt-0.5 text-lg font-semibold tabular-nums">{val}</p>
                  </div>
                ))}
              </div>
              <div className="rounded-md bg-surface border border-line p-3 text-xs text-muted">
                <strong className="text-fg">Binding callers to this tenant:</strong> grant <code className="font-mono">aiplex:tenant:{selectedId}</code> in the caller&apos;s RoleBinding or Identity Provider scope mapping. AIPlex rejects multi-tenant ambiguity and never accepts tenant overrides from request headers.
              </div>
            </div>
          ) : null}
        </section>
      )}
    </div>
  )
}
