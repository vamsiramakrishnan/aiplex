import { AiplexError } from "./errors.js";
import {
  asObject,
  decodeError,
  objectList,
  optBoolean,
  optInt,
  optNumber,
  optObject,
  optRevision,
  optString,
  parseCost,
  parseCostTotal,
  parseResourcePage,
  reqInt,
  reqRevision,
  reqString,
  stringList,
  stringMap,
  type Cost,
  type CostTotal,
  type ProbeStatus,
  type ResourcePage,
} from "./models.js";
import { parseJSON, type Revision } from "./transport.js";
import type { components } from "./wire.js";

// ---------------------------------------------------------------- shared header helpers

export interface CallMetadataOptions {
  requestId?: string;
  clientRequestId?: string;
  tags?: Record<string, string>;
  /** Override request timeout in ms (defaults to 0 / no client timeout on long-running calls). */
  timeoutMs?: number;
  signal?: AbortSignal;
}

export function formatTagsHeader(tags: Record<string, string> | undefined): string | undefined {
  if (!tags) return undefined;
  const keys = Object.keys(tags).sort();
  const pairs: string[] = [];
  for (const key of keys) {
    const val = tags[key];
    if (key === "" || val === undefined) continue;
    if (/[,=\r\n\0]/.test(key) || /[,=\r\n\0]/.test(val)) {
      throw new TypeError(`invalid AIPlex tag ${JSON.stringify(key)}`);
    }
    pairs.push(`${key}=${val}`);
  }
  return pairs.length > 0 ? pairs.join(",") : undefined;
}

export function buildCallHeaders(
  opts: CallMetadataOptions | undefined,
  autoRequestId = false,
): Record<string, string> {
  const headers: Record<string, string> = {};
  const reqId = opts?.requestId?.trim() || (autoRequestId ? globalThis.crypto.randomUUID() : "");
  if (reqId) headers["X-Request-Id"] = reqId;
  if (opts?.clientRequestId?.trim()) headers["X-Client-Request-Id"] = opts.clientRequestId.trim();
  const tagsHeader = formatTagsHeader(opts?.tags);
  if (tagsHeader) headers["X-AIPlex-Tags"] = tagsHeader;
  return headers;
}

function parseCostTotalListField(obj: Record<string, unknown>, key: string, ctx: string): CostTotal[] {
  const raw = obj[key];
  if (raw === undefined || raw === null) return [];
  if (!Array.isArray(raw)) throw decodeError(`${ctx}.${key}: expected array`);
  return raw.map((item) => parseCostTotal(item));
}

function parseProbeStatus(value: string | null, ctx: string): ProbeStatus | null {
  if (value === null) return null;
  if (value === "healthy" || value === "unhealthy" || value === "not_checked") return value;
  return value as ProbeStatus;
}

// ---------------------------------------------------------------- fleet (rings, rollouts, devices, receipts)

export type FleetRingSpec = components["schemas"]["FleetRing"] & { [ext: string]: unknown };
export type FleetRolloutSpec = components["schemas"]["FleetRollout"] & { [ext: string]: unknown };
export type FleetDeviceSpec = components["schemas"]["FleetDevice"] & { [ext: string]: unknown };
export type FleetEnrollRequest = components["schemas"]["FleetEnrollRequest"] & { [ext: string]: unknown };
export type FleetDeviceUpdate = components["schemas"]["FleetDeviceUpdate"] & { [ext: string]: unknown };
export type FleetDecisionRequest = components["schemas"]["FleetDecisionRequest"] & { [ext: string]: unknown };
export type FleetReceipt = components["schemas"]["FleetReceipt"] & { [ext: string]: unknown };

export interface FleetRingRecord {
  tenantId: string | null;
  kind: string | null;
  id: string;
  revision: Revision;
  spec: FleetRingSpec;
  raw: Record<string, unknown>;
}

export type FleetRingPage = ResourcePage<FleetRingRecord>;

export interface FleetRolloutRecord {
  tenantId: string | null;
  kind: string | null;
  id: string;
  revision: Revision;
  spec: FleetRolloutSpec;
  raw: Record<string, unknown>;
}

export type FleetRolloutPage = ResourcePage<FleetRolloutRecord>;

export interface FleetRolloutReport {
  rolloutId: string;
  revision: Revision;
  state: string;
  stage: number;
  accessPoint: string;
  generatedAt: string;
  rings: Array<Record<string, unknown>>;
  devices: NonNullable<components["schemas"]["FleetRolloutReport"]["devices"]>;
  truncated: boolean;
  notices: string[];
  raw: Record<string, unknown>;
}

