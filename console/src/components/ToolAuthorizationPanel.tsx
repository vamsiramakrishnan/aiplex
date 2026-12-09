import { useState, type FormEvent } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { describeApiError } from '../api/errors'
import {
  completeToolAuthorization,
  fetchToolAuthorizationState,
  revokeToolAuthorization,
  startToolAuthorization,
  type ToolAuthorizationChallenge,
} from '../api/toolAuth'
import {
  Button,
  Code,
  ConfirmAction,
  DescriptionList,
  Field,
  LoadError,
  Loading,
  Notice,
  Panel,
  ReloadButton,
  Section,
  StatusBadge,
  inputClass,
} from './ui'

export default function ToolAuthorizationPanel({
  connectionId,
  onClose,
}: {
  connectionId: string
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const authQuery = useQuery({
    queryKey: ['tool-authorization', connectionId],
    queryFn: () => fetchToolAuthorizationState(connectionId),
  })

  const [redirectUri, setRedirectUri] = useState('')
  const [challenge, setChallenge] = useState<ToolAuthorizationChallenge | null>(null)
  const [flowId, setFlowId] = useState('')
  const [stateParam, setStateParam] = useState('')
  const [code, setCode] = useState('')
  const [iss, setIss] = useState('')
  const [busy, setBusy] = useState(false)
  const [confirmRevoke, setConfirmRevoke] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [notice, setNotice] = useState<string | null>(null)

  async function refreshSession() {
    await queryClient.invalidateQueries({ queryKey: ['tool-authorization', connectionId] })
  }

  async function handleStart(e: FormEvent) {
    e.preventDefault()
    setError(null)
    setNotice(null)
    setBusy(true)
    try {
      const next = await startToolAuthorization(connectionId, redirectUri.trim() || undefined)
      setChallenge(next)
      setFlowId(next.flow_id)
      if (next.state) setStateParam(next.state)
      setNotice('Authorization challenge created. Open the authorization URL, then submit the callback code and state below.')
    } catch (err) {
      setError(describeApiError(err).summary)
    } finally {
      setBusy(false)
    }
  }

  async function handleComplete(e: FormEvent) {
    e.preventDefault()
    setError(null)
    setNotice(null)
    if (!flowId.trim() || !stateParam.trim() || !code.trim()) {
      setError('Flow ID, state, and authorization code are required to complete authorization.')
      return
    }
    setBusy(true)
    try {
      await completeToolAuthorization(connectionId, {
        flow_id: flowId.trim(),
        state: stateParam.trim(),
        code: code.trim(),
        ...(iss.trim() ? { iss: iss.trim() } : {}),
      })
      setChallenge(null)
      setCode('')
      setStateParam('')
      setIss('')
      setNotice('Delegated OAuth session saved.')
      await refreshSession()
    } catch (err) {
      setError(describeApiError(err).summary)
    } finally {
      setBusy(false)
    }
  }

  async function handleRevoke() {
    setError(null)
    setNotice(null)
    setBusy(true)
    try {
      await revokeToolAuthorization(connectionId)
      setConfirmRevoke(false)
      setChallenge(null)
      setNotice('Delegated OAuth session revoked.')
      await refreshSession()
    } catch (err) {
      setError(describeApiError(err).summary)
    } finally {
      setBusy(false)
    }
  }

  const stateData = authQuery.data
  return (
    <Panel className="space-y-4">
      <Section
        level={3}
        title={`Tool OAuth authorization for ${connectionId}`}
        description="Manage the caller's delegated OAuth session bound to this tool connection."
        actions={
          <div className="flex items-center gap-2">
            <ReloadButton onClick={() => void authQuery.refetch()} fetching={authQuery.isFetching} />
            <Button size="sm" onClick={onClose}>Close</Button>
          </div>
        }
      >
        {authQuery.isLoading && <Loading label="Checking OAuth session status" />}
        {authQuery.error && <LoadError what="the OAuth authorization status" error={authQuery.error} onRetry={() => void authQuery.refetch()} />}
        {error && <Notice tone="denied" role="alert">{error}</Notice>}
        {notice && <Notice tone="ok" role="status">{notice}</Notice>}

        {stateData?.state === 'unavailable' && (
          <Notice tone="warning" role="note">
            {stateData.message} Set <Code>execution.credential_mode</Code> to <Code>delegated-oauth</Code> on this connection to use delegated OAuth sessions.
          </Notice>
        )}

        {stateData?.state === 'authorized' && (
          <div className="space-y-3">
            <div className="flex flex-wrap items-center gap-2">
              <StatusBadge tone="ok" status={stateData.session.status || 'authorized'} />
              <span className="text-xs text-muted">Grant <Code>{stateData.session.grant_id}</Code></span>
            </div>
            <DescriptionList
              items={[
                { term: 'Connection revision', detail: String(stateData.session.binding.connection_revision) },
                { term: 'Issuer', detail: <Code>{stateData.session.binding.issuer}</Code> },
                { term: 'Resource', detail: <Code>{stateData.session.binding.resource}</Code> },
                { term: 'Profile ID', detail: <Code>{stateData.session.binding.profile_id}</Code> },
                { term: 'Scopes', detail: stateData.session.scopes?.length ? stateData.session.scopes.join(', ') : 'Not reported' },
                { term: 'Expires at', detail: stateData.session.expires_at },
                { term: 'Access expires at', detail: stateData.session.access_expires_at },
              ]}
            />
            {!confirmRevoke ? (
              <Button variant="danger" onClick={() => setConfirmRevoke(true)} disabled={busy}>
                Revoke OAuth session
              </Button>
            ) : (
              <ConfirmAction
                message={`Revoke your delegated OAuth session for ${connectionId}? Subsequent tool calls will require re-authorization.`}
                confirmLabel="Confirm revoke"
                pendingLabel="Revoking…"
                pending={busy}
                onCancel={() => setConfirmRevoke(false)}
                onConfirm={() => void handleRevoke()}
              />
            )}
          </div>
        )}

        {stateData && stateData.state !== 'unavailable' && (
          <div className="space-y-4">
            {stateData.state === 'none' && (
              <div className="flex flex-wrap items-center gap-2">
                <StatusBadge tone="unknown" status="No active OAuth session" />
                {stateData.message && <span className="text-sm text-muted">{stateData.message}</span>}
              </div>
            )}

            <form onSubmit={handleStart} className="space-y-3" aria-label={`Start OAuth authorization for ${connectionId}`}>
              <Field
                label="Redirect URI (optional)"
                hint="Defaults to the registered OAuth client callback URL when left blank."
              >
                {(c) => (
                  <input
                    {...c}
                    className={inputClass}
                    value={redirectUri}
                    onChange={(e) => setRedirectUri(e.target.value)}
                    placeholder="https://console.example.com/oauth/callback"
                    autoComplete="off"
                    spellCheck={false}
                  />
                )}
              </Field>
              <Button type="submit" variant="primary" disabled={busy}>
                {busy ? 'Starting…' : stateData.state === 'authorized' ? 'Re-authorize OAuth session' : 'Start OAuth authorization'}
              </Button>
            </form>

            {challenge && (
              <div className="space-y-3 border-t border-line pt-3">
                <DescriptionList
                  items={[
                    { term: 'Flow ID', detail: <Code>{challenge.flow_id}</Code> },
                    {
                      term: 'Authorization URL',
                      detail: <Code copyText={challenge.authorization_url}>{challenge.authorization_url}</Code>,
                    },
                    { term: 'Expires at', detail: challenge.expires_at },
                  ]}
                />
                <form onSubmit={handleComplete} className="space-y-3" aria-label={`Complete OAuth authorization for ${connectionId}`}>
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <Field label="Flow ID">
                      {(c) => (
                        <input
                          {...c}
                          className={inputClass}
                          value={flowId}
                          onChange={(e) => setFlowId(e.target.value)}
                          autoComplete="off"
                          spellCheck={false}
                        />
                      )}
                    </Field>
                    <Field label="Callback state">
                      {(c) => (
                        <input
                          {...c}
                          className={inputClass}
                          value={stateParam}
                          onChange={(e) => setStateParam(e.target.value)}
                          autoComplete="off"
                          spellCheck={false}
                        />
                      )}
                    </Field>
                  </div>
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <Field label="Authorization code">
                      {(c) => (
                        <input
                          {...c}
                          className={inputClass}
                          value={code}
                          onChange={(e) => setCode(e.target.value)}
                          autoComplete="off"
                          spellCheck={false}
                        />
                      )}
                    </Field>
                    <Field label="Issuer parameter (optional iss)">
                      {(c) => (
                        <input
                          {...c}
                          className={inputClass}
                          value={iss}
                          onChange={(e) => setIss(e.target.value)}
                          autoComplete="off"
                          spellCheck={false}
                        />
                      )}
                    </Field>
                  </div>
                  <Button type="submit" variant="primary" disabled={busy}>
                    {busy ? 'Completing…' : 'Complete OAuth authorization'}
                  </Button>
                </form>
              </div>
            )}
          </div>
        )}
      </Section>
    </Panel>
  )
}
