import { Fragment, useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  completeOAuthCallback,
  deleteOAuthProfile,
  getOAuthProfile,
  getOAuthSessionStatus,
  listOAuthProfiles,
  putOAuthProfile,
  revokeOAuthSession,
  startOAuthAuthorization,
  type OAuthAuthorizationStart,
  type OAuthProfile,
  type OAuthProfileRecord,
} from '../api/oauthProfiles'
import { describeApiError, isRevisionConflict, isRevisionRequired } from '../api/errors'
import { UNKNOWN } from '../api/usage'
import { formatTime } from '../lib/format'
import { RevisionConflictNotice } from './RevisionConflictNotice'
import { useToast } from './Toast'
import {
  Badge,
  Button,
  Code,
  ConfirmAction,
  DescriptionList,
  EmptyState,
  Field,
  Loading,
  Notice,
  Panel,
  ReloadButton,
  Section,
  StatusBadge,
  Table,
  Td,
  Th,
  checkboxClass,
  inputClass,
  selectClass,
  textareaClass,
} from './ui'

const PROFILE_ID = /^[a-z0-9](?:[a-z0-9._-]{0,126}[a-z0-9])?$/
const mono = `${inputClass} font-mono text-xs`

interface FormState {
  id: string
  display_name: string
  preset: string
  issuer: string
  authorization_endpoint: string
  token_endpoint: string
  revocation_endpoint: string
  client_id: string
  client_secret_ref: string
  scopesText: string
  redirectURIsText: string
  pkce_required: boolean
  hosted_domain: string
  access_type_offline: boolean
}

function initialForm(existing?: OAuthProfileRecord): FormState {
  const s = existing?.spec
  return {
    id: s?.id ?? '',
    display_name: s?.display_name ?? '',
    preset: s?.preset ?? '',
    issuer: s?.issuer ?? '',
    authorization_endpoint: s?.authorization_endpoint ?? '',
    token_endpoint: s?.token_endpoint ?? '',
    revocation_endpoint: s?.revocation_endpoint ?? '',
    client_id: s?.client_id ?? '',
    client_secret_ref: s?.client_secret_ref ?? '',
    scopesText: (s?.scopes ?? []).join('\n'),
    redirectURIsText: (s?.redirect_uris ?? []).join('\n'),
    pkce_required: s?.pkce_required ?? true,
    hosted_domain: s?.hosted_domain ?? '',
    access_type_offline: s?.access_type_offline ?? false,
  }
}

