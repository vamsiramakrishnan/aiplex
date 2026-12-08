import { afterEach, beforeEach, describe, expect, it } from "vitest";
import {
  type AccessPolicy,
  type AccessPolicyExplainRequest,
  type AccessPolicyProjectRequest,
  type AccessPolicyTestRequest,
  AiplexClient,
  AiplexError,
  isRevisionConflict,
  parseAccessPolicyDecision,
  parseAccessPolicyGroupProjection,
  parseAccessPolicyRecord,
  parseAccessPolicyRecordPage,
  parseAccessPolicyStackDecision,
  parseUsageRecord,
} from "../src/index.js";
import { startFakeApi, type FakeApi } from "./helpers/fakeServer.js";

const POLICY: AccessPolicy = {
  id: "interns-no-opus",
  description: "Block frontier Opus models for interns",
  scope: { kind: "tenant" },
  planes: ["model"],
  mode: "enforce",
  default_effect: "allow",
  rules: [
    {
      id: "deny-opus",
      planes: ["model"],
      effect: "deny",
      subjects: { groups: [{ source: "corp", id: "interns" }] },
      targets: {
        models: ["claude-opus-*"],
        model_labels: { tier: ["frontier"] },
      },
      when: 'model.provider != "mock"',
      message: "interns cannot invoke Opus models",
    },
  ],
};

const POLICY_RECORD = {
  tenant_id: "acme",
  kind: "access-policy",
  id: "interns-no-opus",
  revision: 4,
  spec: POLICY,
};

function conflict(): { status: number; json: unknown } {
  return { status: 409, json: { code: "REVISION_CONFLICT", message: "stale revision" } };
}

function notFound(): { status: number; json: unknown } {
  return { status: 404, json: { code: "NOT_FOUND", message: "missing" } };
}

function expectDecodeError(fn: () => unknown): void {
  let caught: unknown;
  try {
    fn();
  } catch (err) {
    caught = err;
  }
  expect(caught).toBeInstanceOf(AiplexError);
  expect((caught as AiplexError).code).toBe("decode_error");
}

