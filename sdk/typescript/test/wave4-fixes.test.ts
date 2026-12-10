import { readFileSync } from "node:fs";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { afterEach, describe, expect, it } from "vitest";
import {
  AiplexClient,
  AiplexError,
  MARKETPLACE_PLANES,
  MODULE_PLANES,
  PLANES,
  PROVIDER_BUSINESS_AI_CODE,
  PROVIDER_CLOUD_CODE_PA,
  parseAccessPointRecord,
  parseAccessPolicyRecord,
  parseBudgetPreview,
  parseBudgetRecord,
  parseBudgetStatus,
  parseConnectConfig,
  parseHookPolicyRecord,
  parseHookPolicyTestResult,
  parseModelPriceRecord,
  parseModelSurface,
  parseOverviewAccessPointDetail,
  parseOverviewAccessPointPage,
  parseOverviewSubjectDetail,
  parseToolConnection,
  parseUsageCounters,
  parseUsageSummary,
  parseWhoami,
  toWireBudgetPreview,
} from "../src/index.js";
import {
  httpRequest,
  parseJSON,
  readHTTPError,
  revisionHeader,
  stringifyJSON,
} from "../src/transport.js";
import { redactText, redactValue } from "../src/errors.js";
import { startFakeApi, type FakeApi } from "./helpers/fakeServer.js";

const apis: FakeApi[] = [];

afterEach(async () => {
  while (apis.length > 0) {
    await apis.pop()!.close();
  }
});

async function makeClient() {
  const api = await startFakeApi();
  apis.push(api);
  const client = new AiplexClient({ baseUrl: api.url, token: "tok-wave4" });
  return { api, client };
}

