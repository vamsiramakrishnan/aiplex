import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  approveRequest,
  denyRequest,
  listApprovals,
  revokeApproval,
  type ApprovalListFilter,
  type ApprovalRequest,
  type ApprovalStatus,
  type ApproverRequirement,
} from '../api/approvals'
import { describeApiError } from '../api/errors'
import ShortId from '../components/ShortId'
import { useToast } from '../components/Toast'
import {
  Button,
  Code,
  ConfirmAction,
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
  Section,
  StatusBadge,
  Table,
  Td,
  Th,
  Time,
  inputClass,
  selectClass,
  type Tone,
} from '../components/ui'

function formatApproverRequirements(reqs?: ApproverRequirement[]): string {
  if (!reqs?.length) return '—'
  return reqs
    .map((req) => {
      const parts: string[] = []
      if (req.approver_roles?.length) parts.push(`roles: ${req.approver_roles.join(', ')}`)
      if (req.approver_groups?.length) parts.push(`groups: ${req.approver_groups.join(', ')}`)
      const label = [req.policy_id, req.rule_id].filter(Boolean).join('/') || 'rule'
      return parts.length ? `${label} (${parts.join('; ')})` : label
    })
    .join(' & ')
}

const STATUSES: readonly (ApprovalStatus | '')[] = ['', 'pending', 'approved', 'denied', 'expired', 'consumed', 'revoked']
const PLANES: readonly string[] = ['', 'model', 'tool', 'skill', 'agent', 'memory']

function approvalTone(status: string): Tone {
  switch (status) {
    case 'approved':
    case 'consumed':
      return 'ok'
    case 'pending':
      return 'warning'
    case 'denied':
    case 'revoked':
      return 'denied'
    default:
      return 'unknown'
  }
}

