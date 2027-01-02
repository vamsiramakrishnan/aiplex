import { assertCanonicalSpecification, foldWireKey } from './wire-guards.js';
import type { CapabilityList } from "./wire.js";
import { AiplexError } from "./errors.js";
import type { Revision } from "./transport.js";

export type { Revision };

export const PLANES = ["llmplex", "mcplex", "a2aplex", "skillsplex", "memplex"] as const;
export type Plane = (typeof PLANES)[number];

export const MODULE_PLANES = [
  "llmplex",
  "mcplex",
  "a2aplex",
  "skillsplex",
  "quotaplex",
  "identityplex",
  "clientplex",
] as const;
export type ModulePlane = (typeof MODULE_PLANES)[number];

export const MARKETPLACE_PLANES = ["skill", "tool", "agent", "model", "memory"] as const;
export type MarketplacePlane = (typeof MARKETPLACE_PLANES)[number];

export type ProbeStatus = "healthy" | "unhealthy" | "not_checked";

function decodeError(message: string): AiplexError {
  return new AiplexError({
    statusCode: null,
    code: "decode_error",
    message,
  });
}

function asObject(value: unknown, context: string): Record<string, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value)) {
    throw decodeError(`${context}: expected JSON object`);
  }
  return value as Record<string, unknown>;
}

function optObject(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): Record<string, unknown> | null {
  const val = obj[key];
  if (val === undefined || val === null) {
    return null;
  }
  return asObject(val, `${context}.${key}`);
}

function optString(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): string | null {
  const val = obj[key];
  if (val === undefined || val === null) {
    return null;
  }
  if (typeof val !== "string") {
    throw decodeError(`${context}.${key}: expected string`);
  }
  return val;
}

function reqString(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): string {
  const val = obj[key];
  if (typeof val !== "string") {
    throw decodeError(`${context}.${key}: expected string`);
  }
  return val;
}

function optBoolean(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): boolean | null {
  const val = obj[key];
  if (val === undefined || val === null) {
    return null;
  }
  if (typeof val !== "boolean") {
    throw decodeError(`${context}.${key}: expected boolean`);
  }
  return val;
}

function optNumber(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): number | null {
  const val = obj[key];
  if (val === undefined || val === null) {
    return null;
  }
  if (typeof val !== "number" || !Number.isFinite(val)) {
    throw decodeError(`${context}.${key}: expected number`);
  }
  return val;
}

function optInt(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): number | null {
  const val = obj[key];
  if (val === undefined || val === null) {
    return null;
  }
  if (typeof val !== "number" || !Number.isSafeInteger(val)) {
    throw decodeError(`${context}.${key}: expected safe integer`);
  }
  return val;
}

function reqInt(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): number {
  const val = obj[key];
  if (typeof val !== "number" || !Number.isSafeInteger(val)) {
    throw decodeError(`${context}.${key}: expected safe integer`);
  }
  return val;
}

const MAX_INT64 = 9223372036854775807n;

export function optRevision(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): Revision | null {
  const val = obj[key];
  if (val === undefined || val === null) {
    return null;
  }
  if (typeof val === "number") {
    if (!Number.isSafeInteger(val) || val < 0) {
      throw decodeError(`${context}.${key}: expected non-negative revision`);
    }
    return val;
  }
  if (typeof val === "bigint") {
    if (val < 0n || val > MAX_INT64) {
      throw decodeError(`${context}.${key}: revision out of int64 range`);
    }
    return val;
  }
  throw decodeError(`${context}.${key}: expected revision integer`);
}

export function reqRevision(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): Revision {
  const val = optRevision(obj, key, context);
  if (val === null) {
    throw decodeError(`${context}.${key}: expected revision integer`);
  }
  return val;
}

function stringList(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): string[] {
  const val = obj[key];
  if (val === undefined || val === null) {
    return [];
  }
  if (!Array.isArray(val)) {
    throw decodeError(`${context}.${key}: expected array`);
  }
  const out: string[] = [];
  for (let i = 0; i < val.length; i++) {
    const item = val[i];
    if (typeof item !== "string") {
      throw decodeError(`${context}.${key}[${i}]: expected string`);
    }
    out.push(item);
  }
  return out;
}

function objectList(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): Record<string, unknown>[] {
  const val = obj[key];
  if (val === undefined || val === null) {
    return [];
  }
  if (!Array.isArray(val)) {
    throw decodeError(`${context}.${key}: expected array`);
  }
  return val.map((item, idx) => asObject(item, `${context}.${key}[${idx}]`));
}

function stringMap(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): Record<string, string> {
  const val = obj[key];
  if (val === undefined || val === null) {
    return {};
  }
  const rec = asObject(val, `${context}.${key}`);
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(rec)) {
    if (v === null || v === undefined) {
      continue;
    }
    if (typeof v !== "string") {
      throw decodeError(`${context}.${key}.${k}: expected string`);
    }
    out[k] = v;
  }
  return out;
}

function nullableStringMap(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): Record<string, string | null> {
  const val = obj[key];
  if (val === undefined || val === null) {
    return {};
  }
  const rec = asObject(val, `${context}.${key}`);
  const out: Record<string, string | null> = {};
  for (const [k, v] of Object.entries(rec)) {
    if (v === null || v === undefined) {
      out[k] = null;
    } else if (typeof v === "string") {
      out[k] = v;
    } else if (typeof v === "number" || typeof v === "boolean") {
      out[k] = String(v);
    } else {
      throw decodeError(`${context}.${key}.${k}: expected string or null`);
    }
  }
  return out;
}

function intMap(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): Record<string, number> {
  const val = obj[key];
  if (val === undefined || val === null) {
    return {};
  }
  const rec = asObject(val, `${context}.${key}`);
  const out: Record<string, number> = {};
  for (const [k, v] of Object.entries(rec)) {
    if (v === null || v === undefined) {
      continue;
    }
    if (typeof v !== "number" || !Number.isInteger(v)) {
      throw decodeError(`${context}.${key}.${k}: expected safe integer`);
    }
    out[k] = v;
  }
  return out;
}

/**
 * Formats a minor-unit integer string at a given decimal scale into a decimal string using BigInt.
 * Never uses floating-point arithmetic.
 */
export function formatMinorDecimal(amountMinor: string, scale: number): string {
  const trimmed = amountMinor.trim();
  if (!/^-?\d+$/.test(trimmed)) {
    throw decodeError(`cost.amount: invalid integer string "${amountMinor}"`);
  }
  if (!Number.isInteger(scale) || scale < 0) {
    throw decodeError(`cost.scale: invalid scale ${scale}`);
  }
  const big = BigInt(trimmed);
  const negative = big < 0n;
  const absStr = (negative ? -big : big).toString(10);
  if (scale === 0) {
    return (negative ? "-" : "") + absStr;
  }
  const padded = absStr.padStart(scale + 1, "0");
  const splitIdx = padded.length - scale;
  const whole = padded.slice(0, splitIdx);
  const frac = padded.slice(splitIdx);
  return `${negative ? "-" : ""}${whole}.${frac}`;
}

/**
 * Authenticated caller identity from `/api/v1/iam/whoami`.
 *
 * `principalId` is the canonical identifier; `email`, `displayName` and
 * `subject` are labels of it. In a delegated call `principalId` is the subject
 * on whose behalf the call is made and `actorId` / `actorSubject` name the
 * delegated actor doing the calling. `authorizedParty` is the OAuth client the
 * token was issued to (its `azp` claim). {@link parseIdentity} sets these to
 * `null` when the server did not report them. `raw` keeps every field the
 * server sent.
 */
export interface Identity {
  principalId: string | null;
  subject: string | null;
  email: string | null;
  displayName: string | null;
  groups: string[];
  groupsKnown?: boolean | null;
  domain: string | null;
  provider: string | null;
  poolId: string | null;
  isWorkforce: boolean | null;
  actorId?: string | null;
  actorSubject?: string | null;
  authorizedParty?: string | null;
  raw: Record<string, unknown>;
}

/**
 * Parses an {@link Identity} object.
 */
export function parseIdentity(value: unknown): Identity {
  const obj = asObject(value, "Identity");
  return {
    principalId: optString(obj, "principal_id", "Identity"),
    subject: optString(obj, "subject", "Identity"),
    email: optString(obj, "email", "Identity"),
    displayName: optString(obj, "display_name", "Identity"),
    groups: stringList(obj, "groups", "Identity"),
    groupsKnown: optBoolean(obj, "groups_known", "Identity"),
    domain: optString(obj, "domain", "Identity"),
    provider: optString(obj, "provider", "Identity"),
    poolId: optString(obj, "pool_id", "Identity"),
    isWorkforce: optBoolean(obj, "is_workforce", "Identity"),
    actorId: optString(obj, "actor_id", "Identity"),
    actorSubject: optString(obj, "actor_subject", "Identity"),
    authorizedParty: optString(obj, "authorized_party", "Identity"),
    raw: obj,
  };
}

/**
 * Response from `GET /api/v1/iam/whoami`.
 *
 * `tenantId` is `null` when the server did not report a tenant for the
 * request (it could not resolve one, or it predates the field): unknown, not
 * "no tenant". `homeTenant` is the deployment's home tenant and `tenancyMode`
 * is `"single"` or `"multi"`, or `null` when the API could not establish the
 * mode (unknown, not single-tenant). {@link parseWhoami} sets the optional
 * members to `null` (or `[]` for `manualScopes`) when the server left them
 * out. `raw` keeps every field the server sent.
 */
export interface Whoami {
  configurationRevision: Revision | null;
  identity: Identity | null;
  roles: string[];
  scopes: string[];
  groupScopes: string[];
  matchedBindings: string[];
  manualScopes?: string[];
  tenantId?: string | null;
  tenantUnresolvedReason?: string | null;
  homeTenant?: string | null;
  tokenExpiresAt?: string | null;
  tenancyMode?: string | null;
  deploymentScoped?: boolean | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link Whoami} response.
 */
export function parseWhoami(value: unknown): Whoami {
  const obj = asObject(value, "Whoami");
  const idRaw = optObject(obj, "identity", "Whoami");
  return {
    configurationRevision: optRevision(obj, "configuration_revision", "Whoami"),
    identity: idRaw !== null ? parseIdentity(idRaw) : null,
    roles: stringList(obj, "roles", "Whoami"),
    scopes: stringList(obj, "scopes", "Whoami"),
    groupScopes: stringList(obj, "group_scopes", "Whoami"),
    matchedBindings: stringList(obj, "matched_bindings", "Whoami"),
    manualScopes: stringList(obj, "manual_scopes", "Whoami"),
    tenantId: optString(obj, "tenant_id", "Whoami"),
    tenantUnresolvedReason: optString(obj, "tenant_unresolved_reason", "Whoami"),
    homeTenant: optString(obj, "home_tenant", "Whoami"),
    tokenExpiresAt: optString(obj, "token_expires_at", "Whoami"),
    tenancyMode: optString(obj, "tenancy_mode", "Whoami"),
    deploymentScoped: optBoolean(obj, "deployment_scoped", "Whoami"),
    raw: obj,
  };
}

// These canonical sets are checked against the server-derived wire schema.
const BACKEND_KEYS = new Set(["surface_ref", "native_model", "bridge", "weight", "priority"]);
const CACHE_KEYS = new Set(["ttl", "scope", "max_entry_bytes"]);
const MODEL_CAPABILITIES_KEYS = new Set([
  "input_token_limit",
  "output_token_limit",
  "thinking_supported",
  "default_tier",
]);
const MODEL_KEYS = new Set([
  "name", "surface_ref", "native_model", "bridge", "backends", "routing", "cache", "capabilities",
]);
const BROWSER_POLICY_KEYS = new Set(["allowed_origins", "allow_credentials", "max_age_seconds"]);
const TOOL_KEYS = new Set(["connection_ref", "expose", "rules"]);
const SKILL_KEYS = new Set(["instance_ref"]);
const AGENT_KEYS = new Set(["name", "connection_ref"]);
const ACCESS_POINT_KEYS = new Set([
  "id", "display_name", "caller_kinds", "subjects", "models", "tools", "skills", "agents", "memory_namespaces", "qos",
  "min_skill_trust_tier", "min_agent_trust_tier", "skill_rules", "agent_rules", "project", "labels",
  "telemetry_ack_verbs", "max_telemetry_body_bytes", "browser_policy",
]);

