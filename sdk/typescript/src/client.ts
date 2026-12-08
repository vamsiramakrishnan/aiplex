import { assertCanonicalSpecification } from './wire-guards.js';
import { AiplexError } from "./errors.js";
import { encodeResourceId, httpRequest, HTTPError, queryParams, revisionHeader } from "./transport.js";
import type { CapabilityList, RequestExplanation, InspectionCoverage, InspectionPreview, InspectionTarget } from "./wire.js";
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
  type OverviewSubject,
  type OverviewSubjectDetail,
  type OverviewSubjectPage,
  type ToolConnection,
  type UsageRecord,
  type UsageRecordPage,
  type UsageSummary,
  type Whoami,
  parseCapabilityList,
  parseAccessPointRecord,
  parseConnectConfig,
  parseList,
  parseModelPriceRecord,
  parseModelSurface,
  parseOverviewAccessPointDetail,
  parseOverviewAccessPointPage,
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
} from "./admin.js";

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

function validatePutRevision(revision: number): void { revisionHeader(revision); }
function validateDeleteRevision(revision: number): void { revisionHeader(revision, true); }

function validateSubjectKind(kind: string): void {
  if (typeof kind !== "string" || !VALID_SUBJECT_KINDS.has(kind)) {
    throw new TypeError("kind must be one of 'agent', 'user', or 'client'");
  }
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
      timeoutMs <= 0
    ) {
      throw new TypeError("timeoutMs must be a positive number");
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

  async #request(method: string, path: string, options?: {
    query?: URLSearchParams; body?: unknown; headers?: Record<string, string>; expectNoContent?: boolean;
  }): Promise<unknown> {
    const query = options?.query?.toString();
    const url = `${this.#baseUrl}${path}${query ? `?${query}` : ""}`;
    try {
      return await httpRequest(url, {
        method, token: this.#token, timeoutMs: this.#timeoutMs, fetch: this.#fetch, signal: this.#signal,
        json: options?.body, headers: { Accept: "application/json", "User-Agent": USER_AGENT, ...options?.headers },
      }, options?.expectNoContent ? async () => undefined : undefined);
    } catch (error) {
      if (error instanceof HTTPError) {
        const details = error.details !== null && typeof error.details === "object" && !Array.isArray(error.details) ? error.details as Record<string, unknown> : null;
        throw new AiplexError({ statusCode: error.status, code: error.code, message: error.message, details, requestId: error.requestId, traceId: error.traceId, attemptId: error.attemptId, etag: error.etag, retryAfterMs: error.retryAfterMs });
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
  public async getBudgetStatus(id: string): Promise<BudgetStatus> {
    validateId(id, "id");
    const data = await this.#request("GET", `/api/v1/budgets/${encodeResourceId(id)}/status`);
    return parseBudgetStatus(data);
  }

  public async getAccessPoint(id: string): Promise<AccessPointRecord> {
    validateId(id, "id");
    const data = await this.#request(
      "GET",
      `/api/v1/access-points/${encodeResourceId(id)}`,
    );
    return parseAccessPointRecord(data);
  }

  /**
   * Creates (when `revision` is 0 or omitted) or replaces an access point.
   */
  public async putAccessPoint(
    spec: AccessPointSpec,
    revision = 0,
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
        headers: { "If-Match": String(revision) },
      },
    );
    return parseAccessPointRecord(data);
  }

  /**
   * Deletes an access point at the specified positive revision.
   */
  public async deleteAccessPoint(id: string, revision: number): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request(
      "DELETE",
      `/api/v1/access-points/${encodeResourceId(id)}`,
      {
        headers: { "If-Match": String(revision) },
        expectNoContent: true,
      },
    );
  }

  /**
   * Renders client connection configuration for an access point.
   */
  public async connectAccessPoint(
    id: string,
    client?: string,
  ): Promise<ConnectConfig> {
    validateId(id, "id");
    const query = new URLSearchParams();
    if (client !== undefined && client !== null && client !== "") {
      query.set("client", client);
    }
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
    revision = 0,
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
        headers: { "If-Match": String(revision) },
      },
    );
    return parseModelPriceRecord(data);
  }

  /**
   * Deletes a model price record at the specified positive revision.
   */
  public async deletePrice(id: string, revision: number): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request(
      "DELETE",
      `/api/v1/usage/prices/${encodeResourceId(id)}`,
      {
        headers: { "If-Match": String(revision) },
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
   * Gets one budget definition with its current revision (operators only).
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
  public async putBudget(spec: BudgetSpec, revision = 0): Promise<BudgetRecord> {
    if (!spec || typeof spec !== "object") {
      throw new TypeError("spec must be a BudgetSpec object");
    }
    validateId(spec.id, "spec.id");
    assertCanonicalSpecification('Budget', spec);
    validatePutRevision(revision);
    const data = await this.#request("PUT", `/api/v1/budgets/${encodeResourceId(spec.id)}`, {
      body: spec,
      headers: { "If-Match": String(revision) },
    });
    return parseBudgetRecord(data);
  }

  /**
   * Deletes a budget at the specified positive revision (administrators only).
   * Counters stay in the quota store until their windows end.
   */
  public async deleteBudget(id: string, revision: number): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/budgets/${encodeResourceId(id)}`, {
      headers: { "If-Match": String(revision) },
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
    revision = 0,
  ): Promise<ModelSurface> {
    validateId(id, "id");
    if (!spec || typeof spec !== "object") {
      throw new TypeError("spec must be a ModelSurfaceSpec object");
    }
    validatePutRevision(revision);
    const data = await this.#request("PUT", `/api/v1/llm/surfaces/${encodeResourceId(id)}`, {
      body: spec,
      headers: { "If-Match": String(revision) },
    });
    return parseModelSurface(data);
  }

  /**
   * Deletes a model surface at the specified positive revision.
   */
  public async deleteModelSurface(id: string, revision: number): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/llm/surfaces/${encodeResourceId(id)}`, {
      headers: { "If-Match": String(revision) },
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
    revision = 0,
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
      headers: { "If-Match": String(revision) },
    });
    return parseToolConnection(data);
  }

  /**
   * Deletes a tool connection at the specified positive revision.
   */
  public async deleteToolConnection(id: string, revision: number): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/mcp/connections/${encodeResourceId(id)}`, {
      headers: { "If-Match": String(revision) },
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
  public async putHookPolicy(policy: HookPolicySpec, revision = 0): Promise<HookPolicyRecord> {
    if (!policy || typeof policy !== "object") {
      throw new TypeError("policy must be a HookPolicySpec object");
    }
    validateId(policy.id, "policy.id");
    validatePutRevision(revision);
    const data = await this.#request(
      "PUT",
      `/api/v1/hooks/policies/${encodeResourceId(policy.id)}`,
      { body: policy, headers: { "If-Match": String(revision) } },
    );
    return parseHookPolicyRecord(data);
  }

  /**
   * Deletes a hook policy at the specified positive revision.
   */
  public async deleteHookPolicy(id: string, revision: number): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/hooks/policies/${encodeResourceId(id)}`, {
      headers: { "If-Match": String(revision) },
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
   * Lists the tenant's access policies with their revisions (operators only).
   */
  public async listPolicies(): Promise<AccessPolicyRecord[]> {
    const data = await this.#request("GET", "/api/v1/policies/");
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
  public async listPoliciesPage(limit = 100, cursor?: string): Promise<AccessPolicyRecordPage> {
    validateLimit(limit);
    const data = await this.#request("GET", "/api/v1/policies/", {
      query: queryParams({ limit, cursor }),
    });
    return parseAccessPolicyRecordPage(data);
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
  public async putPolicy(spec: AccessPolicy, revision = 0): Promise<AccessPolicyRecord> {
    if (!spec || typeof spec !== "object" || Array.isArray(spec)) {
      throw new TypeError("spec must be an AccessPolicy object");
    }
    validateId(spec.id, "spec.id");
    assertCanonicalAccessPolicy(spec, "AccessPolicy");
    validatePutRevision(revision);
    const data = await this.#request("PUT", `/api/v1/policies/${encodeResourceId(spec.id)}`, {
      body: spec,
      headers: { "If-Match": String(revision) },
    });
    return parseAccessPolicyRecord(data);
  }

  /**
   * Deletes an access policy at the specified positive revision (operators only).
   */
  public async deletePolicy(id: string, revision: number): Promise<void> {
    validateId(id, "id");
    validateDeleteRevision(revision);
    await this.#request("DELETE", `/api/v1/policies/${encodeResourceId(id)}`, {
      headers: { "If-Match": String(revision) },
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
}
