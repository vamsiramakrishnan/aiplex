import {
  parseSandboxLease,
  parseSandboxLeaseList,
  parseSandboxPolicy,
  type SandboxLease,
  type SandboxPolicy,
  type SandboxRequest,
} from "./sandboxes.js";
import { parseSimulation, type Simulation, type SimulationRequest } from "./simulation.js";
import { assertCanonicalSpecification } from './wire-guards.js';
import { AiplexError } from "./errors.js";
import { consumeSSE } from "./sse.js";
import { encodeResourceId, httpRequest, HTTPError, queryParams, revisionHeader, type Revision } from "./transport.js";
import type { CapabilityList, RequestExplanation, InspectionCoverage, InspectionPreview, InspectionTarget } from "./wire.js";
import {
  buildCallHeaders,
  consumeAuditExportNDJSON,
  parseAlertDeliveryResult,
  parseAlertEventCatalog,
  parseAlertWebhookList,
  parseAlertWebhookRecord,
  parseAuditPage,
  parseCurrentTenantResponse,
  parseDashboardStats,
  parseExecutionEventList,
  parseExecutionRun,
  parseFleetDecisionResult,
  parseFleetDeviceDetail,
  parseFleetDeviceRecord,
  parseFleetReceiptResult,
  parseFleetRecordArrayOrPage,
  parseFleetRingRecord,
  parseFleetRolloutRecord,
  parseFleetRolloutReport,
  parseOperatorAuditList,
  parsePlatformPostureReport,
  parsePolicyDenial,
  parsePolicyDenialsPage,
  parseReadinessReport,
  parseRunsHealth,
  parseRunsPage,
  parseTenantListResponse,
  parseTenantSummary,
  parseTenantView,
  type AlertDeliveryResult,
  type AlertEventCatalog,
  type AlertWebhookRecord,
  type AlertWebhookSpec,
  type AuditExportResult,
  type AuditExportStreamItem,
  type AuditFilter,
  type AuditPage,
  type CallMetadataOptions,
  type CancelRunRequest,
  type CurrentTenantResponse,
  type DashboardStats,
  type EnvoyLiteBundle,
  type EnvoyLiteRequest,
  type ExecutionEvent,
  type ExecutionRun,
  type FleetDecisionRequest,
  type FleetDecisionResult,
  type FleetDeviceDetail,
  type FleetDevicePage,
  type FleetDeviceRecord,
  type FleetDeviceUpdate,
  type FleetEnrollRequest,
  type FleetReceipt,
  type FleetReceiptResult,
  type FleetRingPage,
  type FleetRingRecord,
  type FleetRingSpec,
  type FleetRolloutPage,
  type FleetRolloutRecord,
  type FleetRolloutReport,
  type FleetRolloutSpec,
  type MDMBundle,
  type MDMCatalog,
  type MDMRenderRequest,
  type OperatorAudit,
  type PlatformPostureReport,
  type PolicyDenial,
  type PolicyDenialCreateInput,
  type PolicyDenialsPage,
  type ReadinessReport,
  type RunActionOptions,
  type RunListOptions,
  type RunsHealth,
  type RunsPage,
  type SignalRunRequest,
  type TenantListResponse,
  type TenantSpec,
  type TenantSummary,
  type TenantView,
} from "./platform.js";
import {
  parseAgentIdentityPlan,
  parseAgentVerifyResponse,
  parseAgentIdentityPresetCatalog,
  parseBindingView,
  parseBindingViewList,
  parseInvalidateResponse,
  parseLoginDiscovery,
  parseOAuthAuthorizationStart,
  parseOAuthProfileList,
  parseOAuthProfileRecord,
  parseOAuthSessionStatus,
  parseOIDCDiscoveryResponse,
  parseUserIdentityPlan,
  parseUserIdentityPresetCatalog,
  parseUserProviderView,
  parseUserProviderViewList,
  parseUserVerifyResponse,
  type AgentBindingRequest,
  type AgentIdentityPlan,
  type AgentIdentityPresetCatalog,
  type AgentVerifyRequest,
  type AgentVerifyResponse,
  type BindingView,
  type InvalidateRequest,
  type InvalidateResponse,
  type LoginDiscovery,
  type OAuthAuthorizationCallbackRequest,
  type OAuthAuthorizationStart,
  type OAuthAuthorizationStartRequest,
  type OAuthProfileRecord,
  type OAuthProfileSpec,
  type OAuthSessionStatus,
  type OIDCDiscoveryRequest,
  type OIDCDiscoveryResponse,
  type UserIdentityPlan,
  type UserIdentityPresetCatalog,
  type UserProviderRequest,
  type UserProviderView,
  type UserVerifyRequest,
  type UserVerifyResponse,
} from "./identity.js";
import {
  encodeBudgetAdjustmentId,
  parseA2AGatewayRPCResponse,
  parseBudgetAdjustmentList,
  parseBudgetAdjustmentPage,
  parseBudgetAdjustmentRecord,
  parseDelegation,
  parseDelegationChain,
  parseDelegationsPage,
  parseEgressEvaluateResponse,
  parseEgressSettleResponse,
  parseGatewayAgentCard,
  parseMarketplaceAnalyticsReport,
  parseMarketplaceCatalogPage,
  parsePriceCatalogImportResponse,
  parsePriceCatalogSearchResponse,
  parseSharedAgent,
  parseSharedAgentInvokeResult,
  parseSharedAgentList,
  parseSharedSkill,
  parseSharedSkillBundle,
  parseSharedSkillList,
  parseSkillInvocation,
  parseSkillInvocationList,
  parseToolAuthorizationChallenge,
  parseToolAuthorizationSessionInfo,
  parseToolCallResult,
  parseToolRulesTestResult,
  parseTrustAttestationResult,
  parseTrustQuarantineResult,
  parseTrustSummary,
  parseUsageBackfillResult,
  type A2AGatewayRPCRequest,
  type A2AGatewayRPCResponse,
  type BudgetAdjustmentRecord,
  type BudgetAdjustmentSpec,
  type BudgetTopUpRequest,
  type CreateSharedAgentInput,
  type CreateSharedSkillInput,
  type Delegation,
  type DelegationChain,
  type DelegationListOptions,
  type DelegationsPage,
  type EgressEvaluateRequest,
  type EgressEvaluateResponse,
  type EgressSettleRequest,
  type EgressSettleResponse,
  type GatewayAgentCard,
  type GetSharedSkillBundleOptions,
  type ListSharedAgentsOptions,
  type ListSharedSkillsOptions,
  type MarketplaceAnalyticsOptions,
  type MarketplaceAnalyticsReport,
  type MarketplaceCatalogPage,
  type MarketplaceListOptions,
  type PriceCatalogEntry,
  type PriceCatalogImportRequest,
  type PriceCatalogImportResponse,
  type PriceCatalogSearchOptions,
  type PriceCatalogSearchResponse,
  type PublishSharedAgentVersionInput,
  type PublishSharedSkillVersionInput,
  type RecordSkillInvocationRequest,
  type SharedAgent,
  type SharedAgentInvokeInput,
  type SharedAgentInvokeResult,
  type SharedSkill,
  type SharedSkillBundle,
  type SkillInvocation,
  type SkillInvocationListOptions,
  type ToolAuthorizationChallenge,
  type ToolAuthorizationResponse,
  type ToolAuthorizationSessionInfo,
  type ToolAuthorizationStartRequest,
  type ToolCallRequest,
  type ToolCallResult,
  type ToolRulesTestRequest,
  type ToolRulesTestResult,
  type TrustAttestationResult,
  type TrustGovernanceInput,
  type TrustQuarantineResult,
  type TrustSummary,
  type TrustTargetQuery,
  type UpdateSharesInput,
  type UsageBackfillRequest,
  type UsageBackfillResult,
} from "./commerce.js";
import {
  type ResourcePage,
  type AccessPointCallerView,
  parseAccessPointCallerView,
  parseResourcePage,
  type AccessPointRecord,
  type AccessPointSpec,
  type ConnectConfig,
  type Feedback,
  type ModelPrice,
  type ModelPriceRecord,
  type ModelSurface,
  type OverviewAccessPointDetail,
  type OverviewAccessPointPage,
  type OverviewAccessPointSummary,
  type OverviewDiagnostics,
  type OverviewSubject,
  type OverviewSubjectDetail,
  type OverviewSubjectPage,
  type ToolConnection,
  type UsageRecord,
  type UsageRecordPage,
  type UsageSummary,
  type Whoami,
  asObject,
  parseCapabilityList,
  parseAccessPointRecord,
  parseConnectConfig,
  parseList,
  parseModelPriceRecord,
  parseModelSurface,
  parseOverviewAccessPointDetail,
  parseOverviewAccessPointPage,
  parseOverviewDiagnostics,
  parseOverviewSubjectDetail,
  parseOverviewSubjectPage,
  parseToolConnection,
  parseUsageRecord,
  parseFeedback,
  parseUsageRecordPage,
  parseUsageSummary,
  parseWhoami,
  toWireAccessPointSpec,
  toWireModelPrice,
  parseBudgetStatus,
  type BudgetStatus,
} from "./models.js";
import {
  type AccessPolicy,
  type AccessPolicyDecision,
  type AccessPolicyExplainRequest,
  type AccessPolicyGroupProjection,
  type AccessPolicyProjectRequest,
  type AccessPolicyRecord,
  type AccessPolicyRecordPage,
  type AccessPolicyStackDecision,
  type AccessPolicyTestRequest,
  type BudgetPreview,
  type BudgetPreviewInput,
  type BudgetRecord,
  type BudgetSpec,
  type HookPolicyRecord,
  type HookPolicySpec,
  type HookPolicyTestInput,
  type HookPolicyTestResult,
  type ModelSurfaceSpec,
  type SurfaceCapacity,
  type ToolConnectionSpec,
  type UsageConfig,
  assertCanonicalAccessPolicy,
  parseAccessPolicyDecision,
  parseAccessPolicyGroupProjection,
  parseAccessPolicyRecord,
  parseAccessPolicyRecordPage,
  parseAccessPolicyStackDecision,
  parseBudgetPreview,
  parseBudgetRecord,
  parseHookPolicyRecord,
  parseHookPolicyTestResult,
  parseSurfaceCapacity,
  parseUsageConfig,
  toWireBudgetPreview,
  toWireHookPolicyTest,
  type PolicyPage,
} from "./admin.js";
import {
  encodeMemoryKeyPath,
  formatMemoryTagsQuery,
  parseApprovalList,
  parseApprovalRequest,
  parseAuditCheckpoint,
  parseMemoryEntriesPage,
  parseMemoryEntry,
  parseMemoryNamespace,
  parseMemoryNamespaceList,
  parseMemorySearchResults,
  parseWorkspaceAttestation,
  parseWorkspaceAttestationList,
  type ApprovalListOptions,
  type ApprovalRequest,
  type ApproverRequirement,
  type AttestationListOptions,
  type AuditCheckpoint,
  type CreateAttestationRequest,
  type CreateMemoryNamespaceRequest,
  type ListMemoryEntriesOptions,
  type ListMemoryNamespacesOptions,
  type MemoryEntriesPage,
  type MemoryEntry,
  type MemoryNamespace,
  type MemorySearchResult,
  type PutMemoryEntryRequest,
  type SearchMemoryRequest,
  type UpdateMemoryNamespaceRequest,
  type UpdateMemorySharesRequest,
  type WorkspaceAttestation,
} from "./trust.js";
import {
  parseBulkAdjustmentResponse,
  parseBulkLicensedSeatsResponse,
  parseContractDiscountList,
  parseContractDiscountRecord,
  parseLicensedSeatList,
  parseLicensedSeatRecord,
  parseMeBudgetsResponse,
  parseMeUsageResponse,
  parseTopUpRequest,
  parseTopUpRequestList,
  type BulkAdjustmentRequest,
  type BulkAdjustmentResponse,
  type BulkLicensedSeatsRequest,
  type BulkLicensedSeatsResponse,
  type ContractDiscount,
  type ContractDiscountRecord,
  type CreateTopUpRequestBody,
  type DecideTopUpRequestBody,
  type LicensedSeat,
  type LicensedSeatListOptions,
  type LicensedSeatRecord,
  type MeBudgetsResponse,
  type MeUsageResponse,
  type MyUsageOptions,
  type ProductivityReportRequest,
  type TopUpRequest,
  type TopUpRequestList,
  type TopUpRequestListOptions,
  type UsageExportOptions,
} from "./enterprise.js";

const USER_AGENT = "aiplex-sdk-ts/0.1.0";

const DEFAULT_TIMEOUT_MS = 30_000;

const VALID_SUBJECT_KINDS = new Set<string>(["agent", "user", "client"]);

const VALID_GROUP_BY = new Set<string>([
  "plane",
  "provider",
  "model_id",
  "tool_name",
  "resource_id",
  "operation",
  "skill",
  "resource_digest",
  "actor_id",
  "principal_id",
  "client_id",
  "access_point_id",
  "caller_kind",
  "billing_tier",
  "budget",
  "status",
  "source",
  "error_class",
  "policy_id",
  "policy_rule",
  "usage_bound",
  "batch",
  "hook_decision",
  "harness",
  "billing_tier",
  "workflow_loop",
  "actor_origin",
]);

const TAG_GROUP = /^tag:[a-z][a-z0-9_.-]{0,31}$/;

const VALID_BUCKETS = new Set<string>(["hour", "day"]);

/**
 * Allowed caller subject kinds in overview endpoints.
 */
export type SubjectKind = "agent" | "user" | "client";

/**
 * Filter parameters for querying usage ledger records and summaries.
 */
export interface UsageFilter {
  plane?: string;
  provider?: string;
  modelId?: string;
  toolName?: string;
  resourceId?: string;
  operation?: string;
  skillName?: string;
  resourceDigest?: string;
  parentRequestId?: string;
  actorId?: string;
  principalId?: string;
  clientId?: string;
  accessPointId?: string;
  callerKind?: string;
  /** Records that drew from this tenant budget. */
  budgetId?: string;
  status?: string;
  source?: string;
  errorClass?: string;
  /** Records decided or audited by this access policy ID. */
  policyId?: string;
  /** Records decided by this access policy rule ID. */
  policyRule?: string;
  usageBound?: string;
  batch?: boolean;
  /** Reported records from one harness (claude-code, codex, gemini-cli). */
  harness?: string;
  /** allow, deny, transform, error, skipped, or none. */
  hookDecision?: string;
  /** settled, estimated, reported, cached or unknown. */
  costBasis?: string;
  billingTier?: string;
  billing_tier?: string;
  workflowLoop?: string;
  workflow_loop?: string;
  actorOrigin?: string;
  actor_origin?: string;
  /**
   * The record of one call, by exact match: AIPlex's request id (the
   * X-Aiplex-Request-Id response header), the caller's X-Client-Request-Id and
   * the W3C trace id (32 lower-case hexadecimal characters).
   */
  requestId?: string;
  clientRequestId?: string;
  traceId?: string;
  /** Records carrying every tag pair, sent as tag.<key>=<value>. */
  tags?: Record<string, string>;
  since?: string;
  until?: string;
}

/**
 * Configuration options for {@link AiplexClient}.
 */
export interface AiplexClientOptions {
  baseUrl?: string;
  token?: string;
  timeoutMs?: number;
  fetch?: typeof fetch;
  /** Cancellation for every operation of this client view. */
  signal?: AbortSignal;
}

function validateId(id: unknown, name = "id"): asserts id is string {
  if (typeof id !== "string" || id.trim() === "") {
    throw new TypeError(`${name} must be a non-empty string`);
  }
}

const CALLER_VIEWS_ONLY =
  "full access-point records require an operator role; use listVisibleAccessPoints for caller views";

/**
 * The access-point list answers a caller without an operator role with caller
 * views (id, display_name, endpoints). They are not records: refuse them by
 * name instead of failing on a missing revision or specification.
 */
function refuseCallerViews(items: unknown): void {
  if (
    Array.isArray(items) &&
    items.some((i) => i !== null && typeof i === "object" && !("spec" in i) && !("revision" in i))
  ) {
    throw new AiplexError({ statusCode: null, code: "decode_error", message: CALLER_VIEWS_ONLY });
  }
}

function validateLimit(limit: number | undefined): void {
  if (limit === undefined) {
    return;
  }
  if (
    typeof limit !== "number" ||
    !Number.isInteger(limit) ||
    limit < 1 ||
    limit > 1000
  ) {
    throw new TypeError("limit must be an integer between 1 and 1000");
  }
}

function validatePutRevision(revision: Revision): void { revisionHeader(revision); }
function validateDeleteRevision(revision: Revision): void { revisionHeader(revision, true); }

function validateSubjectKind(kind: string): void {
  if (typeof kind !== "string" || !VALID_SUBJECT_KINDS.has(kind)) {
    throw new TypeError("kind must be one of 'agent', 'user', or 'client'");
  }
}

const VALID_EXPORT_FORMATS = new Set<string>(["csv", "jsonl"]);

function pickAlias<T>(a: T | undefined, b: T | undefined, name: string): T | undefined {
  if (a !== undefined && b !== undefined && a !== b) {
    throw new TypeError(`${name}: conflicting camelCase and snake_case values`);
  }
  return a !== undefined ? a : b;
}

function normalizeExportGroupList(
  value: string | readonly string[] | undefined,
  field: string,
): string[] | undefined {
  if (value === undefined) return undefined;
  const rawList: readonly unknown[] = typeof value === "string" ? value.split(",") : value;
  if (!Array.isArray(rawList)) {
    throw new TypeError(`${field} must be a string or array of strings`);
  }
  const cleaned: string[] = [];
  const seen = new Set<string>();
  for (const rawEntry of rawList) {
    if (typeof rawEntry !== "string") {
      throw new TypeError(`${field} entries must be strings`);
    }
    const entry = rawEntry.trim();
    if (entry === "") continue;
    if (!VALID_GROUP_BY.has(entry) && !TAG_GROUP.test(entry)) {
      throw new TypeError(`invalid ${field} field: ${entry}`);
    }
    if (seen.has(entry)) {
      throw new TypeError(`duplicate ${field} field: ${entry}`);
    }
    seen.add(entry);
    cleaned.push(entry);
  }
  return cleaned;
}

