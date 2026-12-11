import type { BudgetWire } from "./wire.js";
import { assertCanonicalSpecification, foldWireKey } from './wire-guards.js';
/**
 * Types and parsers for the administrative operations: budgets, model
 * surface and tool connection writes, hook policies, access policies, usage configuration.
 *
 * Specifications you write (`BudgetSpec`, `ModelSurfaceSpec`,
 * `ToolConnectionSpec`, `HookPolicySpec`, `AccessPolicy`) use the stored JSON field names
 * (snake_case), exactly as the API and the Go SDK do, so a read-modify-write
 * never drops a field. Results of dry runs and status reads are camelCase.
 * An absent optional value is `undefined`, never `0` or an empty string.
 * Secrets are references (`secret_ref`, `auth_secret_ref`), never values.
 */
import {
  asObject,
  decodeError,
  objectList,
  optBoolean,
  optInt,
  optObject,
  optRevision,
  optString,
  reqInt,
  reqRevision,
  reqString,
  stringList,
  stringMap,
  type Plane,
  type Revision,
} from "./models.js";

function u<T>(value: T | null): T | undefined {
  return value === null ? undefined : value;
}

function reqBoolean(obj: Record<string, unknown>, key: string, context: string): boolean {
  const val = obj[key];
  if (typeof val !== "boolean") {
    throw decodeError(`${context}.${key}: expected boolean`);
  }
  return val;
}

function reqObject(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): Record<string, unknown> {
  return asObject(obj[key], `${context}.${key}`);
}

function optNum(obj: Record<string, unknown>, key: string, context: string): number | undefined {
  const val = obj[key];
  if (val === undefined || val === null) {
    return undefined;
  }
  if (typeof val !== "number" || !Number.isFinite(val)) {
    throw decodeError(`${context}.${key}: expected number`);
  }
  return val;
}

// ---------------------------------------------------------------- budgets

/** A group selector: a source-qualified group from the verified token. */
export interface GroupRef {
  source: string;
  id: string;
}

/** Server-derived budget DTOs. Amounts remain exact strings; empty/null stay distinct. */
export type BudgetLimit = NonNullable<BudgetWire["limit"]>;
export type BudgetWindowSpec = NonNullable<BudgetWire["window"]>;
export type BudgetWindowedLimit = NonNullable<BudgetWire["windows"]>[number];
export interface BudgetPreviewWindowEntry {
  id?: string;
  limit: BudgetLimit;
  window: BudgetWindowSpec;
}
export type BudgetMeteringBasis = "net" | "gross";
export type BudgetMembers = NonNullable<BudgetWire["members"]>;
export type BudgetSpec = Omit<BudgetWire, "metering_basis"> & {
  metering_basis?: BudgetMeteringBasis | (string & {});
  [extension: string]: unknown;
};
export type Budget = BudgetSpec;

/** A stored budget with the revision to pass to {@link AiplexClient.putBudget} and `deleteBudget`. */
export interface BudgetRecord {
  id: string;
  revision: Revision;
  tenantId?: string;
  kind?: string;
  spec: BudgetSpec;
  raw: Record<string, unknown>;
}

export function parseBudgetSpec(value: unknown, context = "BudgetSpec"): BudgetSpec {
  const obj = asObject(value, context);
  assertCanonicalSpecification('Budget', obj);
  reqString(obj, "id", context);
  optString(obj, "metering_basis", context);
  const validateWindow = (entry: Record<string, unknown>, label: string) => {
    const limit = reqObject(entry, "limit", label);
    reqString(limit, "unit", `${label}.limit`); reqString(limit, "amount", `${label}.limit`);
    parseBudgetWindow(entry["window"], `${label}.window`);
  };
  if (Array.isArray(obj["windows"]) && obj["windows"].length > 0) {
    for (const [i, value] of obj["windows"].entries()) {
      const entry = asObject(value, `${context}.windows[${i}]`);
      reqString(entry, "id", `${context}.windows[${i}]`);
      validateWindow(entry, `${context}.windows[${i}]`);
    }
  } else validateWindow(obj, context);
  return structuredClone(obj) as BudgetSpec;
}

/**
 * Drops object members whose value is null (at any depth), keeping every
 * other member, known or not, so a read-modify-write loses nothing. A null
 * becomes "absent" (`undefined`), never `0` or an empty string.
 */
function withoutNulls(value: unknown): unknown {
  if (Array.isArray(value)) {
    return value.map(withoutNulls);
  }
  if (value !== null && typeof value === "object") {
    const out: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(value as Record<string, unknown>)) {
      if (v !== null) {
        out[k] = withoutNulls(v);
      }
    }
    return out;
  }
  return value;
}

function parseBudgetWindow(value: unknown, context: string): BudgetWindowSpec {
  const obj = asObject(value, context);
  reqString(obj, "kind", context);
  optString(obj, "unit", context);
  optString(obj, "time_zone", context);
  optInt(obj, "hours", context);
  optInt(obj, "minutes", context);
  optString(obj, "anchor", context);
  optInt(obj, "day_of_month", context);
  optString(obj, "weekday", context);
  optInt(obj, "reset_hour", context);
  return withoutNulls(obj) as unknown as BudgetWindowSpec;
}

export function parseBudgetRecord(value: unknown): BudgetRecord {
  const obj = asObject(value, "BudgetRecord");
  return {
    id: reqString(obj, "id", "BudgetRecord"),
    revision: reqRevision(obj, "revision", "BudgetRecord"),
    tenantId: u(optString(obj, "tenant_id", "BudgetRecord")),
    kind: u(optString(obj, "kind", "BudgetRecord")),
    spec: parseBudgetSpec(obj["spec"], "BudgetRecord.spec"),
    raw: obj,
  };
}

/** A hypothetical caller. Nothing in it is verified. */
export interface BudgetPreviewSubject {
  principal?: string;
  groups?: GroupRef[];
  actor_groups?: GroupRef[];
  agent?: string;
  client?: string;
}

/** Asks which budgets a request would draw from. */
export interface BudgetPreviewInput {
  subject: BudgetPreviewSubject;
  accessPoint?: string;
  /** llmplex (default), mcplex, a2aplex or skillsplex. */
  plane?: Plane;
  provider?: string;
  surface?: string;
  model?: string;
  /** A specification validated as if saved and included in the answer; never stored. */
  draft?: BudgetSpec;
}

export function toWireBudgetPreview(input: BudgetPreviewInput): Record<string, unknown> {
  if (input.draft) assertCanonicalSpecification('Budget', input.draft);
  const body: Record<string, unknown> = { subject: input.subject };
  if (input.accessPoint !== undefined && input.accessPoint !== "") {
    body["access_point"] = input.accessPoint;
  }
  if (input.plane !== undefined) {
    if (
      input.plane !== "llmplex" &&
      input.plane !== "mcplex" &&
      input.plane !== "a2aplex" &&
      input.plane !== "skillsplex"
    ) {
      throw new TypeError("plane must be llmplex, mcplex, a2aplex or skillsplex");
    }
    body["plane"] = input.plane;
  }
  if (input.provider !== undefined && input.provider !== "") {
    body["provider"] = input.provider;
  }
  if (input.surface !== undefined && input.surface !== "") {
    body["surface"] = input.surface;
  }
  if (input.model !== undefined && input.model !== "") {
    body["model"] = input.model;
  }
  if (input.draft !== undefined) {
    body["draft"] = input.draft;
  }
  return body;
}