function checkWireKeys(obj: Record<string, unknown>, keys: ReadonlySet<string>): void {
  for (const key of Object.keys(obj)) {
    if (!keys.has(key) && keys.has(foldWireKey(key))) {
      throw decodeError(`field '${key}' must use canonical spelling '${foldWireKey(key)}'`);
    }
  }
}

/** Keep only unknown extensions from raw; never restore old canonical policy. */
function wireObject(raw: Record<string, unknown> | undefined, keys: ReadonlySet<string>, values: Record<string, unknown>): Record<string, unknown> {
  const entries = Object.entries(raw ?? {}).filter(([key]) => !keys.has(foldWireKey(key)));
  const out: Record<string, unknown> = structuredClone(Object.fromEntries(entries));
  for (const [key, value] of Object.entries(values)) {
    if (value !== null && value !== undefined) out[key] = structuredClone(value);
    else if (raw && Object.hasOwn(raw, key) && raw[key] === null) out[key] = null;
  }
  return out;
}

function wireList(raw: Record<string, unknown> | undefined, key: string, values: unknown[] | undefined): unknown[] | undefined {
  return values && (values.length > 0 || (raw && Object.hasOwn(raw, key) && raw[key] !== null)) ? values : undefined;
}

/** One backend of a routed access-point model. */
export interface RoutingBackend {
  surfaceRef: string | null;
  nativeModel: string | null;
  bridge?: string | null;
  weight?: number | null;
  priority?: number | null;
  raw?: Record<string, unknown>;
}

export function parseRoutingBackend(value: unknown): RoutingBackend {
  const obj = asObject(value, "RoutingBackend");
  checkWireKeys(obj, BACKEND_KEYS);
  return {
    surfaceRef: optString(obj, "surface_ref", "RoutingBackend"),
    nativeModel: optString(obj, "native_model", "RoutingBackend"),
    bridge: optString(obj, "bridge", "RoutingBackend"),
    weight: optInt(obj, "weight", "RoutingBackend"), priority: optInt(obj, "priority", "RoutingBackend"),
    raw: structuredClone(obj),
  };
}

function toWireRoutingBackend(b: RoutingBackend): Record<string, unknown> {
  return wireObject(b.raw, BACKEND_KEYS, { surface_ref: b.surfaceRef, native_model: b.nativeModel, bridge: b.bridge, weight: b.weight, priority: b.priority });
}

/** Exact-match response cache (off unless present). */
export interface ResponseCacheConfig {
  ttl: string | null;
  scope?: string | null;
  maxEntryBytes?: number | null;
  raw?: Record<string, unknown>;
}

/** Opt-in CORS and browser access rules attached to an access point. */
export interface AccessPointBrowserPolicy {
  allowedOrigins?: string[];
  allowCredentials?: boolean | null;
  maxAgeSeconds?: number | null;
  raw?: Record<string, unknown>;
}

export function parseAccessPointBrowserPolicy(value: unknown): AccessPointBrowserPolicy {
  const obj = asObject(value, "AccessPointBrowserPolicy");
  checkWireKeys(obj, BROWSER_POLICY_KEYS);
  return {
    allowedOrigins: stringList(obj, "allowed_origins", "AccessPointBrowserPolicy"),
    allowCredentials: optBoolean(obj, "allow_credentials", "AccessPointBrowserPolicy"),
    maxAgeSeconds: optInt(obj, "max_age_seconds", "AccessPointBrowserPolicy"),
    raw: structuredClone(obj),
  };
}

/** Optional model capability metadata surfaced on an access point model. */
export interface AccessPointModelCapabilities {
  input_token_limit?: number;
  output_token_limit?: number;
  thinking_supported?: boolean;
  default_tier?: string;
  [ext: string]: unknown;
}

/** A named single-backend or routed model, including opaque extensions. */
export interface AccessPointModel {
  name: string | null;
  surfaceRef: string | null;
  nativeModel: string | null;
  bridge?: string | null;
  backends?: RoutingBackend[];
  routing?: Record<string, unknown> | null;
  cache?: ResponseCacheConfig | null;
  capabilities?: AccessPointModelCapabilities | null;
  raw?: Record<string, unknown>;
}

export function parseAccessPointModel(value: unknown): AccessPointModel {
  const obj = asObject(value, "AccessPointModel");
  checkWireKeys(obj, MODEL_KEYS);
  const cache = optObject(obj, "cache", "AccessPointModel");
  if (cache) checkWireKeys(cache, CACHE_KEYS);
  const capabilities = optObject(obj, "capabilities", "AccessPointModel");
  if (capabilities) {
    checkWireKeys(capabilities, MODEL_CAPABILITIES_KEYS);
    optInt(capabilities, "input_token_limit", "AccessPointModel.capabilities");
    optInt(capabilities, "output_token_limit", "AccessPointModel.capabilities");
    optBoolean(capabilities, "thinking_supported", "AccessPointModel.capabilities");
    optString(capabilities, "default_tier", "AccessPointModel.capabilities");
  }
  return {
    name: optString(obj, "name", "AccessPointModel"), surfaceRef: optString(obj, "surface_ref", "AccessPointModel"),
    nativeModel: optString(obj, "native_model", "AccessPointModel"),
    bridge: optString(obj, "bridge", "AccessPointModel"),
    backends: objectList(obj, "backends", "AccessPointModel").map(parseRoutingBackend),
    routing: structuredClone(optObject(obj, "routing", "AccessPointModel")),
    cache: cache ? { ttl: optString(cache, "ttl", "cache"), scope: optString(cache, "scope", "cache"),
      maxEntryBytes: optInt(cache, "max_entry_bytes", "cache"), raw: structuredClone(cache) } : null,
    capabilities: capabilities ? (structuredClone(capabilities) as AccessPointModelCapabilities) : null,
    raw: structuredClone(obj),
  };
}

/** Tool connection and additional access-point restrictions. */
export interface AccessPointTool {
  connectionRef: string;
  expose: string[];
  rules?: Record<string, unknown>[];
  raw?: Record<string, unknown>;
}

export function parseAccessPointTool(value: unknown): AccessPointTool {
  const obj = asObject(value, "AccessPointTool");
  checkWireKeys(obj, TOOL_KEYS);
  return { connectionRef: reqString(obj, "connection_ref", "AccessPointTool"), expose: stringList(obj, "expose", "AccessPointTool"),
    rules: structuredClone(objectList(obj, "rules", "AccessPointTool")), raw: structuredClone(obj) };
}

export interface AccessPointSkill {
  instanceRef: string | null;
  raw?: Record<string, unknown>;
}

export function parseAccessPointSkill(value: unknown): AccessPointSkill {
  const obj = asObject(value, "AccessPointSkill");
  checkWireKeys(obj, SKILL_KEYS);
  return { instanceRef: optString(obj, "instance_ref", "AccessPointSkill"), raw: structuredClone(obj) };
}

/** Saved native agent exposed under a client-facing name. */
export interface AccessPointAgent {
  name: string;
  connectionRef: string;
  raw?: Record<string, unknown>;
}

export function parseAccessPointAgent(value: unknown): AccessPointAgent {
  const obj = asObject(value, "AccessPointAgent");
  checkWireKeys(obj, AGENT_KEYS);
  return { name: reqString(obj, "name", "AccessPointAgent"), connectionRef: reqString(obj, "connection_ref", "AccessPointAgent"), raw: structuredClone(obj) };
}

/** Full replaceable specification. Explicit typed values always override raw. */
export interface AccessPointSpec {
  id: string;
  displayName: string | null;
  callerKinds: string[];
  subjects: Record<string, unknown> | null;
  models: AccessPointModel[];
  tools: AccessPointTool[];
  skills: AccessPointSkill[];
  qos: Record<string, unknown> | null;
  agents?: AccessPointAgent[];
  memoryNamespaces?: string[];
  minSkillTrustTier?: string | null;
  minAgentTrustTier?: string | null;
  skillRules?: Record<string, unknown>[];
  agentRules?: Record<string, unknown>[];
  project?: string | null;
  labels?: Record<string, string> | null;
  /** Empty, null and omission use the server's configured default verbs. */
  telemetryAckVerbs?: string[] | null;
  maxTelemetryBodyBytes?: number | null;
  browserPolicy?: AccessPointBrowserPolicy | null;
  raw?: Record<string, unknown>;
}

export function parseAccessPointSpec(value: unknown): AccessPointSpec {
  const obj = asObject(value, "AccessPointSpec");
  assertCanonicalSpecification('AccessPoint', obj);
  checkWireKeys(obj, ACCESS_POINT_KEYS);
  const browserPolicy = optObject(obj, "browser_policy", "AccessPointSpec");
  return {
    id: reqString(obj, "id", "AccessPointSpec"), displayName: optString(obj, "display_name", "AccessPointSpec"),
    callerKinds: stringList(obj, "caller_kinds", "AccessPointSpec"), subjects: structuredClone(optObject(obj, "subjects", "AccessPointSpec")),
    models: objectList(obj, "models", "AccessPointSpec").map(parseAccessPointModel),
    tools: objectList(obj, "tools", "AccessPointSpec").map(parseAccessPointTool),
    skills: objectList(obj, "skills", "AccessPointSpec").map(parseAccessPointSkill),
    agents: objectList(obj, "agents", "AccessPointSpec").map(parseAccessPointAgent),
    memoryNamespaces: stringList(obj, "memory_namespaces", "AccessPointSpec"),
    minSkillTrustTier: optString(obj, "min_skill_trust_tier", "AccessPointSpec"),
    minAgentTrustTier: optString(obj, "min_agent_trust_tier", "AccessPointSpec"),
    skillRules: structuredClone(objectList(obj, "skill_rules", "AccessPointSpec")),
    agentRules: structuredClone(objectList(obj, "agent_rules", "AccessPointSpec")),
    qos: structuredClone(optObject(obj, "qos", "AccessPointSpec")), project: optString(obj, "project", "AccessPointSpec"),
    labels: obj["labels"] == null ? null : stringMap(obj, "labels", "AccessPointSpec"),
    telemetryAckVerbs: obj["telemetry_ack_verbs"] == null ? null : stringList(obj, "telemetry_ack_verbs", "AccessPointSpec"),
    maxTelemetryBodyBytes: optInt(obj, "max_telemetry_body_bytes", "AccessPointSpec"),
    browserPolicy: browserPolicy ? parseAccessPointBrowserPolicy(browserPolicy) : null,
    raw: structuredClone(obj),
  };
}

