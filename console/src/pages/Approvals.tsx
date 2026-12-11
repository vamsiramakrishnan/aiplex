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
import {
  decideTopUpRequest,
  listTopUpRequests,
  type TopUpListFilter,
  type TopUpRequest,
  type TopUpStatus,
} from '../api/topups'
import ShortId from '../components/ShortId'
import { useToast } from '../components/Toast'
import { useAuth } from '../hooks/useAuth'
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
  Tabs,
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
const TOPUP_STATUSES: readonly (TopUpStatus | '')[] = ['', 'pending', 'approved', 'rejected', 'expired', 'canceled']
const PLANES: readonly string[] = ['', 'model', 'tool', 'skill', 'agent', 'memory']

function approvalTone(status: string): Tone {
  switch (status) {
    case 'approved':
    case 'consumed':
      return 'ok'
    case 'pending':
    case 'approving':
      return 'warning'
    case 'denied':
    case 'rejected':
    case 'revoked':
      return 'denied'
    default:
      return 'unknown'
  }
}

function formatTopUpAmount(amount: string | undefined, unit: string, currency?: string): string {
  if (!amount) return '—'
  if (unit === 'cost' || currency) return `${currency ?? 'USD'} ${amount}`
  return unit ? `${amount} ${unit}` : amount
}

type ApprovalsTab = 'elevations' | 'topups'

