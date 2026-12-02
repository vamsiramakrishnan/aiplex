import { useState, type FormEvent } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  discoverOIDC,
  getMDMCatalog,
  getPlatformPosture,
  renderEnvoyLiteBundle,
  renderMDMBundle,
  type DiscoverOIDCResponse,
  type EnvoyLiteBundle,
  type MDMBundle,
  type RenderedArtifact,
} from '../api/integrations'
import { listAccessPoints } from '../api/accessPoints'
import CopyButton from '../components/CopyButton'
import { ErrorNotice } from '../components/Forbidden'

type HubTab = 'iap' | 'wif' | 'envoylite' | 'mdm' | 'otel'

const TABS: Array<{ id: HubTab; label: string; subtitle: string }> = [
  { id: 'iap', label: 'Google Cloud IAP', subtitle: 'ES256 edge JWT & BeyondCorp' },
  { id: 'wif', label: 'WIF & OIDC', subtitle: 'Discovery & Terraform/Helm IaC' },
  { id: 'envoylite', label: 'EnvoyLite', subtitle: 'Standalone, Docker & Gateway' },
  { id: 'mdm', label: 'MDM Fleet', subtitle: 'Jamf, Kandji, Intune, FleetDM' },
  { id: 'otel', label: 'OpenTelemetry', subtitle: 'OTLP, Prometheus & Grafana' },
]