/** Full replacement, preserving extensions without restoring cleared policy. */
export function toWireAccessPointSpec(spec: AccessPointSpec): Record<string, unknown> {
  const models = spec.models?.map((m) => wireObject(m.raw, MODEL_KEYS, {
    name: m.name, surface_ref: m.surfaceRef, native_model: m.nativeModel, bridge: m.bridge,
    backends: wireList(m.raw, "backends", m.backends?.map(toWireRoutingBackend)), routing: m.routing,
    cache: m.cache ? wireObject(m.cache.raw, CACHE_KEYS, { ttl: m.cache.ttl, scope: m.cache.scope, max_entry_bytes: m.cache.maxEntryBytes }) : null,
    capabilities: m.capabilities ?? null,
  }));
  const tools = spec.tools?.map((t) => wireObject(t.raw, TOOL_KEYS, {
    connection_ref: t.connectionRef, expose: wireList(t.raw, "expose", t.expose), rules: wireList(t.raw, "rules", t.rules),
  }));
  const skills = spec.skills?.map((s) => wireObject(s.raw, SKILL_KEYS, { instance_ref: s.instanceRef }));
  const agents = spec.agents?.map((a) => wireObject(a.raw, AGENT_KEYS, { name: a.name, connection_ref: a.connectionRef }));
  const result = wireObject(spec.raw, ACCESS_POINT_KEYS, {
    id: spec.id, display_name: spec.displayName, caller_kinds: spec.callerKinds, subjects: spec.subjects,
    models: wireList(spec.raw, "models", models), tools: wireList(spec.raw, "tools", tools),
    skills: wireList(spec.raw, "skills", skills), agents: wireList(spec.raw, "agents", agents),
    memory_namespaces: wireList(spec.raw, "memory_namespaces", spec.memoryNamespaces),
    min_skill_trust_tier: spec.minSkillTrustTier, min_agent_trust_tier: spec.minAgentTrustTier,
    skill_rules: wireList(spec.raw, "skill_rules", spec.skillRules), agent_rules: wireList(spec.raw, "agent_rules", spec.agentRules),
    qos: spec.qos, project: spec.project, labels: spec.labels,
    telemetry_ack_verbs: spec.telemetryAckVerbs, max_telemetry_body_bytes: spec.maxTelemetryBodyBytes,
    browser_policy: spec.browserPolicy
      ? wireObject(spec.browserPolicy.raw, BROWSER_POLICY_KEYS, {
          allowed_origins: wireList(spec.browserPolicy.raw, "allowed_origins", spec.browserPolicy.allowedOrigins),
          allow_credentials: spec.browserPolicy.allowCredentials,
          max_age_seconds: spec.browserPolicy.maxAgeSeconds,
        })
      : spec.browserPolicy,
  });
  assertCanonicalSpecification('AccessPoint', result);
  return result;
}

/**
 * Stored access point resource record with optimistic-concurrency revision.
 */
export interface AccessPointRecord {
  tenantId: string | null;
  kind: string | null;
  id: string;
  revision: Revision;
  spec: AccessPointSpec;
  raw: Record<string, unknown>;
}

/**
 * Parses an {@link AccessPointRecord}.
 */
export function parseAccessPointRecord(value: unknown): AccessPointRecord {
  const obj = asObject(value, "AccessPointRecord");
  const specObj = asObject(obj["spec"], "AccessPointRecord.spec");
  return {
    tenantId: optString(obj, "tenant_id", "AccessPointRecord"),
    kind: optString(obj, "kind", "AccessPointRecord"),
    id: reqString(obj, "id", "AccessPointRecord"),
    revision: reqRevision(obj, "revision", "AccessPointRecord"),
    spec: parseAccessPointSpec(specObj),
    raw: obj,
  };
}

/**
 * Model entry in an access point connect configuration.
 */
export interface ConnectModel {
  name: string | null;
  protocols: string[];
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link ConnectModel}.
 */
export function parseConnectModel(value: unknown): ConnectModel {
  const obj = asObject(value, "ConnectModel");
  return {
    name: optString(obj, "name", "ConnectModel"),
    protocols: stringList(obj, "protocols", "ConnectModel"),
    raw: obj,
  };
}

/**
 * Configuration snippet in an access point connect configuration.
 */
export interface ConnectSnippet {
  title: string | null;
  language: string | null;
  content: string | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link ConnectSnippet}.
 */
export function parseConnectSnippet(value: unknown): ConnectSnippet {
  const obj = asObject(value, "ConnectSnippet");
  return {
    title: optString(obj, "title", "ConnectSnippet"),
    language: optString(obj, "language", "ConnectSnippet"),
    content: optString(obj, "content", "ConnectSnippet"),
    raw: obj,
  };
}

/**
 * Client connection instructions for an access point.
 */
export interface ConnectConfig {
  accessPointId: string | null;
  client: string | null;
  baseUrls: Record<string, string>;
  endpoints: Record<string, unknown>[];
  models: ConnectModel[];
  mcpUrl: string | null;
  mcpCatalogUrl: string | null;
  /** The link for people who should use the access point. */
  joinUrl: string | null;
  skillsUrl?: string | null;
  auth: Record<string, unknown> | null;
  snippets: ConnectSnippet[];
  notes: string[];
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link ConnectConfig}.
 */
export function parseConnectConfig(value: unknown): ConnectConfig {
  const obj = asObject(value, "ConnectConfig");
  const modelsRaw = obj["models"];
  let models: ConnectModel[] = [];
  if (modelsRaw !== undefined && modelsRaw !== null) {
    if (!Array.isArray(modelsRaw)) {
      throw decodeError("ConnectConfig.models: expected array");
    }
    models = modelsRaw.map((m) => parseConnectModel(m));
  }
  const snippetsRaw = obj["snippets"];
  let snippets: ConnectSnippet[] = [];
  if (snippetsRaw !== undefined && snippetsRaw !== null) {
    if (!Array.isArray(snippetsRaw)) {
      throw decodeError("ConnectConfig.snippets: expected array");
    }
    snippets = snippetsRaw.map((s) => parseConnectSnippet(s));
  }
  return {
    accessPointId: optString(obj, "access_point_id", "ConnectConfig"),
    client: optString(obj, "client", "ConnectConfig"),
    baseUrls: stringMap(obj, "base_urls", "ConnectConfig"),
    endpoints: objectList(obj, "endpoints", "ConnectConfig"),
    models,
    mcpUrl: optString(obj, "mcp_url", "ConnectConfig"),
    mcpCatalogUrl: optString(obj, "mcp_catalog_url", "ConnectConfig"),
    joinUrl: optString(obj, "join_url", "ConnectConfig"),
    skillsUrl: optString(obj, "skills_url", "ConnectConfig"),
    auth: optObject(obj, "auth", "ConnectConfig"),
    snippets,
    notes: stringList(obj, "notes", "ConnectConfig"),
    raw: obj,
  };
}

/**
 * Token and unit counters on a usage record. Unknown counters are `null`, never `0`.
 */
export interface UsageCounters {
  inputTokens: number | null;
  outputTokens: number | null;
  cacheReadTokens: number | null;
  cacheWriteTokens: number | null;
  reasoningTokens: number | null;
  totalTokens: number | null;
  inputTextTokens?: number | null;
  inputAudioTokens?: number | null;
  inputImageTokens?: number | null;
  inputVideoTokens?: number | null;
  outputTextTokens?: number | null;
  outputAudioTokens?: number | null;
  outputImageTokens?: number | null;
  audioInputMilliseconds?: number | null;
  voiceSessionMilliseconds?: number | null;
  videoOutputMilliseconds?: number | null;
  generatedImages?: number | null;
  /**
   * Parts of cacheWriteTokens written with each TTL (subsets, never added to
   * it): 5m and 1h for Anthropic and Bedrock, 30m and 12h for OpenAI.
   */
  cacheWrite5mTokens: number | null;
  cacheWrite1hTokens: number | null;
  cacheWrite30mTokens: number | null;
  cacheWrite12hTokens: number | null;
  /** Gemini tool-use prompt tokens; not part of inputTokens. */
  toolUsePromptTokens: number | null;
  /** A managed tool call's response body size in bytes; known only for a complete response. */
  toolResponseBytes: number | null;
  /** A managed tool call's gateway-measured duration in milliseconds; known only for a complete response. */
  toolDurationMilliseconds: number | null;
  raw: Record<string, unknown>;
}

/**
 * Parses {@link UsageCounters}.
 */
export function parseUsageCounters(value: unknown): UsageCounters {
  const obj = asObject(value, "UsageCounters");
  return {
    inputTokens: optInt(obj, "input_tokens", "UsageCounters"),
    outputTokens: optInt(obj, "output_tokens", "UsageCounters"),
    cacheReadTokens: optInt(obj, "cache_read_tokens", "UsageCounters"),
    cacheWriteTokens: optInt(obj, "cache_write_tokens", "UsageCounters"),
    reasoningTokens: optInt(obj, "reasoning_tokens", "UsageCounters"),
    totalTokens: optInt(obj, "total_tokens", "UsageCounters"),
    inputTextTokens: optInt(obj, "input_text_tokens", "UsageCounters"),
    inputAudioTokens: optInt(obj, "input_audio_tokens", "UsageCounters"),
    inputImageTokens: optInt(obj, "input_image_tokens", "UsageCounters"),
    inputVideoTokens: optInt(obj, "input_video_tokens", "UsageCounters"),
    outputTextTokens: optInt(obj, "output_text_tokens", "UsageCounters"),
    outputAudioTokens: optInt(obj, "output_audio_tokens", "UsageCounters"),
    outputImageTokens: optInt(obj, "output_image_tokens", "UsageCounters"),
    audioInputMilliseconds: optInt(obj, "audio_input_milliseconds", "UsageCounters"),
    voiceSessionMilliseconds: optInt(obj, "voice_session_milliseconds", "UsageCounters"),
    videoOutputMilliseconds: optInt(obj, "video_output_milliseconds", "UsageCounters"),
    generatedImages: optInt(obj, "generated_images", "UsageCounters"),
    cacheWrite5mTokens: optInt(obj, "cache_write_5m_tokens", "UsageCounters"),
    cacheWrite1hTokens: optInt(obj, "cache_write_1h_tokens", "UsageCounters"),
    cacheWrite30mTokens: optInt(obj, "cache_write_30m_tokens", "UsageCounters"),
    cacheWrite12hTokens: optInt(obj, "cache_write_12h_tokens", "UsageCounters"),
    toolUsePromptTokens: optInt(obj, "tool_use_prompt_tokens", "UsageCounters"),
    toolResponseBytes: optInt(obj, "tool_response_bytes", "UsageCounters"),
    toolDurationMilliseconds: optInt(obj, "tool_duration_milliseconds", "UsageCounters"),
    raw: obj,
  };
}

/**
 * Fixed-point monetary cost on a usage record. Unknown cost has `amountMinor: null`, `scale: null`, `amountDecimal: null`.
 */
export interface Cost {
  basis: string | null;
  currency: string | null;
  amountMinor: string | null;
  scale: number | null;
  amountDecimal: string | null;
  /** Unrounded amount in minor units as a fraction ("37/4"); only when amount was rounded up. */
  exact: string | null;
  /** The price an estimate used. */
  priceId: string | null;
  /** Set when the cost was unknown at write time and priced afterwards. */
  backfilledAt: string | null;
  /** Undiscounted gross minor units when a ContractDiscount applied. */
  grossAmountMinor?: string | null;
  /** Undiscounted gross decimal amount when a ContractDiscount applied. */
  grossAmountDecimal?: string | null;
  /** Unrounded gross minor units fraction when a ContractDiscount rounded. */
  grossExact?: string | null;
  /** Applied contract discount in basis points (1..10000). */
  discountBasisPoints?: number | null;
  /** Identifier of the applied ContractDiscount rule. */
  discountId?: string | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link Cost} object without floating-point conversion.
 */
export function parseCost(value: unknown): Cost {
  const obj = asObject(value, "Cost");
  const basis = optString(obj, "basis", "Cost");
  const currency = optString(obj, "currency", "Cost");
  const amountMinor = optString(obj, "amount", "Cost");
  const scale = optInt(obj, "scale", "Cost");
  let amountDecimal = optString(obj, "amount_decimal", "Cost");
  if (amountMinor !== null) {
    if (!/^-?\d+$/.test(amountMinor.trim())) {
      throw decodeError(`Cost.amount: invalid integer string "${amountMinor}"`);
    }
  }
  if (amountDecimal === null && amountMinor !== null && scale !== null) {
    amountDecimal = formatMinorDecimal(amountMinor, scale);
  }
  const grossAmountMinor = basis === "unknown" ? null : optString(obj, "gross_amount", "Cost");
  if (grossAmountMinor !== null && !/^-?\d+$/.test(grossAmountMinor.trim())) {
    throw decodeError(`Cost.gross_amount: invalid integer string "${grossAmountMinor}"`);
  }
  let grossAmountDecimal = basis === "unknown" ? null : optString(obj, "gross_amount_decimal", "Cost");
  if (grossAmountDecimal === null && grossAmountMinor !== null && scale !== null) {
    grossAmountDecimal = formatMinorDecimal(grossAmountMinor, scale);
  }
  return {
    basis,
    currency,
    amountMinor,
    scale,
    amountDecimal,
    exact: basis === "unknown" ? null : optString(obj, "exact", "Cost"),
    priceId: basis === "unknown" ? null : optString(obj, "price_id", "Cost"),
    backfilledAt: basis === "unknown" ? null : optString(obj, "backfilled_at", "Cost"),
    grossAmountMinor,
    grossAmountDecimal,
    grossExact: basis === "unknown" ? null : optString(obj, "gross_exact", "Cost"),
    discountBasisPoints: basis === "unknown" ? null : optInt(obj, "discount_basis_points", "Cost"),
    discountId: basis === "unknown" ? null : optString(obj, "discount_id", "Cost"),
    raw: obj,
  };
}