export interface FleetDecisionResult {
  decision: string;
  revision: Revision;
  rollout: FleetRolloutSpec;
  notices: string[];
  raw: Record<string, unknown>;
}

export interface FleetDeviceRecord {
  tenantId: string | null;
  kind: string | null;
  id: string;
  revision: Revision;
  spec: FleetDeviceSpec;
  raw: Record<string, unknown>;
}

export type FleetDevicePage = ResourcePage<FleetDeviceRecord>;

export interface FleetDeviceDetail {
  device: FleetDeviceRecord;
  rolloutId: string | null;
  report: Record<string, unknown>;
  raw: Record<string, unknown>;
}

export interface FleetReceiptResult {
  deviceId: string;
  kind: string;
  applied: boolean;
  replayed: boolean;
  outcome: string;
  reason: string | null;
  claim: string | null;
  hook: string | null;
  presenceCode: string | null;
  presenceExpiresAt: string | null;
  raw: Record<string, unknown>;
}

export function parseFleetRingRecord(value: unknown): FleetRingRecord {
  const ctx = "FleetRingRecord";
  const obj = asObject(value, ctx);
  const spec = optObject(obj, "spec", ctx);
  if (!spec) throw decodeError(`${ctx}.spec: expected object`);
  return {
    tenantId: optString(obj, "tenant_id", ctx),
    kind: optString(obj, "kind", ctx),
    id: reqString(obj, "id", ctx),
    revision: reqRevision(obj, "revision", ctx),
    spec: spec as FleetRingSpec,
    raw: obj,
  };
}

export function parseFleetRolloutRecord(value: unknown): FleetRolloutRecord {
  const ctx = "FleetRolloutRecord";
  const obj = asObject(value, ctx);
  const spec = optObject(obj, "spec", ctx);
  if (!spec) throw decodeError(`${ctx}.spec: expected object`);
  return {
    tenantId: optString(obj, "tenant_id", ctx),
    kind: optString(obj, "kind", ctx),
    id: reqString(obj, "id", ctx),
    revision: reqRevision(obj, "revision", ctx),
    spec: spec as FleetRolloutSpec,
    raw: obj,
  };
}

export function parseFleetRolloutReport(value: unknown): FleetRolloutReport {
  const ctx = "FleetRolloutReport";
  const obj = asObject(value, ctx);
  const truncated = optBoolean(obj, "truncated", ctx);
  if (truncated === null || !Array.isArray(obj["devices"]) || !Array.isArray(obj["rings"])) {
    throw decodeError(`${ctx}: expected rings, devices and a truncation flag`);
  }
  return {
    rolloutId: reqString(obj, "rollout_id", ctx),
    revision: reqRevision(obj, "revision", ctx),
    state: reqString(obj, "state", ctx),
    stage: reqInt(obj, "stage", ctx),
    accessPoint: reqString(obj, "access_point", ctx),
    generatedAt: reqString(obj, "generated_at", ctx),
    rings: objectList(obj, "rings", ctx),
    devices: objectList(obj, "devices", ctx) as FleetRolloutReport["devices"],
    truncated,
    notices: stringList(obj, "notices", ctx),
    raw: obj,
  };
}

export function parseFleetDecisionResult(value: unknown): FleetDecisionResult {
  const ctx = "FleetDecisionResult";
  const obj = asObject(value, ctx);
  const rollout = optObject(obj, "rollout", ctx);
  if (!rollout) throw decodeError(`${ctx}.rollout: expected object`);
  return {
    decision: reqString(asObject(obj["decision"], `${ctx}.decision`), "action", `${ctx}.decision`),
    revision: reqRevision(obj, "revision", ctx),
    rollout: rollout as FleetRolloutSpec,
    notices: stringList(obj, "notices", ctx),
    raw: obj,
  };
}

export function parseFleetDeviceRecord(value: unknown): FleetDeviceRecord {
  const ctx = "FleetDeviceRecord";
  const obj = asObject(value, ctx);
  const spec = optObject(obj, "spec", ctx);
  if (!spec) throw decodeError(`${ctx}.spec: expected object`);
  return {
    tenantId: optString(obj, "tenant_id", ctx),
    kind: optString(obj, "kind", ctx),
    id: reqString(obj, "id", ctx),
    revision: reqRevision(obj, "revision", ctx),
    spec: spec as FleetDeviceSpec,
    raw: obj,
  };
}

export function parseFleetDeviceDetail(value: unknown): FleetDeviceDetail {
  const ctx = "FleetDeviceDetail";
  const obj = asObject(value, ctx);
  const report = optObject(obj, "report", ctx);
  if (!report) throw decodeError(`${ctx}.report: expected object`);
  return {
    device: parseFleetDeviceRecord(obj["device"]),
    rolloutId: optString(obj, "rollout_id", ctx),
    report,
    raw: obj,
  };
}