/** One concrete resolved window interval for a matched budget at preview evaluation time. */
export interface BudgetPreviewResolvedWindow {
  windowId?: string;
  windowStart: string;
  windowEnd: string;
  unit: string;
  currency?: string;
  limit: string;
}

/** A matched budget overridden by a higher-precedence member of the same override_group. */
export interface BudgetPreviewSuperseded {
  id: string;
  displayName?: string;
  overrideGroup: string;
  precedence: number;
  winnerId: string;
  winnerPrecedence: number;
  reasons?: string[];
}

/** An equal-precedence tie inside an override_group. */
export interface BudgetPreviewConflict {
  overrideGroup: string;
  precedence: number;
  budgetIds: string[];
  message: string;
}

/** Precedence resolution summary for one matched override_group. */
export interface BudgetPreviewOverrideGroup {
  overrideGroup: string;
  winnerId?: string;
  winnerPrecedence?: number;
  superseded?: BudgetPreviewSuperseded[];
  conflict?: BudgetPreviewConflict;
}

/** One budget the hypothetical request would draw from. */
export interface BudgetPreviewDraw {
  id: string;
  displayName?: string;
  parent?: string;
  direct: boolean;
  reasons: string[];
  viaChild?: string;
  unit: string;
  currency?: string;
  limit: string;
  window: BudgetWindowSpec;
  windows?: BudgetPreviewWindowEntry[];
  windowStart?: string;
  windowEnd?: string;
  resolvedWindows?: BudgetPreviewResolvedWindow[];
  partition?: string;
  overrideGroup?: string;
  counterScope?: string;
  precedence?: number;
  includeToolCalls?: boolean;
  includeAgentCalls?: boolean;
  includeSkillCalls?: boolean;
  /** True for the draft budget. */
  draft: boolean;
}

/** A matched budget that does not count this plane. */
export interface BudgetPreviewSkipped {
  id: string;
  reason: string;
}

/** The draft's validation result. */
export interface BudgetPreviewDraft {
  valid: boolean;
  field?: string;
  error?: string;
}

/** The dry-run answer of {@link AiplexClient.previewBudget}. */
export interface BudgetPreview {
  hypothetical: boolean;
  plane: string;
  accessPoint?: string;
  project?: string;
  surface?: string;
  draws: BudgetPreviewDraw[];
  skipped: BudgetPreviewSkipped[];
  superseded?: BudgetPreviewSuperseded[];
  overrideGroups?: BudgetPreviewOverrideGroup[];
  conflicts?: BudgetPreviewConflict[];
  draft?: BudgetPreviewDraft;
  notes: string[];
  raw: Record<string, unknown>;
}

function parseBudgetPreviewResolvedWindow(
  w: Record<string, unknown>,
  context: string,
): BudgetPreviewResolvedWindow {
  const windowId = u(optString(w, "window_id", context));
  const currency = u(optString(w, "currency", context));
  return {
    ...(windowId !== undefined ? { windowId } : {}),
    windowStart: reqString(w, "window_start", context),
    windowEnd: reqString(w, "window_end", context),
    unit: reqString(w, "unit", context),
    ...(currency !== undefined ? { currency } : {}),
    limit: reqString(w, "limit", context),
  };
}

function parseBudgetPreviewSuperseded(
  s: Record<string, unknown>,
  context: string,
): BudgetPreviewSuperseded {
  const displayName = u(optString(s, "display_name", context));
  const reasonsRaw = s["reasons"];
  const reasons =
    reasonsRaw !== undefined && reasonsRaw !== null
      ? stringList(s, "reasons", context)
      : undefined;
  return {
    id: reqString(s, "id", context),
    ...(displayName !== undefined ? { displayName } : {}),
    overrideGroup: reqString(s, "override_group", context),
    precedence: reqInt(s, "precedence", context),
    winnerId: reqString(s, "winner_id", context),
    winnerPrecedence: reqInt(s, "winner_precedence", context),
    ...(reasons !== undefined ? { reasons } : {}),
  };
}

function parseBudgetPreviewConflict(
  c: Record<string, unknown>,
  context: string,
): BudgetPreviewConflict {
  return {
    overrideGroup: reqString(c, "override_group", context),
    precedence: reqInt(c, "precedence", context),
    budgetIds: stringList(c, "budget_ids", context),
    message: reqString(c, "message", context),
  };
}

function parseBudgetPreviewOverrideGroup(
  g: Record<string, unknown>,
  context: string,
): BudgetPreviewOverrideGroup {
  const winnerId = u(optString(g, "winner_id", context));
  const winnerPrecedence = u(optInt(g, "winner_precedence", context));
  const supersededRaw = g["superseded"];
  const superseded =
    supersededRaw !== undefined && supersededRaw !== null
      ? objectList(g, "superseded", context).map((s, idx) =>
          parseBudgetPreviewSuperseded(s, `${context}.superseded[${idx}]`),
        )
      : undefined;
  const conflictObj = optObject(g, "conflict", context);
  const conflict =
    conflictObj !== null
      ? parseBudgetPreviewConflict(conflictObj, `${context}.conflict`)
      : undefined;
  return {
    overrideGroup: reqString(g, "override_group", context),
    ...(winnerId !== undefined ? { winnerId } : {}),
    ...(winnerPrecedence !== undefined ? { winnerPrecedence } : {}),
    ...(superseded !== undefined ? { superseded } : {}),
    ...(conflict !== undefined ? { conflict } : {}),
  };
}

