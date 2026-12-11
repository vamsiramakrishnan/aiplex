import {
  asObject,
  decodeError,
  intMap,
  objectList,
  optBoolean,
  optInt,
  optNumber,
  optObject,
  optRevision,
  optString,
  parseCostTotal,
  parseResourcePage,
  reqInt,
  reqRevision,
  reqString,
  stringList,
  stringMap,
  type CostTotal,
  type MarketplacePlane,
  type ResourcePage,
} from "./models.js";
import type { Revision } from "./transport.js";
import type { components } from "./wire.js";

function parseCostTotalListField(obj: Record<string, unknown>, key: string, ctx: string): CostTotal[] {
  const raw = obj[key];
  if (raw === undefined || raw === null) return [];
  if (!Array.isArray(raw)) throw decodeError(`${ctx}.${key}: expected array`);
  return raw.map((item) => parseCostTotal(item));
}

function parseNullableArray<T>(
  value: unknown,
  ctx: string,
  parseItem: (item: unknown) => T,
): T[] {
  if (value === null) return [];
  if (!Array.isArray(value)) throw decodeError(`${ctx}: expected JSON array or null`);
  return value.map(parseItem);
}

/**
 * Validates and encodes a budget adjustment entry ID which may be either a single
 * resource segment or a composite `target:id/<digest>` path containing one slash.
 */
export function encodeBudgetAdjustmentId(adjId: string): string {
  if (typeof adjId !== "string" || adjId === "" || adjId.length > 512) {
    throw new TypeError("adj_id must be a non-empty string up to 512 characters");
  }
  const parts = adjId.split("/");
  if (parts.length > 2 || parts.some((p) => p === "" || p === "." || p === ".." || p.includes("\\") || p.includes("%"))) {
    throw new TypeError(`invalid budget adjustment id ${JSON.stringify(adjId)}`);
  }
  for (let i = 0; i < adjId.length; i++) {
    const code = adjId.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      throw new TypeError("adj_id must not contain control characters");
    }
  }
  if (adjId.trim() !== adjId) {
    throw new TypeError("adj_id must not have leading or trailing whitespace");
  }
  return parts.map((p) => encodeURIComponent(p)).join("/");
}

// ---------------------------------------------------------------- marketplace

export interface MarketplaceListOptions {
  plane?: MarketplacePlane | string;
  q?: string;
  tag?: string;
  minTrustTier?: string;
  visibility?: string;
  includeUnadmitted?: boolean;
  limit?: number;
  offset?: number;
}

export interface MarketplaceAnalyticsOptions {
  plane?: MarketplacePlane | string;
  resourceId?: string;
  since?: string;
  until?: string;
  includeReported?: boolean;
  limit?: number;
}

export interface MarketplaceCatalogEntry {
  id: string;
  plane: MarketplacePlane | string;
  resourceKind: string;
  name: string;
  description: string | null;
  latestVersion: string | null;
  latestDigest: string | null;
  owner: { principalId: string | null; group: string | null; agentId: string | null };
  visibility: string;
  tags: Record<string, string>;
  trustTier: string;
  trustScore: number | null;
  sampleCount: number | null;
  distinctPrincipals: number | null;
  distinctWorkforceUsers: number | null;
  distinctGroups: number | null;
  capabilities: string[];
  raw: Record<string, unknown>;
}

export interface MarketplaceCatalogPage {
  entries: MarketplaceCatalogEntry[];
  total: number;
  limit: number;
  offset: number;
  raw: Record<string, unknown>;
}

export interface SkillActivationAnalytics {
  reportedActivations: number;
  corroboratedActivations: number;
  corroboratedTraces: number;
  corroboratedPrincipals: number;
  triggerExplicit: number;
  triggerProactive: number;
  triggerNested: number;
  triggerUnknown: number;
  corroboratedExplicit: number;
  corroboratedProactive: number;
  corroboratedNested: number;
  corroboratedTriggerUnknown: number;
  pluginInstalledCount: number | null;
  pluginLoadedCount: number | null;
  redactedCount: number | null;
  managedLlmRecords: number | null;
  managedTokens: Record<string, number>;
  managedTokensUnknown: Record<string, number>;
  managedCacheHitRatio: number | null;
  managedUncachedInputTokens: number | null;
  managedCost: CostTotal[];
  managedUnknownCostRecords: number | null;
  raw: Record<string, unknown>;
}

