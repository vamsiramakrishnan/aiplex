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
  reqInt,
  reqRevision,
  reqString,
  stringList,
  stringMap,
} from "./models.js";
import { encodeResourceId, type Revision } from "./transport.js";

function optFloatList(
  obj: Record<string, unknown>,
  key: string,
  context: string,
): number[] | null {
  const val = obj[key];
  if (val === undefined || val === null) {
    return null;
  }
  if (!Array.isArray(val)) {
    throw decodeError(`${context}.${key}: expected number array`);
  }
  const out: number[] = [];
  for (let i = 0; i < val.length; i++) {
    const item = val[i];
    if (typeof item !== "number" || !Number.isFinite(item)) {
      throw decodeError(`${context}.${key}[${i}]: expected finite number`);
    }
    out.push(item);
  }
  return out;
}

function parseArrayResponse<T>(
  value: unknown,
  envelopeKey: string,
  context: string,
  parseItem: (item: unknown) => T,
): T[] {
  const obj = asObject(value, context);
  const items = obj[envelopeKey];
  if (items === undefined || items === null) {
    return [];
  }
  if (!Array.isArray(items)) {
    throw decodeError(`${context}.${envelopeKey}: expected array`);
  }
  return items.map(parseItem);
}

/**
 * Validates and encodes a MemPlex entry key path while preserving hierarchical `/` separators.
 */
export function encodeMemoryKeyPath(key: string): string {
  if (
    typeof key !== "string" ||
    key === "" ||
    key.startsWith("/") ||
    key.endsWith("/") ||
    /[\\\u0000-\u001f\u007f]/.test(key)
  ) {
    throw new TypeError("memory key must be a non-empty relative path without traversal or control characters");
  }
  return key.split("/").map((part) => {
    if (part === "" || part === "." || part === "..") {
      throw new TypeError("memory key contains invalid or traversal path segment");
    }
    return encodeResourceId(part);
  }).join("/");
}

/** Formats key/value tag filters as `k1=v1,k2=v2` expected by MemPlex list endpoints. */
export function formatMemoryTagsQuery(tags: Record<string, string> | undefined): string | undefined {
  if (!tags) {
    return undefined;
  }
  const keys = Object.keys(tags).sort();
  if (keys.length === 0) {
    return undefined;
  }
  const pairs: string[] = [];
  for (const key of keys) {
    const val = tags[key];
    if (key.trim() === "" || typeof val !== "string" || val.trim() === "") {
      throw new TypeError("memory tag filter keys and values must be non-empty strings");
    }
    pairs.push(`${key.trim()}=${val.trim()}`);
  }
  return pairs.join(",");
}

// ---------------------------------------------------------------- Audit checkpoints

export interface AuditCheckpoint {
  tenantId: string;
  keyId: string;
  algorithm: string;
  chainSeq: Revision;
  headHash: string;
  publicKeyPem: string;
  eventCount: Revision;
  generatedAt: string;
  signature: string;
  raw: Record<string, unknown>;
}

export function parseAuditCheckpoint(value: unknown): AuditCheckpoint {
  const ctx = "AuditCheckpoint";
  const obj = asObject(value, ctx);
  return {
    tenantId: reqString(obj, "tenant_id", ctx),
    keyId: optString(obj, "key_id", ctx) ?? "",
    algorithm: optString(obj, "algorithm", ctx) ?? "",
    chainSeq: optRevision(obj, "chain_seq", ctx) ?? 0,
    headHash: optString(obj, "head_hash", ctx) ?? "",
    publicKeyPem: optString(obj, "public_key_pem", ctx) ?? "",
    eventCount: optRevision(obj, "event_count", ctx) ?? 0,
    generatedAt: optString(obj, "generated_at", ctx) ?? "",
    signature: optString(obj, "signature", ctx) ?? "",
    raw: obj,
  };
}

// ---------------------------------------------------------------- JIT Step-Up Approvals

export interface ApproverRequirement {
  policyId: string | null;
  ruleId: string | null;
  approverRoles: string[];
  approverGroups: string[];
}

