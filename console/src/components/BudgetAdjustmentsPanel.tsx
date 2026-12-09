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
}

export default function BudgetAdjustmentsPanel({
  targetKind,
  targetId,
  unit,
  currency,
  partition,
  windowIds = [],
}: Props) {
  const access = useAccess()
  const toast = useToast()
  const queryClient = useQueryClient()

  const defaultPrefix = partition === 'per_actor' ? 'actor:' : 'principal:'
  const [scopeKey, setScopeKey] = useState('')
  const [mode, setMode] = useState<AdjustmentMode>('top_up')
  const [entryId, setEntryId] = useState('')
  const [amount, setAmount] = useState('')
  const [windowId, setWindowId] = useState('')
  const [model, setModel] = useState('')
  const [expiresAt, setExpiresAt] = useState('')
  const [reason, setReason] = useState('')
  const [confirmVoid, setConfirmVoid] = useState<{ rec: BudgetAdjustmentRecord & { spec: NonNullable<BudgetAdjustmentRecord['spec']> }; entryId?: string } | null>(null)
  const [conflictError, setConflictError] = useState<unknown>(null)

  const queryKey = ['budget-adjustments', targetKind, targetId]
  const list = useQuery({
    queryKey,
    queryFn: () =>
      targetKind === 'budget'
        ? listBudgetAdjustments(targetId)
        : listOverrideGroupAdjustments(targetId),
    retry: false,
  })

  const reload = () => {
    setConflictError(null)
    void queryClient.invalidateQueries({ queryKey })
  }

  const submit = useMutation({
    mutationFn: async () => {
      const cleanScope = scopeKey.trim()
      if (!cleanScope.startsWith('principal:') && !cleanScope.startsWith('actor:')) {
        throw new Error(`Scope key must start with "principal:" or "actor:" (for example ${defaultPrefix}alice).`)
      }
      const cleanAmount = amount.trim()
      if (!/^\d+(?:\.\d+)?$/.test(cleanAmount)) {
        throw new Error('Amount must be an exact non-negative decimal string (for example 25.00 or 5000).')
      }
      const existing = (list.data ?? []).find((r) => r.spec.scope_key === cleanScope)
      const expiresIso = expiresAt.trim() ? new Date(expiresAt).toISOString() : undefined

      if (mode === 'top_up') {
        const req = {
          scope_key: cleanScope,
          amount: cleanAmount,
          unit,
          ...(unit === 'cost' && currency ? { currency } : {}),
          ...(entryId.trim() ? { entry_id: entryId.trim() } : {}),
          ...(windowId.trim() ? { window_id: windowId.trim() } : {}),
          ...(model.trim() ? { model: model.trim() } : {}),
          ...(expiresIso ? { expires_at: expiresIso } : {}),
          ...(reason.trim() ? { reason: reason.trim() } : {}),
        }
        return targetKind === 'budget'
          ? createBudgetTopUp(targetId, req, existing?.revision)
          : createOverrideGroupTopUp(targetId, req, existing?.revision)
      }

      const generatedId = entryId.trim() || `override-${Date.now()}`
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
      const baseEntries = existing?.spec.entries ?? []
      const nextEntries = [...baseEntries.filter((e) => e.id !== generatedId), entry]
      const adjustment = {
        id: adjId,
        target_kind: targetKind,
        target_id: targetId,
        scope_key: cleanScope,
        ...(cleanScope.startsWith('principal:') ? { principal_id: cleanScope.slice('principal:'.length) } : {}),
        entries: nextEntries,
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
      void queryClient.invalidateQueries({ queryKey })
      void queryClient.invalidateQueries({ queryKey: ['budget-status', targetId] })
    },
    onError: (err) => {
      if (isRevisionConflict(err) || isRevisionRequired(err)) {
        setConflictError(err)
      }
    },
  })

  const voidMutation = useMutation({
    mutationFn: async (target: { rec: BudgetAdjustmentRecord & { spec: NonNullable<BudgetAdjustmentRecord['spec']> }; entryId?: string }) => {
      const { rec, entryId: removeEntryId } = target
      if (removeEntryId && rec.spec.entries.length > 1) {
        const updated = {
          ...rec.spec,
          entries: rec.spec.entries.filter((e) => e.id !== removeEntryId),
        }
        return targetKind === 'budget'
          ? putBudgetAdjustment(targetId, updated, rec.revision)
          : putOverrideGroupAdjustment(targetId, updated, rec.revision)
      }
      if (targetKind === 'budget') {
        await deleteBudgetAdjustment(targetId, rec.id, rec.revision)
      } else {
        await deleteOverrideGroupAdjustment(targetId, rec.id, rec.revision)
      }
      return null
    },
    onSuccess: () => {
      toast.success('Voided adjustment entry.')
      setConfirmVoid(null)
      setConflictError(null)
      void queryClient.invalidateQueries({ queryKey })
      void queryClient.invalidateQueries({ queryKey: ['budget-status', targetId] })
    },
    onError: (err) => {
      if (isRevisionConflict(err) || isRevisionRequired(err)) {
        setConflictError(err)
      }
    },
  })

  const records = list.data ?? []
  const mutationErr = submit.error ?? voidMutation.error

  return (
    <Section
      level={3}
      title={targetKind === 'budget' ? `Adjustments and top-ups (${targetId})` : `Override group adjustments (${targetId})`}
      description="Grant expiring top-ups or per-caller limit overrides using exact decimal strings. Optimistic concurrency uses If-Match revisions."
      actions={<ReloadButton onClick={reload} fetching={list.isFetching} label="Reload adjustments" />}
    >
      {conflictError != null && (
        <RevisionConflictNotice
          error={conflictError}
          onReload={reload}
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

      {records.length > 0 && (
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
                const isConfirming = confirmVoid?.rec.id === rec.id && confirmVoid.entryId === entry.id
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
                        <Button
                          size="sm"
                          variant="danger"
                          disabledReason={access.isAdmin ? undefined : ADMIN_REASON}
                          aria-label={`Void entry ${entry.id}`}
                          onClick={() => {
                            voidMutation.reset()
                            setConfirmVoid({ rec, entryId: entry.id })
                          }}
                        >
                          Void
                        </Button>
                      </Td>
                    </tr>
                    {isConfirming && (
                      <ConfirmAction
                        colSpan={8}
                        message={
                          rec.spec.entries.length > 1
                            ? <>Remove entry <strong>{entry.id}</strong> from {rec.spec.scope_key} at revision {rec.revision}?</>
                            : <>Delete adjustment record for <strong>{rec.spec.scope_key}</strong> (last entry <strong>{entry.id}</strong>) at revision {rec.revision}?</>
                        }
                        confirmLabel="Confirm void"
                        pendingLabel="Voiding…"
                        pending={voidMutation.isPending}
                        onConfirm={() => voidMutation.mutate({ rec, entryId: entry.id })}
                        onCancel={() => {
                          voidMutation.reset()
                          setConfirmVoid(null)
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

      {access.isAdmin && (
        <Panel className="mt-4 space-y-4">
          <form
            aria-label={`Add adjustment for ${targetId}`}
            className="space-y-4"
            onSubmit={(e: FormEvent) => {
              e.preventDefault()
              submit.mutate()
            }}
          >
            <div className="grid gap-3 sm:grid-cols-3">
              <Field label="Scope key" hint={`Prefix with principal: or actor: (default ${defaultPrefix})`}>
                {(c) => (
                  <input
                    {...c}
                    className={`${inputClass} font-mono text-xs`}
                    required
                    value={scopeKey}
                    onChange={(e) => setScopeKey(e.target.value)}
                    placeholder={`${defaultPrefix}alice@example.com`}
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
              <Field label="Entry ID (optional)">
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
              <Field label="Expires at (optional)">
                {(c) => (
                  <input
                    {...c}
                    type="datetime-local"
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
            </div>
            {mutationErr && !isRevisionConflict(mutationErr) && !isRevisionRequired(mutationErr) && (
              <Notice tone="denied" role="alert">
                Could not save adjustment: {describeApiError(mutationErr).summary}
              </Notice>
            )}
            <Button type="submit" variant="primary" disabled={submit.isPending || !!conflictError}>
              {submit.isPending ? 'Saving…' : mode === 'top_up' ? 'Grant top-up' : 'Save limit override'}
            </Button>
          </form>
        </Panel>
      )}
    </Section>
  )
}