export function parseFleetReceiptResult(value: unknown): FleetReceiptResult {
  const ctx = "FleetReceiptResult";
  const obj = asObject(value, ctx);
  const applied = optBoolean(obj, "applied", ctx);
  const replayed = optBoolean(obj, "replayed", ctx);
  if (applied === null || replayed === null) {
    throw decodeError(`${ctx}: applied and replayed must be booleans`);
  }
  return {
    deviceId: reqString(obj, "device_id", ctx),
    kind: reqString(obj, "kind", ctx),
    applied,
    replayed,
    outcome: reqString(obj, "outcome", ctx),
    reason: optString(obj, "reason", ctx),
    claim: optString(obj, "claim", ctx),
    hook: optString(obj, "hook", ctx),
    presenceCode: optString(obj, "presence_code", ctx),
    presenceExpiresAt: optString(obj, "presence_expires_at", ctx),
    raw: obj,
  };
}

export function parseFleetRecordArrayOrPage<T>(
  data: unknown,
  ctx: string,
  parseItem: (item: unknown) => T,
): ResourcePage<T> {
  if (data === null) {
    return { records: [], nextCursor: null, scanned: null };
  }
  if (Array.isArray(data)) {
    return { records: data.map(parseItem), nextCursor: null, scanned: data.length };
  }
  const obj = asObject(data, ctx);
  if (Array.isArray(obj["records"]) || obj["records"] === null) {
    if (obj["records"] === null) {
      return { records: [], nextCursor: optString(obj, "next_cursor", ctx) || null, scanned: optInt(obj, "scanned", ctx) };
    }
    return parseResourcePage(obj, parseItem);
  }
  throw decodeError(`${ctx}: expected JSON array or resource page`);
}

// ---------------------------------------------------------------- tenants

export type TenantSpec = components["schemas"]["TenantSpec"] & { [ext: string]: unknown };

export interface TenantView {
  id: string;
  revision: Revision;
  registered: boolean;
  isHome: boolean;
  spec: TenantSpec;
  counts: Record<string, number>;
  usage24h: Record<string, unknown> | null;
  raw: Record<string, unknown>;
}

export interface TenantListResponse {
  tenants: TenantView[];
  tenancyMode: string;
  homeTenant: string | null;
  raw: Record<string, unknown>;
}

export interface CurrentTenantResponse {
  tenant: TenantView;
  tenancyMode: string;
  homeTenant: string | null;
  raw: Record<string, unknown>;
}

export interface TenantSummary {
  tenant: TenantView;
  accessPoints: Array<Record<string, unknown>>;
  budgets: Array<Record<string, unknown>>;
  recentAudit: AuditEvent[];
  raw: Record<string, unknown>;
}

export function parseTenantView(value: unknown): TenantView {
  const ctx = "TenantView";
  const obj = asObject(value, ctx);
  const registered = optBoolean(obj, "registered", ctx);
  const isHome = optBoolean(obj, "is_home", ctx);
  const spec = optObject(obj, "spec", ctx);
  if (registered === null || isHome === null || !spec) {
    throw decodeError(`${ctx}: missing required tenant fields`);
  }
  const countsObj = optObject(obj, "counts", ctx) ?? {};
  const counts: Record<string, number> = {};
  for (const [k, v] of Object.entries(countsObj)) {
    if (typeof v === "number" && Number.isSafeInteger(v)) counts[k] = v;
  }
  return {
    id: reqString(obj, "id", ctx),
    revision: reqRevision(obj, "revision", ctx),
    registered,
    isHome,
    spec: spec as TenantSpec,
    counts,
    usage24h: optObject(obj, "usage_24h", ctx),
    raw: obj,
  };
}

export function parseTenantListResponse(value: unknown): TenantListResponse {
  const ctx = "TenantListResponse";
  const obj = asObject(value, ctx);
  return {
    tenants: objectList(obj, "tenants", ctx).map(parseTenantView),
    tenancyMode: reqString(obj, "tenancy_mode", ctx),
    homeTenant: optString(obj, "home_tenant", ctx),
    raw: obj,
  };
}

export function parseCurrentTenantResponse(value: unknown): CurrentTenantResponse {
  const ctx = "CurrentTenantResponse";
  const obj = asObject(value, ctx);
  return {
    tenant: parseTenantView(obj["tenant"]),
    tenancyMode: reqString(obj, "tenancy_mode", ctx),
    homeTenant: optString(obj, "home_tenant", ctx),
    raw: obj,
  };
}