export function parseBudgetPreview(value: unknown): BudgetPreview {
  const ctx = "BudgetPreview";
  const obj = asObject(value, ctx);
  const draftObj = optObject(obj, "draft", ctx);
  const surface = u(optString(obj, "surface", ctx));
  const supersededRaw = obj["superseded"];
  const superseded =
    supersededRaw !== undefined && supersededRaw !== null
      ? objectList(obj, "superseded", ctx).map((s, i) =>
          parseBudgetPreviewSuperseded(s, `${ctx}.superseded[${i}]`),
        )
      : undefined;
  const overrideGroupsRaw = obj["override_groups"];
  const overrideGroups =
    overrideGroupsRaw !== undefined && overrideGroupsRaw !== null
      ? objectList(obj, "override_groups", ctx).map((g, i) =>
          parseBudgetPreviewOverrideGroup(g, `${ctx}.override_groups[${i}]`),
        )
      : undefined;
  const conflictsRaw = obj["conflicts"];
  const conflicts =
    conflictsRaw !== undefined && conflictsRaw !== null
      ? objectList(obj, "conflicts", ctx).map((c, i) =>
          parseBudgetPreviewConflict(c, `${ctx}.conflicts[${i}]`),
        )
      : undefined;
  return {
    hypothetical: reqBoolean(obj, "hypothetical", ctx),
    plane: reqString(obj, "plane", ctx),
    accessPoint: u(optString(obj, "access_point", ctx)),
    project: u(optString(obj, "project", ctx)),
    ...(surface !== undefined ? { surface } : {}),
    draws: objectList(obj, "draws", ctx).map((d, i) => {
      const c = `${ctx}.draws[${i}]`;
      const windowsRaw = d["windows"];
      let windows: BudgetPreviewWindowEntry[] | undefined;
      if (windowsRaw !== undefined && windowsRaw !== null) {
        windows = objectList(d, "windows", c).map((w, j) => {
          const wc = `${c}.windows[${j}]`;
          const wId = u(optString(w, "id", wc));
          const wLimit = reqObject(w, "limit", wc);
          reqString(wLimit, "unit", `${wc}.limit`);
          reqString(wLimit, "amount", `${wc}.limit`);
          optString(wLimit, "currency", `${wc}.limit`);
          return {
            ...(wId !== undefined ? { id: wId } : {}),
            limit: withoutNulls(wLimit) as unknown as BudgetLimit,
            window: parseBudgetWindow(w["window"], `${wc}.window`),
          };
        });
      }
      const rawWindow = d["window"];
      const isEmptyWindow =
        rawWindow === undefined ||
        rawWindow === null ||
        (typeof rawWindow === "object" &&
          !Array.isArray(rawWindow) &&
          Object.keys(rawWindow as Record<string, unknown>).length === 0);
      const primaryWindow =
        windows !== undefined && windows.length > 0 && isEmptyWindow
          ? structuredClone(windows[0]!.window)
          : parseBudgetWindow(rawWindow, `${c}.window`);
      const windowStart = u(optString(d, "window_start", c));
      const windowEnd = u(optString(d, "window_end", c));
      const resolvedWindowsRaw = d["resolved_windows"];
      const resolvedWindows =
        resolvedWindowsRaw !== undefined && resolvedWindowsRaw !== null
          ? objectList(d, "resolved_windows", c).map((rw, j) =>
              parseBudgetPreviewResolvedWindow(rw, `${c}.resolved_windows[${j}]`),
            )
          : undefined;
      const partition = u(optString(d, "partition", c));
      const overrideGroup = u(optString(d, "override_group", c));
      const counterScope = u(optString(d, "counter_scope", c));
      const precedence = u(optInt(d, "precedence", c));
      const includeToolCalls = u(optBoolean(d, "include_tool_calls", c));
      const includeAgentCalls = u(optBoolean(d, "include_agent_calls", c));
      const includeSkillCalls = u(optBoolean(d, "include_skill_calls", c));
      return {
        id: reqString(d, "id", c),
        displayName: u(optString(d, "display_name", c)),
        parent: u(optString(d, "parent", c)),
        direct: reqBoolean(d, "direct", c),
        reasons: stringList(d, "reasons", c),
        viaChild: u(optString(d, "via_child", c)),
        unit: reqString(d, "unit", c),
        currency: u(optString(d, "currency", c)),
        limit: reqString(d, "limit", c),
        window: primaryWindow,
        ...(windows !== undefined ? { windows } : {}),
        ...(windowStart !== undefined ? { windowStart } : {}),
        ...(windowEnd !== undefined ? { windowEnd } : {}),
        ...(resolvedWindows !== undefined ? { resolvedWindows } : {}),
        ...(partition !== undefined ? { partition } : {}),
        ...(overrideGroup !== undefined ? { overrideGroup } : {}),
        ...(counterScope !== undefined ? { counterScope } : {}),
        ...(precedence !== undefined ? { precedence } : {}),
        ...(includeToolCalls !== undefined ? { includeToolCalls } : {}),
        ...(includeAgentCalls !== undefined ? { includeAgentCalls } : {}),
        ...(includeSkillCalls !== undefined ? { includeSkillCalls } : {}),
        draft: optBoolean(d, "draft", c) === true,
      };
    }),
    skipped: objectList(obj, "skipped", ctx).map((s, i) => ({
      id: reqString(s, "id", `${ctx}.skipped[${i}]`),
      reason: reqString(s, "reason", `${ctx}.skipped[${i}]`),
    })),
    ...(superseded !== undefined ? { superseded } : {}),
    ...(overrideGroups !== undefined ? { overrideGroups } : {}),
    ...(conflicts !== undefined ? { conflicts } : {}),
    draft:
      draftObj === null
        ? undefined
        : {
            valid: reqBoolean(draftObj, "valid", `${ctx}.draft`),
            field: u(optString(draftObj, "field", `${ctx}.draft`)),
            error: u(optString(draftObj, "error", `${ctx}.draft`)),
          },
    notes: stringList(obj, "notes", ctx),
    raw: obj,
  };
}

// --------------------------------------------------------- model surfaces

export const PROVIDER_BUSINESS_AI_CODE = "google-businessaicode";
export const PROVIDER_CLOUD_CODE_PA = "google-cloudcode-pa";

/** Pinned provider block of a surface. Unknown server fields are accepted. */
export interface ModelSurfaceProvider {
  /** openai, anthropic, azure-openai, bedrock, openai-compatible, gemini-developer, google-businessaicode or google-cloudcode-pa. */
  id: string;
  base_path?: string;
  api_version?: string;
  region?: string;
  organization?: string;
  project?: string;
  anthropic_version?: string;
  anthropic_betas?: string[];
  stream_usage?: string;
  limit_header_passthrough?: boolean;
  usage_semantics?: string;
  [field: string]: unknown;
}

/** The surface block of a model surface specification. */
export interface ModelSurfaceBlock {
  id: string;
  protocol: string;
  origin: string;
  models?: string[];
  model_labels?: Record<string, Record<string, string>>;
  /** Catalog operations exactly as the provider descriptor returns them. */
  operations?: Array<Record<string, unknown>>;
  /** A non-Google provider; absent for a Google Cloud surface. */
  provider?: ModelSurfaceProvider;
  websocket?: {
    metering?: string;
    max_session_seconds?: number;
    token_allowance?: number;
    [field: string]: unknown;
  };
  api_version?: string;
  project?: string;
  location?: string;
  publisher?: string;
  data_prefixes?: string[];
  agents?: string[];
  endpoint?: string;
  business_ai_code?: Record<string, unknown>;
  limits?: Record<string, unknown>;
  [field: string]: unknown;
}

/** A credential reference. `secret_ref` names a tenant secret, never a value. */
export interface ModelSurfaceAuth {
  type: string;
  in?: string;
  name?: string;
  prefix?: string;
  secret_ref?: string;
  [field: string]: unknown;
}

/** Opts a provider surface into advisory enforcement of provider limit signals. */
export interface ModelCapacityPolicySpec {
  cooldown_enabled?: boolean;
  max_cooldown_seconds?: number;
  headroom_fraction?: number;
  min_weight?: number;
  default_weight?: number;
  signal_max_age_seconds?: number;
  [field: string]: unknown;
}

/**
 * The spec of a model-surface resource. A provider surface has exactly one of
 * `auth` and `identity_ref`; the server validates this.
 */
export interface ModelSurfaceSpec {
  surface: ModelSurfaceBlock;
  identity_ref?: string;
  network_profile_ref?: string;
  billing_project?: string;
  auth?: ModelSurfaceAuth;
  capacity_policy?: ModelCapacityPolicySpec;
  [field: string]: unknown;
}

/** One provider limit window. An absent member is unknown, not zero. */
export interface LimitWindow {
  limit?: number;
  remaining?: number;
  resetAt?: string;
}