/**
 * Aggregated cost entry in usage summaries and overview totals.
 */
export interface CostTotal {
  currency: string | null;
  basis: string | null;
  amountMinor: string | null;
  scale: number | null;
  amountDecimal: string | null;
  exact?: string | null;
  grossAmountMinor?: string | null;
  grossAmountDecimal?: string | null;
  grossExact?: string | null;
  records: number | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link CostTotal} object.
 */
export function parseCostTotal(value: unknown): CostTotal {
  const obj = asObject(value, "CostTotal");
  const currency = optString(obj, "currency", "CostTotal");
  const basis = optString(obj, "basis", "CostTotal");
  const amountMinor = optString(obj, "amount", "CostTotal");
  const scale = optInt(obj, "scale", "CostTotal");
  const records = optInt(obj, "records", "CostTotal");
  let amountDecimal = optString(obj, "amount_decimal", "CostTotal");
  if (amountMinor !== null) {
    if (!/^-?\d+$/.test(amountMinor.trim())) {
      throw decodeError(
        `CostTotal.amount: invalid integer string "${amountMinor}"`,
      );
    }
  }
  if (amountDecimal === null && amountMinor !== null && scale !== null) {
    amountDecimal = formatMinorDecimal(amountMinor, scale);
  }
  const grossAmountMinor = basis === "unknown" ? null : optString(obj, "gross_amount", "CostTotal");
  if (grossAmountMinor !== null && !/^-?\d+$/.test(grossAmountMinor.trim())) {
    throw decodeError(
      `CostTotal.gross_amount: invalid integer string "${grossAmountMinor}"`,
    );
  }
  let grossAmountDecimal = basis === "unknown" ? null : optString(obj, "gross_amount_decimal", "CostTotal");
  if (grossAmountDecimal === null && grossAmountMinor !== null && scale !== null) {
    grossAmountDecimal = formatMinorDecimal(grossAmountMinor, scale);
  }
  return {
    currency,
    basis,
    amountMinor,
    scale,
    amountDecimal,
    exact: basis === "unknown" ? null : optString(obj, "exact", "CostTotal"),
    grossAmountMinor,
    grossAmountDecimal,
    grossExact: basis === "unknown" ? null : optString(obj, "gross_exact", "CostTotal"),
    records,
    raw: obj,
  };
}

function parseCostTotalList(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): CostTotal[] {
  const val = obj[key];
  if (val === undefined || val === null) {
    return [];
  }
  if (!Array.isArray(val)) {
    throw decodeError(`${context}.${key}: expected array`);
  }
  return val.map((item) => parseCostTotal(item));
}

/**
 * One feedback entry on a usage record. Append-only; the newest is current.
 * `score` is null only when the server omitted it; absence is never neutral.
 */
export interface Feedback {
  id: string | null;
  recordId: string | null;
  by: string | null;
  createdAt: string | null;
  score: number | null;
  label: string | null;
  comment: string | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link Feedback}.
 */
export function parseFeedback(value: unknown): Feedback {
  const obj = asObject(value, "Feedback");
  return {
    id: optString(obj, "id", "Feedback"),
    recordId: optString(obj, "record_id", "Feedback"),
    by: optString(obj, "by", "Feedback"),
    createdAt: optString(obj, "created_at", "Feedback"),
    score: optNumber(obj, "score", "Feedback"),
    label: optString(obj, "label", "Feedback"),
    comment: optString(obj, "comment", "Feedback"),
    raw: obj,
  };
}

/**
 * Latest-feedback totals of a summary group. `averageScore` is null when no
 * record has feedback; records without feedback are in `withoutFeedback`.
 */
export interface FeedbackTotals {
  records: number | null;
  withoutFeedback: number | null;
  positive: number | null;
  negative: number | null;
  neutral: number | null;
  averageScore: number | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link FeedbackTotals}.
 */
export function parseFeedbackTotals(value: unknown): FeedbackTotals {
  const obj = asObject(value, "FeedbackTotals");
  return {
    records: optInt(obj, "records", "FeedbackTotals"),
    withoutFeedback: optInt(obj, "without_feedback", "FeedbackTotals"),
    positive: optInt(obj, "positive", "FeedbackTotals"),
    negative: optInt(obj, "negative", "FeedbackTotals"),
    neutral: optInt(obj, "neutral", "FeedbackTotals"),
    averageScore: optNumber(obj, "average_score", "FeedbackTotals"),
    raw: obj,
  };
}

/**
 * Productivity telemetry attached to a single usage ledger record.
 */
export interface ProductivityMetrics {
  toolCallsAccepted: number | null;
  toolCallsModified: number | null;
  toolCallsRejected: number | null;
  prCorrelationId: string | null;
  prState: string | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link ProductivityMetrics}.
 */
export function parseProductivityMetrics(value: unknown): ProductivityMetrics {
  const obj = asObject(value, "ProductivityMetrics");
  return {
    toolCallsAccepted: optInt(obj, "tool_calls_accepted", "ProductivityMetrics"),
    toolCallsModified: optInt(obj, "tool_calls_modified", "ProductivityMetrics"),
    toolCallsRejected: optInt(obj, "tool_calls_rejected", "ProductivityMetrics"),
    prCorrelationId: optString(obj, "pr_correlation_id", "ProductivityMetrics"),
    prState: optString(obj, "pr_state", "ProductivityMetrics"),
    raw: obj,
  };
}

/**
 * Aggregated productivity totals for a summary group.
 */
export interface ProductivityTotals {
  toolCallsAccepted: number | null;
  toolCallsModified: number | null;
  toolCallsRejected: number | null;
  prCorrelatedEvents: number | null;
  toolAcceptanceRate: number | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link ProductivityTotals}.
 */
export function parseProductivityTotals(value: unknown): ProductivityTotals {
  const obj = asObject(value, "ProductivityTotals");
  return {
    toolCallsAccepted: optInt(obj, "tool_calls_accepted", "ProductivityTotals"),
    toolCallsModified: optInt(obj, "tool_calls_modified", "ProductivityTotals"),
    toolCallsRejected: optInt(obj, "tool_calls_rejected", "ProductivityTotals"),
    prCorrelatedEvents: optInt(obj, "pr_correlated_events", "ProductivityTotals"),
    toolAcceptanceRate: optNumber(obj, "tool_acceptance_rate", "ProductivityTotals"),
    raw: obj,
  };
}

/**
 * Single usage ledger record.
 */
export interface UsageRecord {
  id: string;
  tenantId: string | null;
  startedAt: string | null;
  finishedAt: string | null;
  latencyMs: number | null;
  plane: string | null;
  provider: string | null;
  resourceId: string | null;
  operation: string | null;
  modelId: string | null;
  modelVersion: string | null;
  principalId: string | null;
  principalDisplay: string | null;
  accessPointId: string | null;
  callerKind: string | null;
  requestId: string | null;
  traceId: string | null;
  spanId: string | null;
  status: string | null;
  source: string | null;
  /** Processing tier the provider reported (default, standard, flex, priority, mixed). */
  serviceTier: string | null;
  /** Billing attribution tier (included_pool, paygo, unknown). */
  billingTier?: string | null;
  /** Provider-side tool requests by kind; empty when none were reported. */
  serverTools: Record<string, number>;
  streaming: boolean | null;
  httpStatus: number | null;
  /** Native provider response headers observed by the gateway. */
  providerStatus?: number | null;
  requests: number | null;
  usage: UsageCounters | null;
  cost: Cost | null;
  /** Reported records: the harness, its version and its own session id. Labels, never identity. */
  harness: string | null;
  harnessVersion: string | null;
  sessionId: string | null;
  clientRequestId: string | null;
  callerSpanId: string | null;
  reportedAttributes: Record<string, string>;
  /** Experiment labels from access point labels and allowlisted headers. */
  tags: Record<string, string>;
  /** Tenant budgets the exchange drew from (its own and ancestors). */
  budgetIds: string[];
  /** Request-hook summary (decision, results); null when no hook ran. */
  hooks: Record<string, unknown> | null;
  /** Latest feedback, present on a record fetched with getUsageRecord. */
  feedback: Feedback | null;
  /** Routed access-point exchanges: every attempt in order. */
  attempts: RouteAttempt[];
  /** The backend that served a routed exchange. */
  backend: RoutingBackend | null;
  routingStrategy: string | null;
  /** Response-cache outcome, when the model has a cache. */
  cache: CacheInfo | null;
  /** On a cache hit, the original exchange's usage; not provider usage of this record. */
  cachedResponseUsage: UsageCounters | null;
  latencyKnown?: boolean | null;
  resourceVersion?: string | null;
  resourceDigest?: string | null;
  toolName?: string | null;
  skillName?: string | null;
  actorId?: string | null;
  actorDisplay?: string | null;
  clientId?: string | null;
  callerGroups?: string[] | null;
  parentRequestId?: string | null;
  rootRequestId?: string | null;
  delegationRunId?: string | null;
  quotaAttemptId?: string | null;
  session?: boolean | null;
  errorClass?: string | null;
  usageBound?: string | null;
  batch?: boolean | null;
  imageSize?: string | null;
  imageQuality?: string | null;
  providerLimits?: Record<string, unknown> | null;
  toolPolicyRule?: string | null;
  notSent?: boolean | null;
  policyId?: string | null;
  policyRule?: string | null;
  auditPolicyRules?: string[];
  workflowLoop?: string | null;
  actorOrigin?: string | null;
  grossCostUsd?: string | null;
  netCostUsd?: string | null;
  discountId?: string | null;
  discountPct?: string | null;
  productivity?: ProductivityMetrics | null;
  raw: Record<string, unknown>;
}

/**
 * One attempt of a routed exchange (no content).
 */
export interface RouteAttempt {
  surfaceRef: string | null;
  nativeModel: string | null;
  outcome: string | null;
  upstreamStatus: number | null;
  retryAfterMs: number | null;
  durationMs: number | null;
  breakerState: string | null;
  reason: string | null;
}

/**
 * Response-cache outcome of an exchange: hit, miss or bypass.
 */
export interface CacheInfo {
  status: string | null;
  reason: string | null;
  scope: string | null;
}

function parseRouteAttempt(value: unknown): RouteAttempt {
  const obj = asObject(value, "RouteAttempt");
  return {
    surfaceRef: optString(obj, "surface_ref", "RouteAttempt"),
    nativeModel: optString(obj, "native_model", "RouteAttempt"),
    outcome: optString(obj, "outcome", "RouteAttempt"),
    upstreamStatus: optInt(obj, "upstream_status", "RouteAttempt"),
    retryAfterMs: optInt(obj, "retry_after_ms", "RouteAttempt"),
    durationMs: optInt(obj, "duration_ms", "RouteAttempt"),
    breakerState: optString(obj, "breaker_state", "RouteAttempt"),
    reason: optString(obj, "reason", "RouteAttempt"),
  };
}

/**
 * Parses a {@link UsageRecord}.
 */