export function parseTenantSummary(value: unknown): TenantSummary {
  const ctx = "TenantSummary";
  const obj = asObject(value, ctx);
  return {
    tenant: parseTenantView(obj["tenant"]),
    accessPoints: objectList(obj, "access_points", ctx),
    budgets: objectList(obj, "budgets", ctx),
    recentAudit: objectList(obj, "recent_audit", ctx).map(parseAuditEvent),
    raw: obj,
  };
}

// ---------------------------------------------------------------- platform / readiness / integrations

export interface SubsystemProbe {
  name: string;
  healthy: boolean;
  status: ProbeStatus | null;
  detail: string | null;
  raw: Record<string, unknown>;
}

export interface PlatformPostureReport {
  posture: components["schemas"]["PlatformPosture"];
  tenancyMode: string;
  enabledModules: string[];
  iapAudienceHint: string | null;
  publicUrl: string | null;
  license: Record<string, unknown> | null;
  probes: SubsystemProbe[];
  raw: Record<string, unknown>;
}

export interface ReadinessReport {
  status: string;
  error: string | null;
  probes: SubsystemProbe[];
  raw: Record<string, unknown>;
}

export type MDMCatalog = components["schemas"]["MDMCatalog"] & { [ext: string]: unknown };
export type MDMRenderRequest = components["schemas"]["MDMRenderRequest"] & { [ext: string]: unknown };
export type MDMBundle = components["schemas"]["MDMBundle"] & { [ext: string]: unknown };
export type EnvoyLiteRequest = components["schemas"]["EnvoyLiteRequest"] & { [ext: string]: unknown };
export type EnvoyLiteBundle = components["schemas"]["EnvoyLiteBundle"] & { [ext: string]: unknown };

export function parseSubsystemProbe(value: unknown, ctx = "SubsystemProbe"): SubsystemProbe {
  const obj = asObject(value, ctx);
  const healthy = optBoolean(obj, "healthy", ctx);
  if (healthy === null) throw decodeError(`${ctx}.healthy: expected boolean`);
  return {
    name: reqString(obj, "name", ctx),
    healthy,
    status: parseProbeStatus(optString(obj, "status", ctx), `${ctx}.status`),
    detail: optString(obj, "detail", ctx),
    raw: obj,
  };
}

export function parsePlatformPostureReport(value: unknown): PlatformPostureReport {
  const ctx = "PlatformPostureReport";
  const obj = asObject(value, ctx);
  const posture = optObject(obj, "posture", ctx);
  if (!posture) throw decodeError(`${ctx}.posture: expected object`);
  return {
    posture: posture as unknown as components["schemas"]["PlatformPosture"],
    tenancyMode: reqString(obj, "tenancy_mode", ctx),
    enabledModules: stringList(obj, "enabled_modules", ctx),
    iapAudienceHint: optString(obj, "iap_audience_hint", ctx),
    publicUrl: optString(obj, "public_url", ctx),
    license: optObject(obj, "license", ctx),
    probes: objectList(obj, "probes", ctx).map((p, i) =>
      parseSubsystemProbe(p, `${ctx}.probes[${i}]`),
    ),
    raw: obj,
  };
}

export function parseReadinessReport(value: unknown): ReadinessReport {
  const ctx = "ReadinessReport";
  const obj = asObject(value, ctx);
  return {
    status: reqString(obj, "status", ctx),
    error: optString(obj, "error", ctx),
    probes: objectList(obj, "probes", ctx).map((p, i) =>
      parseSubsystemProbe(p, `${ctx}.probes[${i}]`),
    ),
    raw: obj,
  };
}

// ---------------------------------------------------------------- dashboard & policy denials

export interface DashboardStats {
  totalInstances: number;
  runningInstances: number;
  registeredAgents: number;
  activePlanes: number;
  mcplexInstances: number;
  a2aplexInstances: number;
  llmplexInstances: number;
  skillsplexInstances: number;
  dailyCostUsd: number | null;
  dailyCost: CostTotal[];
  dailyTokens: number | null;
  dailyRequests: number | null;
  dailyUsageTruncated: boolean | null;
  dailyUnknownCostRecords: number;
  dailyUnknownUsageRecords: number;
  usageSource: string;
  toolCalls24h: number | null;
  delegationsRecordedTotal: number;
  a2aDelegations24h: number;
  policyDenials24h: number;
  raw: Record<string, unknown>;
}

export interface PolicyDenial {
  id: string;
  timestamp: string;
  plane: string;
  agentId: string;
  userId: string;
  action: string;
  scope: string;
  reason: string;
  requestId: string;
  traceId: string | null;
  raw: Record<string, unknown>;
}

export type PolicyDenialCreateInput = components["schemas"]["PolicyDenial"] & { [ext: string]: unknown };