/** The last provider rate-limit observation for a surface. */
export interface ProviderLimits {
  provider: string;
  observedAt: string;
  httpStatus?: number;
  classification?: string;
  retryAfterMs?: number;
  requests?: LimitWindow;
  tokens?: LimitWindow;
  inputTokens?: LimitWindow;
  outputTokens?: LimitWindow;
}

/** The capacity policy with server defaults applied. Absent members were not set. */
export interface CapacityPolicy {
  cooldownEnabled?: boolean;
  maxCooldownSeconds?: number;
  headroomFraction?: number;
  minWeight?: number;
  defaultWeight?: number;
  signalMaxAgeSeconds?: number;
}

/** The capacity gate's cooldown phase (none, cooling, half-open or probing). */
export interface CooldownState {
  phase: string;
  until?: string;
  retryAfterMs?: number;
}

/** The policy a surface enforces and its cooldown; both absent while the policy is off. */
export interface CapacityPolicyState {
  enabled: boolean;
  policy?: CapacityPolicy;
  cooldown?: CooldownState;
}

/** A surface's capacity state on the replica that answered. Advisory. */
export interface SurfaceCapacity {
  surfaceId: string;
  observed: boolean;
  scope: string;
  limits?: ProviderLimits;
  capacityPolicy: CapacityPolicyState;
  raw: Record<string, unknown>;
}

function parseLimitWindow(obj: Record<string, unknown>, key: string, context: string): LimitWindow | undefined {
  const w = optObject(obj, key, context);
  if (w === null) {
    return undefined;
  }
  const c = `${context}.${key}`;
  return {
    limit: u(optInt(w, "limit", c)),
    remaining: u(optInt(w, "remaining", c)),
    resetAt: u(optString(w, "reset_at", c)),
  };
}

export function parseSurfaceCapacity(value: unknown): SurfaceCapacity {
  const ctx = "SurfaceCapacity";
  const obj = asObject(value, ctx);
  const limitsObj = optObject(obj, "limits", ctx);
  const lc = `${ctx}.limits`;
  const policyState = reqObject(obj, "capacity_policy", ctx);
  const pc = `${ctx}.capacity_policy`;
  const policyObj = optObject(policyState, "policy", pc);
  const cooldownObj = optObject(policyState, "cooldown", pc);
  return {
    surfaceId: reqString(obj, "surface_id", ctx),
    observed: reqBoolean(obj, "observed", ctx),
    scope: reqString(obj, "scope", ctx),
    limits:
      limitsObj === null
        ? undefined
        : {
            provider: reqString(limitsObj, "provider", lc),
            observedAt: reqString(limitsObj, "observed_at", lc),
            httpStatus: u(optInt(limitsObj, "http_status", lc)),
            classification: u(optString(limitsObj, "classification", lc)),
            retryAfterMs: u(optInt(limitsObj, "retry_after_ms", lc)),
            requests: parseLimitWindow(limitsObj, "requests", lc),
            tokens: parseLimitWindow(limitsObj, "tokens", lc),
            inputTokens: parseLimitWindow(limitsObj, "input_tokens", lc),
            outputTokens: parseLimitWindow(limitsObj, "output_tokens", lc),
          },
    capacityPolicy: {
      enabled: reqBoolean(policyState, "enabled", pc),
      policy:
        policyObj === null
          ? undefined
          : {
              cooldownEnabled: u(optBoolean(policyObj, "cooldown_enabled", `${pc}.policy`)),
              maxCooldownSeconds: u(optInt(policyObj, "max_cooldown_seconds", `${pc}.policy`)),
              headroomFraction: optNum(policyObj, "headroom_fraction", `${pc}.policy`),
              minWeight: u(optInt(policyObj, "min_weight", `${pc}.policy`)),
              defaultWeight: u(optInt(policyObj, "default_weight", `${pc}.policy`)),
              signalMaxAgeSeconds: u(optInt(policyObj, "signal_max_age_seconds", `${pc}.policy`)),
            },
      cooldown:
        cooldownObj === null
          ? undefined
          : {
              phase: reqString(cooldownObj, "phase", `${pc}.cooldown`),
              until: u(optString(cooldownObj, "until", `${pc}.cooldown`)),
              retryAfterMs: u(optInt(cooldownObj, "retry_after_ms", `${pc}.cooldown`)),
            },
    },
    raw: obj,
  };
}

// ------------------------------------------------------ tool connections

/** Registered OAuth client metadata for an MCP tool connection. */
export interface ToolClientProfile {
  client_id?: string;
  name: string;
  redirect_uris: string[];
  token_endpoint_auth_method?: string;
  application_type: string;
  scope?: string;
  [field: string]: unknown;
}

/** Schema drift / pin enforcement policy for a tool connection. */
export interface ToolSchemaPinPolicy {
  mode?: string;
  pins?: Record<string, string>;
  [field: string]: unknown;
}

/** Registry provenance metadata recorded for a tool connection. */
export interface ToolProvenance {
  registry: string;
  name: string;
  version: string;
  retrieved_at: string;
  sha256: string;
  [field: string]: unknown;
}

/** The managed execution block of a tool connection. */
export interface ToolConnectionExecution {
  id?: string;
  endpoint?: string;
  /** A reference to an identity, never a credential. */
  identity_ref?: string;
  credential_mode?: string;
  allowed_tools?: string[];
  protocol_version?: string;
  mode?: string;
  max_response_bytes?: number;
  max_duration_seconds?: number;
  [field: string]: unknown;
}

/** The auth block of a tool connection. Every secret field is a reference. */
export interface ToolConnectionAuth {
  type: string;
  in?: string;
  name?: string;
  prefix?: string;
  secret_ref?: string;
  username?: string;
  token_endpoint?: string;
  client_id?: string;
  client_secret_ref?: string;
  client_auth_method?: string;
  scopes?: string[];
  resource?: string;
  audience?: string;
  subject_token_type?: string;
  requested_token_type?: string;
  identity_ref?: string;
  [field: string]: unknown;
}

/** One policy rule on tool calls. */
export interface ToolConnectionRule {
  id: string;
  description?: string;
  /** A CEL boolean expression. */
  when: string;
  /** allow or deny. */
  effect: string;
  message?: string;
}

/** Connection-level tool authorization. Patterns are exact names or prefixes ending in `*`. */
export interface ToolConnectionPolicy {
  allow?: string[];
  deny?: string[];
  read_only?: boolean;
  rules?: ToolConnectionRule[];
}

/** The spec of a tool-connection resource. */
export interface ToolConnectionSpec {
  id: string;
  resource_url?: string;
  issuer?: string;
  client_registration_ref?: string;
  client?: ToolClientProfile;
  network_profile_ref?: string;
  execution?: ToolConnectionExecution;
  auth?: ToolConnectionAuth;
  tools?: ToolConnectionPolicy;
  schema_pin?: ToolSchemaPinPolicy;
  provenance?: ToolProvenance;
  [field: string]: unknown;
}

// ---------------------------------------------------------- hook policies

/** One redact rule: a built-in or RE2 pattern, and mask or deny on a match. */
export interface RedactRuleSpec {
  id: string;
  builtin?: string;
  pattern?: string;
  action: string;
  placeholder?: string;
}

/** An http sidecar hook. `auth_secret_ref` is a secret reference. */
export interface HookHttpSpec {
  endpoint: string;
  format?: string;
  auth_secret_ref?: string;
  fail_open?: boolean;
  presidio?: Record<string, unknown>;
  llm_guard?: Record<string, unknown>;
}