export function parseUsageRecord(value: unknown): UsageRecord {
  const obj = asObject(value, "UsageRecord");
  const usageRaw = optObject(obj, "usage", "UsageRecord");
  const costRaw = optObject(obj, "cost", "UsageRecord");
  return {
    latencyKnown: optBoolean(obj, "latency_known", "UsageRecord"),
    resourceVersion: optString(obj, "resource_version", "UsageRecord"),
    resourceDigest: optString(obj, "resource_digest", "UsageRecord"),
    toolName: optString(obj, "tool_name", "UsageRecord"),
    skillName: optString(obj, "skill_name", "UsageRecord"),
    actorId: optString(obj, "actor_id", "UsageRecord"),
    actorDisplay: optString(obj, "actor_display", "UsageRecord"),
    clientId: optString(obj, "client_id", "UsageRecord"),
    callerGroups: obj["caller_groups"] == null ? null : stringList(obj, "caller_groups", "UsageRecord"),
    parentRequestId: optString(obj, "parent_request_id", "UsageRecord"),
    rootRequestId: optString(obj, "root_request_id", "UsageRecord"),
    delegationRunId: optString(obj, "delegation_run_id", "UsageRecord"),
    quotaAttemptId: optString(obj, "quota_attempt_id", "UsageRecord"),
    session: optBoolean(obj, "session", "UsageRecord"),
    errorClass: optString(obj, "error_class", "UsageRecord"),
    usageBound: optString(obj, "usage_bound", "UsageRecord"),
    batch: optBoolean(obj, "batch", "UsageRecord"),
    imageSize: optString(obj, "image_size", "UsageRecord"),
    imageQuality: optString(obj, "image_quality", "UsageRecord"),
    providerLimits: optObject(obj, "provider_limits", "UsageRecord"),
    toolPolicyRule: optString(obj, "tool_policy_rule", "UsageRecord"),
    notSent: optBoolean(obj, "not_sent", "UsageRecord"),
    policyId: optString(obj, "policy_id", "UsageRecord"),
    policyRule: optString(obj, "policy_rule", "UsageRecord"),
    auditPolicyRules: stringList(obj, "audit_policy_rules", "UsageRecord"),
    id: reqString(obj, "id", "UsageRecord"),
    tenantId: optString(obj, "tenant_id", "UsageRecord"),
    startedAt: optString(obj, "started_at", "UsageRecord"),
    finishedAt: optString(obj, "finished_at", "UsageRecord"),
    latencyMs: optInt(obj, "latency_ms", "UsageRecord"),
    plane: optString(obj, "plane", "UsageRecord"),
    provider: optString(obj, "provider", "UsageRecord"),
    resourceId: optString(obj, "resource_id", "UsageRecord"),
    operation: optString(obj, "operation", "UsageRecord"),
    modelId: optString(obj, "model_id", "UsageRecord"),
    modelVersion: optString(obj, "model_version", "UsageRecord"),
    principalId: optString(obj, "principal_id", "UsageRecord"),
    principalDisplay: optString(obj, "principal_display", "UsageRecord"),
    accessPointId: optString(obj, "access_point_id", "UsageRecord"),
    callerKind: optString(obj, "caller_kind", "UsageRecord"),
    requestId: optString(obj, "request_id", "UsageRecord"),
    traceId: optString(obj, "trace_id", "UsageRecord"),
    spanId: optString(obj, "span_id", "UsageRecord"),
    status: optString(obj, "status", "UsageRecord"),
    source: optString(obj, "source", "UsageRecord"),
    serviceTier: optString(obj, "service_tier", "UsageRecord"),
    billingTier: optString(obj, "billing_tier", "UsageRecord"),
    serverTools: intMap(obj, "server_tools", "UsageRecord"),
    streaming: optBoolean(obj, "streaming", "UsageRecord"),
    httpStatus: optInt(obj, "http_status", "UsageRecord"),
    providerStatus: optInt(obj, "provider_status", "UsageRecord"),
    requests: optInt(obj, "requests", "UsageRecord"),
    usage: usageRaw !== null ? parseUsageCounters(usageRaw) : null,
    cost: costRaw !== null ? parseCost(costRaw) : null,
    harness: optString(obj, "harness", "UsageRecord"),
    harnessVersion: optString(obj, "harness_version", "UsageRecord"),
    sessionId: optString(obj, "session_id", "UsageRecord"),
    clientRequestId: optString(obj, "client_request_id", "UsageRecord"),
    callerSpanId: optString(obj, "caller_span_id", "UsageRecord"),
    reportedAttributes: stringMap(obj, "reported_attributes", "UsageRecord"),
    tags: stringMap(obj, "tags", "UsageRecord"),
    budgetIds: Array.isArray(obj["budget_ids"])
      ? (obj["budget_ids"] as unknown[]).filter((x): x is string => typeof x === "string")
      : [],
    hooks: optObject(obj, "hooks", "UsageRecord"),
    feedback:
      optObject(obj, "feedback", "UsageRecord") !== null
        ? parseFeedback(obj["feedback"])
        : null,
    attempts: objectList(obj, "attempts", "UsageRecord").map((a) => parseRouteAttempt(a)),
    backend: optObject(obj, "backend", "UsageRecord") !== null ? parseRoutingBackend(obj["backend"]) : null,
    routingStrategy: optString(obj, "routing_strategy", "UsageRecord"),
    cache: (() => {
      const c = optObject(obj, "cache", "UsageRecord");
      return c !== null
        ? { status: optString(c, "status", "UsageRecord.cache"), reason: optString(c, "reason", "UsageRecord.cache"), scope: optString(c, "scope", "UsageRecord.cache") }
        : null;
    })(),
    cachedResponseUsage:
      optObject(obj, "cached_response_usage", "UsageRecord") !== null
        ? parseUsageCounters(obj["cached_response_usage"])
        : null,
    workflowLoop: optString(obj, "workflow_loop", "UsageRecord"),
    actorOrigin: optString(obj, "actor_origin", "UsageRecord"),
    grossCostUsd: optString(obj, "gross_cost_usd", "UsageRecord"),
    netCostUsd: optString(obj, "net_cost_usd", "UsageRecord"),
    discountId: optString(obj, "discount_id", "UsageRecord"),
    discountPct: optString(obj, "discount_pct", "UsageRecord"),
    productivity:
      optObject(obj, "productivity", "UsageRecord") !== null
        ? parseProductivityMetrics(obj["productivity"])
        : null,
    raw: obj,
  };
}

/**
 * Page of usage ledger records.
 */
export interface UsageRecordPage {
  records: UsageRecord[];
  nextCursor: string | null;
  scanned?: number | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link UsageRecordPage}.
 */
export function parseUsageRecordPage(value: unknown): UsageRecordPage {
  const obj = asObject(value, "UsageRecordPage");
  const recsVal = obj["records"];
  let records: UsageRecord[] = [];
  if (recsVal !== undefined && recsVal !== null) {
    if (!Array.isArray(recsVal)) {
      throw decodeError("UsageRecordPage.records: expected array");
    }
    records = recsVal.map((r) => parseUsageRecord(r));
  }
  return {
    records,
    scanned: optInt(obj, "scanned", "UsageRecordPage"),
    nextCursor: optString(obj, "next_cursor", "UsageRecordPage"),
    raw: obj,
  };
}

/**
 * One group within a {@link UsageSummary}.
 */
export interface UsageSummaryGroup {
  key: Record<string, string | null>;
  labels?: Record<string, string>;
  bucketStart?: string | null;
  records: number | null;
  requests: number | null;
  errors: number | null;
  denied: number | null;
  unknownStatus: number | null;
  distinctPrincipals?: number | null;
  distinctWorkforceUsers?: number | null;
  distinctActors?: number | null;
  distinctGroups?: number | null;
  successRate?: number | null;
  p50LatencyMs?: number | null;
  p95LatencyMs?: number | null;
  unknownUsageRecords: number | null;
  boundedUsageRecords?: number | null;
  lowerBoundRecords?: number | null;
  ambiguousUsageRecords?: number | null;
  partialUsageRecords?: number | null;
  unknownCostRecords: number | null;
  tokens: Record<string, number>;
  tokensUnknown: Record<string, number>;
  modalityTokens?: Record<string, number>;
  units?: Record<string, number>;
  unitRecords?: Record<string, number>;
  batchRecords?: number | null;
  cost: CostTotal[];
  /** Present when the summary asked for feedback. */
  feedback: FeedbackTotals | null;
  /** Answers served from the response cache (cost basis "cached"); not provider usage, not unknown cost. */
  cachedResponseRecords: number | null;
  cacheHitRatio?: number | null;
  uncachedInputTokens?: number | null;
  grossCostUsd?: string | null;
  netCostUsd?: string | null;
  unknownGrossCostRecords?: number | null;
  unknownNetCostRecords?: number | null;
  productivity?: ProductivityTotals | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link UsageSummaryGroup}.
 */
export function parseUsageSummaryGroup(value: unknown): UsageSummaryGroup {
  const obj = asObject(value, "UsageSummaryGroup");
  return {
    key: nullableStringMap(obj, "key", "UsageSummaryGroup"),
    labels: stringMap(obj, "labels", "UsageSummaryGroup"),
    bucketStart: optString(obj, "bucket_start", "UsageSummaryGroup"),
    records: optInt(obj, "records", "UsageSummaryGroup"),
    requests: optInt(obj, "requests", "UsageSummaryGroup"),
    errors: optInt(obj, "errors", "UsageSummaryGroup"),
    denied: optInt(obj, "denied", "UsageSummaryGroup"),
    unknownStatus: optInt(obj, "unknown_status", "UsageSummaryGroup"),
    distinctPrincipals: optInt(obj, "distinct_principals", "UsageSummaryGroup"),
    distinctWorkforceUsers: optInt(obj, "distinct_workforce_users", "UsageSummaryGroup"),
    distinctActors: optInt(obj, "distinct_actors", "UsageSummaryGroup"),
    distinctGroups: optInt(obj, "distinct_groups", "UsageSummaryGroup"),
    successRate: optNumber(obj, "success_rate", "UsageSummaryGroup"),
    p50LatencyMs: optInt(obj, "p50_latency_ms", "UsageSummaryGroup"),
    p95LatencyMs: optInt(obj, "p95_latency_ms", "UsageSummaryGroup"),
    unknownUsageRecords: optInt(
      obj,
      "unknown_usage_records",
      "UsageSummaryGroup",
    ),
    boundedUsageRecords: optInt(obj, "bounded_usage_records", "UsageSummaryGroup"),
    lowerBoundRecords: optInt(obj, "lower_bound_records", "UsageSummaryGroup"),
    ambiguousUsageRecords: optInt(obj, "ambiguous_usage_records", "UsageSummaryGroup"),
    partialUsageRecords: optInt(obj, "partial_usage_records", "UsageSummaryGroup"),
    unknownCostRecords: optInt(
      obj,
      "unknown_cost_records",
      "UsageSummaryGroup",
    ),
    tokens: intMap(obj, "tokens", "UsageSummaryGroup"),
    tokensUnknown: intMap(obj, "tokens_unknown", "UsageSummaryGroup"),
    modalityTokens: intMap(obj, "modality_tokens", "UsageSummaryGroup"),
    units: intMap(obj, "units", "UsageSummaryGroup"),
    unitRecords: intMap(obj, "unit_records", "UsageSummaryGroup"),
    batchRecords: optInt(obj, "batch_records", "UsageSummaryGroup"),
    cost: parseCostTotalList(obj, "cost", "UsageSummaryGroup"),
    feedback:
      optObject(obj, "feedback", "UsageSummaryGroup") !== null
        ? parseFeedbackTotals(obj["feedback"])
        : null,
    cachedResponseRecords: optInt(obj, "cached_response_records", "UsageSummaryGroup"),
    cacheHitRatio: optNumber(obj, "cache_hit_ratio", "UsageSummaryGroup"),
    uncachedInputTokens: optInt(obj, "uncached_input_tokens", "UsageSummaryGroup"),
    grossCostUsd: optString(obj, "gross_cost_usd", "UsageSummaryGroup"),
    netCostUsd: optString(obj, "net_cost_usd", "UsageSummaryGroup"),
    unknownGrossCostRecords: optInt(obj, "unknown_gross_cost_records", "UsageSummaryGroup"),
    unknownNetCostRecords: optInt(obj, "unknown_net_cost_records", "UsageSummaryGroup"),
    productivity:
      optObject(obj, "productivity", "UsageSummaryGroup") !== null
        ? parseProductivityTotals(obj["productivity"])
        : null,
    raw: obj,
  };
}

