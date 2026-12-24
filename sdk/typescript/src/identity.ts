import {
  asObject,
  decodeError,
  objectList,
  optBoolean,
  optObject,
  optString,
  reqRevision,
  reqString,
  stringList,
  stringMap,
} from "./models.js";
import type { Revision } from "./transport.js";
import type { components } from "./wire.js";

function parseNullableArray<T>(
  value: unknown,
  ctx: string,
  parseItem: (item: unknown) => T,
): T[] {
  if (value === null) return [];
  if (!Array.isArray(value)) {
    throw decodeError(`${ctx}: expected JSON array or null`);
  }
  return value.map(parseItem);
}

// ---------------------------------------------------------------- login & OIDC discovery

export type LoginDiscovery = components["schemas"]["LoginDiscovery"] & { [ext: string]: unknown };
export type OIDCDiscoveryRequest = components["schemas"]["OIDCDiscoveryRequest"];
export type OIDCDiscoveryResult = components["schemas"]["OIDCDiscoveryResult"] & { [ext: string]: unknown };
export type OIDCDiscoveryResponse = components["schemas"]["OIDCDiscoveryResponse"] & { [ext: string]: unknown };

export function parseLoginDiscovery(value: unknown): LoginDiscovery {
  const ctx = "LoginDiscovery";
  const obj = asObject(value, ctx);
  reqString(obj, "tenant", ctx);
  if (typeof obj["hydra_enabled"] !== "boolean") {
    throw decodeError(`${ctx}.hydra_enabled: expected boolean`);
  }
  if (!Array.isArray(obj["providers"])) {
    throw decodeError(`${ctx}.providers: expected array`);
  }
  return obj as LoginDiscovery;
}

export function parseOIDCDiscoveryResponse(value: unknown): OIDCDiscoveryResponse {
  const ctx = "OIDCDiscoveryResponse";
  const obj = asObject(value, ctx);
  const discovery = optObject(obj, "discovery", ctx);
  if (!discovery) throw decodeError(`${ctx}.discovery: expected object`);
  reqString(discovery, "issuer", `${ctx}.discovery`);
  reqString(discovery, "jwks_uri", `${ctx}.discovery`);
  const iac = optObject(obj, "iac", ctx);
  if (!iac) throw decodeError(`${ctx}.iac: expected object`);
  return obj as OIDCDiscoveryResponse;
}

// ---------------------------------------------------------------- OAuth profiles & flows

export type OAuthProfileSpec = components["schemas"]["OAuthProfile"] & { [ext: string]: unknown };
export type OAuthAuthorizationStartRequest = components["schemas"]["OAuthAuthorizationStartRequest"];
export type OAuthAuthorizationCallbackRequest = components["schemas"]["OAuthAuthorizationCallbackRequest"];

export interface OAuthProfileRecord {
  id: string;
  tenantId: string | null;
  kind: string | null;
  revision: Revision;
  spec: OAuthProfileSpec;
  raw: Record<string, unknown>;
}

export interface OAuthAuthorizationStart {
  authorizationUrl: string;
  state: string;
  expiresAt: string;
  redirectUri: string;
  raw: Record<string, unknown>;
}

export interface OAuthSessionStatus {
  profileId: string;
  connected: boolean;
  scopes: string[];
  expiresAt: string | null;
  hasRefreshToken: boolean;
  /** Why the session is not connected, or null. */
  reason: string | null;
  raw: Record<string, unknown>;
}

export function parseOAuthProfileRecord(value: unknown): OAuthProfileRecord {
  const ctx = "OAuthProfileRecord";
  const obj = asObject(value, ctx);
  const spec = optObject(obj, "spec", ctx);
  if (!spec) throw decodeError(`${ctx}.spec: expected object`);
  return {
    id: reqString(obj, "id", ctx),
    tenantId: optString(obj, "tenant_id", ctx),
    kind: optString(obj, "kind", ctx),
    revision: reqRevision(obj, "revision", ctx),
    spec: spec as OAuthProfileSpec,
    raw: obj,
  };
}

export function parseOAuthProfileList(value: unknown): OAuthProfileRecord[] {
  return parseNullableArray(value, "OAuthProfileList", parseOAuthProfileRecord);
}

export function parseOAuthAuthorizationStart(value: unknown): OAuthAuthorizationStart {
  const ctx = "OAuthAuthorizationStart";
  const obj = asObject(value, ctx);
  return {
    authorizationUrl: reqString(obj, "authorization_url", ctx),
    state: reqString(obj, "state", ctx),
    expiresAt: reqString(obj, "expires_at", ctx),
    redirectUri: reqString(obj, "redirect_uri", ctx),
    raw: obj,
  };
}

