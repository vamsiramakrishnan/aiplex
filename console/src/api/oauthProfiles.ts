import { encodeResourceId, revisionHeader, stringifyJSON } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'

// Delegated OAuth 2.0 client profiles & user OAuth broker sessions.
// Contract: internal/api/identityplex.go & pkg/identityplex/oauth_broker.go.

export interface OAuthProfile {
  id: string
  display_name?: string
  preset?: string
  issuer: string
  authorization_endpoint: string
  token_endpoint: string
  revocation_endpoint?: string
  client_id: string
  /** Name of the tenant secret reference only; never a raw client secret value. */
  client_secret_ref?: string
  scopes?: string[] | null
  redirect_uris: string[] | null
  pkce_required: boolean
  hosted_domain?: string
  access_type_offline?: boolean
}

export interface OAuthProfileRecord {
  id: string
  tenant_id?: string
  kind?: string
  revision: number
  spec: OAuthProfile
}

export interface OAuthAuthorizationStart {
  authorization_url: string
  state: string
  expires_at: string
  redirect_uri: string
}

export interface OAuthSessionStatus {
  profile_id: string
  connected: boolean
  scopes?: string[] | null
  expires_at?: string
  has_refresh_token: boolean
  reason?: string
}

const base = '/api/v1/identity/oauth-profiles'

export async function listOAuthProfiles(): Promise<OAuthProfileRecord[]> {
  const rows = await authenticatedRequest<OAuthProfileRecord[] | null>(base)
  return Array.isArray(rows) ? rows : []
}

export const getOAuthProfile = (id: string) =>
  authenticatedRequest<OAuthProfileRecord>(`${base}/${encodeResourceId(id)}`)

export const putOAuthProfile = (id: string, spec: OAuthProfile, revision: number) =>
  authenticatedRequest<OAuthProfileRecord>(`${base}/${encodeResourceId(id)}`, {
    method: 'PUT',
    headers: { 'If-Match': revisionHeader(revision, false, true) },
    body: stringifyJSON(spec),
  })

export const deleteOAuthProfile = (id: string, revision: number) =>
  authenticatedRequest<void>(`${base}/${encodeResourceId(id)}`, {
    method: 'DELETE',
    headers: { 'If-Match': revisionHeader(revision, true, true) },
  })

export const getOAuthSessionStatus = (id: string) =>
  authenticatedRequest<OAuthSessionStatus>(`${base}/${encodeResourceId(id)}/status`)

export const startOAuthAuthorization = (id: string, redirectUri?: string) =>
  authenticatedRequest<OAuthAuthorizationStart>(`${base}/${encodeResourceId(id)}/authorize`, {
    method: 'POST',
    body: stringifyJSON(redirectUri?.trim() ? { redirect_uri: redirectUri.trim() } : {}),
  })

export const completeOAuthCallback = (id: string, code: string, state: string) =>
  authenticatedRequest<OAuthSessionStatus>(`${base}/${encodeResourceId(id)}/callback`, {
    method: 'POST',
    body: stringifyJSON({ code, state }),
  })

export const revokeOAuthSession = (id: string) =>
  authenticatedRequest<void>(`${base}/${encodeResourceId(id)}/session`, {
    method: 'DELETE',
  })
