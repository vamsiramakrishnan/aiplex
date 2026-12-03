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
import StatusBadge from '../components/StatusBadge'
import { Badge, Button, Code, EmptyState, Field, Loading, Page, PageHeader, Panel, Section, Stat, Table, Td, Th, inputClass, selectClass } from '../components/ui'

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
  const [confirmingId, setConfirmingId] = useState<string | null>(null)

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
      setConfirmingId(null)
      toast.success(`Tenant "${t.id}" deleted.`)
    },
    onError: (err) => {
      setConfirmingId(null)
      toast.error(err instanceof Error ? err.message : 'Failed to delete tenant.')
    },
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
  const all = data?.tenants ?? []
  const needle = search.trim().toLowerCase()
  const tenants = all.filter((t) => !needle
    || t.id.toLowerCase().includes(needle)
    || (t.spec.display_name ?? '').toLowerCase().includes(needle)
    || (t.spec.allowed_domains ?? []).some((d) => d.toLowerCase().includes(needle)))
  // Fleet totals cover every listed tenant, not the filtered rows, and a tenant without usage data is unknown, not zero.
  const totalAPs = all.reduce((sum, t) => sum + t.counts.access_points, 0)
  const totalBudgets = all.reduce((sum, t) => sum + t.counts.budgets, 0)
  const withUsage = all.filter((t) => t.usage_24h)
  const total24hReqs = withUsage.reduce((sum, t) => sum + (t.usage_24h?.requests ?? 0), 0)
  const field = (key: keyof typeof EMPTY_FORM) => (e: { target: { value: string } }) => setForm({ ...form, [key]: e.target.value })

  return (
    <Page>
      <PageHeader
        title="Tenants"
        description={<>Register tenants and review their resources and usage. Tenant boundaries come from verified <Code>aiplex:tenant:&lt;id&gt;</Code> identity claims, never from request headers.</>}
        meta={data ? <Badge>{data.tenancy_mode === 'multi' ? 'Multi-tenant mode' : 'Single-tenant mode'}</Badge> : undefined}
        actions={<Button variant="primary" onClick={openCreate}>Register tenant</Button>}
      />

      {data && (
        <section aria-label="Tenant fleet summary" className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
          <Stat label="Tenants" value={all.length} detail={<>Home tenant: <Code>{data.home_tenant || access.homeTenant || 'default'}</Code></>} />
          <Stat label="Access points" value={totalAPs} detail="Across all listed tenants" />
          <Stat label="Budgets" value={totalBudgets} detail="Configured in QuotaPlex" />
          <Stat
            label="Requests, 24h"
            value={withUsage.length ? total24hReqs.toLocaleString() : 'unknown'}
            detail={withUsage.length < all.length ? `${all.length - withUsage.length} of ${all.length} tenants have no usage data` : 'From the usage ledger'}
          />
        </section>
      )}

      {showForm && (
        <Panel>
          <form onSubmit={handleSubmit} aria-label={editing ? 'Edit tenant' : 'Register tenant'} className="space-y-4">
            <Section level={3} title={editing ? `Edit tenant ${editing.id}` : 'New tenant'} />
            <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
              <Field label="Tenant ID">
                {(c) => <input {...c} type="text" required disabled={!!editing} value={form.id} onChange={field('id')} placeholder="payments-org" className={inputClass + ' font-mono text-xs'} />}
              </Field>
              <Field label="Display name">
                {(c) => <input {...c} type="text" required value={form.display_name} onChange={field('display_name')} placeholder="Payments Engineering" className={inputClass} />}
              </Field>
              <Field label="Isolation tier">
                {(c) => (
                  <select {...c} value={form.isolation_tier} onChange={(e) => setForm({ ...form, isolation_tier: e.target.value as IsolationTier })} className={selectClass}>
                    {Object.entries(ISOLATION_LABELS).map(([k, v]) => <option key={k} value={k}>{v.label} — {v.hint}</option>)}
                  </select>
                )}
              </Field>
              <Field label="Status" hint="Recorded only. AIPlex does not yet block callers of a suspended tenant.">
                {(c) => (
                  <select {...c} value={form.status} onChange={(e) => setForm({ ...form, status: e.target.value as TenantStatus })} className={selectClass}>
                    <option value="active">Active</option>
                    <option value="suspended">Suspended</option>
                  </select>
                )}
              </Field>
              <Field label="Allowed IdP domains" hint="Comma-separated.">
                {(c) => <input {...c} type="text" value={form.allowed_domains} onChange={field('allowed_domains')} placeholder="payments.example.com" className={inputClass + ' font-mono text-xs'} />}
              </Field>
              <Field label="Default monthly budget hint (USD)" hint="Optional.">
                {(c) => <input {...c} type="number" min="0" step="0.01" value={form.default_budget_usd} onChange={field('default_budget_usd')} placeholder="5000" className={inputClass + ' tabular-nums'} />}
              </Field>
              <Field label="Description" className="md:col-span-2">
                {(c) => <input {...c} type="text" value={form.description} onChange={field('description')} placeholder="PCI-scoped AI coding & agent workloads" className={inputClass} />}
              </Field>
            </div>
            <div className="flex gap-2">
              <Button type="submit" variant="primary" disabled={saveMut.isPending}>{saveMut.isPending ? 'Saving…' : editing ? 'Update tenant' : 'Create tenant'}</Button>
              <Button onClick={() => setShowForm(false)}>Cancel</Button>
            </div>
          </form>
        </Panel>
      )}

      {query.isError && <ErrorNotice error={query.error} need="admin" what="tenant directory" onRetry={() => query.refetch()} />}

      <Section title="Tenant directory">
        <Field label="Filter tenants">{(c) => <input {...c} type="search" value={search} onChange={(e) => setSearch(e.target.value)} placeholder="ID, name or domain" className={inputClass} />}</Field>
        {query.isLoading ? (
          <Loading label="Loading tenants" />
        ) : all.length === 0 ? (
          !query.isError && <EmptyState action={<Button onClick={openCreate}>Register tenant</Button>}>No tenants are registered.</EmptyState>
        ) : tenants.length === 0 ? (
          <EmptyState>No tenants match the filter.</EmptyState>
        ) : (
          <Table caption="Tenant directory">
            <thead>
              <tr>
                <Th>Tenant</Th>
                <Th>Status</Th>
                <Th>Isolation</Th>
                <Th align="right">Access points</Th>
                <Th align="right">Budgets</Th>
                <Th align="right">24h requests</Th>
                <Th align="right">24h spend</Th>
                <Th><span className="sr-only">Actions</span></Th>
              </tr>
            </thead>
            <tbody>
              {tenants.map((t) => {
                const costs = t.usage_24h?.cost_totals ?? []
                const unknownCosts = t.usage_24h?.unknown_cost_records ?? 0
                return (
                  <tr key={t.id} className="hover:bg-surface">
                    <Td>
                      <div className="flex items-center gap-2">
                        <span className="font-medium">{t.spec.display_name || t.id}</span>
                        {t.is_home && <Badge>Home</Badge>}
                      </div>
                      <Code>{t.id}</Code>
                    </Td>
                    <Td>
                      {t.registered && t.spec.status
                        ? <StatusBadge status={t.spec.status} tone={t.spec.status === 'suspended' ? 'unknown' : undefined} />
                        : <StatusBadge status="not registered" tone="unknown" />}
                      {t.spec.status === 'suspended' && <div className="mt-1 text-xs text-muted">Recorded only; not enforced</div>}
                    </Td>
                    <Td muted>{ISOLATION_LABELS[t.spec.isolation_tier]?.label ?? t.spec.isolation_tier}</Td>
                    <Td numeric>{t.counts.access_points}</Td>
                    <Td numeric>{t.counts.budgets}</Td>
                    <Td numeric>{t.usage_24h ? t.usage_24h.requests.toLocaleString() : <span className="text-muted">unknown</span>}</Td>
                    <Td numeric>
                      {costs.length > 0
                        ? costs.map((c, i) => <div key={i}>{formatTotal(c)}</div>)
                        : unknownCosts > 0
                          ? <span className="text-status-warning-fg">unknown ({unknownCosts})</span>
                          : <span className="text-muted">{t.usage_24h ? 'none' : 'unknown'}</span>}
                    </Td>
                    <Td>
                      <div className="flex flex-wrap justify-end gap-2">
                        <Button size="sm" aria-label={`Inspect ${t.id}`} onClick={() => setSelectedId(t.id)}>Inspect</Button>
                        <Button size="sm" aria-label={`Edit ${t.id}`} onClick={() => openEdit(t)}>Edit</Button>
                        {!t.is_home && t.registered && (
                          <Button size="sm" variant="danger" aria-label={`Delete ${t.id}`} disabled={delMut.isPending} onClick={() => setConfirmingId(t.id)}>Delete</Button>
                        )}
                      </div>
                      {confirmingId === t.id && (
                        <div role="alertdialog" aria-label={`Confirm deletion of ${t.id}`} className="mt-2 flex flex-wrap items-center justify-end gap-2 text-xs">
                          <span>Delete tenant {t.id}? Its registration is removed; resources keep their tenant label.</span>
                          <Button size="sm" variant="danger" autoFocus disabled={delMut.isPending} onClick={() => delMut.mutate(t)}>Delete tenant</Button>
                          <Button size="sm" onClick={() => setConfirmingId(null)}>Cancel</Button>
                        </div>
                      )}
                    </Td>
                  </tr>
                )
              })}
            </tbody>
          </Table>
        )}
      </Section>

      {selectedId && (
        <Section
          title="Tenant inspection"
          description={<>Resource footprint for <Code>{selectedId}</Code>.</>}
          actions={<Button onClick={() => setSelectedId(null)}>Close</Button>}
        >
          {summaryQuery.isLoading ? (
            <Loading label="Loading tenant summary" />
          ) : summaryQuery.isError ? (
            <ErrorNotice error={summaryQuery.error} need="admin" />
          ) : summaryQuery.data ? (
            <div className="space-y-4">
              <div className="grid grid-cols-2 gap-4 sm:grid-cols-4 lg:grid-cols-7">
                <Stat label="Access points" value={summaryQuery.data.tenant.counts.access_points} />
                <Stat label="Budgets" value={summaryQuery.data.tenant.counts.budgets} />
                <Stat label="Models" value={summaryQuery.data.tenant.counts.model_surfaces} />
                <Stat label="Tools" value={summaryQuery.data.tenant.counts.tool_connections} />
                <Stat label="Agents" value={summaryQuery.data.tenant.counts.agent_connections} />
                <Stat label="Hooks" value={summaryQuery.data.tenant.counts.hook_policies} />
                <Stat label="Alerts" value={summaryQuery.data.tenant.counts.alert_webhooks} />
              </div>
              <p className="text-sm text-muted">
                To bind callers to this tenant, grant <Code>aiplex:tenant:{selectedId}</Code> in the caller&apos;s role binding or identity provider scope mapping. AIPlex rejects ambiguous multi-tenant callers and never accepts a tenant from request headers.
              </p>
            </div>
          ) : null}
        </Section>
      )}
    </Page>
  )
}