/** Block-only inspection using a regional template and dedicated identity reference. */
export interface HookModelArmorSpec {
  template: string;
  identity_ref: string;
  action: 'deny';
}

/** One configured hook. */
export interface HookSpec {
  id: string;
  /** redact, size_limit, http or model_armor. */
  type: string;
  /** request and/or response. */
  phases: string[];
  timeout_ms?: number;
  on_uninspectable?: string;
  message?: string;
  redact?: { rules: RedactRuleSpec[] };
  size_limit?: { max_chars?: number; max_parts?: number };
  http?: HookHttpSpec;
  model_armor?: HookModelArmorSpec;
}

/** An ordered list of hooks bound to a scope. */
export interface HookPolicySpec {
  id: string;
  description?: string;
  /** kind is tenant, access_point, model_surface or tool_connection; `id` is absent for the tenant scope. */
  scope: { kind: string; id?: string };
  planes?: string[];
  streaming?: string;
  non_text?: string;
  hooks: HookSpec[];
}

/** A stored hook policy with the revision to pass to put and delete. */
export interface HookPolicyRecord {
  id: string;
  revision: Revision;
  policy: HookPolicySpec;
  raw: Record<string, unknown>;
}

export function parseHookPolicyRecord(value: unknown): HookPolicyRecord {
  const ctx = "HookPolicyRecord";
  const obj = asObject(value, ctx);
  const spec = reqObject(obj, "spec", ctx);
  const sc = `${ctx}.spec`;
  reqString(spec, "id", sc);
  reqString(reqObject(spec, "scope", sc), "kind", `${sc}.scope`);
  objectList(spec, "hooks", sc).forEach((h, i) => {
    reqString(h, "id", `${sc}.hooks[${i}]`);
    reqString(h, "type", `${sc}.hooks[${i}]`);
    stringList(h, "phases", `${sc}.hooks[${i}]`);
    optInt(h, "timeout_ms", `${sc}.hooks[${i}]`);
  });
  return {
    id: reqString(obj, "id", ctx),
    revision: reqRevision(obj, "revision", ctx),
    policy: withoutNulls(spec) as unknown as HookPolicySpec,
    raw: obj,
  };
}

/** A dry-run sample. The server never stores it. */
export interface HookPolicyTestInput {
  /** 1 to 256 samples. */
  texts: string[];
  /** request (default) or response. */
  phase?: "request" | "response";
  /** llmplex (default) or mcplex. */
  plane?: "llmplex" | "mcplex";
}

export function toWireHookPolicyTest(input: HookPolicyTestInput): Record<string, unknown> {
  if (
    !input ||
    !Array.isArray(input.texts) ||
    input.texts.length === 0 ||
    input.texts.length > 256 ||
    input.texts.some((t) => typeof t !== "string")
  ) {
    throw new TypeError("texts must list 1 to 256 strings");
  }
  const body: Record<string, unknown> = { texts: input.texts };
  if (input.phase !== undefined) {
    if (input.phase !== "request" && input.phase !== "response") {
      throw new TypeError("phase must be request or response");
    }
    body["phase"] = input.phase;
  }
  if (input.plane !== undefined) {
    if (input.plane !== "llmplex" && input.plane !== "mcplex") {
      throw new TypeError("plane must be llmplex or mcplex");
    }
    body["plane"] = input.plane;
  }
  return body;
}

/** What one hook decided. */
export interface HookResult {
  id: string;
  policyRevision?: Revision;
  type: string;
  phase: string;
  decision: string;
  rules: Array<{ id: string; count: number }>;
  durationMs: number;
  failOpenUsed: boolean;
}

/**
 * What a policy decided on a sample. `texts` is the output after transforms
 * and is `undefined` when the sample was refused.
 */
export interface HookPolicyTestResult {
  policy: string;
  phase: string;
  decision: string;
  code?: string;
  message?: string;
  texts?: string[];
  results: HookResult[];
  uninspectedParts: number;
  raw: Record<string, unknown>;
}

export function parseHookPolicyTestResult(value: unknown): HookPolicyTestResult {
  const ctx = "HookPolicyTestResult";
  const obj = asObject(value, ctx);
  return {
    policy: reqString(obj, "policy", ctx),
    phase: reqString(obj, "phase", ctx),
    decision: reqString(obj, "decision", ctx),
    code: u(optString(obj, "code", ctx)),
    message: u(optString(obj, "message", ctx)),
    texts: obj["texts"] === undefined || obj["texts"] === null ? undefined : stringList(obj, "texts", ctx),
    results: objectList(obj, "results", ctx).map((r, i) => {
      const c = `${ctx}.results[${i}]`;
      return {
        id: reqString(r, "id", c),
        policyRevision: u(optRevision(r, "policy_revision", c)),
        type: reqString(r, "type", c),
        phase: reqString(r, "phase", c),
        decision: reqString(r, "decision", c),
        rules: objectList(r, "rules", c).map((rule, j) => ({
          id: reqString(rule, "id", `${c}.rules[${j}]`),
          count: reqInt(rule, "count", `${c}.rules[${j}]`),
        })),
        durationMs: reqInt(r, "duration_ms", c),
        failOpenUsed: optBoolean(r, "fail_open_used", c) === true,
      };
    }),
    uninspectedParts: reqInt(obj, "uninspected_parts", ctx),
    raw: obj,
  };
}

// ----------------------------------------------------------- usage config

/** The deployment's usage settings. */
export interface UsageConfig {
  /** Trace viewer link template containing `{trace_id}`; null or empty when no links are configured. */
  traceUrlTemplate?: string | null;
  feedback?: boolean | null;
  feedbackComments?: boolean | null;
  tagKeysAllowed?: string[] | null;
  raw: Record<string, unknown>;
}

export function parseUsageConfig(value: unknown): UsageConfig {
  const ctx = "UsageConfig";
  const obj = asObject(value, ctx);
  const tagKeysRaw = obj["tag_keys_allowed"];
  const tagKeysAllowed =
    tagKeysRaw === undefined || tagKeysRaw === null
      ? null
      : stringList(obj, "tag_keys_allowed", ctx);
  return {
    traceUrlTemplate: optString(obj, "trace_url_template", ctx),
    feedback: optBoolean(obj, "feedback", ctx),
    feedbackComments: optBoolean(obj, "feedback_comments", ctx),
    tagKeysAllowed,
    raw: obj,
  };
}

// -------------------------------------------------------- access policies

/** Pinpoints where in the tenant -> access_point -> surface/connection hierarchy a policy applies. */
export interface AccessPolicyScope {
  kind: string;
  id?: string;
}

/** A group selector, optionally qualified by identity source. */
export interface AccessPolicyGroupRef {
  source?: string;
  id: string;
}

/** Selects which verified callers a policy or rule matches. */
export interface AccessPolicySubjectSpec {
  any?: boolean;
  principals?: string[] | null;
  subjects?: string[] | null;
  groups?: AccessPolicyGroupRef[] | null;
  roles?: string[] | null;
  workloads?: string[] | null;
  scopes?: string[] | null;
}