export interface ApprovalRequest {
  id: string;
  tenantId: string;
  canonicalUri: string;
  plane: string;
  resourceId: string | null;
  action: string | null;
  argsDigest: string | null;
  principalId: string | null;
  actorId: string | null;
  accessPointId: string | null;
  policyId: string | null;
  ruleId: string | null;
  policyContextHash: string | null;
  approverRoles: string[];
  approverGroups: string[];
  approverRequirements: ApproverRequirement[];
  requireJustification: boolean;
  justification: string | null;
  status: string;
  createdAt: string | null;
  expiresAt: string | null;
  grantTtlSeconds: number;
  grantExpiresAt: string | null;
  maxUses: number;
  useCount: number;
  decidedBy: string | null;
  decidedAt: string | null;
  decisionReason: string | null;
  requestId: string | null;
  revision: Revision | null;
  raw: Record<string, unknown>;
}

export interface ApprovalListOptions {
  status?: string;
  principalId?: string;
  plane?: string;
  limit?: number;
}

function parseApproverRequirement(
  obj: Record<string, unknown>,
  context: string,
): ApproverRequirement {
  return {
    policyId: optString(obj, "policy_id", context),
    ruleId: optString(obj, "rule_id", context),
    approverRoles: stringList(obj, "approver_roles", context),
    approverGroups: stringList(obj, "approver_groups", context),
  };
}

export function parseApprovalRequest(value: unknown): ApprovalRequest {
  const ctx = "ApprovalRequest";
  const obj = asObject(value, ctx);
  return {
    id: reqString(obj, "id", ctx),
    tenantId: reqString(obj, "tenant_id", ctx),
    canonicalUri: optString(obj, "canonical_uri", ctx) ?? "",
    plane: optString(obj, "plane", ctx) ?? "",
    resourceId: optString(obj, "resource_id", ctx),
    action: optString(obj, "action", ctx),
    argsDigest: optString(obj, "args_digest", ctx),
    principalId: optString(obj, "principal_id", ctx),
    actorId: optString(obj, "actor_id", ctx),
    accessPointId: optString(obj, "access_point_id", ctx),
    policyId: optString(obj, "policy_id", ctx),
    ruleId: optString(obj, "rule_id", ctx),
    policyContextHash: optString(obj, "policy_context_hash", ctx),
    approverRoles: stringList(obj, "approver_roles", ctx),
    approverGroups: stringList(obj, "approver_groups", ctx),
    approverRequirements: objectList(obj, "approver_requirements", ctx).map((item, i) =>
      parseApproverRequirement(item, `${ctx}.approver_requirements[${i}]`),
    ),
    requireJustification: optBoolean(obj, "require_justification", ctx) ?? false,
    justification: optString(obj, "justification", ctx),
    status: reqString(obj, "status", ctx),
    createdAt: optString(obj, "created_at", ctx),
    expiresAt: optString(obj, "expires_at", ctx),
    grantTtlSeconds: optInt(obj, "grant_ttl_seconds", ctx) ?? 0,
    grantExpiresAt: optString(obj, "grant_expires_at", ctx),
    maxUses: optInt(obj, "max_uses", ctx) ?? 0,
    useCount: optInt(obj, "use_count", ctx) ?? 0,
    decidedBy: optString(obj, "decided_by", ctx),
    decidedAt: optString(obj, "decided_at", ctx),
    decisionReason: optString(obj, "decision_reason", ctx),
    requestId: optString(obj, "request_id", ctx),
    revision: optRevision(obj, "revision", ctx),
    raw: obj,
  };
}

export function parseApprovalList(value: unknown): ApprovalRequest[] {
  return parseArrayResponse(value, "approvals", "ApprovalListResponse", parseApprovalRequest);
}

// ---------------------------------------------------------------- MemPlex namespaces & entries

export interface MemoryOwner {
  principal_id?: string;
  group?: string;
  agent_id?: string;
  [ext: string]: unknown;
}

export interface MemoryGrant {
  id?: string;
  subject_kind: string;
  subject: string;
  verbs: string[];
  pinned_version?: string;
  pinned_digest?: string;
  min_trust_tier?: string;
  expires_at?: string;
  granted_by?: string;
  granted_at?: string;
  [ext: string]: unknown;
}

export interface MemoryLineageRef {
  resource_kind: string;
  resource_id: string;
  version?: string;
  digest?: string;
  owner_principal_id?: string;
  [ext: string]: unknown;
}