export function parseOAuthSessionStatus(value: unknown): OAuthSessionStatus {
  const ctx = "OAuthSessionStatus";
  const obj = asObject(value, ctx);
  const connected = optBoolean(obj, "connected", ctx);
  const hasRefreshToken = optBoolean(obj, "has_refresh_token", ctx);
  if (connected === null || hasRefreshToken === null) {
    throw decodeError(`${ctx}: connected and has_refresh_token must be booleans`);
  }
  return {
    profileId: reqString(obj, "profile_id", ctx),
    connected,
    scopes: stringList(obj, "scopes", ctx),
    expiresAt: optString(obj, "expires_at", ctx),
    hasRefreshToken,
    reason: optString(obj, "reason", ctx),
    raw: obj,
  };
}

// ---------------------------------------------------------------- user identity providers (H12/H17)

export type UserIdentityPresetCatalog = components["schemas"]["UserIdentityPresetCatalog"] & { [ext: string]: unknown };
export type UserProviderRequest = components["schemas"]["UserProviderRequest"] & { [ext: string]: unknown };
export type UserVerifyRequest = components["schemas"]["UserVerifyRequest"];
export type UserVerifyResponse = components["schemas"]["UserVerifyResponse"] & { [ext: string]: unknown };
export type UserIdentityPlan = components["schemas"]["UserIdentityPlan"] & { [ext: string]: unknown };
export type InvalidateRequest = components["schemas"]["InvalidateRequest"];
export type InvalidateResponse = components["schemas"]["InvalidateResponse"] & { [ext: string]: unknown };

export interface UserProviderView {
  id: string;
  preset: string;
  inputs: Record<string, string>;
  displayName: string | null;
  disabled: boolean;
  poolId: string | null;
  login: Record<string, unknown> | null;
  issuer: string;
  jwksUrl: string;
  audience: string;
  subjectClaim: string;
  requiredClaims: Record<string, string>;
  groupsFrom: string;
  groupClaim: string | null;
  clientClaim: string | null;
  clientIds: string[];
  directory: Record<string, unknown> | null;
  extraClaims: Record<string, string>;
  revision: Revision;
  principalPool: string;
  shadowedBy: Record<string, unknown> | null;
  warnings: string[];
  raw: Record<string, unknown>;
}

export function parseUserIdentityPresetCatalog(value: unknown): UserIdentityPresetCatalog {
  const ctx = "UserIdentityPresetCatalog";
  const obj = asObject(value, ctx);
  if (!Array.isArray(obj["presets"])) throw decodeError(`${ctx}.presets: expected array`);
  if (typeof obj["live_authentication"] !== "boolean") {
    throw decodeError(`${ctx}.live_authentication: expected boolean`);
  }
  return obj as UserIdentityPresetCatalog;
}

export function parseUserProviderView(value: unknown): UserProviderView {
  const ctx = "UserProviderView";
  const obj = asObject(value, ctx);
  const disabled = optBoolean(obj, "disabled", ctx);
  if (disabled === null) throw decodeError(`${ctx}.disabled: expected boolean`);
  return {
    id: reqString(obj, "id", ctx),
    preset: reqString(obj, "preset", ctx),
    inputs: stringMap(obj, "inputs", ctx),
    displayName: optString(obj, "display_name", ctx),
    disabled,
    poolId: optString(obj, "pool_id", ctx),
    login: optObject(obj, "login", ctx),
    issuer: reqString(obj, "issuer", ctx),
    jwksUrl: reqString(obj, "jwks_url", ctx),
    audience: reqString(obj, "audience", ctx),
    subjectClaim: reqString(obj, "subject_claim", ctx),
    requiredClaims: stringMap(obj, "required_claims", ctx),
    groupsFrom: reqString(obj, "groups_from", ctx),
    groupClaim: optString(obj, "group_claim", ctx),
    clientClaim: optString(obj, "client_claim", ctx),
    clientIds: stringList(obj, "client_ids", ctx),
    directory: optObject(obj, "directory", ctx),
    extraClaims: stringMap(obj, "extra_claims", ctx),
    revision: reqRevision(obj, "revision", ctx),
    principalPool: reqString(obj, "principal_pool", ctx),
    shadowedBy: optObject(obj, "shadowed_by", ctx),
    warnings: stringList(obj, "warnings", ctx),
    raw: obj,
  };
}

export function parseUserProviderViewList(value: unknown): UserProviderView[] {
  return parseNullableArray(value, "UserProviderViewList", parseUserProviderView);
}

