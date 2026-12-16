import { Fragment, useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  canonicalAdjustmentId,
  createBudgetTopUp,
  createOverrideGroupTopUp,
  deleteBudgetAdjustment,
  deleteOverrideGroupAdjustment,
  listBudgetAdjustments,
  listOverrideGroupAdjustments,
  putBudgetAdjustment,
  putOverrideGroupAdjustment,
  type AdjustmentEntry,
  type AdjustmentMode,
  type AdjustmentTargetKind,
  type BudgetAdjustmentRecord,
} from '../api/budgets'
import { describeApiError, isRevisionConflict, isRevisionRequired } from '../api/errors'
import { useAccess, ADMIN_REASON } from '../hooks/useAccess'
import { RevisionConflictNotice } from './RevisionConflictNotice'
import { useToast } from './Toast'
import {
  Badge,
  Button,
  Code,
  ConfirmAction,
  EmptyState,
  Field,
  Loading,
  Notice,
  Panel,
  ReloadButton,
  Section,
  Table,
  Td,
  Th,
  Time,
  inputClass,
  selectClass,
} from './ui'

interface Props {
  targetKind: AdjustmentTargetKind
  targetId: string
  unit: string
  currency?: string
  partition?: string
  windowIds?: string[]
  stale?: boolean
}

