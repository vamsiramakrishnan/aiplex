import { describe, expect, it, vi } from "vitest";
import {
  AiplexClient,
  encodeMemoryKeyPath,
  parseAccessPointSpec,
  toWireAccessPointSpec,
} from "../src/index.js";

describe("trust ledger, JIT approvals, MemPlex, and workspace attestations", () => {
  it("round-trips AccessPointSpec.memoryNamespaces", () => {
    const ap = parseAccessPointSpec({
      id: "team-ap",
      models: [{ name: "gpt-4o", surface_ref: "openai", native_model: "gpt-4o" }],
      memory_namespaces: ["dev-team-notes", "incident-runbooks"],
    });
    expect(ap.memoryNamespaces).toEqual(["dev-team-notes", "incident-runbooks"]);
    const wire = toWireAccessPointSpec(ap);
    expect(wire["memory_namespaces"]).toEqual(["dev-team-notes", "incident-runbooks"]);
  });

  it("validates hierarchical memory keys without traversal", () => {
    expect(encodeMemoryKeyPath("runbook/deploy v1")).toBe("runbook/deploy%20v1");
    expect(encodeMemoryKeyPath("a?x=1")).toBe("a%3Fx=1");
    expect(() => encodeMemoryKeyPath("")).toThrow(/memory key/);
    expect(() => encodeMemoryKeyPath("/abs")).toThrow(/memory key/);
    expect(() => encodeMemoryKeyPath("a/../b")).toThrow(/traversal/);
    expect(() => encodeMemoryKeyPath("a\\b")).toThrow(/memory key/);
  });

  it("handles audit checkpoints, approvals, MemPlex, and unknown-never-zero attestations", async () => {
    const requests: Array<{ method: string; url: string; headers: Headers; body: unknown }> = [];
    const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = (init?.method ?? "GET").toUpperCase();
      const headers = new Headers(init?.headers);
      const body = init?.body ? JSON.parse(String(init.body)) : null;
      requests.push({ method, url, headers, body });
      const path = new URL(url).pathname;

      if (method === "GET" && path === "/api/v1/audit/checkpoint") {
        return new Response(
          JSON.stringify({
            tenant_id: "acme",
            key_id: "k1",
            algorithm: "Ed25519",
            chain_seq: 4,
            head_hash: "sha256:0123",
            public_key_pem: "PEM",
            event_count: 4,
            generated_at: "2026-12-09T00:00:00Z",
            signature: "sig",
          }),
          { status: 200 },
        );
      }
      if (method === "GET" && path === "/api/v1/approvals") {
        return new Response(
          JSON.stringify({
            approvals: [{
              id: "elev_1",
              tenant_id: "acme",
              plane: "tool",
              status: "pending",
              canonical_uri: "aiplex://acme/tool/github/delete",
              policy_context_hash: "sha256:" + "b".repeat(64),
              approver_requirements: [{ policy_id: "p1", rule_id: "r1", approver_roles: ["admin"], approver_groups: ["secops"] }],
            }],
          }),
          { status: 200 },
        );
      }
      if (method === "POST" && path === "/api/v1/approvals/elev_1/approve") {
        return new Response(
          JSON.stringify({ id: "elev_1", tenant_id: "acme", plane: "tool", status: "approved", decision_reason: body.reason }),
          { status: 200 },
        );
      }
      if (method === "GET" && path === "/api/v1/memory/namespaces") {
        return new Response(
          JSON.stringify({
            namespaces: [{ id: "team-notes", tenant_id: "acme", visibility: "tenant", owner: { principal_id: "alice" }, max_entries: 100, max_value_bytes: 4096, max_ttl_seconds: 3600, revision: 1 }],
          }),
          { status: 200 },
        );
      }
      if (method === "PUT" && path === "/api/v1/memory/namespaces/team-notes/entries/runbook/deploy") {
        return new Response(
          JSON.stringify({
            namespace: "team-notes",
            key: "runbook/deploy",
            text: "green blue rollout",
            content_digest: "sha256:aaa",
            revision: 2,
          }),
          { status: 200 },
        );
      }
      if (method === "DELETE" && path === "/api/v1/memory/namespaces/team-notes") {
        return new Response(null, { status: 204 });
      }
      if (method === "POST" && path === "/api/v1/memory/namespaces/team-notes/search") {
        return new Response(
          JSON.stringify({
            results: [{ score: 0.91, entry: { namespace: "team-notes", key: "runbook/deploy", text: "green blue rollout", revision: 2 } }],
          }),
          { status: 200 },
        );
      }
      if (method === "POST" && path === "/api/v1/attestations") {
        return new Response(
          JSON.stringify({
            id: "att_1",
            tenant_id: "acme",
            run_id: "run-1",
            workspace: { before_tree_hash: "sha256:" + "a".repeat(64) },
            sandbox: { runtime: "bwrap", isolation_level: "kernel", network_policy: "deny_all" },
            signature_status: "unverified",
          }),
          { status: 201 },
        );
      }
      return new Response(JSON.stringify({ code: "NOT_FOUND", message: "unexpected " + path }), { status: 404 });
    });

    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "tok", fetch: fetcher });

    const cp = await client.getAuditCheckpoint();
    expect(cp.headHash).toBe("sha256:0123");
    expect(cp.eventCount).toBe(4);

    const approvals = await client.listApprovals({ status: "pending", plane: "tool", limit: 10 });
    expect(approvals).toHaveLength(1);
    expect(approvals[0].canonicalUri).toBe("aiplex://acme/tool/github/delete");
    expect(approvals[0].policyContextHash).toBe("sha256:" + "b".repeat(64));
    expect(approvals[0].approverRequirements).toEqual([
      { policyId: "p1", ruleId: "r1", approverRoles: ["admin"], approverGroups: ["secops"] },
    ]);

    const approved = await client.approveRequest("elev_1", "INC-42");
    expect(approved.status).toBe("approved");
    expect(approved.decisionReason).toBe("INC-42");

    const namespaces = await client.listMemoryNamespaces({ visibility: "tenant", tags: { env: "prod" } });
    expect(namespaces).toHaveLength(1);
    expect(new URL(requests[3].url).searchParams.get("tags")).toBe("env=prod");

    const entry = await client.putMemoryEntry("team-notes", "runbook/deploy", { text: "green blue rollout" }, 1);
    expect(entry.revision).toBe(2);
    expect(requests[4].headers.get("If-Match")).toBe("1");

    const hits = await client.searchMemory("team-notes", { query: "rollout", limit: 5 });
    expect(hits).toHaveLength(1);
    expect(hits[0].score).toBe(0.91);

    await client.deleteMemoryNamespace("team-notes", 1);
    expect(requests[6].headers.get("If-Match")).toBe("1");

    const att = await client.createAttestation({
      run_id: "run-1",
      workspace: { before_tree_hash: "sha256:" + "a".repeat(64) },
      sandbox: { runtime: "bwrap", isolation_level: "kernel", network_policy: "deny_all" },
    });
    expect(att.workspace.changedFiles).toBeNull();
    expect(att.sandbox.seccompEnforced).toBeNull();
    expect(att.signatureStatus).toBe("unverified");
  });
});