export interface PolicyDenialsPage {
  denials: PolicyDenial[];
  nextCursor: string | null;
  raw: Record<string, unknown>;
}

export function parseDashboardStats(value: unknown): DashboardStats {
  const ctx = "DashboardStats";
  const obj = asObject(value, ctx);
  return {
    totalInstances: reqInt(obj, "total_instances", ctx),
    runningInstances: reqInt(obj, "running_instances", ctx),
    registeredAgents: reqInt(obj, "registered_agents", ctx),
    activePlanes: reqInt(obj, "active_planes", ctx),
    mcplexInstances: reqInt(obj, "mcplex_instances", ctx),
    a2aplexInstances: reqInt(obj, "a2aplex_instances", ctx),
    llmplexInstances: reqInt(obj, "llmplex_instances", ctx),
    skillsplexInstances: reqInt(obj, "skillsplex_instances", ctx),
    dailyCostUsd: optNumber(obj, "daily_cost_usd", ctx),
    dailyCost: parseCostTotalListField(obj, "daily_cost", ctx),
    dailyTokens: optInt(obj, "daily_tokens", ctx),
    dailyRequests: optInt(obj, "daily_requests", ctx),
    dailyUsageTruncated: optBoolean(obj, "daily_usage_truncated", ctx),
    dailyUnknownCostRecords: reqInt(obj, "daily_unknown_cost_records", ctx),
    dailyUnknownUsageRecords: reqInt(obj, "daily_unknown_usage_records", ctx),
    usageSource: reqString(obj, "usage_source", ctx),
    toolCalls24h: optInt(obj, "tool_calls_24h", ctx),
    delegationsRecordedTotal: reqInt(obj, "delegations_recorded_total", ctx),
    a2aDelegations24h: reqInt(obj, "a2a_delegations_24h", ctx),
    policyDenials24h: reqInt(obj, "policy_denials_24h", ctx),
    raw: obj,
  };
}

export function parsePolicyDenial(value: unknown): PolicyDenial {
  const ctx = "PolicyDenial";
  const obj = asObject(value, ctx);
  return {
    id: reqString(obj, "id", ctx),
    timestamp: reqString(obj, "timestamp", ctx),
    plane: reqString(obj, "plane", ctx),
    agentId: reqString(obj, "agent_id", ctx),
    userId: reqString(obj, "user_id", ctx),
    action: reqString(obj, "action", ctx),
    scope: reqString(obj, "scope", ctx),
    reason: reqString(obj, "reason", ctx),
    requestId: reqString(obj, "request_id", ctx),
    traceId: optString(obj, "trace_id", ctx),
    raw: obj,
  };
}

export function parsePolicyDenialsPage(value: unknown): PolicyDenialsPage {
  const ctx = "PolicyDenialsPage";
  const obj = asObject(value, ctx);
  return {
    denials: objectList(obj, "denials", ctx).map(parsePolicyDenial),
    nextCursor: optString(obj, "next_cursor", ctx),
    raw: obj,
  };
}

// ---------------------------------------------------------------- runs

export interface RunListOptions {
  tenantId?: string;
  agentId?: string;
  hasUnknownEffects?: boolean;
  hasObligations?: boolean;
  limit?: number;
  cursor?: string;
}

export interface RunActionOptions {
  idempotencyKey?: string;
  signal?: AbortSignal;
}

export type CancelRunRequest = components["schemas"]["CancelRunRequest"];
export type SignalRunRequest = components["schemas"]["SignalRunRequest"];

export interface ExecutionRun {
  runId: string;
  tenantId: string;
  agentId: string;
  plane: string;
  actor: string;
  subject: string;
  aiplexInstanceId: string | null;
  status: string;
  startedAt: string;
  endedAt: string | null;
  decisionsCount: number;
  effectsCount: number;
  unknownEffects: number;
  obligations: number;
  policyViolations: number;
  budgetUsdCharged: number | null;
  budgetCharged: Cost | null;
  compacted: boolean;
  compactedAt: string | null;
  retainedUntil: string | null;
  raw: Record<string, unknown>;
}

export interface RunsPage {
  runs: ExecutionRun[];
  scanned: number | null;
  truncated: boolean | null;
  nextCursor: string | null;
  raw: Record<string, unknown>;
}

export interface RunsHealth {
  lastIngestAt: string | null;
  hasRuns: boolean | null;
  tapeInstancesCount: number | null;
  operatorActionsAvailable: boolean | null;
  now: string;
  raw: Record<string, unknown>;
}

export interface ExecutionEvent {
  runId: string;
  seq: number;
  tenantId: string;
  agentId: string;
  plane: string;
  actor: string;
  subject: string;
  aiplexInstanceId: string | null;
  kind: string;
  scope: string | null;
  tool: string | null;
  timestamp: string;
  payloadJson: string | null;
  raw: Record<string, unknown>;
}