export default function Approvals() {
  const qc = useQueryClient()
  const toast = useToast()
  const [filter, setFilter] = useState<ApprovalListFilter>({ status: '', plane: '' })
  const [applied, setApplied] = useState<ApprovalListFilter>({ status: '', plane: '' })
  const [selectedId, setSelectedId] = useState<string>('')
  const [reason, setReason] = useState('')
  const [confirmRevoke, setConfirmRevoke] = useState(false)
  const [actionError, setActionError] = useState<string | null>(null)

  const query = useQuery({
    queryKey: ['approvals', applied],
    queryFn: () => listApprovals(applied),
    retry: false,
  })

  const rows = useMemo(() => query.data ?? [], [query.data])
  const selected: ApprovalRequest | null = useMemo(
    () => rows.find((r) => r.id === selectedId) ?? rows[0] ?? null,
    [rows, selectedId],
  )

  const decide = useMutation({
    mutationFn: async (vars: { action: 'approve' | 'deny' | 'revoke'; id: string; reason?: string }) => {
      if (vars.action === 'approve') return approveRequest(vars.id, { reason: vars.reason })
      if (vars.action === 'deny') return denyRequest(vars.id, { reason: vars.reason })
      return revokeApproval(vars.id, { reason: vars.reason })
    },
    onSuccess: (updated, vars) => {
      setActionError(null)
      setConfirmRevoke(false)
      setReason('')
      toast.success(`Elevation request ${updated.id} ${vars.action === 'approve' ? 'approved' : vars.action === 'deny' ? 'denied' : 'revoked'}.`)
      void qc.invalidateQueries({ queryKey: ['approvals'] })
    },
    onError: (err) => {
      setActionError(describeApiError(err, { action: 'update approval' }).summary)
    },
  })

  function submitDecision(action: 'approve' | 'deny' | 'revoke') {
    if (!selected) return
    if (selected.require_justification && !reason.trim() && (action === 'approve' || action === 'deny')) {
      setActionError('A justification reason is required by this approval rule.')
      return
    }
    setActionError(null)
    decide.mutate({ action, id: selected.id, reason })
  }

  return (
    <Page>
      <PageHeader
        title="Approvals"
        description="Just-in-time step-up consent queue bound to canonical resource URIs and normalized request arguments."
        actions={<ReloadButton onClick={() => void query.refetch()} fetching={query.isFetching} />}
      />

      <FilterBar
        label="Approval filters"
        onApply={() => setApplied({ ...filter })}
        onReset={() => {
          const empty: ApprovalListFilter = { status: '', plane: '', principal_id: '' }
          setFilter(empty)
          setApplied(empty)
        }}
      >
        <Field label="Status">
          {(control) => (
            <select
              {...control}
              className={selectClass}
              value={filter.status ?? ''}
              onChange={(e) => setFilter((f) => ({ ...f, status: e.target.value as ApprovalStatus | '' }))}
            >
              {STATUSES.map((s) => (
                <option key={s || 'all'} value={s}>{s || 'All statuses'}</option>
              ))}
            </select>
          )}
        </Field>
        <Field label="Plane">
          {(control) => (
            <select
              {...control}
              className={selectClass}
              value={filter.plane ?? ''}
              onChange={(e) => setFilter((f) => ({ ...f, plane: e.target.value }))}
            >
              {PLANES.map((p) => (
                <option key={p || 'all'} value={p}>{p || 'All planes'}</option>
              ))}
            </select>
          )}
        </Field>
        <Field label="Principal">
          {(control) => (
            <input
              {...control}
              type="text"
              className={inputClass}
              placeholder="e.g. alice@example.com"
              value={filter.principal_id ?? ''}
              onChange={(e) => setFilter((f) => ({ ...f, principal_id: e.target.value }))}
            />
          )}
        </Field>
      </FilterBar>

      <Section title="Step-up elevation requests">
        {query.isError ? (
          <Notice tone="denied" role="alert">
            Could not load approvals: {describeApiError(query.error, { action: 'list approvals' }).summary}
          </Notice>
        ) : !query.data ? (
          <Loading label="Loading approvals" />
        ) : rows.length === 0 ? (
          <EmptyState>No step-up elevation requests match the current filter.</EmptyState>
        ) : (
          <Table caption="Step-up elevation requests">
            <thead>
              <tr>
                <Th>ID</Th>
                <Th>Status</Th>
                <Th>Plane</Th>
                <Th>Canonical URI</Th>
                <Th>Principal</Th>
                <Th>Uses</Th>
                <Th>Expires</Th>
                <Th align="right">Actions</Th>
              </tr>
            </thead>
            <tbody>
              {rows.map((req) => (
                <tr key={req.id}>
                  <Td mono><ShortId value={req.id} /></Td>
                  <Td><StatusBadge status={req.status} tone={approvalTone(req.status)} /></Td>
                  <Td>{req.plane || '—'}</Td>
                  <Td mono wrap>{req.canonical_uri || '—'}</Td>
                  <Td mono><ShortId value={req.principal_id} /></Td>
                  <Td numeric mono>{`${req.use_count} / ${req.max_uses}`}</Td>
                  <Td><Time value={req.grant_expires_at ?? req.expires_at} /></Td>
                  <Td align="right">
                    <Button
                      size="sm"
                      variant={selected?.id === req.id ? 'primary' : 'secondary'}
                      onClick={() => {
                        setSelectedId(req.id)
                        setConfirmRevoke(false)
                        setActionError(null)
                      }}
                    >
                      Inspect
                    </Button>
                  </Td>
                </tr>
              ))}
            </tbody>
          </Table>
        )}
      </Section>

      {selected && (
        <Section title="Approval detail">
          <Panel className="space-y-4">
            {actionError && <Notice tone="denied" role="alert">{actionError}</Notice>}

            <div className="flex flex-wrap items-center gap-2">
              <StatusBadge status={selected.status} tone={approvalTone(selected.status)} />
              <Code>{selected.id}</Code>
            </div>

            <DescriptionList
              items={[
                { term: 'Canonical URI', detail: selected.canonical_uri ? <Code>{selected.canonical_uri}</Code> : '—' },
                { term: 'Plane', detail: selected.plane || '—' },
                { term: 'Principal', detail: selected.principal_id ? <Code>{selected.principal_id}</Code> : '—' },
                { term: 'Actor', detail: selected.actor_id ? <Code>{selected.actor_id}</Code> : '—' },
                { term: 'Policy rule', detail: selected.policy_id || selected.rule_id ? <Code>{`${selected.policy_id ?? '—'} / ${selected.rule_id ?? '—'}`}</Code> : '—' },
                { term: 'Args digest', detail: selected.args_digest ? <Code>{selected.args_digest}</Code> : '—' },
                { term: 'Approver roles', detail: selected.approver_roles?.length ? selected.approver_roles.join(', ') : '—' },
                { term: 'Approver groups', detail: selected.approver_groups?.length ? selected.approver_groups.join(', ') : '—' },
                ...(selected.approver_requirements?.length
                  ? [{ term: 'Approver rules', detail: formatApproverRequirements(selected.approver_requirements) }]
                  : []),
                { term: 'Uses', detail: `${selected.use_count} of ${selected.max_uses}` },
                { term: 'Justification', detail: selected.justification || (selected.require_justification ? 'Required on decision' : '—') },
                { term: 'Decided by', detail: selected.decided_by ? <Code>{selected.decided_by}</Code> : '—' },
                { term: 'Decision reason', detail: selected.decision_reason || '—' },
                { term: 'Expires at', detail: <Time value={selected.grant_expires_at ?? selected.expires_at} /> },
              ]}
            />

            {(selected.status === 'pending' || selected.status === 'approved') && (
              <div className="space-y-3 border-t border-line pt-4">
                <Field
                  label="Reason"
                  hint={selected.require_justification ? 'Justification is required for this approval rule.' : 'Optional audit note recorded with your decision.'}
                >
                  {(control) => (
                    <input
                      {...control}
                      type="text"
                      className={inputClass}
                      value={reason}
                      placeholder="e.g. Incident ticket INC-42"
                      onChange={(e) => {
                        setReason(e.target.value)
                        setActionError(null)
                      }}
                    />
                  )}
                </Field>

                {selected.status === 'pending' && (
                  <div className="flex flex-wrap gap-2">
                    <Button variant="primary" disabled={decide.isPending} onClick={() => submitDecision('approve')}>
                      Approve request
                    </Button>
                    <Button variant="danger" disabled={decide.isPending} onClick={() => submitDecision('deny')}>
                      Deny request
                    </Button>
                  </div>
                )}

                {selected.status === 'approved' && !confirmRevoke && (
                  <Button variant="danger" disabled={decide.isPending} onClick={() => setConfirmRevoke(true)}>
                    Revoke approval
                  </Button>
                )}

                {selected.status === 'approved' && confirmRevoke && (
                  <ConfirmAction
                    message={<>Revoke active approval <Code>{selected.id}</Code>? Future retries with this approval ID will be rejected.</>}
                    confirmLabel="Confirm revoke"
                    pendingLabel="Revoking…"
                    pending={decide.isPending}
                    onConfirm={() => submitDecision('revoke')}
                    onCancel={() => setConfirmRevoke(false)}
                  />
                )}
              </div>
            )}
          </Panel>
        </Section>
      )}
    </Page>
  )
}