/** Selects which models, surfaces, providers, tools, skills, or agents a rule matches. */
export interface AccessPolicyTargetSpec {
  any?: boolean;
  models?: string[] | null;
  native_models?: string[] | null;
  providers?: string[] | null;
  surfaces?: string[] | null;
  protocols?: string[] | null;
  operations?: string[] | null;
  model_labels?: Record<string, string[] | null>;
  connections?: string[] | null;
  tools?: string[] | null;
  tool_sets?: string[] | null;
  skills?: string[] | null;
  agents?: string[] | null;
  access_points?: string[] | null;
}

/** A single structured + optional CEL rule inside an access policy. */
export interface AccessPolicyRule {
  id: string;
  description?: string;
  planes?: string[] | null;
  effect: string;
  subjects?: AccessPolicySubjectSpec;
  except?: AccessPolicySubjectSpec | null;
  targets?: AccessPolicyTargetSpec;
  when?: string;
  message?: string;
  expires_at?: string | null;
}

/** A tenant-scoped, fail-closed access policy specification. */
export interface AccessPolicy {
  id?: string;
  description?: string;
  scope: AccessPolicyScope;
  planes?: string[] | null;
  mode: string;
  default_effect?: string;
  subjects?: AccessPolicySubjectSpec | null;
  rules?: AccessPolicyRule[] | null;
  expires_at?: string | null;
  [extension: string]: unknown;
}

/** A stored access policy with the revision to pass to put and delete. */
export interface AccessPolicyRecord {
  id: string;
  revision: Revision;
  tenantId?: string;
  kind?: string;
  spec: AccessPolicy;
  raw: Record<string, unknown>;
}

/** A bounded page of stored access policies. */
export interface AccessPolicyRecordPage {
  records: AccessPolicyRecord[];
  nextCursor?: string | null;
  scanned?: number | null;
}

/** Alias matching Go SDK PolicyPage naming. */
export type PolicyPage = AccessPolicyRecordPage;

/** Verified caller facts supplied to access policy dry-run evaluation. */
export interface AccessPolicyCallerFacts {
  principal?: string;
  subject?: string;
  kind?: string;
  workload?: string;
  groups_known: boolean;
  groups?: string[] | null;
  group_refs?: AccessPolicyGroupRef[] | null;
  roles?: string[] | null;
  scopes?: string[] | null;
  auth_method?: string;
}

/** Access point facts supplied to access policy dry-run evaluation. */
export interface AccessPolicyAccessPointFacts {
  id?: string;
  group_provider?: string;
  labels?: Record<string, string>;
}

/** Request transport metadata supplied to access policy dry-run evaluation. */
export interface AccessPolicyRequestFacts {
  tenant_id?: string;
  method?: string;
  path?: string;
  protocol?: string;
  operation?: string;
  alias?: string;
  client_kind?: string;
  trace_id?: string;
}

/** Model facts supplied to access policy evaluation or returned in group projections. */
export interface AccessPolicyModelFacts {
  id?: string;
  alias?: string;
  native_model?: string;
  provider?: string;
  protocol?: string;
  operation?: string;
  surface_id?: string;
  labels?: Record<string, string>;
}

/** Surface facts supplied to access policy dry-run evaluation. */
export interface AccessPolicySurfaceFacts {
  id?: string;
  provider?: string;
  protocol?: string;
  origin?: string;
  location?: string;
  publisher?: string;
}

/** MCP tool behavioral annotations. */
export interface AccessPolicyToolAnnotations {
  read_only_hint: boolean;
  destructive_hint: boolean;
  idempotent_hint: boolean;
  open_world_hint: boolean;
}

/** Tool facts supplied to access policy dry-run evaluation. */
export interface AccessPolicyToolFacts {
  connection_id?: string;
  name?: string;
  title?: string;
  tool_set?: string;
  annotations?: AccessPolicyToolAnnotations;
}

/** Trust telemetry facts for shared skills or agents. */
export interface AccessPolicyTrustFacts {
  available: boolean;
  verified: boolean;
  tier?: string;
  digest?: string;
  attested: boolean;
  quarantined: boolean;
  has_metrics: boolean;
  deduplicated_uses: number;
  distinct_principals: number;
  distinct_non_owner_principals: number;
  score?: number | null;
  trust_score?: number | null;
  success_rate?: number | null;
  wilson_lower_bound?: number | null;
  distinct_groups?: number | null;
}

/** Shared skill facts supplied to access policy dry-run evaluation. */
export interface AccessPolicySkillFacts {
  id?: string;
  name?: string;
  owner?: string;
  tenant_id?: string;
  visibility?: string;
  scope?: string;
  tags?: string[] | null;
  trust?: AccessPolicyTrustFacts;
}

/** Shared A2A agent facts supplied to access policy dry-run evaluation. */
export interface AccessPolicyAgentFacts {
  id?: string;
  name?: string;
  owner?: string;
  tenant_id?: string;
  visibility?: string;
  protocol?: string;
  skills?: string[] | null;
  trust?: AccessPolicyTrustFacts;
}

/** Synthetic request facts for {@link AiplexClient.explainPolicy} and {@link AiplexClient.testPolicy}. */
export interface AccessPolicyEvalInput {
  plane: string;
  now?: string;
  caller: AccessPolicyCallerFacts;
  access_point?: AccessPolicyAccessPointFacts;
  request?: AccessPolicyRequestFacts;
  model?: AccessPolicyModelFacts;
  surface?: AccessPolicySurfaceFacts;
  tool?: AccessPolicyToolFacts;
  args?: unknown;
  skill?: AccessPolicySkillFacts;
  agent?: AccessPolicyAgentFacts;
  trust?: AccessPolicyTrustFacts | null;
}

/** Request payload for {@link AiplexClient.explainPolicy}. */
export interface AccessPolicyExplainRequest {
  input: AccessPolicyEvalInput;
  candidate?: AccessPolicy | null;
}

/** Request payload for {@link AiplexClient.projectPolicies}. */
export interface AccessPolicyProjectRequest {
  access_point_id: string;
  group: AccessPolicyGroupRef;
  now?: string | null;
}

/** Request payload for {@link AiplexClient.testPolicy}. */
export interface AccessPolicyTestRequest {
  policy?: AccessPolicy | null;
  input: AccessPolicyEvalInput;
}

/** Outcome of evaluating a single access policy or rule. */
export interface AccessPolicyDecision {
  allowed: boolean;
  decision: string;
  class: string;
  reason: string;
  policyId?: string;
  ruleId?: string;
  mode?: string;
  scope?: AccessPolicyScope;
  message?: string;
  error?: string;
  raw: Record<string, unknown>;
}

/** Outcome of evaluating the tenant access policy stack. */
export interface AccessPolicyStackDecision {
  allowed: boolean;
  decision: string;
  class: string;
  reason: string;
  policyId?: string;
  ruleId?: string;
  scope?: AccessPolicyScope;
  message?: string;
  error?: string;
  evaluated: number;
  matched: AccessPolicyDecision[];
  auditHits: AccessPolicyDecision[];
  raw: Record<string, unknown>;
}

/** Projected effective access outcome for one candidate model under a caller group. */
export interface AccessPolicyProjectedModel {
  model: AccessPolicyModelFacts;
  allowed: boolean;
  conditional?: boolean;
  class?: string;
  reason?: string;
  policyId?: string;
  ruleId?: string;
  scope?: AccessPolicyScope;
  message?: string;
  raw: Record<string, unknown>;
}