export interface OperatorAudit {
  id: string;
  runId: string;
  action: string;
  actor: string;
  at: string;
  reason: string | null;
  gateName: string | null;
  resolution: string | null;
  status: string;
  error: string | null;
  raw: Record<string, unknown>;
}

export function parseExecutionRun(value: unknown): ExecutionRun {
  const ctx = "ExecutionRun";
  const obj = asObject(value, ctx);
  const compacted = optBoolean(obj, "compacted", ctx);
  if (compacted === null) throw decodeError(`${ctx}.compacted: expected boolean`);
  const budgetChargedRaw = optObject(obj, "budget_charged", ctx);
  return {
    runId: reqString(obj, "run_id", ctx),
    tenantId: reqString(obj, "tenant_id", ctx),
    agentId: reqString(obj, "agent_id", ctx),
    plane: reqString(obj, "plane", ctx),
    actor: reqString(obj, "actor", ctx),
    subject: reqString(obj, "subject", ctx),
    aiplexInstanceId: optString(obj, "aiplex_instance_id", ctx),
    status: reqString(obj, "status", ctx),
    startedAt: reqString(obj, "started_at", ctx),
    endedAt: optString(obj, "ended_at", ctx),
    decisionsCount: reqInt(obj, "decisions_count", ctx),
    effectsCount: reqInt(obj, "effects_count", ctx),
    unknownEffects: reqInt(obj, "unknown_effects", ctx),
    obligations: reqInt(obj, "obligations", ctx),
    policyViolations: reqInt(obj, "policy_violations", ctx),
    budgetUsdCharged: optNumber(obj, "budget_usd_charged", ctx),
    budgetCharged: budgetChargedRaw !== null ? parseCost(budgetChargedRaw) : null,
    compacted,
    compactedAt: optString(obj, "compacted_at", ctx),
    retainedUntil: optString(obj, "retained_until", ctx),
    raw: obj,
  };
}

export function parseRunsPage(value: unknown): RunsPage {
  const ctx = "RunsPage";
  const obj = asObject(value, ctx);
  return {
    runs: objectList(obj, "runs", ctx).map(parseExecutionRun),
    scanned: optInt(obj, "scanned", ctx),
    truncated: optBoolean(obj, "truncated", ctx),
    nextCursor: optString(obj, "next_cursor", ctx),
    raw: obj,
  };
}

export function parseRunsHealth(value: unknown): RunsHealth {
  const ctx = "RunsHealth";
  const obj = asObject(value, ctx);
  return {
    lastIngestAt: optString(obj, "last_ingest_at", ctx),
    hasRuns: optBoolean(obj, "has_runs", ctx),
    tapeInstancesCount: optInt(obj, "tape_instances_count", ctx),
    operatorActionsAvailable: optBoolean(obj, "operator_actions_available", ctx),
    now: reqString(obj, "now", ctx),
    raw: obj,
  };
}

export function parseExecutionEvent(value: unknown): ExecutionEvent {
  const ctx = "ExecutionEvent";
  const obj = asObject(value, ctx);
  return {
    runId: reqString(obj, "run_id", ctx),
    seq: reqInt(obj, "seq", ctx),
    tenantId: reqString(obj, "tenant_id", ctx),
    agentId: reqString(obj, "agent_id", ctx),
    plane: reqString(obj, "plane", ctx),
    actor: reqString(obj, "actor", ctx),
    subject: reqString(obj, "subject", ctx),
    aiplexInstanceId: optString(obj, "aiplex_instance_id", ctx),
    kind: reqString(obj, "kind", ctx),
    scope: optString(obj, "scope", ctx),
    tool: optString(obj, "tool", ctx),
    timestamp: reqString(obj, "timestamp", ctx),
    payloadJson: optString(obj, "payload_json", ctx),
    raw: obj,
  };
}

export function parseExecutionEventList(value: unknown): ExecutionEvent[] {
  const ctx = "ExecutionEventList";
  const obj = asObject(value, ctx);
  return objectList(obj, "events", ctx).map(parseExecutionEvent);
}

export function parseOperatorAudit(value: unknown): OperatorAudit {
  const ctx = "OperatorAudit";
  const obj = asObject(value, ctx);
  return {
    id: reqString(obj, "id", ctx),
    runId: reqString(obj, "run_id", ctx),
    action: reqString(obj, "action", ctx),
    actor: reqString(obj, "actor", ctx),
    at: reqString(obj, "at", ctx),
    reason: optString(obj, "reason", ctx),
    gateName: optString(obj, "gate_name", ctx),
    resolution: optString(obj, "resolution", ctx),
    status: reqString(obj, "status", ctx),
    error: optString(obj, "error", ctx),
    raw: obj,
  };
}