/**
 * Ledger write-completeness metadata returned on {@link UsageSummary}.
 */
export interface UsageCompleteness {
  complete: boolean;
  knownWriteFailures: number;
}

/**
 * Aggregated usage summary response.
 */
export interface UsageSummary {
  groupBy: string[];
  bucket?: string | null;
  groups: UsageSummaryGroup[];
  recordsScanned: number | null;
  recordsExamined?: number | null;
  pagesRead?: number | null;
  scanLimitReason?: string | null;
  truncated: boolean | null;
  completeness?: UsageCompleteness | null;
  /** True when managed and reported records are separate groups. */
  sourceSplit: boolean | null;
  /** Reported records left out because they describe a request that has a managed record; null when the server omitted it (zero is omitted). */
  excludedCorrelatedReported: number | null;
  /** How sources were treated, in plain words. */
  notes: string[];
  licensedRosterId?: string | null;
  licensedSeatsTotal?: number | null;
  zeroUsageSeatsCount?: number | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link UsageSummary}.
 */
export function parseUsageSummary(value: unknown): UsageSummary {
  const obj = asObject(value, "UsageSummary");
  const groupsVal = obj["groups"];
  let groups: UsageSummaryGroup[] = [];
  if (groupsVal !== undefined && groupsVal !== null) {
    if (!Array.isArray(groupsVal)) {
      throw decodeError("UsageSummary.groups: expected array");
    }
    groups = groupsVal.map((g) => parseUsageSummaryGroup(g));
  }
  const compObj = optObject(obj, "completeness", "UsageSummary");
  let completeness: UsageCompleteness | null = null;
  if (compObj !== null) {
    const complete = optBoolean(compObj, "complete", "UsageSummary.completeness");
    if (complete === null) {
      throw decodeError("UsageSummary.completeness.complete: expected boolean");
    }
    completeness = {
      complete,
      knownWriteFailures: reqInt(compObj, "known_write_failures", "UsageSummary.completeness"),
    };
  }
  return {
    groupBy: stringList(obj, "group_by", "UsageSummary"),
    bucket: optString(obj, "bucket", "UsageSummary"),
    groups,
    recordsScanned: optInt(obj, "records_scanned", "UsageSummary"),
    recordsExamined: optInt(obj, "records_examined", "UsageSummary"),
    pagesRead: optInt(obj, "pages_read", "UsageSummary"),
    scanLimitReason: optString(obj, "scan_limit_reason", "UsageSummary"),
    truncated: optBoolean(obj, "truncated", "UsageSummary"),
    completeness,
    sourceSplit: optBoolean(obj, "source_split", "UsageSummary"),
    excludedCorrelatedReported: optInt(
      obj,
      "excluded_correlated_reported",
      "UsageSummary",
    ),
    notes: stringList(obj, "notes", "UsageSummary"),
    licensedRosterId: optString(obj, "licensed_roster_id", "UsageSummary"),
    licensedSeatsTotal: optInt(obj, "licensed_seats_total", "UsageSummary"),
    zeroUsageSeatsCount: optInt(obj, "zero_usage_seats_count", "UsageSummary"),
    raw: obj,
  };
}

/**
 * Usage totals block embedded in overview responses.
 */
export interface UsageTotals {
  requests: number | null;
  records: number | null;
  errors: number | null;
  denied: number | null;
  tokens: Record<string, number>;
  tokensUnknown: Record<string, number>;
  modalityTokens?: Record<string, number>;
  units?: Record<string, number>;
  cost: CostTotal[];
  unknownCostRecords: number | null;
  boundedUsageRecords?: number | null;
  lowerBoundRecords?: number | null;
  ambiguousUsageRecords?: number | null;
  partialUsageRecords?: number | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link UsageTotals} block.
 */
export function parseUsageTotals(value: unknown): UsageTotals {
  const obj = asObject(value, "UsageTotals");
  return {
    requests: optInt(obj, "requests", "UsageTotals"),
    records: optInt(obj, "records", "UsageTotals"),
    errors: optInt(obj, "errors", "UsageTotals"),
    denied: optInt(obj, "denied", "UsageTotals"),
    tokens: intMap(obj, "tokens", "UsageTotals"),
    tokensUnknown: intMap(obj, "tokens_unknown", "UsageTotals"),
    modalityTokens: intMap(obj, "modality_tokens", "UsageTotals"),
    units: intMap(obj, "units", "UsageTotals"),
    cost: parseCostTotalList(obj, "cost", "UsageTotals"),
    unknownCostRecords: optInt(obj, "unknown_cost_records", "UsageTotals"),
    boundedUsageRecords: optInt(obj, "bounded_usage_records", "UsageTotals"),
    lowerBoundRecords: optInt(obj, "lower_bound_records", "UsageTotals"),
    ambiguousUsageRecords: optInt(obj, "ambiguous_usage_records", "UsageTotals"),
    partialUsageRecords: optInt(obj, "partial_usage_records", "UsageTotals"),
    raw: obj,
  };
}

/**
 * Rational price rate (numerator / denominator minor units per unit of meter).
 */
export interface ModelPriceRate {
  numerator: number | null;
  denominator: number | null;
  raw?: Record<string, unknown>;
}

/**
 * Parses a {@link ModelPriceRate}.
 */
export function parseModelPriceRate(value: unknown): ModelPriceRate {
  const obj = asObject(value, "ModelPriceRate");
  return {
    numerator: optInt(obj, "numerator", "ModelPriceRate"),
    denominator: optInt(obj, "denominator", "ModelPriceRate"),
    raw: obj,
  };
}

/**
 * Long-context override: above this total input the whole request uses these meters.
 */
export interface ModelPriceTier {
  aboveInputTokens: number | null;
  meters: Record<string, ModelPriceRate>;
}

function parseMeters(value: unknown, context: string): Record<string, ModelPriceRate> {
  const meters: Record<string, ModelPriceRate> = {};
  if (value !== undefined && value !== null) {
    for (const [k, v] of Object.entries(asObject(value, context))) {
      if (v !== null && v !== undefined) {
        meters[k] = parseModelPriceRate(v);
      }
    }
  }
  return meters;
}

/**
 * Model price specification.
 */
export interface ModelPrice {
  id: string;
  modelId: string | null;
  currency: string | null;
  scale: number | null;
  meters: Record<string, ModelPriceRate>;
  /** Matches records served on this tier; without it a price covers standard-tier exchanges. */
  serviceTier?: string | null;
  /** Long-context overrides, ascending by threshold. */
  tiers?: ModelPriceTier[];
  raw?: Record<string, unknown>;
}

/**
 * Parses a {@link ModelPrice} specification.
 */
export function parseModelPrice(value: unknown): ModelPrice {
  const obj = asObject(value, "ModelPrice");
  const metersVal = obj["meters"];
  const meters: Record<string, ModelPriceRate> = {};
  if (metersVal !== undefined && metersVal !== null) {
    const metersObj = asObject(metersVal, "ModelPrice.meters");
    for (const [k, v] of Object.entries(metersObj)) {
      if (v === null || v === undefined) {
        continue;
      }
      meters[k] = parseModelPriceRate(v);
    }
  }
  return {
    id: reqString(obj, "id", "ModelPrice"),
    modelId: optString(obj, "model_id", "ModelPrice"),
    currency: optString(obj, "currency", "ModelPrice"),
    scale: optInt(obj, "scale", "ModelPrice"),
    meters,
    serviceTier: optString(obj, "service_tier", "ModelPrice"),
    tiers: Array.isArray(obj["tiers"])
      ? (obj["tiers"] as unknown[]).map((t) => {
          const tier = asObject(t, "ModelPrice.tiers");
          return {
            aboveInputTokens: optInt(tier, "above_input_tokens", "ModelPrice.tiers"),
            meters: parseMeters(tier["meters"], "ModelPrice.tiers.meters"),
          };
        })
      : [],
    raw: obj,
  };
}

/**
 * Converts a {@link ModelPrice} into its snake_case wire representation.
 */
const MODEL_PRICE_KEYS = new Set(["id", "model_id", "currency", "scale", "meters", "service_tier", "tiers"]);

/**
 * Serializes a price for a write. Fields the SDK does not model (provider,
 * effective_from and effective_until, batch, image_size, image_quality, source
 * and any newer field) are written back from `raw` unchanged, so a price edited
 * through the SDK keeps its selectors and effective window.
 */
export function toWireModelPrice(price: ModelPrice): Record<string, unknown> {
  const meters: Record<string, unknown> = {};
  for (const [k, rate] of Object.entries(price.meters)) {
    const r: Record<string, unknown> = {};
    if (rate.numerator !== null && rate.numerator !== undefined) {
      r["numerator"] = rate.numerator;
    }
    if (rate.denominator !== null && rate.denominator !== undefined) {
      r["denominator"] = rate.denominator;
    }
    meters[k] = r;
  }
  const out: Record<string, unknown> = {
    id: price.id,
    meters,
  };
  if (price.modelId !== null && price.modelId !== undefined) {
    out["model_id"] = price.modelId;
  }
  if (price.currency !== null && price.currency !== undefined) {
    out["currency"] = price.currency;
  }
  if (price.scale !== null && price.scale !== undefined) {
    out["scale"] = price.scale;
  }
  if (price.serviceTier !== null && price.serviceTier !== undefined) {
    out["service_tier"] = price.serviceTier;
  }
  if (price.tiers !== undefined && price.tiers.length > 0) {
    out["tiers"] = price.tiers.map((t) => {
      const tm: Record<string, unknown> = {};
      for (const [k, rate] of Object.entries(t.meters)) {
        const r: Record<string, unknown> = {};
        if (rate.numerator !== null && rate.numerator !== undefined) r["numerator"] = rate.numerator;
        if (rate.denominator !== null && rate.denominator !== undefined) r["denominator"] = rate.denominator;
        tm[k] = r;
      }
      const tier: Record<string, unknown> = { meters: tm };
      if (t.aboveInputTokens !== null) tier["above_input_tokens"] = t.aboveInputTokens;
      return tier;
    });
  }
  return { ...wireObject(price.raw, MODEL_PRICE_KEYS, {}), ...out };
}

/**
 * Stored model price resource record.
 */
export interface ModelPriceRecord {
  id: string;
  revision: Revision;
  tenantId: string | null;
  kind: string | null;
  price: ModelPrice;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link ModelPriceRecord}.
 */
export function parseModelPriceRecord(value: unknown): ModelPriceRecord {
  const obj = asObject(value, "ModelPriceRecord");
  const specObj = asObject(obj["spec"], "ModelPriceRecord.spec");
  return {
    id: reqString(obj, "id", "ModelPriceRecord"),
    revision: reqRevision(obj, "revision", "ModelPriceRecord"),
    tenantId: optString(obj, "tenant_id", "ModelPriceRecord"),
    kind: optString(obj, "kind", "ModelPriceRecord"),
    price: parseModelPrice(specObj),
    raw: obj,
  };
}

/**
 * Stored LLM model surface resource record.
 */
export interface ModelSurface {
  id: string;
  revision: Revision;
  tenantId: string | null;
  kind: string | null;
  protocol: string | null;
  providerId: string | null;
  models: string[];
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link ModelSurface}.
 */