export interface MemoryProvenance {
  created_by_principal_id?: string;
  created_by_agent_id?: string;
  created_by_caller_kind?: string;
  created_at?: string;
  forked_from?: MemoryLineageRef | null;
  [ext: string]: unknown;
}

export interface MemoryNamespace {
  id: string;
  tenantId: string | null;
  displayName: string | null;
  description: string | null;
  visibility: string;
  owner: MemoryOwner;
  grants: MemoryGrant[];
  provenance: MemoryProvenance | null;
  maxEntries: number;
  maxValueBytes: number;
  defaultTtlSeconds: number | null;
  maxTtlSeconds: number;
  tags: Record<string, string>;
  enableHooks: boolean | null;
  revision: Revision;
  createdAt: string | null;
  updatedAt: string | null;
  raw: Record<string, unknown>;
}

export interface CreateMemoryNamespaceRequest {
  id: string;
  display_name?: string;
  description?: string;
  visibility?: string;
  owner?: MemoryOwner;
  grants?: MemoryGrant[];
  max_entries?: number;
  max_value_bytes?: number;
  default_ttl_seconds?: number;
  max_ttl_seconds?: number;
  tags?: Record<string, string>;
  enable_hooks?: boolean;
  [ext: string]: unknown;
}

export interface UpdateMemoryNamespaceRequest {
  display_name?: string;
  description?: string;
  max_entries?: number;
  max_value_bytes?: number;
  default_ttl_seconds?: number;
  max_ttl_seconds?: number;
  tags?: Record<string, string>;
  clear_tags?: boolean;
  enable_hooks?: boolean;
  expected_revision?: Revision;
  [ext: string]: unknown;
}

export interface UpdateMemorySharesRequest {
  expected_revision?: Revision;
  visibility: string;
  grants?: MemoryGrant[];
  owner?: MemoryOwner;
  [ext: string]: unknown;
}

export interface ListMemoryNamespacesOptions {
  ownerPrincipalId?: string;
  ownerGroup?: string;
  visibility?: string;
  tags?: Record<string, string>;
  q?: string;
}

export interface MemoryEntry {
  tenantId: string | null;
  namespace: string;
  key: string;
  value: unknown;
  text: string | null;
  tags: Record<string, string>;
  embedding: number[] | null;
  contentDigest: string | null;
  writtenByPrincipal: string | null;
  writtenByActor: string | null;
  writtenByKind: string | null;
  sourceRequestId: string | null;
  createdAt: string | null;
  updatedAt: string | null;
  expiresAt: string | null;
  revision: Revision;
  raw: Record<string, unknown>;
}

export interface MemoryEntriesPage {
  entries: MemoryEntry[];
  nextCursor: string | null;
  raw: Record<string, unknown>;
}

export interface ListMemoryEntriesOptions {
  prefix?: string;
  tag?: string;
  tags?: Record<string, string>;
  limit?: number;
  cursor?: string;
}

export interface PutMemoryEntryRequest {
  value?: unknown;
  text?: string;
  tags?: Record<string, string>;
  embedding?: number[];
  ttl_seconds?: number;
  expires_at?: string;
  expected_revision?: Revision;
  [ext: string]: unknown;
}

export interface SearchMemoryRequest {
  query?: string;
  query_embedding?: number[];
  prefix?: string;
  tag?: string;
  tags?: Record<string, string>;
  limit?: number;
  [ext: string]: unknown;
}

export interface MemorySearchResult {
  score: number;
  entry: MemoryEntry;
  raw: Record<string, unknown>;
}

export function parseMemoryNamespace(value: unknown): MemoryNamespace {
  const ctx = "MemoryNamespace";
  const obj = asObject(value, ctx);
  return {
    id: reqString(obj, "id", ctx),
    tenantId: optString(obj, "tenant_id", ctx),
    displayName: optString(obj, "display_name", ctx),
    description: optString(obj, "description", ctx),
    visibility: reqString(obj, "visibility", ctx),
    owner: (optObject(obj, "owner", ctx) ?? {}) as MemoryOwner,
    grants: objectList(obj, "grants", ctx) as MemoryGrant[],
    provenance: optObject(obj, "provenance", ctx) as MemoryProvenance | null,
    maxEntries: optInt(obj, "max_entries", ctx) ?? 0,
    maxValueBytes: optInt(obj, "max_value_bytes", ctx) ?? 0,
    defaultTtlSeconds: optInt(obj, "default_ttl_seconds", ctx),
    maxTtlSeconds: optInt(obj, "max_ttl_seconds", ctx) ?? 0,
    tags: stringMap(obj, "tags", ctx),
    enableHooks: optBoolean(obj, "enable_hooks", ctx),
    revision: optRevision(obj, "revision", ctx) ?? 0,
    createdAt: optString(obj, "created_at", ctx),
    updatedAt: optString(obj, "updated_at", ctx),
    raw: obj,
  };
}