export function parseOperatorAuditList(value: unknown): OperatorAudit[] {
  const ctx = "OperatorAuditList";
  const obj = asObject(value, ctx);
  return objectList(obj, "audit", ctx).map(parseOperatorAudit);
}

// ---------------------------------------------------------------- audit

export interface AuditFilter {
  resourceKind?: string;
  resourceId?: string;
  action?: string;
  principalId?: string;
  q?: string;
  statusCode?: number;
  since?: string;
  until?: string;
  limit?: number;
  cursor?: string;
}

export interface AuditEvent {
  id: string;
  timestamp: string;
  tenantId: string;
  principalId: string;
  actorId: string | null;
  method: string;
  path: string;
  action: string;
  resourceKind: string;
  resourceId: string | null;
  statusCode: number;
  durationMs: number;
  requestId: string | null;
  traceId: string | null;
  summary: string | null;
  raw: Record<string, unknown>;
}

export interface AuditPage {
  events: AuditEvent[];
  nextCursor: string | null;
  total: number | null;
  raw: Record<string, unknown>;
}

export interface AuditExportTrailer {
  exportStatus: "complete" | "truncated" | "error";
  events: number;
  nextCursor: string | null;
  error: string | null;
  raw: Record<string, unknown>;
}

export interface AuditExportResult {
  events: AuditEvent[];
  trailer: AuditExportTrailer;
}

export type AuditExportStreamItem =
  | { type: "event"; event: AuditEvent }
  | { type: "trailer"; trailer: AuditExportTrailer };

export function parseAuditEvent(value: unknown): AuditEvent {
  const ctx = "AuditEvent";
  const obj = asObject(value, ctx);
  return {
    id: reqString(obj, "id", ctx),
    timestamp: reqString(obj, "timestamp", ctx),
    tenantId: reqString(obj, "tenant_id", ctx),
    principalId: reqString(obj, "principal_id", ctx),
    actorId: optString(obj, "actor_id", ctx),
    method: reqString(obj, "method", ctx),
    path: reqString(obj, "path", ctx),
    action: reqString(obj, "action", ctx),
    resourceKind: reqString(obj, "resource_kind", ctx),
    resourceId: optString(obj, "resource_id", ctx),
    statusCode: reqInt(obj, "status_code", ctx),
    durationMs: reqInt(obj, "duration_ms", ctx),
    requestId: optString(obj, "request_id", ctx),
    traceId: optString(obj, "trace_id", ctx),
    summary: optString(obj, "summary", ctx),
    raw: obj,
  };
}

export function parseAuditPage(value: unknown): AuditPage {
  const ctx = "AuditPage";
  const obj = asObject(value, ctx);
  return {
    events: objectList(obj, "events", ctx).map(parseAuditEvent),
    nextCursor: optString(obj, "next_cursor", ctx),
    total: optInt(obj, "total", ctx),
    raw: obj,
  };
}

export function parseAuditExportTrailer(value: unknown): AuditExportTrailer {
  const ctx = "AuditExportTrailer";
  const obj = asObject(value, ctx);
  const status = reqString(obj, "export_status", ctx);
  if (status !== "complete" && status !== "truncated" && status !== "error") {
    throw decodeError(`${ctx}.export_status: unsupported status "${status}"`);
  }
  return {
    exportStatus: status,
    events: reqInt(obj, "events", ctx),
    nextCursor: optString(obj, "next_cursor", ctx),
    error: optString(obj, "error", ctx),
    raw: obj,
  };
}

/**
 * Streams and validates an `application/x-ndjson` audit export response.
 * Fails closed when the stream ends without a trailer, contains data after
 * the trailer, or finishes with `export_status === "error"`.
 */
