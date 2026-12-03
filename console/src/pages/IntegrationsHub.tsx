import { useState, type FormEvent } from 'react'
import { useSearchParams } from 'react-router-dom'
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
import { FALLBACK_MDM_CLIENTS, FALLBACK_MDM_TARGETS } from '../api/mdmFallback'
import { listAccessPoints } from '../api/accessPoints'
import { ErrorNotice } from '../components/Forbidden'
import {
  Badge, Button, checkboxClass, Code, CodeBlock, CopyButton, DescriptionList, Field, inputClass, LinkButton, Page, PageHeader,
  Panel, Section, selectClass, StatusBadge, Table, Tabs, Td, Th,
} from '../components/ui'

type HubTab = 'iap' | 'wif' | 'envoylite' | 'mdm' | 'otel'

const TABS: Array<{ id: HubTab; label: string }> = [
  { id: 'iap', label: 'Google IAP' },
  { id: 'wif', label: 'WIF and OIDC' },
  { id: 'envoylite', label: 'EnvoyLite' },
  { id: 'mdm', label: 'MDM fleet' },
  { id: 'otel', label: 'OpenTelemetry' },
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
    <div className="space-y-3">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <Field label={`File (${artifacts.indexOf(active) + 1} of ${artifacts.length})`} className="min-w-64 max-w-full flex-1">
          {(c) => (
            <select {...c} value={String(artifacts.indexOf(active))} onChange={(e) => setIdx(Number(e.target.value))} className={selectClass + ' font-mono'}>
              {artifacts.map((art, i) => <option key={art.path} value={i}>{art.path}</option>)}
            </select>
          )}
        </Field>
        <div className="flex items-center gap-2">
          <CopyButton text={active.content} label={`${labelPrefix} ${active.path}`} />
          <Button size="sm" onClick={() => downloadArtifact(active)}>Download</Button>
        </div>
      </div>
      <p className="text-xs text-muted">
        {active.format}{active.description ? ` · ${active.description}` : ''}
        {active.target_path ? ` · Target: ${active.target_path}` : ''}
      </p>
      <div className="max-h-96 overflow-y-auto rounded-md">
        <CodeBlock label={active.path}>{active.content}</CodeBlock>
      </div>
      {notes && notes.length > 0 && (
        <ul className="space-y-1 text-xs text-muted">
          {notes.map((n, i) => <li key={i}>{n}</li>)}
        </ul>
      )}
    </div>
  )
}

/** The Local quickstart shown on the OpenTelemetry tab: the CLI rejects --with-telemetry without --write. */
export const OTEL_QUICKSTART = `aiplex dev --otel http://127.0.0.1:4318 --persist
aiplex connect local --client claude-code --write --with-telemetry aiplex`