function applyUsageFilter(
  params: URLSearchParams,
  filter: UsageFilter | undefined,
): void {
  if (!filter) {
    return;
  }
  const stringPairs: Array<[string, string | undefined]> = [
    ["plane", filter.plane],
    ["provider", filter.provider],
    ["model_id", filter.modelId],
    ["tool_name", filter.toolName],
    ["resource_id", filter.resourceId],
    ["operation", filter.operation],
    ["skill", filter.skillName],
    ["resource_digest", filter.resourceDigest],
    ["parent_request_id", filter.parentRequestId],
    ["actor_id", filter.actorId],
    ["principal_id", filter.principalId],
    ["client_id", filter.clientId],
    ["access_point_id", filter.accessPointId],
    ["caller_kind", filter.callerKind],
    ["budget_id", filter.budgetId],
    ["status", filter.status],
    ["source", filter.source],
    ["error_class", filter.errorClass],
    ["policy_id", filter.policyId],
    ["policy_rule", filter.policyRule],
    ["usage_bound", filter.usageBound],
    ["harness", filter.harness],
    ["hook_decision", filter.hookDecision],
    ["cost_basis", filter.costBasis],
    ["billing_tier", pickAlias(filter.billingTier, filter.billing_tier, "billingTier")],
    ["workflow_loop", pickAlias(filter.workflowLoop, filter.workflow_loop, "workflowLoop")],
    ["actor_origin", pickAlias(filter.actorOrigin, filter.actor_origin, "actorOrigin")],
    ["request_id", filter.requestId],
    ["client_request_id", filter.clientRequestId],
    ["trace_id", filter.traceId],
    ["since", filter.since],
    ["until", filter.until],
  ];
  const values = Object.fromEntries(stringPairs);
  for (const [key, value] of queryParams({ ...values, batch: filter.batch, tags: filter.tags })) params.set(key, value);

}

/**
 * HTTP client for the AIPlex control-plane API.
 */
export class AiplexClient {
  readonly #baseUrl: string;
  readonly #token: string;
  readonly #timeoutMs: number;
  readonly #fetch: typeof fetch;
  readonly #signal?: AbortSignal;

  constructor(options?: AiplexClientOptions) {
    const rawUrl = options?.baseUrl ?? (typeof process !== "undefined" ? process.env["AIPLEX_URL"] : undefined) ?? "";
    const trimmedUrl = typeof rawUrl === "string" ? rawUrl.trim().replace(/\/+$/, "") : "";
    if (!trimmedUrl) {
      throw new TypeError(
        "AIPlex baseUrl is required (pass options.baseUrl or set AIPLEX_URL)",
      );
    }

    const rawToken = options?.token ?? (typeof process !== "undefined" ? process.env["AIPLEX_TOKEN"] : undefined) ?? "";
    const token = typeof rawToken === "string" ? rawToken.trim() : "";
    if (!token) {
      throw new TypeError(
        "AIPlex token is required (pass options.token or set AIPLEX_TOKEN)",
      );
    }

    const timeoutMs = options?.timeoutMs ?? DEFAULT_TIMEOUT_MS;
    if (
      typeof timeoutMs !== "number" ||
      !Number.isFinite(timeoutMs) ||
      timeoutMs < 0
    ) {
      throw new TypeError("timeoutMs must be a non-negative number");
    }

    const fetchImpl = options?.fetch ?? globalThis.fetch;
    if (typeof fetchImpl !== "function") {
      throw new TypeError("fetch implementation must be a function");
    }

    this.#baseUrl = trimmedUrl;
    this.#token = token;
    this.#timeoutMs = timeoutMs;
    this.#fetch = fetchImpl;
    this.#signal = options?.signal;
  }

  /**
   * Returns a safe string representation with the bearer token redacted.
   */
  public toString(): string {
    return `AiplexClient(baseUrl=${this.#baseUrl}, token=<redacted>)`;
  }

  /**
   * Returns a JSON-serializable summary with the bearer token redacted.
   */
  public toJSON(): { baseUrl: string; token: string } {
    return {
      baseUrl: this.#baseUrl,
      token: "[redacted]",
    };
  }

  /**
   * Custom Node.js inspect hook that redacts the bearer token.
   */
  public [Symbol.for("nodejs.util.inspect.custom")](): string {
    return this.toString();
  }

  /** An independent cancellation view; credentials and timeout policy remain the same. */
  public withSignal(signal: AbortSignal): AiplexClient {
    return new AiplexClient({ baseUrl: this.#baseUrl, token: this.#token, timeoutMs: this.#timeoutMs, fetch: this.#fetch, signal });
  }

  async #request<T = unknown>(method: string, path: string, options?: {
    query?: URLSearchParams;
    body?: unknown;
    headers?: Record<string, string>;
    expectNoContent?: boolean;
    timeoutMs?: number;
    signal?: AbortSignal;
    accept?: string;
    decode?: (response: Response) => Promise<T>;
  }): Promise<T> {
    const query = options?.query?.toString();
    const url = `${this.#baseUrl}${path}${query ? `?${query}` : ""}`;
    let signal = options?.signal ?? this.#signal;
    if (this.#signal && options?.signal) {
      const c = new AbortController();
      if (this.#signal.aborted) c.abort(this.#signal.reason);
      else if (options.signal.aborted) c.abort(options.signal.reason);
      else {
        this.#signal.addEventListener("abort", () => c.abort(this.#signal!.reason), { once: true });
        options.signal.addEventListener("abort", () => c.abort(options.signal!.reason), { once: true });
      }
      signal = c.signal;
    }
    const decode = options?.expectNoContent ? (async () => undefined as T) : options?.decode;
    try {
      return await httpRequest<T>(url, {
        method,
        token: this.#token,
        timeoutMs: options?.timeoutMs ?? this.#timeoutMs,
        fetch: this.#fetch,
        signal,
        json: options?.body,
        headers: { Accept: options?.accept ?? "application/json", "User-Agent": USER_AGENT, ...options?.headers },
      }, decode);
    } catch (error) {
      if (error instanceof HTTPError) {
        const details = error.details !== null && typeof error.details === "object" && !Array.isArray(error.details) ? error.details as Record<string, unknown> : null;
        throw new AiplexError({
          statusCode: error.status,
          code: error.code,
          message: error.message,
          details,
          requestId: error.requestId,
          upstreamRequestId: error.upstreamRequestId,
          traceId: error.traceId,
          attemptId: error.attemptId,
          etag: error.etag,
          retryAfterMs: error.retryAfterMs,
        });
      }
      // A caller cancellation preserves AbortError/TimeoutError identity.
      throw error;
    }
  }

  /** Caller-facing discovery for admitted callers and operators. */
  public async listVisibleAccessPoints(): Promise<AccessPointCallerView[]> {
    return parseList(await this.#request("GET", "/api/v1/access-points/"), "accessPoints", parseAccessPointCallerView);
  }

  /** A bounded caller-view page; visibility scan refusals remain errors. */
  public async listVisibleAccessPointsPage(limit = 100, cursor?: string): Promise<ResourcePage<AccessPointCallerView>> {
    validateLimit(limit);
    return parseResourcePage(await this.#request("GET", "/api/v1/access-points/", { query: queryParams({ limit, cursor }) }), parseAccessPointCallerView);
  }

  /** One operator page; a nonempty cursor continues even if records is empty. */
  public async listAccessPointsPage(limit = 100, cursor?: string): Promise<ResourcePage<AccessPointRecord>> {
    validateLimit(limit);
    const data = await this.#request("GET", "/api/v1/access-points/", { query: queryParams({ limit, cursor }) });
    if (data !== null && typeof data === "object" && !Array.isArray(data)) refuseCallerViews((data as Record<string, unknown>)["records"]);
    return parseResourcePage(data, parseAccessPointRecord);
  }

  /** Explicit pagination leaves the legacy listBudgets array API unchanged. */
  public async listBudgetsPage(limit = 100, cursor?: string): Promise<ResourcePage<BudgetRecord>> {
    validateLimit(limit);
    return parseResourcePage(await this.#request("GET", "/api/v1/budgets/", { query: queryParams({ limit, cursor }) }), parseBudgetRecord);
  }

  /** Preview stateless eligibility for the current administrator without dispatch. */
  public async simulateAccessPoint(id: string, request: SimulationRequest): Promise<Simulation> {
    if (typeof request?.model !== "string" || !request.model.trim()) throw new TypeError("model is required");
    const { model, candidate } = request;
    if (candidate !== undefined) assertCanonicalAccessPolicy(candidate, "SimulationRequest.candidate");
    const raw = await this.#request("POST", `/api/v1/access-points/${encodeResourceId(id)}/simulate`, {
      body: { model, candidate },
    });
    return parseSimulation(raw, id, model);
  }

  public async explainRequest(id: string): Promise<RequestExplanation> {
    return await this.#request("GET", `/api/v1/usage/requests/${encodeResourceId(id)}/explanation`) as RequestExplanation;
  }

  public async inspectionCoverage(): Promise<InspectionCoverage> {
    return await this.#request("GET", "/api/v1/inspection/coverage") as InspectionCoverage;
  }

  public async previewInspection(target: InspectionTarget): Promise<InspectionPreview> {
    return await this.#request("GET", "/api/v1/inspection/preview", {query: queryParams({...target})}) as InspectionPreview;
  }

  /** Deployment availability metadata; it does not authorize any operation. */
  public async listCapabilities(): Promise<CapabilityList> {
    return parseCapabilityList(await this.#request("GET", "/api/v1/modules/capabilities"));
  }

  /**
   * Returns the caller's authenticated identity, roles, and scopes.
   */
  public async whoami(): Promise<Whoami> {
    const data = await this.#request("GET", "/api/v1/iam/whoami");
    return parseWhoami(data);
  }

  /**
   * Lists all access points in the tenant.
   */
  public async listAccessPoints(): Promise<AccessPointRecord[]> {
    const data = await this.#request("GET", "/api/v1/access-points/");
    refuseCallerViews(data);
    return parseList(data, "listAccessPoints", parseAccessPointRecord);
  }

  /**
   * Gets a single access point by ID.
   */
  /**
   * Counters of a budget in its current window. Members see spent, reserved
   * and remaining; operators see more. A non-member gets a not-found error.
   */
  public async getBudgetStatus(
    id: string,
    options?: {
      scopeKey?: string;
      model?: string;
      /**
       * Add the principals with the most usage in the window (administrators).
       * The API sums them from the usage ledger, which takes longer the more
       * calls the window holds.
       */
      includeTopSpenders?: boolean;
      includeZeroUsageSeats?: boolean;
      rosterId?: string;
    },
  ): Promise<BudgetStatus> {
    validateId(id, "id");
    const model = options?.model?.trim();
    if (model) {
      if (model.length > 256) {
        throw new TypeError("model must be at most 256 characters");
      }
      for (let i = 0; i < model.length; i++) {
        const c = model.charCodeAt(i);
        if (c < 0x20 || c === 0x7f) {
          throw new TypeError("model must not contain control characters");
        }
      }
    }
    const rosterId = options?.rosterId?.trim();
    if (rosterId !== undefined && rosterId !== "") {
      if (!options?.includeZeroUsageSeats) {
        throw new TypeError("rosterId applies only when includeZeroUsageSeats is true");
      }
      validateId(rosterId, "rosterId");
    }
    const data = await this.#request("GET", `/api/v1/budgets/${encodeResourceId(id)}/status`, {
      query: queryParams({
        scope_key: options?.scopeKey,
        model: model || undefined,
        include_top_spenders: options?.includeTopSpenders ? "true" : undefined,
        include_zero_usage_seats: options?.includeZeroUsageSeats ? "true" : undefined,
        roster_id: options?.includeZeroUsageSeats && rosterId ? rosterId : undefined,
      }),
    });
    return parseBudgetStatus(data);
  }

  public async getAccessPoint(id: string): Promise<AccessPointRecord> {
    validateId(id, "id");
    const data = await this.#request(
      "GET",
      `/api/v1/access-points/${encodeResourceId(id)}`,
    );
    refuseCallerViews([data]);
    return parseAccessPointRecord(data);
  }