export interface MarketplaceAnalyticsRow {
  plane: MarketplacePlane | string;
  resourceKind: string;
  resourceId: string;
  version: string | null;
  digest: string | null;
  invocations: number;
  okCount: number;
  errorCount: number;
  deniedCount: number;
  reportedCount: number | null;
  reportedUniquePrincipals: number | null;
  successRate: number | null;
  uniquePrincipals: number;
  uniqueGroups: number;
  latencyP50Ms: number | null;
  latencyP95Ms: number | null;
  currency: string | null;
  totalCostMinor: string | null;
  knownCostMinor: string | null;
  cost: CostTotal[];
  unknownCostCount: number;
  activations: SkillActivationAnalytics | null;
  raw: Record<string, unknown>;
}

export interface MarketplaceVersionDelta {
  assetId: string;
  plane: MarketplacePlane | string;
  fromVersion: string;
  fromDigest: string;
  toVersion: string;
  toDigest: string;
  fromSuccessRate: number | null;
  toSuccessRate: number | null;
  successRateDelta: number | null;
  fromP95Ms: number | null;
  toP95Ms: number | null;
  notes: string | null;
  raw: Record<string, unknown>;
}

export interface MarketplaceAnalyticsReport {
  rows: MarketplaceAnalyticsRow[];
  deltas: MarketplaceVersionDelta[];
  truncated: boolean;
  raw: Record<string, unknown>;
}

export function parseMarketplaceCatalogEntry(value: unknown): MarketplaceCatalogEntry {
  const ctx = "MarketplaceCatalogEntry";
  const obj = asObject(value, ctx);
  const ownerObj = optObject(obj, "owner", ctx) ?? {};
  return {
    id: reqString(obj, "id", ctx),
    plane: reqString(obj, "plane", ctx),
    resourceKind: reqString(obj, "resource_kind", ctx),
    name: reqString(obj, "name", ctx),
    description: optString(obj, "description", ctx),
    latestVersion: optString(obj, "latest_version", ctx),
    latestDigest: optString(obj, "latest_digest", ctx),
    owner: {
      principalId: optString(ownerObj, "principal_id", `${ctx}.owner`),
      group: optString(ownerObj, "group", `${ctx}.owner`),
      agentId: optString(ownerObj, "agent_id", `${ctx}.owner`),
    },
    visibility: reqString(obj, "visibility", ctx),
    tags: stringMap(obj, "tags", ctx),
    trustTier: reqString(obj, "trust_tier", ctx),
    trustScore: optNumber(obj, "trust_score", ctx),
    sampleCount: optInt(obj, "sample_count", ctx),
    distinctPrincipals: optInt(obj, "distinct_principals", ctx),
    distinctWorkforceUsers: optInt(obj, "distinct_workforce_users", ctx),
    distinctGroups: optInt(obj, "distinct_groups", ctx),
    capabilities: stringList(obj, "capabilities", ctx),
    raw: obj,
  };
}

export function parseMarketplaceCatalogPage(value: unknown): MarketplaceCatalogPage {
  const ctx = "MarketplaceCatalogPage";
  const obj = asObject(value, ctx);
  return {
    entries: objectList(obj, "entries", ctx).map(parseMarketplaceCatalogEntry),
    total: reqInt(obj, "total", ctx),
    limit: reqInt(obj, "limit", ctx),
    offset: reqInt(obj, "offset", ctx),
    raw: obj,
  };
}

export function parseSkillActivationAnalytics(value: unknown): SkillActivationAnalytics {
  const ctx = "SkillActivationAnalytics";
  const obj = asObject(value, ctx);
  return {
    reportedActivations: reqInt(obj, "reported_activations", ctx),
    corroboratedActivations: reqInt(obj, "corroborated_activations", ctx),
    corroboratedTraces: reqInt(obj, "corroborated_traces", ctx),
    corroboratedPrincipals: reqInt(obj, "corroborated_principals", ctx),
    triggerExplicit: reqInt(obj, "trigger_explicit", ctx),
    triggerProactive: reqInt(obj, "trigger_proactive", ctx),
    triggerNested: reqInt(obj, "trigger_nested", ctx),
    triggerUnknown: reqInt(obj, "trigger_unknown", ctx),
    corroboratedExplicit: reqInt(obj, "corroborated_explicit", ctx),
    corroboratedProactive: reqInt(obj, "corroborated_proactive", ctx),
    corroboratedNested: reqInt(obj, "corroborated_nested", ctx),
    corroboratedTriggerUnknown: reqInt(obj, "corroborated_trigger_unknown", ctx),
    pluginInstalledCount: optInt(obj, "plugin_installed_count", ctx),
    pluginLoadedCount: optInt(obj, "plugin_loaded_count", ctx),
    redactedCount: optInt(obj, "redacted_count", ctx),
    managedLlmRecords: optInt(obj, "managed_llm_records", ctx),
    managedTokens: intMap(obj, "managed_tokens", ctx),
    managedTokensUnknown: intMap(obj, "managed_tokens_unknown", ctx),
    managedCacheHitRatio: optNumber(obj, "managed_cache_hit_ratio", ctx),
    managedUncachedInputTokens: optInt(obj, "managed_uncached_input_tokens", ctx),
    managedCost: parseCostTotalListField(obj, "managed_cost", ctx),
    managedUnknownCostRecords: optInt(obj, "managed_unknown_cost_records", ctx),
    raw: obj,
  };
}