export function parseMemoryNamespaceList(value: unknown): MemoryNamespace[] {
  return parseArrayResponse(value, "namespaces", "MemoryNamespaceListResponse", parseMemoryNamespace);
}

export function parseMemoryEntry(value: unknown): MemoryEntry {
  const ctx = "MemoryEntry";
  const obj = asObject(value, ctx);
  return {
    tenantId: optString(obj, "tenant_id", ctx),
    namespace: optString(obj, "namespace", ctx) ?? "",
    key: reqString(obj, "key", ctx),
    value: obj["value"] ?? null,
    text: optString(obj, "text", ctx),
    tags: stringMap(obj, "tags", ctx),
    embedding: optFloatList(obj, "embedding", ctx),
    contentDigest: optString(obj, "content_digest", ctx),
    writtenByPrincipal: optString(obj, "written_by_principal", ctx),
    writtenByActor: optString(obj, "written_by_actor", ctx),
    writtenByKind: optString(obj, "written_by_kind", ctx),
    sourceRequestId: optString(obj, "source_request_id", ctx),
    createdAt: optString(obj, "created_at", ctx),
    updatedAt: optString(obj, "updated_at", ctx),
    expiresAt: optString(obj, "expires_at", ctx),
    revision: optRevision(obj, "revision", ctx) ?? 0,
    raw: obj,
  };
}

export function parseMemoryEntriesPage(value: unknown): MemoryEntriesPage {
  const ctx = "MemoryEntriesPage";
  const obj = asObject(value, ctx);
  return {
    entries: parseArrayResponse(obj, "entries", ctx, parseMemoryEntry),
    nextCursor: optString(obj, "next_cursor", ctx),
    raw: obj,
  };
}

export function parseMemorySearchResults(value: unknown): MemorySearchResult[] {
  const ctx = "SearchMemoryResponse";
  return parseArrayResponse(value, "results", ctx, (item) => {
    const obj = asObject(item, `${ctx}.item`);
    const score = optNumber(obj, "score", `${ctx}.item`);
    if (score === null) {
      throw decodeError(`${ctx}.item.score: expected number`);
    }
    const entryObj = optObject(obj, "entry", `${ctx}.item`);
    if (!entryObj) {
      throw decodeError(`${ctx}.item.entry: expected object`);
    }
    return {
      score,
      entry: parseMemoryEntry(entryObj),
      raw: obj,
    };
  });
}

// ---------------------------------------------------------------- Workspace snapshot attestations

export interface WorkspaceSnapshot {
  beforeTreeHash: string | null;
  afterTreeHash: string | null;
  diffDigest: string | null;
  snapshotId: string | null;
  parentSnapshotId: string | null;
  /** Omitted file counts remain null rather than coalescing to 0. */
  changedFiles: number | null;
  addedFiles: number | null;
  modifiedFiles: number | null;
  deletedFiles: number | null;
  raw: Record<string, unknown>;
}

export interface SandboxPosture {
  runtime: string;
  isolationLevel: string;
  networkPolicy: string;
  /** Omitted boolean posture flags remain null rather than coalescing to false. */
  seccompEnforced: boolean | null;
  readOnlyBase: boolean | null;
  raw: Record<string, unknown>;
}

export interface WorkspaceAttestation {
  id: string;
  tenantId: string;
  runId: string | null;
  requestId: string | null;
  accessPointId: string | null;
  canonicalUri: string | null;
  principalId: string | null;
  actorId: string | null;
  workspace: WorkspaceSnapshot;
  sandbox: SandboxPosture;
  runnerKeyId: string | null;
  runnerPublicKeyPem: string | null;
  runnerSignature: string | null;
  signatureStatus: string;
  attestationHash: string | null;
  createdAt: string | null;
  revision: Revision | null;
  raw: Record<string, unknown>;
}