export function parseModelSurface(value: unknown): ModelSurface {
  const obj = asObject(value, "ModelSurface");
  const specObj = optObject(obj, "spec", "ModelSurface");
  const surfaceObj =
    specObj !== null ? optObject(specObj, "surface", "ModelSurface.spec") : null;
  const providerObj =
    surfaceObj !== null
      ? optObject(surfaceObj, "provider", "ModelSurface.spec.surface")
      : null;
  return {
    id: reqString(obj, "id", "ModelSurface"),
    revision: reqRevision(obj, "revision", "ModelSurface"),
    tenantId: optString(obj, "tenant_id", "ModelSurface"),
    kind: optString(obj, "kind", "ModelSurface"),
    protocol:
      surfaceObj !== null
        ? optString(surfaceObj, "protocol", "ModelSurface.spec.surface")
        : null,
    providerId:
      providerObj !== null
        ? optString(providerObj, "id", "ModelSurface.spec.surface.provider")
        : null,
    models:
      surfaceObj !== null
        ? stringList(surfaceObj, "models", "ModelSurface.spec.surface")
        : [],
    raw: obj,
  };
}

/**
 * Stored MCP tool connection resource record.
 */
export interface ToolConnection {
  id: string;
  revision: Revision;
  tenantId: string | null;
  kind: string | null;
  resourceUrl: string | null;
  issuer?: string | null;
  clientRegistrationRef?: string | null;
  client?: Record<string, unknown> | null;
  networkProfileRef?: string | null;
  schemaPin?: Record<string, unknown> | null;
  provenance?: Record<string, unknown> | null;
  authType: string | null;
  allowedTools: string[];
  executionId?: string | null;
  executionProtocolVersion?: string | null;
  executionMode?: string | null;
  maxResponseBytes?: number | null;
  maxDurationSeconds?: number | null;
  raw: Record<string, unknown>;
}

/**
 * Parses a {@link ToolConnection}. Supports both envelope (`spec`) and flat {@link ToolConnectionRecord} shapes.
 */
export function parseToolConnection(value: unknown): ToolConnection {
  const obj = asObject(value, "ToolConnection");
  const specObj = optObject(obj, "spec", "ToolConnection") ?? obj;
  const authObj = optObject(specObj, "auth", "ToolConnection.spec");
  const execObj = optObject(specObj, "execution", "ToolConnection.spec");
  return {
    id: reqString(obj, "id", "ToolConnection"),
    revision: reqRevision(obj, "revision", "ToolConnection"),
    tenantId: optString(obj, "tenant_id", "ToolConnection"),
    kind: optString(obj, "kind", "ToolConnection"),
    resourceUrl: optString(specObj, "resource_url", "ToolConnection.spec"),
    issuer: optString(specObj, "issuer", "ToolConnection.spec"),
    clientRegistrationRef: optString(specObj, "client_registration_ref", "ToolConnection.spec"),
    client: optObject(specObj, "client", "ToolConnection.spec"),
    networkProfileRef: optString(specObj, "network_profile_ref", "ToolConnection.spec"),
    schemaPin: optObject(specObj, "schema_pin", "ToolConnection.spec"),
    provenance: optObject(specObj, "provenance", "ToolConnection.spec"),
    authType:
      authObj !== null
        ? optString(authObj, "type", "ToolConnection.spec.auth")
        : null,
    allowedTools:
      execObj !== null
        ? stringList(execObj, "allowed_tools", "ToolConnection.spec.execution")
        : [],
    executionId: execObj !== null ? optString(execObj, "id", "ToolConnection.spec.execution") : null,
    executionProtocolVersion:
      execObj !== null ? optString(execObj, "protocol_version", "ToolConnection.spec.execution") : null,
    executionMode: execObj !== null ? optString(execObj, "mode", "ToolConnection.spec.execution") : null,
    maxResponseBytes:
      execObj !== null ? optInt(execObj, "max_response_bytes", "ToolConnection.spec.execution") : null,
    maxDurationSeconds:
      execObj !== null ? optInt(execObj, "max_duration_seconds", "ToolConnection.spec.execution") : null,
    raw: obj,
  };
}

/**
 * Summary item in an overview access point page.
 */
export interface OverviewAccessPointSummary {
  id: string;
  displayName: string | null;
  callerKinds: string[];
  qosClass?: string | null;
  counts: Record<string, number>;
  quotaCoverageState: string | null;
  quotaCoverageDetail: string | null;
  raw: Record<string, unknown>;
}

/**
 * Parses an {@link OverviewAccessPointSummary}.
 */
export function parseOverviewAccessPointSummary(
  value: unknown,
): OverviewAccessPointSummary {
  const obj = asObject(value, "OverviewAccessPointSummary");
  const qcObj = optObject(
    obj,
    "quota_coverage",
    "OverviewAccessPointSummary",
  );
  return {
    id: reqString(obj, "id", "OverviewAccessPointSummary"),
    displayName: optString(obj, "display_name", "OverviewAccessPointSummary"),
    callerKinds: stringList(
      obj,
      "caller_kinds",
      "OverviewAccessPointSummary",
    ),
    qosClass: optString(obj, "qos_class", "OverviewAccessPointSummary"),
    counts: intMap(obj, "counts", "OverviewAccessPointSummary"),
    quotaCoverageState:
      qcObj !== null
        ? optString(
            qcObj,
            "state",
            "OverviewAccessPointSummary.quota_coverage",
          )
        : null,
    quotaCoverageDetail:
      qcObj !== null
        ? optString(
            qcObj,
            "detail",
            "OverviewAccessPointSummary.quota_coverage",
          )
        : null,
    raw: obj,
  };
}

/**
 * Paginated list of overview access point summaries.
 */
export interface OverviewAccessPointPage {
  accessPoints: OverviewAccessPointSummary[];
  nextCursor: string | null;
  skippedInvalid?: number | null;
  raw: Record<string, unknown>;
}

/**
 * Parses an {@link OverviewAccessPointPage}.
 */
export function parseOverviewAccessPointPage(
  value: unknown,
): OverviewAccessPointPage {
  const obj = asObject(value, "OverviewAccessPointPage");
  const apVal = obj["access_points"];
  let accessPoints: OverviewAccessPointSummary[] = [];
  if (apVal !== undefined && apVal !== null) {
    if (!Array.isArray(apVal)) {
      throw decodeError("OverviewAccessPointPage.access_points: expected array");
    }
    accessPoints = apVal.map((item) => parseOverviewAccessPointSummary(item));
  }
  return {
    accessPoints,
    nextCursor: optString(obj, "next_cursor", "OverviewAccessPointPage"),
    skippedInvalid: optInt(obj, "skipped_invalid", "OverviewAccessPointPage"),
    raw: obj,
  };
}

/**
 * Detailed overview of a single access point.
 */
export interface OverviewAccessPointDetail {
  id: string;
  displayName: string | null;
  revision: Revision | null;
  since: string | null;
  usageAvailable: boolean | null;
  usageTruncated: boolean | null;
  usage: UsageTotals | null;
  raw: Record<string, unknown>;
}

/**
 * Parses an {@link OverviewAccessPointDetail}.
 */
export function parseOverviewAccessPointDetail(
  value: unknown,
): OverviewAccessPointDetail {
  const obj = asObject(value, "OverviewAccessPointDetail");
  const apObj = optObject(obj, "access_point", "OverviewAccessPointDetail");
  const id =
    apObj !== null
      ? reqString(apObj, "id", "OverviewAccessPointDetail.access_point")
      : reqString(obj, "id", "OverviewAccessPointDetail");
  const displayName =
    apObj !== null
      ? optString(
          apObj,
          "display_name",
          "OverviewAccessPointDetail.access_point",
        )
      : optString(obj, "display_name", "OverviewAccessPointDetail");
  const usageWrapper = optObject(obj, "usage", "OverviewAccessPointDetail");
  const usageAvailable =
    usageWrapper !== null
      ? optBoolean(usageWrapper, "available", "OverviewAccessPointDetail.usage")
      : null;
  const usageTruncated =
    usageWrapper !== null
      ? optBoolean(usageWrapper, "truncated", "OverviewAccessPointDetail.usage")
      : null;
  const totalObj =
    usageWrapper !== null
      ? optObject(usageWrapper, "total", "OverviewAccessPointDetail.usage")
      : null;
  return {
    id,
    displayName,
    revision: optRevision(obj, "revision", "OverviewAccessPointDetail"),
    since: optString(obj, "since", "OverviewAccessPointDetail"),
    usageAvailable,
    usageTruncated,
    usage: totalObj !== null ? parseUsageTotals(totalObj) : null,
    raw: obj,
  };
}

/**
 * Summary of a caller subject in an overview subjects page.
 */
export interface OverviewSubject {
  kind: string;
  id: string;
  displayName: string | null;
  identity: Record<string, unknown> | null;
  accessPoints: string[];
  lastSeen: string | null;
  lastSeenState?: string | null;
  knownFrom: string[];
  usage: UsageTotals | null;
  raw: Record<string, unknown>;
}

/**
 * Parses an {@link OverviewSubject}.
 */
export function parseOverviewSubject(value: unknown): OverviewSubject {
  const obj = asObject(value, "OverviewSubject");
  const usageObj = optObject(obj, "usage", "OverviewSubject");
  return {
    kind: reqString(obj, "kind", "OverviewSubject"),
    id: reqString(obj, "id", "OverviewSubject"),
    displayName: optString(obj, "display_name", "OverviewSubject"),
    identity: optObject(obj, "identity", "OverviewSubject"),
    accessPoints: stringList(obj, "access_points", "OverviewSubject"),
    lastSeen: optString(obj, "last_seen", "OverviewSubject"),
    lastSeenState: optString(obj, "last_seen_state", "OverviewSubject"),
    knownFrom: stringList(obj, "known_from", "OverviewSubject"),
    usage: usageObj !== null ? parseUsageTotals(usageObj) : null,
    raw: obj,
  };
}

/**
 * Paginated list of overview subjects.
 */
export interface OverviewSubjectPage {
  kind: string;
  since: string | null;
  subjects: OverviewSubject[];
  usageAvailable: boolean | null;
  usageTruncated: boolean | null;
  derivedFrom: string[];
  limitations: string[];
  nextCursor: string | null;
  raw: Record<string, unknown>;
}

/**
 * Parses an {@link OverviewSubjectPage}.
 */
export function parseOverviewSubjectPage(value: unknown): OverviewSubjectPage {
  const obj = asObject(value, "OverviewSubjectPage");
  const subjVal = obj["subjects"];
  let subjects: OverviewSubject[] = [];
  if (subjVal !== undefined && subjVal !== null) {
    if (!Array.isArray(subjVal)) {
      throw decodeError("OverviewSubjectPage.subjects: expected array");
    }
    subjects = subjVal.map((s) => parseOverviewSubject(s));
  }
  return {
    kind: reqString(obj, "kind", "OverviewSubjectPage"),
    since: optString(obj, "since", "OverviewSubjectPage"),
    subjects,
    usageAvailable: optBoolean(obj, "usage_available", "OverviewSubjectPage"),
    usageTruncated: optBoolean(obj, "usage_truncated", "OverviewSubjectPage"),
    derivedFrom: stringList(obj, "derived_from", "OverviewSubjectPage"),
    limitations: stringList(obj, "limitations", "OverviewSubjectPage"),
    nextCursor: optString(obj, "next_cursor", "OverviewSubjectPage"),
    raw: obj,
  };
}

/**
 * Detailed overview of a single caller subject.
 */
export interface OverviewSubjectDetail {
  kind: string;
  id: string;
  displayName?: string | null;
  identity: Record<string, unknown> | null;
  aliases?: string[];
  identityBindings?: Record<string, unknown>[];
  userIdentityProviders?: Record<string, unknown>[];
  accessPoints: Record<string, unknown>[];
  since: string | null;
  lastSeen: string | null;
  lastSeenState?: string | null;
  usage: UsageTotals | null;
  notes: string[];
  knownFrom: string[];
  raw: Record<string, unknown>;
}