export default function OAuthProfilesPanel() {
  const queryClient = useQueryClient()
  const toast = useToast()
  const profiles = useQuery({ queryKey: ['oauth-profiles'], queryFn: listOAuthProfiles })
  const [editing, setEditing] = useState<OAuthProfileRecord | 'new' | null>(null)
  const [form, setForm] = useState<FormState>(() => initialForm())
  const [formKey, setFormKey] = useState(0)
  const [confirming, setConfirming] = useState<string | null>(null)
  const [conflictError, setConflictError] = useState<unknown>(null)
  const [saveError, setSaveError] = useState<string | null>(null)
  const [activeSessionProfile, setActiveSessionProfile] = useState<string | null>(null)
  const [redirectOverride, setRedirectOverride] = useState('')
  const [startedAuth, setStartedAuth] = useState<OAuthAuthorizationStart | null>(null)
  const [callbackCode, setCallbackCode] = useState('')
  const [callbackState, setCallbackState] = useState('')

  const refresh = () => queryClient.invalidateQueries({ queryKey: ['oauth-profiles'] })

  const openNew = () => {
    setConflictError(null)
    setSaveError(null)
    setEditing('new')
    setForm(initialForm())
    setFormKey((k) => k + 1)
  }

  const openEdit = (rec: OAuthProfileRecord) => {
    setConflictError(null)
    setSaveError(null)
    setEditing(rec)
    setForm(initialForm(rec))
    setFormKey((k) => k + 1)
  }

  const save = useMutation({
    mutationFn: async () => {
      const id = form.id.trim()
      if (!PROFILE_ID.test(id)) throw new Error('Profile ID must use lowercase letters, digits, dots, underscores, or hyphens.')
      const scopes = form.scopesText.split(/[\n,]/).map((s) => s.trim()).filter(Boolean)
      const redirectURIs = form.redirectURIsText.split(/\n/).map((s) => s.trim()).filter(Boolean)
      const isGoogle = form.preset === 'google-workspace'
      const spec: OAuthProfile = {
        id,
        ...(form.display_name.trim() ? { display_name: form.display_name.trim() } : {}),
        ...(form.preset ? { preset: form.preset } : {}),
        issuer: form.issuer.trim() || (isGoogle ? 'https://accounts.google.com' : ''),
        authorization_endpoint: form.authorization_endpoint.trim() || (isGoogle ? 'https://accounts.google.com/o/oauth2/v2/auth' : ''),
        token_endpoint: form.token_endpoint.trim() || (isGoogle ? 'https://oauth2.googleapis.com/token' : ''),
        ...(form.revocation_endpoint.trim() ? { revocation_endpoint: form.revocation_endpoint.trim() } : {}),
        client_id: form.client_id.trim(),
        ...(form.client_secret_ref.trim() ? { client_secret_ref: form.client_secret_ref.trim() } : {}),
        ...(scopes.length ? { scopes } : {}),
        redirect_uris: redirectURIs,
        pkce_required: form.pkce_required,
        ...(form.hosted_domain.trim() ? { hosted_domain: form.hosted_domain.trim() } : {}),
        ...(form.access_type_offline ? { access_type_offline: true } : {}),
      }
      const revision = editing && editing !== 'new' ? editing.revision : 0
      return putOAuthProfile(id, spec, revision)
    },
    onSuccess: (saved) => {
      toast.success(`Saved OAuth profile ${saved.id}.`)
      setConflictError(null)
      setSaveError(null)
      setEditing(null)
      void refresh()
    },
    onError: (err) => {
      if (isRevisionConflict(err) || isRevisionRequired(err)) {
        setConflictError(err)
        setSaveError(null)
      } else {
        setConflictError(null)
        setSaveError(describeApiError(err).summary)
      }
    },
  })

  const reloadEditing = async () => {
    if (!editing || editing === 'new') return
    try {
      const latest = await getOAuthProfile(editing.id)
      setConflictError(null)
      setSaveError(null)
      save.reset()
      setEditing(latest)
      setForm(initialForm(latest))
      setFormKey((k) => k + 1)
    } catch (err) {
      setSaveError(describeApiError(err).summary)
    }
  }

  const remove = useMutation({
    mutationFn: (rec: OAuthProfileRecord) => deleteOAuthProfile(rec.id, rec.revision),
    onSuccess: (_data, rec) => {
      toast.success(`Deleted OAuth profile ${rec.id}.`)
      setConfirming(null)
      setConflictError(null)
      if (editing && editing !== 'new' && editing.id === rec.id) setEditing(null)
      if (activeSessionProfile === rec.id) setActiveSessionProfile(null)
      void refresh()
    },
    onError: (err) => {
      if (isRevisionConflict(err) || isRevisionRequired(err)) {
        setConflictError(err)
      }
      void refresh()
    },
  })

  const sessionStatus = useQuery({
    queryKey: ['oauth-session-status', activeSessionProfile],
    queryFn: () => getOAuthSessionStatus(activeSessionProfile!),
    enabled: !!activeSessionProfile,
    retry: false,
  })

  const authorize = useMutation({
    mutationFn: () => startOAuthAuthorization(activeSessionProfile!, redirectOverride),
    onSuccess: (res) => {
      setStartedAuth(res)
      setCallbackState(res.state)
    },
  })

  const complete = useMutation({
    mutationFn: () => completeOAuthCallback(activeSessionProfile!, callbackCode.trim(), callbackState.trim()),
    onSuccess: () => {
      toast.success(`Connected OAuth session for ${activeSessionProfile}.`)
      setCallbackCode('')
      void sessionStatus.refetch()
    },
  })

  const revoke = useMutation({
    mutationFn: () => revokeOAuthSession(activeSessionProfile!),
    onSuccess: () => {
      toast.success(`Revoked OAuth session for ${activeSessionProfile}.`)
      setStartedAuth(null)
    },
    // The session can have ended although the provider did not revoke the grant.
    onSettled: () => void sessionStatus.refetch(),
  })

  const applyPreset = (preset: string) => {
    if (preset === 'google-workspace') {
      setForm((prev) => ({
        ...prev,
        preset,
        issuer: prev.issuer || 'https://accounts.google.com',
        authorization_endpoint: prev.authorization_endpoint || 'https://accounts.google.com/o/oauth2/v2/auth',
        token_endpoint: prev.token_endpoint || 'https://oauth2.googleapis.com/token',
      }))
    } else {
      setForm((prev) => ({ ...prev, preset }))
    }
  }

  return (
    <div className="space-y-6">
      <Section
        title="OAuth profiles"
        description="Delegated OAuth 2.0 client profiles used for per-user tool and client authorization. Client secrets are stored as tenant secret references only."
        actions={
          <>
            <ReloadButton onClick={() => void profiles.refetch()} fetching={profiles.isFetching} label="Reload OAuth profiles" />
            <Button variant={editing ? 'secondary' : 'primary'} onClick={() => (editing ? setEditing(null) : openNew())}>
              {editing ? 'Cancel' : 'Add OAuth profile'}
            </Button>
          </>
        }
      >
        {conflictError != null && (
          <RevisionConflictNotice
            error={conflictError}
            onReload={() => {
              if (editing && editing !== 'new') {
                void reloadEditing()
              } else {
                setConflictError(null)
                void refresh()
              }
            }}
            resource={editing && editing !== 'new' ? `OAuth profile ${editing.id}` : 'OAuth profile'}
          />
        )}

        {editing && (
          <Panel key={formKey} className="space-y-4">
            <form
              aria-label={editing === 'new' ? 'Add OAuth profile' : `Edit OAuth profile ${editing.id}`}
              className="space-y-4"
              onSubmit={(e: FormEvent) => {
                e.preventDefault()
                save.mutate()
              }}
            >
              <div className="grid gap-4 sm:grid-cols-2">
                <Field label="Profile ID" hint="Lowercase letters, digits, dots, underscores, or hyphens.">
                  {(c) => (
                    <input
                      {...c}
                      className={mono}
                      required
                      readOnly={editing !== 'new'}
                      value={form.id}
                      onChange={(e) => setForm({ ...form, id: e.target.value })}
                      placeholder="google-ws"
                    />
                  )}
                </Field>
                <Field label="Display name">
                  {(c) => (
                    <input
                      {...c}
                      className={inputClass}
                      value={form.display_name}
                      onChange={(e) => setForm({ ...form, display_name: e.target.value })}
                      placeholder="Google Workspace Tools"
                    />
                  )}
                </Field>
                <Field label="Preset">
                  {(c) => (
                    <select {...c} className={selectClass} value={form.preset} onChange={(e) => applyPreset(e.target.value)}>
                      <option value="">Custom OAuth / OIDC</option>
                      <option value="google-workspace">Google Workspace</option>
                      <option value="oidc">Generic OIDC</option>
                    </select>
                  )}
                </Field>
                <Field label="Client ID">
                  {(c) => (
                    <input
                      {...c}
                      className={mono}
                      required
                      value={form.client_id}
                      onChange={(e) => setForm({ ...form, client_id: e.target.value })}
                    />
                  )}
                </Field>
                <Field label="Issuer URL">
                  {(c) => (
                    <input
                      {...c}
                      className={mono}
                      required
                      value={form.issuer}
                      onChange={(e) => setForm({ ...form, issuer: e.target.value })}
                      placeholder="https://accounts.google.com"
                    />
                  )}
                </Field>
                <Field label="Client secret reference (optional)" hint="Tenant secret reference name only, never a raw secret.">
                  {(c) => (
                    <input
                      {...c}
                      className={mono}
                      value={form.client_secret_ref}
                      onChange={(e) => setForm({ ...form, client_secret_ref: e.target.value })}
                      placeholder="oauth-client-secret-ref"
                    />
                  )}
                </Field>
                <Field label="Authorization endpoint">
                  {(c) => (
                    <input
                      {...c}
                      className={mono}
                      required
                      value={form.authorization_endpoint}
                      onChange={(e) => setForm({ ...form, authorization_endpoint: e.target.value })}
                      placeholder="https://accounts.google.com/o/oauth2/v2/auth"
                    />
                  )}
                </Field>
                <Field label="Token endpoint">
                  {(c) => (
                    <input
                      {...c}
                      className={mono}
                      required
                      value={form.token_endpoint}
                      onChange={(e) => setForm({ ...form, token_endpoint: e.target.value })}
                      placeholder="https://oauth2.googleapis.com/token"
                    />
                  )}
                </Field>
                <Field label="Revocation endpoint (optional)">
                  {(c) => (
                    <input
                      {...c}
                      className={mono}
                      value={form.revocation_endpoint}
                      onChange={(e) => setForm({ ...form, revocation_endpoint: e.target.value })}
                    />
                  )}
                </Field>
                <Field label="Hosted domain (optional)">
                  {(c) => (
                    <input
                      {...c}
                      className={mono}
                      value={form.hosted_domain}
                      onChange={(e) => setForm({ ...form, hosted_domain: e.target.value })}
                      placeholder="example.com"
                    />
                  )}
                </Field>
              </div>

              <div className="grid gap-4 sm:grid-cols-2">
                <Field label="Redirect URIs (one per line)" hint="HTTPS or loopback HTTP callbacks for native PKCE.">
                  {(c) => (
                    <textarea
                      {...c}
                      className={textareaClass}
                      rows={3}
                      required
                      value={form.redirectURIsText}
                      onChange={(e) => setForm({ ...form, redirectURIsText: e.target.value })}
                      placeholder="https://console.example.com/oauth/callback"
                    />
                  )}
                </Field>
                <Field label="Scopes (one per line or comma-separated)">
                  {(c) => (
                    <textarea
                      {...c}
                      className={textareaClass}
                      rows={3}
                      value={form.scopesText}
                      onChange={(e) => setForm({ ...form, scopesText: e.target.value })}
                      placeholder="openid&#10;email"
                    />
                  )}
                </Field>
              </div>

              <div className="flex flex-wrap gap-6">
                <label className="flex items-center gap-2 text-sm text-fg">
                  <input
                    type="checkbox"
                    className={checkboxClass}
                    checked={form.pkce_required}
                    onChange={(e) => setForm({ ...form, pkce_required: e.target.checked })}
                  />
                  Require PKCE S256
                </label>
                <label className="flex items-center gap-2 text-sm text-fg">
                  <input
                    type="checkbox"
                    className={checkboxClass}
                    checked={form.access_type_offline}
                    onChange={(e) => setForm({ ...form, access_type_offline: e.target.checked })}
                  />
                  Request offline refresh token
                </label>
              </div>

              {saveError && <Notice tone="denied" role="alert">{saveError}</Notice>}

              <div className="flex gap-2">
                <Button type="submit" variant="primary" disabled={save.isPending || !!conflictError}>
                  {save.isPending ? 'Saving…' : editing === 'new' ? 'Create profile' : 'Save changes'}
                </Button>
                <Button onClick={() => setEditing(null)}>Cancel</Button>
              </div>
            </form>
          </Panel>
        )}

        {profiles.isPending && <Loading label="Loading OAuth profiles…" />}
        {profiles.isError && (
          <Notice tone="denied" role="alert">
            Could not load OAuth profiles: {describeApiError(profiles.error).summary}
          </Notice>
        )}
        {profiles.data && profiles.data.length === 0 && (
          <EmptyState>No OAuth profiles yet. Add one to configure delegated OAuth authorization flows.</EmptyState>
        )}
        {profiles.data && profiles.data.length > 0 && (
          <Table caption="OAuth profiles">
            <thead>
              <tr>
                <Th>Profile</Th>
                <Th>Issuer</Th>
                <Th>Client ID</Th>
                <Th>PKCE</Th>
                <Th align="right">Revision</Th>
                <Th><span className="sr-only">Actions</span></Th>
              </tr>
            </thead>
            <tbody>
              {profiles.data.map((rec) => (
                <Fragment key={rec.id}>
                  <tr>
                    <Td>
                      <div className="font-medium text-fg">{rec.spec.display_name || rec.id}</div>
                      {rec.spec.display_name && <div><Code nowrap>{rec.id}</Code></div>}
                      {rec.spec.preset && <div className="mt-1"><Badge>{rec.spec.preset}</Badge></div>}
                    </Td>
                    <Td mono wrap>{rec.spec.issuer}</Td>
                    <Td mono wrap>{rec.spec.client_id}</Td>
                    <Td><StatusBadge status={rec.spec.pkce_required ? 'required' : 'optional'} tone={rec.spec.pkce_required ? 'ok' : 'warning'} /></Td>
                    <Td numeric>{rec.revision}</Td>
                    <Td>
                      <div className="flex flex-wrap items-center gap-2">
                        <Button size="sm" aria-label={`Edit OAuth profile ${rec.id}`} onClick={() => openEdit(rec)}>Edit</Button>
                        <Button
                          size="sm"
                          aria-label={`Manage session for ${rec.id}`}
                          onClick={() => {
                            setActiveSessionProfile(activeSessionProfile === rec.id ? null : rec.id)
                            setStartedAuth(null)
                          }}
                        >
                          {activeSessionProfile === rec.id ? 'Close session' : 'Session'}
                        </Button>
                        <Button
                          size="sm"
                          variant="danger"
                          aria-label={`Delete OAuth profile ${rec.id}`}
                          onClick={() => {
                            remove.reset()
                            setConfirming(rec.id)
                          }}
                        >
                          Delete
                        </Button>
                      </div>
                    </Td>
                  </tr>
                  {confirming === rec.id && (
                    <ConfirmAction
                      colSpan={6}
                      message={`Delete OAuth profile ${rec.id}? Active delegated sessions using it will stop refreshing.`}
                      confirmLabel="Confirm delete"
                      pendingLabel="Deleting…"
                      pending={remove.isPending}
                      error={remove.error && !isRevisionConflict(remove.error) ? describeApiError(remove.error).summary : undefined}
                      onConfirm={() => remove.mutate(rec)}
                      onCancel={() => {
                        remove.reset()
                        setConfirming(null)
                      }}
                    />
                  )}
                </Fragment>
              ))}
            </tbody>
          </Table>
        )}
      </Section>

      {activeSessionProfile && (
        <Section
          level={3}
          title={`Delegated OAuth session: ${activeSessionProfile}`}
          actions={<Button size="sm" variant="ghost" onClick={() => setActiveSessionProfile(null)}>Close</Button>}
        >
          <Panel className="space-y-4">
            {sessionStatus.isLoading && <Loading label="Checking OAuth session status…" />}
            {sessionStatus.isError && (
              <Notice tone="denied" role="alert">
                Could not check session status: {describeApiError(sessionStatus.error).summary}
              </Notice>
            )}
            {sessionStatus.data && (
              <DescriptionList
                items={[
                  {
                    term: 'Connection state',
                    detail: <StatusBadge status={sessionStatus.data.connected ? 'connected' : 'not connected'} tone={sessionStatus.data.connected ? 'ok' : 'unknown'} />,
                  },
                  ...(sessionStatus.data.reason
                    ? [{ term: 'Reason', detail: <span className="font-mono text-xs">{sessionStatus.data.reason}</span> }]
                    : []),
                  {
                    term: 'Scopes',
                    detail: sessionStatus.data.scopes?.length ? sessionStatus.data.scopes.join(', ') : UNKNOWN,
                  },
                  {
                    term: 'Expires at',
                    detail: sessionStatus.data.expires_at ? formatTime(sessionStatus.data.expires_at) : UNKNOWN,
                  },
                  {
                    term: 'Refresh token',
                    detail: sessionStatus.data.has_refresh_token ? 'available' : 'none',
                  },
                ]}
              />
            )}

            <div className="grid gap-3 border-t border-line pt-3 sm:grid-cols-2">
              <Field label="Redirect URI override (optional)">
                {(c) => (
                  <input
                    {...c}
                    className={mono}
                    value={redirectOverride}
                    onChange={(e) => setRedirectOverride(e.target.value)}
                    placeholder="Defaults to profile's first redirect URI"
                  />
                )}
              </Field>
              <div className="flex items-end gap-2">
                <Button size="sm" variant="primary" disabled={authorize.isPending} onClick={() => authorize.mutate()}>
                  {authorize.isPending ? 'Starting…' : 'Start authorization'}
                </Button>
                <Button size="sm" variant="danger" disabled={revoke.isPending} onClick={() => revoke.mutate()}>
                  {revoke.isPending ? 'Revoking…' : 'Revoke session'}
                </Button>
              </div>
            </div>

            {authorize.isError && (
              <Notice tone="denied" role="alert">{describeApiError(authorize.error).summary}</Notice>
            )}
            {revoke.isError && (
              <Notice tone="denied" role="alert">{describeApiError(revoke.error).summary}</Notice>
            )}
            {startedAuth && (
              <Notice tone="ok" role="status" className="space-y-2">
                <p>Open the authorization URL below, complete consent, and paste the returned authorization code and state:</p>
                <div><Code copyText={startedAuth.authorization_url} copyLabel="authorization URL">{startedAuth.authorization_url}</Code></div>
                <p className="text-xs">Redirect URI: <Code>{startedAuth.redirect_uri}</Code> · Expires: {formatTime(startedAuth.expires_at)}</p>
              </Notice>
            )}

            <div className="grid gap-3 border-t border-line pt-3 sm:grid-cols-3">
              <Field label="Authorization code">
                {(c) => (
                  <input
                    {...c}
                    className={mono}
                    value={callbackCode}
                    onChange={(e) => setCallbackCode(e.target.value)}
                    placeholder="Paste code"
                  />
                )}
              </Field>
              <Field label="State">
                {(c) => (
                  <input
                    {...c}
                    className={mono}
                    value={callbackState}
                    onChange={(e) => setCallbackState(e.target.value)}
                    placeholder="Paste state"
                  />
                )}
              </Field>
              <div className="flex items-end">
                <Button
                  size="sm"
                  disabled={!callbackCode.trim() || !callbackState.trim() || complete.isPending}
                  onClick={() => complete.mutate()}
                >
                  {complete.isPending ? 'Completing…' : 'Complete authorization'}
                </Button>
              </div>
            </div>
            {complete.isError && (
              <Notice tone="denied" role="alert">{describeApiError(complete.error).summary}</Notice>
            )}
          </Panel>
        </Section>
      )}
    </div>
  )
}