/** Effective allowed and denied models projected for a group on an access point. */
export interface AccessPolicyGroupProjection {
  group: AccessPolicyGroupRef;
  allowed: AccessPolicyProjectedModel[];
  denied: AccessPolicyProjectedModel[];
  raw: Record<string, unknown>;
}

const ACCESS_POLICY_KEYS = new Set([
  "id",
  "description",
  "scope",
  "planes",
  "mode",
  "default_effect",
  "subjects",
  "rules",
  "expires_at",
]);
const ACCESS_POLICY_SCOPE_KEYS = new Set(["kind", "id"]);
const ACCESS_POLICY_GROUP_REF_KEYS = new Set(["source", "id"]);
const ACCESS_POLICY_SUBJECT_KEYS = new Set([
  "any",
  "principals",
  "subjects",
  "groups",
  "roles",
  "workloads",
  "scopes",
]);
const ACCESS_POLICY_TARGET_KEYS = new Set([
  "any",
  "models",
  "native_models",
  "providers",
  "surfaces",
  "protocols",
  "operations",
  "model_labels",
  "connections",
  "tools",
  "tool_sets",
  "skills",
  "agents",
  "access_points",
]);
const ACCESS_POLICY_RULE_KEYS = new Set([
  "id",
  "description",
  "planes",
  "effect",
  "subjects",
  "except",
  "targets",
  "when",
  "message",
  "expires_at",
]);

function reqNonEmptyString(obj: Record<string, unknown>, key: string, context: string): string {
  const val = reqString(obj, key, context);
  if (val.trim() === "") {
    throw decodeError(`${context}.${key}: must not be empty`);
  }
  return val;
}

function checkPolicyWireKeys(obj: Record<string, unknown>, keys: ReadonlySet<string>, path: string): void {
  for (const key of Object.keys(obj)) {
    const folded = foldWireKey(key);
    if (!keys.has(key) && keys.has(folded)) {
      throw decodeError(`field '${path}.${key}' must use canonical spelling '${folded}'`);
    }
  }
}

function checkSubjectSpecCanonical(value: unknown, path: string): void {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return;
  const obj = value as Record<string, unknown>;
  checkPolicyWireKeys(obj, ACCESS_POLICY_SUBJECT_KEYS, path);
  if (Array.isArray(obj["groups"])) {
    obj["groups"].forEach((g, i) => {
      if (g !== null && typeof g === "object" && !Array.isArray(g)) {
        checkPolicyWireKeys(g as Record<string, unknown>, ACCESS_POLICY_GROUP_REF_KEYS, `${path}.groups[${i}]`);
      }
    });
  }
}

/** Reject ambiguous alternate-case or Unicode-folded keys on an AccessPolicy spec. */
export function assertCanonicalAccessPolicy(value: unknown, path = "AccessPolicy"): void {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return;
  const obj = value as Record<string, unknown>;
  checkPolicyWireKeys(obj, ACCESS_POLICY_KEYS, path);
  if (obj["scope"] !== null && typeof obj["scope"] === "object" && !Array.isArray(obj["scope"])) {
    checkPolicyWireKeys(obj["scope"] as Record<string, unknown>, ACCESS_POLICY_SCOPE_KEYS, `${path}.scope`);
  }
  checkSubjectSpecCanonical(obj["subjects"], `${path}.subjects`);
  if (Array.isArray(obj["rules"])) {
    obj["rules"].forEach((rule, i) => {
      if (rule === null || typeof rule !== "object" || Array.isArray(rule)) return;
      const r = rule as Record<string, unknown>;
      const rp = `${path}.rules[${i}]`;
      checkPolicyWireKeys(r, ACCESS_POLICY_RULE_KEYS, rp);
      checkSubjectSpecCanonical(r["subjects"], `${rp}.subjects`);
      checkSubjectSpecCanonical(r["except"], `${rp}.except`);
      if (r["targets"] !== null && typeof r["targets"] === "object" && !Array.isArray(r["targets"])) {
        checkPolicyWireKeys(r["targets"] as Record<string, unknown>, ACCESS_POLICY_TARGET_KEYS, `${rp}.targets`);
      }
    });
  }
}

function parseAccessPolicyGroupRef(value: unknown, context: string): AccessPolicyGroupRef {
  const obj = asObject(value, context);
  checkPolicyWireKeys(obj, ACCESS_POLICY_GROUP_REF_KEYS, context);
  const id = reqNonEmptyString(obj, "id", context);
  const source = u(optString(obj, "source", context));
  return source !== undefined ? { source, id } : { id };
}

function validateAccessPolicySubjectSpec(value: unknown, context: string): void {
  const obj = asObject(value, context);
  checkPolicyWireKeys(obj, ACCESS_POLICY_SUBJECT_KEYS, context);
  optBoolean(obj, "any", context);
  for (const key of ["principals", "subjects", "roles", "workloads", "scopes"] as const) {
    if (obj[key] !== undefined && obj[key] !== null) {
      stringList(obj, key, context);
    }
  }
  if (obj["groups"] !== undefined && obj["groups"] !== null) {
    objectList(obj, "groups", context).forEach((g, i) => {
      parseAccessPolicyGroupRef(g, `${context}.groups[${i}]`);
    });
  }
}

function validateAccessPolicyTargetSpec(value: unknown, context: string): void {
  const obj = asObject(value, context);
  checkPolicyWireKeys(obj, ACCESS_POLICY_TARGET_KEYS, context);
  optBoolean(obj, "any", context);
  for (const key of [
    "models",
    "native_models",
    "providers",
    "surfaces",
    "protocols",
    "operations",
    "connections",
    "tools",
    "tool_sets",
    "skills",
    "agents",
    "access_points",
  ] as const) {
    if (obj[key] !== undefined && obj[key] !== null) {
      stringList(obj, key, context);
    }
  }
  const labelsVal = obj["model_labels"];
  if (labelsVal !== undefined && labelsVal !== null) {
    const labelsObj = asObject(labelsVal, `${context}.model_labels`);
    for (const labelKey of Object.keys(labelsObj)) {
      if (labelsObj[labelKey] !== undefined && labelsObj[labelKey] !== null) {
        stringList(labelsObj, labelKey, `${context}.model_labels`);
      }
    }
  }
}