export default function Approvals() {
  const qc = useQueryClient()
  const toast = useToast()
  const { user } = useAuth()
  const callerPrincipal = user?.principal_id ?? user?.sub ?? ''

  const [tab, setTab] = useState<ApprovalsTab>('elevations')

  // JIT step-up elevation state
  const [filter, setFilter] = useState<ApprovalListFilter>({ status: '', plane: '' })
  const [applied, setApplied] = useState<ApprovalListFilter>({ status: '', plane: '' })
  const [selectedId, setSelectedId] = useState<string>('')
  const [reason, setReason] = useState('')
  const [confirmRevoke, setConfirmRevoke] = useState(false)
  const [actionError, setActionError] = useState<string | null>(null)

  // Top-up request queue state
  const [topupFilter, setTopupFilter] = useState<TopUpListFilter>({ status: '' })
  const [appliedTopupFilter, setAppliedTopupFilter] = useState<TopUpListFilter>({ status: '' })
  const [selectedTopupId, setSelectedTopupId] = useState<string>('')
  const [approvedAmount, setApprovedAmount] = useState('')
  const [topupNote, setTopupNote] = useState('')
  const [topupError, setTopupError] = useState<string | null>(null)

  const query = useQuery({
    queryKey: ['approvals', applied],
    queryFn: () => listApprovals(applied),
    retry: false,
  })

  const topupQuery = useQuery({
    queryKey: ['top-up-requests', appliedTopupFilter],
    queryFn: () => listTopUpRequests(appliedTopupFilter),
    retry: false,
  })

  const rows = useMemo(() => query.data ?? [], [query.data])
  const selected: ApprovalRequest | null = useMemo(
    () => rows.find((r) => r.id === selectedId) ?? rows[0] ?? null,
    [rows, selectedId],
  )

  const topupRows = useMemo(() => topupQuery.data ?? [], [topupQuery.data])
  const selectedTopup: TopUpRequest | null = useMemo(
    () => topupRows.find((r) => r.id === selectedTopupId) ?? topupRows[0] ?? null,
    [topupRows, selectedTopupId],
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

  const decideTopUp = useMutation({
    mutationFn: (vars: { id: string; decision: 'approve' | 'reject'; approved_amount?: string; note?: string }) =>
      decideTopUpRequest(vars.id, {
        decision: vars.decision,
        approved_amount: vars.approved_amount,
        note: vars.note,
      }),
    onSuccess: (updated, vars) => {
      setTopupError(null)
      setApprovedAmount('')
      setTopupNote('')
      toast.success(`Top-up request ${updated.id} ${vars.decision === 'approve' ? 'approved' : 'rejected'}.`)
      void qc.invalidateQueries({ queryKey: ['top-up-requests'] })
      void qc.invalidateQueries({ queryKey: ['me-top-up-requests'] })
      void qc.invalidateQueries({ queryKey: ['me-budgets'] })
    },
    onError: (err) => {
      setTopupError(describeApiError(err, { action: 'decide top-up request' }).summary)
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

  function submitTopUpDecision(decision: 'approve' | 'reject') {
    if (!selectedTopup) return
    setTopupError(null)
    decideTopUp.mutate({
      id: selectedTopup.id,
      decision,
      approved_amount: decision === 'approve' ? approvedAmount : undefined,
      note: topupNote,
    })
  }

  const isSelfTopUp = Boolean(
    callerPrincipal && selectedTopup?.principal_id && selectedTopup.principal_id === callerPrincipal,
  )

  return (
    <Page>
      <PageHeader
        title="Approvals"
        description="Just-in-time step-up consent queue and quota top-up approval inbox."
        actions={
          <ReloadButton
            onClick={() => {
              if (tab === 'elevations') void query.refetch()
              else void topupQuery.refetch()
            }}
            fetching={tab === 'elevations' ? query.isFetching : topupQuery.isFetching}
          />
        }
      />

      <Tabs
        label="Approval queues"
        value={tab}
        onChange={setTab}
        items={[
          { id: 'elevations', label: 'Step-up elevations' },
          { id: 'topups', label: 'Top-up requests' },
        ]}
      >
        {tab === 'elevations' ? (
          <div className="space-y-6">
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
          </div>
        ) : (
          <div className="space-y-6">
            <FilterBar
              label="Top-up request filters"
              onApply={() => setAppliedTopupFilter({ ...topupFilter })}
              onReset={() => {
                const empty: TopUpListFilter = { status: '', principal_id: '', budget_id: '' }
                setTopupFilter(empty)
                setAppliedTopupFilter(empty)
              }}
            >
              <Field label="Status">
                {(control) => (
                  <select
                    {...control}
                    className={selectClass}
                    value={topupFilter.status ?? ''}
                    onChange={(e) => setTopupFilter((f) => ({ ...f, status: e.target.value as TopUpStatus | '' }))}
                  >
                    {TOPUP_STATUSES.map((s) => (
                      <option key={s || 'all'} value={s}>{s || 'All statuses'}</option>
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
                    placeholder="principal-…"
                    value={topupFilter.principal_id ?? ''}
                    onChange={(e) => setTopupFilter((f) => ({ ...f, principal_id: e.target.value }))}
                  />
                )}
              </Field>
              <Field label="Budget">
                {(control) => (
                  <input
                    {...control}
                    type="text"
                    className={inputClass}
                    placeholder="budget ID"
                    value={topupFilter.budget_id ?? ''}
                    onChange={(e) => setTopupFilter((f) => ({ ...f, budget_id: e.target.value }))}
                  />
                )}
              </Field>
            </FilterBar>

            <Section title="Top-up requests">
              {topupQuery.isError ? (
                <Notice tone="denied" role="alert">
                  Could not load top-up requests: {describeApiError(topupQuery.error, { action: 'list top-up requests' }).summary}
                </Notice>
              ) : !topupQuery.data ? (
                <Loading label="Loading top-up requests" />
              ) : topupRows.length === 0 ? (
                <EmptyState>No quota top-up requests match the current filter.</EmptyState>
              ) : (
                <Table caption="Quota top-up requests">
                  <thead>
                    <tr>
                      <Th>ID</Th>
                      <Th>Status</Th>
                      <Th>Requester</Th>
                      <Th>Budget</Th>
                      <Th align="right">Requested</Th>
                      <Th align="right">Approved</Th>
                      <Th>Justification</Th>
                      <Th>Window / expires</Th>
                      <Th align="right">Actions</Th>
                    </tr>
                  </thead>
                  <tbody>
                    {topupRows.map((req) => (
                      <tr key={req.id}>
                        <Td mono><ShortId value={req.id} /></Td>
                        <Td><StatusBadge status={req.status} tone={approvalTone(req.status)} /></Td>
                        <Td wrap>
                          {req.principal_display ? (
                            <span>{req.principal_display} (<ShortId value={req.principal_id} />)</span>
                          ) : (
                            <ShortId value={req.principal_id} />
                          )}
                        </Td>
                        <Td mono wrap>{req.budget_id}</Td>
                        <Td numeric mono>{formatTopUpAmount(req.requested_amount, req.unit, req.currency)}</Td>
                        <Td numeric mono>{formatTopUpAmount(req.approved_amount, req.unit, req.currency)}</Td>
                        <Td wrap>{req.justification || '—'}</Td>
                        <Td><Time value={req.window_end ?? req.expires_at} /></Td>
                        <Td align="right">
                          <Button
                            size="sm"
                            variant={selectedTopup?.id === req.id ? 'primary' : 'secondary'}
                            onClick={() => {
                              setSelectedTopupId(req.id)
                              setTopupError(null)
                              setApprovedAmount('')
                              setTopupNote('')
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

            {selectedTopup && (
              <Section title="Top-up request detail">
                <Panel className="space-y-4">
                  {topupError && <Notice tone="denied" role="alert">{topupError}</Notice>}

                  {isSelfTopUp && (selectedTopup.status === 'pending' || selectedTopup.status === 'approving') && (
                    <Notice tone="warning" role="note">
                      You cannot approve or reject your own top-up request (self-approval is forbidden).
                    </Notice>
                  )}

                  <div className="flex flex-wrap items-center gap-2">
                    <StatusBadge status={selectedTopup.status} tone={approvalTone(selectedTopup.status)} />
                    <Code>{selectedTopup.id}</Code>
                  </div>

                  <DescriptionList
                    items={[
                      {
                        term: 'Requester',
                        detail: selectedTopup.principal_display ? (
                          <span>{selectedTopup.principal_display} (<Code>{selectedTopup.principal_id}</Code>)</span>
                        ) : (
                          <Code>{selectedTopup.principal_id}</Code>
                        ),
                      },
                      { term: 'Budget', detail: <Code>{selectedTopup.budget_id}</Code> },
                      { term: 'Scope key', detail: selectedTopup.scope_key ? <Code>{selectedTopup.scope_key}</Code> : '—' },
                      { term: 'Override group', detail: selectedTopup.override_group || '—' },
                      { term: 'Window ID', detail: selectedTopup.window_id || '—' },
                      { term: 'Tier / unit', detail: selectedTopup.currency ? `${selectedTopup.unit} (${selectedTopup.currency})` : selectedTopup.unit },
                      { term: 'Requested amount', detail: formatTopUpAmount(selectedTopup.requested_amount, selectedTopup.unit, selectedTopup.currency) },
                      { term: 'Approved amount', detail: formatTopUpAmount(selectedTopup.approved_amount, selectedTopup.unit, selectedTopup.currency) },
                      { term: 'Justification', detail: selectedTopup.justification || '—' },
                      ...(selectedTopup.survey_responses && Object.keys(selectedTopup.survey_responses).length > 0
                        ? [{
                            term: 'Survey responses',
                            detail: (
                              <ul className="space-y-0.5 text-xs">
                                {Object.entries(selectedTopup.survey_responses).map(([k, v]) => (
                                  <li key={k}><Code>{k}</Code>: {v}</li>
                                ))}
                              </ul>
                            ),
                          }]
                        : []),
                      { term: 'Approver groups', detail: selectedTopup.approver_groups?.length ? selectedTopup.approver_groups.join(', ') : '—' },
                      { term: 'Approver roles', detail: selectedTopup.approver_roles?.length ? selectedTopup.approver_roles.join(', ') : '—' },
                      { term: 'Window end', detail: selectedTopup.window_end ? <Time value={selectedTopup.window_end} /> : '—' },
                      { term: 'Expires at', detail: <Time value={selectedTopup.expires_at} /> },
                      { term: 'Decided by', detail: selectedTopup.decided_by ? <Code>{selectedTopup.decided_by}</Code> : '—' },
                      { term: 'Decided at', detail: selectedTopup.decided_at ? <Time value={selectedTopup.decided_at} /> : '—' },
                      { term: 'Approver note', detail: selectedTopup.approver_note || '—' },
                      {
                        term: 'Receipt',
                        detail: selectedTopup.receipt
                          ? `${selectedTopup.receipt.signed ? 'signed' : 'unsigned'}${selectedTopup.receipt.key_id ? ` · key ${selectedTopup.receipt.key_id}` : ''}${selectedTopup.receipt.payload_sha256 ? ` · ${selectedTopup.receipt.payload_sha256}` : ''}`
                          : '—',
                      },
                    ]}
                  />

                  {(selectedTopup.status === 'pending' || selectedTopup.status === 'approving') && (
                    <div className="space-y-3 border-t border-line pt-4">
                      <div className="grid gap-4 sm:grid-cols-2">
                        <Field
                          label="Approved amount override (optional)"
                          hint={`Leave blank to approve ${formatTopUpAmount(selectedTopup.requested_amount, selectedTopup.unit, selectedTopup.currency)}.`}
                        >
                          {(control) => (
                            <input
                              {...control}
                              type="text"
                              className={inputClass}
                              value={approvedAmount}
                              placeholder={selectedTopup.requested_amount}
                              onChange={(e) => {
                                setApprovedAmount(e.target.value)
                                setTopupError(null)
                              }}
                            />
                          )}
                        </Field>
                        <Field
                          label="Decision note (optional)"
                          hint="Audit note recorded with the approval or rejection."
                        >
                          {(control) => (
                            <input
                              {...control}
                              type="text"
                              className={inputClass}
                              value={topupNote}
                              placeholder="e.g. Approved for sprint launch"
                              onChange={(e) => {
                                setTopupNote(e.target.value)
                                setTopupError(null)
                              }}
                            />
                          )}
                        </Field>
                      </div>

                      <div className="flex flex-wrap gap-2">
                        <Button
                          variant="primary"
                          disabled={decideTopUp.isPending}
                          disabledReason={isSelfTopUp ? 'You cannot approve your own top-up request.' : undefined}
                          onClick={() => submitTopUpDecision('approve')}
                        >
                          Approve top-up
                        </Button>
                        <Button
                          variant="danger"
                          disabled={decideTopUp.isPending}
                          disabledReason={isSelfTopUp ? 'You cannot reject your own top-up request.' : undefined}
                          onClick={() => submitTopUpDecision('reject')}
                        >
                          Reject top-up
                        </Button>
                      </div>
                    </div>
                  )}
                </Panel>
              </Section>
            )}
          </div>
        )}
      </Tabs>
    </Page>
  )
}
