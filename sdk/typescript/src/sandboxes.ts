import { asObject, decodeError, optRevision, optString, reqRevision, reqString, stringList } from "./models.js";
import type { Revision } from "./transport.js";
import type { components } from "./wire.js";

// JSON int64 values above Number.MAX_SAFE_INTEGER arrive as bigint.
type SandboxNumbers<T> = {
  [K in keyof T]: number extends T[K] ? T[K] | bigint : T[K]
};
type WireRequest = components["schemas"]["SandboxRequest"];
type WireLease = components["schemas"]["SandboxLease"];
export type SandboxPolicy = SandboxNumbers<components["schemas"]["SandboxPolicy"]>;
export type SandboxReceipt = SandboxNumbers<NonNullable<WireRequest["receipt"]>>;
export type SandboxRequest = SandboxNumbers<Omit<WireRequest, "receipt">> & {
  receipt?: SandboxReceipt | null;
};
export type SandboxLease = SandboxNumbers<Omit<WireLease, "receipt" | "unknown_receipt">> & {
  receipt?: SandboxReceipt | null;
  unknown_receipt?: SandboxReceipt | null;
};
export type SandboxLeaseList = { leases: SandboxLease[] };

export function parseSandboxPolicy(value: unknown): SandboxPolicy & { revision: Revision } {
  const ctx = "SandboxPolicy";
  const obj = asObject(value, ctx);
  const revision = reqRevision(obj, "revision", ctx);
  for (const key of ["max_concurrent", "max_cpu_millis", "max_memory_mib", "max_lifetime_seconds"]) {
    reqRevision(obj, key, ctx);
  }
  optRevision(obj, "max_per_actor", ctx);
  optRevision(obj, "max_storage_mib", ctx);
  if (!Array.isArray(obj.providers)) throw decodeError("SandboxPolicy.providers: expected array");
  for (const key of ["providers", "image_digests", "egress_digests"]) stringList(obj, key, ctx);
  return { ...obj, revision } as SandboxPolicy & { revision: Revision };
}

export function parseSandboxLease(value: unknown): SandboxLease {
  const ctx = "SandboxLease";
  const obj = asObject(value, ctx);
  for (const key of ["actor", "state", "reserved_at", "expires_at"]) reqString(obj, key, ctx);
  reqRevision(obj, "policy_revision", ctx);
  for (const key of ["generation", "parent_generation", "cpu_millis", "memory_mib", "storage_mib",
    "lifetime_seconds", "wall_seconds"]) {
    optRevision(obj, key, ctx);
  }
  for (const key of ["attempt_id", "parent_id", "provider", "image_digest", "egress_digest",
    "id", "runtime_id", "activated_at", "settled_at"]) optString(obj, key, ctx);
  for (const key of ["receipt", "unknown_receipt"]) {
    if (obj[key] == null) continue;
    const receipt = asObject(obj[key], key);
    reqString(receipt, "id", key);
    reqString(receipt, "outcome", key);
    optString(receipt, "runtime_id", key);
    optRevision(receipt, "cpu_millis_seconds", key);
    optRevision(receipt, "storage_bytes_seconds", key);
  }
  return obj as SandboxLease;
}

export function parseSandboxLeaseList(value: unknown): SandboxLeaseList {
  const { leases } = asObject(value, "SandboxLeaseList");
  if (!Array.isArray(leases)) throw decodeError("SandboxLeaseList.leases: expected array");
  return { leases: leases.map(parseSandboxLease) };
}
