import { Fragment, useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  deleteTenant,
  getTenant,
  getTenantSummary,
  listTenants,
  putTenant,
  type IsolationTier,
  type TenantStatus,
  type TenantView,
} from '../api/tenants'
import { HTTPError } from '@aiplex/sdk/transport'
import { formatCount, formatTotal } from '../api/usage'
import { ErrorNotice } from '../components/Forbidden'
import { useToast } from '../components/Toast'
import { useAccess } from '../hooks/useAccess'
import StatusBadge from '../components/StatusBadge'
import { Badge, Button, Code, ConfirmAction, EmptyState, Field, Loading, Notice, Page, PageHeader, Panel, SearchField, Section, Stat, Table, Td, Th, inputClass, selectClass } from '../components/ui'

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
    mutationFn: async (id: string) => {
      const domains = form.allowed_domains
        .split(',')
        .map((d) => d.trim())
        .filter(Boolean)
      return putTenant(
        id,
        {
          ...editing?.spec,
          display_name: form.display_name.trim(),
          description: form.description.trim() || undefined,
          status: form.status,
          isolation_tier: form.isolation_tier,
          allowed_domains: domains.length ? domains : undefined,
          default_budget_usd: form.default_budget_usd.trim() || undefined,
          contact_email: form.contact_email.trim() || undefined,
        },
        editing?.revision,
      )
    },
    onSuccess: (saved) => {
      qc.invalidateQueries({ queryKey: ['tenants'] })
      qc.invalidateQueries({ queryKey: ['tenant-summary', saved.id] })
      toast.success(`Tenant "${saved.id}" saved.`)
      setShowForm(false)
      setEditing(null)
      setForm(EMPTY_FORM)
    },
    onError: (error, id) => {
      if (error instanceof HTTPError && error.code === 'TENANT_VIEW_UNAVAILABLE') {
        qc.invalidateQueries({ queryKey: ['tenants'] })
        qc.invalidateQueries({ queryKey: ['tenant-summary', id] })
      }
    },
  })

  const readMut = useMutation({ mutationFn: getTenant, onSuccess: openEdit })
  const committed = saveMut.error instanceof HTTPError && saveMut.error.code === 'TENANT_VIEW_UNAVAILABLE' ? saveMut.error : null
  const busy = saveMut.isPending || readMut.isPending

  const delMut = useMutation({
    mutationFn: (t: TenantView) => deleteTenant(t.id, t.revision),
    onSuccess: (_, t) => {
      qc.invalidateQueries({ queryKey: ['tenants'] })
      if (selectedId === t.id) setSelectedId(null)
      setConfirmingId(null)
      toast.success(`Tenant "${t.id}" deleted.`)
    },
  })

  function openCreate() {
    readMut.reset()
    saveMut.reset()
    setEditing(null)
    setForm(EMPTY_FORM)
    setShowForm(true)
  }

  function openEdit(t: TenantView) {
    saveMut.reset()
    setEditing(t)
    setForm({
      id: t.id,
      display_name: t.spec.display_name || t.id,
      description: t.spec.description || '',
      status: t.spec.status || 'active',
      isolation_tier: t.spec.isolation_tier || 'shared',
      allowed_domains: (t.spec.allowed_domains ?? []).join(', '),
      default_budget_usd: t.spec.default_budget_usd ?? '',
      contact_email: t.spec.contact_email || '',
    })
    setShowForm(true)
  }

  function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (!busy && !committed) saveMut.mutate((editing?.id ?? form.id).trim().toLowerCase())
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
        description="Register tenants and review their resources and usage."
        actions={<Button variant="primary" disabled={busy} onClick={openCreate}>Register tenant</Button>}
      />

      {data && (
        <section aria-label="Tenant fleet summary" className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
          <Stat label="Tenants" value={all.length} detail={<>Home tenant: <Code>{data.home_tenant || access.homeTenant || 'default'}</Code></>} />
          <Stat label="Access points" value={totalAPs} detail="Across all listed tenants" />
          <Stat label="Budgets" value={totalBudgets} detail="Configured in QuotaPlex" />
          <Stat
            label="Requests (24h)"
            value={withUsage.length ? formatCount(total24hReqs) : 'unknown'}
            detail={withUsage.length < all.length ? `${all.length - withUsage.length} of ${all.length} tenants have no usage data` : 'From the usage ledger'}
          />
        </section>
      )}

      {committed && (
        <Notice tone="unknown" role="status">
          <p>Tenant {saveMut.variables} saved{committed.etag ? ` at revision ${committed.etag}` : ''}. Reload its details before editing again.</p>
          <Button disabled={busy} onClick={() => readMut.mutate(saveMut.variables!)}>Reload latest version</Button>
        </Notice>
      )}
      {readMut.isError && <ErrorNotice error={readMut.error} what="tenant details" onRetry={() => readMut.mutate(readMut.variables!)} />}
      {showForm && !committed && (
        <Panel>
          <form onSubmit={handleSubmit} aria-label={editing ? 'Edit tenant' : 'Register tenant'} className="space-y-4">
            <Section as="div" level={3} title={editing ? `Edit tenant ${editing.id}` : 'New tenant'} />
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
              <Field label="Status" hint="Suspension blocks new managed model, tool and agent calls. Administrators retain access to the tenant record.">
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
                {(c) => <input {...c} type="text" inputMode="decimal" value={form.default_budget_usd} onChange={field('default_budget_usd')} placeholder="5000" className={inputClass + ' tabular-nums'} />}
              </Field>
              <Field label="Description" className="md:col-span-2">
                {(c) => <input {...c} type="text" value={form.description} onChange={field('description')} placeholder="PCI-scoped AI coding & agent workloads" className={inputClass} />}
              </Field>
            </div>
            {saveMut.isError && <Notice tone="denied" role="alert">{saveMut.error instanceof Error ? saveMut.error.message : 'Failed to save tenant.'}</Notice>}
            <div className="flex gap-2">
              <Button type="submit" variant="primary" disabled={busy}>{saveMut.isPending ? 'Saving…' : editing ? 'Update tenant' : 'Create tenant'}</Button>
              <Button disabled={busy} onClick={() => setShowForm(false)}>Cancel</Button>
            </div>
          </form>
        </Panel>
      )}

      {query.isError && <ErrorNotice error={query.error} need="admin" what="tenant directory" onRetry={() => query.refetch()} />}

      <Section
        title="Tenant directory"
        description={<>Tenant boundaries come from verified <Code>aiplex:tenant:&lt;id&gt;</Code> identity claims, never from request headers.</>}
      >
        {all.length > 0 && <SearchField label="Search tenants" placeholder="ID, name or domain" value={search} onChange={setSearch} />}
        {query.isLoading ? (
          <Loading label="Loading tenants" />
        ) : all.length === 0 ? (
          !query.isError && <EmptyState action={<Button disabled={busy} onClick={openCreate}>Register tenant</Button>}>No tenants are registered.</EmptyState>
        ) : tenants.length === 0 ? (
          <EmptyState>{`No tenants match “${search.trim()}”.`}</EmptyState>
        ) : (
          <Table caption="Tenant directory">
            <thead>
              <tr>
                <Th>Tenant</Th>
                <Th>Status</Th>
                <Th>Isolation</Th>
                <Th align="right">Access points</Th>
                <Th align="right">Budgets</Th>
                <Th align="right">Requests (24h)</Th>
                <Th align="right">Cost (24h)</Th>
                <Th><span className="sr-only">Actions</span></Th>
              </tr>
            </thead>
            <tbody>
              {tenants.map((t) => {
                const costs = t.usage_24h?.cost_totals ?? []
                const unknownCosts = t.usage_24h?.unknown_cost_records ?? 0
                return (
                  <Fragment key={t.id}>
                  <tr className="hover:bg-surface">
                    <Td>
                      <div className="flex items-center gap-2">
                        <Button variant="link" aria-expanded={selectedId === t.id} aria-controls="tenant-inspection" onClick={() => setSelectedId(selectedId === t.id ? null : t.id)}>{t.spec.display_name || t.id}</Button>
                        {t.is_home && <Badge>Home</Badge>}
                      </div>
                      {t.spec.display_name && <Code>{t.id}</Code>}
                    </Td>
                    <Td>
                      {t.registered && t.spec.status
                        ? <StatusBadge status={t.spec.status} tone={t.spec.status === 'suspended' ? 'denied' : undefined} />
                        : <StatusBadge status="not registered" tone="unknown" />}
                      {t.spec.status === 'suspended' && <div className="mt-1 text-xs text-muted">New managed calls blocked</div>}
                    </Td>
                    <Td muted>{ISOLATION_LABELS[t.spec.isolation_tier]?.label ?? t.spec.isolation_tier}</Td>
                    <Td numeric>{t.counts.access_points}</Td>
                    <Td numeric>{t.counts.budgets}</Td>
                    <Td numeric>{t.usage_24h ? formatCount(t.usage_24h.requests) : <span className="text-muted">unknown</span>}</Td>
                    <Td numeric>
                      {costs.length === 0 && unknownCosts === 0
                        ? <span className="text-muted">{t.usage_24h ? 'none' : 'unknown'}</span>
                        : <>
                            {costs.length === 0 && <div className="text-muted">unknown</div>}
                            {costs.map((c) => <div key={`${c.currency}-${c.basis}`} className="whitespace-nowrap">{formatTotal(c)} <span className="text-xs text-muted">{c.basis}</span></div>)}
                            {unknownCosts > 0 && <div className="whitespace-nowrap text-xs text-muted">+{formatCount(unknownCosts)} {unknownCosts === 1 ? 'record' : 'records'} unpriced</div>}
                          </>}
                    </Td>
                    <Td>
                      <div className="flex flex-wrap gap-2">
                        <Button size="sm" aria-label={`Edit ${t.id}`} disabled={busy} onClick={() => readMut.mutate(t.id)}>Edit</Button>
                        {!t.is_home && t.registered && (
                          <Button size="sm" variant="danger" aria-label={`Delete ${t.id}`} disabled={delMut.isPending} onClick={() => { delMut.reset(); setConfirmingId(t.id) }}>Delete</Button>
                        )}
                      </div>
                    </Td>
                  </tr>
                  {confirmingId === t.id && (
                    <ConfirmAction
                      colSpan={8}
                      message={`Delete tenant ${t.id}? Its registration is removed; resources keep their tenant label.`}
                      pending={delMut.isPending}
                      pendingLabel="Deleting…"
                      error={delMut.isError ? (delMut.error instanceof Error ? delMut.error.message : 'Failed to delete tenant.') : undefined}
                      onConfirm={() => delMut.mutate(t)}
                      onCancel={() => { delMut.reset(); setConfirmingId(null) }}
                    />
                  )}
                  </Fragment>
                )
              })}
            </tbody>
          </Table>
        )}
      </Section>

      {selectedId && (
        <div id="tenant-inspection"><Section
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
              <div className="grid grid-cols-2 gap-4 sm:grid-cols-4 lg:grid-cols-4">
                <Stat label="Access points" value={summaryQuery.data.tenant.counts.access_points} />
                <Stat label="Budgets" value={summaryQuery.data.tenant.counts.budgets} />
                <Stat label="Models" value={summaryQuery.data.tenant.counts.model_surfaces} />
                <Stat label="Tools" value={summaryQuery.data.tenant.counts.tool_connections} />
                <Stat label="Agents" value={summaryQuery.data.tenant.counts.agent_connections} />
                <Stat label="Hooks" value={summaryQuery.data.tenant.counts.hook_policies} />
                <Stat label="Access policies" value={summaryQuery.data.tenant.counts.access_policies} />
                <Stat label="Alerts" value={summaryQuery.data.tenant.counts.alert_webhooks} />
              </div>
              <p className="text-sm text-muted">
                To bind callers to this tenant, grant <Code>aiplex:tenant:{selectedId}</Code> in the caller&apos;s role binding or identity provider scope mapping. AIPlex rejects ambiguous multi-tenant callers and never accepts a tenant from request headers.
              </p>
            </div>
          ) : null}
        </Section></div>
      )}
    </Page>
  )
}
