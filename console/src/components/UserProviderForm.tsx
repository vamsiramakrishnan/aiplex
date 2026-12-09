import { useState, type FormEvent } from 'react'
import { useMutation } from '@tanstack/react-query'
import {
  overlapConflict, providerRequest, putUserProvider, unknownProviderFields,
  type DirectoryKind, type DirectorySpec, type ProviderFormValues, type UserProvider, type UserProviderPreset, type UserProviderRequest,
} from '../api/userIdentity'
import { Button, Code, Field, Notice, checkboxClass, inputClass, selectClass, textareaClass } from './ui'

const PROVIDER_ID = /^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$/
const mono = inputClass + ' font-mono text-xs'
const fieldset = 'space-y-3 rounded-md border border-line p-3'
const legend = 'px-1 text-sm font-medium text-fg'

export function describeProviderError(error: unknown, action: string): string {
  const message = error instanceof Error ? error.message : 'Unexpected error'
  const code = (error as { code?: string } | null)?.code
  switch (code) {
    case 'REVISION_CONFLICT':
      return `${action}: this provider already exists or was changed by someone else. Reload the list and try again.`
    case 'SOURCE_ALREADY_CONFIGURED':
      return `${action}: another provider already trusts that issuer and audience. ${message}`
    default:
      return (error as { status?: number } | null)?.status === 403 ? `${action}: configuring providers requires the admin role.` : `${action}: ${message}`
  }
}

type ClaimMode = 'default' | 'none' | 'custom'

// Credential fields per directory kind. Every value is a reference to a tenant
// secret or identity profile, never the secret itself.
const CREDENTIAL_FIELDS: Record<DirectoryKind, { name: keyof DirectorySpec['credential']; label: string; help: string }[]> = {
  'entra-graph': [
    { name: 'client_id', label: 'App registration client ID', help: 'Application (client) ID. Not a secret.' },
    { name: 'client_secret_ref', label: 'Client secret reference', help: 'Name of the stored secret holding the client secret. Enter the reference, never the secret value.' },
  ],
  'google-cloud-identity': [
    { name: 'identity_ref', label: 'Identity profile reference', help: 'Name of a gcp-adc identity profile of this deployment.' },
  ],
  okta: [
    { name: 'api_token_ref', label: 'API token reference', help: 'Name of the stored secret holding an Okta API token. Use this OR the OAuth service app fields below.' },
    { name: 'client_id', label: 'OAuth service app client ID', help: 'For an OAuth service app instead of an API token.' },
    { name: 'private_key_ref', label: 'Private key reference', help: 'Name of the stored secret holding the service app private key.' },
    { name: 'key_id', label: 'Key ID (optional)', help: 'kid of the service app key.' },
  ],
}