export function parseMarketplaceAnalyticsReport(value: unknown): MarketplaceAnalyticsReport {
  const ctx = "MarketplaceAnalyticsReport";
  const obj = asObject(value, ctx);
  const truncated = optBoolean(obj, "truncated", ctx);
  if (truncated === null) throw decodeError(`${ctx}.truncated: expected boolean`);
  return {
    rows: objectList(obj, "rows", ctx).map((r, i) => {
      const c = `${ctx}.rows[${i}]`;
      const actRaw = optObject(r, "activations", c);
      return {
        plane: reqString(r, "plane", c),
        resourceKind: reqString(r, "resource_kind", c),
        resourceId: reqString(r, "resource_id", c),
        version: optString(r, "version", c),
        digest: optString(r, "digest", c),
        invocations: reqInt(r, "invocations", c),
        okCount: reqInt(r, "ok_count", c),
        errorCount: reqInt(r, "error_count", c),
        deniedCount: reqInt(r, "denied_count", c),
        reportedCount: optInt(r, "reported_count", c),
        reportedUniquePrincipals: optInt(r, "reported_unique_principals", c),
        successRate: optNumber(r, "success_rate", c),
        uniquePrincipals: reqInt(r, "unique_principals", c),
        uniqueGroups: reqInt(r, "unique_groups", c),
        latencyP50Ms: optInt(r, "latency_p50_ms", c),
        latencyP95Ms: optInt(r, "latency_p95_ms", c),
        currency: optString(r, "currency", c),
        totalCostMinor: optString(r, "total_cost_minor", c),
        knownCostMinor: optString(r, "known_cost_minor", c),
        cost: parseCostTotalListField(r, "cost", c),
        unknownCostCount: reqInt(r, "unknown_cost_count", c),
        activations: actRaw !== null ? parseSkillActivationAnalytics(actRaw) : null,
        raw: r,
      };
    }),
    deltas: objectList(obj, "deltas", ctx).map((d, i) => {
      const c = `${ctx}.deltas[${i}]`;
      return {
        assetId: reqString(d, "asset_id", c),
        plane: reqString(d, "plane", c),
        fromVersion: reqString(d, "from_version", c),
        fromDigest: reqString(d, "from_digest", c),
        toVersion: reqString(d, "to_version", c),
        toDigest: reqString(d, "to_digest", c),
        fromSuccessRate: optNumber(d, "from_success_rate", c),
        toSuccessRate: optNumber(d, "to_success_rate", c),
        successRateDelta: optNumber(d, "success_rate_delta", c),
        fromP95Ms: optInt(d, "from_p95_ms", c),
        toP95Ms: optInt(d, "to_p95_ms", c),
        notes: optString(d, "notes", c),
        raw: d,
      };
    }),
    truncated,
    raw: obj,
  };
}

// ---------------------------------------------------------------- budget adjustments & top-ups

export type BudgetAdjustmentSpec = components["schemas"]["BudgetAdjustment"] & { [ext: string]: unknown };
export type BudgetTopUpRequest = components["schemas"]["BudgetTopUpRequest"] & { [ext: string]: unknown };

export interface BudgetAdjustmentRecord {
  id: string;
  tenantId: string | null;
  kind: string | null;
  revision: Revision;
  adjustment: BudgetAdjustmentSpec;
  spec: BudgetAdjustmentSpec | null;
  raw: Record<string, unknown>;
}

export function parseBudgetAdjustmentRecord(value: unknown): BudgetAdjustmentRecord {
  const ctx = "BudgetAdjustmentRecord";
  const obj = asObject(value, ctx);
  const adjustment = optObject(obj, "adjustment", ctx) ?? optObject(obj, "spec", ctx);
  if (!adjustment) throw decodeError(`${ctx}.adjustment: expected object`);
  return {
    id: reqString(obj, "id", ctx),
    tenantId: optString(obj, "tenant_id", ctx),
    kind: optString(obj, "kind", ctx),
    revision: reqRevision(obj, "revision", ctx),
    adjustment: adjustment as BudgetAdjustmentSpec,
    spec: optObject(obj, "spec", ctx) as BudgetAdjustmentSpec | null,
    raw: obj,
  };
}