function downloadArtifact(art: RenderedArtifact) {
  const blob = new Blob([art.content], { type: 'text/plain;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = art.path.split('/').pop() || 'artifact.txt'
  a.click()
  URL.revokeObjectURL(url)
}

function ArtifactViewer({ artifacts, notes, labelPrefix }: { artifacts: RenderedArtifact[]; notes?: string[]; labelPrefix: string }) {
  const [idx, setIdx] = useState(0)
  const active = artifacts[idx] ?? artifacts[0]
  if (!active) return null
  return (
    <div className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 overflow-hidden">
      <div className="grid grid-cols-1 lg:grid-cols-4">
        <div className="border-b lg:border-b-0 lg:border-r border-gray-200 dark:border-gray-800 bg-gray-50 dark:bg-gray-950/60 p-3 space-y-1">
          <p className="px-2 pb-1 text-xs font-medium text-gray-500">Generated artifacts ({artifacts.length})</p>
          {artifacts.map((art, i) => (
            <button
              key={art.path}
              type="button"
              onClick={() => setIdx(i)}
              className={`w-full text-left rounded-lg px-2.5 py-2 text-xs transition-colors ${i === idx ? 'bg-brand-600 text-brand-contrast font-medium' : 'text-gray-700 dark:text-gray-300 hover:bg-gray-200/70 dark:hover:bg-gray-800'}`}
            >
              <span className="block font-mono truncate">{art.path}</span>
              <span className={`block text-[11px] truncate ${i === idx ? 'text-brand-contrast/80' : 'text-gray-500'}`}>{art.format}</span>
            </button>
          ))}
        </div>
        <div className="lg:col-span-3 flex flex-col">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-gray-200 dark:border-gray-800 px-4 py-2.5">
            <div className="min-w-0">
              <p className="font-mono text-xs font-medium truncate">{active.path}</p>
              <p className="text-xs text-gray-500 truncate">
                {active.description}
                {active.target_path ? ` · Target: ${active.target_path}` : ''}
              </p>
            </div>
            <div className="flex items-center gap-2 shrink-0">
              <CopyButton text={active.content} label={`${labelPrefix} ${active.path}`} />
              <button
                type="button"
                onClick={() => downloadArtifact(active)}
                className="text-xs rounded border border-gray-300 dark:border-gray-600 px-2 py-0.5 hover:bg-gray-100 dark:hover:bg-gray-800"
              >
                Download
              </button>
            </div>
          </div>
          <pre className="p-4 text-xs font-mono overflow-x-auto max-h-[420px] bg-gray-950 text-gray-100 leading-relaxed">{active.content}</pre>
        </div>
      </div>
      {notes && notes.length > 0 && (
        <div className="border-t border-gray-200 dark:border-gray-800 bg-gray-50 dark:bg-gray-950/50 px-4 py-3 space-y-1">
          {notes.map((n, i) => (
            <p key={i} className="text-xs text-gray-600 dark:text-gray-400">• {n}</p>
          ))}
        </div>
      )}
    </div>
  )
}

export default function IntegrationsHub() {
  const [params, setParams] = useSearchParams()
  const rawTab = params.get('tab') as HubTab | null
  const tab: HubTab = TABS.some((t) => t.id === rawTab) ? rawTab! : 'iap'

  const postureQuery = useQuery({ queryKey: ['platform-posture'], queryFn: getPlatformPosture, retry: false })
  const mdmCatalogQuery = useQuery({ queryKey: ['mdm-catalog'], queryFn: getMDMCatalog, retry: false })
  const apsQuery = useQuery({ queryKey: ['access-points'], queryFn: listAccessPoints, retry: false })

  // IAP configurator state
  const [iapAudience, setIapAudience] = useState('')
  const [iapLevels, setIapLevels] = useState('')

  // WIF discovery state
  const [oidcIssuer, setOidcIssuer] = useState('https://cloud.google.com/iap')
  const [oidcAudience, setOidcAudience] = useState('/projects/123456789/global/backendServices/987654321')
  const [oidcAccount, setOidcAccount] = useState('my-gcp-project')
  const [oidcPool, setOidcPool] = useState('corp-workforce')
  const [iacTab, setIacTab] = useState<'terraform' | 'helm_values' | 'gcloud' | 'aws_cli' | 'azure_cli'>('terraform')
  const [discovered, setDiscovered] = useState<DiscoverOIDCResponse | null>(null)

  const discoverMut = useMutation({
    mutationFn: () => discoverOIDC({
      issuer: oidcIssuer.trim(),
      audience: oidcAudience.trim() || undefined,
      project_or_account: oidcAccount.trim() || undefined,
      pool_id: oidcPool.trim() || undefined,
    }),
    onSuccess: (res) => setDiscovered(res),
  })

  // EnvoyLite studio state
  const [envoyName, setEnvoyName] = useState('aiplex-edge')
  const [envoyMode, setEnvoyMode] = useState<'standalone' | 'docker-compose' | 'envoy-gateway'>('standalone')
  const [envoyUpstream, setEnvoyUpstream] = useState('http://aiplex-api:8081')
  const [envoyAuthz, setEnvoyAuthz] = useState<'aiplex-authz' | 'aiplex-api' | 'none'>('aiplex-authz')
  const [envoyIAP, setEnvoyIAP] = useState(false)
  const [envoyIAPAud, setEnvoyIAPAud] = useState('/projects/123456789/global/backendServices/987654321')
  const [envoyOTLP, setEnvoyOTLP] = useState(true)
  const [envoyBundle, setEnvoyBundle] = useState<EnvoyLiteBundle | null>(null)

  const envoyMut = useMutation({
    mutationFn: () => renderEnvoyLiteBundle({
      name: envoyName.trim() || 'aiplex-edge',
      mode: envoyMode,
      aiplex_upstream: envoyUpstream.trim(),
      authz_mode: envoyAuthz,
      enable_iap: envoyIAP,
      iap_audience: envoyIAP ? envoyIAPAud.trim() : undefined,
      enable_otlp: envoyOTLP,
    }),
    onSuccess: (b) => setEnvoyBundle(b),
  })

  // MDM fleet studio state
  const [mdmTarget, setMdmTarget] = useState('jamf')
  const [mdmOS, setMdmOS] = useState('macos')
  const [mdmAP, setMdmAP] = useState('local')
  const [mdmBaseURL, setMdmBaseURL] = useState('')
  const [mdmOrg, setMdmOrg] = useState('Acme Engineering')
  const [mdmClients, setMdmClients] = useState<string[]>(['claude-code', 'codex', 'gemini-cli'])
  const [mdmNoBypass, setMdmNoBypass] = useState(true)
  const [mdmManagedOnly, setMdmManagedOnly] = useState(true)
  const [mdmTelemetry, setMdmTelemetry] = useState(true)
  const [mdmTokenProxy, setMdmTokenProxy] = useState(true)
  const [mdmBundle, setMdmBundle] = useState<MDMBundle | null>(null)

  const mdmMut = useMutation({
    mutationFn: () => renderMDMBundle({
      mdm_target: mdmTarget,
      os: mdmOS,
      access_point_id: mdmAP.trim() || 'default',
      base_url: mdmBaseURL.trim() || undefined,
      organization: mdmOrg.trim() || undefined,
      clients: mdmClients,
      guardrails: {
        disable_bypass_permissions: mdmNoBypass,
        managed_permissions_only: mdmManagedOnly,
        managed_hooks_only: mdmManagedOnly,
        managed_mcp_servers_only: mdmManagedOnly,
        enable_telemetry: mdmTelemetry,
        include_token_proxy_daemon: mdmTokenProxy,
      },
    }),
    onSuccess: (b) => setMdmBundle(b),
  })

  function toggleClient(id: string) {
    setMdmClients((prev) => (prev.includes(id) ? prev.filter((c) => c !== id) : [...prev, id]))
  }

  const effectiveAudience = iapAudience || postureQuery.data?.iap_audience_hint || '/projects/123456789/global/backendServices/987654321'
  const iapHelmSnippet = `api:
  iap:
    enabled: true
    audience: "${effectiveAudience}"${iapLevels.trim() ? `\n    accessLevels:\n${iapLevels.split(',').map((l) => `      - "${l.trim()}"`).join('\n')}` : ''}`

  const iapPolicySnippet = `apiVersion: networking.gke.io/v1
kind: GCPBackendPolicy
metadata:
  name: aiplex-iap-policy
  namespace: aiplex-system
spec:
  default:
    iap:
      enabled: true
      oauth2ClientSecret:
        name: aiplex-iap-oauth-client
  targetRef:
    group: ""
    kind: Service
    name: aiplex-api`

  const accessPointIDs = (apsQuery.data ?? []).map((ap) => ap.id)

  return (
    <div className="space-y-6">
      <header className="space-y-1">
        <div className="flex flex-wrap items-center gap-2.5">
          <h1 className="text-2xl font-bold tracking-tight">Integrations Studio</h1>
          <span className="rounded-md border border-gray-200 dark:border-gray-700 bg-gray-100 dark:bg-gray-800 px-2 py-0.5 text-xs font-medium text-gray-700 dark:text-gray-300">
            Apache 2.0 · Zero-Secret Generators
          </span>
        </div>
        <p className="text-sm text-gray-600 dark:text-gray-400">
          Turnkey control-plane primitives for Google Cloud IAP, Workforce &amp; Workload Identity Federation, standalone EnvoyLite edge proxies, enterprise MDM fleet distribution, and OpenTelemetry observability.
        </p>
      </header>

      {/* Studio Tab Bar */}
      <nav aria-label="Integration categories" className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-5 gap-2">
        {TABS.map((t) => {
          const active = tab === t.id
          return (
            <button
              key={t.id}
              type="button"
              onClick={() => setParams({ tab: t.id })}
              aria-current={active ? 'page' : undefined}
              className={`rounded-xl border p-3 text-left transition-colors ${active ? 'border-brand-600 bg-brand-600 text-brand-contrast' : 'border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 hover:border-gray-300 dark:hover:border-gray-700'}`}
            >
              <span className="block text-sm font-semibold">{t.label}</span>
              <span className={`block text-xs mt-0.5 ${active ? 'text-brand-contrast/80' : 'text-gray-500 dark:text-gray-400'}`}>{t.subtitle}</span>
            </button>
          )
        })}
      </nav>

      {/* TAB 1: GOOGLE CLOUD IAP */}
      {tab === 'iap' && (
        <section aria-label="Google Cloud IAP" className="space-y-5">
          <div className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-5 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div>
                <h2 className="text-base font-semibold">Google Cloud Identity-Aware Proxy (IAP)</h2>
                <p className="text-xs text-gray-500">Zero-trust edge verification with ES256 JWKS, audience pinning, and BeyondCorp Context-Aware Access levels.</p>
              </div>
              <span className={`inline-flex items-center rounded-full px-2.5 py-0.5 text-xs font-medium ${postureQuery.data?.posture.iap_enabled ? 'bg-status-ok-bg text-status-ok-fg' : 'bg-status-unknown-bg text-status-unknown-fg'}`}>
                {postureQuery.data?.posture.iap_enabled ? 'IAP verification active' : 'IAP opt-in disabled'}
              </span>
            </div>

            <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
              <div>
                <label htmlFor="iap-aud" className="block text-xs font-medium mb-1">Expected IAP Audience (<code className="font-mono">AIPLEX_IAP_AUDIENCE</code>)</label>
                <input
                  id="iap-aud"
                  type="text"
                  value={iapAudience}
                  onChange={(e) => setIapAudience(e.target.value)}
                  placeholder={effectiveAudience}
                  className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono"
                />
              </div>
              <div>
                <label htmlFor="iap-levels" className="block text-xs font-medium mb-1">Required BeyondCorp Access Levels (optional, comma-separated)</label>
                <input
                  id="iap-levels"
                  type="text"
                  value={iapLevels}
                  onChange={(e) => setIapLevels(e.target.value)}
                  placeholder="accessPolicies/123456/accessLevels/corp_managed_device"
                  className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono"
                />
              </div>
            </div>

            <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
              <div className="rounded-lg border border-gray-200 dark:border-gray-800 overflow-hidden">
                <div className="flex items-center justify-between px-3 py-2 bg-gray-50 dark:bg-gray-950 border-b border-gray-200 dark:border-gray-800">
                  <span className="text-xs font-medium">Helm values (API + Rust authz sidecar)</span>
                  <CopyButton text={iapHelmSnippet} label="IAP Helm values" />
                </div>
                <pre className="p-3 text-xs font-mono bg-gray-950 text-gray-100 overflow-x-auto">{iapHelmSnippet}</pre>
              </div>
              <div className="rounded-lg border border-gray-200 dark:border-gray-800 overflow-hidden">
                <div className="flex items-center justify-between px-3 py-2 bg-gray-50 dark:bg-gray-950 border-b border-gray-200 dark:border-gray-800">
                  <span className="text-xs font-medium">GKE Gateway GCPBackendPolicy</span>
                  <CopyButton text={iapPolicySnippet} label="GKE IAP GCPBackendPolicy" />
                </div>
                <pre className="p-3 text-xs font-mono bg-gray-950 text-gray-100 overflow-x-auto">{iapPolicySnippet}</pre>
              </div>
            </div>

            <div className="flex flex-wrap items-center gap-3 text-xs text-gray-600 dark:text-gray-400">
              <span>Need per-tenant user federation with IAP?</span>
              <Link to="/identity/users" className="text-brand-600 hover:underline font-medium">Configure google-iap User Provider →</Link>
              <button type="button" onClick={() => setParams({ tab: 'envoylite' })} className="text-brand-600 hover:underline font-medium">Generate EnvoyLite with IAP filter →</button>
            </div>
          </div>
        </section>
      )}

      {/* TAB 2: WIF & OIDC DISCOVERY */}
      {tab === 'wif' && (
        <section aria-label="WIF and OIDC Discovery" className="space-y-5">
          <form
            onSubmit={(e: FormEvent) => { e.preventDefault(); discoverMut.mutate() }}
            className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-5 space-y-4"
          >
            <div>
              <h2 className="text-base font-semibold">OIDC Discovery &amp; Multi-Cloud WIF IaC Generator</h2>
              <p className="text-xs text-gray-500">
                Inspect any HTTPS OIDC issuer (Google Workforce/IAP, Okta, Microsoft Entra ID, GitHub Actions, AWS STS, Kubernetes) via SSRF-guarded discovery and generate copy-paste Terraform, Helm, gcloud, AWS IAM, and Azure CLI setup snippets.
              </p>
            </div>
            <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
              <div>
                <label htmlFor="oidc-issuer" className="block text-xs font-medium mb-1">OIDC Issuer URL</label>
                <input id="oidc-issuer" required value={oidcIssuer} onChange={(e) => setOidcIssuer(e.target.value)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono" />
              </div>
              <div>
                <label htmlFor="oidc-aud" className="block text-xs font-medium mb-1">Expected Audience</label>
                <input id="oidc-aud" value={oidcAudience} onChange={(e) => setOidcAudience(e.target.value)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono" />
              </div>
              <div>
                <label htmlFor="oidc-acct" className="block text-xs font-medium mb-1">Cloud Project / Account ID</label>
                <input id="oidc-acct" value={oidcAccount} onChange={(e) => setOidcAccount(e.target.value)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono" />
              </div>
              <div>
                <label htmlFor="oidc-pool" className="block text-xs font-medium mb-1">WIF Pool / Binding ID</label>
                <input id="oidc-pool" value={oidcPool} onChange={(e) => setOidcPool(e.target.value)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono" />
              </div>
            </div>
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div className="flex flex-wrap gap-2 text-xs">
                {[
                  ['Google IAP', 'https://cloud.google.com/iap'],
                  ['GitHub Actions', 'https://token.actions.githubusercontent.com'],
                  ['Google Accounts', 'https://accounts.google.com'],
                ].map(([label, url]) => (
                  <button key={label} type="button" onClick={() => setOidcIssuer(url)} className="rounded border border-gray-300 dark:border-gray-700 px-2 py-0.5 hover:bg-gray-100 dark:hover:bg-gray-800">
                    {label}
                  </button>
                ))}
              </div>
              <button type="submit" disabled={discoverMut.isPending} className="rounded-lg bg-brand-600 px-4 py-1.5 text-sm font-medium text-brand-contrast hover:bg-brand-700 disabled:opacity-60">
                {discoverMut.isPending ? 'Discovering…' : 'Discover & render IaC'}
              </button>
            </div>
            {discoverMut.isError && <ErrorNotice error={discoverMut.error} need="operator" what="OIDC discovery" />}
          </form>

          {discovered && (
            <div className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-5 space-y-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <p className="text-sm font-semibold">Suggested preset: <code className="font-mono text-brand-600">{discovered.discovery.suggested_preset}</code></p>
                  <p className="text-xs text-gray-500 font-mono">JWKS: {discovered.discovery.jwks_uri}</p>
                </div>
                {discovered.discovery.algorithms && (
                  <div className="flex gap-1.5">
                    {discovered.discovery.algorithms.map((alg) => (
                      <span key={alg} className="rounded bg-status-ok-bg text-status-ok-fg px-2 py-0.5 text-xs font-mono">{alg}</span>
                    ))}
                  </div>
                )}
              </div>
              <div className="flex flex-wrap gap-2 border-b border-gray-200 dark:border-gray-800 pb-2">
                {([
                  ['terraform', 'Terraform'],
                  ['helm_values', 'Helm values'],
                  ['gcloud', 'gcloud CLI'],
                  ['aws_cli', 'AWS STS / IAM'],
                  ['azure_cli', 'Azure Entra'],
                ] as const).map(([key, label]) => (
                  discovered.iac[key] ? (
                    <button
                      key={key}
                      type="button"
                      onClick={() => setIacTab(key)}
                      className={`rounded-md px-2.5 py-1 text-xs font-medium ${iacTab === key ? 'bg-brand-600 text-brand-contrast' : 'text-gray-600 dark:text-gray-300 hover:bg-gray-100 dark:hover:bg-gray-800'}`}
                    >
                      {label}
                    </button>
                  ) : null
                ))}
              </div>
              {discovered.iac[iacTab] && (
                <div className="rounded-lg border border-gray-200 dark:border-gray-800 overflow-hidden">
                  <div className="flex justify-end px-3 py-1.5 bg-gray-50 dark:bg-gray-950 border-b border-gray-200 dark:border-gray-800">
                    <CopyButton text={discovered.iac[iacTab]!} label={`${iacTab} snippet`} />
                  </div>
                  <pre className="p-4 text-xs font-mono bg-gray-950 text-gray-100 overflow-x-auto max-h-96">{discovered.iac[iacTab]}</pre>
                </div>
              )}
            </div>
          )}
        </section>
      )}

      {/* TAB 3: ENVOYLITE STUDIO */}
      {tab === 'envoylite' && (
        <section aria-label="EnvoyLite Studio" className="space-y-5">
          <form
            onSubmit={(e: FormEvent) => { e.preventDefault(); envoyMut.mutate() }}
            className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-5 space-y-4"
          >
            <div>
              <h2 className="text-base font-semibold">EnvoyLite Edge &amp; Sidecar Studio</h2>
              <p className="text-xs text-gray-500">
                Render zero-Kubernetes Envoy v3 bootstrap configs, Docker Compose stacks, or Envoy Gateway manifests tuned for SSE streaming (<code className="font-mono">timeout: 0s</code>), WebSocket upgrades, fail-closed <code className="font-mono">ext_authz</code>, and IAP JWT checks.
              </p>
            </div>
            <div className="grid grid-cols-1 md:grid-cols-3 gap-4">
              <div>
                <label htmlFor="ev-name" className="block text-xs font-medium mb-1">Deployment name</label>
                <input id="ev-name" value={envoyName} onChange={(e) => setEnvoyName(e.target.value)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono" />
              </div>
              <div>
                <label htmlFor="ev-mode" className="block text-xs font-medium mb-1">Output mode</label>
                <select id="ev-mode" value={envoyMode} onChange={(e) => setEnvoyMode(e.target.value as typeof envoyMode)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-white dark:bg-gray-900 px-3 py-1.5 text-sm">
                  <option value="standalone">Standalone Envoy (envoy.yaml)</option>
                  <option value="docker-compose">Docker Compose sidecar stack</option>
                  <option value="envoy-gateway">Kubernetes Envoy Gateway</option>
                </select>
              </div>
              <div>
                <label htmlFor="ev-up" className="block text-xs font-medium mb-1">Upstream aiplex-api URL</label>
                <input id="ev-up" value={envoyUpstream} onChange={(e) => setEnvoyUpstream(e.target.value)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono" />
              </div>
              <div>
                <label htmlFor="ev-authz" className="block text-xs font-medium mb-1">ext_authz mode</label>
                <select id="ev-authz" value={envoyAuthz} onChange={(e) => setEnvoyAuthz(e.target.value as typeof envoyAuthz)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-white dark:bg-gray-900 px-3 py-1.5 text-sm">
                  <option value="aiplex-authz">Rust aiplex-authz sidecar (fastest)</option>
                  <option value="aiplex-api">Unified aiplex-api (/internal/envoy/authorize)</option>
                  <option value="none">Direct to aiplex-api (no ext_authz)</option>
                </select>
              </div>
              <div className="md:col-span-2 flex flex-wrap items-end gap-4">
                <label className="inline-flex items-center gap-2 text-sm">
                  <input type="checkbox" checked={envoyIAP} onChange={(e) => setEnvoyIAP(e.target.checked)} />
                  <span>Enable Google IAP JWT filter</span>
                </label>
                <label className="inline-flex items-center gap-2 text-sm">
                  <input type="checkbox" checked={envoyOTLP} onChange={(e) => setEnvoyOTLP(e.target.checked)} />
                  <span>Enable Envoy OTel tracing</span>
                </label>
              </div>
              {envoyIAP && (
                <div className="md:col-span-3">
                  <label htmlFor="ev-iap-aud" className="block text-xs font-medium mb-1">IAP Audience</label>
                  <input id="ev-iap-aud" value={envoyIAPAud} onChange={(e) => setEnvoyIAPAud(e.target.value)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono" />
                </div>
              )}
            </div>
            <div className="flex justify-end">
              <button type="submit" disabled={envoyMut.isPending} className="rounded-lg bg-brand-600 px-4 py-1.5 text-sm font-medium text-brand-contrast hover:bg-brand-700">
                {envoyMut.isPending ? 'Rendering…' : 'Render EnvoyLite bundle'}
              </button>
            </div>
            {envoyMut.isError && <ErrorNotice error={envoyMut.error} need="operator" what="EnvoyLite render" />}
          </form>

          {envoyBundle && <ArtifactViewer artifacts={envoyBundle.artifacts} notes={envoyBundle.notes} labelPrefix="EnvoyLite" />}
        </section>
      )}

      {/* TAB 4: ENTERPRISE MDM FLEET STUDIO */}
      {tab === 'mdm' && (
        <section aria-label="Enterprise MDM Fleet Studio" className="space-y-5">
          <form
            onSubmit={(e: FormEvent) => { e.preventDefault(); mdmMut.mutate() }}
            className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-5 space-y-4"
          >
            <div>
              <h2 className="text-base font-semibold">Enterprise MDM Fleet Studio</h2>
              <p className="text-xs text-gray-500">
                Generate zero-secret MDM packages for Jamf Pro, Kandji, Microsoft Intune, FleetDM/osquery, or raw OS system policy files across coding harnesses and the loopback <code className="font-mono">aiplex auth token-proxy</code> daemon.
              </p>
            </div>
            <div className="grid grid-cols-1 md:grid-cols-3 gap-4">
              <div>
                <label htmlFor="mdm-target" className="block text-xs font-medium mb-1">MDM vendor</label>
                <select id="mdm-target" value={mdmTarget} onChange={(e) => setMdmTarget(e.target.value)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-white dark:bg-gray-900 px-3 py-1.5 text-sm">
                  {(mdmCatalogQuery.data?.mdm_targets ?? [
                    { id: 'jamf', label: 'Jamf Pro' },
                    { id: 'kandji', label: 'Kandji' },
                    { id: 'intune', label: 'Microsoft Intune' },
                    { id: 'fleet', label: 'FleetDM / osquery' },
                    { id: 'files', label: 'Raw system policy files' },
                  ]).map((t) => <option key={t.id} value={t.id}>{t.label}</option>)}
                </select>
              </div>
              <div>
                <label htmlFor="mdm-os" className="block text-xs font-medium mb-1">Target OS</label>
                <select id="mdm-os" value={mdmOS} onChange={(e) => setMdmOS(e.target.value)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-white dark:bg-gray-900 px-3 py-1.5 text-sm">
                  <option value="macos">macOS (.mobileconfig + LaunchAgent)</option>
                  <option value="windows">Windows (OMA-URI + PowerShell + Task Scheduler)</option>
                  <option value="linux">Linux (/etc policy files + systemd)</option>
                </select>
              </div>
              <div>
                <label htmlFor="mdm-ap" className="block text-xs font-medium mb-1">Access point ID</label>
                <input id="mdm-ap" list="mdm-ap-options" value={mdmAP} onChange={(e) => setMdmAP(e.target.value)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono" />
                <datalist id="mdm-ap-options">
                  {accessPointIDs.map((id) => <option key={id} value={id} />)}
                </datalist>
              </div>
              <div className="md:col-span-2">
                <label htmlFor="mdm-url" className="block text-xs font-medium mb-1">AIPlex Public URL (blank uses server default)</label>
                <input id="mdm-url" value={mdmBaseURL} onChange={(e) => setMdmBaseURL(e.target.value)} placeholder={postureQuery.data?.public_url || 'https://aiplex.example.com'} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm font-mono" />
              </div>
              <div>
                <label htmlFor="mdm-org" className="block text-xs font-medium mb-1">Organization</label>
                <input id="mdm-org" value={mdmOrg} onChange={(e) => setMdmOrg(e.target.value)} className="w-full rounded-lg border border-gray-300 dark:border-gray-700 bg-transparent px-3 py-1.5 text-sm" />
              </div>
            </div>

            <div>
              <p className="text-xs font-medium mb-2">Developer harnesses &amp; clients</p>
              <div className="flex flex-wrap gap-2">
                {(mdmCatalogQuery.data?.clients ?? [
                  { id: 'claude-code', label: 'Claude Code' },
                  { id: 'codex', label: 'Codex' },
                  { id: 'gemini-cli', label: 'Gemini CLI' },
                  { id: 'antigravity', label: 'Antigravity' },
                  { id: 'antigravity-acp', label: 'Antigravity ACP' },
                  { id: 'branchyard', label: 'Branchyard' },
                ]).map((c) => {
                  const selected = mdmClients.includes(c.id)
                  return (
                    <button
                      key={c.id}
                      type="button"
                      onClick={() => toggleClient(c.id)}
                      className={`rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors ${selected ? 'border-brand-600 bg-brand-600 text-brand-contrast' : 'border-gray-300 dark:border-gray-700 text-gray-700 dark:text-gray-300'}`}
                    >
                      {c.label}
                    </button>
                  )
                })}
              </div>
            </div>

            <div className="flex flex-wrap gap-4 text-xs">
              <label className="inline-flex items-center gap-2"><input type="checkbox" checked={mdmNoBypass} onChange={(e) => setMdmNoBypass(e.target.checked)} /> Disable bypass permissions</label>
              <label className="inline-flex items-center gap-2"><input type="checkbox" checked={mdmManagedOnly} onChange={(e) => setMdmManagedOnly(e.target.checked)} /> Managed-only hooks &amp; MCP servers</label>
              <label className="inline-flex items-center gap-2"><input type="checkbox" checked={mdmTelemetry} onChange={(e) => setMdmTelemetry(e.target.checked)} /> Point client OTel to AIPlex</label>
              <label className="inline-flex items-center gap-2"><input type="checkbox" checked={mdmTokenProxy} onChange={(e) => setMdmTokenProxy(e.target.checked)} /> Include loopback token-proxy daemon</label>
            </div>

            <div className="flex justify-end">
              <button type="submit" disabled={mdmMut.isPending || mdmClients.length === 0} className="rounded-lg bg-brand-600 px-4 py-1.5 text-sm font-medium text-brand-contrast hover:bg-brand-700 disabled:opacity-60">
                {mdmMut.isPending ? 'Generating bundle…' : 'Generate zero-secret MDM bundle'}
              </button>
            </div>
            {mdmMut.isError && <ErrorNotice error={mdmMut.error} need="operator" what="MDM render" />}
          </form>

          {mdmBundle && <ArtifactViewer artifacts={mdmBundle.artifacts} notes={mdmBundle.warnings} labelPrefix="MDM" />}
        </section>
      )}

      {/* TAB 5: OPENTELEMETRY & OBSERVABILITY */}
      {tab === 'otel' && (
        <section aria-label="OpenTelemetry and Observability" className="space-y-4">
          <div className="grid grid-cols-1 md:grid-cols-3 gap-4">
            {[
              ['Traces export', postureQuery.data?.posture.otel_traces_exported],
              ['Metrics export', postureQuery.data?.posture.otel_metrics_exported],
              ['Logs export', postureQuery.data?.posture.otel_logs_exported],
            ].map(([label, enabled]) => (
              <div key={String(label)} className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-4 flex items-center justify-between">
                <span className="text-sm font-medium">{label}</span>
                <span className={`rounded-full px-2.5 py-0.5 text-xs font-medium ${enabled ? 'bg-status-ok-bg text-status-ok-fg' : 'bg-status-unknown-bg text-status-unknown-fg'}`}>
                  {enabled ? 'Active' : 'Pull / Local only'}
                </span>
              </div>
            ))}
          </div>
          <div className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-5 space-y-3 text-sm">
            <h2 className="text-base font-semibold">Built-in Observability Pack (Apache 2.0)</h2>
            <p className="text-xs text-gray-600 dark:text-gray-400">
              AIPlex emits OpenTelemetry GenAI semantic conventions (<code className="font-mono">gen_ai.client.inference.duration</code>, <code className="font-mono">gen_ai.client.inference.usage.*</code>), accepts harness telemetry at <code className="font-mono">/otlp/v1/{'{logs,metrics,traces}'}</code>, and serves Prometheus metrics at <code className="font-mono">/metrics</code>.
            </p>
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3 text-xs font-mono">
              <div className="rounded-lg bg-gray-50 dark:bg-gray-950 border border-gray-200 dark:border-gray-800 p-3">
                <p className="font-sans font-semibold text-gray-900 dark:text-gray-100 mb-1">Deployable Manifests</p>
                <p>deploy/observability/otel-collector-generic.yaml</p>
                <p>deploy/observability/servicemonitor.yaml</p>
                <p>deploy/observability/prometheus-rules.yaml</p>
                <p>deploy/observability/grafana-dashboard-aiplex.json</p>
              </div>
              <div className="rounded-lg bg-gray-50 dark:bg-gray-950 border border-gray-200 dark:border-gray-800 p-3">
                <p className="font-sans font-semibold text-gray-900 dark:text-gray-100 mb-1">Local Development Quickstart</p>
                <p>aiplex dev --otel http://127.0.0.1:4318 --persist</p>
                <p>aiplex connect local --client claude-code --with-telemetry aiplex</p>
              </div>
            </div>
          </div>
        </section>
      )}
    </div>
  )
}
