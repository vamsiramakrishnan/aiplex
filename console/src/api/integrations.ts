import { authenticatedRequest, type PlatformPosture } from './client'

export interface MDMOption {
  id: string
  label: string
  description: string
}

export interface MDMCatalog {
  mdm_targets: MDMOption[]
  oses: MDMOption[]
  clients: MDMOption[]
}

export interface MDMGuardrails {
  disable_bypass_permissions: boolean
  managed_permissions_only: boolean
  managed_hooks_only: boolean
  managed_mcp_servers_only: boolean
  enable_telemetry: boolean
  include_token_proxy_daemon: boolean
}

export interface MDMRenderRequest {
  access_point_id: string
  base_url?: string
  context_name?: string
  organization?: string
  mdm_target: string
  os: string
  clients: string[]
  default_model?: string
  token_proxy_addr?: string
  guardrails: MDMGuardrails
}

export interface RenderedArtifact {
  path: string
  target_path?: string
  format: string
  description: string
  content: string
}

export interface MDMBundle {
  access_point_id: string
  mdm_target: string
  os: string
  clients: string[]
  artifacts: RenderedArtifact[]
  warnings: string[]
}

export interface EnvoyLiteRequest {
  name?: string
  mode: 'standalone' | 'docker-compose' | 'envoy-gateway'
  listen_port?: number
  admin_port?: number
  aiplex_upstream: string
  authz_mode?: 'aiplex-authz' | 'aiplex-api' | 'none'
  authz_upstream?: string
  enable_iap?: boolean
  iap_audience?: string
  enable_otlp?: boolean
  otlp_endpoint?: string
  access_point_id?: string
  namespace?: string
  gateway_class_name?: string
  require_access_point?: boolean
  external_processing?: {
    upstream: string
    timeout_ms?: number
    max_body_bytes?: number
    response_mode?: 'buffer' | 'passthrough_uninspected'
  }
}

export interface EnvoyLiteBundle {
  name: string
  mode: string
  artifacts: RenderedArtifact[]
  notes: string[]
}

export interface OIDCDiscoveryResult {
  issuer: string
  jwks_uri: string
  authorization_endpoint?: string
  token_endpoint?: string
  algorithms?: string[]
  suggested_preset: string
  preset_reason?: string
  warnings?: string[]
}

export interface WIFSetupIaC {
  preset: string
  terraform?: string
  helm_values?: string
  gcloud?: string
  aws_cli?: string
  azure_cli?: string
}

export interface DiscoverOIDCResponse {
  discovery: OIDCDiscoveryResult
  iac: WIFSetupIaC
}

export interface SubsystemProbe {
  name: string
  healthy: boolean
  status?: string
  detail?: string
}

export interface PlatformPostureResponse {
  posture: PlatformPosture
  tenancy_mode: 'single' | 'multi'
  enabled_modules: string[]
  iap_audience_hint?: string
  public_url?: string
  license: string
  probes: SubsystemProbe[]
}

export interface PriceCatalogEntry {
  provider: string
  model: string
  input_per_mtok?: string
  output_per_mtok?: string
  cache_read_per_mtok?: string
  cache_write_per_mtok?: string
  mode?: string
  notes?: string[]
}

export interface PriceCatalogSearchResponse {
  source: string
  sources: string[]
  providers: string[]
  meta?: { source?: string; captured_at?: string; revision?: string; upstream_url?: string }
  total: number
  entries: PriceCatalogEntry[]
}

export interface PriceCatalogImportResult {
  catalog_id: string
  price_id?: string
  action: 'created' | 'updated' | 'skipped' | 'dry_run' | 'error'
  warnings?: string[]
  error?: string
}

export interface PriceCatalogImportResponse {
  source: string
  dry_run: boolean
  imported: number
  results: PriceCatalogImportResult[]
}

export const getMDMCatalog = () =>
  authenticatedRequest<MDMCatalog>('/api/v1/integrations/mdm/catalog')

export const renderMDMBundle = (req: MDMRenderRequest) =>
  authenticatedRequest<MDMBundle>('/api/v1/integrations/mdm/render', {
    method: 'POST',
    body: JSON.stringify(req),
  })

export const renderEnvoyLiteBundle = (req: EnvoyLiteRequest) =>
  authenticatedRequest<EnvoyLiteBundle>('/api/v1/integrations/envoylite/render', {
    method: 'POST',
    body: JSON.stringify(req),
  })

export const discoverOIDC = (req: { issuer: string; audience?: string; project_or_account?: string; pool_id?: string }) =>
  authenticatedRequest<DiscoverOIDCResponse>('/api/v1/identity/discover', {
    method: 'POST',
    body: JSON.stringify(req),
  })

export const getPlatformPosture = () =>
  authenticatedRequest<PlatformPostureResponse>('/api/v1/platform/posture')

export const searchPriceCatalog = (params: { q?: string; provider?: string; source?: string; limit?: number }) => {
  const qs = new URLSearchParams()
  if (params.q) qs.set('q', params.q)
  if (params.provider) qs.set('provider', params.provider)
  if (params.source) qs.set('source', params.source)
  if (params.limit) qs.set('limit', String(params.limit))
  return authenticatedRequest<PriceCatalogSearchResponse>(`/api/v1/usage/price-catalog${qs.toString() ? `?${qs}` : ''}`)
}

export const importPriceCatalog = (req: {
  source?: string
  ids: string[]
  replace?: boolean
  accept_partial?: boolean
  reasoning_included?: boolean
  dry_run?: boolean
}) =>
  authenticatedRequest<PriceCatalogImportResponse>('/api/v1/usage/price-catalog/import', {
    method: 'POST',
    body: JSON.stringify(req),
  })