export function parseBudgetAdjustmentList(value: unknown): BudgetAdjustmentRecord[] {
  return parseNullableArray(value, "BudgetAdjustmentList", parseBudgetAdjustmentRecord);
}

export function parseBudgetAdjustmentPage(value: unknown): ResourcePage<BudgetAdjustmentRecord> {
  return parseResourcePage(value, parseBudgetAdjustmentRecord);
}

// ---------------------------------------------------------------- egress

export type EgressEvaluateRequest = components["schemas"]["EgressEvaluateRequest"] & { [ext: string]: unknown };
export type EgressEvaluateResponse = components["schemas"]["EgressEvaluateResponse"] & { [ext: string]: unknown };
export type EgressSettleRequest = components["schemas"]["EgressSettleRequest"] & { [ext: string]: unknown };
export type EgressSettleResponse = components["schemas"]["EgressSettleResponse"] & { [ext: string]: unknown };

export function parseEgressEvaluateResponse(value: unknown): EgressEvaluateResponse {
  const ctx = "EgressEvaluateResponse";
  const obj = asObject(value, ctx);
  reqString(obj, "decision", ctx);
  return obj as EgressEvaluateResponse;
}

export function parseEgressSettleResponse(value: unknown): EgressSettleResponse {
  const ctx = "EgressSettleResponse";
  const obj = asObject(value, ctx);
  if (typeof obj["settled"] !== "boolean") throw decodeError(`${ctx}.settled: expected boolean`);
  return obj as EgressSettleResponse;
}

// ---------------------------------------------------------------- price catalog & usage backfill

export interface PriceCatalogSearchOptions {
  q?: string;
  provider?: string;
  source?: string;
  limit?: number;
}

export type PriceCatalogEntry = components["schemas"]["PriceCatalogEntry"] & { [ext: string]: unknown };
export type PriceCatalogSearchResponse = components["schemas"]["PriceCatalogSearchResponse"] & { [ext: string]: unknown };
export type PriceCatalogImportRequest = components["schemas"]["PriceCatalogImportRequest"] & { [ext: string]: unknown };
export type PriceCatalogImportResponse = components["schemas"]["PriceCatalogImportResponse"] & { [ext: string]: unknown };

export interface UsageBackfillRequest {
  since?: string;
  until?: string;
  model_id?: string;
  provider?: string;
  dry_run?: boolean;
  limit?: number;
  cursor?: string;
}

export interface UsageBackfillResult {
  scanned: number | null;
  priced: number | null;
  skipped: number | null;
  dryRun: boolean | null;
  nextCursor: string | null;
  truncated: boolean | null;
  raw: Record<string, unknown>;
}

export function parsePriceCatalogSearchResponse(value: unknown): PriceCatalogSearchResponse {
  const ctx = "PriceCatalogSearchResponse";
  const obj = asObject(value, ctx);
  reqString(obj, "source", ctx);
  reqInt(obj, "total", ctx);
  objectList(obj, "entries", ctx);
  return obj as PriceCatalogSearchResponse;
}

export function parsePriceCatalogImportResponse(value: unknown): PriceCatalogImportResponse {
  const ctx = "PriceCatalogImportResponse";
  const obj = asObject(value, ctx);
  reqString(obj, "source", ctx);
  if (typeof obj["dry_run"] !== "boolean") throw decodeError(`${ctx}.dry_run: expected boolean`);
  reqInt(obj, "imported", ctx);
  objectList(obj, "results", ctx);
  return obj as PriceCatalogImportResponse;
}

export function parseUsageBackfillResult(value: unknown): UsageBackfillResult {
  const ctx = "UsageBackfillResult";
  const obj = asObject(value, ctx);
  return {
    scanned: optInt(obj, "scanned", ctx),
    priced: optInt(obj, "priced", ctx) ?? optInt(obj, "updated", ctx),
    skipped: optInt(obj, "skipped", ctx),
    dryRun: optBoolean(obj, "dry_run", ctx),
    nextCursor: optString(obj, "next_cursor", ctx),
    truncated: optBoolean(obj, "truncated", ctx),
    raw: obj,
  };
}

// ---------------------------------------------------------------- shared skills, shared agents, trust, invocations

export type TrustTier = "unverified" | "emerging" | "trusted" | "verified" | "quarantined" | string;

export interface TrustSummary {
  tier: TrustTier;
  attested: boolean;
  quarantined: boolean;
  trustScore: number | null;
  wilsonLowerBound: number | null;
  successRate: number | null;
  totalManagedUses: number | null;
  distinctGroups: number | null;
  raw: Record<string, unknown>;
}