const mono = inputClass + ' font-mono'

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
  const [oidcAudience, setOidcAudience] = useState('')
  const [oidcAccount, setOidcAccount] = useState('')
  const [oidcPool, setOidcPool] = useState('')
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
  const [envoyIAPAud, setEnvoyIAPAud] = useState('')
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
  const [mdmOrg, setMdmOrg] = useState('')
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

  const effectiveAudience = iapAudience.trim() || postureQuery.data?.iap_audience_hint || ''
  const iapHelmSnippet = `api:
  iap:
    enabled: true
    audience: "${effectiveAudience || '<IAP audience>'}"${iapLevels.trim() ? `\n    accessLevels:\n${iapLevels.split(',').map((l) => `      - "${l.trim()}"`).join('\n')}` : ''}`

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

  const iapState = postureQuery.data ? (postureQuery.data.posture.iap_enabled ? 'enabled' : 'not enabled') : 'unknown'
  const iacItems = ([
    ['terraform', 'Terraform'],
    ['helm_values', 'Helm values'],
    ['gcloud', 'gcloud CLI'],
    ['aws_cli', 'AWS STS and IAM'],
    ['azure_cli', 'Azure Entra'],
  ] as const).filter(([key]) => discovered?.iac[key]).map(([id, label]) => ({ id, label }))
  const iacActive = iacItems.some((i) => i.id === iacTab) ? iacTab : iacItems[0]?.id
  const otel = postureQuery.data?.posture
  const signals: Array<[string, boolean | undefined]> = [
    ['Traces', otel?.otel_traces_exported],
    ['Metrics', otel?.otel_metrics_exported],
    ['Logs', otel?.otel_logs_exported],
  ]

  return (
    <Page>
      <PageHeader
        title="Integrations"
        description="Generate configuration for Google Cloud IAP, workload identity federation, EnvoyLite, MDM fleets and OpenTelemetry. Nothing here changes the running system."
      />

      <Tabs label="Integration categories" items={TABS} value={tab} onChange={(id) => setParams({ tab: id })}>
        {tab === 'iap' && (
          <div className="space-y-8">
            <Section
              title="Edge verification"
              description="Pin the audience the API accepts and optionally require BeyondCorp access levels. The snippets update as you type."
              actions={<span className="inline-flex items-center gap-2 text-sm text-muted">IAP verification <StatusBadge status={iapState} tone={iapState === 'enabled' ? 'ok' : 'unknown'} /></span>}
            >
            <Panel>
              <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
                <Field label="Expected IAP audience" hint={<>Set as <Code>AIPLEX_IAP_AUDIENCE</Code>.</>}>
                  {(c) => <input {...c} type="text" value={iapAudience} onChange={(e) => setIapAudience(e.target.value)} placeholder="/projects/123456789/global/backendServices/987654321" className={mono} />}
                </Field>
                <Field label="Required access levels" hint="Optional, comma-separated BeyondCorp access levels.">
                  {(c) => <input {...c} type="text" value={iapLevels} onChange={(e) => setIapLevels(e.target.value)} placeholder="accessPolicies/123456/accessLevels/corp_managed_device" className={mono} />}
                </Field>
              </div>
            </Panel>
            <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
              <Section title="Helm values" level={3}><CodeBlock copyText={effectiveAudience ? iapHelmSnippet : undefined} copyLabel="IAP Helm values">{iapHelmSnippet}</CodeBlock>{!effectiveAudience && <p className="text-xs text-muted">Enter the IAP audience first; Copy appears once it is set.</p>}</Section>
              <Section title="GKE gateway backend policy" level={3}><CodeBlock copyText={iapPolicySnippet} copyLabel="GKE IAP GCPBackendPolicy">{iapPolicySnippet}</CodeBlock></Section>
            </div>
            <div className="flex flex-wrap items-center gap-4">
              <LinkButton to="/identity/users" variant="link">Configure the google-iap user provider</LinkButton>
              <Button variant="link" onClick={() => setParams({ tab: 'envoylite' })}>Render EnvoyLite with the IAP filter</Button>
            </div>
            </Section>
          </div>
        )}

        {tab === 'wif' && (
          <div className="space-y-8">
            <Section title="Discover an OIDC issuer" description="Fetch an HTTPS issuer's discovery document (requests are guarded against SSRF) and generate Terraform, Helm, gcloud, AWS and Azure setup snippets.">
            <Panel>
              <form onSubmit={(e: FormEvent) => { e.preventDefault(); discoverMut.mutate() }} className="space-y-4">
                <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
                  <Field label="OIDC issuer URL">{(c) => <input {...c} required value={oidcIssuer} onChange={(e) => setOidcIssuer(e.target.value)} className={mono} />}</Field>
                  <Field label="Expected audience">{(c) => <input {...c} required value={oidcAudience} onChange={(e) => setOidcAudience(e.target.value)} placeholder="/projects/123456789/global/backendServices/987654321" className={mono} />}</Field>
                  <Field label="Cloud project or account ID">{(c) => <input {...c} required value={oidcAccount} onChange={(e) => setOidcAccount(e.target.value)} placeholder="my-gcp-project" className={mono} />}</Field>
                  <Field label="WIF pool or binding ID">{(c) => <input {...c} required value={oidcPool} onChange={(e) => setOidcPool(e.target.value)} placeholder="corp-workforce" className={mono} />}</Field>
                </div>
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="text-xs text-muted">Fill issuer:</span>
                    {[
                      ['Google IAP', 'https://cloud.google.com/iap'],
                      ['GitHub Actions', 'https://token.actions.githubusercontent.com'],
                      ['Google Accounts', 'https://accounts.google.com'],
                    ].map(([label, url]) => (
                      <Button key={label} size="sm" onClick={() => setOidcIssuer(url)}>{label}</Button>
                    ))}
                  </div>
                  <Button type="submit" variant="primary" disabled={discoverMut.isPending}>
                    {discoverMut.isPending ? 'Discovering…' : 'Discover and render IaC'}
                  </Button>
                </div>
                {discoverMut.isError && <ErrorNotice error={discoverMut.error} need="operator" what="OIDC discovery" />}
              </form>
            </Panel>
            </Section>

            {discovered && (
              <Section title="Discovery result">
                <DescriptionList items={[
                  { term: 'Suggested preset', detail: <Code>{discovered.discovery.suggested_preset}</Code> },
                  { term: 'JWKS', detail: <Code>{discovered.discovery.jwks_uri}</Code> },
                  ...(discovered.discovery.algorithms ? [{ term: 'Algorithms', detail: <span className="inline-flex flex-wrap gap-1.5">{discovered.discovery.algorithms.map((alg) => <Badge key={alg}>{alg}</Badge>)}</span> }] : []),
                ]} />
                {iacActive && (
                  <Tabs label="IaC snippets" items={iacItems} value={iacActive} onChange={setIacTab}>
                    {discovered.iac[iacActive] && <CodeBlock copyText={discovered.iac[iacActive]!} copyLabel={`${iacActive} snippet`}>{discovered.iac[iacActive]}</CodeBlock>}
                  </Tabs>
                )}
              </Section>
            )}
          </div>
        )}

        {tab === 'envoylite' && (
          <div className="space-y-8">
            <Section title="Render an EnvoyLite bundle" description={<>Render an Envoy v3 bootstrap config, a Docker Compose stack or Envoy Gateway manifests. Streaming responses are not timed out (<Code>timeout: 0s</Code>), WebSocket upgrades are allowed and <Code>ext_authz</Code> fails closed.</>}>
            <Panel>
              <form onSubmit={(e: FormEvent) => { e.preventDefault(); envoyMut.mutate() }} className="space-y-4">
                <div className="grid grid-cols-1 gap-4 md:grid-cols-3">
                  <Field label="Deployment name">{(c) => <input {...c} value={envoyName} onChange={(e) => setEnvoyName(e.target.value)} className={mono} />}</Field>
                  <Field label="Output mode">
                    {(c) => (
                      <select {...c} value={envoyMode} onChange={(e) => setEnvoyMode(e.target.value as typeof envoyMode)} className={selectClass}>
                        <option value="standalone">Standalone Envoy (envoy.yaml)</option>
                        <option value="docker-compose">Docker Compose sidecar stack</option>
                        <option value="envoy-gateway">Kubernetes Envoy Gateway</option>
                      </select>
                    )}
                  </Field>
                  <Field label="Upstream aiplex-api URL">{(c) => <input {...c} value={envoyUpstream} onChange={(e) => setEnvoyUpstream(e.target.value)} className={mono} />}</Field>
                  <Field label="ext_authz mode">
                    {(c) => (
                      <select {...c} value={envoyAuthz} onChange={(e) => setEnvoyAuthz(e.target.value as typeof envoyAuthz)} className={selectClass}>
                        <option value="aiplex-authz">Rust aiplex-authz sidecar</option>
                        <option value="aiplex-api">aiplex-api (/internal/envoy/authorize)</option>
                        <option value="none">Direct to aiplex-api (no ext_authz)</option>
                      </select>
                    )}
                  </Field>
                  <div className="flex flex-wrap items-end gap-4 pb-2 md:col-span-2">
                    <label className="inline-flex items-center gap-2 text-sm"><input type="checkbox" className={checkboxClass} checked={envoyIAP} onChange={(e) => setEnvoyIAP(e.target.checked)} />Enable Google IAP JWT filter</label>
                    <label className="inline-flex items-center gap-2 text-sm"><input type="checkbox" className={checkboxClass} checked={envoyOTLP} onChange={(e) => setEnvoyOTLP(e.target.checked)} />Enable Envoy OTel tracing</label>
                  </div>
                  {envoyIAP && (
                    <Field label="IAP audience" className="md:col-span-3">{(c) => <input {...c} required value={envoyIAPAud} onChange={(e) => setEnvoyIAPAud(e.target.value)} placeholder="/projects/123456789/global/backendServices/987654321" className={mono} />}</Field>
                  )}
                </div>
                <div className="flex justify-end">
                  <Button type="submit" variant="primary" disabled={envoyMut.isPending}>{envoyMut.isPending ? 'Rendering…' : 'Render EnvoyLite bundle'}</Button>
                </div>
                {envoyMut.isError && <ErrorNotice error={envoyMut.error} need="operator" what="EnvoyLite render" />}
              </form>
            </Panel>
            {envoyBundle && <ArtifactViewer artifacts={envoyBundle.artifacts} notes={envoyBundle.notes} labelPrefix="EnvoyLite" />}
            </Section>
          </div>
        )}

        {tab === 'mdm' && (
          <div className="space-y-8">
            <Section title="Generate an MDM bundle" description={<>Package client settings for Jamf Pro, Kandji, Microsoft Intune, FleetDM or raw OS policy files, optionally with the loopback <Code>aiplex auth token-proxy</Code> daemon. Bundles hold no secrets.</>}>
            <Panel>
              <form onSubmit={(e: FormEvent) => { e.preventDefault(); mdmMut.mutate() }} className="space-y-4">
                <div className="grid grid-cols-1 gap-4 md:grid-cols-3">
                  <Field label="MDM vendor">
                    {(c) => (
                      <select {...c} value={mdmTarget} onChange={(e) => setMdmTarget(e.target.value)} className={selectClass}>
                        {(mdmCatalogQuery.data?.mdm_targets ?? FALLBACK_MDM_TARGETS).map((t) => <option key={t.id} value={t.id}>{t.label}</option>)}
                      </select>
                    )}
                  </Field>
                  <Field label="Target OS">
                    {(c) => (
                      <select {...c} value={mdmOS} onChange={(e) => setMdmOS(e.target.value)} className={selectClass}>
                        <option value="macos">macOS (.mobileconfig + LaunchAgent)</option>
                        <option value="windows">Windows (OMA-URI + PowerShell + Task Scheduler)</option>
                        <option value="linux">Linux (/etc policy files + systemd)</option>
                      </select>
                    )}
                  </Field>
                  <Field label="Access point ID">
                    {(c) => (
                      <>
                        <input {...c} list="mdm-ap-options" value={mdmAP} onChange={(e) => setMdmAP(e.target.value)} className={mono} />
                        <datalist id="mdm-ap-options">{accessPointIDs.map((id) => <option key={id} value={id} />)}</datalist>
                      </>
                    )}
                  </Field>
                  <Field label="AIPlex public URL" hint="Leave blank to use the server default." className="md:col-span-2">
                    {(c) => <input {...c} value={mdmBaseURL} onChange={(e) => setMdmBaseURL(e.target.value)} placeholder={postureQuery.data?.public_url || 'https://aiplex.example.com'} className={mono} />}
                  </Field>
                  <Field label="Organization" hint="Optional.">{(c) => <input {...c} value={mdmOrg} onChange={(e) => setMdmOrg(e.target.value)} placeholder="Example Engineering" className={inputClass} />}</Field>
                </div>

                <fieldset className="space-y-2">
                  <legend className="text-sm font-medium text-fg">Developer harnesses and clients</legend>
                  <div className="flex flex-wrap gap-x-5 gap-y-2">
                    {(mdmCatalogQuery.data?.clients ?? FALLBACK_MDM_CLIENTS).map((c) => (
                      <label key={c.id} className="inline-flex items-center gap-2 text-sm">
                        <input type="checkbox" className={checkboxClass} checked={mdmClients.includes(c.id)} onChange={() => toggleClient(c.id)} />{c.label}
                      </label>
                    ))}
                  </div>
                </fieldset>

                <fieldset className="flex flex-wrap gap-x-5 gap-y-2 text-sm">
                  <legend className="mb-2 text-sm font-medium text-fg">Guardrails</legend>
                  <label className="inline-flex items-center gap-2"><input type="checkbox" className={checkboxClass} checked={mdmNoBypass} onChange={(e) => setMdmNoBypass(e.target.checked)} />Disable bypass permissions</label>
                  <label className="inline-flex items-center gap-2"><input type="checkbox" className={checkboxClass} checked={mdmManagedOnly} onChange={(e) => setMdmManagedOnly(e.target.checked)} />Managed-only hooks and MCP servers</label>
                  <label className="inline-flex items-center gap-2"><input type="checkbox" className={checkboxClass} checked={mdmTelemetry} onChange={(e) => setMdmTelemetry(e.target.checked)} />Point client OTel to AIPlex</label>
                  <label className="inline-flex items-center gap-2"><input type="checkbox" className={checkboxClass} checked={mdmTokenProxy} onChange={(e) => setMdmTokenProxy(e.target.checked)} />Include loopback token-proxy daemon</label>
                </fieldset>

                <div className="flex justify-end">
                  <Button type="submit" variant="primary" disabled={mdmMut.isPending} disabledReason={mdmClients.length === 0 ? 'Select at least one client.' : undefined}>
                    {mdmMut.isPending ? 'Generating bundle…' : 'Generate MDM bundle'}
                  </Button>
                </div>
                {mdmMut.isError && <ErrorNotice error={mdmMut.error} need="operator" what="MDM render" />}
              </form>
            </Panel>
            {mdmBundle && <ArtifactViewer artifacts={mdmBundle.artifacts} notes={mdmBundle.warnings} labelPrefix="MDM" />}
            </Section>
          </div>
        )}

        {tab === 'otel' && (
          <div className="space-y-8">
            <Section title="Export status" description="Whether this API exports each signal over OTLP. Metrics are also served for pull at /metrics.">
              <Table caption="OpenTelemetry export status">
                <thead><tr><Th>Signal</Th><Th>State</Th></tr></thead>
                <tbody>
                  {signals.map(([label, enabled]) => (
                    <tr key={label}>
                      <Td>{label}</Td>
                      <Td>{enabled === undefined ? <StatusBadge status="unknown" /> : enabled ? <StatusBadge status="exporting" tone="ok" /> : <StatusBadge status="not exporting" tone="unknown" />}</Td>
                    </tr>
                  ))}
                </tbody>
              </Table>
            </Section>
            <Section
              title="Observability files"
              description={<>AIPlex emits OpenTelemetry GenAI conventions (<Code>gen_ai.client.inference.duration</Code>, <Code>gen_ai.client.inference.usage.*</Code>), accepts harness telemetry at <Code>/otlp/v1/{'{logs,metrics,traces}'}</Code> and serves Prometheus metrics at <Code>/metrics</Code>.</>}
            >
              <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
                <Section title="Manifests in the repository" level={3}>
                  <CodeBlock>{`deploy/observability/otel-collector-generic.yaml
deploy/observability/servicemonitor.yaml
deploy/observability/prometheus-rules.yaml
deploy/observability/grafana-dashboard-aiplex.json`}</CodeBlock>
                </Section>
                <Section title="Local quickstart" level={3}>
                  <CodeBlock copyText={OTEL_QUICKSTART} copyLabel="local quickstart">{OTEL_QUICKSTART}</CodeBlock>
                </Section>
              </div>
            </Section>
          </div>
        )}
      </Tabs>
    </Page>
  )
}
