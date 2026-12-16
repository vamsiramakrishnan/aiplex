import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import ScopeSelector from '../components/ScopeSelector'
import { RevisionConflictNotice } from '../components/RevisionConflictNotice'
import { Button, ConfirmAction, EmptyState, Field, Loading, LoadError, Notice, Panel, Section, StatusBadge, Table, Td, Th, inputClass, radioClass, selectClass, ReloadButton } from '../components/ui'
import { ADMIN_REASON, useAccess } from '../hooks/useAccess'
import { describeApiError } from '../api/errors'
import {
  ROLE_DESCRIPTIONS, ROLES, createRoleBinding, deleteRoleBinding, errorStatus, isRevisionConflict, isRevisionRequired, listRoleBindings, listRoles, updateRoleBinding,
  type IAMRole, type RoleBinding, type RoleInfo,
} from '../api/roleBindings'

const msg = (e: unknown) => describeApiError(e).summary

/** Role bindings decide who is an admin, so every state here says what is and is not known. */
export default function RoleBindings() {
  const access = useAccess()
  const cache = useQueryClient()
  const [form, setForm] = useState<{ mode: 'create' } | { mode: 'edit'; binding: RoleBinding } | null>(null)
  const bindings = useQuery({ queryKey: ['role-bindings'], queryFn: listRoleBindings, enabled: access.isAdmin })
  const roles = useQuery({ queryKey: ['iam-roles'], queryFn: listRoles, enabled: access.isAdmin })
  if (!access.isAdmin) {
    return <p role="status" className="text-sm text-muted">{ADMIN_REASON} Role bindings are visible to admins only.</p>
  }
  const pinsRequired = access.platform?.role_binding_pins_required
  const refresh = () => cache.invalidateQueries({ queryKey: ['role-bindings'] })
  const rows = bindings.data
  const loadFailed = bindings.isError
  return <Section
    title="Group role bindings"
    description="A role binding gives every member of an identity-provider group an AIPlex role and scopes. Bindings decide who is an admin, so review changes carefully."
    actions={<>
      <Button variant="primary" disabled={!!form} onClick={() => setForm({ mode: 'create' })}>Add role binding</Button>
      <ReloadButton onClick={() => void bindings.refetch()} fetching={bindings.isFetching} />
    </>}
  >
    {form && <BindingForm pinsRequired={pinsRequired} key={form.mode === 'edit' ? `${form.binding.id}@${form.binding.revision ?? '?'}` : 'create'} form={form} roles={roles.data} rolesError={roles.isError ? msg(roles.error) : undefined}
      onClose={() => setForm(null)} onSaved={() => { setForm(null); void refresh() }} onReload={() => { setForm(null); void bindings.refetch() }} />}
    {bindings.isPending && <Loading label="Loading role bindings" />}
    {loadFailed && !rows && <LoadError what="role bindings" error={bindings.error} onRetry={() => void bindings.refetch()} />}
    {loadFailed && rows && <Notice tone="denied" role="alert">
      Could not refresh role bindings: {msg(bindings.error)}. The rows below were read earlier and may be out of date.{' '}
      <Button variant="link" onClick={() => void bindings.refetch()}>Retry</Button>
    </Notice>}
    {rows && rows.length === 0 && !loadFailed && <EmptyState><span role="status">No role bindings. No group is granted a role through bindings.</span></EmptyState>}
    {rows && rows.length > 0 && <Table caption={loadFailed ? 'Role bindings (possibly out of date)' : 'Role bindings'}>
      <thead><tr><Th>Group</Th><Th>Role</Th><Th>Provider</Th><Th>Pool</Th><Th>Scopes</Th><Th>Description</Th><Th align="right">Revision</Th><Th><span className="sr-only">Actions</span></Th></tr></thead>
      <tbody>{rows.map((b) => <Row key={b.id} pinsRequired={pinsRequired} binding={b} stale={loadFailed} editing={form?.mode === 'edit' && form.binding.id === b.id} onEdit={() => setForm({ mode: 'edit', binding: b })} onChanged={() => void refresh()} onReload={() => void bindings.refetch()} />)}</tbody>
    </Table>}
  </Section>
}

function scopesCell(scopes: string[] | null | undefined) {
  if (!Array.isArray(scopes)) return <span className="text-muted">unknown</span>
  if (scopes.length === 0) return <span className="text-muted">none</span>
  return <ul className="space-y-0.5 font-mono text-xs">{scopes.map((s) => <li key={s}>{s}</li>)}</ul>
}