export interface TrustAttestationResult {
  attestation: Record<string, unknown>;
  trust: TrustSummary;
  raw: Record<string, unknown>;
}

export interface TrustQuarantineResult {
  quarantine: Record<string, unknown>;
  trust: TrustSummary;
  raw: Record<string, unknown>;
}

export interface TrustTargetQuery {
  version?: string;
  digest?: string;
}

export interface TrustGovernanceInput {
  version?: string;
  digest?: string;
  reason?: string;
  note?: string;
  expectedRevision?: Revision;
  [ext: string]: unknown;
}

export interface ResourceGrant {
  subject_kind: string;
  subject: string;
  verbs: string[];
}

export interface UpdateSharesInput {
  expectedRevision?: Revision;
  visibility?: string;
  grants?: ResourceGrant[];
}

export interface SharedAgent {
  id: string;
  tenantId: string;
  name: string;
  description: string | null;
  tags: Record<string, string>;
  owner: Record<string, unknown>;
  visibility: string;
  grants: Array<Record<string, unknown>>;
  provenance: Record<string, unknown>;
  latestVersion: string;
  latestDigest: string;
  versions: Array<Record<string, unknown>>;
  revision: Revision;
  updatedAt: string;
  version: string | null;
  digest: string | null;
  spec: Record<string, unknown> | null;
  trust: TrustSummary;
  raw: Record<string, unknown>;
}

export type SharedAgentInvokeInput = components["schemas"]["SharedAgentInvokeInput"] & { [ext: string]: unknown };
export type SharedAgentInvokeResult = Omit<components["schemas"]["SharedAgentInvokeResult"], "trust"> & {
  trust: TrustSummary;
  raw: Record<string, unknown>;
};

export interface ListSharedAgentsOptions {
  accessPoint?: string;
  q?: string;
  tag?: string;
  tags?: Record<string, string>;
  minTrustTier?: string;
  visibility?: string;
  includeUnadmitted?: boolean;
  limit?: number;
}

export interface SharedSkillFile {
  path: string;
  content?: string;
  sha256?: string;
  size_bytes?: number;
  [ext: string]: unknown;
}

export interface SharedSkill {
  id: string;
  name: string;
  tenantId: string | null;
  description: string | null;
  tags: Record<string, string>;
  visibility: string | null;
  latestVersion: string | null;
  latestDigest: string | null;
  revision: Revision | null;
  updatedAt: string | null;
  trust: TrustSummary;
  raw: Record<string, unknown>;
}

export interface SharedSkillBundle {
  id: string;
  name: string;
  version: string;
  digest: string;
  requestId: string | null;
  files: SharedSkillFile[];
  trust: TrustSummary;
  raw: Record<string, unknown>;
}

export interface CreateSharedSkillInput {
  id?: string;
  name: string;
  description?: string;
  visibility?: string;
  grants?: ResourceGrant[];
  tags?: Record<string, string>;
  version?: string;
  files: SharedSkillFile[];
  accessPoint?: string;
  [ext: string]: unknown;
}

export interface PublishSharedSkillVersionInput {
  version?: string;
  files: SharedSkillFile[];
  expectedRevision?: Revision;
  accessPoint?: string;
  [ext: string]: unknown;
}

export interface ListSharedSkillsOptions {
  accessPoint?: string;
  q?: string;
  tag?: string;
  tags?: Record<string, string>;
  minTrustTier?: string;
  visibility?: string;
  includeUnadmitted?: boolean;
  limit?: number;
}

export interface GetSharedSkillBundleOptions {
  accessPoint?: string;
  version?: string;
  digest?: string;
}

export interface CreateSharedAgentInput {
  id?: string;
  name: string;
  description?: string;
  visibility?: string;
  grants?: ResourceGrant[];
  tags?: Record<string, string>;
  version?: string;
  spec: Record<string, unknown>;
  accessPoint?: string;
  [ext: string]: unknown;
}

export interface PublishSharedAgentVersionInput {
  version?: string;
  spec: Record<string, unknown>;
  expectedRevision?: Revision;
  accessPoint?: string;
  [ext: string]: unknown;
}

export type SkillInvocationStatus = "ok" | "error" | "denied" | "unknown" | string;

export interface SkillInvocation {
  reportedBy: string | null;
  reportedAt: string;
  id: string;
  agentId: string;
  instanceId: string;
  skillName: string;
  userId: string | null;
  status: SkillInvocationStatus;
  startedAt: string;
  durationMs: number | null;
  error: string | null;
  traceId: string | null;
  spanId: string | null;
  parentSpanId: string | null;
  raw: Record<string, unknown>;
}