  /**
   * Reads a single admitted caller-view access point summary (`GET /api/v1/access-points/{id}`).
   */
  public async getVisibleAccessPoint(id: string): Promise<AccessPointCallerView> {
    validateId(id, "id");
    const data = await this.#request(
      "GET",
      `/api/v1/access-points/${encodeResourceId(id)}`,
    );
    return parseAccessPointCallerView(data);
  }

  /**
   * Creates (when `revision` is 0 or omitted) or replaces an access point.
   */
  public async putAccessPoint(
    spec: AccessPointSpec,
    revision: Revision = 0,
  ): Promise<AccessPointRecord> {
    if (!spec || typeof spec !== "object") {
      throw new TypeError("spec must be an AccessPointSpec object");
    }
    validateId(spec.id, "spec.id");
    validatePutRevision(revision);
    const body = toWireAccessPointSpec(spec);
    const data = await this.#request(
      "PUT",
      `/api/v1/access-points/${encodeResourceId(spec.id)}`,
      {
        body,
        headers: { "If-Match": revisionHeader(revision) },
      },
    );
    return parseAccessPointRecord(data);
  }

  /**
   * Deletes an access point at the specified positive revision.
   */
  public async deleteAccessPoint(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request(
      "DELETE",
      `/api/v1/access-points/${encodeResourceId(id)}`,
      {
        headers: { "If-Match": revisionHeader(revision, true) },
        expectNoContent: true,
      },
    );
  }

  /**
   * Renders client connection configuration for an access point.
   */
  public async connectAccessPoint(
    id: string,
    clientOrOptions?: string | { client?: string; group?: string; groupSource?: string },
    options?: { group?: string; groupSource?: string },
  ): Promise<ConnectConfig> {
    validateId(id, "id");
    const opts = typeof clientOrOptions === "string"
      ? { client: clientOrOptions, ...options }
      : clientOrOptions;
    const query = queryParams({
      client: opts?.client || undefined,
      group: opts?.group || undefined,
      group_source: opts?.groupSource || undefined,
    });
    const data = await this.#request(
      "GET",
      `/api/v1/overview/access-points/${encodeResourceId(id)}/connect`,
      { query },
    );
    return parseConnectConfig(data);
  }

  /**
   * Lists a single page of access point overview summaries.
   */
  public async listOverviewAccessPoints(options?: {
    limit?: number;
    cursor?: string;
  }): Promise<OverviewAccessPointPage> {
    validateLimit(options?.limit);
    const query = new URLSearchParams();
    if (options?.limit !== undefined) {
      query.set("limit", String(options.limit));
    }
    if (options?.cursor !== undefined && options.cursor !== "") {
      query.set("cursor", options.cursor);
    }
    const data = await this.#request("GET", "/api/v1/overview/access-points", {
      query,
    });
    return parseOverviewAccessPointPage(data);
  }

  /**
   * Lazily iterates through all access point overview summaries across pages.
   */
  public async *iterOverviewAccessPoints(options?: {
    limit?: number;
  }): AsyncGenerator<OverviewAccessPointSummary, void, undefined> {
    validateLimit(options?.limit);
    let cursor: string | undefined;
    const seenCursors = new Set<string>();
    while (true) {
      const page = await this.listOverviewAccessPoints({
        limit: options?.limit,
        cursor,
      });
      for (const item of page.accessPoints) {
        yield item;
      }
      if (page.nextCursor === null || page.nextCursor === "") {
        break;
      }
      if (seenCursors.has(page.nextCursor)) {
        throw new AiplexError({
          statusCode: null,
          code: "pagination_stalled",
          message: "server returned a previously visited next_cursor",
        });
      }
      seenCursors.add(page.nextCursor);
      cursor = page.nextCursor;
    }
  }

  /**
   * Gets the detailed overview for a single access point.
   */
  public async getOverviewAccessPoint(
    id: string,
    options?: { since?: string },
  ): Promise<OverviewAccessPointDetail> {
    validateId(id, "id");
    const query = new URLSearchParams();
    if (options?.since !== undefined && options.since !== "") {
      query.set("since", options.since);
    }
    const data = await this.#request(
      "GET",
      `/api/v1/overview/access-points/${encodeResourceId(id)}`,
      { query },
    );
    return parseOverviewAccessPointDetail(data);
  }

  /**
   * Returns tenant-wide operator validation warnings.
   */
  public async getOverviewDiagnostics(): Promise<OverviewDiagnostics> {
    const data = await this.#request("GET", "/api/v1/overview/diagnostics");
    return parseOverviewDiagnostics(data);
  }

  /**
   * Lists a single page of overview subjects of the given kind.
   */
  public async listOverviewSubjects(
    kind: SubjectKind,
    options?: { since?: string; limit?: number; cursor?: string },
  ): Promise<OverviewSubjectPage> {
    validateSubjectKind(kind);
    validateLimit(options?.limit);
    const query = new URLSearchParams();
    query.set("kind", kind);
    if (options?.since !== undefined && options.since !== "") {
      query.set("since", options.since);
    }
    if (options?.limit !== undefined) {
      query.set("limit", String(options.limit));
    }
    if (options?.cursor !== undefined && options.cursor !== "") {
      query.set("cursor", options.cursor);
    }
    const data = await this.#request("GET", "/api/v1/overview/subjects", {
      query,
    });
    return parseOverviewSubjectPage(data);
  }

  /**
   * Lazily iterates through all overview subjects of the given kind across pages.
   */
  public async *iterOverviewSubjects(
    kind: SubjectKind,
    options?: { since?: string; limit?: number },
  ): AsyncGenerator<OverviewSubject, void, undefined> {
    validateSubjectKind(kind);
    validateLimit(options?.limit);
    let cursor: string | undefined;
    const seenCursors = new Set<string>();
    while (true) {
      const page = await this.listOverviewSubjects(kind, {
        since: options?.since,
        limit: options?.limit,
        cursor,
      });
      for (const subject of page.subjects) {
        yield subject;
      }
      if (page.nextCursor === null || page.nextCursor === "") {
        break;
      }
      if (seenCursors.has(page.nextCursor)) {
        throw new AiplexError({
          statusCode: null,
          code: "pagination_stalled",
          message: "server returned a previously visited next_cursor",
        });
      }
      seenCursors.add(page.nextCursor);
      cursor = page.nextCursor;
    }
  }

  /**
   * Gets detailed overview information for a single subject.
   */
  public async getOverviewSubject(
    kind: SubjectKind,
    id: string,
    options?: { since?: string },
  ): Promise<OverviewSubjectDetail> {
    validateSubjectKind(kind);
    validateId(id, "id");
    const query = new URLSearchParams();
    let path: string;
    if (id.includes("/")) {
      path = `/api/v1/overview/subjects/${encodeURIComponent(kind)}`;
      query.set("id", id);
    } else {
      path = `/api/v1/overview/subjects/${encodeURIComponent(kind)}/${encodeResourceId(id)}`;
    }
    if (options?.since !== undefined && options.since !== "") {
      query.set("since", options.since);
    }
    const data = await this.#request("GET", path, { query });
    return parseOverviewSubjectDetail(data);
  }

  /**
   * Lists a single page of usage ledger records matching the optional filter.
   */
  public async listUsageRecords(
    filter?: UsageFilter,
    options?: { limit?: number; cursor?: string },
  ): Promise<UsageRecordPage> {
    validateLimit(options?.limit);
    const query = new URLSearchParams();
    applyUsageFilter(query, filter);
    if (options?.limit !== undefined) {
      query.set("limit", String(options.limit));
    }
    if (options?.cursor !== undefined && options.cursor !== "") {
      query.set("cursor", options.cursor);
    }
    const data = await this.#request("GET", "/api/v1/usage/records", { query });
    return parseUsageRecordPage(data);
  }

  /**
   * Lazily iterates through all usage ledger records matching the filter across pages.
   */
  public async *iterUsageRecords(
    filter?: UsageFilter,
    options?: { limit?: number },
  ): AsyncGenerator<UsageRecord, void, undefined> {
    const limit = options?.limit ?? 100;
    validateLimit(limit);
    let cursor: string | undefined;
    const seenCursors = new Set<string>();
    while (true) {
      const page = await this.listUsageRecords(filter, { limit, cursor });
      for (const record of page.records) {
        yield record;
      }
      if (page.nextCursor === null || page.nextCursor === "") {
        break;
      }
      if (seenCursors.has(page.nextCursor)) {
        throw new AiplexError({
          statusCode: null,
          code: "pagination_stalled",
          message: "server returned a previously visited next_cursor",
        });
      }
      seenCursors.add(page.nextCursor);
      cursor = page.nextCursor;
    }
  }

  /**
   * Gets a single usage ledger record by ID.
   */
  public async getUsageRecord(id: string): Promise<UsageRecord> {
    validateId(id, "id");
    const data = await this.#request(
      "GET",
      `/api/v1/usage/records/${encodeResourceId(id)}`,
    );
    return parseUsageRecord(data);
  }

  /**
   * Queries aggregated usage summary statistics.
   */
  public async usageSummary(
    filter?: UsageFilter,
    options?: {
      groupBy?: readonly string[];
      bucket?: "hour" | "day";
      /** Add managed and reported records together instead of keeping them apart. */
      mergeSources?: boolean;
      /** Add latest-feedback totals to every group. */
      feedback?: boolean;
      /** Left-join an imported licensed roster to emit zero-usage member groups. */
      includeZeroUsageSeats?: boolean;
      /** Override which imported licensed roster ID to join. */
      rosterId?: string;
    },
  ): Promise<UsageSummary> {
    const query = new URLSearchParams();
    applyUsageFilter(query, filter);

    if (options?.groupBy !== undefined) {
      const cleaned: string[] = [];
      const seen = new Set<string>();
      for (const rawEntry of options.groupBy) {
        if (typeof rawEntry !== "string") {
          throw new TypeError("groupBy entries must be strings");
        }
        const entry = rawEntry.trim();
        if (entry === "") {
          continue;
        }
        if (!VALID_GROUP_BY.has(entry) && !TAG_GROUP.test(entry)) {
          throw new TypeError(`invalid groupBy field: ${entry}`);
        }
        if (seen.has(entry)) {
          throw new TypeError(`duplicate groupBy field: ${entry}`);
        }
        seen.add(entry);
        cleaned.push(entry);
      }
      if (cleaned.length > 0) {
        query.set("group_by", cleaned.join(","));
      }
    }

    if (options?.bucket !== undefined) {
      if (!VALID_BUCKETS.has(options.bucket)) {
        throw new TypeError("bucket must be 'hour' or 'day'");
      }
      query.set("bucket", options.bucket);
    }
    if (options?.mergeSources) {
      query.set("merge_sources", "true");
    }
    if (options?.feedback) {
      query.set("feedback", "true");
    }
    const rosterId = options?.rosterId?.trim();
    if (rosterId !== undefined && rosterId !== "") {
      if (!options?.includeZeroUsageSeats) {
        throw new TypeError("rosterId applies only when includeZeroUsageSeats is true");
      }
      validateId(rosterId, "rosterId");
    }
    if (options?.includeZeroUsageSeats) {
      query.set("include_zero_usage_seats", "true");
      if (rosterId) {
        query.set("roster_id", rosterId);
      }
    }

    const data = await this.#request("GET", "/api/v1/usage/summary", { query });
    return parseUsageSummary(data);
  }

  /**
   * Adds feedback (score from -1 to 1) to a record the caller may see. It is
   * append-only; the newest entry is the record's current feedback.
   */
  public async addUsageFeedback(
    recordId: string,
    input: { score: number; label?: string; comment?: string },
  ): Promise<Feedback> {
    validateId(recordId, "recordId");
    if (
      typeof input.score !== "number" ||
      !Number.isFinite(input.score) ||
      input.score < -1 ||
      input.score > 1
    ) {
      throw new TypeError("score must be a number between -1 and 1");
    }
    const body: Record<string, unknown> = { score: input.score };
    if (input.label) body["label"] = input.label;
    if (input.comment) body["comment"] = input.comment;
    const data = await this.#request(
      "POST",
      `/api/v1/usage/records/${encodeResourceId(recordId)}/feedback`,
      { body },
    );
    return parseFeedback(data);
  }

  /**
   * Lists all model price records in the tenant.
   */
  public async listPrices(): Promise<ModelPriceRecord[]> {
    const data = await this.#request("GET", "/api/v1/usage/prices/");
    return parseList(data, "listPrices", parseModelPriceRecord);
  }

  /**
   * Gets a single model price record by ID.
   */
  public async getPrice(id: string): Promise<ModelPriceRecord> {
    validateId(id, "id");
    const data = await this.#request(
      "GET",
      `/api/v1/usage/prices/${encodeResourceId(id)}`,
    );
    return parseModelPriceRecord(data);
  }

  /**
   * Creates (when `revision` is 0 or omitted) or replaces a model price record.
   */
  public async putPrice(
    price: ModelPrice,
    revision: Revision = 0,
  ): Promise<ModelPriceRecord> {
    if (!price || typeof price !== "object") {
      throw new TypeError("price must be a ModelPrice object");
    }
    validateId(price.id, "price.id");
    validatePutRevision(revision);
    const body = toWireModelPrice(price);
    const data = await this.#request(
      "PUT",
      `/api/v1/usage/prices/${encodeResourceId(price.id)}`,
      {
        body,
        headers: { "If-Match": revisionHeader(revision) },
      },
    );
    return parseModelPriceRecord(data);
  }

  /**
   * Deletes a model price record at the specified positive revision.
   */
  public async deletePrice(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request(
      "DELETE",
      `/api/v1/usage/prices/${encodeResourceId(id)}`,
      {
        headers: { "If-Match": revisionHeader(revision, true) },
        expectNoContent: true,
      },
    );
  }

  /**
   * Lists all LLM model surfaces in the tenant.
   */
  public async listModelSurfaces(): Promise<ModelSurface[]> {
    const data = await this.#request("GET", "/api/v1/llm/surfaces");
    return parseList(data, "listModelSurfaces", parseModelSurface);
  }

  /**
   * Gets a single LLM model surface by ID.
   */
  public async getModelSurface(id: string): Promise<ModelSurface> {
    validateId(id, "id");
    const data = await this.#request(
      "GET",
      `/api/v1/llm/surfaces/${encodeResourceId(id)}`,
    );
    return parseModelSurface(data);
  }

  /**
   * Lists all MCP tool connections in the tenant.
   */
  public async listToolConnections(): Promise<ToolConnection[]> {
    const data = await this.#request("GET", "/api/v1/mcp/connections");
    return parseList(data, "listToolConnections", parseToolConnection);
  }

  /**
   * Gets a single MCP tool connection by ID.
   */
  public async getToolConnection(id: string): Promise<ToolConnection> {
    validateId(id, "id");
    const data = await this.#request(
      "GET",
      `/api/v1/mcp/connections/${encodeResourceId(id)}`,
    );
    return parseToolConnection(data);
  }

  /**
   * Lists every budget of the tenant with its revision (operators only).
   */
  public async listBudgets(): Promise<BudgetRecord[]> {
    const data = await this.#request("GET", "/api/v1/budgets");
    return parseList(data, "listBudgets", parseBudgetRecord);
  }

  /**
   * Gets one budget definition with its current revision (operators or a named budget adjuster).
   * Members read counters with {@link AiplexClient.getBudgetStatus}.
   */
  public async getBudget(id: string): Promise<BudgetRecord> {
    validateId(id, "id");
    const data = await this.#request("GET", `/api/v1/budgets/${encodeResourceId(id)}`);
    return parseBudgetRecord(data);
  }

  /**
   * Creates (`revision` 0) or replaces (`revision` equal to the stored one) the
   * budget named by `spec.id` (administrators only). A stale revision fails
   * with a 409 `REVISION_CONFLICT` error.
   */
  public async putBudget(spec: BudgetSpec, revision: Revision = 0): Promise<BudgetRecord> {
    if (!spec || typeof spec !== "object") {
      throw new TypeError("spec must be a BudgetSpec object");
    }
    validateId(spec.id, "spec.id");
    assertCanonicalSpecification('Budget', spec);
    validatePutRevision(revision);
    const data = await this.#request("PUT", `/api/v1/budgets/${encodeResourceId(spec.id)}`, {
      body: spec,
      headers: { "If-Match": revisionHeader(revision) },
    });
    return parseBudgetRecord(data);
  }

  /**
   * Deletes a budget at the specified positive revision (administrators only).
   * Counters stay in the quota store until their windows end.
   */
  public async deleteBudget(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/budgets/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  /**
   * Answers which budgets a hypothetical request would draw from and why
   * (administrators only). Changes nothing; a `draft` is validated, never stored.
   */
  public async previewBudget(input: BudgetPreviewInput): Promise<BudgetPreview> {
    if (!input || typeof input !== "object" || !input.subject || typeof input.subject !== "object") {
      throw new TypeError("input.subject is required");
    }
    const data = await this.#request("POST", "/api/v1/budgets/preview", {
      body: toWireBudgetPreview(input),
    });
    return parseBudgetPreview(data);
  }

  /**
   * Creates (`revision` 0) or replaces a model surface. The server validates
   * the spec. Credentials are references (`auth.secret_ref`), never values.
   */
  public async putModelSurface(
    id: string,
    spec: ModelSurfaceSpec,
    revision: Revision = 0,
  ): Promise<ModelSurface> {
    validateId(id, "id");
    if (!spec || typeof spec !== "object") {
      throw new TypeError("spec must be a ModelSurfaceSpec object");
    }
    validatePutRevision(revision);
    const data = await this.#request("PUT", `/api/v1/llm/surfaces/${encodeResourceId(id)}`, {
      body: spec,
      headers: { "If-Match": revisionHeader(revision) },
    });
    return parseModelSurface(data);
  }

  /**
   * Deletes a model surface at the specified positive revision.
   */
  public async deleteModelSurface(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/llm/surfaces/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  /**
   * Reads a surface's last provider limit observation on the replica that
   * answered, plus its capacity policy state (administrators only). Advisory.
   */
  public async getModelSurfaceCapacity(id: string): Promise<SurfaceCapacity> {
    validateId(id, "id");
    const data = await this.#request(
      "GET",
      `/api/v1/llm/surfaces/${encodeResourceId(id)}/capacity`,
    );
    return parseSurfaceCapacity(data);
  }

  /**
   * Creates (`revision` 0) or replaces a tool connection. `spec.id` must equal
   * `id`. Credentials are references (`auth.secret_ref` and similar), never values.
   */
  public async putToolConnection(
    id: string,
    spec: ToolConnectionSpec,
    revision: Revision = 0,
  ): Promise<ToolConnection> {
    validateId(id, "id");
    if (!spec || typeof spec !== "object") {
      throw new TypeError("spec must be a ToolConnectionSpec object");
    }
    if (spec.id !== id) {
      throw new TypeError("spec.id must equal id");
    }
    validatePutRevision(revision);
    const data = await this.#request("PUT", `/api/v1/mcp/connections/${encodeResourceId(id)}`, {
      body: spec,
      headers: { "If-Match": revisionHeader(revision) },
    });
    return parseToolConnection(data);
  }

  /**
   * Deletes a tool connection at the specified positive revision.
   */
  public async deleteToolConnection(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/mcp/connections/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  /**
   * Lists the tenant's request-hook policies with their revisions.
   */
  public async listHookPolicies(): Promise<HookPolicyRecord[]> {
    const data = await this.#request("GET", "/api/v1/hooks/policies/");
    return parseList(data, "listHookPolicies", parseHookPolicyRecord);
  }

  /**
   * Gets one hook policy with its current revision.
   */
  public async getHookPolicy(id: string): Promise<HookPolicyRecord> {
    validateId(id, "id");
    const data = await this.#request("GET", `/api/v1/hooks/policies/${encodeResourceId(id)}`);
    return parseHookPolicyRecord(data);
  }

  /**
   * Creates (`revision` 0) or replaces the hook policy named by `policy.id`.
   * The server validates it, including sidecar endpoints.
   */
  public async putHookPolicy(policy: HookPolicySpec, revision: Revision = 0): Promise<HookPolicyRecord> {
    if (!policy || typeof policy !== "object") {
      throw new TypeError("policy must be a HookPolicySpec object");
    }
    validateId(policy.id, "policy.id");
    validatePutRevision(revision);
    const data = await this.#request(
      "PUT",
      `/api/v1/hooks/policies/${encodeResourceId(policy.id)}`,
      { body: policy, headers: { "If-Match": revisionHeader(revision) } },
    );
    return parseHookPolicyRecord(data);
  }

  /**
   * Deletes a hook policy at the specified positive revision.
   */
  public async deleteHookPolicy(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/hooks/policies/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  /**
   * Runs a saved policy's hooks over sample texts. Nothing is stored or logged.
   */
  public async testHookPolicy(
    id: string,
    sample: HookPolicyTestInput,
  ): Promise<HookPolicyTestResult> {
    validateId(id, "id");
    const body = toWireHookPolicyTest(sample);
    const data = await this.#request(
      "POST",
      `/api/v1/hooks/policies/${encodeResourceId(id)}/test`,
      { body },
    );
    return parseHookPolicyTestResult(data);
  }

  /**
   * Reads the deployment's usage settings (trace link template, whether
   * feedback and feedback comments are enabled, allowed tag keys).
   */
  public async getUsageConfig(): Promise<UsageConfig> {
    const data = await this.#request("GET", "/api/v1/usage/config");
    return parseUsageConfig(data);
  }

  /**
   * Lists a usage record's feedback history, newest first.
   */
  public async listUsageFeedback(recordId: string): Promise<Feedback[]> {
    validateId(recordId, "recordId");
    const data = await this.#request(
      "GET",
      `/api/v1/usage/records/${encodeResourceId(recordId)}/feedback`,
    );
    if (data === null || typeof data !== "object" || Array.isArray(data)) {
      throw new AiplexError({
        statusCode: null,
        code: "decode_error",
        message: "listUsageFeedback: expected JSON object",
      });
    }
    // The handler always writes the key (null when there is no history).
    // A missing key is a malformed answer, not "no feedback".
    const list = (data as Record<string, unknown>)["feedback"];
    if (list === undefined) {
      throw new AiplexError({
        statusCode: null,
        code: "decode_error",
        message: "listUsageFeedback: missing feedback list",
      });
    }
    if (list === null) {
      return [];
    }
    return parseList(list, "listUsageFeedback", parseFeedback);
  }

  /**
   * Lists tenant access policies with optional limit and cursor parameters (operators only).
   */
  public async listPolicies(options?: { limit?: number; cursor?: string }): Promise<AccessPolicyRecord[]> {
    if (options?.limit !== undefined) {
      validateLimit(options.limit);
    }
    const query =
      options?.limit !== undefined || (options?.cursor !== undefined && options.cursor !== "")
        ? queryParams({ limit: options.limit, cursor: options.cursor || undefined })
        : undefined;
    const data = await this.#request("GET", "/api/v1/policies/", query ? { query } : undefined);
    if (Array.isArray(data)) {
      return parseList(data, "listPolicies", parseAccessPolicyRecord);
    }
    if (data !== null && typeof data === "object" && Object.hasOwn(data, "records")) {
      return parseAccessPolicyRecordPage(data).records;
    }
    throw new AiplexError({
      statusCode: null,
      code: "decode_error",
      message: "listPolicies: expected JSON array or page envelope",
    });
  }

  /**
   * Lists a bounded page of tenant access policies (operators only).
   */
  public async listPoliciesPage(
    limitOrOptions: number | { limit?: number; cursor?: string } = 100,
    cursor?: string,
  ): Promise<PolicyPage> {
    const limit = typeof limitOrOptions === "number" ? limitOrOptions : (limitOrOptions?.limit ?? 100);
    const cur = typeof limitOrOptions === "number" ? cursor : limitOrOptions?.cursor;
    validateLimit(limit);
    const data = await this.#request("GET", "/api/v1/policies/", {
      query: queryParams({ limit, cursor: cur }),
    });
    return parseAccessPolicyRecordPage(data);
  }

  /**
   * Iterates over all pages of tenant access policies, failing closed if a server cursor stalls.
   */
  public async *iterPolicies(options?: { limit?: number; cursor?: string }): AsyncGenerator<AccessPolicyRecord> {
    let cursor = options?.cursor;
    const limit = options?.limit ?? 100;
    validateLimit(limit);
    while (true) {
      const page = await this.listPoliciesPage(limit, cursor);
      for (const record of page.records) {
        yield record;
      }
      const next = page.nextCursor;
      if (!next) break;
      if (next === cursor) {
        throw new AiplexError({
          statusCode: null,
          code: "decode_error",
          message: "iterPolicies: pagination cursor did not advance",
        });
      }
      cursor = next;
    }
  }

  /**
   * Gets one access policy with its current revision (operators only).
   */
  public async getPolicy(id: string): Promise<AccessPolicyRecord> {
    validateId(id, "id");
    const data = await this.#request("GET", `/api/v1/policies/${encodeResourceId(id)}`);
    return parseAccessPolicyRecord(data);
  }

  /**
   * Creates (`revision` 0) or replaces (`revision` equal to the stored one) the
   * access policy named by `spec.id` (operators only).
   */
  public async putPolicy(spec: AccessPolicy, revision: Revision = 0): Promise<AccessPolicyRecord> {
    if (!spec || typeof spec !== "object" || Array.isArray(spec)) {
      throw new TypeError("spec must be an AccessPolicy object");
    }
    validateId(spec.id, "spec.id");
    assertCanonicalAccessPolicy(spec, "AccessPolicy");
    validatePutRevision(revision);
    const data = await this.#request("PUT", `/api/v1/policies/${encodeResourceId(spec.id)}`, {
      body: spec,
      headers: { "If-Match": revisionHeader(revision) },
    });
    return parseAccessPolicyRecord(data);
  }

  /**
   * Deletes an access policy at the specified positive revision (operators only).
   */
  public async deletePolicy(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/policies/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  /**
   * Dry-runs the tenant access policy stack (optionally overlaying an unsaved
   * candidate policy) without writing ledger records.
   */
  public async explainPolicy(req: AccessPolicyExplainRequest): Promise<AccessPolicyStackDecision> {
    if (!req || typeof req !== "object" || Array.isArray(req) || !req.input || typeof req.input !== "object" || Array.isArray(req.input)) {
      throw new TypeError("req.input is required");
    }
    if (typeof req.input.plane !== "string" || req.input.plane.trim() === "") {
      throw new TypeError("req.input.plane must be a non-empty string");
    }
    if (!req.input.caller || typeof req.input.caller !== "object" || Array.isArray(req.input.caller)) {
      throw new TypeError("req.input.caller is required");
    }
    if (req.candidate !== undefined && req.candidate !== null) {
      assertCanonicalAccessPolicy(req.candidate, "AccessPolicyExplainRequest.candidate");
    }
    const data = await this.#request("POST", "/api/v1/policies/explain", { body: req });
    return parseAccessPolicyStackDecision(data);
  }

  /**
   * Computes effective allowed and denied models for a single group against a saved access point.
   */
  public async projectPolicies(req: AccessPolicyProjectRequest): Promise<AccessPolicyGroupProjection> {
    if (!req || typeof req !== "object" || Array.isArray(req)) {
      throw new TypeError("req must be an AccessPolicyProjectRequest object");
    }
    validateId(req.access_point_id, "req.access_point_id");
    if (!req.group || typeof req.group !== "object" || Array.isArray(req.group)) {
      throw new TypeError("req.group is required");
    }
    validateId(req.group.id, "req.group.id");
    const data = await this.#request("POST", "/api/v1/policies/project", { body: req });
    return parseAccessPolicyGroupProjection(data);
  }

  /**
   * Dry-runs a saved or inline access policy against synthetic request facts.
   */
  public async testPolicy(id: string, req: AccessPolicyTestRequest): Promise<AccessPolicyDecision> {
    validateId(id, "id");
    if (!req || typeof req !== "object" || Array.isArray(req) || !req.input || typeof req.input !== "object" || Array.isArray(req.input)) {
      throw new TypeError("req.input is required");
    }
    if (typeof req.input.plane !== "string" || req.input.plane.trim() === "") {
      throw new TypeError("req.input.plane must be a non-empty string");
    }
    if (!req.input.caller || typeof req.input.caller !== "object" || Array.isArray(req.input.caller)) {
      throw new TypeError("req.input.caller is required");
    }
    if (req.policy !== undefined && req.policy !== null) {
      assertCanonicalAccessPolicy(req.policy, "AccessPolicyTestRequest.policy");
    }
    const data = await this.#request("POST", `/api/v1/policies/${encodeResourceId(id)}/test`, { body: req });
    return parseAccessPolicyDecision(data);
  }

  // ---------------------------------------------------------------- fleet

  public async listFleetRings(limit?: number, cursor?: string): Promise<FleetRingRecord[]> {
    return (await this.listFleetRingsPage(limit, cursor)).records;
  }

  public async listFleetRingsPage(limit?: number, cursor?: string): Promise<FleetRingPage> {
    validateLimit(limit);
    const data = await this.#request("GET", "/api/v1/fleet/rings", {
      query: queryParams({ limit, cursor }),
    });
    return parseFleetRecordArrayOrPage(data, "FleetRingPage", parseFleetRingRecord);
  }

  public async getFleetRing(id: string): Promise<FleetRingRecord> {
    validateId(id, "id");
    return parseFleetRingRecord(
      await this.#request("GET", `/api/v1/fleet/rings/${encodeResourceId(id)}`),
    );
  }

  public async putFleetRing(spec: FleetRingSpec, revision: Revision = 0): Promise<FleetRingRecord> {
    if (!spec || typeof spec !== "object") throw new TypeError("spec must be a FleetRing object");
    validateId(spec.id, "spec.id");
    validatePutRevision(revision);
    return parseFleetRingRecord(
      await this.#request("PUT", `/api/v1/fleet/rings/${encodeResourceId(spec.id)}`, {
        body: spec,
        headers: { "If-Match": revisionHeader(revision) },
      }),
    );
  }

  public async deleteFleetRing(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/fleet/rings/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  public async listFleetRollouts(limit?: number, cursor?: string): Promise<FleetRolloutRecord[]> {
    return (await this.listFleetRolloutsPage(limit, cursor)).records;
  }

  public async listFleetRolloutsPage(limit?: number, cursor?: string): Promise<FleetRolloutPage> {
    validateLimit(limit);
    const data = await this.#request("GET", "/api/v1/fleet/rollouts", {
      query: queryParams({ limit, cursor }),
    });
    return parseFleetRecordArrayOrPage(data, "FleetRolloutPage", parseFleetRolloutRecord);
  }

  public async getFleetRollout(id: string): Promise<FleetRolloutRecord> {
    validateId(id, "id");
    return parseFleetRolloutRecord(
      await this.#request("GET", `/api/v1/fleet/rollouts/${encodeResourceId(id)}`),
    );
  }

  public async putFleetRollout(spec: FleetRolloutSpec, revision: Revision = 0): Promise<FleetRolloutRecord> {
    if (!spec || typeof spec !== "object") throw new TypeError("spec must be a FleetRollout object");
    validateId(spec.id, "spec.id");
    validatePutRevision(revision);
    return parseFleetRolloutRecord(
      await this.#request("PUT", `/api/v1/fleet/rollouts/${encodeResourceId(spec.id)}`, {
        body: spec,
        headers: { "If-Match": revisionHeader(revision) },
      }),
    );
  }

  public async deleteFleetRollout(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/fleet/rollouts/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  public async getFleetRolloutStatus(id: string): Promise<FleetRolloutReport> {
    validateId(id, "id");
    return parseFleetRolloutReport(
      await this.#request("GET", `/api/v1/fleet/rollouts/${encodeResourceId(id)}/status`),
    );
  }

  public async fleetRolloutStatus(id: string): Promise<FleetRolloutReport> {
    return this.getFleetRolloutStatus(id);
  }

  public async decideFleetRollout(
    id: string,
    decision: FleetDecisionRequest,
    revision: Revision,
  ): Promise<FleetDecisionResult> {
    validateId(id, "id");
    if (!decision || typeof decision !== "object") {
      throw new TypeError("decision must be a FleetDecisionRequest object");
    }
    validateDeleteRevision(revision);
    return parseFleetDecisionResult(
      await this.#request("POST", `/api/v1/fleet/rollouts/${encodeResourceId(id)}/decisions`, {
        body: decision,
        headers: { "If-Match": revisionHeader(revision, true) },
      }),
    );
  }

  public async listFleetDevices(limit?: number, cursor?: string): Promise<FleetDeviceRecord[]> {
    return (await this.listFleetDevicesPage(limit, cursor)).records;
  }

  public async listFleetDevicesPage(limit?: number, cursor?: string): Promise<FleetDevicePage> {
    validateLimit(limit);
    const data = await this.#request("GET", "/api/v1/fleet/devices", {
      query: queryParams({ limit, cursor }),
    });
    return parseFleetRecordArrayOrPage(data, "FleetDevicePage", parseFleetDeviceRecord);
  }

  public async getFleetDevice(id: string): Promise<FleetDeviceDetail> {
    validateId(id, "id");
    return parseFleetDeviceDetail(
      await this.#request("GET", `/api/v1/fleet/devices/${encodeResourceId(id)}`),
    );
  }

  public async enrollFleetDevice(req: FleetEnrollRequest): Promise<FleetDeviceRecord> {
    if (!req || typeof req !== "object") throw new TypeError("req must be a FleetEnrollRequest object");
    return parseFleetDeviceRecord(
      await this.#request("POST", "/api/v1/fleet/devices", { body: req }),
    );
  }

  public async updateFleetDevice(
    id: string,
    update: FleetDeviceUpdate,
    revision: Revision,
  ): Promise<FleetDeviceRecord> {
    validateId(id, "id");
    if (!update || typeof update !== "object") throw new TypeError("update must be a FleetDeviceUpdate object");
    validateDeleteRevision(revision);
    return parseFleetDeviceRecord(
      await this.#request("PUT", `/api/v1/fleet/devices/${encodeResourceId(id)}`, {
        body: update,
        headers: { "If-Match": revisionHeader(revision, true) },
      }),
    );
  }

  public async deleteFleetDevice(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/fleet/devices/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  public async submitFleetReceipt(receipt: FleetReceipt): Promise<FleetReceiptResult> {
    if (!receipt || typeof receipt !== "object") throw new TypeError("receipt must be a FleetReceipt object");
    return parseFleetReceiptResult(
      await this.#request("POST", "/api/v1/fleet/receipts", { body: receipt }),
    );
  }

  // ---------------------------------------------------------------- marketplace

  public async listMarketplace(options?: MarketplaceListOptions): Promise<MarketplaceCatalogPage> {
    if (options?.limit !== undefined && (!Number.isSafeInteger(options.limit) || options.limit <= 0)) {
      throw new TypeError("limit must be a positive integer");
    }
    if (options?.offset !== undefined && (!Number.isSafeInteger(options.offset) || options.offset < 0)) {
      throw new TypeError("offset must be a non-negative integer");
    }
    const data = await this.#request("GET", "/api/v1/marketplace", {
      query: queryParams({
        plane: options?.plane,
        q: options?.q,
        tag: options?.tag,
        min_trust_tier: options?.minTrustTier,
        visibility: options?.visibility,
        include_unadmitted: options?.includeUnadmitted ? true : undefined,
        limit: options?.limit,
        offset: options?.offset,
      }),
    });
    return parseMarketplaceCatalogPage(data);
  }

  public async listMarketplaceCatalog(options?: MarketplaceListOptions): Promise<MarketplaceCatalogPage> {
    return this.listMarketplace(options);
  }

  public async getMarketplaceAnalytics(
    options?: MarketplaceAnalyticsOptions,
  ): Promise<MarketplaceAnalyticsReport> {
    if (options?.limit !== undefined && (!Number.isSafeInteger(options.limit) || options.limit <= 0)) {
      throw new TypeError("limit must be a positive integer");
    }
    const data = await this.#request("GET", "/api/v1/marketplace/analytics", {
      query: queryParams({
        plane: options?.plane,
        resource_id: options?.resourceId,
        since: options?.since,
        until: options?.until,
        include_reported: options?.includeReported ? true : undefined,
        limit: options?.limit,
      }),
    });
    return parseMarketplaceAnalyticsReport(data);
  }

  // ---------------------------------------------------------------- tenants

  public async currentTenant(): Promise<CurrentTenantResponse> {
    return parseCurrentTenantResponse(await this.#request("GET", "/api/v1/tenant"));
  }

  public async listTenants(q?: string): Promise<TenantListResponse> {
    const query = q ? queryParams({ q }) : undefined;
    return parseTenantListResponse(await this.#request("GET", "/api/v1/tenants", query ? { query } : undefined));
  }

  public async getTenant(id: string): Promise<TenantView> {
    validateId(id, "id");
    return parseTenantView(await this.#request("GET", `/api/v1/tenants/${encodeResourceId(id)}`));
  }

  public putTenant(spec: TenantSpec, revision?: Revision): Promise<TenantView>;
  public putTenant(id: string, spec: TenantSpec, revision?: Revision): Promise<TenantView>;
  public async putTenant(
    idOrSpec: string | TenantSpec,
    specOrRevision?: TenantSpec | Revision,
    maybeRevision?: Revision,
  ): Promise<TenantView> {
    const id = typeof idOrSpec === "string" ? idOrSpec : idOrSpec?.id;
    const spec = typeof idOrSpec === "string" ? (specOrRevision as TenantSpec) : idOrSpec;
    const revision: Revision =
      typeof idOrSpec === "string"
        ? (maybeRevision ?? 0)
        : ((specOrRevision as Revision | undefined) ?? 0);
    validateId(id, "id");
    if (!spec || typeof spec !== "object") throw new TypeError("spec must be a TenantSpec object");
    validatePutRevision(revision);
    return parseTenantView(
      await this.#request("PUT", `/api/v1/tenants/${encodeResourceId(id)}`, {
        body: spec,
        headers: { "If-Match": revisionHeader(revision) },
      }),
    );
  }

  public async deleteTenant(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/tenants/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  public async getTenantSummary(id: string): Promise<TenantSummary> {
    validateId(id, "id");
    return parseTenantSummary(
      await this.#request("GET", `/api/v1/tenants/${encodeResourceId(id)}/summary`),
    );
  }

  // ---------------------------------------------------------------- platform, readiness & integrations

  public async getPlatformPosture(): Promise<PlatformPostureReport> {
    return parsePlatformPostureReport(await this.#request("GET", "/api/v1/platform/posture"));
  }

  public async getReadiness(options?: { verbose?: boolean }): Promise<ReadinessReport> {
    const query = options?.verbose ? queryParams({ verbose: true }) : undefined;
    return parseReadinessReport(await this.#request("GET", "/readyz", query ? { query } : undefined));
  }

  public async getMdmCatalog(): Promise<MDMCatalog> {
    return (await this.#request("GET", "/api/v1/integrations/mdm/catalog")) as MDMCatalog;
  }

  public async renderMdm(req: MDMRenderRequest): Promise<MDMBundle> {
    if (!req || typeof req !== "object") throw new TypeError("req must be an MDMRenderRequest object");
    return (await this.#request("POST", "/api/v1/integrations/mdm/render", { body: req })) as MDMBundle;
  }

  public async renderEnvoyLite(req: EnvoyLiteRequest): Promise<EnvoyLiteBundle> {
    if (!req || typeof req !== "object") throw new TypeError("req must be an EnvoyLiteRequest object");
    return (await this.#request("POST", "/api/v1/integrations/envoylite/render", { body: req })) as EnvoyLiteBundle;
  }

  // ---------------------------------------------------------------- dashboard & policy denials

  public async getDashboardStats(): Promise<DashboardStats> {
    return parseDashboardStats(await this.#request("GET", "/api/v1/dashboard/stats"));
  }

  public async listPolicyDenials(options?: { limit?: number; cursor?: string }): Promise<PolicyDenialsPage> {
    if (options?.limit !== undefined) validateLimit(options.limit);
    return parsePolicyDenialsPage(
      await this.#request("GET", "/api/v1/dashboard/denials", {
        query: queryParams({ limit: options?.limit, cursor: options?.cursor }),
      }),
    );
  }

  public async listPolicyDenialsPage(limit = 100, cursor?: string): Promise<PolicyDenialsPage> {
    return this.listPolicyDenials({ limit, cursor });
  }

  public async recordPolicyDenial(denial: PolicyDenialCreateInput): Promise<PolicyDenial> {
    if (!denial || typeof denial !== "object") throw new TypeError("denial must be a PolicyDenial object");
    return parsePolicyDenial(
      await this.#request("POST", "/api/v1/dashboard/denials", { body: denial }),
    );
  }

  // ---------------------------------------------------------------- runs

  public async listRuns(options?: RunListOptions): Promise<RunsPage> {
    if (options?.limit !== undefined) validateLimit(options.limit);
    return parseRunsPage(
      await this.#request("GET", "/api/v1/runs", {
        query: queryParams({
          tenant_id: options?.tenantId,
          agent_id: options?.agentId,
          has_unknown_effects: options?.hasUnknownEffects !== undefined ? String(options.hasUnknownEffects) : undefined,
          has_obligations: options?.hasObligations !== undefined ? String(options.hasObligations) : undefined,
          limit: options?.limit,
          cursor: options?.cursor,
        }),
      }),
    );
  }

  public async listRunsPage(options?: RunListOptions): Promise<RunsPage> {
    return this.listRuns(options);
  }

  public async getRunsHealth(): Promise<RunsHealth> {
    return parseRunsHealth(await this.#request("GET", "/api/v1/runs/_health"));
  }

  public async getRun(id: string): Promise<ExecutionRun> {
    validateId(id, "id");
    return parseExecutionRun(await this.#request("GET", `/api/v1/runs/${encodeResourceId(id)}`));
  }

  public async listRunEvents(
    id: string,
    options?: { fromSeq?: number; limit?: number },
  ): Promise<ExecutionEvent[]> {
    validateId(id, "id");
    if (options?.limit !== undefined) validateLimit(options.limit);
    return parseExecutionEventList(
      await this.#request("GET", `/api/v1/runs/${encodeResourceId(id)}/events`, {
        query: queryParams({ from_seq: options?.fromSeq, limit: options?.limit }),
      }),
    );
  }

  public async listRunEffects(id: string): Promise<ExecutionEvent[]> {
    validateId(id, "id");
    return parseExecutionEventList(
      await this.#request("GET", `/api/v1/runs/${encodeResourceId(id)}/effects`),
    );
  }

  public async listRunObligations(id: string): Promise<ExecutionEvent[]> {
    validateId(id, "id");
    return parseExecutionEventList(
      await this.#request("GET", `/api/v1/runs/${encodeResourceId(id)}/obligations`),
    );
  }

  public async listRunBudgets(id: string): Promise<ExecutionEvent[]> {
    validateId(id, "id");
    return parseExecutionEventList(
      await this.#request("GET", `/api/v1/runs/${encodeResourceId(id)}/budgets`),
    );
  }

  public async listRunOperatorAudit(id: string): Promise<OperatorAudit[]> {
    validateId(id, "id");
    return parseOperatorAuditList(
      await this.#request("GET", `/api/v1/runs/${encodeResourceId(id)}/operator-audit`),
    );
  }

  async #runAction(
    id: string,
    action: string,
    body: unknown,
    options?: RunActionOptions,
  ): Promise<void> {
    validateId(id, "id");
    const headers = options?.idempotencyKey ? { "Idempotency-Key": options.idempotencyKey } : undefined;
    await this.#request("POST", `/api/v1/runs/${encodeResourceId(id)}/${action}`, {
      ...(body !== undefined ? { body } : {}),
      ...(headers ? { headers } : {}),
      signal: options?.signal,
      expectNoContent: true,
    });
  }

  public async redriveRun(id: string, options?: RunActionOptions): Promise<void> {
    return this.#runAction(id, "redrive", undefined, options);
  }

  public async reconcileRun(id: string, options?: RunActionOptions): Promise<void> {
    return this.#runAction(id, "reconcile", undefined, options);
  }

  public async cancelRun(
    id: string,
    req?: CancelRunRequest & RunActionOptions,
    options?: RunActionOptions,
  ): Promise<void> {
    const mergedOpts: RunActionOptions | undefined = options ?? (req ? { idempotencyKey: req.idempotencyKey, signal: req.signal } : undefined);
    const body = req?.reason !== undefined ? { reason: req.reason } : undefined;
    return this.#runAction(id, "cancel", body, mergedOpts);
  }

  public async signalRun(
    id: string,
    req: SignalRunRequest & RunActionOptions,
    options?: RunActionOptions,
  ): Promise<void> {
    if (!req || typeof req !== "object" || typeof req.gate_name !== "string" || req.gate_name.trim() === "") {
      throw new TypeError("req.gate_name is required");
    }
    const mergedOpts: RunActionOptions | undefined = options ?? { idempotencyKey: req.idempotencyKey, signal: req.signal };
    const body: SignalRunRequest = {
      gate_name: req.gate_name,
      ...(req.resolution_json !== undefined ? { resolution_json: req.resolution_json } : {}),
    };
    return this.#runAction(id, "signal", body, mergedOpts);
  }

  public async compensateRun(id: string, options?: RunActionOptions): Promise<void> {
    return this.#runAction(id, "compensate", undefined, options);
  }

  public async compactRun(id: string, options?: RunActionOptions): Promise<void> {
    return this.#runAction(id, "compact", undefined, options);
  }

  // ---------------------------------------------------------------- audit

  public async listAuditEvents(filter?: AuditFilter): Promise<AuditPage> {
    if (filter?.limit !== undefined) validateLimit(filter.limit);
    const data = await this.#request("GET", "/api/v1/audit", {
      query: queryParams({
        resource_kind: filter?.resourceKind,
        resource_id: filter?.resourceId,
        action: filter?.action,
        principal_id: filter?.principalId,
        q: filter?.q,
        status_code: filter?.statusCode,
        since: filter?.since,
        until: filter?.until,
        limit: filter?.limit,
        cursor: filter?.cursor,
      }),
    });
    return parseAuditPage(data);
  }

  public async exportAuditEvents(
    filter?: AuditFilter,
    options?: { timeoutMs?: number; signal?: AbortSignal },
  ): Promise<AuditExportResult> {
    const events: AuditExportResult["events"] = [];
    let trailer: AuditExportResult["trailer"] | undefined;
    for await (const item of this.streamAuditExport(filter, options)) {
      if (item.type === "event") {
        events.push(item.event);
      } else {
        trailer = item.trailer;
      }
    }
    if (!trailer) {
      throw new AiplexError({
        code: "AUDIT_EXPORT_INCOMPLETE",
        message: "audit export stream ended without an export trailer",
      });
    }
    return { events, trailer };
  }

  public async *streamAuditExport(
    filter?: AuditFilter,
    options?: { timeoutMs?: number; signal?: AbortSignal },
  ): AsyncGenerator<AuditExportStreamItem> {
    const query = queryParams({
      resource_kind: filter?.resourceKind,
      resource_id: filter?.resourceId,
      action: filter?.action,
      principal_id: filter?.principalId,
      q: filter?.q,
      status_code: filter?.statusCode,
      since: filter?.since,
      until: filter?.until,
      cursor: filter?.cursor,
    });
    const queue: AuditExportStreamItem[] = [];
    let done = false;
    let err: unknown;
    let hasErr = false;
    let wake: (() => void) | null = null;
    const kick = () => {
      const fn = wake;
      wake = null;
      fn?.();
    };
    const promise = this.#request<void>("GET", "/api/v1/audit/export", {
      query,
      timeoutMs: options?.timeoutMs ?? 0,
      signal: options?.signal,
      accept: "application/x-ndjson",
      decode: async (response) => {
        for await (const item of consumeAuditExportNDJSON(response, options?.signal)) {
          queue.push(item);
          kick();
        }
      },
    })
      .then(() => {
        done = true;
        kick();
      })
      .catch((e) => {
        err = e;
        hasErr = true;
        done = true;
        kick();
      });

    while (!done || queue.length > 0) {
      if (queue.length > 0) {
        yield queue.shift()!;
        continue;
      }
      await new Promise<void>((resolve) => {
        wake = resolve;
      });
    }
    await promise;
    if (hasErr) throw err;
  }

  // ---------------------------------------------------------------- alerts

  public async listAlertEventTypes(): Promise<AlertEventCatalog> {
    return parseAlertEventCatalog(await this.#request("GET", "/api/v1/alerts/event-types"));
  }

  public async listAlertWebhooks(): Promise<AlertWebhookRecord[]> {
    return parseAlertWebhookList(await this.#request("GET", "/api/v1/alerts/webhooks"));
  }

  public async getAlertWebhook(id: string): Promise<AlertWebhookRecord> {
    validateId(id, "id");
    return parseAlertWebhookRecord(
      await this.#request("GET", `/api/v1/alerts/webhooks/${encodeResourceId(id)}`),
    );
  }

  public putAlertWebhook(spec: AlertWebhookSpec, revision?: Revision): Promise<AlertWebhookRecord>;
  public putAlertWebhook(id: string, spec: AlertWebhookSpec, revision?: Revision): Promise<AlertWebhookRecord>;
  public async putAlertWebhook(
    idOrSpec: string | AlertWebhookSpec,
    specOrRevision?: AlertWebhookSpec | Revision,
    maybeRevision?: Revision,
  ): Promise<AlertWebhookRecord> {
    const id = typeof idOrSpec === "string" ? idOrSpec : idOrSpec?.id;
    const spec = typeof idOrSpec === "string" ? (specOrRevision as AlertWebhookSpec) : idOrSpec;
    const revision: Revision =
      typeof idOrSpec === "string"
        ? (maybeRevision ?? 0)
        : ((specOrRevision as Revision | undefined) ?? 0);
    validateId(id, "id");
    if (!spec || typeof spec !== "object") throw new TypeError("spec must be an AlertWebhookSpec object");
    validatePutRevision(revision);
    return parseAlertWebhookRecord(
      await this.#request("PUT", `/api/v1/alerts/webhooks/${encodeResourceId(id)}`, {
        body: spec,
        headers: { "If-Match": revisionHeader(revision) },
      }),
    );
  }

  public async deleteAlertWebhook(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/alerts/webhooks/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  public async testAlertWebhook(id: string): Promise<AlertDeliveryResult> {
    validateId(id, "id");
    return parseAlertDeliveryResult(
      await this.#request("POST", `/api/v1/alerts/webhooks/${encodeResourceId(id)}/test`),
    );
  }

  // ---------------------------------------------------------------- budget adjustments & top-ups

  public async listBudgetAdjustments(
    budgetId: string,
    scopeKey?: string,
  ): Promise<BudgetAdjustmentRecord[]> {
    validateId(budgetId, "budgetId");
    const data = await this.#request(
      "GET",
      `/api/v1/budgets/${encodeResourceId(budgetId)}/adjustments`,
      scopeKey ? { query: queryParams({ scope_key: scopeKey }) } : undefined,
    );
    return parseBudgetAdjustmentList(data);
  }

  public async listBudgetAdjustmentsPage(
    budgetId: string,
    limit = 100,
    cursor?: string,
  ): Promise<ResourcePage<BudgetAdjustmentRecord>> {
    validateId(budgetId, "budgetId");
    validateLimit(limit);
    const data = await this.#request(
      "GET",
      `/api/v1/budgets/${encodeResourceId(budgetId)}/adjustments`,
      { query: queryParams({ limit, cursor }) },
    );
    return parseBudgetAdjustmentPage(data);
  }

  public async getBudgetAdjustment(
    budgetId: string,
    scopeKey: string,
  ): Promise<BudgetAdjustmentRecord> {
    if (!scopeKey) throw new TypeError("scopeKey must not be empty");
    const list = await this.listBudgetAdjustments(budgetId, scopeKey);
    const match = list.find((item) => item.adjustment.scope_key === scopeKey) ?? list[0];
    if (!match) {
      throw new AiplexError({
        statusCode: 404,
        code: "NOT_FOUND",
        message: `budget adjustment for ${budgetId} (${scopeKey}) not found`,
      });
    }
    return match;
  }

  public async putBudgetAdjustment(
    budgetId: string,
    adjustment: BudgetAdjustmentSpec,
    revision?: Revision,
  ): Promise<BudgetAdjustmentRecord> {
    validateId(budgetId, "budgetId");
    if (!adjustment || typeof adjustment !== "object") {
      throw new TypeError("adjustment must be a BudgetAdjustment object");
    }
    if (revision !== undefined) validatePutRevision(revision);
    return parseBudgetAdjustmentRecord(
      await this.#request("PUT", `/api/v1/budgets/${encodeResourceId(budgetId)}/adjustments`, {
        body: adjustment,
        ...(revision !== undefined ? { headers: { "If-Match": revisionHeader(revision) } } : {}),
      }),
    );
  }

  public async deleteBudgetAdjustment(
    budgetId: string,
    adjId: string,
    revision: Revision,
  ): Promise<void> {
    validateId(budgetId, "budgetId");
    const encodedAdj = encodeBudgetAdjustmentId(adjId);
    validateDeleteRevision(revision);
    await this.#request(
      "DELETE",
      `/api/v1/budgets/${encodeResourceId(budgetId)}/adjustments/${encodedAdj}`,
      {
        headers: { "If-Match": revisionHeader(revision, true) },
        expectNoContent: true,
      },
    );
  }

  public async createBudgetTopUp(
    budgetId: string,
    req: BudgetTopUpRequest,
    revision?: Revision,
  ): Promise<BudgetAdjustmentRecord> {
    validateId(budgetId, "budgetId");
    if (!req || typeof req !== "object") throw new TypeError("req must be a BudgetTopUpRequest object");
    if (revision !== undefined) validatePutRevision(revision);
    return parseBudgetAdjustmentRecord(
      await this.#request("POST", `/api/v1/budgets/${encodeResourceId(budgetId)}/top-ups`, {
        body: req,
        ...(revision !== undefined ? { headers: { "If-Match": revisionHeader(revision) } } : {}),
      }),
    );
  }

  public async voidBudgetAdjustmentEntry(
    budgetId: string,
    adjId: string,
    options: { revision: Revision },
  ): Promise<void> {
    return this.deleteBudgetAdjustment(budgetId, adjId, options.revision);
  }

  public async listOverrideGroupAdjustments(
    group: string,
    scopeKey?: string,
  ): Promise<BudgetAdjustmentRecord[]> {
    validateId(group, "group");
    const data = await this.#request(
      "GET",
      `/api/v1/budgets/override-groups/${encodeResourceId(group)}/adjustments`,
      scopeKey ? { query: queryParams({ scope_key: scopeKey }) } : undefined,
    );
    return parseBudgetAdjustmentList(data);
  }

  public async listOverrideGroupAdjustmentsPage(
    group: string,
    limit = 100,
    cursor?: string,
  ): Promise<ResourcePage<BudgetAdjustmentRecord>> {
    validateId(group, "group");
    validateLimit(limit);
    const data = await this.#request(
      "GET",
      `/api/v1/budgets/override-groups/${encodeResourceId(group)}/adjustments`,
      { query: queryParams({ limit, cursor }) },
    );
    return parseBudgetAdjustmentPage(data);
  }

  public async getOverrideGroupAdjustment(
    group: string,
    scopeKey: string,
  ): Promise<BudgetAdjustmentRecord> {
    if (!scopeKey) throw new TypeError("scopeKey must not be empty");
    const list = await this.listOverrideGroupAdjustments(group, scopeKey);
    const match = list.find((item) => item.adjustment.scope_key === scopeKey) ?? list[0];
    if (!match) {
      throw new AiplexError({
        statusCode: 404,
        code: "NOT_FOUND",
        message: `override group adjustment for ${group} (${scopeKey}) not found`,
      });
    }
    return match;
  }

  public async putOverrideGroupAdjustment(
    group: string,
    adjustment: BudgetAdjustmentSpec,
    revision?: Revision,
  ): Promise<BudgetAdjustmentRecord> {
    validateId(group, "group");
    if (!adjustment || typeof adjustment !== "object") {
      throw new TypeError("adjustment must be a BudgetAdjustment object");
    }
    if (revision !== undefined) validatePutRevision(revision);
    return parseBudgetAdjustmentRecord(
      await this.#request("PUT", `/api/v1/budgets/override-groups/${encodeResourceId(group)}/adjustments`, {
        body: adjustment,
        ...(revision !== undefined ? { headers: { "If-Match": revisionHeader(revision) } } : {}),
      }),
    );
  }

  public async deleteOverrideGroupAdjustment(
    group: string,
    adjId: string,
    revision: Revision,
  ): Promise<void> {
    validateId(group, "group");
    const encodedAdj = encodeBudgetAdjustmentId(adjId);
    validateDeleteRevision(revision);
    await this.#request(
      "DELETE",
      `/api/v1/budgets/override-groups/${encodeResourceId(group)}/adjustments/${encodedAdj}`,
      {
        headers: { "If-Match": revisionHeader(revision, true) },
        expectNoContent: true,
      },
    );
  }

  public async createOverrideGroupTopUp(
    group: string,
    req: BudgetTopUpRequest,
    revision?: Revision,
  ): Promise<BudgetAdjustmentRecord> {
    validateId(group, "group");
    if (!req || typeof req !== "object") throw new TypeError("req must be a BudgetTopUpRequest object");
    if (revision !== undefined) validatePutRevision(revision);
    return parseBudgetAdjustmentRecord(
      await this.#request("POST", `/api/v1/budgets/override-groups/${encodeResourceId(group)}/top-ups`, {
        body: req,
        ...(revision !== undefined ? { headers: { "If-Match": revisionHeader(revision) } } : {}),
      }),
    );
  }

  public async voidOverrideGroupAdjustmentEntry(
    group: string,
    adjId: string,
    options: { revision: Revision },
  ): Promise<void> {
    return this.deleteOverrideGroupAdjustment(group, adjId, options.revision);
  }

  public async bulkOverrideGroupAdjustments(
    group: string,
    req: Record<string, unknown>,
  ): Promise<Record<string, unknown>> {
    validateId(group, "group");
    if (!req || typeof req !== "object") {
      throw new TypeError("req must be an object");
    }
    return asObject(
      await this.#request("POST", `/api/v1/budgets/override-groups/${encodeResourceId(group)}/adjustments:bulk`, {
        body: req,
      }),
      "BulkBudgetAdjustmentsReceipt",
    );
  }

  public async listLicensedRoster(options?: {
    rosterId?: string;
    limit?: number;
    cursor?: string;
  }): Promise<Record<string, unknown>> {
    const query = queryParams({
      roster_id: options?.rosterId,
      limit: options?.limit,
      cursor: options?.cursor,
    });
    return asObject(
      await this.#request("GET", "/api/v1/usage/licensed-roster", { query }),
      "LicensedRosterList",
    );
  }

  public async syncLicensedRoster(
    req: Record<string, unknown>,
  ): Promise<Record<string, unknown>> {
    if (!req || typeof req !== "object") {
      throw new TypeError("req must be an object");
    }
    return asObject(
      await this.#request("POST", "/api/v1/usage/licensed-roster:sync", {
        body: req,
      }),
      "LicensedRosterSyncReceipt",
    );
  }

  public async deleteLicensedRoster(
    rosterId: string,
  ): Promise<Record<string, unknown>> {
    validateId(rosterId, "rosterId");
    return asObject(
      await this.#request("DELETE", `/api/v1/usage/licensed-roster/${encodeResourceId(rosterId)}`),
      "LicensedRosterDeleteReceipt",
    );
  }

  // ---------------------------------------------------------------- identityplex (discovery, oauth profiles, user providers, agent federation)

  public async discoverLogin(tenant?: string): Promise<LoginDiscovery> {
    const query = tenant ? queryParams({ tenant }) : undefined;
    return parseLoginDiscovery(
      await this.#request("GET", "/.well-known/aiplex-auth", query ? { query } : undefined),
    );
  }

  public async discoverOidc(req: OIDCDiscoveryRequest): Promise<OIDCDiscoveryResponse> {
    if (!req || typeof req !== "object" || typeof req.issuer !== "string" || req.issuer.trim() === "") {
      throw new TypeError("req.issuer is required");
    }
    return parseOIDCDiscoveryResponse(
      await this.#request("POST", "/api/v1/identity/discover", { body: req }),
    );
  }

  public async listOauthProfiles(): Promise<OAuthProfileRecord[]> {
    return parseOAuthProfileList(await this.#request("GET", "/api/v1/identity/oauth-profiles"));
  }

  public async getOauthProfile(id: string): Promise<OAuthProfileRecord> {
    validateId(id, "id");
    return parseOAuthProfileRecord(
      await this.#request("GET", `/api/v1/identity/oauth-profiles/${encodeResourceId(id)}`),
    );
  }

  public putOauthProfile(spec: OAuthProfileSpec, revision?: Revision): Promise<OAuthProfileRecord>;
  public putOauthProfile(id: string, spec: OAuthProfileSpec, revision?: Revision): Promise<OAuthProfileRecord>;
  public async putOauthProfile(
    idOrSpec: string | OAuthProfileSpec,
    specOrRevision?: OAuthProfileSpec | Revision,
    maybeRevision?: Revision,
  ): Promise<OAuthProfileRecord> {
    const id = typeof idOrSpec === "string" ? idOrSpec : idOrSpec?.id;
    const spec = typeof idOrSpec === "string" ? (specOrRevision as OAuthProfileSpec) : idOrSpec;
    const revision: Revision =
      typeof idOrSpec === "string"
        ? (maybeRevision ?? 0)
        : ((specOrRevision as Revision | undefined) ?? 0);
    validateId(id, "id");
    if (!spec || typeof spec !== "object") throw new TypeError("spec must be an OAuthProfile object");
    validatePutRevision(revision);
    return parseOAuthProfileRecord(
      await this.#request("PUT", `/api/v1/identity/oauth-profiles/${encodeResourceId(id)}`, {
        body: spec,
        headers: { "If-Match": revisionHeader(revision) },
      }),
    );
  }

  public async deleteOauthProfile(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/identity/oauth-profiles/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  public async startOauthAuthorization(
    id: string,
    req?: OAuthAuthorizationStartRequest,
  ): Promise<OAuthAuthorizationStart> {
    validateId(id, "id");
    return parseOAuthAuthorizationStart(
      await this.#request("POST", `/api/v1/identity/oauth-profiles/${encodeResourceId(id)}/authorize`, {
        body: req ?? {},
      }),
    );
  }

  public async completeOauthAuthorization(
    id: string,
    req: OAuthAuthorizationCallbackRequest,
  ): Promise<OAuthSessionStatus> {
    validateId(id, "id");
    if (!req || typeof req !== "object") throw new TypeError("req must be an OAuthAuthorizationCallbackRequest object");
    return parseOAuthSessionStatus(
      await this.#request("POST", `/api/v1/identity/oauth-profiles/${encodeResourceId(id)}/callback`, {
        body: req,
      }),
    );
  }

  public async getOauthStatus(id: string): Promise<OAuthSessionStatus> {
    validateId(id, "id");
    return parseOAuthSessionStatus(
      await this.#request("GET", `/api/v1/identity/oauth-profiles/${encodeResourceId(id)}/status`),
    );
  }

  public async revokeOauthSession(id: string): Promise<void> {
    validateId(id, "id");
    await this.#request("DELETE", `/api/v1/identity/oauth-profiles/${encodeResourceId(id)}/session`, {
      expectNoContent: true,
    });
  }

  public async listUserIdentityPresets(): Promise<UserIdentityPresetCatalog> {
    return parseUserIdentityPresetCatalog(
      await this.#request("GET", "/api/v1/identity/user-provider-presets"),
    );
  }

  public async verifyUserIdentityToken(req: UserVerifyRequest): Promise<UserVerifyResponse> {
    if (!req || typeof req !== "object" || typeof req.token !== "string" || req.token === "") {
      throw new TypeError("req.token is required");
    }
    return parseUserVerifyResponse(
      await this.#request("POST", "/api/v1/identity/user-providers/verify", { body: req }),
    );
  }

  public async listUserIdentityProviders(): Promise<UserProviderView[]> {
    return parseUserProviderViewList(
      await this.#request("GET", "/api/v1/identity/user-providers"),
    );
  }

  public async getUserIdentityProvider(id: string): Promise<UserProviderView> {
    validateId(id, "id");
    return parseUserProviderView(
      await this.#request("GET", `/api/v1/identity/user-providers/${encodeResourceId(id)}`),
    );
  }

  public async putUserIdentityProvider(
    id: string,
    req: UserProviderRequest,
    revision: Revision = 0,
  ): Promise<UserProviderView> {
    validateId(id, "id");
    if (!req || typeof req !== "object") throw new TypeError("req must be a UserProviderRequest object");
    validatePutRevision(revision);
    return parseUserProviderView(
      await this.#request("PUT", `/api/v1/identity/user-providers/${encodeResourceId(id)}`, {
        body: req,
        headers: { "If-Match": revisionHeader(revision) },
      }),
    );
  }

  public async deleteUserIdentityProvider(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/identity/user-providers/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  public async planUserIdentityProvider(id: string): Promise<UserIdentityPlan> {
    validateId(id, "id");
    return parseUserIdentityPlan(
      await this.#request("POST", `/api/v1/identity/user-providers/${encodeResourceId(id)}/plan`),
    );
  }

  public async invalidateUserMembership(
    id: string,
    req: InvalidateRequest,
  ): Promise<InvalidateResponse> {
    validateId(id, "id");
    if (!req || typeof req !== "object" || typeof req.subject !== "string" || req.subject === "") {
      throw new TypeError("req.subject is required");
    }
    return parseInvalidateResponse(
      await this.#request(
        "POST",
        `/api/v1/identity/user-providers/${encodeResourceId(id)}/membership/invalidate`,
        { body: req },
      ),
    );
  }

  public async listAgentIdentityPresets(): Promise<AgentIdentityPresetCatalog> {
    return parseAgentIdentityPresetCatalog(
      await this.#request("GET", "/api/v1/agents/identity-presets"),
    );
  }

  public async verifyAgentIdentityToken(req: AgentVerifyRequest): Promise<AgentVerifyResponse> {
    if (!req || typeof req !== "object" || typeof req.token !== "string" || req.token === "") {
      throw new TypeError("req.token is required");
    }
    return parseAgentVerifyResponse(
      await this.#request("POST", "/api/v1/agents/identities/verify", { body: req }),
    );
  }

  public async listAgentIdentities(clientId: string): Promise<BindingView[]> {
    validateId(clientId, "clientId");
    return parseBindingViewList(
      await this.#request("GET", `/api/v1/agents/${encodeResourceId(clientId)}/identities`),
    );
  }

  public async getAgentIdentity(clientId: string, id: string): Promise<BindingView> {
    validateId(clientId, "clientId");
    validateId(id, "id");
    return parseBindingView(
      await this.#request(
        "GET",
        `/api/v1/agents/${encodeResourceId(clientId)}/identities/${encodeResourceId(id)}`,
      ),
    );
  }

  public async putAgentIdentity(
    clientId: string,
    id: string,
    req: AgentBindingRequest,
    revision: Revision = 0,
  ): Promise<BindingView> {
    validateId(clientId, "clientId");
    validateId(id, "id");
    if (!req || typeof req !== "object") throw new TypeError("req must be an AgentBindingRequest object");
    validatePutRevision(revision);
    return parseBindingView(
      await this.#request(
        "PUT",
        `/api/v1/agents/${encodeResourceId(clientId)}/identities/${encodeResourceId(id)}`,
        {
          body: req,
          headers: { "If-Match": revisionHeader(revision) },
        },
      ),
    );
  }

  public async deleteAgentIdentity(
    clientId: string,
    id: string,
    revision: Revision,
  ): Promise<void> {
    validateId(clientId, "clientId");
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request(
      "DELETE",
      `/api/v1/agents/${encodeResourceId(clientId)}/identities/${encodeResourceId(id)}`,
      {
        headers: { "If-Match": revisionHeader(revision, true) },
        expectNoContent: true,
      },
    );
  }

  public async planAgentIdentity(clientId: string, id: string): Promise<AgentIdentityPlan> {
    validateId(clientId, "clientId");
    validateId(id, "id");
    return parseAgentIdentityPlan(
      await this.#request(
        "POST",
        `/api/v1/agents/${encodeResourceId(clientId)}/identities/${encodeResourceId(id)}/plan`,
      ),
    );
  }

  // ---------------------------------------------------------------- sandbox allocations

  public async getSandboxPolicy(): Promise<SandboxPolicy & { revision: Revision }> {
    return parseSandboxPolicy(await this.#request("GET", "/api/v1/sandboxes/policy"));
  }

  /** Create at revision zero or replace one exact policy revision. */
  public async putSandboxPolicy(
    policy: SandboxPolicy,
    revision: Revision,
  ): Promise<SandboxPolicy & { revision: Revision }> {
    const expected = revisionHeader(revision);
    const { revision: pinned, ...body } = policy;
    if (pinned !== undefined && revisionHeader(pinned) !== expected) {
      throw new TypeError("sandbox policy revision differs from the expected revision");
    }
    return parseSandboxPolicy(await this.#request("PUT", "/api/v1/sandboxes/policy", {
      body, headers: { "If-Match": expected },
    }));
  }

  /** Outstanding reservations include uncertain runtime outcomes. */
  public async listSandboxLeases(): Promise<SandboxLease[]> {
    return parseSandboxLeaseList(await this.#request("GET", "/api/v1/sandboxes/leases")).leases;
  }

  public async getSandboxLease(id: string): Promise<SandboxLease> {
    validateId(id, "id");
    return parseSandboxLease(await this.#request("GET", `/api/v1/sandboxes/leases/${encodeResourceId(id)}`));
  }

  public async admitSandbox(request: SandboxRequest): Promise<SandboxLease> {
    return parseSandboxLease(await this.#request("POST", "/api/v1/sandboxes/admit", { body: request }));
  }

  public async reserveSandbox(request: SandboxRequest): Promise<SandboxLease> {
    return parseSandboxLease(await this.#request("POST", "/api/v1/sandboxes/reserve", { body: request }));
  }

  public async activateSandbox(request: SandboxRequest): Promise<SandboxLease> {
    return parseSandboxLease(await this.#request("POST", "/api/v1/sandboxes/activate", { body: request }));
  }

  public async renewSandbox(request: SandboxRequest): Promise<SandboxLease> {
    return parseSandboxLease(await this.#request("POST", "/api/v1/sandboxes/renew", { body: request }));
  }

  public async cancelSandbox(request: SandboxRequest): Promise<SandboxLease> {
    return parseSandboxLease(await this.#request("POST", "/api/v1/sandboxes/cancel", { body: request }));
  }

  public async settleSandbox(request: SandboxRequest): Promise<SandboxLease> {
    return parseSandboxLease(await this.#request("POST", "/api/v1/sandboxes/settle", { body: request }));
  }

  public async reconcileSandboxLease(request: SandboxRequest): Promise<SandboxLease> {
    return parseSandboxLease(await this.#request("POST", "/api/v1/sandboxes/reconcile", { body: request }));
  }

  // ---------------------------------------------------------------- egress

  public async evaluateEgress(req: EgressEvaluateRequest): Promise<EgressEvaluateResponse> {
    if (!req || typeof req !== "object") throw new TypeError("req must be an EgressEvaluateRequest object");
    return parseEgressEvaluateResponse(
      await this.#request("POST", "/api/v1/egress/evaluate", { body: req }),
    );
  }

  public async settleEgress(req: EgressSettleRequest): Promise<EgressSettleResponse> {
    if (!req || typeof req !== "object") throw new TypeError("req must be an EgressSettleRequest object");
    return parseEgressSettleResponse(
      await this.#request("POST", "/api/v1/egress/settle", { body: req }),
    );
  }

  // ---------------------------------------------------------------- price catalog & usage backfill

  public async searchPriceCatalog(
    options?: PriceCatalogSearchOptions,
  ): Promise<PriceCatalogSearchResponse> {
    if (options?.limit !== undefined && (!Number.isSafeInteger(options.limit) || options.limit <= 0)) {
      throw new TypeError("limit must be a positive integer");
    }
    return parsePriceCatalogSearchResponse(
      await this.#request("GET", "/api/v1/usage/price-catalog", {
        query: queryParams({
          q: options?.q,
          provider: options?.provider,
          source: options?.source,
          limit: options?.limit,
        }),
      }),
    );
  }

  public async getPriceCatalogEntry(
    id: string,
    options?: { provider?: string; source?: string },
  ): Promise<PriceCatalogEntry | null> {
    validateId(id, "id");
    const res = await this.searchPriceCatalog({
      q: id,
      provider: options?.provider,
      source: options?.source,
      limit: 50,
    });
    const match = res.entries?.find(
      (e) =>
        `${e.provider}/${e.model}` === id ||
        e.model === id,
    );
    return (match as PriceCatalogEntry | undefined) ?? null;
  }

  public async importPriceCatalog(
    req: PriceCatalogImportRequest,
  ): Promise<PriceCatalogImportResponse> {
    if (!req || typeof req !== "object" || !Array.isArray(req.ids)) {
      throw new TypeError("req.ids is required");
    }
    return parsePriceCatalogImportResponse(
      await this.#request("POST", "/api/v1/usage/price-catalog/import", { body: req }),
    );
  }

  public async backfillUsageCosts(req: UsageBackfillRequest = {}): Promise<UsageBackfillResult> {
    if (!req || typeof req !== "object" || Array.isArray(req)) {
      throw new TypeError("req must be a UsageBackfillRequest object");
    }
    return parseUsageBackfillResult(
      await this.#request("POST", "/api/v1/usage/backfill", { body: req }),
    );
  }

  // ---------------------------------------------------------------- a2a delegations, shared agents, shared skills & gateway

  public async listDelegations(options?: DelegationListOptions): Promise<DelegationsPage> {
    if (options?.limit !== undefined) validateLimit(options.limit);
    return parseDelegationsPage(
      await this.#request("GET", "/api/v1/a2a/delegations", {
        query: queryParams({
          agent_id: options?.agentId,
          limit: options?.limit,
          cursor: options?.cursor,
        }),
      }),
    );
  }

  public async listDelegationsPage(options?: DelegationListOptions): Promise<DelegationsPage> {
    return this.listDelegations(options);
  }

  public async getDelegation(id: string): Promise<Delegation> {
    validateId(id, "id");
    return parseDelegation(
      await this.#request("GET", `/api/v1/a2a/delegations/${encodeResourceId(id)}`),
    );
  }

  public async getDelegationChain(id: string): Promise<DelegationChain> {
    validateId(id, "id");
    return parseDelegationChain(
      await this.#request("GET", `/api/v1/a2a/delegations/${encodeResourceId(id)}/chain`),
    );
  }

  public async listSharedAgents(options?: ListSharedAgentsOptions): Promise<SharedAgent[]> {
    const query = new URLSearchParams();
    if (options?.q) query.set("q", options.q);
    if (options?.tag) query.set("tag", options.tag);
    if (options?.tags) {
      for (const [k, v] of Object.entries(options.tags)) {
        if (k) query.set(`tag.${k}`, v);
      }
    }
    if (options?.minTrustTier) query.set("min_trust_tier", options.minTrustTier);
    if (options?.visibility) query.set("visibility", options.visibility);
    if (options?.includeUnadmitted) query.set("include_unadmitted", "true");
    if (options?.limit !== undefined) {
      validateLimit(options.limit);
      query.set("limit", String(options.limit));
    }
    const path = options?.accessPoint
      ? `/ap/${encodeResourceId(options.accessPoint)}/agents/shared`
      : "/api/v1/a2a/shared";
    return parseSharedAgentList(await this.#request("GET", path, { query }));
  }

  public async getSharedAgent(
    id: string,
    options?: { accessPoint?: string; version?: string; digest?: string },
  ): Promise<SharedAgent> {
    validateId(id, "id");
    const path = options?.accessPoint
      ? `/ap/${encodeResourceId(options.accessPoint)}/agents/shared/${encodeResourceId(id)}`
      : `/api/v1/a2a/shared/${encodeResourceId(id)}`;
    return parseSharedAgent(
      await this.#request("GET", path, {
        query: queryParams({ version: options?.version, digest: options?.digest }),
      }),
    );
  }

  public async createSharedAgent(input: CreateSharedAgentInput): Promise<SharedAgent> {
    if (!input || typeof input !== "object") throw new TypeError("input must be a CreateSharedAgentInput object");
    const path = input.accessPoint
      ? `/ap/${encodeResourceId(input.accessPoint)}/agents/shared`
      : "/api/v1/a2a/shared";
    const { accessPoint: _ap, ...body } = input;
    return parseSharedAgent(await this.#request("POST", path, { body }));
  }

  public async publishSharedAgentVersion(
    id: string,
    input: PublishSharedAgentVersionInput,
  ): Promise<SharedAgent> {
    validateId(id, "id");
    if (!input || typeof input !== "object") throw new TypeError("input is required");
    const { accessPoint, expectedRevision, ...body } = input;
    const path = accessPoint
      ? `/ap/${encodeResourceId(accessPoint)}/agents/shared/${encodeResourceId(id)}/versions`
      : `/api/v1/a2a/shared/${encodeResourceId(id)}/versions`;
    return parseSharedAgent(
      await this.#request("POST", path, {
        body,
        ...(expectedRevision !== undefined ? { headers: { "If-Match": revisionHeader(expectedRevision) } } : {}),
      }),
    );
  }

  public async updateSharedAgentShares(id: string, input: UpdateSharesInput): Promise<SharedAgent> {
    validateId(id, "id");
    if (!input || typeof input !== "object") throw new TypeError("input is required");
    const { expectedRevision, ...body } = input;
    return parseSharedAgent(
      await this.#request("PUT", `/api/v1/a2a/shared/${encodeResourceId(id)}/shares`, {
        body,
        ...(expectedRevision !== undefined ? { headers: { "If-Match": revisionHeader(expectedRevision) } } : {}),
      }),
    );
  }

  public async forkSharedAgent(
    id: string,
    input?: { id?: string; name?: string; description?: string; visibility?: string; accessPoint?: string },
  ): Promise<SharedAgent> {
    validateId(id, "id");
    const path = input?.accessPoint
      ? `/ap/${encodeResourceId(input.accessPoint)}/agents/shared/${encodeResourceId(id)}/fork`
      : `/api/v1/a2a/shared/${encodeResourceId(id)}/fork`;
    const body = input ? (({ accessPoint: _ap, ...rest }) => rest)(input) : {};
    return parseSharedAgent(await this.#request("POST", path, { body }));
  }

  public async invokeSharedAgent(
    id: string,
    input: SharedAgentInvokeInput,
    options?: CallMetadataOptions,
  ): Promise<SharedAgentInvokeResult> {
    validateId(id, "id");
    if (!input || typeof input !== "object") throw new TypeError("input is required");
    const headers = buildCallHeaders(options, true);
    const data = await this.#request("POST", `/api/v1/a2a/shared/${encodeResourceId(id)}/invoke`, {
      query: queryParams({ version: input.version, digest: input.digest }),
      body: input,
      headers,
      timeoutMs: options?.timeoutMs ?? 0,
      signal: options?.signal,
    });
    return parseSharedAgentInvokeResult(data);
  }

  public async getSharedAgentTrust(id: string, q?: TrustTargetQuery): Promise<TrustSummary> {
    validateId(id, "id");
    return parseTrustSummary(
      await this.#request("GET", `/api/v1/a2a/shared/${encodeResourceId(id)}/trust`, {
        query: queryParams({ version: q?.version, digest: q?.digest }),
      }),
    );
  }

  public async attestSharedAgent(id: string, input: TrustGovernanceInput = {}): Promise<TrustAttestationResult> {
    validateId(id, "id");
    const { expectedRevision, ...body } = input;
    return parseTrustAttestationResult(
      await this.#request("POST", `/api/v1/a2a/shared/${encodeResourceId(id)}/attest`, {
        body,
        ...(expectedRevision !== undefined ? { headers: { "If-Match": revisionHeader(expectedRevision) } } : {}),
      }),
    );
  }

  public async revokeSharedAgentAttestation(id: string, q?: TrustTargetQuery): Promise<TrustSummary> {
    validateId(id, "id");
    const data = await this.#request("DELETE", `/api/v1/a2a/shared/${encodeResourceId(id)}/attest`, {
      query: queryParams({ version: q?.version, digest: q?.digest }),
    });
    if (data && typeof data === "object" && "trust" in (data as Record<string, unknown>)) {
      return parseTrustSummary((data as Record<string, unknown>)["trust"]);
    }
    return parseTrustSummary(data);
  }

  public async quarantineSharedAgent(id: string, input: TrustGovernanceInput = {}): Promise<TrustQuarantineResult> {
    validateId(id, "id");
    const { expectedRevision, ...body } = input;
    return parseTrustQuarantineResult(
      await this.#request("POST", `/api/v1/a2a/shared/${encodeResourceId(id)}/quarantine`, {
        body,
        ...(expectedRevision !== undefined ? { headers: { "If-Match": revisionHeader(expectedRevision) } } : {}),
      }),
    );
  }

  public async clearSharedAgentQuarantine(id: string, input: TrustGovernanceInput = {}): Promise<TrustQuarantineResult> {
    validateId(id, "id");
    const { expectedRevision, ...body } = input;
    return parseTrustQuarantineResult(
      await this.#request("DELETE", `/api/v1/a2a/shared/${encodeResourceId(id)}/quarantine`, {
        body,
        ...(expectedRevision !== undefined ? { headers: { "If-Match": revisionHeader(expectedRevision) } } : {}),
      }),
    );
  }

  /** Refuses all calls of a saved agent connection, also after a change of its settings. */
  public async quarantineAgentConnection(connectionId: string, reason = ""): Promise<TrustQuarantineResult> {
    validateId(connectionId, "connectionId");
    return parseTrustQuarantineResult(
      await this.#request("POST", `/api/v1/a2a/connections/${encodeResourceId(connectionId)}/quarantine`, {
        body: { reason },
      }),
    );
  }

  /** Ends the quarantine of a saved agent connection, whether an operator or feedback caused it. */
  public async clearAgentConnectionQuarantine(connectionId: string, reason = ""): Promise<TrustQuarantineResult> {
    validateId(connectionId, "connectionId");
    return parseTrustQuarantineResult(
      await this.#request("DELETE", `/api/v1/a2a/connections/${encodeResourceId(connectionId)}/quarantine`, {
        body: { reason },
      }),
    );
  }

  public async getAgentConnectionTrust(connectionId: string): Promise<TrustSummary> {
    validateId(connectionId, "connectionId");
    return parseTrustSummary(
      await this.#request("GET", `/api/v1/a2a/connections/${encodeResourceId(connectionId)}/trust`),
    );
  }

  public async updateAgentConnectionShares(
    connectionId: string,
    input: UpdateSharesInput,
  ): Promise<Record<string, unknown>> {
    validateId(connectionId, "connectionId");
    const { expectedRevision, ...body } = input;
    return (await this.#request(
      "PUT",
      `/api/v1/a2a/connections/${encodeResourceId(connectionId)}/shares`,
      {
        body,
        ...(expectedRevision !== undefined ? { headers: { "If-Match": revisionHeader(expectedRevision) } } : {}),
      },
    )) as Record<string, unknown>;
  }

  // ---------------------------------------------------------------- shared skills

  public async listSharedSkills(options?: ListSharedSkillsOptions): Promise<SharedSkill[]> {
    const query = new URLSearchParams();
    if (options?.q) query.set("q", options.q);
    if (options?.tag) query.set("tag", options.tag);
    if (options?.tags) {
      for (const [k, v] of Object.entries(options.tags)) {
        if (k) query.set(`tag.${k}`, v);
      }
    }
    if (options?.minTrustTier) query.set("min_trust_tier", options.minTrustTier);
    if (options?.visibility) query.set("visibility", options.visibility);
    if (options?.includeUnadmitted) query.set("include_unadmitted", "true");
    if (options?.limit !== undefined) {
      validateLimit(options.limit);
      query.set("limit", String(options.limit));
    }
    const path = options?.accessPoint
      ? `/ap/${encodeResourceId(options.accessPoint)}/skills`
      : "/api/v1/skills";
    return parseSharedSkillList(await this.#request("GET", path, { query }));
  }

  public async getSharedSkill(
    id: string,
    options?: { accessPoint?: string; version?: string; digest?: string },
  ): Promise<SharedSkill> {
    validateId(id, "id");
    const path = options?.accessPoint
      ? `/ap/${encodeResourceId(options.accessPoint)}/skills/${encodeResourceId(id)}`
      : `/api/v1/skills/${encodeResourceId(id)}`;
    return parseSharedSkill(
      await this.#request("GET", path, {
        query: queryParams({ version: options?.version, digest: options?.digest }),
      }),
    );
  }

  public async createSharedSkill(input: CreateSharedSkillInput): Promise<SharedSkill> {
    if (!input || typeof input !== "object") throw new TypeError("input must be a CreateSharedSkillInput object");
    const path = input.accessPoint
      ? `/ap/${encodeResourceId(input.accessPoint)}/skills`
      : "/api/v1/skills";
    const { accessPoint: _ap, ...body } = input;
    return parseSharedSkill(await this.#request("POST", path, { body }));
  }

  public async publishSharedSkillVersion(
    id: string,
    input: PublishSharedSkillVersionInput,
  ): Promise<SharedSkill> {
    validateId(id, "id");
    if (!input || typeof input !== "object") throw new TypeError("input is required");
    const { accessPoint, expectedRevision, ...body } = input;
    const path = accessPoint
      ? `/ap/${encodeResourceId(accessPoint)}/skills/${encodeResourceId(id)}/versions`
      : `/api/v1/skills/${encodeResourceId(id)}/versions`;
    return parseSharedSkill(
      await this.#request("POST", path, {
        body,
        ...(expectedRevision !== undefined ? { headers: { "If-Match": revisionHeader(expectedRevision) } } : {}),
      }),
    );
  }

  public async getSharedSkillBundle(
    id: string,
    options?: GetSharedSkillBundleOptions,
  ): Promise<SharedSkillBundle> {
    validateId(id, "id");
    const path = options?.accessPoint
      ? `/ap/${encodeResourceId(options.accessPoint)}/skills/${encodeResourceId(id)}/bundle`
      : options?.version
        ? `/api/v1/skills/${encodeResourceId(id)}/versions/${encodeResourceId(options.version)}`
        : `/api/v1/skills/${encodeResourceId(id)}/bundle`;
    const query = options?.accessPoint
      ? queryParams({ version: options.version, digest: options.digest })
      : queryParams({ digest: options?.digest });
    return parseSharedSkillBundle(await this.#request("GET", path, { query }));
  }

  public async updateSharedSkillShares(id: string, input: UpdateSharesInput): Promise<SharedSkill> {
    validateId(id, "id");
    if (!input || typeof input !== "object") throw new TypeError("input is required");
    const { expectedRevision, ...body } = input;
    return parseSharedSkill(
      await this.#request("PUT", `/api/v1/skills/${encodeResourceId(id)}/shares`, {
        body,
        ...(expectedRevision !== undefined ? { headers: { "If-Match": revisionHeader(expectedRevision) } } : {}),
      }),
    );
  }

  public async forkSharedSkill(
    id: string,
    input?: { id?: string; name?: string; description?: string; visibility?: string; accessPoint?: string },
  ): Promise<SharedSkill> {
    validateId(id, "id");
    const path = input?.accessPoint
      ? `/ap/${encodeResourceId(input.accessPoint)}/skills/${encodeResourceId(id)}/fork`
      : `/api/v1/skills/${encodeResourceId(id)}/fork`;
    const body = input ? (({ accessPoint: _ap, ...rest }) => rest)(input) : {};
    return parseSharedSkill(await this.#request("POST", path, { body }));
  }

  public async getSharedSkillTrust(id: string, q?: TrustTargetQuery): Promise<TrustSummary> {
    validateId(id, "id");
    return parseTrustSummary(
      await this.#request("GET", `/api/v1/skills/${encodeResourceId(id)}/trust`, {
        query: queryParams({ version: q?.version, digest: q?.digest }),
      }),
    );
  }

  public async attestSharedSkill(id: string, input: TrustGovernanceInput = {}): Promise<TrustAttestationResult> {
    validateId(id, "id");
    const { expectedRevision, ...body } = input;
    return parseTrustAttestationResult(
      await this.#request("POST", `/api/v1/skills/${encodeResourceId(id)}/attest`, {
        body,
        ...(expectedRevision !== undefined ? { headers: { "If-Match": revisionHeader(expectedRevision) } } : {}),
      }),
    );
  }

  public async revokeSharedSkillAttestation(id: string, q?: TrustTargetQuery): Promise<TrustSummary> {
    validateId(id, "id");
    const data = await this.#request("DELETE", `/api/v1/skills/${encodeResourceId(id)}/attest`, {
      query: queryParams({ version: q?.version, digest: q?.digest }),
    });
    if (data && typeof data === "object" && "trust" in (data as Record<string, unknown>)) {
      return parseTrustSummary((data as Record<string, unknown>)["trust"]);
    }
    return parseTrustSummary(data);
  }

  public async quarantineSharedSkill(id: string, input: TrustGovernanceInput = {}): Promise<TrustQuarantineResult> {
    validateId(id, "id");
    const { expectedRevision, ...body } = input;
    return parseTrustQuarantineResult(
      await this.#request("POST", `/api/v1/skills/${encodeResourceId(id)}/quarantine`, {
        body,
        ...(expectedRevision !== undefined ? { headers: { "If-Match": revisionHeader(expectedRevision) } } : {}),
      }),
    );
  }

  public async clearSharedSkillQuarantine(id: string, input: TrustGovernanceInput = {}): Promise<TrustQuarantineResult> {
    validateId(id, "id");
    const { expectedRevision, ...body } = input;
    return parseTrustQuarantineResult(
      await this.#request("DELETE", `/api/v1/skills/${encodeResourceId(id)}/quarantine`, {
        body,
        ...(expectedRevision !== undefined ? { headers: { "If-Match": revisionHeader(expectedRevision) } } : {}),
      }),
    );
  }

  public async listSkillInvocations(options?: SkillInvocationListOptions): Promise<SkillInvocation[]> {
    if (options?.limit !== undefined) validateLimit(options.limit);
    return parseSkillInvocationList(
      await this.#request("GET", "/api/v1/skills/invocations", {
        query: queryParams({
          agent_id: options?.agentId,
          skill: options?.skill,
          limit: options?.limit,
        }),
      }),
    );
  }

  public async recordSkillInvocation(req: RecordSkillInvocationRequest): Promise<SkillInvocation> {
    if (!req || typeof req !== "object") throw new TypeError("req is required");
    return parseSkillInvocation(
      await this.#request("POST", "/api/v1/skills/invocations", { body: req }),
    );
  }

  // ---------------------------------------------------------------- open A2A gateway

  public async getAccessPointAgentCard(apid: string): Promise<GatewayAgentCard> {
    validateId(apid, "apid");
    return parseGatewayAgentCard(
      await this.#request("GET", `/ap/${encodeResourceId(apid)}/.well-known/agent.json`),
    );
  }

  public async callA2aGateway(
    apid: string,
    agent: string,
    request: A2AGatewayRPCRequest,
    options?: CallMetadataOptions,
  ): Promise<A2AGatewayRPCResponse> {
    validateId(apid, "apid");
    validateId(agent, "agent");
    if (!request || typeof request !== "object") throw new TypeError("request is required");
    const headers = buildCallHeaders(options, true);
    return parseA2AGatewayRPCResponse(
      await this.#request("POST", `/ap/${encodeResourceId(apid)}/a2a/${encodeResourceId(agent)}`, {
        body: request,
        headers,
        timeoutMs: options?.timeoutMs ?? 0,
        signal: options?.signal,
      }),
    );
  }

  public async sendA2aTask(
    apid: string,
    agent: string,
    params: Record<string, unknown>,
    options?: CallMetadataOptions & { rpcId?: string | number },
  ): Promise<A2AGatewayRPCResponse> {
    return this.callA2aGateway(
      apid,
      agent,
      { jsonrpc: "2.0", id: options?.rpcId ?? 1, method: "tasks/send", params },
      options,
    );
  }

  public async getA2aTask(
    apid: string,
    agent: string,
    params: Record<string, unknown>,
    options?: CallMetadataOptions & { rpcId?: string | number },
  ): Promise<A2AGatewayRPCResponse> {
    return this.callA2aGateway(
      apid,
      agent,
      { jsonrpc: "2.0", id: options?.rpcId ?? 1, method: "tasks/get", params },
      options,
    );
  }

  public async cancelA2aTask(
    apid: string,
    agent: string,
    params: Record<string, unknown>,
    options?: CallMetadataOptions & { rpcId?: string | number },
  ): Promise<A2AGatewayRPCResponse> {
    return this.callA2aGateway(
      apid,
      agent,
      { jsonrpc: "2.0", id: options?.rpcId ?? 1, method: "tasks/cancel", params },
      options,
    );
  }

  public async *streamA2aTask(
    apid: string,
    agent: string,
    params: Record<string, unknown>,
    options?: CallMetadataOptions & { rpcId?: string | number },
  ): AsyncGenerator<{ event: string; data: string }> {
    validateId(apid, "apid");
    validateId(agent, "agent");
    const headers = buildCallHeaders(options, true);
    const queue: Array<{ event: string; data: string }> = [];
    let done = false;
    let err: unknown;
    let hasErr = false;
    let wake: (() => void) | null = null;
    const kick = () => {
      const fn = wake;
      wake = null;
      fn?.();
    };
    const promise = this.#request<void>(
      "POST",
      `/ap/${encodeResourceId(apid)}/a2a/${encodeResourceId(agent)}`,
      {
        body: { jsonrpc: "2.0", id: options?.rpcId ?? 1, method: "tasks/sendSubscribe", params },
        headers,
        accept: "text/event-stream",
        timeoutMs: options?.timeoutMs ?? 0,
        signal: options?.signal,
        decode: async (response) => {
          if (!response.body) {
            throw new AiplexError({
              statusCode: null,
              code: "decode_error",
              message: "streamA2aTask: missing response body",
            });
          }
          await consumeSSE(
            response.body,
            (event, data) => {
              queue.push({ event, data });
              kick();
            },
            options?.signal,
          );
        },
      },
    )
      .then(() => {
        done = true;
        kick();
      })
      .catch((e) => {
        err = e;
        hasErr = true;
        done = true;
        kick();
      });

    while (!done || queue.length > 0) {
      if (queue.length > 0) {
        yield queue.shift()!;
        continue;
      }
      await new Promise<void>((resolve) => {
        wake = resolve;
      });
    }
    await promise;
    if (hasErr) throw err;
  }

  // ---------------------------------------------------------------- MCP connection tools, rules, authorization

  public async listConnectionTools(
    id: string,
    options?: CallMetadataOptions & { cursor?: string; rpcId?: string | number },
  ): Promise<Record<string, unknown>> {
    validateId(id, "id");
    const headers = buildCallHeaders(options, true);
    const params = options?.cursor ? { cursor: options.cursor } : undefined;
    const data = await this.#request("POST", `/api/v1/mcp/connections/${encodeResourceId(id)}/invoke`, {
      body: { jsonrpc: "2.0", id: options?.rpcId ?? 1, method: "tools/list", ...(params ? { params } : {}) },
      headers,
      timeoutMs: options?.timeoutMs ?? 0,
      signal: options?.signal,
    });
    return (data ?? {}) as Record<string, unknown>;
  }

  public async callConnectionTool(
    id: string,
    req: ToolCallRequest,
    options?: CallMetadataOptions,
  ): Promise<ToolCallResult> {
    validateId(id, "id");
    if (!req || typeof req !== "object") throw new TypeError("req must be a ToolCallRequest object");
    const headers = buildCallHeaders(options, true);
    return parseToolCallResult(
      await this.#request("POST", `/api/v1/mcp/connections/${encodeResourceId(id)}/invoke`, {
        body: req,
        headers,
        timeoutMs: options?.timeoutMs ?? 0,
        signal: options?.signal,
      }),
    );
  }

  public async testToolRules(id: string, req: ToolRulesTestRequest): Promise<ToolRulesTestResult> {
    validateId(id, "id");
    if (!req || typeof req !== "object") throw new TypeError("req must be a ToolRulesTestRequest object");
    return parseToolRulesTestResult(
      await this.#request("POST", `/api/v1/mcp/connections/${encodeResourceId(id)}/rules/test`, {
        body: req,
      }),
    );
  }

  public async startToolAuthorization(
    id: string,
    req: ToolAuthorizationStartRequest = {},
  ): Promise<ToolAuthorizationChallenge> {
    validateId(id, "id");
    return parseToolAuthorizationChallenge(
      await this.#request("POST", `/api/v1/mcp/connections/${encodeResourceId(id)}/authorization`, {
        body: req,
      }),
    );
  }

  public async completeToolAuthorization(
    id: string,
    req: ToolAuthorizationResponse,
  ): Promise<ToolAuthorizationSessionInfo> {
    validateId(id, "id");
    if (!req || typeof req !== "object") throw new TypeError("req is required");
    return parseToolAuthorizationSessionInfo(
      await this.#request(
        "POST",
        `/api/v1/mcp/connections/${encodeResourceId(id)}/authorization/complete`,
        { body: req },
      ),
    );
  }

  public async getToolAuthorization(id: string): Promise<ToolAuthorizationSessionInfo> {
    validateId(id, "id");
    return parseToolAuthorizationSessionInfo(
      await this.#request("GET", `/api/v1/mcp/connections/${encodeResourceId(id)}/authorization`),
    );
  }

  public async revokeToolAuthorization(id: string): Promise<void> {
    validateId(id, "id");
    await this.#request("DELETE", `/api/v1/mcp/connections/${encodeResourceId(id)}/authorization`, {
      expectNoContent: true,
    });
  }

  // ---------------------------------------------------------------- Audit checkpoints

  public async getAuditCheckpoint(): Promise<AuditCheckpoint> {
    return parseAuditCheckpoint(
      await this.#request("GET", "/api/v1/audit/checkpoint"),
    );
  }

  // ---------------------------------------------------------------- JIT step-up approvals

  public async listApprovals(opts?: ApprovalListOptions): Promise<ApprovalRequest[]> {
    if (opts?.limit !== undefined) {
      validateLimit(opts.limit);
    }
    return parseApprovalList(
      await this.#request("GET", "/api/v1/approvals", {
        query: queryParams({
          status: opts?.status?.trim(),
          principal_id: opts?.principalId?.trim(),
          plane: opts?.plane?.trim(),
          limit: opts?.limit,
        }),
      }),
    );
  }

  public async getApproval(id: string): Promise<ApprovalRequest> {
    validateId(id, "id");
    return parseApprovalRequest(
      await this.#request("GET", `/api/v1/approvals/${encodeResourceId(id)}`),
    );
  }

  public async approveRequest(id: string, reason?: string): Promise<ApprovalRequest> {
    validateId(id, "id");
    return parseApprovalRequest(
      await this.#request("POST", `/api/v1/approvals/${encodeResourceId(id)}/approve`, {
        body: reason !== undefined && reason !== "" ? { reason } : {},
      }),
    );
  }

  public async denyRequest(id: string, reason?: string): Promise<ApprovalRequest> {
    validateId(id, "id");
    return parseApprovalRequest(
      await this.#request("POST", `/api/v1/approvals/${encodeResourceId(id)}/deny`, {
        body: reason !== undefined && reason !== "" ? { reason } : {},
      }),
    );
  }

  public async revokeApproval(id: string, reason?: string): Promise<ApprovalRequest> {
    validateId(id, "id");
    return parseApprovalRequest(
      await this.#request("POST", `/api/v1/approvals/${encodeResourceId(id)}/revoke`, {
        body: reason !== undefined && reason !== "" ? { reason } : {},
      }),
    );
  }

  // ---------------------------------------------------------------- MemPlex namespaces & entries

  public async listMemoryNamespaces(opts?: ListMemoryNamespacesOptions): Promise<MemoryNamespace[]> {
    const query = queryParams({
      owner_principal_id: opts?.ownerPrincipalId?.trim(),
      owner_group: opts?.ownerGroup?.trim(),
      visibility: opts?.visibility?.trim(),
      q: opts?.q?.trim(),
    });
    const tagsQuery = formatMemoryTagsQuery(opts?.tags);
    if (tagsQuery) query.set("tags", tagsQuery);
    return parseMemoryNamespaceList(
      await this.#request("GET", "/api/v1/memory/namespaces", { query }),
    );
  }

  public async createMemoryNamespace(req: CreateMemoryNamespaceRequest): Promise<MemoryNamespace> {
    if (!req || typeof req !== "object") {
      throw new TypeError("req must be a CreateMemoryNamespaceRequest object");
    }
    validateId(req.id, "req.id");
    return parseMemoryNamespace(
      await this.#request("POST", "/api/v1/memory/namespaces", { body: req }),
    );
  }

  public async getMemoryNamespace(id: string): Promise<MemoryNamespace> {
    validateId(id, "id");
    return parseMemoryNamespace(
      await this.#request("GET", `/api/v1/memory/namespaces/${encodeResourceId(id)}`),
    );
  }

  public async updateMemoryNamespace(
    id: string,
    req: UpdateMemoryNamespaceRequest,
    expectedRevision?: Revision,
  ): Promise<MemoryNamespace> {
    validateId(id, "id");
    if (!req || typeof req !== "object") {
      throw new TypeError("req must be an UpdateMemoryNamespaceRequest object");
    }
    const headers: Record<string, string> = {};
    if (expectedRevision !== undefined && expectedRevision !== 0 && expectedRevision !== 0n) {
      headers["If-Match"] = revisionHeader(expectedRevision);
    }
    return parseMemoryNamespace(
      await this.#request("PUT", `/api/v1/memory/namespaces/${encodeResourceId(id)}`, {
        body: req,
        headers,
      }),
    );
  }

  public async updateMemoryNamespaceShares(
    id: string,
    req: UpdateMemorySharesRequest,
    expectedRevision?: Revision,
  ): Promise<MemoryNamespace> {
    validateId(id, "id");
    if (!req || typeof req !== "object") {
      throw new TypeError("req must be an UpdateMemorySharesRequest object");
    }
    const headers: Record<string, string> = {};
    if (expectedRevision !== undefined && expectedRevision !== 0 && expectedRevision !== 0n) {
      headers["If-Match"] = revisionHeader(expectedRevision);
    }
    return parseMemoryNamespace(
      await this.#request("PUT", `/api/v1/memory/namespaces/${encodeResourceId(id)}/shares`, {
        body: req,
        headers,
      }),
    );
  }

  public async deleteMemoryNamespace(id: string, expectedRevision?: Revision): Promise<void> {
    validateId(id, "id");
    const headers: Record<string, string> = {};
    if (expectedRevision !== undefined && expectedRevision !== 0 && expectedRevision !== 0n) {
      headers["If-Match"] = revisionHeader(expectedRevision);
    }
    await this.#request("DELETE", `/api/v1/memory/namespaces/${encodeResourceId(id)}`, {
      headers,
      expectNoContent: true,
    });
  }

  public async listMemoryEntries(
    namespace: string,
    opts?: ListMemoryEntriesOptions,
  ): Promise<MemoryEntriesPage> {
    validateId(namespace, "namespace");
    if (opts?.limit !== undefined) {
      validateLimit(opts.limit);
    }
    const query = queryParams({
      prefix: opts?.prefix?.trim(),
      tag: opts?.tag?.trim(),
      limit: opts?.limit,
      cursor: opts?.cursor?.trim(),
    });
    const tagsQuery = formatMemoryTagsQuery(opts?.tags);
    if (tagsQuery) query.set("tags", tagsQuery);
    return parseMemoryEntriesPage(
      await this.#request("GET", `/api/v1/memory/namespaces/${encodeResourceId(namespace)}/entries`, {
        query,
      }),
    );
  }

  public async getMemoryEntry(namespace: string, key: string): Promise<MemoryEntry> {
    validateId(namespace, "namespace");
    return parseMemoryEntry(
      await this.#request(
        "GET",
        `/api/v1/memory/namespaces/${encodeResourceId(namespace)}/entries/${encodeMemoryKeyPath(key)}`,
      ),
    );
  }

  public async putMemoryEntry(
    namespace: string,
    key: string,
    req: PutMemoryEntryRequest,
    expectedRevision?: Revision,
  ): Promise<MemoryEntry> {
    validateId(namespace, "namespace");
    if (!req || typeof req !== "object") {
      throw new TypeError("req must be a PutMemoryEntryRequest object");
    }
    const headers: Record<string, string> = {};
    if (expectedRevision !== undefined && expectedRevision !== 0 && expectedRevision !== 0n) {
      headers["If-Match"] = revisionHeader(expectedRevision);
    }
    return parseMemoryEntry(
      await this.#request(
        "PUT",
        `/api/v1/memory/namespaces/${encodeResourceId(namespace)}/entries/${encodeMemoryKeyPath(key)}`,
        { body: req, headers },
      ),
    );
  }

  public async deleteMemoryEntry(
    namespace: string,
    key: string,
    expectedRevision?: Revision,
  ): Promise<void> {
    validateId(namespace, "namespace");
    const headers: Record<string, string> = {};
    if (expectedRevision !== undefined && expectedRevision !== 0 && expectedRevision !== 0n) {
      headers["If-Match"] = revisionHeader(expectedRevision);
    }
    await this.#request(
      "DELETE",
      `/api/v1/memory/namespaces/${encodeResourceId(namespace)}/entries/${encodeMemoryKeyPath(key)}`,
      { headers, expectNoContent: true },
    );
  }

  public async searchMemory(namespace: string, req: SearchMemoryRequest): Promise<MemorySearchResult[]> {
    validateId(namespace, "namespace");
    if (!req || typeof req !== "object") {
      throw new TypeError("req must be a SearchMemoryRequest object");
    }
    return parseMemorySearchResults(
      await this.#request("POST", `/api/v1/memory/namespaces/${encodeResourceId(namespace)}/search`, {
        body: req,
      }),
    );
  }

  // ---------------------------------------------------------------- Workspace snapshot attestations

  public async createAttestation(req: CreateAttestationRequest): Promise<WorkspaceAttestation> {
    if (!req || typeof req !== "object") {
      throw new TypeError("req must be a CreateAttestationRequest object");
    }
    return parseWorkspaceAttestation(
      await this.#request("POST", "/api/v1/attestations", { body: req }),
    );
  }

  public async listAttestations(opts?: AttestationListOptions): Promise<WorkspaceAttestation[]> {
    if (opts?.limit !== undefined) {
      validateLimit(opts.limit);
    }
    return parseWorkspaceAttestationList(
      await this.#request("GET", "/api/v1/attestations", {
        query: queryParams({
          run_id: opts?.runId?.trim(),
          request_id: opts?.requestId?.trim(),
          actor_id: opts?.actorId?.trim(),
          principal_id: opts?.principalId?.trim(),
          limit: opts?.limit,
        }),
      }),
    );
  }

  public async getAttestation(id: string): Promise<WorkspaceAttestation> {
    validateId(id, "id");
    return parseWorkspaceAttestation(
      await this.#request("GET", `/api/v1/attestations/${encodeResourceId(id)}`),
    );
  }

  // ---------------------------------------------------------------- Enterprise FinOps & Self-Service

  /**
   * Validates or applies per-principal budget adjustments. One request holds up
   * to 20,000 rows and 16 MiB. The API carries an accepted request out even if
   * the caller gives up. Send about 1,000 rows at a time, or raise `timeoutMs`,
   * and repeat a request that got no answer unchanged: the API applies an
   * `idempotency_key` once and answers a repeat with the first result. Until
   * there is one, a repeat gets 409 `BULK_ADJUSTMENT_PENDING`. After the
   * `retryAfterMs` of that error, a repeat finishes a request that a stopped
   * server left undone.
   */
  public async bulkBudgetAdjustments(
    budgetId: string,
    req: BulkAdjustmentRequest,
  ): Promise<BulkAdjustmentResponse> {
    validateId(budgetId, "budgetId");
    if (!req || typeof req !== "object" || Array.isArray(req)) {
      throw new TypeError("req must be a BulkAdjustmentRequest object");
    }
    return parseBulkAdjustmentResponse(
      await this.#request(
        "POST",
        `/api/v1/budgets/${encodeResourceId(budgetId)}/adjustments:bulk`,
        { body: req },
      ),
    );
  }

  public async getMyBudgets(): Promise<MeBudgetsResponse> {
    return parseMeBudgetsResponse(await this.#request("GET", "/api/v1/me/budgets"));
  }

  public async getMyUsage(options?: MyUsageOptions): Promise<MeUsageResponse> {
    if (options?.bucket !== undefined && !VALID_BUCKETS.has(options.bucket)) {
      throw new TypeError("bucket must be 'hour' or 'day'");
    }
    const mergeSources = pickAlias(options?.mergeSources, options?.merge_sources, "mergeSources");
    if (mergeSources !== undefined && typeof mergeSources !== "boolean") {
      throw new TypeError("mergeSources must be a boolean");
    }
    return parseMeUsageResponse(
      await this.#request("GET", "/api/v1/me/usage", {
        query: queryParams({
          principal_id: pickAlias(options?.principalId, options?.principal_id, "principalId"),
          since: options?.since,
          until: options?.until,
          bucket: options?.bucket,
          model_id: pickAlias(options?.modelId, options?.model_id, "modelId"),
          provider: options?.provider,
          billing_tier: pickAlias(options?.billingTier, options?.billing_tier, "billingTier"),
          workflow_loop: pickAlias(options?.workflowLoop, options?.workflow_loop, "workflowLoop"),
          source: options?.source,
          merge_sources: mergeSources,
        }),
      }),
    );
  }

  public async listMyTopUpRequests(
    options?: TopUpRequestListOptions,
  ): Promise<TopUpRequestList> {
    validateLimit(options?.limit);
    return parseTopUpRequestList(
      await this.#request("GET", "/api/v1/me/top-up-requests", {
        query: queryParams({
          principal_id: pickAlias(options?.principalId, options?.principal_id, "principalId"),
          status: options?.status,
          budget_id: pickAlias(options?.budgetId, options?.budget_id, "budgetId"),
          limit: options?.limit,
        }),
      }),
    );
  }

  public async createMyTopUpRequest(req: CreateTopUpRequestBody): Promise<TopUpRequest> {
    if (!req || typeof req !== "object" || Array.isArray(req)) {
      throw new TypeError("req must be a CreateTopUpRequestBody object");
    }
    return parseTopUpRequest(
      await this.#request("POST", "/api/v1/me/top-up-requests", { body: req }),
    );
  }

  public async listTopUpRequests(
    options?: TopUpRequestListOptions,
  ): Promise<TopUpRequestList> {
    validateLimit(options?.limit);
    return parseTopUpRequestList(
      await this.#request("GET", "/api/v1/top-up-requests", {
        query: queryParams({
          status: options?.status,
          principal_id: pickAlias(options?.principalId, options?.principal_id, "principalId"),
          budget_id: pickAlias(options?.budgetId, options?.budget_id, "budgetId"),
          limit: options?.limit,
        }),
      }),
    );
  }

  public async getTopUpRequest(id: string): Promise<TopUpRequest> {
    validateId(id, "id");
    return parseTopUpRequest(
      await this.#request("GET", `/api/v1/top-up-requests/${encodeResourceId(id)}`),
    );
  }

  public async decideTopUpRequest(
    id: string,
    req: DecideTopUpRequestBody,
  ): Promise<TopUpRequest> {
    validateId(id, "id");
    if (!req || typeof req !== "object" || Array.isArray(req)) {
      throw new TypeError("req must be a DecideTopUpRequestBody object");
    }
    return parseTopUpRequest(
      await this.#request("POST", `/api/v1/top-up-requests/${encodeResourceId(id)}/decide`, {
        body: req,
      }),
    );
  }

  public async exportUsage(
    filter?: UsageFilter,
    options?: UsageExportOptions,
  ): Promise<string> {
    const query = new URLSearchParams();
    applyUsageFilter(query, filter);
    if (options?.tags !== undefined) {
      for (const [key, value] of queryParams({ tags: options.tags })) {
        query.set(key, value);
      }
    }
    if (options?.format !== undefined) {
      if (typeof options.format !== "string" || !VALID_EXPORT_FORMATS.has(options.format)) {
        throw new TypeError("format must be 'csv' or 'jsonl'");
      }
      query.set("format", options.format);
    }
    if (options?.group !== undefined && options.group !== "") {
      if (typeof options.group !== "string") {
        throw new TypeError("group must be a string");
      }
      query.set("group", options.group);
    }
    const camelGroupBy = normalizeExportGroupList(options?.groupBy, "groupBy");
    const snakeGroupBy = normalizeExportGroupList(options?.group_by, "group_by");
    if (
      camelGroupBy !== undefined &&
      snakeGroupBy !== undefined &&
      (camelGroupBy.length !== snakeGroupBy.length ||
        camelGroupBy.some((entry, idx) => entry !== snakeGroupBy[idx]))
    ) {
      throw new TypeError("conflicting groupBy and group_by values");
    }
    const groupByList = camelGroupBy ?? snakeGroupBy;
    const byList = normalizeExportGroupList(options?.by, "by");
    if (
      groupByList !== undefined &&
      byList !== undefined &&
      (groupByList.length !== byList.length ||
        groupByList.some((entry, idx) => entry !== byList[idx]))
    ) {
      throw new TypeError("conflicting groupBy and by values");
    }
    if (groupByList !== undefined && groupByList.length > 0) {
      query.set("group_by", groupByList.join(","));
    }
    if (byList !== undefined && byList.length > 0) {
      query.set("by", byList.join(","));
    }
    if (options?.bucket !== undefined) {
      if (!VALID_BUCKETS.has(options.bucket)) {
        throw new TypeError("bucket must be 'hour' or 'day'");
      }
      query.set("bucket", options.bucket);
    }
    const mergeSources = pickAlias(options?.mergeSources, options?.merge_sources, "mergeSources");
    if (mergeSources !== undefined) {
      if (typeof mergeSources !== "boolean") {
        throw new TypeError("mergeSources must be a boolean");
      }
      query.set("merge_sources", String(mergeSources));
    }
    const includeZeroUsageSeats = pickAlias(
      options?.includeZeroUsageSeats,
      options?.include_zero_usage_seats,
      "includeZeroUsageSeats",
    );
    if (includeZeroUsageSeats !== undefined) {
      if (typeof includeZeroUsageSeats !== "boolean") {
        throw new TypeError("includeZeroUsageSeats must be a boolean");
      }
      query.set("include_zero_usage_seats", String(includeZeroUsageSeats));
    }
    const accept =
      options?.format === "jsonl"
        ? "application/x-ndjson, application/json;q=0.8"
        : options?.format === "csv"
          ? "text/csv, application/json;q=0.8"
          : "text/csv, application/x-ndjson, application/json;q=0.8";
    const text = await this.#request<string>("GET", "/api/v1/usage/export", {
      query,
      timeoutMs: options?.timeoutMs,
      signal: options?.signal,
      accept,
      decode: async (response) => response.text(),
    });
    return text ?? "";
  }

  public async recordUsageProductivity(req: ProductivityReportRequest): Promise<UsageRecord> {
    if (!req || typeof req !== "object" || Array.isArray(req)) {
      throw new TypeError("req must be a ProductivityReportRequest object");
    }
    return parseUsageRecord(
      await this.#request("POST", "/api/v1/usage/productivity", { body: req }),
    );
  }

  public async listContractDiscounts(): Promise<ContractDiscountRecord[]> {
    return parseContractDiscountList(await this.#request("GET", "/api/v1/usage/discounts"));
  }

  public async getContractDiscount(id: string): Promise<ContractDiscountRecord> {
    validateId(id, "id");
    return parseContractDiscountRecord(
      await this.#request("GET", `/api/v1/usage/discounts/${encodeResourceId(id)}`),
    );
  }

  public putContractDiscount(
    discount: ContractDiscount,
    revision?: Revision,
  ): Promise<ContractDiscountRecord>;
  public putContractDiscount(
    id: string,
    discount: ContractDiscount,
    revision?: Revision,
  ): Promise<ContractDiscountRecord>;
  public async putContractDiscount(
    idOrDiscount: string | ContractDiscount,
    discountOrRevision?: ContractDiscount | Revision,
    maybeRevision?: Revision,
  ): Promise<ContractDiscountRecord> {
    const id = typeof idOrDiscount === "string" ? idOrDiscount : idOrDiscount?.id;
    const discount =
      typeof idOrDiscount === "string" ? (discountOrRevision as ContractDiscount) : idOrDiscount;
    const revision: Revision =
      typeof idOrDiscount === "string"
        ? (maybeRevision ?? 0)
        : ((discountOrRevision as Revision | undefined) ?? 0);
    validateId(id, "id");
    if (!discount || typeof discount !== "object" || Array.isArray(discount)) {
      throw new TypeError("discount must be a ContractDiscount object");
    }
    validatePutRevision(revision);
    return parseContractDiscountRecord(
      await this.#request("PUT", `/api/v1/usage/discounts/${encodeResourceId(id)}`, {
        body: discount,
        headers: { "If-Match": revisionHeader(revision) },
      }),
    );
  }

  public async deleteContractDiscount(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/usage/discounts/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }

  public async listLicensedSeats(
    options?: LicensedSeatListOptions,
  ): Promise<LicensedSeatRecord[]> {
    if (options?.active !== undefined && typeof options.active !== "boolean") {
      throw new TypeError("active must be a boolean");
    }
    return parseLicensedSeatList(
      await this.#request(
        "GET",
        "/api/v1/usage/licensed-seats",
        options?.active !== undefined ? { query: queryParams({ active: options.active }) } : undefined,
      ),
    );
  }

  public async bulkPutLicensedSeats(
    req: BulkLicensedSeatsRequest,
  ): Promise<BulkLicensedSeatsResponse> {
    if (!req || typeof req !== "object" || Array.isArray(req)) {
      throw new TypeError("req must be a BulkLicensedSeatsRequest object");
    }
    return parseBulkLicensedSeatsResponse(
      await this.#request("PUT", "/api/v1/usage/licensed-seats", { body: req }),
    );
  }

  public async getLicensedSeat(id: string): Promise<LicensedSeatRecord> {
    validateId(id, "id");
    return parseLicensedSeatRecord(
      await this.#request("GET", `/api/v1/usage/licensed-seats/${encodeResourceId(id)}`),
    );
  }

  public async putLicensedSeat(
    id: string,
    seat: LicensedSeat,
    revision: Revision = 0,
  ): Promise<LicensedSeatRecord> {
    validateId(id, "id");
    if (!seat || typeof seat !== "object" || Array.isArray(seat)) {
      throw new TypeError("seat must be a LicensedSeat object");
    }
    validatePutRevision(revision);
    return parseLicensedSeatRecord(
      await this.#request("PUT", `/api/v1/usage/licensed-seats/${encodeResourceId(id)}`, {
        body: seat,
        headers: { "If-Match": revisionHeader(revision) },
      }),
    );
  }

  public async deleteLicensedSeat(id: string, revision: Revision): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/usage/licensed-seats/${encodeResourceId(id)}`, {
      headers: { "If-Match": revisionHeader(revision, true) },
      expectNoContent: true,
    });
  }
}