export function parseUserVerifyResponse(value: unknown): UserVerifyResponse {
  const ctx = "UserVerifyResponse";
  const obj = asObject(value, ctx);
  if (typeof obj["valid"] !== "boolean") throw decodeError(`${ctx}.valid: expected boolean`);
  objectList(obj, "checks", ctx);
  return obj as UserVerifyResponse;
}

export function parseUserIdentityPlan(value: unknown): UserIdentityPlan {
  const ctx = "UserIdentityPlan";
  const obj = asObject(value, ctx);
  reqString(obj, "provider", ctx);
  reqString(obj, "issuer", ctx);
  return obj as UserIdentityPlan;
}

export function parseInvalidateResponse(value: unknown): InvalidateResponse {
  const ctx = "InvalidateResponse";
  const obj = asObject(value, ctx);
  reqString(obj, "principal_id", ctx);
  reqString(obj, "not_before", ctx);
  reqString(obj, "scope", ctx);
  return obj as InvalidateResponse;
}

// ---------------------------------------------------------------- agent identity federation

export type AgentIdentityPresetCatalog = components["schemas"]["AgentIdentityPresetCatalog"] & { [ext: string]: unknown };
export type AgentBindingRequest = components["schemas"]["AgentBindingRequest"] & { [ext: string]: unknown };
export type AgentVerifyRequest = components["schemas"]["AgentVerifyRequest"];
export type AgentVerifyResponse = components["schemas"]["AgentVerifyResponse"] & { [ext: string]: unknown };
export type AgentIdentityPlan = components["schemas"]["AgentIdentityPlan"] & { [ext: string]: unknown };

export interface BindingView {
  id: string;
  clientId: string;
  preset: string;
  inputs: Record<string, string>;
  displayName: string | null;
  disabled: boolean;
  issuer: string;
  jwksUrl: string;
  audience: string;
  subjectClaim: string;
  subject: string;
  requiredClaims: Record<string, string>;
  extraClaims: Record<string, string>;
  revision: Revision;
  principalId: string;
  actorId: string | null;
  warnings: string[];
  raw: Record<string, unknown>;
}

export function parseAgentIdentityPresetCatalog(value: unknown): AgentIdentityPresetCatalog {
  const ctx = "AgentIdentityPresetCatalog";
  const obj = asObject(value, ctx);
  if (!Array.isArray(obj["presets"])) throw decodeError(`${ctx}.presets: expected array`);
  if (typeof obj["live_authentication"] !== "boolean") {
    throw decodeError(`${ctx}.live_authentication: expected boolean`);
  }
  return obj as AgentIdentityPresetCatalog;
}

export function parseBindingView(value: unknown): BindingView {
  const ctx = "BindingView";
  const obj = asObject(value, ctx);
  const disabled = optBoolean(obj, "disabled", ctx);
  if (disabled === null) throw decodeError(`${ctx}.disabled: expected boolean`);
  return {
    id: reqString(obj, "id", ctx),
    clientId: reqString(obj, "client_id", ctx),
    preset: reqString(obj, "preset", ctx),
    inputs: stringMap(obj, "inputs", ctx),
    displayName: optString(obj, "display_name", ctx),
    disabled,
    issuer: reqString(obj, "issuer", ctx),
    jwksUrl: reqString(obj, "jwks_url", ctx),
    audience: reqString(obj, "audience", ctx),
    subjectClaim: reqString(obj, "subject_claim", ctx),
    subject: reqString(obj, "subject", ctx),
    requiredClaims: stringMap(obj, "required_claims", ctx),
    extraClaims: stringMap(obj, "extra_claims", ctx),
    revision: reqRevision(obj, "revision", ctx),
    principalId: reqString(obj, "principal_id", ctx),
    actorId: optString(obj, "actor_id", ctx),
    warnings: stringList(obj, "warnings", ctx),
    raw: obj,
  };
}

export function parseBindingViewList(value: unknown): BindingView[] {
  return parseNullableArray(value, "BindingViewList", parseBindingView);
}

export function parseAgentVerifyResponse(value: unknown): AgentVerifyResponse {
  const ctx = "AgentVerifyResponse";
  const obj = asObject(value, ctx);
  if (typeof obj["valid"] !== "boolean") throw decodeError(`${ctx}.valid: expected boolean`);
  objectList(obj, "checks", ctx);
  return obj as AgentVerifyResponse;
}

export function parseAgentIdentityPlan(value: unknown): AgentIdentityPlan {
  const ctx = "AgentIdentityPlan";
  const obj = asObject(value, ctx);
  reqString(obj, "binding", ctx);
  reqString(obj, "issuer", ctx);
  return obj as AgentIdentityPlan;
}