export interface SkillInvocationListOptions {
  agentId?: string;
  skill?: string;
  limit?: number;
}

export type RecordSkillInvocationRequest = components["schemas"]["RecordSkillInvocationRequest"] & { [ext: string]: unknown };

export function parseTrustSummary(value: unknown): TrustSummary {
  const ctx = "TrustSummary";
  const obj = optObject({ v: value }, "v", ctx) ?? {};
  return {
    tier: optString(obj, "tier", ctx) ?? "unverified",
    attested: optBoolean(obj, "attested", ctx) === true,
    quarantined: optBoolean(obj, "quarantined", ctx) === true,
    trustScore: optNumber(obj, "trust_score", ctx),
    wilsonLowerBound: optNumber(obj, "wilson_lower_bound", ctx),
    successRate: optNumber(obj, "success_rate", ctx),
    totalManagedUses: optInt(obj, "total_managed_uses", ctx),
    distinctGroups: optInt(obj, "distinct_groups", ctx),
    raw: obj,
  };
}

export function parseTrustAttestationResult(value: unknown): TrustAttestationResult {
  const ctx = "TrustAttestationResult";
  const obj = asObject(value, ctx);
  return {
    attestation: optObject(obj, "attestation", ctx) ?? {},
    trust: parseTrustSummary(obj["trust"]),
    raw: obj,
  };
}

export function parseTrustQuarantineResult(value: unknown): TrustQuarantineResult {
  const ctx = "TrustQuarantineResult";
  const obj = asObject(value, ctx);
  return {
    quarantine: optObject(obj, "quarantine", ctx) ?? {},
    trust: parseTrustSummary(obj["trust"]),
    raw: obj,
  };
}

export function parseSharedAgent(value: unknown): SharedAgent {
  const ctx = "SharedAgent";
  const obj = asObject(value, ctx);
  return {
    id: reqString(obj, "id", ctx),
    tenantId: reqString(obj, "tenant_id", ctx),
    name: reqString(obj, "name", ctx),
    description: optString(obj, "description", ctx),
    tags: stringMap(obj, "tags", ctx),
    owner: optObject(obj, "owner", ctx) ?? {},
    visibility: reqString(obj, "visibility", ctx),
    grants: objectList(obj, "grants", ctx),
    provenance: optObject(obj, "provenance", ctx) ?? {},
    latestVersion: reqString(obj, "latest_version", ctx),
    latestDigest: reqString(obj, "latest_digest", ctx),
    versions: objectList(obj, "versions", ctx),
    revision: reqRevision(obj, "revision", ctx),
    updatedAt: reqString(obj, "updated_at", ctx),
    version: optString(obj, "version", ctx),
    digest: optString(obj, "digest", ctx),
    spec: optObject(obj, "spec", ctx),
    trust: parseTrustSummary(obj["trust"]),
    raw: obj,
  };
}

export function parseSharedAgentList(value: unknown): SharedAgent[] {
  const ctx = "SharedAgentList";
  if (Array.isArray(value)) return value.map(parseSharedAgent);
  const obj = asObject(value, ctx);
  return objectList(obj, "shared_agents", ctx).map(parseSharedAgent);
}

export function parseSharedAgentInvokeResult(value: unknown): SharedAgentInvokeResult {
  const ctx = "SharedAgentInvokeResult";
  const obj = asObject(value, ctx);
  reqString(obj, "agent_id", ctx);
  reqString(obj, "version", ctx);
  reqString(obj, "digest", ctx);
  reqString(obj, "request_id", ctx);
  return {
    ...(obj as Omit<SharedAgentInvokeResult, "trust" | "raw">),
    trust: parseTrustSummary(obj["trust"]),
    raw: obj,
  };
}

export function parseSharedSkill(value: unknown): SharedSkill {
  const ctx = "SharedSkill";
  const obj = asObject(value, ctx);
  return {
    id: reqString(obj, "id", ctx),
    name: optString(obj, "name", ctx) ?? reqString(obj, "id", ctx),
    tenantId: optString(obj, "tenant_id", ctx),
    description: optString(obj, "description", ctx),
    tags: stringMap(obj, "tags", ctx),
    visibility: optString(obj, "visibility", ctx),
    latestVersion: optString(obj, "latest_version", ctx),
    latestDigest: optString(obj, "latest_digest", ctx),
    revision: optRevision(obj, "revision", ctx),
    updatedAt: optString(obj, "updated_at", ctx),
    trust: parseTrustSummary(obj["trust"]),
    raw: obj,
  };
}