export interface CreateAttestationRequest {
  id?: string;
  run_id?: string;
  request_id?: string;
  access_point_id?: string;
  canonical_uri?: string;
  workspace: {
    before_tree_hash?: string;
    after_tree_hash?: string;
    diff_digest?: string;
    snapshot_id?: string;
    parent_snapshot_id?: string;
    changed_files?: number | null;
    added_files?: number | null;
    modified_files?: number | null;
    deleted_files?: number | null;
    [ext: string]: unknown;
  };
  sandbox: {
    runtime?: string;
    isolation_level?: string;
    network_policy?: string;
    seccomp_enforced?: boolean | null;
    read_only_base?: boolean | null;
    [ext: string]: unknown;
  };
  runner_key_id?: string;
  runner_public_key_pem?: string;
  runner_signature?: string;
  [ext: string]: unknown;
}

export interface AttestationListOptions {
  runId?: string;
  requestId?: string;
  actorId?: string;
  principalId?: string;
  limit?: number;
}

export function parseWorkspaceSnapshot(value: unknown, ctx = "WorkspaceSnapshot"): WorkspaceSnapshot {
  const obj = asObject(value, ctx);
  return {
    beforeTreeHash: optString(obj, "before_tree_hash", ctx),
    afterTreeHash: optString(obj, "after_tree_hash", ctx),
    diffDigest: optString(obj, "diff_digest", ctx),
    snapshotId: optString(obj, "snapshot_id", ctx),
    parentSnapshotId: optString(obj, "parent_snapshot_id", ctx),
    changedFiles: optInt(obj, "changed_files", ctx),
    addedFiles: optInt(obj, "added_files", ctx),
    modifiedFiles: optInt(obj, "modified_files", ctx),
    deletedFiles: optInt(obj, "deleted_files", ctx),
    raw: obj,
  };
}

export function parseSandboxPosture(value: unknown, ctx = "SandboxPosture"): SandboxPosture {
  const obj = asObject(value, ctx);
  return {
    runtime: optString(obj, "runtime", ctx) ?? "unknown",
    isolationLevel: optString(obj, "isolation_level", ctx) ?? "unknown",
    networkPolicy: optString(obj, "network_policy", ctx) ?? "unknown",
    seccompEnforced: optBoolean(obj, "seccomp_enforced", ctx),
    readOnlyBase: optBoolean(obj, "read_only_base", ctx),
    raw: obj,
  };
}

export function parseWorkspaceAttestation(value: unknown): WorkspaceAttestation {
  const ctx = "WorkspaceAttestation";
  const obj = asObject(value, ctx);
  const ws = optObject(obj, "workspace", ctx) ?? {};
  const sb = optObject(obj, "sandbox", ctx) ?? {};
  return {
    id: reqString(obj, "id", ctx),
    tenantId: reqString(obj, "tenant_id", ctx),
    runId: optString(obj, "run_id", ctx),
    requestId: optString(obj, "request_id", ctx),
    accessPointId: optString(obj, "access_point_id", ctx),
    canonicalUri: optString(obj, "canonical_uri", ctx),
    principalId: optString(obj, "principal_id", ctx),
    actorId: optString(obj, "actor_id", ctx),
    workspace: parseWorkspaceSnapshot(ws, `${ctx}.workspace`),
    sandbox: parseSandboxPosture(sb, `${ctx}.sandbox`),
    runnerKeyId: optString(obj, "runner_key_id", ctx),
    runnerPublicKeyPem: optString(obj, "runner_public_key_pem", ctx),
    runnerSignature: optString(obj, "runner_signature", ctx),
    signatureStatus: reqString(obj, "signature_status", ctx),
    attestationHash: optString(obj, "attestation_hash", ctx),
    createdAt: optString(obj, "created_at", ctx),
    revision: optRevision(obj, "revision", ctx),
    raw: obj,
  };
}

export function parseWorkspaceAttestationList(value: unknown): WorkspaceAttestation[] {
  return parseArrayResponse(value, "attestations", "AttestationListResponse", parseWorkspaceAttestation);
}