/** An empty pin means "any" only when the server is known not to require pins. */
function pinCell(value: string | undefined, pinsRequired: boolean | undefined) {
  if (value) return value
  return <span className="text-muted">{pinsRequired === false ? 'any' : 'not set'}</span>
}

function Row({ pinsRequired, binding: b, stale, editing, onEdit, onChanged, onReload }: { pinsRequired: boolean | undefined; binding: RoleBinding; stale: boolean; editing: boolean; onEdit: () => void; onChanged: () => void; onReload: () => void }) {
  const [confirming, setConfirming] = useState(false)
  const known = typeof b.revision === 'number'
  const remove = useMutation({
    mutationFn: () => deleteRoleBinding(b.id, b.revision as number),
    onSuccess: () => { setConfirming(false); onChanged() },
  })
  const conflict = remove.isError && (isRevisionConflict(remove.error) || errorStatus(remove.error) === 404)
  const ignored = pinsRequired === true && (!b.provider || !b.pool_id)
  const why = known ? undefined : 'The revision is unknown, so a change cannot be checked against it. Reload first.'
  const blocked = why ?? (stale ? 'Reload first: the list may be out of date.' : undefined)
  return <>
    <tr className="align-top">
      <Td className="break-words">{b.group}</Td><Td>{b.role}</Td>
      <Td className="break-words">{pinCell(b.provider, pinsRequired)}</Td><Td className="break-words">{pinCell(b.pool_id, pinsRequired)}
        {ignored && <div className="mt-1 flex flex-wrap items-center gap-1.5" title="Identity federation is on or several identity sources are configured, so this binding matches nobody until both are set."><StatusBadge status="ignored" tone="warning" /><span className="text-xs text-muted">needs provider and pool</span></div>}</Td>
      <Td>{scopesCell(b.scopes)}</Td><Td>{b.description || 'none'}</Td>
      <Td numeric>{known ? b.revision : <span className="text-muted">unknown</span>}</Td>
      <Td className="whitespace-nowrap">
        <div className="flex gap-2">
          <Button size="sm" disabledReason={blocked ?? (editing ? 'This binding is open in the edit form.' : undefined)} aria-label={`Edit ${b.group} ${b.role}`} onClick={onEdit}>Edit</Button>
          <Button size="sm" variant="danger" disabledReason={blocked ?? (confirming ? 'Confirm or cancel the deletion below.' : undefined)} aria-label={`Delete ${b.group} ${b.role}`} onClick={() => { remove.reset(); setConfirming(true) }}>Delete</Button>
        </div>
      </Td>
    </tr>
    {confirming && !conflict && (
      <ConfirmAction
        colSpan={8}
        message={<>Delete the role binding for group <strong>{b.group}</strong> ({b.role})? Members of the group lose the role this binding gives them.</>}
        pending={remove.isPending}
        pendingLabel="Deleting…"
        error={remove.isError ? `Could not delete: ${msg(remove.error)}` : undefined}
        onConfirm={() => remove.mutate()}
        onCancel={() => { setConfirming(false); remove.reset() }}
      />
    )}
    {conflict && <tr><td colSpan={8} className="border-b border-line p-3">
      {errorStatus(remove.error) === 404 ? (
        <Notice tone="denied" role="alert">
          <p>This role binding no longer exists. Nothing was deleted.</p>
          <Button className="mt-2" onClick={() => { setConfirming(false); remove.reset(); onReload() }}>Reload latest version</Button>
        </Notice>
      ) : (
        <RevisionConflictNotice
          error={remove.error}
          resource="role binding"
          onReload={() => { setConfirming(false); remove.reset(); onReload() }}
        />
      )}
    </td></tr>}
  </>
}

function pinPlaceholder(pinsRequired: boolean | undefined, what: 'issuer' | 'pool') {
  if (pinsRequired === true) return 'Required'
  if (pinsRequired === false) return `Empty: any ${what}`
  return `Not set`
}

type FormState = { mode: 'create' } | { mode: 'edit'; binding: RoleBinding }