/** Add (preset chosen here) or edit (preset fixed) a user identity provider. */
export default function UserProviderForm({ presets, existing, onDone, onCancel }: {
  presets: UserProviderPreset[]
  existing?: UserProvider
  onDone: (saved: UserProvider) => void
  onCancel: () => void
}) {
  const editing = !!existing
  const [presetId, setPresetId] = useState(existing?.preset ?? '')
  const [providerId, setProviderId] = useState(existing?.id ?? '')
  const [displayName, setDisplayName] = useState(existing?.display_name ?? '')
  const [disabled, setDisabled] = useState(existing?.disabled ?? false)
  const [inputs, setInputs] = useState<Record<string, string>>(existing?.inputs ?? {})
  const [claims, setClaims] = useState(Object.entries(existing?.extra_claims ?? {}).map(([k, v]) => `${k}=${v}`).join('\n'))
  // The response carries the effective client claim, so an existing provider
  // with none must send "none" or the preset default would silently return.
  const [claimMode, setClaimMode] = useState<ClaimMode>(existing ? (existing.client_claim ? 'custom' : 'none') : 'default')
  const [claimValue, setClaimValue] = useState(existing?.client_claim ?? '')
  const [clientIds, setClientIds] = useState((existing?.client_ids ?? []).join('\n'))
  const [dirOn, setDirOn] = useState(!!existing?.directory)
  const [dir, setDir] = useState<DirectorySpec | undefined>(existing?.directory)
  const [error, setError] = useState('')
  const [overlap, setOverlap] = useState<ReturnType<typeof overlapConflict>>()
  const [pending, setPending] = useState<UserProviderRequest | null>(null)
  const preset = presets.find(p => p.id === presetId)
  const carried = existing ? Object.keys(unknownProviderFields(existing)) : []
  const dirKinds = (preset?.directory_kinds ?? []) as DirectoryKind[]
  const groupsFromAuthority = inputs.groups_from === 'membership-authority'

  const choose = (id: string) => {
    setPresetId(id)
    const next: Record<string, string> = {}
    for (const f of presets.find(p => p.id === id)?.inputs ?? []) if (f.default) next[f.name] = f.default
    setInputs(next); setClaims(''); setError(''); setOverlap(undefined)
    setClaimMode('default'); setClaimValue(''); setClientIds(''); setDirOn(false); setDir(undefined)
  }

  const save = useMutation({
    mutationFn: (body: UserProviderRequest) => putUserProvider(providerId, body, existing?.revision),
    onSuccess: onDone,
    onError: (e) => {
      const o = overlapConflict(e)
      if (o && (o.code === 'IDENTITY_OVERLAPS_AGENT_BINDING' || o.code === 'OVERLAPS_STATIC_SOURCE')) { setOverlap(o); setError(''); return }
      setOverlap(undefined)
      setError(describeProviderError(e, editing ? 'Could not save provider' : 'Could not add provider'))
    },
  })

  const missing = preset?.inputs.filter(f => f.required && !(inputs[f.name] ?? '').trim()) ?? []
  const idValid = PROVIDER_ID.test(providerId) && providerId !== 'verify'
  const claimOk = claimMode !== 'custom' || claimValue.trim() !== ''
  const dirValue = (): DirectorySpec | undefined => {
    if (!dirOn || !dir) return undefined
    const credential = Object.fromEntries(Object.entries(dir.credential).filter(([, v]) => typeof v === 'string' && v.trim()).map(([k, v]) => [k, (v as string).trim()]))
    const out: DirectorySpec = { kind: dir.kind, mode: groupsFromAuthority ? 'always' : dir.mode ?? 'fallback', credential }
    if (dir.org_url?.trim()) out.org_url = dir.org_url.trim()
    if (dir.group_id) out.group_id = dir.group_id
    return out
  }
  const dirOk = !dirOn || (!!dir && !!dir.kind)

  const build = (acknowledge: boolean): UserProviderRequest | null => {
    if (!preset) return null
    const requiredClaims: Record<string, string> = {}
    for (const line of claims.split('\n').map(l => l.trim()).filter(Boolean)) {
      const [k, ...rest] = line.split('=')
      if (!k.trim() || rest.length === 0) { setError(`Required claim "${line}" must be written key=value.`); return null }
      requiredClaims[k.trim()] = rest.join('=')
    }
    const clean: Record<string, string> = {}
    for (const [k, v] of Object.entries(inputs)) if (v.trim()) clean[k] = v.trim()
    const form: ProviderFormValues = {
      inputs: clean, display_name: displayName.trim(), disabled, required_claims: requiredClaims,
      directory: dirValue(),
      client_claim: claimMode === 'none' ? 'none' : claimMode === 'custom' ? claimValue.trim() : undefined,
      client_ids: clientIds.split('\n').map(s => s.trim()).filter(Boolean),
      acknowledge_overlap: acknowledge,
    }
    return providerRequest(preset.id, form, existing)
  }

  const submit = (e: FormEvent) => {
    e.preventDefault()
    const body = build(false)
    if (!body) return
    setError(''); setOverlap(undefined); setPending(body)
    save.mutate(body)
  }

  const chooseKind = (kind: DirectoryKind) => setDir({ kind, mode: 'fallback', credential: {} })
  const setCred = (name: string, value: string) => setDir(d => d && ({ ...d, credential: { ...d.credential, [name]: value } }))

  return (
    <form onSubmit={submit} aria-label={editing ? `Edit provider ${existing!.id}` : 'Add provider'} className="space-y-4 rounded-md border border-line bg-canvas p-4">
      <Field label="Provider preset">
        {(c) => (
          <select {...c} value={presetId} disabled={editing} onChange={e => choose(e.target.value)} className={selectClass}>
            <option value="">Choose your identity provider…</option>
            {presets.map(p => <option key={p.id} value={p.id}>{p.display_name} ({p.vendor})</option>)}
          </select>
        )}
      </Field>
      {preset && (
        <>
          <div className="space-y-1 text-sm text-muted">
            <p>{preset.description}</p>
            <p>Issuer: <Code>{preset.issuer_shape}</Code> · Subject: <Code>{preset.subject_shape}</Code></p>
            {preset.tenant_pinning && <p>Organization pinned by claim: <Code>{preset.tenant_pinning}</Code></p>}
            <p>Group source: {preset.group_sources.join(' or ')}</p>
          </div>
          {preset.notes?.map(n => <Notice key={n} tone="warning">{n}</Notice>)}
          <Field label="Provider ID (required)" error={providerId && !idValid ? 'Use lower-case letters, digits and hyphens (a DNS label, at most 64 characters).' : undefined}>
            {(c) => <input {...c} value={providerId} required aria-required="true" readOnly={editing} onChange={e => setProviderId(e.target.value)} placeholder="corp-okta" className={mono} />}
          </Field>
          <Field label="Display name (optional)">
            {(c) => <input {...c} value={displayName} onChange={e => setDisplayName(e.target.value)} className={inputClass} />}
          </Field>
          {preset.inputs.map(f => (
            <Field key={f.name} label={f.required ? `${f.label} (required)` : f.label} hint={f.description || undefined}>
              {(c) => f.enum?.length ? (
                <select {...c} required={f.required} aria-required={f.required} value={inputs[f.name] ?? ''} onChange={e => setInputs({ ...inputs, [f.name]: e.target.value })} className={selectClass}>
                  <option value="">{f.required ? 'Select…' : 'Not set'}</option>
                  {f.enum.map(v => <option key={v} value={v}>{v}</option>)}
                </select>
              ) : (
                <input {...c} required={f.required} aria-required={f.required} value={inputs[f.name] ?? ''} placeholder={f.example} onChange={e => setInputs({ ...inputs, [f.name]: e.target.value })} className={mono} />
              )}
            </Field>
          ))}
          {preset.allows_required_claims && (
            <Field label="Extra required claims (optional, one key=value per line)">
              {(c) => <textarea {...c} rows={2} value={claims} onChange={e => setClaims(e.target.value)} className={textareaClass} />}
            </Field>
          )}

          <fieldset className={fieldset}>
            <legend className={legend}>Client application</legend>
            <p className="text-sm text-muted">A client claim attributes requests to the application the token was issued to (for example an IDE). {preset.client_claim_default && <>Preset default: {preset.client_claim_default}</>}</p>
            <Field label="Client claim">
              {(c) => (
                <select {...c} value={claimMode} onChange={e => setClaimMode(e.target.value as ClaimMode)} className={selectClass}>
                  <option value="default">Use the preset default</option>
                  <option value="none">None (do not attribute to a client)</option>
                  <option value="custom">Custom claim name</option>
                </select>
              )}
            </Field>
            {claimMode === 'custom' && (
              <Field label="Claim name">
                {(c) => <input {...c} value={claimValue} onChange={e => setClaimValue(e.target.value)} placeholder="azp" className={mono} />}
              </Field>
            )}
            <Field label="Allowed client IDs (optional, one per line)" hint="When set, only tokens issued to these applications are accepted; a token with no client claim is rejected.">
              {(c) => <textarea {...c} rows={2} value={clientIds} onChange={e => setClientIds(e.target.value)} className={textareaClass} />}
            </Field>
          </fieldset>

          {dirKinds.length > 0 && (
            <fieldset className={fieldset}>
              <legend className={legend}>Directory groups</legend>
              <label className="flex items-center gap-2 text-sm">
                <input type="checkbox" className={checkboxClass} checked={dirOn} onChange={e => { setDirOn(e.target.checked); if (e.target.checked && !dir) chooseKind(dirKinds[0]) }} /> Resolve groups from the identity provider&apos;s directory
              </label>
              {dirOn && dir && (
                <div className="space-y-3">
                  <Field label="Directory kind">
                    {(c) => (
                      <select {...c} value={dir.kind} onChange={e => chooseKind(e.target.value as DirectoryKind)} className={selectClass}>
                        {dirKinds.map(k => <option key={k} value={k}>{k}</option>)}
                      </select>
                    )}
                  </Field>
                  <Field label="Mode" hint={groupsFromAuthority ? 'Groups come from the membership authority, so the directory is always consulted.' : undefined}>
                    {(c) => (
                      <select {...c} value={groupsFromAuthority ? 'always' : dir.mode ?? 'fallback'} disabled={groupsFromAuthority} onChange={e => setDir({ ...dir, mode: e.target.value as 'fallback' | 'always' })} className={selectClass}>
                        <option value="fallback">Fallback: use the token&apos;s groups, ask the directory when they are missing</option>
                        <option value="always">Always: the directory is the group authority</option>
                      </select>
                    )}
                  </Field>
                  {dir.kind === 'okta' && (
                    <>
                      <Field label="Okta org URL">
                        {(c) => <input {...c} value={dir.org_url ?? ''} onChange={e => setDir({ ...dir, org_url: e.target.value })} placeholder="https://acme.okta.com" className={mono} />}
                      </Field>
                      <Field label="Group identifier" hint="In fallback mode you must choose one.">
                        {(c) => (
                          <select {...c} value={dir.group_id ?? ''} onChange={e => setDir({ ...dir, group_id: (e.target.value || undefined) as 'id' | 'name' | undefined })} className={selectClass}>
                            <option value="">Default (immutable group ID)</option>
                            <option value="id">id: immutable group ID</option>
                            <option value="name">name: group name (matches Okta&apos;s default groups claim)</option>
                          </select>
                        )}
                      </Field>
                    </>
                  )}
                  <p className="text-sm text-muted">Credentials are references to stored secrets or identity profiles. Never type a secret value here.</p>
                  {CREDENTIAL_FIELDS[dir.kind].map(f => (
                    <Field key={f.name} label={f.label} hint={f.help}>
                      {(c) => <input {...c} value={dir.credential[f.name] ?? ''} onChange={e => setCred(f.name, e.target.value)} autoComplete="off" className={mono} />}
                    </Field>
                  ))}
                </div>
              )}
            </fieldset>
          )}

          <label className="flex items-center gap-2 text-sm"><input type="checkbox" className={checkboxClass} checked={disabled} onChange={e => setDisabled(e.target.checked)} /> Disabled (keep configured but do not trust)</label>
          {carried.length > 0 && (
            <p role="note" className="text-sm text-muted">This provider has additional settings this console does not edit ({carried.join(', ')}). They are kept unchanged when you save.</p>
          )}
          {error && <Notice tone="denied" role="alert">{error}</Notice>}
          {overlap && (
            <Notice tone="warning" role="alert" className="space-y-2">
              <p>{overlap.message}</p>
              {overlap.conflict.id && <p>Conflicting {overlap.conflict.kind ?? 'resource'}: <Code>{overlap.conflict.id}</Code>{overlap.conflict.issuer && <> (issuer <Code>{overlap.conflict.issuer}</Code>)</>}</p>}
              {overlap.shadowedBy && (
                <p>Static source: issuer <Code>{overlap.shadowedBy.issuer}</Code>{overlap.shadowedBy.audience && <>, audience <Code>{overlap.shadowedBy.audience}</Code></>} (pool <Code>{overlap.shadowedBy.pool_id}</Code>).</p>
              )}
              <p>
                {overlap.code === 'OVERLAPS_STATIC_SOURCE'
                  ? 'Static identity sources take precedence over provider rules on live tokens. You can save anyway to keep this provider configured.'
                  : 'Live authentication rejects tokens claimed by both an agent identity binding and a user identity provider. You can save anyway, knowing those tokens will be rejected.'}
              </p>
              <Button disabled={save.isPending || !pending}
                onClick={() => { const body = build(true); if (body) { setOverlap(undefined); save.mutate(body) } }}>Save anyway (acknowledge overlap)</Button>
            </Notice>
          )}
          <div className="flex gap-2">
            <Button type="submit" variant="primary" disabled={!idValid || missing.length > 0 || !claimOk || !dirOk || save.isPending}>{save.isPending ? 'Saving…' : editing ? 'Save changes' : 'Save provider'}</Button>
            <Button onClick={onCancel}>Cancel</Button>
          </div>
          {missing.length > 0 && <p className="text-sm text-muted">Still required: {missing.map(f => f.label).join(', ')}</p>}
        </>
      )}
    </form>
  )
}
