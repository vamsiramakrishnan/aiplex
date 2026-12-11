import {
  asObject,
  decodeError,
  objectList,
  optBoolean,
  optObject,
  optString,
  parseUsageSummaryGroup,
  reqInt,
  reqRevision,
  reqString,
  type UsageSummaryGroup,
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

// ---------------------------------------------------------------- bulk budget adjustments

export type BulkAdjustmentRequest = components["schemas"]["BulkAdjustmentRequest"] & {
  [ext: string]: unknown;
};

export type BulkAdjustmentResponse = components["schemas"]["BulkAdjustmentResponse"] & {
  [ext: string]: unknown;
};

export function parseBulkAdjustmentResponse(value: unknown): BulkAdjustmentResponse {
  const ctx = "BulkAdjustmentResponse";
  const obj = asObject(value, ctx);
  reqString(obj, "id", ctx);
  reqString(obj, "budget_id", ctx);
  reqString(obj, "idempotency_key", ctx);
  reqString(obj, "request_sha256", ctx);
  reqString(obj, "created_at", ctx);
  reqInt(obj, "total", ctx);
  reqInt(obj, "applied", ctx);
  reqInt(obj, "failed", ctx);
  if (obj["results"] !== undefined && obj["results"] !== null) {
    objectList(obj, "results", ctx);
  }
  return obj as BulkAdjustmentResponse;
}

// ---------------------------------------------------------------- self-service /me budgets & usage

export type MeBudgetsResponse = components["schemas"]["MeBudgetsResponse"] & {
  [ext: string]: unknown;
};

export type MeUsageResponse = components["schemas"]["MeUsageResponse"] & {
  [ext: string]: unknown;
};

export interface MyUsageOptions {
  principalId?: string;
  principal_id?: string;
  since?: string;
  until?: string;
  bucket?: "hour" | "day" | string;
  modelId?: string;
  model_id?: string;
  provider?: string;
  billingTier?: string;
  billing_tier?: string;
  workflowLoop?: string;
  workflow_loop?: string;
  source?: string;
  mergeSources?: boolean;
  merge_sources?: boolean;
}

export function parseMeBudgetsResponse(value: unknown): MeBudgetsResponse {
  const ctx = "MeBudgetsResponse";
  const obj = asObject(value, ctx);
  reqString(obj, "principal_id", ctx);
  reqString(obj, "as_of", ctx);
  const budgets = obj["budgets"] === null ? [] : objectList(obj, "budgets", ctx);
  const summary = obj["summary"] === null ? [] : objectList(obj, "summary", ctx);
  return {
    ...obj,
    budgets,
    summary,
  } as MeBudgetsResponse;
}

export function parseMeUsageResponse(value: unknown): MeUsageResponse {
  const ctx = "MeUsageResponse";
  const obj = asObject(value, ctx);
  reqString(obj, "principal_id", ctx);
  reqString(obj, "bucket", ctx);
  reqInt(obj, "records_scanned", ctx);
  if (typeof obj["truncated"] !== "boolean") {
    throw decodeError(`${ctx}.truncated: expected boolean`);
  }
  const totalsObj = optObject(obj, "totals", ctx);
  if (!totalsObj) throw decodeError(`${ctx}.totals: expected object`);
  parseUsageSummaryGroup(totalsObj);
  const compObj = optObject(obj, "completeness", ctx);
  if (!compObj) throw decodeError(`${ctx}.completeness: expected object`);
  if (typeof compObj["complete"] !== "boolean") {
    throw decodeError(`${ctx}.completeness.complete: expected boolean`);
  }
  reqInt(compObj, "known_write_failures", `${ctx}.completeness`);
  const parseGroupField = (key: string) => {
    const raw = obj[key];
    if (raw === null) return [];
    const list = objectList(obj, key, ctx);
    list.forEach((item) => {
      const parsed: UsageSummaryGroup = parseUsageSummaryGroup(item);
      void parsed;
    });
    return list;
  };
  return {
    ...obj,
    by_model: parseGroupField("by_model"),
    by_billing_tier: parseGroupField("by_billing_tier"),
    by_workflow_loop: parseGroupField("by_workflow_loop"),
    by_window: parseGroupField("by_window"),
  } as MeUsageResponse;
}

// ---------------------------------------------------------------- top-up requests

export type TopUpRequest = components["schemas"]["TopUpRequest"] & {
  [ext: string]: unknown;
};

export type TopUpRequestList = components["schemas"]["TopUpRequestList"] & {
  [ext: string]: unknown;
};

export type CreateTopUpRequestBody = components["schemas"]["CreateTopUpRequestBody"] & {
  [ext: string]: unknown;
};

export type DecideTopUpRequestBody = components["schemas"]["DecideTopUpRequestBody"] & {
  [ext: string]: unknown;
};

export interface TopUpRequestListOptions {
  status?: string;
  principalId?: string;
  principal_id?: string;
  budgetId?: string;
  budget_id?: string;
  limit?: number;
}

export function parseTopUpRequest(value: unknown): TopUpRequest {
  const ctx = "TopUpRequest";
  const obj = asObject(value, ctx);
  reqString(obj, "id", ctx);
  reqString(obj, "tenant_id", ctx);
  reqString(obj, "budget_id", ctx);
  reqString(obj, "scope_key", ctx);
  reqString(obj, "principal_id", ctx);
  reqString(obj, "unit", ctx);
  reqString(obj, "requested_amount", ctx);
  reqString(obj, "justification", ctx);
  reqString(obj, "status", ctx);
  reqString(obj, "created_at", ctx);
  reqString(obj, "updated_at", ctx);
  reqString(obj, "expires_at", ctx);
  return obj as TopUpRequest;
}

export function parseTopUpRequestList(value: unknown): TopUpRequestList {
  const ctx = "TopUpRequestList";
  const obj = asObject(value, ctx);
  const rawList = obj["top_up_requests"];
  const items = rawList === null ? [] : objectList(obj, "top_up_requests", ctx).map(parseTopUpRequest);
  return {
    ...obj,
    top_up_requests: items,
  } as TopUpRequestList;
}

// ---------------------------------------------------------------- usage export & productivity

export interface UsageExportOptions {
  format?: "csv" | "jsonl" | string;
  group?: string;
  groupBy?: string | readonly string[];
  group_by?: string | readonly string[];
  by?: string | readonly string[];
  bucket?: "hour" | "day" | string;
  mergeSources?: boolean;
  merge_sources?: boolean;
  includeZeroUsageSeats?: boolean;
  include_zero_usage_seats?: boolean;
  tags?: Record<string, string>;
  timeoutMs?: number;
  signal?: AbortSignal;
}

export type ProductivityReportRequest = components["schemas"]["ProductivityReportRequest"] & {
  [ext: string]: unknown;
};

// ---------------------------------------------------------------- contract discounts

export type ContractDiscount = components["schemas"]["ContractDiscount"] & {
  [ext: string]: unknown;
};

export interface ContractDiscountRecord {
  id: string;
  tenantId: string | null;
  kind: string | null;
  revision: Revision;
  spec: ContractDiscount;
  raw: Record<string, unknown>;
}

export function parseContractDiscountRecord(value: unknown): ContractDiscountRecord {
  const ctx = "ContractDiscountRecord";
  const obj = asObject(value, ctx);
  const spec = optObject(obj, "spec", ctx);
  if (!spec) throw decodeError(`${ctx}.spec: expected object`);
  reqString(spec, "id", `${ctx}.spec`);
  reqString(spec, "effective_from", `${ctx}.spec`);
  reqString(spec, "discount_pct", `${ctx}.spec`);
  return {
    id: reqString(obj, "id", ctx),
    tenantId: optString(obj, "tenant_id", ctx),
    kind: optString(obj, "kind", ctx),
    revision: reqRevision(obj, "revision", ctx),
    spec: spec as ContractDiscount,
    raw: obj,
  };
}

export function parseContractDiscountList(value: unknown): ContractDiscountRecord[] {
  return parseNullableArray(value, "ContractDiscountList", parseContractDiscountRecord);
}

// ---------------------------------------------------------------- licensed seats

export type LicensedSeat = components["schemas"]["LicensedSeat"] & {
  [ext: string]: unknown;
};

export interface LicensedSeatRecord {
  id: string;
  tenantId: string | null;
  kind: string | null;
  revision: Revision;
  spec: LicensedSeat;
  raw: Record<string, unknown>;
}

export interface LicensedSeatListOptions {
  active?: boolean;
}

export type BulkLicensedSeatsRequest = components["schemas"]["BulkLicensedSeatsRequest"] & {
  [ext: string]: unknown;
};

export type BulkLicensedSeatsResponse = components["schemas"]["BulkLicensedSeatsResponse"] & {
  [ext: string]: unknown;
};

export function parseLicensedSeatRecord(value: unknown): LicensedSeatRecord {
  const ctx = "LicensedSeatRecord";
  const obj = asObject(value, ctx);
  const spec = optObject(obj, "spec", ctx);
  if (!spec) throw decodeError(`${ctx}.spec: expected object`);
  reqString(spec, "principal_id", `${ctx}.spec`);
  if (optBoolean(spec, "active", `${ctx}.spec`) === null) {
    throw decodeError(`${ctx}.spec.active: expected boolean`);
  }
  return {
    id: reqString(obj, "id", ctx),
    tenantId: optString(obj, "tenant_id", ctx),
    kind: optString(obj, "kind", ctx),
    revision: reqRevision(obj, "revision", ctx),
    spec: spec as LicensedSeat,
    raw: obj,
  };
}

export function parseLicensedSeatList(value: unknown): LicensedSeatRecord[] {
  return parseNullableArray(value, "LicensedSeatList", parseLicensedSeatRecord);
}

export function parseBulkLicensedSeatsResponse(value: unknown): BulkLicensedSeatsResponse {
  const ctx = "BulkLicensedSeatsResponse";
  const obj = asObject(value, ctx);
  reqInt(obj, "total", ctx);
  reqInt(obj, "created", ctx);
  reqInt(obj, "updated", ctx);
  reqInt(obj, "failed", ctx);
  if (obj["errors"] !== undefined && obj["errors"] !== null) {
    objectList(obj, "errors", ctx);
  }
  return obj as BulkLicensedSeatsResponse;
}