export function parseSharedSkillList(value: unknown): SharedSkill[] {
  const ctx = "SharedSkillList";
  if (Array.isArray(value)) return value.map(parseSharedSkill);
  const obj = asObject(value, ctx);
  if (Array.isArray(obj["shared_skills"])) {
    return objectList(obj, "shared_skills", ctx).map(parseSharedSkill);
  }
  if (Array.isArray(obj["skills"])) {
    return objectList(obj, "skills", ctx).map(parseSharedSkill);
  }
  return [];
}

export function parseSharedSkillBundle(value: unknown): SharedSkillBundle {
  const ctx = "SharedSkillBundle";
  const obj = asObject(value, ctx);
  const files = objectList(obj, "files", ctx).map((f, i) => ({
    ...f,
    path: reqString(f, "path", `${ctx}.files[${i}]`),
  })) as SharedSkillFile[];
  return {
    id: reqString(obj, "id", ctx),
    name: optString(obj, "name", ctx) ?? reqString(obj, "id", ctx),
    version: reqString(obj, "version", ctx),
    digest: reqString(obj, "digest", ctx),
    requestId: optString(obj, "request_id", ctx),
    files,
    trust: parseTrustSummary(obj["trust"]),
    raw: obj,
  };
}

export function parseSkillInvocation(value: unknown): SkillInvocation {
  const ctx = "SkillInvocation";
  const obj = asObject(value, ctx);
  return {
    reportedBy: optString(obj, "reported_by", ctx),
    reportedAt: reqString(obj, "reported_at", ctx),
    id: reqString(obj, "id", ctx),
    agentId: reqString(obj, "agent_id", ctx),
    instanceId: reqString(obj, "instance_id", ctx),
    skillName: reqString(obj, "skill_name", ctx),
    userId: optString(obj, "user_id", ctx),
    status: reqString(obj, "status", ctx),
    startedAt: reqString(obj, "started_at", ctx),
    durationMs: optInt(obj, "duration_ms", ctx),
    error: optString(obj, "error", ctx),
    traceId: optString(obj, "trace_id", ctx),
    spanId: optString(obj, "span_id", ctx),
    parentSpanId: optString(obj, "parent_span_id", ctx),
    raw: obj,
  };
}

export function parseSkillInvocationList(value: unknown): SkillInvocation[] {
  return parseNullableArray(value, "SkillInvocationList", parseSkillInvocation);
}

// ---------------------------------------------------------------- open A2A gateway & delegations

export type GatewayAgentCard = components["schemas"]["GatewayAgentCard"] & { [ext: string]: unknown };
export type A2AGatewayRPCRequest = components["schemas"]["A2AGatewayRPCRequest"] & { [ext: string]: unknown };
export type A2AGatewayRPCResponse = components["schemas"]["A2AGatewayRPCResponse"] & { [ext: string]: unknown };

export interface Delegation {
  reportedBy: string | null;
  reportedAt: string;
  updatedBy: string | null;
  updatedAt: string | null;
  id: string;
  callerAgentId: string;
  calleeAgentId: string;
  callerInstanceId: string;
  calleeInstanceId: string;
  taskType: string;
  status: string;
  userId: string;
  startedAt: string;
  completedAt: string | null;
  durationMs: number | null;
  error: string | null;
  parentId: string | null;
  traceId: string | null;
  spanId: string | null;
  parentSpanId: string | null;
  raw: Record<string, unknown>;
}

export interface DelegationChain {
  root: Delegation;
  children: Delegation[];
  depth: number;
  totalDurationMs: number;
  raw: Record<string, unknown>;
}

export interface DelegationsPage {
  delegations: Delegation[];
  nextCursor: string | null;
  raw: Record<string, unknown>;
}

export interface DelegationListOptions {
  agentId?: string;
  limit?: number;
  cursor?: string;
}

export function parseGatewayAgentCard(value: unknown): GatewayAgentCard {
  const ctx = "GatewayAgentCard";
  const obj = asObject(value, ctx);
  reqString(obj, "name", ctx);
  reqString(obj, "url", ctx);
  reqString(obj, "version", ctx);
  return obj as GatewayAgentCard;
}

export function parseA2AGatewayRPCResponse(value: unknown): A2AGatewayRPCResponse {
  const ctx = "A2AGatewayRPCResponse";
  const obj = asObject(value, ctx);
  reqString(obj, "jsonrpc", ctx);
  return obj as A2AGatewayRPCResponse;
}