function parseAccessPolicySpec(value: unknown, context = "AccessPolicy"): AccessPolicy {
  const obj = asObject(value, context);
  checkPolicyWireKeys(obj, ACCESS_POLICY_KEYS, context);
  if (obj["id"] !== undefined && obj["id"] !== null) {
    reqNonEmptyString(obj, "id", context);
  }
  optString(obj, "description", context);
  const scope = reqObject(obj, "scope", context);
  checkPolicyWireKeys(scope, ACCESS_POLICY_SCOPE_KEYS, `${context}.scope`);
  reqNonEmptyString(scope, "kind", `${context}.scope`);
  optString(scope, "id", `${context}.scope`);
  if (obj["planes"] !== undefined && obj["planes"] !== null) {
    stringList(obj, "planes", context);
  }
  reqNonEmptyString(obj, "mode", context);
  optString(obj, "default_effect", context);
  if (obj["subjects"] !== undefined && obj["subjects"] !== null) {
    validateAccessPolicySubjectSpec(obj["subjects"], `${context}.subjects`);
  }
  if (obj["rules"] !== undefined && obj["rules"] !== null) {
    objectList(obj, "rules", context).forEach((r, i) => {
      const rc = `${context}.rules[${i}]`;
      checkPolicyWireKeys(r, ACCESS_POLICY_RULE_KEYS, rc);
      reqNonEmptyString(r, "id", rc);
      optString(r, "description", rc);
      if (r["planes"] !== undefined && r["planes"] !== null) {
        stringList(r, "planes", rc);
      }
      reqNonEmptyString(r, "effect", rc);
      if (r["subjects"] !== undefined && r["subjects"] !== null) {
        validateAccessPolicySubjectSpec(r["subjects"], `${rc}.subjects`);
      }
      if (r["except"] !== undefined && r["except"] !== null) {
        validateAccessPolicySubjectSpec(r["except"], `${rc}.except`);
      }
      if (r["targets"] !== undefined && r["targets"] !== null) {
        validateAccessPolicyTargetSpec(r["targets"], `${rc}.targets`);
      }
      optString(r, "when", rc);
      optString(r, "message", rc);
      optString(r, "expires_at", rc);
    });
  }
  optString(obj, "expires_at", context);
  return withoutNulls(obj) as unknown as AccessPolicy;
}

function parseOptionalDecisionScope(value: unknown, context: string): AccessPolicyScope | undefined {
  if (value === undefined || value === null) {
    return undefined;
  }
  const obj = asObject(value, context);
  const kind = reqString(obj, "kind", context);
  const id = u(optString(obj, "id", context));
  if (kind === "" && (id === undefined || id === "")) {
    return undefined;
  }
  if (kind.trim() === "") {
    throw decodeError(`${context}.kind: must not be empty`);
  }
  return id !== undefined ? { kind, id } : { kind };
}

/** Parses a stored {@link AccessPolicyRecord}. */
export function parseAccessPolicyRecord(value: unknown): AccessPolicyRecord {
  const ctx = "AccessPolicyRecord";
  const obj = asObject(value, ctx);
  const id = reqNonEmptyString(obj, "id", ctx);
  const revision = reqRevision(obj, "revision", ctx);
  return {
    id,
    revision,
    tenantId: u(optString(obj, "tenant_id", ctx)),
    kind: u(optString(obj, "kind", ctx)),
    spec: parseAccessPolicySpec(obj["spec"], `${ctx}.spec`),
    raw: obj,
  };
}

/** Parses a bounded {@link AccessPolicyRecordPage}. */
export function parseAccessPolicyRecordPage(value: unknown): AccessPolicyRecordPage {
  const ctx = "AccessPolicyRecordPage";
  const obj = asObject(value, ctx);
  if (!Array.isArray(obj["records"])) {
    throw decodeError(`${ctx}.records: expected array`);
  }
  const scanned = optInt(obj, "scanned", ctx);
  if (scanned !== null && scanned < 0) {
    throw decodeError(`${ctx}.scanned: expected non-negative safe integer`);
  }
  return {
    records: obj["records"].map((item) => parseAccessPolicyRecord(item)),
    nextCursor: optString(obj, "next_cursor", ctx) || null,
    scanned,
  };
}

/** Parses a single {@link AccessPolicyDecision}. */
export function parseAccessPolicyDecision(value: unknown, context = "AccessPolicyDecision"): AccessPolicyDecision {
  const obj = asObject(value, context);
  return {
    allowed: reqBoolean(obj, "allowed", context),
    decision: reqNonEmptyString(obj, "decision", context),
    class: reqNonEmptyString(obj, "class", context),
    reason: reqNonEmptyString(obj, "reason", context),
    policyId: u(optString(obj, "policy_id", context)),
    ruleId: u(optString(obj, "rule_id", context)),
    mode: u(optString(obj, "mode", context)),
    scope: parseOptionalDecisionScope(obj["scope"], `${context}.scope`),
    message: u(optString(obj, "message", context)),
    error: u(optString(obj, "error", context)),
    raw: obj,
  };
}

/** Parses an {@link AccessPolicyStackDecision}. */
export function parseAccessPolicyStackDecision(value: unknown): AccessPolicyStackDecision {
  const ctx = "AccessPolicyStackDecision";
  const obj = asObject(value, ctx);
  const evaluated = reqInt(obj, "evaluated", ctx);
  if (evaluated < 0) {
    throw decodeError(`${ctx}.evaluated: expected non-negative safe integer`);
  }
  return {
    allowed: reqBoolean(obj, "allowed", ctx),
    decision: reqNonEmptyString(obj, "decision", ctx),
    class: reqNonEmptyString(obj, "class", ctx),
    reason: reqNonEmptyString(obj, "reason", ctx),
    policyId: u(optString(obj, "policy_id", ctx)),
    ruleId: u(optString(obj, "rule_id", ctx)),
    scope: parseOptionalDecisionScope(obj["scope"], `${ctx}.scope`),
    message: u(optString(obj, "message", ctx)),
    error: u(optString(obj, "error", ctx)),
    evaluated,
    matched: objectList(obj, "matched", ctx).map((m, i) => parseAccessPolicyDecision(m, `${ctx}.matched[${i}]`)),
    auditHits: objectList(obj, "audit_hits", ctx).map((m, i) => parseAccessPolicyDecision(m, `${ctx}.audit_hits[${i}]`)),
    raw: obj,
  };
}

function parseAccessPolicyProjectedModel(value: unknown, context: string): AccessPolicyProjectedModel {
  const obj = asObject(value, context);
  const modelObj = reqObject(obj, "model", context);
  const mc = `${context}.model`;
  optString(modelObj, "id", mc);
  optString(modelObj, "alias", mc);
  optString(modelObj, "native_model", mc);
  optString(modelObj, "provider", mc);
  optString(modelObj, "protocol", mc);
  optString(modelObj, "operation", mc);
  optString(modelObj, "surface_id", mc);
  if (modelObj["labels"] !== undefined && modelObj["labels"] !== null) {
    stringMap(modelObj, "labels", mc);
  }
  return {
    model: withoutNulls(modelObj) as unknown as AccessPolicyModelFacts,
    allowed: reqBoolean(obj, "allowed", context),
    conditional: u(optBoolean(obj, "conditional", context)),
    class: u(optString(obj, "class", context)),
    reason: u(optString(obj, "reason", context)),
    policyId: u(optString(obj, "policy_id", context)),
    ruleId: u(optString(obj, "rule_id", context)),
    scope: parseOptionalDecisionScope(obj["scope"], `${context}.scope`),
    message: u(optString(obj, "message", context)),
    raw: obj,
  };
}

/** Parses an {@link AccessPolicyGroupProjection}. */
export function parseAccessPolicyGroupProjection(value: unknown): AccessPolicyGroupProjection {
  const ctx = "AccessPolicyGroupProjection";
  const obj = asObject(value, ctx);
  return {
    group: parseAccessPolicyGroupRef(reqObject(obj, "group", ctx), `${ctx}.group`),
    allowed: objectList(obj, "allowed", ctx).map((m, i) => parseAccessPolicyProjectedModel(m, `${ctx}.allowed[${i}]`)),
    denied: objectList(obj, "denied", ctx).map((m, i) => parseAccessPolicyProjectedModel(m, `${ctx}.denied[${i}]`)),
    raw: obj,
  };
}