export default function BudgetAdjustmentsPanel({
  targetKind,
  targetId,
  unit,
  currency,
  partition,
  windowIds = [],
  stale = false,
}: Props) {
  const access = useAccess()
  const toast = useToast()
  const queryClient = useQueryClient()

  const canWrite = access.isAdmin || (targetKind === 'budget' && access.adjustmentBudgetIds.includes(targetId))
  const example = partition === 'per_actor' ? 'actor:alice'
    : partition === 'per_principal_model' ? 'principal-model:alice/provider/model'
    : partition === 'per_principal_project' ? 'principal-project:alice/project' : 'principal:alice'
  const prefix = example.slice(0, example.indexOf(':') + 1)
  const [scopeKey, setScopeKey] = useState('')
  const [mode, setMode] = useState<AdjustmentMode>('top_up')
  const [entryId, setEntryId] = useState('')
  const [amount, setAmount] = useState('')
  const [windowId, setWindowId] = useState('')
  const [model, setModel] = useState('')
  const [expiresAt, setExpiresAt] = useState('')
  const [reason, setReason] = useState('')
  type Change = { rec: BudgetAdjustmentRecord & { spec: NonNullable<BudgetAdjustmentRecord['spec']> }; entryId: string; amount?: string }
  const [change, setChange] = useState<Change | null>(null)
  const [conflictError, setConflictError] = useState<unknown>(null)

  const queryKey = ['budget-adjustments', access.tenantId, targetKind, targetId]
  const list = useQuery({
    queryKey,
    queryFn: async () => {
      const rows = await (targetKind === 'budget' ? listBudgetAdjustments(targetId) : listOverrideGroupAdjustments(targetId))
      if (access.tenantId && rows.some(r => r.tenant_id && r.tenant_id !== access.tenantId)) {
        throw new Error('Unexpected tenant in budget adjustments')
      }
      return rows
    },
    retry: false,
    staleTime: 0,
  })

  const records = list.data ?? []
  const blocked = !canWrite ? ADMIN_REASON
    : stale || !list.isSuccess || list.isFetching || conflictError ? 'Load the latest budget and adjustments before making changes.'
    : undefined
  const validChange = change && records.includes(change.rec)

  const reload = async () => {
    setChange(null)
    const result = await list.refetch()
    if (result.isSuccess) {
      setConflictError(null)
      submit.reset()
      changeMutation.reset()
    }
  }

  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey })
    void queryClient.invalidateQueries({ queryKey: targetKind === 'budget' ? ['budget-status', targetId] : ['budget-status'] })
  }

  const onError = (err: unknown) => {
    if (isRevisionConflict(err) || isRevisionRequired(err)) setConflictError(err)
  }

  const submit = useMutation({
    mutationFn: async () => {
      const cleanScope = scopeKey.trim()
      if (!cleanScope.startsWith(prefix) || !cleanScope.slice(prefix.length).trim()) {
        throw new Error(`Use a scope key for this partition, for example ${example}.`)
      }
      const cleanAmount = amount.trim()
      if (!/^\d+(?:\.\d+)?$/.test(cleanAmount)) {
        throw new Error('Amount must be an exact non-negative decimal string (for example 25.00 or 5000).')
      }
      const existing = records.find((r) => r.spec.scope_key === cleanScope)
      const expiresIso = expiresAt.trim() ? new Date(expiresAt).toISOString() : undefined
      if (expiresIso && Date.parse(expiresIso) <= Date.now() && (mode === 'override_limit' || !entryId.trim())) {
        throw new Error('Choose a future expiration.')
      }

      if (mode === 'top_up') {
        if (!expiresIso) throw new Error('Choose a future expiration for the top-up.')
        if (!/[1-9]/.test(cleanAmount)) throw new Error('A top-up must be positive.')
        // Keep the generated key visible through an ambiguous failure. Retrying
        // the same grant uses the server's keyed append, even after a lost reply.
        const grantId = entryId.trim() || `tu-${crypto.randomUUID()}`
        setEntryId(grantId)
        const req = {
          scope_key: cleanScope,
          amount: cleanAmount,
          unit,
          ...(unit === 'cost' && currency ? { currency } : {}),
          entry_id: grantId,
          ...(windowId.trim() ? { window_id: windowId.trim() } : {}),
          ...(model.trim() ? { model: model.trim() } : {}),
          expires_at: expiresIso,
          ...(reason.trim() ? { reason: reason.trim() } : {}),
        }
        return targetKind === 'budget'
          ? createBudgetTopUp(targetId, req)
          : createOverrideGroupTopUp(targetId, req)
      }

      const generatedId = entryId.trim() || `override-${crypto.randomUUID()}`
      const baseEntries = existing?.spec.entries ?? []
      if (baseEntries.some(e => e.id === generatedId)) throw new Error('Entry ID already in use. Change the amount from the existing override row or choose a new ID.')
      if (baseEntries.some(e => e.mode === 'override_limit' && !e.window_start &&
        (e.window_id ?? '') === windowId.trim() && (e.model ?? '') === model.trim() &&
        (!e.expires_at || Date.parse(e.expires_at) > Date.now()))) {
        throw new Error('An active override already targets this window and model. Change its amount in the table.')
      }
      const adjId = existing?.id ?? await canonicalAdjustmentId(targetKind, targetId, cleanScope)
      const entry: AdjustmentEntry = {
        id: generatedId,
        mode: 'override_limit',
        unit,
        ...(unit === 'cost' && currency ? { currency } : {}),
        amount: cleanAmount,
        ...(windowId.trim() ? { window_id: windowId.trim() } : {}),
        ...(model.trim() ? { model: model.trim() } : {}),
        ...(expiresIso ? { expires_at: expiresIso } : {}),
        ...(reason.trim() ? { reason: reason.trim() } : {}),
      }
      const adjustment = {
        ...(existing?.spec ?? {
          id: adjId,
          target_kind: targetKind,
          target_id: targetId,
          scope_key: cleanScope,
          ...(cleanScope.startsWith('principal:') ? { principal_id: cleanScope.slice('principal:'.length) } : {}),
        }),
        entries: [...baseEntries, entry],
      }
      const revision = existing ? existing.revision : 0
      return targetKind === 'budget'
        ? putBudgetAdjustment(targetId, adjustment, revision)
        : putOverrideGroupAdjustment(targetId, adjustment, revision)
    },
    onSuccess: () => {
      toast.success(`Saved ${mode === 'top_up' ? 'top-up' : 'limit override'} for ${targetId}.`)
      setConflictError(null)
      setAmount('')
      setEntryId('')
      setReason('')
      refresh()
    },
    onError,
  })

  // Operate on the revision the user actually reviewed. Never move a
  // confirmation to a newer row just because its entry ID still matches.
  const changeMutation = useMutation({
    mutationFn: async ({ rec, entryId, amount }: Change) => {
      if (amount !== undefined || rec.spec.entries.length > 1) {
        const entries = amount === undefined
          ? rec.spec.entries.filter(e => e.id !== entryId)
          : rec.spec.entries.map(e => e.id === entryId ? { ...e, amount: amount.trim() } : e)
        const updated = { ...rec.spec, entries }
        return targetKind === 'budget'
          ? putBudgetAdjustment(targetId, updated, rec.revision)
          : putOverrideGroupAdjustment(targetId, updated, rec.revision)
      }
      if (targetKind === 'budget') await deleteBudgetAdjustment(targetId, rec.id, rec.revision)
      else await deleteOverrideGroupAdjustment(targetId, rec.id, rec.revision)
      return null
    },
    onSuccess: (_, { amount }) => {
      toast.success(amount === undefined ? 'Voided adjustment entry.' : 'Updated limit override.')
      setChange(null)
      refresh()
    },
    onError,
  })

  const busy = submit.isPending || changeMutation.isPending
  const mutationErr = submit.error ?? changeMutation.error

  return (
    <Section
      level={3}
      title={targetKind === 'budget' ? `Adjustments and top-ups (${targetId})` : `Override group adjustments (${targetId})`}
      description="Grant expiring top-ups or per-caller limit overrides using exact decimal strings. Optimistic concurrency uses If-Match revisions."
      actions={<ReloadButton onClick={reload} fetching={list.isFetching || busy} label="Reload adjustments" />}
    >
      {conflictError != null && (
        <RevisionConflictNotice
          error={conflictError}
          onReload={reload}
          loading={list.isFetching}
          resource={`${targetKind === 'budget' ? 'budget' : 'override group'} ${targetId} adjustments`}
        />
      )}

      {list.isPending && <Loading label="Loading budget adjustments…" />}
      {list.isError && (
        <Notice tone="denied" role="alert">
          Could not load adjustments: {describeApiError(list.error).summary}
        </Notice>
      )}

      {!list.isLoading && !list.isError && records.length === 0 && (
        <EmptyState>No adjustments or top-ups recorded for this {targetKind === 'budget' ? 'budget' : 'override group'}.</EmptyState>
      )}

      {list.isSuccess && change && !validChange && <Notice tone="warning" role="alert">This adjustment changed. Review the new entries before continuing.</Notice>}
      {list.isSuccess && records.length > 0 && (
        <Table caption="Budget adjustments">
          <thead>
            <tr>
              <Th>Scope key</Th>
              <Th>Entry ID</Th>
              <Th>Mode</Th>
              <Th align="right">Amount</Th>
              <Th>Target window / model</Th>
              <Th>Expires</Th>
              <Th align="right">Revision</Th>
              <Th><span className="sr-only">Actions</span></Th>
            </tr>
          </thead>
          <tbody>
            {records.map((rec) =>
              rec.spec.entries.map((entry) => {
                const voidKey = `${rec.id}:${entry.id}`
                const isConfirming = change?.rec === rec && change.entryId === entry.id
                return (
                  <Fragment key={voidKey}>
                    <tr>
                      <Td mono wrap>{rec.spec.scope_key}</Td>
                      <Td mono>{entry.id}</Td>
                      <Td><Badge>{entry.mode === 'top_up' ? 'top-up' : 'override limit'}</Badge></Td>
                      <Td numeric>{entry.unit === 'cost' && entry.currency ? `${entry.currency} ${entry.amount}` : `${entry.amount} ${entry.unit}`}</Td>
                      <Td>
                        <div className="text-xs">
                          {entry.window_id ? <Code nowrap>{entry.window_id}</Code> : 'all windows'}
                          {entry.model ? <> · <Code nowrap>{entry.model}</Code></> : ''}
                        </div>
                        {entry.reason && <div className="text-xs text-muted">{entry.reason}</div>}
                      </Td>
                      <Td>{entry.expires_at ? <Time value={entry.expires_at} /> : 'no expiry'}</Td>
                      <Td numeric>{rec.revision}</Td>
                      <Td>
                        {entry.mode === 'override_limit' && canWrite && (
                          <Button size="sm" disabled={busy} disabledReason={blocked} aria-label={`Change amount for ${entry.id}`}
                            onClick={() => {
                              submit.reset()
                              changeMutation.reset()
                              setChange({ rec, entryId: entry.id, amount: entry.amount })
                            }}>Change amount</Button>
                        )}
                        <Button size="sm" variant="danger" disabled={busy} disabledReason={blocked}
                          aria-label={`Void entry ${entry.id}`}
                          onClick={() => {
                            submit.reset()
                            changeMutation.reset()
                            setChange({ rec, entryId: entry.id })
                          }}>Void</Button>
                      </Td>
                    </tr>
                    {isConfirming && (
                      <ConfirmAction
                        colSpan={8}
                        message={
                          change.amount !== undefined
                            ? <>Change <strong>{entry.id}</strong> for {rec.spec.scope_key} at revision {rec.revision} to{' '}
                              <input aria-label="New override amount" className={inputClass} disabled={busy} value={change.amount}
                                onChange={e => setChange({ ...change, amount: e.target.value })} /> {entry.currency || entry.unit}</>
                            : rec.spec.entries.length > 1
                            ? <>Remove entry <strong>{entry.id}</strong> from {rec.spec.scope_key} at revision {rec.revision}?</>
                            : <>Delete adjustment record for <strong>{rec.spec.scope_key}</strong> (last entry <strong>{entry.id}</strong>) at revision {rec.revision}?</>
                        }
                        confirmLabel={change.amount === undefined ? 'Confirm void' : 'Save amount'}
                        pendingLabel="Saving…"
                        pending={changeMutation.isPending}
                        disabledReason={blocked ?? (change.amount !== undefined && !/^\d+(?:\.\d+)?$/.test(change.amount.trim()) ? 'Enter an exact non-negative amount.' : undefined)}
                        onConfirm={() => changeMutation.mutate(change)}
                        onCancel={() => {
                          changeMutation.reset()
                          setChange(null)
                        }}
                      />
                    )}
                  </Fragment>
                )
              }),
            )}
          </tbody>
        </Table>
      )}

      {canWrite && (
        <Panel className="mt-4 space-y-4">
          <form
            aria-label={`Add adjustment for ${targetId}`}
            className="space-y-4"
            onSubmit={(e: FormEvent) => {
              e.preventDefault()
              if (blocked || busy || validChange) return
              changeMutation.reset()
              submit.mutate()
            }}
          >
            <fieldset disabled={busy} className="grid gap-3 sm:grid-cols-3">
              <Field label="Scope key" hint={`Use a canonical scope key such as ${example}.`}>
                {(c) => (
                  <input
                    {...c}
                    className={`${inputClass} font-mono text-xs`}
                    required
                    value={scopeKey}
                    onChange={(e) => setScopeKey(e.target.value)}
                    placeholder={example}
                  />
                )}
              </Field>
              <Field label="Adjustment mode">
                {(c) => (
                  <select {...c} className={selectClass} value={mode} onChange={(e) => setMode(e.target.value as AdjustmentMode)}>
                    <option value="top_up">Top-up (additive allowance)</option>
                    <option value="override_limit">Override limit (replace base cap)</option>
                  </select>
                )}
              </Field>
              <Field label={`Amount (${unit === 'cost' ? (currency || 'cost') : unit})`} hint="Exact decimal string; no floating-point rounding.">
                {(c) => (
                  <input
                    {...c}
                    className={`${inputClass} font-mono text-xs`}
                    required
                    value={amount}
                    onChange={(e) => setAmount(e.target.value)}
                    placeholder={unit === 'cost' ? '25.00' : '1000'}
                  />
                )}
              </Field>
              <Field label="Entry ID (optional)" hint="An ID is generated if blank. Reuse it to retry the same top-up.">
                {(c) => (
                  <input
                    {...c}
                    className={`${inputClass} font-mono text-xs`}
                    value={entryId}
                    onChange={(e) => setEntryId(e.target.value)}
                    placeholder="grant-dec-1"
                  />
                )}
              </Field>
              <Field label="Window ID (optional)">
                {(c) =>
                  windowIds.length > 0 ? (
                    <select {...c} className={selectClass} value={windowId} onChange={(e) => setWindowId(e.target.value)}>
                      <option value="">All windows</option>
                      {windowIds.map((id) => <option key={id} value={id}>{id}</option>)}
                    </select>
                  ) : (
                    <input
                      {...c}
                      className={`${inputClass} font-mono text-xs`}
                      value={windowId}
                      onChange={(e) => setWindowId(e.target.value)}
                      placeholder="optional window ID"
                    />
                  )
                }
              </Field>
              <Field label="Model filter (optional)">
                {(c) => (
                  <input
                    {...c}
                    className={`${inputClass} font-mono text-xs`}
                    value={model}
                    onChange={(e) => setModel(e.target.value)}
                    placeholder="optional model name"
                  />
                )}
              </Field>
              <Field label={mode === 'top_up' ? 'Expires at' : 'Expires at (optional)'} hint="Local time">
                {(c) => (
                  <input
                    {...c}
                    type="datetime-local"
                    required={mode === 'top_up'}
                    className={inputClass}
                    value={expiresAt}
                    onChange={(e) => setExpiresAt(e.target.value)}
                  />
                )}
              </Field>
              <Field label="Reason (optional)" className="sm:col-span-2">
                {(c) => (
                  <input
                    {...c}
                    className={inputClass}
                    value={reason}
                    onChange={(e) => setReason(e.target.value)}
                    placeholder="Ticket or operator note"
                  />
                )}
              </Field>
            </fieldset>
            {mutationErr != null && !isRevisionConflict(mutationErr) && !isRevisionRequired(mutationErr) && (
              <Notice tone="denied" role="alert">
                Could not save adjustment: {describeApiError(mutationErr).summary}
              </Notice>
            )}
            <Button type="submit" variant="primary" disabled={busy || !!validChange} disabledReason={blocked}>
              {submit.isPending ? 'Saving…' : mode === 'top_up' ? 'Grant top-up' : 'Save limit override'}
            </Button>
          </form>
        </Panel>
      )}
    </Section>
  )
}