function BindingForm({ pinsRequired, form, roles, rolesError, onClose, onSaved, onReload }: { pinsRequired: boolean | undefined; form: FormState; roles: RoleInfo[] | undefined; rolesError: string | undefined; onClose: () => void; onSaved: () => void; onReload: () => void }) {
  const editing = form.mode === 'edit' ? form.binding : null
  const [group, setGroup] = useState(editing?.group ?? '')
  const [role, setRole] = useState<IAMRole>(editing?.role ?? 'viewer')
  const adjuster = role === 'budget_adjuster'
  const needsPins = adjuster || pinsRequired
  const [provider, setProvider] = useState(editing?.provider ?? '')
  const [poolId, setPoolId] = useState(editing?.pool_id ?? '')
  const [description, setDescription] = useState(editing?.description ?? '')
  // Edit: the scopes the form shows are exactly what is sent. null means the stored scopes are unknown and must be stated before saving.
  // Create: 'defaults' omits scopes (the role's defaults); 'explicit' sends the list, possibly empty (grant none).
  const [scopes, setScopes] = useState<string[] | null>(editing ? (Array.isArray(editing.scopes) ? [...editing.scopes] : null) : null)
  const [explicit, setExplicit] = useState(false)
  const [conflict, setConflict] = useState(false)
  const [reset, setReset] = useState<IAMRole | null>(null)
  const defaultsFor = (r: IAMRole) => roles?.find((x) => x.role === r)?.default_scopes
  const save = useMutation({
    mutationFn: () => {
      const input = { group: group.trim(), role, provider: provider.trim(), pool_id: poolId.trim(), description: description.trim() }
      if (editing) return updateRoleBinding(editing.id, editing.revision as number, { ...input, scopes: scopes as string[] })
      return createRoleBinding({ ...input, ...(explicit || adjuster ? { scopes: scopes ?? [] } : {}) })
    },
    onSuccess: onSaved,
    onError: (e) => { setConflict(isRevisionConflict(e) || isRevisionRequired(e) || (editing !== null && errorStatus(e) === 404)) },
  })
  const scopesStated = adjuster
    ? !!scopes?.length && scopes.every((scope) => /^aiplex:budget:adjust:[a-z0-9][a-z0-9._-]{0,62}:[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(scope))
    : !editing || scopes !== null
  const pinsMissing = needsPins === true && (provider.trim() === '' || poolId.trim() === '')
  const valid = group.trim() !== '' && scopesStated && !pinsMissing
  const locked = save.isPending || conflict
  const dirtyScopes = editing && Array.isArray(editing.scopes) && scopes !== null && (scopes.length !== editing.scopes.length || scopes.some((s) => !editing.scopes!.includes(s)))
  // A new role starts from that role's defaults, shown before saving. Without a loaded defaults list nothing is guessed: the admin must state scopes.
  const changeRole = (next: IAMRole) => {
    setRole(next); save.reset(); setConflict(false)
    if (next === role) return
    if (!editing) {
      if (adjuster || next === 'budget_adjuster') { setExplicit(false); setScopes(null) }
      return
    }
    const defaults = defaultsFor(next)
    setScopes(defaults ? [...defaults] : null)
    setReset(next)
  }
  const submit = () => { setConflict(false); save.mutate() }
  const stateScopes = (values: string[]) => { setScopes(values); save.reset(); setConflict(false) }
  const title = editing ? 'Edit role binding' : 'Add role binding'
  const invalidReason = valid || locked ? undefined
    : !group.trim() ? 'Enter a group first.'
    : !scopesStated ? (adjuster ? 'Add an exact aiplex:budget:adjust:<tenant>:<budget> scope for each budget.' : 'State the scopes first.')
    : 'Enter both the provider and the pool ID first.'
  return <Panel className="space-y-4">
    <div role="group" aria-label={title} className="space-y-4">
    <Section as="div" level={3} title={title} />
    <Field label="Group">{(c) => <input {...c} className={inputClass} value={group} disabled={locked} onChange={(e) => setGroup(e.target.value)} placeholder="Identity provider group, for example aiplex-admins" />}</Field>
    <div className="space-y-1.5">
      <Field label="Role" hint={ROLE_DESCRIPTIONS[role]}>{(c) => <select {...c} className={selectClass} value={role} disabled={locked} onChange={(e) => changeRole(e.target.value as IAMRole)}>{ROLES.map((r) => <option key={r} value={r}>{r}</option>)}</select>}</Field>
      {editing && reset && (defaultsFor(reset)
        ? <p role="status" className="text-xs text-muted">Scopes were reset to the default scopes for {reset}. Adjust them below before saving.</p>
        : <p className="text-xs text-muted">The default scopes for {reset} are unavailable{rolesError ? ` (${rolesError})` : ''}, so none are assumed.</p>)}
    </div>
    {pinsRequired === true && <Notice tone="warning">Identity federation is on or several identity sources are configured. A binding without both a provider and a pool ID matches nobody.</Notice>}
    <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
      <Field label={needsPins === false ? 'Provider (issuer), optional' : 'Provider (issuer)'}>{(c) => <input {...c} className={inputClass} value={provider} disabled={locked} onChange={(e) => setProvider(e.target.value)} placeholder={pinPlaceholder(needsPins, 'issuer')} />}</Field>
      <Field label={needsPins === false ? 'Pool ID, optional' : 'Pool ID'}>{(c) => <input {...c} className={inputClass} value={poolId} disabled={locked} onChange={(e) => setPoolId(e.target.value)} placeholder={pinPlaceholder(needsPins, 'pool')} />}</Field>
    </div>
    <Field label="Description, optional">{(c) => <input {...c} className={inputClass} value={description} disabled={locked} onChange={(e) => setDescription(e.target.value)} />}</Field>
    <fieldset className="space-y-2" disabled={locked}>
      <legend className="text-sm font-medium text-fg">Scopes</legend>
      {!editing && !adjuster && <>
        <label className="flex items-center gap-2 text-sm"><input type="radio" className={radioClass} name="rb-scope-mode" checked={!explicit} onChange={() => { setExplicit(false); setScopes(null) }} /> Use the role's default scopes</label>
        <label className="flex items-center gap-2 text-sm"><input type="radio" className={radioClass} name="rb-scope-mode" checked={explicit} onChange={() => { setExplicit(true); setScopes([...(defaultsFor(role) ?? [])]) }} /> Choose the scopes (an empty choice grants none)</label>
        {!explicit && <p className="text-xs text-muted">{defaultsFor(role) ? `Defaults for ${role}: ${defaultsFor(role)!.length ? defaultsFor(role)!.join(', ') : 'none'}.` : `The server applies the defaults for ${role}${rolesError ? ` (could not list them: ${rolesError})` : ''}.`}</p>}
      </>}
      {editing && scopes === null && <Notice tone="denied" role="alert">The stored scopes are unknown. State the scopes below before saving; nothing is kept implicitly.</Notice>}
      {editing && !adjuster && scopes === null && <Button onClick={() => stateScopes([])}>Grant no scopes</Button>}
      {editing && scopes !== null && !dirtyScopes && <p className="text-xs text-muted">Scopes are unchanged: the {scopes.length} stored scope{scopes.length === 1 ? '' : 's'} are sent as shown.</p>}
      {(editing || explicit || adjuster) && <>
        {!adjuster && scopes !== null && scopes.length === 0 && <p role="status" className="text-sm">This binding will grant no scopes.</p>}
        <ScopeSelector
          customHint={adjuster ? 'Use one exact scope per budget, for example aiplex:budget:adjust:acme:baic-portal.' : undefined}
          available={adjuster ? [] : [...new Set([...(roles?.flatMap((r) => r.default_scopes) ?? []), ...(scopes ?? [])])]} selected={scopes ?? []} disabled={locked} onChange={stateScopes} />
      </>}
    </fieldset>
    {conflict && (editing && save.error && errorStatus(save.error) === 404 ? (
      <Notice tone="denied" role="alert"><p>This role binding no longer exists. Nothing was saved.</p>
        <Button className="mt-2" onClick={onReload}>Reload latest version</Button></Notice>
    ) : (
      <RevisionConflictNotice error={save.error} onReload={onReload} resource={editing ? `role binding ${editing.group}` : undefined} />
    ))}
    {save.isError && !conflict && <Notice tone="denied" role="alert">{!editing && errorStatus(save.error) === 409 ? 'A role binding for this provider, pool, group and role already exists. Edit that one instead.' : `Could not save: ${msg(save.error)}`}</Notice>}
    <div className="flex gap-2">
      <Button variant="primary" disabled={locked} disabledReason={invalidReason} onClick={submit}>{save.isPending ? 'Saving…' : editing ? 'Save changes' : 'Create role binding'}</Button>
      <Button disabled={save.isPending} onClick={onClose}>Cancel</Button>
    </div>
    </div>
  </Panel>
}
