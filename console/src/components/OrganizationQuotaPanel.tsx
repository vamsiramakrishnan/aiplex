import { useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { describeApiError, isRevisionConflict, isRevisionRequired } from '../api/errors'
import { getOrganizationAllocation, setOrganizationAllocation, type OrganizationAllocation, type OrganizationPolicy } from '../api/quota'
import { listTenants } from '../api/tenants'
import { formatCount, formatMoney, UNKNOWN } from '../api/usage'
import { scopeAllowed, useAccess, ADMIN_REASON } from '../hooks/useAccess'
import { RevisionConflictNotice } from './RevisionConflictNotice'
import { useToast } from './Toast'
import {
  Button,
  Code,
  DescriptionList,
  EmptyState,
  Field,
  Loading,
  Notice,
  Panel,
  ReloadButton,
  Section,
  StatusBadge,
  Time,
  inputClass,
  selectClass,
} from './ui'

function formatPolicyQuantity(raw: number | undefined, policy: OrganizationPolicy | undefined): string {
  if (typeof raw !== 'number' || !Number.isFinite(raw)) return UNKNOWN
  if (policy?.unit === 'money') {
    try {
      return `${policy.currency ?? '?'} ${formatMoney(String(raw), policy.scale ?? 0)} (${formatCount(raw)} minor units)`
    } catch {
      return formatCount(raw)
    }
  }
  return policy?.unit ? `${formatCount(raw)} ${policy.unit}` : formatCount(raw)
}

export default function OrganizationQuotaPanel({ defaultTenant }: { defaultTenant?: string } = {}) {
  const access = useAccess()
  const toast = useToast()
  const queryClient = useQueryClient()
  const [tenantInput, setTenantInput] = useState(defaultTenant || access.tenantId || '')
  const [windowStartInput, setWindowStartInput] = useState('')
  const [queried, setQueried] = useState<{ tenant: string; windowStart: string } | null>(() =>
    (defaultTenant || access.tenantId) ? { tenant: defaultTenant || access.tenantId || '', windowStart: '' } : null,
  )
  const [amountInput, setAmountInput] = useState('')
  const [conflictError, setConflictError] = useState<unknown>(null)

  const tenants = useQuery({
    queryKey: ['quota-org-tenants'],
    queryFn: listTenants,
    enabled: access.isAdmin && access.isDeploymentScoped && access.tenancyMode === 'multi',
    retry: false,
  })

  const allocation = useQuery({
    queryKey: ['quota-org-allocation', queried?.tenant ?? '', queried?.windowStart ?? ''],
    queryFn: () => getOrganizationAllocation(queried!.tenant, queried!.windowStart || undefined),
    enabled: access.isAdmin && !!queried?.tenant,
    retry: false,
  })

  const data: OrganizationAllocation | undefined = allocation.data
  const targetWindowStart = data?.window?.start ?? queried?.windowStart ?? ''

  const update = useMutation({
    mutationFn: async () => {
      if (!queried?.tenant || !data) throw new Error('Load a tenant organization allocation first.')
      const clean = amountInput.trim()
      if (!/^\d+$/.test(clean)) throw new Error('Amount must be a non-negative integer in configured policy units.')
      const amount = Number(clean)
      if (!Number.isSafeInteger(amount) || amount < 0) {
        throw new Error('Amount exceeds safe browser integer precision; use the AIPlex CLI.')
      }
      if (!targetWindowStart) throw new Error('An RFC3339 window_start is required.')
      return setOrganizationAllocation(queried.tenant, targetWindowStart, data.grant.revision, amount)
    },
    onSuccess: (updated) => {
      toast.success(`Updated organization allocation for ${updated.tenant_id} to revision ${updated.grant.revision}.`)
      setConflictError(null)
      setAmountInput(String(updated.grant.requested))
      void queryClient.setQueryData(
        ['quota-org-allocation', queried?.tenant ?? '', queried?.windowStart ?? ''],
        updated,
      )
    },
    onError: (err) => {
      if (isRevisionConflict(err) || isRevisionRequired(err)) {
        setConflictError(err)
      }
    },
  })

  const reload = () => {
    setConflictError(null)
    void allocation.refetch()
  }

  const handleLoad = (e: FormEvent) => {
    e.preventDefault()
    const cleanTenant = tenantInput.trim()
    if (!cleanTenant) return
    setConflictError(null)
    update.reset()
    setQueried({ tenant: cleanTenant, windowStart: windowStartInput.trim() })
  }

  const unconfigured =
    allocation.isError && (allocation.error as { code?: string } | null)?.code === 'ORGANIZATION_UNCONFIGURED'

  if (!access.isAdmin) {
    return (
      <Section title="Organization quota allocations" description="Inspect unallocated organization pool capacity and manage per-tenant escrow grants by accounting window.">
        <Notice tone="denied" role="alert">{ADMIN_REASON}</Notice>
      </Section>
    )
  }

  return (
    <Section
      title="Organization quota allocations"
      description="Inspect unallocated organization pool capacity and manage per-tenant escrow grants by accounting window."
      actions={queried?.tenant ? <ReloadButton onClick={reload} fetching={allocation.isFetching} label="Reload allocation" /> : undefined}
    >
      <Panel className="space-y-4">
        <form onSubmit={handleLoad} className="grid gap-3 sm:grid-cols-3">
          {tenants.data?.tenants?.length ? (
            <Field label="Tenant">
              {(c) => (
                <select
                  {...c}
                  className={selectClass}
                  value={tenantInput}
                  onChange={(e) => setTenantInput(e.target.value)}
                >
                  <option value="">Choose a tenant…</option>
                  {tenants.data.tenants.map((t) => (
                    <option key={t.id} value={t.id}>
                      {t.spec.display_name ? `${t.spec.display_name} (${t.id})` : t.id}
                    </option>
                  ))}
                </select>
              )}
            </Field>
          ) : (
            <Field label="Tenant ID">
              {(c) => (
                <input
                  {...c}
                  className={`${inputClass} font-mono text-xs`}
                  required
                  value={tenantInput}
                  onChange={(e) => setTenantInput(e.target.value)}
                  placeholder="displays"
                />
              )}
            </Field>
          )}
          <Field label="Window start (RFC3339, optional)" hint="Omit to inspect the active accounting window.">
            {(c) => (
              <input
                {...c}
                className={`${inputClass} font-mono text-xs`}
                value={windowStartInput}
                onChange={(e) => setWindowStartInput(e.target.value)}
                placeholder="2026-12-01T00:00:00Z"
              />
            )}
          </Field>
          <div className="flex items-end">
            <Button type="submit" disabled={!tenantInput.trim()}>
              Load allocation
            </Button>
          </div>
        </form>

        {!queried?.tenant && (
          <EmptyState>Enter a tenant ID and load its organization allocation.</EmptyState>
        )}

        {allocation.isLoading && <Loading label="Loading organization allocation…" />}

        {unconfigured && (
          <Notice tone="unknown" role="status">
            Organization allocation is not configured on this server for tenant <Code>{queried?.tenant}</Code>.
          </Notice>
        )}

        {allocation.isError && !unconfigured && (
          <Notice tone="denied" role="alert">
            Could not load organization allocation: {describeApiError(allocation.error).summary}
          </Notice>
        )}

        {conflictError != null && (
          <RevisionConflictNotice
            error={conflictError}
            onReload={reload}
            resource={`organization allocation for ${queried?.tenant}`}
          />
        )}

        {data && (
          <div className="space-y-4 border-t border-line pt-4">
            <DescriptionList
              items={[
                { term: 'Organization pool', detail: <Code>{data.policy.id}</Code> },
                { term: 'Tenant', detail: <Code>{data.tenant_id}</Code> },
                { term: 'Pool ceiling', detail: formatPolicyQuantity(data.policy.limit, data.policy) },
                { term: 'Allocated across tenants', detail: formatPolicyQuantity(data.allocated, data.policy) },
                { term: 'Unallocated capacity', detail: formatPolicyQuantity(data.unallocated, data.policy) },
                {
                  term: 'Accounting window',
                  detail: (
                    <>
                      <Time value={data.window.start} /> to <Time value={data.window.end} />
                    </>
                  ),
                },
                { term: 'Tenant effective grant', detail: formatPolicyQuantity(data.grant.amount, data.policy) },
                { term: 'Requested grant', detail: formatPolicyQuantity(data.grant.requested, data.policy) },
                {
                  term: 'Grant state',
                  detail: <StatusBadge status={data.grant.state || UNKNOWN} tone={data.grant.state === 'active' || data.grant.state === 'applied' ? 'ok' : data.grant.state === 'pending' ? 'warning' : 'unknown'} />,
                },
                { term: 'Grant revision', detail: String(data.grant.revision) },
                { term: 'Granted by', detail: data.grant.principal ? <Code>{data.grant.principal}</Code> : UNKNOWN },
              ]}
            />

            {scopeAllowed(access.scopes, 'aiplex:quota:organization:allocate') ? <form
              aria-label={`Set organization allocation for ${data.tenant_id}`}
              className="grid gap-3 border-t border-line pt-4 sm:grid-cols-3"
              onSubmit={(e) => {
                e.preventDefault()
                update.mutate()
              }}
            >
              <Field
                label="New integer allowance (policy units)"
                hint={data.policy.unit === 'money' ? `Scale ${data.policy.scale ?? 0} minor units of ${data.policy.currency ?? 'currency'}.` : `Exact integer in ${data.policy.unit}.`}
              >
                {(c) => (
                  <input
                    {...c}
                    className={`${inputClass} font-mono text-xs`}
                    required
                    value={amountInput}
                    onChange={(e) => setAmountInput(e.target.value)}
                    placeholder={String(data.grant.amount)}
                  />
                )}
              </Field>
              <div className="flex items-end">
                <Button
                  type="submit"
                  variant="primary"
                  disabled={update.isPending || !!conflictError}
                  disabledReason={access.isAdmin ? undefined : ADMIN_REASON}
                >
                  {update.isPending ? 'Updating…' : `Set allocation (rev ${data.grant.revision})`}
                </Button>
              </div>
            </form> : <Notice tone="unknown" role="note">Changing allocations requires <Code>aiplex:quota:organization:allocate</Code>.</Notice>}
            {update.isError && !isRevisionConflict(update.error) && !isRevisionRequired(update.error) && (
              <Notice tone="denied" role="alert">
                Could not update allocation: {describeApiError(update.error).summary}
              </Notice>
            )}
          </div>
        )}
      </Panel>
    </Section>
  )
}