/**
 * Parses an {@link OverviewSubjectDetail}.
 */
export function parseOverviewSubjectDetail(
  value: unknown,
): OverviewSubjectDetail {
  const obj = asObject(value, "OverviewSubjectDetail");
  const usageObj = optObject(obj, "usage", "OverviewSubjectDetail");
  return {
    kind: reqString(obj, "kind", "OverviewSubjectDetail"),
    id: reqString(obj, "id", "OverviewSubjectDetail"),
    displayName: optString(obj, "display_name", "OverviewSubjectDetail"),
    identity: optObject(obj, "identity", "OverviewSubjectDetail"),
    aliases: stringList(obj, "aliases", "OverviewSubjectDetail"),
    identityBindings: objectList(obj, "identity_bindings", "OverviewSubjectDetail"),
    userIdentityProviders: objectList(obj, "user_identity_providers", "OverviewSubjectDetail"),
    accessPoints: objectList(obj, "access_points", "OverviewSubjectDetail"),
    since: optString(obj, "since", "OverviewSubjectDetail"),
    lastSeen: optString(obj, "last_seen", "OverviewSubjectDetail"),
    lastSeenState: optString(obj, "last_seen_state", "OverviewSubjectDetail"),
    usage: usageObj !== null ? parseUsageTotals(usageObj) : null,
    notes: stringList(obj, "notes", "OverviewSubjectDetail"),
    knownFrom: stringList(obj, "known_from", "OverviewSubjectDetail"),
    raw: obj,
  };
}

/**
 * Helper to parse a JSON array using an element parser.
 */
export function parseList<T>(
  value: unknown,
  context: string,
  itemParser: (item: unknown) => T,
): T[] {
  if (!Array.isArray(value)) {
    throw decodeError(`${context}: expected JSON array`);
  }
  return value.map((item) => itemParser(item));
}

/**
 * A budget's counters in its current window. Amounts are exact decimal
 * strings. Operator-only fields are null or empty for a member: unknown, not zero.
 */
export interface BudgetWindowStatus {
  id: string;
  limit: string;
  spent: string;
  reserved: string;
  remaining: string;
  overLimit: boolean;
  windowStart: string | null;
  windowEnd: string | null;
  raw: Record<string, unknown>;
}

/**
 * A budget's counters in its current window. Amounts are exact decimal
 * strings. Operator-only fields are null or empty for a member: unknown, not zero.
 */
export interface BudgetStatus {
  id: string;
  displayName: string | null;
  parent: string | null;
  unit: string;
  currency: string | null;
  limit: string | null;
  spent: string | null;
  reserved: string | null;
  remaining: string | null;
  overLimit: boolean;
  windowStart: string | null;
  windowEnd: string | null;
  windows?: BudgetWindowStatus[];
  partition?: string | null;
  scopeKey?: string | null;
  includeToolCalls?: boolean | null;
  includeAgentCalls?: boolean | null;
  includeSkillCalls?: boolean | null;
  overrideGroup?: string | null;
  precedence?: number | null;
  unknownCostRequests: number | null;
  /** Operator-only. Requests in `spent` that were settled with an estimate. */
  estimatedRequests: number | null;
  onUnknownCost?: string | null;
  thresholds?: number[] | null;
  thresholdEvents: Array<Record<string, unknown>>;
  children: Array<Record<string, unknown>>;
  /** Empty when nobody has spent. When they are not known, `raw` has no `top_spenders` and a note says why. */
  topSpenders: Array<Record<string, unknown>>;
  licensedRosterId?: string | null;
  licensedSeatsTotal?: number | null;
  zeroUsageSeatsTotal?: number | null;
  zeroUsageSeatsTruncated?: boolean;
  zeroUsageSeats?: Array<Record<string, unknown>>;
  notes?: string[];
  raw: Record<string, unknown>;
}

function budgetObjectList(obj: Record<string, unknown>, key: string): Array<Record<string, unknown>> {
  const val = obj[key];
  return Array.isArray(val)
    ? val.filter((x): x is Record<string, unknown> => typeof x === "object" && x !== null && !Array.isArray(x))
    : [];
}

function optIntList(obj: Record<string, unknown>, key: string, ctx: string): number[] | null {
  const val = obj[key];
  if (val === undefined || val === null) {
    return null;
  }
  if (!Array.isArray(val)) {
    throw decodeError(`${ctx}.${key}: expected array`);
  }
  const out: number[] = [];
  for (let i = 0; i < val.length; i++) {
    const item = val[i];
    if (typeof item !== "number" || !Number.isSafeInteger(item)) {
      throw decodeError(`${ctx}.${key}[${i}]: expected safe integer`);
    }
    out.push(item);
  }
  return out;
}

export function parseBudgetStatus(data: unknown): BudgetStatus {
  const obj = asObject(data, "BudgetStatus");
  const window = optObject(obj, "window", "BudgetStatus") ?? {};
  const windows = budgetObjectList(obj, "windows").map((w, i) => {
    const c = `BudgetStatus.windows[${i}]`;
    const ww = optObject(w, "window", c) ?? {};
    return {
      id: reqString(w, "id", c),
      limit: reqString(w, "limit", c),
      spent: reqString(w, "spent", c),
      reserved: reqString(w, "reserved", c),
      remaining: reqString(w, "remaining", c),
      overLimit: optBoolean(w, "over_limit", c) === true,
      windowStart: optString(ww, "start", `${c}.window`),
      windowEnd: optString(ww, "end", `${c}.window`),
      raw: w,
    };
  });
  return {
    id: reqString(obj, "id", "BudgetStatus"),
    displayName: optString(obj, "display_name", "BudgetStatus"),
    parent: optString(obj, "parent", "BudgetStatus"),
    unit: reqString(obj, "unit", "BudgetStatus"),
    currency: optString(obj, "currency", "BudgetStatus"),
    limit: optString(obj, "limit", "BudgetStatus"),
    spent: optString(obj, "spent", "BudgetStatus"),
    reserved: optString(obj, "reserved", "BudgetStatus"),
    remaining: optString(obj, "remaining", "BudgetStatus"),
    overLimit: optBoolean(obj, "over_limit", "BudgetStatus") === true,
    windowStart: optString(window, "start", "BudgetStatus.window"),
    windowEnd: optString(window, "end", "BudgetStatus.window"),
    windows,
    partition: optString(obj, "partition", "BudgetStatus"),
    scopeKey: optString(obj, "scope_key", "BudgetStatus"),
    includeToolCalls: optBoolean(obj, "include_tool_calls", "BudgetStatus"),
    includeAgentCalls: optBoolean(obj, "include_agent_calls", "BudgetStatus"),
    includeSkillCalls: optBoolean(obj, "include_skill_calls", "BudgetStatus"),
    overrideGroup: optString(obj, "override_group", "BudgetStatus"),
    precedence: optInt(obj, "precedence", "BudgetStatus"),
    unknownCostRequests: optInt(obj, "unknown_cost_requests", "BudgetStatus"),
    estimatedRequests: optInt(obj, "estimated_requests", "BudgetStatus"),
    onUnknownCost: optString(obj, "on_unknown_cost", "BudgetStatus"),
    thresholds: optIntList(obj, "thresholds", "BudgetStatus"),
    thresholdEvents: budgetObjectList(obj, "threshold_events"),
    children: budgetObjectList(obj, "children"),
    topSpenders: budgetObjectList(obj, "top_spenders"),
    licensedRosterId: optString(obj, "licensed_roster_id", "BudgetStatus"),
    licensedSeatsTotal: optInt(obj, "licensed_seats_total", "BudgetStatus"),
    zeroUsageSeatsTotal: optInt(obj, "zero_usage_seats_total", "BudgetStatus"),
    zeroUsageSeatsTruncated: optBoolean(obj, "zero_usage_seats_truncated", "BudgetStatus") === true,
    zeroUsageSeats: budgetObjectList(obj, "zero_usage_seats"),
    notes: stringList(obj, "notes", "BudgetStatus"),
    raw: obj,
  };
}

export {
  asObject,
  decodeError,
  intMap,
  objectList,
  optBoolean,
  optInt,
  optNumber,
  optObject,
  optString,
  reqInt,
  reqString,
  stringList,
  stringMap,
};

/** Fail closed on malformed or contradictory availability metadata. */
export function parseCapabilityList(value: unknown): CapabilityList {
  const obj = asObject(value, "CapabilityList");
  if (!Array.isArray(obj["capabilities"])) throw decodeError("capabilities: expected array");
  const capabilities = obj["capabilities"].map((value) => {
    const c = asObject(value, "capability");
    if (!reqString(c, "id", "capability") || !reqString(c, "module", "capability")) throw decodeError("capability id and module must not be empty");
    for (const key of ["enabled", "configured", "ready", "simulated"]) if (typeof c[key] !== "boolean") throw decodeError(`capability.${key}: expected boolean`);
    const expected = !c["enabled"] ? "disabled" : c["simulated"] ? "simulated" : c["configured"] && c["ready"] ? "ready" : "unavailable";
    if (c["state"] !== expected || (c["simulated"] && !c["enabled"]) || (c["ready"] && (!c["enabled"] || !c["configured"] || c["simulated"]))) throw decodeError("contradictory capability availability");
    return structuredClone(c) as CapabilityList["capabilities"][number];
  });
  return { capabilities };
}


export interface ResourcePage<T> { records: T[]; nextCursor: string | null; scanned: number | null }
export function parseResourcePage<T>(value: unknown, parseRecord: (value: unknown) => T): ResourcePage<T> {
  const obj = asObject(value, "ResourcePage");
  if (!Array.isArray(obj["records"])) throw decodeError("ResourcePage.records: expected array");
  return { records: obj["records"].map(parseRecord), nextCursor: optString(obj, "next_cursor", "ResourcePage") || null, scanned: optInt(obj, "scanned", "ResourcePage") };
}


export interface AccessPointCallerView { id: string; displayName: string | null; endpoints: { kind: string; url: string }[] }
export function parseAccessPointCallerView(value: unknown): AccessPointCallerView {
  const obj = asObject(value, "AccessPointCallerView");
  const spec = optObject(obj, "spec", "AccessPointCallerView");
  if (!spec && !Array.isArray(obj["endpoints"])) throw decodeError("AccessPointCallerView.endpoints: expected array");
  return { id: reqString(obj, "id", "AccessPointCallerView"),
    displayName: optString(obj, "display_name", "AccessPointCallerView") ?? (spec ? optString(spec, "display_name", "AccessPointSpec") : null),
    endpoints: objectList(obj, "endpoints", "AccessPointCallerView").map((endpoint) => ({ kind: reqString(endpoint, "kind", "endpoint"), url: reqString(endpoint, "url", "endpoint") })),
  };
}

export interface OperatorWarning {
  code: string;
  severity: string;
  surfaceId: string | null;
  identityRef: string | null;
  budgetId: string | null;
  message: string;
  remediation: string | null;
}

export interface OverviewDiagnostics {
  warnings: OperatorWarning[];
}

export function parseOperatorWarning(value: unknown): OperatorWarning {
  const obj = asObject(value, "OperatorWarning");
  return {
    code: reqString(obj, "code", "OperatorWarning"),
    severity: reqString(obj, "severity", "OperatorWarning"),
    surfaceId: optString(obj, "surface_id", "OperatorWarning"),
    identityRef: optString(obj, "identity_ref", "OperatorWarning"),
    budgetId: optString(obj, "budget_id", "OperatorWarning"),
    message: reqString(obj, "message", "OperatorWarning"),
    remediation: optString(obj, "remediation", "OperatorWarning"),
  };
}

export function parseOverviewDiagnostics(value: unknown): OverviewDiagnostics {
  const obj = asObject(value, "OverviewDiagnostics");
  return {
    warnings: objectList(obj, "warnings", "OverviewDiagnostics").map(parseOperatorWarning),
  };
}
