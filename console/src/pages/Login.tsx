import { useEffect, useState, type FormEvent } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { discoverLogin, type LoginDiscovery } from '../api/userIdentity'
import { useAuth } from '../hooks/useAuth'
import { Badge, Button, Code, Field, Notice, Panel, inputClass, textareaClass } from '../components/ui'
import logoLight from '../brand/aiplex-lockup-horizontal.svg'
import logoReversed from '../brand/aiplex-lockup-horizontal-reversed.svg'

export default function Login() {
  const [token, setToken] = useState('')
  const [error, setError] = useState('')
  const [tenantHint, setTenantHint] = useState('')
  const [discovery, setDiscovery] = useState<LoginDiscovery | null>(null)
  const [discoveryError, setDiscoveryError] = useState('')
  const { login, verifying, error: sessionError } = useAuth()
  const navigate = useNavigate()
  const location = useLocation()

  async function loadDiscovery(tenant?: string) {
    setDiscoveryError('')
    try {
      const result = await discoverLogin(tenant)
      setDiscovery(result)
    } catch (err) {
      setDiscovery(null)
      setDiscoveryError(err instanceof Error ? err.message : 'Could not load login discovery.')
    }
  }

  useEffect(() => {
    let active = true
    discoverLogin()
      .then((res) => { if (active) setDiscovery(res) })
      .catch(() => { /* optional pre-login discovery fails silently on initial load */ })
    return () => { active = false }
  }, [])

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    const raw = token.trim()
    if (!raw) {
      setError('Enter a token.')
      return
    }

    try {
      await login(raw)
      const from = location.state?.from?.pathname as string | undefined
      navigate(from?.startsWith('/') && !from.startsWith('//') ? from : '/overview', { replace: true })
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : 'Sign in failed.')
    }
  }

  // The theme is applied to the document before the first render (theme.ts), so read it from there.
  const dark = document.documentElement.classList.contains('dark')

  return (
    <main className="flex min-h-screen items-center justify-center bg-surface px-4 py-8 text-sm text-fg">
      <div className="w-full max-w-md space-y-4">
        <Panel padding="lg" className="space-y-6">
          <div className="space-y-2 text-center">
            <h1 className="flex justify-center">
              <img src={dark ? logoReversed : logoLight} alt="AIPlex" className="h-10 w-auto" />
            </h1>
            <p className="text-sm text-muted">
              A control plane for agent interactions across models, tools, agents and skills
            </p>
          </div>

          <form onSubmit={handleSubmit} className="space-y-4">
            <Field label="Bearer token" error={error || sessionError || undefined}>
              {(c) => (
                <textarea
                  {...c}
                  rows={4}
                  value={token}
                  onChange={(e) => {
                    setToken(e.target.value)
                    setError('')
                  }}
                  placeholder="Paste a bearer token (JWT)"
                  className={textareaClass}
                />
              )}
            </Field>
            <Button type="submit" variant="primary" disabled={verifying} className="w-full">
              {verifying ? 'Verifying identity…' : 'Sign in'}
            </Button>
          </form>

          <div className="space-y-3 border-t border-line pt-4">
            <div className="flex flex-wrap items-end gap-2">
              <Field label="Organization / tenant discovery (optional)" className="flex-1">
                {(c) => (
                  <input
                    {...c}
                    className={inputClass}
                    value={tenantHint}
                    onChange={(e) => setTenantHint(e.target.value)}
                    placeholder="acme"
                  />
                )}
              </Field>
              <Button size="sm" onClick={() => void loadDiscovery(tenantHint)}>
                Discover login
              </Button>
            </div>
            {discoveryError && <Notice tone="warning" role="alert">{discoveryError}</Notice>}
            {discovery && (discovery.providers.length > 0 || discovery.hydra_enabled) && (
              <div className="space-y-2" aria-label="Discovered sign-in methods">
                <div className="flex flex-wrap items-center gap-2 text-xs text-muted">
                  <span>Tenant: <Code nowrap>{discovery.tenant || 'default'}</Code></span>
                  {discovery.hydra_enabled && <Badge>OAuth / OIDC broker</Badge>}
                </div>
                {discovery.device_endpoint && (
                  <p className="text-xs text-muted">
                    Device endpoint: <Code nowrap>{discovery.device_endpoint}</Code>
                  </p>
                )}
                {discovery.providers.map((provider) => (
                  <Panel key={provider.provider_id} className="space-y-1">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-medium text-fg">{provider.display_name || provider.provider_id}</span>
                      <Badge>{provider.preset}</Badge>
                    </div>
                    <p className="text-xs text-muted">
                      Issuer: <Code>{provider.issuer}</Code>
                    </p>
                    <p className="text-xs text-muted">
                      Authorization: <Code>{provider.authorization_endpoint}</Code>
                    </p>
                    <p className="text-xs text-muted">
                      Client ID: <Code>{provider.client_id}</Code>
                      {provider.pkce_required ? ' · PKCE required' : ''}
                      {provider.hosted_domain ? ` · Domain: ${provider.hosted_domain}` : ''}
                    </p>
                    {provider.device_authorization_endpoint && (
                      <p className="text-xs text-muted">
                        Device authorization: <Code>{provider.device_authorization_endpoint}</Code>
                      </p>
                    )}
                  </Panel>
                ))}
                <p className="text-xs text-muted">
                  Run <Code>aiplex login</Code> to authenticate via OIDC browser or device flow, or paste an identity token above.
                </p>
              </div>
            )}
          </div>

          <Notice tone="unknown" role="note">
            <p className="font-medium">Other ways to sign in</p>
            <p>
              Behind Google Cloud IAP or an authenticated reverse proxy, AIPlex signs you in automatically. For local development, open the Console URL printed by <Code>aiplex dev</Code>, or run <Code>aiplex dev env</Code> to get a token.
            </p>
          </Notice>
        </Panel>
      </div>
    </main>
  )
}