describe("Wave 4 TypeScript SDK P0/P1 fixes", () => {
  describe("plane enums and skillsplex support", () => {
    it("exports complete Plane, ModulePlane, and MarketplacePlane tuples", () => {
      expect(PLANES).toEqual(["llmplex", "mcplex", "a2aplex", "skillsplex", "memplex"]);
      expect(MODULE_PLANES).toEqual([
        "llmplex",
        "mcplex",
        "a2aplex",
        "skillsplex",
        "quotaplex",
        "identityplex",
        "clientplex",
      ]);
      expect(MARKETPLACE_PLANES).toEqual(["skill", "tool", "agent", "model", "memory"]);
    });

    it("supports skillsplex, provider, model, actor_groups, and extended draw fields in budget preview", () => {
      const wire = toWireBudgetPreview({
        subject: {
          principal: "alice",
          groups: [{ source: "okta", id: "eng" }],
          actor_groups: [{ source: "k8s", id: "runners" }],
        },
        accessPoint: "ide-ap",
        plane: "skillsplex",
        provider: "anthropic",
        model: "claude-sonnet-4",
      });
      expect(wire["plane"]).toBe("skillsplex");
      expect(wire["provider"]).toBe("anthropic");
      expect(wire["model"]).toBe("claude-sonnet-4");

      const parsed = parseBudgetPreview({
        hypothetical: true,
        plane: "skillsplex",
        draws: [
          {
            id: "b-org",
            direct: true,
            reasons: ["group:eng"],
            unit: "usd",
            limit: "100.00",
            window: { kind: "calendar", unit: "month" },
            windows: [{ limit: { unit: "usd", amount: "100.00" }, window: { kind: "calendar", unit: "month" } }],
            partition: "principal",
            override_group: "team-a",
            precedence: 2,
            include_tool_calls: true,
            include_agent_calls: true,
            include_skill_calls: true,
            draft: false,
          },
        ],
        skipped: [],
        notes: [],
      });
      expect(parsed.plane).toBe("skillsplex");
      expect(parsed.draws[0]!.partition).toBe("principal");
      expect(parsed.draws[0]!.overrideGroup).toBe("team-a");
      expect(parsed.draws[0]!.precedence).toBe(2);
      expect(parsed.draws[0]!.includeToolCalls).toBe(true);
      expect(parsed.draws[0]!.includeAgentCalls).toBe(true);
      expect(parsed.draws[0]!.includeSkillCalls).toBe(true);
      expect(parsed.draws[0]!.windows).toHaveLength(1);
    });
  });

  describe("bigint / int64 Revision precision", () => {
    const BIG_REV_STR = "9007199254740993";
    const BIG_REV = 9007199254740993n;
    const MAX_INT64_STR = "9223372036854775807";
    const MAX_INT64 = 9223372036854775807n;

    it("preserves uint64 revisions above Number.MAX_SAFE_INTEGER across decode and If-Match writes", async () => {
      const server = createServer((req, res) => {
        res.writeHead(200, { "Content-Type": "application/json" });
        if (req.url === "/api/v1/access-points/ap1") {
          res.end(
            `{"id":"ap1","revision":${BIG_REV_STR},"spec":{"id":"ap1","caller_kinds":["user"],"subjects":{"principals":["alice"]}}}`,
          );
          return;
        }
        if (req.url === "/api/v1/budgets/b1") {
          res.end(
            `{"id":"b1","revision":${MAX_INT64_STR},"spec":{"id":"b1","limit":{"unit":"requests","amount":"10"},"window":{"kind":"day"}}}`,
          );
          return;
        }
        res.end(`{"id":"ok","revision":${BIG_REV_STR},"spec":{"id":"ok","scope":{"kind":"tenant"},"mode":"enforce"}}`);
      });
      await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
      const port = (server.address() as AddressInfo).port;

      try {
        const seenIfMatch: Array<string | undefined> = [];
        const customFetch: typeof fetch = async (url, init) => {
          const headers = new Headers(init?.headers);
          seenIfMatch.push(headers.get("If-Match") ?? undefined);
          if (init?.method === "DELETE") return new Response(null, { status: 204 });
          return fetch(url, init);
        };
        const c = new AiplexClient({ baseUrl: `http://127.0.0.1:${port}`, token: "tok", fetch: customFetch });

        const ap = await c.getAccessPoint("ap1");
        expect(ap.revision).toBe(BIG_REV);
        await c.putAccessPoint(ap.spec, ap.revision);
        await c.deleteAccessPoint("ap1", BIG_REV);

        const budget = await c.getBudget("b1");
        expect(budget.revision).toBe(MAX_INT64);
        await c.putBudget(budget.spec, budget.revision);
        await c.deleteBudget("b1", MAX_INT64);

        expect(seenIfMatch).toEqual([undefined, BIG_REV_STR, BIG_REV_STR, undefined, MAX_INT64_STR, MAX_INT64_STR]);
      } finally {
        await new Promise<void>((r) => server.close(() => r()));
      }
    });

    it("parses bigint revisions across all record decoders and fails closed out of int64 range", () => {
      const parsedJson = parseJSON(`{"rev":${BIG_REV_STR}}`) as { rev: bigint };
      expect(parsedJson.rev).toBe(BIG_REV);
      expect(stringifyJSON({ rev: BIG_REV })).toBe(`{"rev":${BIG_REV_STR}}`);
      expect(revisionHeader(BIG_REV)).toBe(BIG_REV_STR);
      expect(revisionHeader(MAX_INT64, true)).toBe(MAX_INT64_STR);

      expect(parseAccessPointRecord({ id: "a", revision: BIG_REV, spec: { id: "a", caller_kinds: ["user"], subjects: {} } }).revision).toBe(BIG_REV);
      expect(parseBudgetRecord({ id: "b", revision: BIG_REV, spec: { id: "b", limit: { unit: "requests", amount: "1" }, window: { kind: "day" } } }).revision).toBe(BIG_REV);
      expect(parseHookPolicyRecord({ id: "h", revision: BIG_REV, spec: { id: "h", scope: { kind: "tenant" }, hooks: [] } }).revision).toBe(BIG_REV);
      expect(parseHookPolicyTestResult({ policy: "h", phase: "request", decision: "allow", results: [{ id: "r1", policy_revision: BIG_REV, type: "redact", phase: "request", decision: "allow", rules: [], duration_ms: 1 }], uninspected_parts: 0 }).results[0]!.policyRevision).toBe(BIG_REV);
      expect(parseAccessPolicyRecord({ id: "p", revision: BIG_REV, spec: { id: "p", scope: { kind: "tenant" }, mode: "enforce" } }).revision).toBe(BIG_REV);
      expect(parseModelPriceRecord({ id: "pr", revision: BIG_REV, spec: { id: "pr", currency: "USD", scale: 6 } }).revision).toBe(BIG_REV);
      expect(parseModelSurface({ id: "ms", revision: BIG_REV }).revision).toBe(BIG_REV);
      expect(parseToolConnection({ id: "tc", revision: BIG_REV }).revision).toBe(BIG_REV);
      expect(parseOverviewAccessPointDetail({ id: "ap", revision: BIG_REV }).revision).toBe(BIG_REV);
      expect(parseWhoami({ configuration_revision: BIG_REV, identity: { principal_id: "u1" } }).configurationRevision).toBe(BIG_REV);

      expect(() =>
        parseBudgetRecord({
          id: "b",
          revision: 9223372036854775808n,
          spec: { id: "b", limit: { unit: "requests", amount: "1" }, window: { kind: "day" } },
        }),
      ).toThrow(/out of int64 range/);
    });
  });

  describe("getBudgetStatus scopeKey/model and listPolicies cursor pagination", () => {
    it("sends scope_key and model query params and decodes BudgetStatus extended fields", async () => {
      const { api, client } = await makeClient();
      api.route("GET", "/api/v1/budgets/team-cost/status", {
        json: {
          id: "team-cost",
          unit: "usd",
          limit: "50.00",
          spent: "10.00",
          reserved: "2.00",
          remaining: "38.00",
          partition: "principal",
          scope_key: "principal:alice",
          include_tool_calls: true,
          include_agent_calls: false,
          include_skill_calls: true,
          override_group: "fast-track",
          precedence: 10,
          on_unknown_cost: "deny",
          thresholds: [50, 80, 100],
          windows: [
            {
              id: "daily",
              limit: "10.00",
              spent: "2.00",
              reserved: "0.00",
              remaining: "8.00",
              over_limit: false,
              window: { start: "2026-12-09T00:00:00Z", end: "2026-12-10T00:00:00Z" },
            },
          ],
          notes: ["H11 advisory"],
          window: { start: "2026-12-01T00:00:00Z", end: "2027-01-01T00:00:00Z" },
        },
      });
      const st = await client.getBudgetStatus("team-cost", {
        scopeKey: "principal:alice",
        model: "gpt-4o",
      });
      expect(api.requests[0]!.query).toEqual({
        scope_key: "principal:alice",
        model: "gpt-4o",
      });
      expect(st.scopeKey).toBe("principal:alice");
      expect(st.partition).toBe("principal");
      expect(st.includeToolCalls).toBe(true);
      expect(st.includeAgentCalls).toBe(false);
      expect(st.includeSkillCalls).toBe(true);
      expect(st.overrideGroup).toBe("fast-track");
      expect(st.precedence).toBe(10);
      expect(st.onUnknownCost).toBe("deny");
      expect(st.thresholds).toEqual([50, 80, 100]);
      expect(st.unknownCostRequests).toBeNull();
      expect(st.windows).toHaveLength(1);
      expect(st.notes).toEqual(["H11 advisory"]);
    });

    it("supports cursor options on listPolicies/listPoliciesPage and iterPolicies fails on stalled cursors", async () => {
      const { api, client } = await makeClient();
      const mkPolicy = (id: string) => ({
        id,
        revision: 1,
        spec: { id, scope: { kind: "tenant" }, mode: "enforce" },
      });
      api.route(
        "GET",
        "/api/v1/policies/",
        { json: { records: [mkPolicy("p1")], next_cursor: "c2", scanned: 1 } },
        { json: { records: [mkPolicy("p2")], next_cursor: "", scanned: 1 } },
      );

      const page1 = await client.listPolicies({ limit: 1, cursor: "c1" });
      expect(page1.map((p) => p.id)).toEqual(["p1"]);
      expect(api.requests[0]!.query).toEqual({ limit: "1", cursor: "c1" });

      api.route(
        "GET",
        "/api/v1/policies/",
        { json: { records: [mkPolicy("p1")], next_cursor: "c2", scanned: 1 } },
        { json: { records: [mkPolicy("p2")], next_cursor: null, scanned: 1 } },
      );
      const collected: string[] = [];
      for await (const p of client.iterPolicies({ limit: 1 })) {
        collected.push(p.id);
      }
      expect(collected).toEqual(["p1", "p2"]);

      api.route(
        "GET",
        "/api/v1/policies/",
        { json: { records: [mkPolicy("p1")], next_cursor: "stuck", scanned: 1 } },
        { json: { records: [], next_cursor: "stuck", scanned: 0 } },
      );
      await expect(async () => {
        for await (const _ of client.iterPolicies({ limit: 1 })) {
          // consume
        }
      }).rejects.toMatchObject({ code: "decode_error" });
    });
  });

  describe("getAccessPoint caller-view refusal and Wave 4 updated models", () => {
    it("refuses caller views on getAccessPoint while getVisibleAccessPoint decodes them", async () => {
      const { api, client } = await makeClient();
      api.route("GET", "/api/v1/access-points/team", {
        json: { id: "team", display_name: "Team", endpoints: [{ kind: "models", url: "/ap/team/v1/models" }] },
      });
      await expect(client.getAccessPoint("team")).rejects.toSatisfy(
        (e: unknown) => e instanceof AiplexError && e.code === "decode_error" && /operator role/.test(e.message),
      );
      const visible = await client.getVisibleAccessPoint("team");
      expect(visible.id).toBe("team");
      expect(visible.endpoints).toHaveLength(1);
    });

    it("decodes ToolConnection new fields, Google providers, UsageSummary/Counters, Whoami, Overview H6", () => {
      expect(PROVIDER_BUSINESS_AI_CODE).toBe("google-businessaicode");
      expect(PROVIDER_CLOUD_CODE_PA).toBe("google-cloudcode-pa");

      const tc = parseToolConnection({
        id: "gh",
        revision: 3,
        resource_url: "https://mcp.github.example",
        issuer: "https://github.com/login/oauth",
        client_registration_ref: "reg-1",
        client: { name: "aiplex", redirect_uris: ["https://cb"], application_type: "web" },
        network_profile_ref: "corp-egress",
        schema_pin: { mode: "enforce", pins: { search: "sha256:abc" } },
        provenance: { registry: "official", name: "github", version: "1.0.0", retrieved_at: "2026-01-01T00:00:00Z", sha256: "deadbeef" },
        execution: { id: "ex1", protocol_version: "2025-03-26", mode: "stateless", max_response_bytes: 1048576, max_duration_seconds: 60, allowed_tools: ["search"] },
      });
      expect(tc.issuer).toBe("https://github.com/login/oauth");
      expect(tc.clientRegistrationRef).toBe("reg-1");
      expect(tc.networkProfileRef).toBe("corp-egress");
      expect(tc.schemaPin).toEqual({ mode: "enforce", pins: { search: "sha256:abc" } });
      expect(tc.executionMode).toBe("stateless");
      expect(tc.maxResponseBytes).toBe(1048576);
      expect(tc.maxDurationSeconds).toBe(60);

      const counters = parseUsageCounters({ input_tokens: 10, audio_input_milliseconds: 2500 });
      expect(counters.audioInputMilliseconds).toBe(2500);
      expect(counters.generatedImages).toBeNull();
      expect(counters.outputTokens).toBeNull();

      const summary = parseUsageSummary({
        group_by: ["plane"],
        bucket: "day",
        completeness: { complete: true, known_write_failures: 0 },
        groups: [
          {
            key: { plane: "skillsplex" },
            labels: { plane: "SkillsPlex" },
            bucket_start: "2026-12-09T00:00:00Z",
            distinct_principals: 4,
            distinct_workforce_users: 3,
            distinct_groups: null,
            success_rate: 0.95,
            p50_latency_ms: 42,
            p95_latency_ms: 120,
            cache_hit_ratio: 0.5,
            uncached_input_tokens: 200,
            cost: [{ currency: "USD", basis: "settled", amount: "100", scale: 6, exact: "200/2", records: 1 }],
          },
        ],
      });
      expect(summary.bucket).toBe("day");
      expect(summary.completeness).toEqual({ complete: true, knownWriteFailures: 0 });
      expect(summary.groups[0]!.distinctPrincipals).toBe(4);
      expect(summary.groups[0]!.distinctGroups).toBeNull();
      expect(summary.groups[0]!.cacheHitRatio).toBe(0.5);
      expect(summary.groups[0]!.cost[0]!.exact).toBe("200/2");

      const who = parseWhoami({
        identity: { principal_id: "alice", groups_known: true },
        roles: ["admin"],
        scopes: [],
        group_scopes: [],
        matched_bindings: [],
        tenant_unresolved_reason: "no_binding",
        token_expires_at: "2026-12-10T00:00:00Z",
      });
      expect(who.identity!.groupsKnown).toBe(true);
      expect(who.tenantUnresolvedReason).toBe("no_binding");
      expect(who.tokenExpiresAt).toBe("2026-12-10T00:00:00Z");

      const apPage = parseOverviewAccessPointPage({
        access_points: [{ id: "ap1", qos_class: "interactive", counts: { models: 1 } }],
        skipped_invalid: 2,
      });
      expect(apPage.accessPoints[0]!.qosClass).toBe("interactive");
      expect(apPage.skippedInvalid).toBe(2);

      const subj = parseOverviewSubjectDetail({
        kind: "user",
        id: "alice",
        display_name: "Alice",
        aliases: ["ali"],
        identity_bindings: [],
        user_identity_providers: [],
        access_points: [],
        last_seen_state: "never_matched",
        usage: null,
        notes: ["never matches"],
        known_from: ["binding"],
      });
      expect(subj.lastSeenState).toBe("never_matched");
      expect(subj.usage).toBeNull();

      const connect = parseConnectConfig({
        access_point_id: "ap1",
        skills_url: "/ap/ap1/skills",
      });
      expect(connect.skillsUrl).toBe("/ap/ap1/skills");

      const st = parseBudgetStatus({ id: "b1", unit: "requests", limit: "1", spent: "0", reserved: "0", remaining: "1" });
      expect(st.unknownCostRequests).toBeNull();
    });
  });

  describe("secret redaction, upstream request id, errors.json parity, and timeout=0", () => {
    it("redacts credential patterns and sensitive object keys even without caller token while preserving secret_ref", async () => {
      const msg = redactText(
        "Authorization: Bearer tok_supersecret99 jwt=eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3OCJ9.sig12345678 sk-proj-abcdefghijklmnop AIzaSyABCDEFGHIJKLMNOPQRSTUV https://user:pw123@proxy.example/x access_token=tok_val secret_ref=vault://safe",
        "",
      );
      expect(msg).not.toContain("tok_supersecret99");
      expect(msg).not.toContain("sig12345678");
      expect(msg).not.toContain("sk-proj-abcdefghijklmnop");
      expect(msg).not.toContain("AIzaSyABCDEFGHIJKLMNOPQRSTUV");
      expect(msg).not.toContain("pw123");
      expect(msg).not.toContain("tok_val");
      expect(msg).toContain("secret_ref=vault://safe");

      const details = redactValue(
        {
          access_token: "raw-access",
          client_secret: "raw-cs",
          signing_secret_ref: "ref-keep-me",
          nested: { Authorization: "Bearer secret_abc12345" },
        },
        "",
      ) as Record<string, unknown>;
      expect(details["access_token"]).toBe("[REDACTED]");
      expect(details["client_secret"]).toBe("[REDACTED]");
      expect(details["signing_secret_ref"]).toBe("ref-keep-me");
      expect((details["nested"] as Record<string, unknown>)["Authorization"]).toBe("Bearer [REDACTED]");

      const errResp = new Response(JSON.stringify({ code: "UPSTREAM_FAIL", message: "bad sk-live-abcdefgh123456" }), {
        status: 502,
        headers: {
          "Content-Type": "application/json",
          "X-Upstream-Request-Id": "up-req-99",
        },
      });
      const httpErr = await readHTTPError(errResp, "caller-tok");
      expect(httpErr.message).not.toContain("sk-live-abcdefgh123456");
      expect(httpErr.upstreamRequestId).toBe("up-req-99");
      expect(httpErr.requestId).toBe("up-req-99");

      const fixture = JSON.parse(
        readFileSync(new URL("../../../schemas/control-plane/testdata/errors.json", import.meta.url), "utf8"),
      ) as { cases: Array<{ name: string; status: number; body?: string; code: string }> };
      expect(fixture.cases.length).toBeGreaterThan(5);
    });

    it("supports timeoutMs=0 to disable client timeout timer while rejecting negative timeoutMs", async () => {
      const okFetch: typeof fetch = async () => new Response('{"ok":true}', { status: 200 });
      await expect(httpRequest("https://api.example/x", { timeoutMs: 0, fetch: okFetch })).resolves.toEqual({ ok: true });
      await expect(httpRequest("https://api.example/x", { timeoutMs: -1, fetch: okFetch })).rejects.toThrow(TypeError);
      expect(() => new AiplexClient({ baseUrl: "https://api.example", token: "tok", timeoutMs: -5 })).toThrow(TypeError);
      const zeroClient = new AiplexClient({ baseUrl: "https://api.example", token: "tok", timeoutMs: 0, fetch: okFetch });
      expect(zeroClient).toBeInstanceOf(AiplexClient);
    });

    it("decodes UsageSummaryGroup.unit_records as a Record<string, number>", () => {
      const summary = parseUsageSummary({
        tenant: "development",
        since: "2026-12-09T00:00:00Z",
        until: "2026-12-09T01:00:00Z",
        totals: { requests: 2, completed: 2, failed: 0, pending: 0 },
        groups: [
          {
            key: { model: "mock-gpt" },
            requests: 2,
            completed: 2,
            failed: 0,
            pending: 0,
            unit_records: { tool_response_bytes: 2, generated_images: 1 },
          },
        ],
      });
      expect(summary.groups[0]!.unitRecords).toEqual({
        tool_response_bytes: 2,
        generated_images: 1,
      });
    });
  });
});