export function parseDelegation(value: unknown): Delegation {
  const ctx = "Delegation";
  const obj = asObject(value, ctx);
  return {
    reportedBy: optString(obj, "reported_by", ctx),
    reportedAt: reqString(obj, "reported_at", ctx),
    updatedBy: optString(obj, "updated_by", ctx),
    updatedAt: optString(obj, "updated_at", ctx),
    id: reqString(obj, "id", ctx),
    callerAgentId: reqString(obj, "caller_agent_id", ctx),
    calleeAgentId: reqString(obj, "callee_agent_id", ctx),
    callerInstanceId: reqString(obj, "caller_instance_id", ctx),
    calleeInstanceId: reqString(obj, "callee_instance_id", ctx),
    taskType: reqString(obj, "task_type", ctx),
    status: reqString(obj, "status", ctx),
    userId: reqString(obj, "user_id", ctx),
    startedAt: reqString(obj, "started_at", ctx),
    completedAt: optString(obj, "completed_at", ctx),
    durationMs: optInt(obj, "duration_ms", ctx),
    error: optString(obj, "error", ctx),
    parentId: optString(obj, "parent_id", ctx),
    traceId: optString(obj, "trace_id", ctx),
    spanId: optString(obj, "span_id", ctx),
    parentSpanId: optString(obj, "parent_span_id", ctx),
    raw: obj,
  };
}

export function parseDelegationsPage(value: unknown): DelegationsPage {
  const ctx = "DelegationsPage";
  const obj = asObject(value, ctx);
  return {
    delegations: objectList(obj, "delegations", ctx).map(parseDelegation),
    nextCursor: optString(obj, "next_cursor", ctx),
    raw: obj,
  };
}

export function parseDelegationChain(value: unknown): DelegationChain {
  const ctx = "DelegationChain";
  const obj = asObject(value, ctx);
  return {
    root: parseDelegation(obj["root"]),
    children: objectList(obj, "children", ctx).map(parseDelegation),
    depth: reqInt(obj, "depth", ctx),
    totalDurationMs: reqInt(obj, "total_duration_ms", ctx),
    raw: obj,
  };
}

// ---------------------------------------------------------------- MCP connection tools, rules test, OAuth authorization

export type ToolCallRequest = components["schemas"]["ToolCallRequest"] & { [ext: string]: unknown };
export type ToolCallResult = components["schemas"]["ToolCallResult"] & { [ext: string]: unknown };
export type ToolRulesTestRequest = components["schemas"]["ToolRulesTestRequest"] & { [ext: string]: unknown };
export type ToolRulesTestResult = components["schemas"]["ToolRulesTestResult"] & { [ext: string]: unknown };
export type ToolAuthorizationStartRequest = components["schemas"]["ToolAuthorizationStartRequest"] & { [ext: string]: unknown };
export type ToolAuthorizationChallenge = components["schemas"]["ToolAuthorizationChallenge"] & { [ext: string]: unknown };
export type ToolAuthorizationResponse = components["schemas"]["ToolAuthorizationResponse"] & { [ext: string]: unknown };
export type ToolAuthorizationSessionInfo = components["schemas"]["ToolAuthorizationSessionInfo"] & { [ext: string]: unknown };

export function parseToolCallResult(value: unknown): ToolCallResult {
  const ctx = "ToolCallResult";
  const obj = asObject(value, ctx);
  if (Array.isArray(obj["content"])) return obj as ToolCallResult;
  const result = optObject(obj, "result", ctx);
  if (result && Array.isArray(result["content"])) return result as ToolCallResult;
  throw decodeError(`${ctx}.content: expected array`);
}

export function parseToolRulesTestResult(value: unknown): ToolRulesTestResult {
  const ctx = "ToolRulesTestResult";
  const obj = asObject(value, ctx);
  reqString(obj, "connection", ctx);
  reqString(obj, "tool", ctx);
  reqString(obj, "decision", ctx);
  if (typeof obj["list_hidden"] !== "boolean") {
    throw decodeError(`${ctx}.list_hidden: expected boolean`);
  }
  return obj as ToolRulesTestResult;
}

export function parseToolAuthorizationChallenge(value: unknown): ToolAuthorizationChallenge {
  const ctx = "ToolAuthorizationChallenge";
  const obj = asObject(value, ctx);
  reqString(obj, "flow_id", ctx);
  reqString(obj, "authorization_url", ctx);
  reqString(obj, "expires_at", ctx);
  return obj as ToolAuthorizationChallenge;
}

export function parseToolAuthorizationSessionInfo(value: unknown): ToolAuthorizationSessionInfo {
  const ctx = "ToolAuthorizationSessionInfo";
  const obj = asObject(value, ctx);
  reqString(obj, "binding", ctx);
  reqString(obj, "grant_id", ctx);
  reqString(obj, "status", ctx);
  return obj as ToolAuthorizationSessionInfo;
}