export async function* consumeAuditExportNDJSON(
  response: Response,
  signal?: AbortSignal,
): AsyncGenerator<AuditExportStreamItem> {
  let seenTrailer = false;
  const processLine = (trimmed: string): AuditExportStreamItem => {
    let parsed: unknown;
    try {
      parsed = parseJSON(trimmed);
    } catch {
      throw decodeError("AuditExport: malformed NDJSON line");
    }
    const obj = asObject(parsed, "AuditExportLine");
    if (seenTrailer) {
      throw decodeError("AuditExport: unexpected NDJSON record after export trailer");
    }
    if ("export_status" in obj) {
      seenTrailer = true;
      const trailer = parseAuditExportTrailer(obj);
      if (trailer.exportStatus === "error") {
        throw new AiplexError({
          code: "AUDIT_EXPORT_FAILED",
          message: trailer.error || "audit export failed",
          statusCode: response.status,
        });
      }
      return { type: "trailer", trailer };
    }
    return { type: "event", event: parseAuditEvent(obj) };
  };

  if (!response.body) {
    const text = await response.text();
    for (const rawLine of text.split(/\r?\n/)) {
      signal?.throwIfAborted();
      const trimmed = rawLine.trim();
      if (!trimmed) continue;
      yield processLine(trimmed);
    }
    if (!seenTrailer) {
      throw new AiplexError({
        code: "AUDIT_EXPORT_INCOMPLETE",
        message: "audit export stream ended without an export trailer",
      });
    }
    return;
  }

  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let buf = "";
  try {
    while (true) {
      signal?.throwIfAborted();
      const { value, done } = await reader.read();
      if (done) break;
      buf += decoder.decode(value, { stream: true });
      while (true) {
        const nl = buf.indexOf("\n");
        if (nl < 0) break;
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (!line) continue;
        yield processLine(line);
      }
    }
    buf += decoder.decode();
    if (buf.trim()) {
      yield processLine(buf.trim());
    }
    if (!seenTrailer) {
      throw new AiplexError({
        code: "AUDIT_EXPORT_INCOMPLETE",
        message: "audit export stream ended without an export trailer",
      });
    }
  } finally {
    await reader.cancel().catch(() => undefined);
  }
}

// ---------------------------------------------------------------- alerts

export type AlertWebhookSpec = components["schemas"]["AlertWebhookSpec"] & { [ext: string]: unknown };

export interface AlertEventType {
  type: string;
  severities: string[];
  description: string;
  /** Keys that `details` of such an event can hold. */
  details: string[];
  raw: Record<string, unknown>;
}

export interface AlertEventCatalog {
  /** Names of the event types a webhook can subscribe to. */
  events: string[];
  /** Empty when the server is release 2.2 or earlier. */
  eventTypes: AlertEventType[];
  formats: string[];
  raw: Record<string, unknown>;
}

export interface AlertWebhookRecord {
  id: string;
  tenantId: string | null;
  kind: string | null;
  revision: Revision;
  spec: AlertWebhookSpec;
  raw: Record<string, unknown>;
}

export interface AlertDeliveryResult {
  webhookId: string;
  eventId: string;
  statusCode: number;
  delivered: boolean;
  durationMs: number;
  error: string | null;
  raw: Record<string, unknown>;
}

export function parseAlertEventCatalog(value: unknown): AlertEventCatalog {
  const ctx = "AlertEventCatalog";
  const obj = asObject(value, ctx);
  return {
    events: stringList(obj, "events", ctx),
    eventTypes: objectList(obj, "event_types", ctx).map((e, i) => ({
      type: reqString(e, "type", `${ctx}.event_types[${i}]`),
      severities: stringList(e, "severities", `${ctx}.event_types[${i}]`),
      description: reqString(e, "description", `${ctx}.event_types[${i}]`),
      details: stringList(e, "details", `${ctx}.event_types[${i}]`),
      raw: e,
    })),
    formats: stringList(obj, "formats", ctx),
    raw: obj,
  };
}

export function parseAlertWebhookRecord(value: unknown): AlertWebhookRecord {
  const ctx = "AlertWebhookRecord";
  const obj = asObject(value, ctx);
  const spec = optObject(obj, "spec", ctx);
  if (!spec) throw decodeError(`${ctx}.spec: expected object`);
  return {
    id: reqString(obj, "id", ctx),
    tenantId: optString(obj, "tenant_id", ctx),
    kind: optString(obj, "kind", ctx),
    revision: reqRevision(obj, "revision", ctx),
    spec: spec as AlertWebhookSpec,
    raw: obj,
  };
}

export function parseAlertWebhookList(value: unknown): AlertWebhookRecord[] {
  const ctx = "AlertWebhookList";
  const obj = asObject(value, ctx);
  return objectList(obj, "webhooks", ctx).map(parseAlertWebhookRecord);
}

export function parseAlertDeliveryResult(value: unknown): AlertDeliveryResult {
  const ctx = "AlertDeliveryResult";
  const obj = asObject(value, ctx);
  const delivered = optBoolean(obj, "delivered", ctx);
  if (delivered === null) throw decodeError(`${ctx}.delivered: expected boolean`);
  return {
    webhookId: reqString(obj, "webhook_id", ctx),
    eventId: reqString(obj, "event_id", ctx),
    statusCode: reqInt(obj, "status_code", ctx),
    delivered,
    durationMs: reqInt(obj, "duration_ms", ctx),
    error: optString(obj, "error", ctx),
    raw: obj,
  };
}