describe("access policies", () => {
  let api: FakeApi;
  let client: AiplexClient;
  const last = () => api.requests[api.requests.length - 1]!;

  beforeEach(async () => {
    api = await startFakeApi();
    client = new AiplexClient({ baseUrl: api.url, token: "test-token" });
  });

  afterEach(async () => {
    await api.close();
  });

  describe("CRUD and pagination", () => {
    it("lists policies from both array and {records} envelope responses", async () => {
      api.route(
        "GET",
        "/api/v1/policies/",
        { json: [POLICY_RECORD] },
        { json: { records: [POLICY_RECORD], next_cursor: "c2", scanned: 1 } },
      );

      const fromArray = await client.listPolicies();
      expect(fromArray).toHaveLength(1);
      expect(fromArray[0]!.id).toBe("interns-no-opus");
      expect(fromArray[0]!.revision).toBe(4);
      expect(fromArray[0]!.tenantId).toBe("acme");
      expect(fromArray[0]!.kind).toBe("access-policy");
      expect(fromArray[0]!.spec.rules?.[0]?.id).toBe("deny-opus");
      expect(fromArray[0]!.raw).toEqual(POLICY_RECORD);

      const fromEnvelope = await client.listPolicies();
      expect(fromEnvelope).toHaveLength(1);
      expect(fromEnvelope[0]!.id).toBe("interns-no-opus");
    });

    it("pages policies with limit/cursor and rejects out-of-range limits", async () => {
      await expect(client.listPoliciesPage(0)).rejects.toThrow(TypeError);
      await expect(client.listPoliciesPage(1001)).rejects.toThrow(TypeError);
      expect(api.requests).toHaveLength(0);

      api.route(
        "GET",
        "/api/v1/policies/",
        { json: { records: [], next_cursor: "cur_1", scanned: 12 } },
        { json: { records: [POLICY_RECORD] } },
      );

      const page1 = await client.listPoliciesPage(25, "cur_0");
      expect(last().query).toEqual({ limit: "25", cursor: "cur_0" });
      expect(page1).toEqual({ records: [], nextCursor: "cur_1", scanned: 12 });

      const page2 = await client.listPoliciesPage();
      expect(last().query).toEqual({ limit: "100" });
      expect(page2.records).toHaveLength(1);
      expect(page2.nextCursor).toBeNull();
      expect(page2.scanned).toBeNull();
    });

    it("gets a policy, encodes resource IDs, preserves extensions, and normalizes spec nulls", async () => {
      const encodedRaw = {
        id: "team@org?v1",
        revision: 2,
        spec: {
          scope: { kind: "tenant" },
          mode: "enforce",
          planes: null,
          expires_at: null,
          future_policy_ext: { enabled: true },
        },
      };
      api.route("GET", "/api/v1/policies/team@org%3Fv1", { json: encodedRaw });

      const got = await client.getPolicy("team@org?v1");
      expect(got.id).toBe("team@org?v1");
      expect(got.revision).toBe(2);
      expect(got.tenantId).toBeUndefined();
      expect(got.kind).toBeUndefined();
      expect(got.spec.planes).toBeUndefined();
      expect(got.spec.expires_at).toBeUndefined();
      expect(got.spec["future_policy_ext"]).toEqual({ enabled: true });
      expect((got.raw["spec"] as Record<string, unknown>)["planes"]).toBeNull();

      for (const bad of ["", "  ", ".", "..", "a/b", "a\\b"]) {
        await expect(client.getPolicy(bad)).rejects.toThrow(TypeError);
      }
      expect(api.requests).toHaveLength(1);
    });

    it("puts a policy with If-Match and validates spec.id and revision", async () => {
      api.route("PUT", "/api/v1/policies/interns-no-opus", { json: POLICY_RECORD });

      const created = await client.putPolicy(POLICY);
      expect(last().headers["if-match"]).toBe("0");
      expect(last().body).toEqual(POLICY);
      expect(created.revision).toBe(4);

      await client.putPolicy(POLICY, 4);
      expect(last().headers["if-match"]).toBe("4");

      const beforeInvalid = api.requests.length;
      await expect(client.putPolicy({ ...POLICY, id: undefined })).rejects.toThrow(TypeError);
      await expect(client.putPolicy({ ...POLICY, id: "  " })).rejects.toThrow(TypeError);
      await expect(client.putPolicy(POLICY, -1)).rejects.toThrow(TypeError);
      expect(api.requests.length).toBe(beforeInvalid);
    });

    it("deletes a policy with positive If-Match and surfaces conflicts/not-found", async () => {
      api.route("DELETE", "/api/v1/policies/interns-no-opus", { status: 204 });
      await expect(client.deletePolicy("interns-no-opus", 4)).resolves.toBeUndefined();
      expect(last().headers["if-match"]).toBe("4");

      const beforeInvalid = api.requests.length;
      await expect(client.deletePolicy("interns-no-opus", 0)).rejects.toThrow(TypeError);
      await expect(client.deletePolicy("interns-no-opus", -2)).rejects.toThrow(TypeError);
      expect(api.requests.length).toBe(beforeInvalid);

      api.route("PUT", "/api/v1/policies/interns-no-opus", conflict());
      await expect(client.putPolicy(POLICY, 1)).rejects.toSatisfy(
        (e: unknown) => e instanceof AiplexError && e.statusCode === 409 && isRevisionConflict(e),
      );

      api.route("GET", "/api/v1/policies/missing", notFound());
      await expect(client.getPolicy("missing")).rejects.toSatisfy(
        (e: unknown) => e instanceof AiplexError && e.statusCode === 404 && e.code === "NOT_FOUND",
      );
    });
  });

  describe("dry-run endpoints", () => {
    it("explains the tenant access policy stack with optional candidate", async () => {
      const req: AccessPolicyExplainRequest = {
        input: {
          plane: "model",
          caller: {
            principal: "user-1",
            groups_known: true,
            group_refs: [{ source: "corp", id: "interns" }],
          },
          access_point: { id: "ide" },
          model: { id: "claude-opus-4-6", provider: "anthropic" },
        },
        candidate: POLICY,
      };
      api.route("POST", "/api/v1/policies/explain", {
        json: {
          allowed: false,
          decision: "deny",
          class: "explicit_deny",
          reason: "denied_by_policy",
          policy_id: "interns-no-opus",
          rule_id: "deny-opus",
          scope: { kind: "tenant" },
          message: "interns cannot invoke Opus models",
          evaluated: 2,
          matched: [
            {
              allowed: false,
              decision: "deny",
              class: "explicit_deny",
              reason: "denied_by_policy",
              policy_id: "interns-no-opus",
              rule_id: "deny-opus",
              mode: "enforce",
              scope: { kind: "tenant" },
              message: "interns cannot invoke Opus models",
            },
          ],
          audit_hits: [
            {
              allowed: false,
              decision: "deny",
              class: "explicit_deny",
              reason: "denied_by_policy",
              policy_id: "audit-pol",
              rule_id: "audit-1",
              mode: "audit",
              scope: { kind: "access_point", id: "ide" },
            },
          ],
          extra_debug: { trace: "ok" },
        },
      });

      const out = await client.explainPolicy(req);
      expect(last().body).toEqual(req);
      expect(out.allowed).toBe(false);
      expect(out.decision).toBe("deny");
      expect(out.class).toBe("explicit_deny");
      expect(out.reason).toBe("denied_by_policy");
      expect(out.policyId).toBe("interns-no-opus");
      expect(out.ruleId).toBe("deny-opus");
      expect(out.scope).toEqual({ kind: "tenant" });
      expect(out.evaluated).toBe(2);
      expect(out.matched).toHaveLength(1);
      expect(out.matched[0]!.mode).toBe("enforce");
      expect(out.auditHits).toHaveLength(1);
      expect(out.auditHits[0]!.policyId).toBe("audit-pol");
      expect(out.auditHits[0]!.scope).toEqual({ kind: "access_point", id: "ide" });
      expect(out.raw["extra_debug"]).toEqual({ trace: "ok" });

      // Validates input and canonical candidate before HTTP call.
      const countBefore = api.requests.length;
      await expect(
        client.explainPolicy({ input: { plane: "", caller: { groups_known: true } } }),
      ).rejects.toThrow(TypeError);
      await expect(
        client.explainPolicy({
          input: { plane: "model", caller: { groups_known: true } },
          candidate: { ...POLICY, Mode: "enforce" } as unknown as AccessPolicy,
        }),
      ).rejects.toThrow(/canonical spelling/);
      expect(api.requests.length).toBe(countBefore);
    });

    it("projects effective allowed and denied models for a group", async () => {
      const req: AccessPolicyProjectRequest = {
        access_point_id: "ide",
        group: { source: "corp", id: "interns" },
        now: "2026-12-07T00:00:00Z",
      };
      api.route("POST", "/api/v1/policies/project", {
        json: {
          group: { source: "corp", id: "interns" },
          allowed: [
            {
              model: {
                id: "claude-sonnet-4-5",
                alias: "sonnet",
                native_model: "claude-sonnet-4-5-20250929",
                provider: "anthropic",
                surface_id: "anth",
                labels: { tier: "standard" },
              },
              allowed: true,
              conditional: false,
              class: "default",
              reason: "default_allow",
              scope: { kind: "" },
            },
          ],
          denied: [
            {
              model: { id: "claude-opus-4-6", alias: "opus", provider: "anthropic" },
              allowed: false,
              conditional: true,
              class: "explicit_deny",
              reason: "denied_by_policy",
              policy_id: "interns-no-opus",
              rule_id: "deny-opus",
              scope: { kind: "tenant" },
              message: "interns cannot invoke Opus models",
            },
          ],
        },
      });

      const proj = await client.projectPolicies(req);
      expect(last().body).toEqual(req);
      expect(proj.group).toEqual({ source: "corp", id: "interns" });
      expect(proj.allowed).toHaveLength(1);
      expect(proj.allowed[0]!.model.native_model).toBe("claude-sonnet-4-5-20250929");
      expect(proj.allowed[0]!.scope).toBeUndefined();
      expect(proj.denied).toHaveLength(1);
      expect(proj.denied[0]!.conditional).toBe(true);
      expect(proj.denied[0]!.policyId).toBe("interns-no-opus");
      expect(proj.denied[0]!.ruleId).toBe("deny-opus");

      const countBefore = api.requests.length;
      await expect(
        client.projectPolicies({ access_point_id: "", group: { id: "interns" } }),
      ).rejects.toThrow(TypeError);
      await expect(
        client.projectPolicies({ access_point_id: "ide", group: { id: "  " } }),
      ).rejects.toThrow(TypeError);
      expect(api.requests.length).toBe(countBefore);
    });

    it("tests a saved or inline policy with encoded id", async () => {
      const req: AccessPolicyTestRequest = {
        policy: POLICY,
        input: {
          plane: "model",
          caller: { groups_known: false },
          model: { id: "claude-opus-4-6" },
        },
      };
      api.route("POST", "/api/v1/policies/interns%3Fdraft/test", {
        json: {
          allowed: false,
          decision: "deny",
          class: "eval_error",
          reason: "groups_unknown",
          policy_id: "interns?draft",
          mode: "enforce",
          scope: { kind: "tenant" },
          error: "verified caller group membership required",
        },
      });

      const dec = await client.testPolicy("interns?draft", req);
      expect(last().body).toEqual(req);
      expect(dec.allowed).toBe(false);
      expect(dec.class).toBe("eval_error");
      expect(dec.reason).toBe("groups_unknown");
      expect(dec.policyId).toBe("interns?draft");
      expect(dec.error).toBe("verified caller group membership required");

      const countBefore = api.requests.length;
      await expect(client.testPolicy("", req)).rejects.toThrow(TypeError);
      await expect(
        client.testPolicy("ok", { input: { plane: " ", caller: { groups_known: true } } }),
      ).rejects.toThrow(TypeError);
      await expect(
        client.testPolicy("ok", {
          policy: { ...POLICY, Scope: { kind: "tenant" } } as unknown as AccessPolicy,
          input: { plane: "model", caller: { groups_known: true } },
        }),
      ).rejects.toThrow(/canonical spelling/);
      expect(api.requests.length).toBe(countBefore);
    });
  });

  describe("strict parsers", () => {
    it("rejects malformed policy records, pages, decisions, and projections with decode_error", () => {
      for (const bad of [null, [], "str", 123, {}, { id: "", revision: 1, spec: POLICY }, { id: "p", revision: -1, spec: POLICY }, { id: "p", revision: 1, spec: { mode: "enforce" } }, { id: "p", revision: 1, spec: { scope: { kind: "tenant" }, mode: "enforce", id: "" } }, { id: "p", revision: 1, spec: { scope: { kind: "tenant" }, mode: "enforce", rules: [{ id: "", effect: "deny" }] } }, { id: "p", revision: 1, spec: { scope: { kind: "tenant" }, mode: "enforce", Mode: "audit" } }]) {
        expectDecodeError(() => parseAccessPolicyRecord(bad));
      }

      for (const bad of [null, [], {}, { records: null }, { records: "bad" }, { records: [], scanned: -1 }, { records: [{ id: "bad" }] }]) {
        expectDecodeError(() => parseAccessPolicyRecordPage(bad));
      }

      for (const bad of [null, [], {}, { allowed: "yes", decision: "allow", class: "default", reason: "default_allow" }, { allowed: true, decision: "", class: "default", reason: "default_allow" }, { allowed: true, decision: "allow", class: "default", reason: "default_allow", scope: "bad" }]) {
        expectDecodeError(() => parseAccessPolicyDecision(bad));
      }

      for (const bad of [null, [], {}, { allowed: true, decision: "allow", class: "default", reason: "default_allow" }, { allowed: true, decision: "allow", class: "default", reason: "default_allow", evaluated: -1 }, { allowed: true, decision: "allow", class: "default", reason: "default_allow", evaluated: 1, matched: [{ allowed: true }] }]) {
        expectDecodeError(() => parseAccessPolicyStackDecision(bad));
      }

      for (const bad of [null, [], {}, { group: { id: "" } }, { group: { id: "eng" }, allowed: [{ allowed: true }] }, { group: { id: "eng" }, denied: [{ model: { labels: { env: 123 } }, allowed: false }] }]) {
        expectDecodeError(() => parseAccessPolicyGroupProjection(bad));
      }

      // Valid minimal payloads succeed cleanly.
      const validRec = parseAccessPolicyRecord({
        id: "p1",
        revision: 0,
        spec: { scope: { kind: "tenant" }, mode: "enforce" },
      });
      expect(validRec.id).toBe("p1");
      expect(validRec.revision).toBe(0);

      const validStack = parseAccessPolicyStackDecision({
        allowed: true,
        decision: "allow",
        class: "default",
        reason: "default_allow",
        scope: { kind: "" },
        evaluated: 0,
      });
      expect(validStack.scope).toBeUndefined();
      expect(validStack.matched).toEqual([]);
      expect(validStack.auditHits).toEqual([]);

      const validProj = parseAccessPolicyGroupProjection({ group: { id: "eng" } });
      expect(validProj.allowed).toEqual([]);
      expect(validProj.denied).toEqual([]);
    });
  });

  describe("usage telemetry and filters", () => {
    it("forwards policyId/policyRule filters and accepts policy_id/policy_rule groupBy", async () => {
      api.route("GET", "/api/v1/usage/records", { json: { records: [] } });
      api.route("GET", "/api/v1/usage/summary", { json: { groups: [] } });

      await client.listUsageRecords({ policyId: "interns-no-opus", policyRule: "deny-opus" });
      expect(api.requests[0]!.query).toEqual({
        policy_id: "interns-no-opus",
        policy_rule: "deny-opus",
      });

      await client.usageSummary(
        { policyId: "interns-no-opus", policyRule: "deny-opus" },
        { groupBy: ["policy_id", "policy_rule"] },
      );
      expect(api.requests[1]!.query).toEqual({
        policy_id: "interns-no-opus",
        policy_rule: "deny-opus",
        group_by: "policy_id,policy_rule",
      });
    });

    it("parses notSent, policyId, policyRule, and auditPolicyRules without coercing unknown", () => {
      const denied = parseUsageRecord({
        id: "ul_denied",
        not_sent: true,
        policy_id: "interns-no-opus",
        policy_rule: "deny-opus",
        audit_policy_rules: ["audit-1/r1", "audit-2/r2"],
      });
      expect(denied.notSent).toBe(true);
      expect(denied.policyId).toBe("interns-no-opus");
      expect(denied.policyRule).toBe("deny-opus");
      expect(denied.auditPolicyRules).toEqual(["audit-1/r1", "audit-2/r2"]);

      const sent = parseUsageRecord({
        id: "ul_sent",
        not_sent: false,
      });
      expect(sent.notSent).toBe(false);

      const unknown = parseUsageRecord({ id: "ul_unk" });
      expect(unknown.notSent).toBeNull();
      expect(unknown.policyId).toBeNull();
      expect(unknown.policyRule).toBeNull();
      expect(unknown.auditPolicyRules).toEqual([]);

      expectDecodeError(() => parseUsageRecord({ id: "ul_bad", not_sent: "true" }));
      expectDecodeError(() => parseUsageRecord({ id: "ul_bad", policy_id: 123 }));
      expectDecodeError(() => parseUsageRecord({ id: "ul_bad", policy_rule: false }));
      expectDecodeError(() => parseUsageRecord({ id: "ul_bad", audit_policy_rules: "r1" }));
      expectDecodeError(() => parseUsageRecord({ id: "ul_bad", audit_policy_rules: [123] }));
    });
  });
});
