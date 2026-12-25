import { afterEach, describe, expect, it } from "vitest";
import { AiplexClient, AiplexError } from "../src/index.js";
import { startFakeApi, type FakeApi } from "./helpers/fakeServer.js";

const apis: FakeApi[] = [];

afterEach(async () => {
  while (apis.length > 0) {
    await apis.pop()!.close();
  }
});

async function setup() {
  const api = await startFakeApi();
  apis.push(api);
  const client = new AiplexClient({ baseUrl: api.url, token: "tok-parity" });
  return { api, client };
}

describe("Wave 4 parity clients", () => {
  it("supports Fleet rings, rollouts, devices, and receipts with bigint revisions", async () => {
    const { api, client } = await setup();
    api.route("GET", "/api/v1/fleet/rings", {
      json: { records: [{ id: "canary", revision: 2, spec: { id: "canary", gate: {} } }], next_cursor: "next-r", scanned: 1 },
    });
    api.route("PUT", "/api/v1/fleet/rings/canary", {
      json: { id: "canary", revision: 3, spec: { id: "canary", gate: { min_devices: 1 } } },
    });
    api.route("POST", "/api/v1/fleet/rollouts/roll-1/decisions", {
      json: { decision: { action: "promote", from_revision: 4, to_state: "active" }, revision: 5, rollout: { id: "roll-1", access_point: "ap1", bundles: [], rings: [], required_evidence: [], freshness: {} }, notices: [] },
    });
    api.route("PUT", "/api/v1/fleet/devices/dev-1", {
      json: { id: "dev-1", revision: 4, spec: { id: "dev-1", principal_id: "u1", agent: "claude-code", binding: {}, enrollment_id: "e1", ring: "stable", os: "linux", enrolled_at: "2026-01-01T00:00:00Z", enrolled_by: "admin" } },
    });
    api.route("POST", "/api/v1/fleet/receipts", {
      json: { device_id: "dev-1", kind: "content_policy", applied: true, replayed: false, outcome: "enforced", claim: "rule_matched", hook: "policy/guard" },
    });

    const ringPage = await client.listFleetRingsPage(10);
    expect(ringPage.records).toHaveLength(1);
    expect(ringPage.nextCursor).toBe("next-r");

    const updatedRing = await client.putFleetRing({ id: "canary", gate: { min_devices: 1 } }, 2n);
    expect(updatedRing.revision).toBe(3);
    expect(api.requests.find((r) => r.path === "/api/v1/fleet/rings/canary")?.headers["if-match"]).toBe("2");

    const decision = await client.decideFleetRollout("roll-1", { action: "promote", reason: "healthy" }, 4);
    expect(decision.decision).toBe("promote");

    const dev = await client.updateFleetDevice("dev-1", { ring: "stable", os: "linux" }, 3);
    expect(dev.spec.ring).toBe("stable");

    const receipt = await client.submitFleetReceipt({ receipt_id: "rc-1", kind: "content_policy", observed_at: "2026-12-09T00:00:00Z" });
    expect(receipt.applied).toBe(true);
    expect(receipt.claim).toBe("rule_matched");
    expect(receipt.hook).toBe("policy/guard");
  });

  it("reads numeric rollout stages and keeps missing completeness distinct from false", async () => {
    const { api, client } = await setup();
    const report = {
      rollout_id: "roll-1", revision: 7, stage: 0, state: "active", access_point: "ap1",
      generated_at: "2026-12-09T00:00:00Z", rings: [{ ring: "canary", targeted: true }],
      devices: [{ device_id: "dev-1", ring: "canary", os: "linux", targeted: true, state: "conflict", next_action: "resolve_conflict", evidence: [] }],
    };
    api.route("GET", "/api/v1/fleet/rollouts/roll-1/status", { json: { ...report, truncated: false } });
    const status = await client.getFleetRolloutStatus("roll-1");
    expect(status.stage).toBe(0);
    expect(status.devices[0]?.next_action).toBe("resolve_conflict");
    api.route("GET", "/api/v1/fleet/rollouts/roll-2/status", { json: report });
    await expect(client.getFleetRolloutStatus("roll-2")).rejects.toThrow(/truncation flag/);
  });

  it("supports Marketplace model plane, distinct_workforce_users, cost, reported_unique_principals, and Skill activations", async () => {
    const { api, client } = await setup();
    api.route("GET", "/api/v1/marketplace", {
      json: {
        entries: [
          {
            id: "gpt-4o",
            plane: "model",
            resource_kind: "model",
            name: "gpt-4o",
            owner: { principal_id: "org" },
            visibility: "tenant",
            trust_tier: "verified",
            distinct_principals: 12,
            distinct_workforce_users: 10,
            distinct_groups: 3,
          },
        ],
        total: 1,
        limit: 50,
        offset: 0,
      },
    });
    api.route("GET", "/api/v1/marketplace/analytics", {
      json: {
        rows: [
          {
            plane: "skill",
            resource_kind: "skill",
            resource_id: "review",
            invocations: 20,
            ok_count: 19,
            error_count: 1,
            denied_count: 0,
            reported_unique_principals: 5,
            unique_principals: 7,
            unique_groups: 2,
            unknown_cost_count: 0,
            cost: [{ currency: "USD", basis: "settled", amount: "250000", scale: 6, records: 19 }],
            activations: {
              reported_activations: 10,
              corroborated_activations: 8,
              corroborated_traces: 8,
              corroborated_principals: 6,
              trigger_explicit: 7,
              trigger_proactive: 2,
              trigger_nested: 1,
              trigger_unknown: 0,
              corroborated_explicit: 6,
              corroborated_proactive: 1,
              corroborated_nested: 1,
              corroborated_trigger_unknown: 0,
              managed_cache_hit_ratio: 0.75,
              managed_uncached_input_tokens: 400,
            },
          },
        ],
        deltas: [],
        truncated: false,
      },
    });

    const cat = await client.listMarketplaceCatalog({ plane: "model", minTrustTier: "verified" });
    expect(cat.entries[0]!.plane).toBe("model");
    expect(cat.entries[0]!.distinctPrincipals).toBe(12);
    expect(cat.entries[0]!.distinctWorkforceUsers).toBe(10);

    const analytics = await client.getMarketplaceAnalytics({ plane: "skill", includeReported: true });
    expect(analytics.rows[0]!.reportedUniquePrincipals).toBe(5);
    expect(analytics.rows[0]!.cost[0]!.amountDecimal).toBe("0.250000");
    expect(analytics.rows[0]!.activations!.corroboratedActivations).toBe(8);
    expect(analytics.rows[0]!.activations!.managedCacheHitRatio).toBe(0.75);
  });

  it("supports Tenants, Platform/Readiness probes, Dashboard nullable metrics, and Runs with Idempotency-Key", async () => {
    const { api, client } = await setup();
    api.route("GET", "/api/v1/tenant", {
      json: {
        tenant: { id: "t1", revision: 1, registered: true, is_home: true, spec: { id: "t1", display_name: "T1", status: "active", isolation_tier: "shared" }, counts: { budgets: 2 } },
        tenancy_mode: "multi",
        home_tenant: "t1",
      },
    });
    api.route("GET", "/readyz", {
      json: {
        status: "ready",
        probes: [{ name: "ledger", healthy: true, status: "healthy" }, { name: "quota", healthy: true, status: "not_checked" }],
      },
    });
    api.route("GET", "/api/v1/dashboard/stats", {
      json: {
        total_instances: 4,
        running_instances: 4,
        registered_agents: 2,
        active_planes: 4,
        mcplex_instances: 1,
        a2aplex_instances: 1,
        llmplex_instances: 1,
        skillsplex_instances: 1,
        daily_cost_usd: null,
        daily_cost: [],
        daily_tokens: null,
        daily_requests: 15,
        daily_unknown_cost_records: 0,
        daily_unknown_usage_records: 0,
        usage_source: "managed",
        tool_calls_24h: null,
        delegations_recorded_total: 3,
        a2a_delegations_24h: 3,
        policy_denials_24h: 1,
      },
    });
    api.route("GET", "/api/v1/runs", {
      json: {
        runs: [
          {
            run_id: "run-1",
            tenant_id: "t1",
            agent_id: "ag-1",
            plane: "a2aplex",
            actor: "ag-1",
            subject: "alice",
            status: "paused",
            started_at: "2026-12-09T00:00:00Z",
            decisions_count: 1,
            effects_count: 1,
            unknown_effects: 0,
            obligations: 1,
            policy_violations: 0,
            budget_usd_charged: 0.05,
            budget_charged: { basis: "settled", currency: "USD", amount: "50000", scale: 6 },
            compacted: false,
          },
        ],
        scanned: 1,
        truncated: false,
        next_cursor: "cur-run",
      },
    });
    for (const action of ["redrive", "reconcile", "cancel", "signal", "compensate", "compact"]) {
      api.route("POST", `/api/v1/runs/run-1/${action}`, { status: 202, json: {} });
    }

    const cur = await client.currentTenant();
    expect(cur.tenant.id).toBe("t1");
    expect(cur.tenant.counts["budgets"]).toBe(2);

    const ready = await client.getReadiness({ verbose: true });
    expect(ready.probes[1]!.status).toBe("not_checked");

    const stats = await client.getDashboardStats();
    expect(stats.skillsplexInstances).toBe(1);
    expect(stats.dailyCostUsd).toBeNull();
    expect(stats.dailyTokens).toBeNull();

    const runs = await client.listRuns();
    expect(runs.scanned).toBe(1);
    expect(runs.truncated).toBe(false);
    expect(runs.nextCursor).toBe("cur-run");
    expect(runs.runs[0]!.budgetCharged!.amountDecimal).toBe("0.050000");

    await client.redriveRun("run-1", { idempotencyKey: "k-redrive" });
    await client.reconcileRun("run-1", { idempotencyKey: "k-reconcile" });
    await client.cancelRun("run-1", { reason: "halt" }, { idempotencyKey: "k-cancel" });
    await client.signalRun("run-1", { gate_name: "approve" }, { idempotencyKey: "k-signal" });
    await client.compensateRun("run-1", { idempotencyKey: "k-compensate" });
    await client.compactRun("run-1", { idempotencyKey: "k-compact" });
    const postReqs = api.requests.filter((r) => r.method === "POST");
    expect(postReqs.map((r) => r.headers["idempotency-key"])).toEqual([
      "k-redrive",
      "k-reconcile",
      "k-cancel",
      "k-signal",
      "k-compensate",
      "k-compact",
    ]);
  });

  it("streams Audit NDJSON export honoring AuditExportTrailer and failing closed on missing or error trailers", async () => {
    const { api, client } = await setup();
    const evt = {
      id: "ev-1",
      timestamp: "2026-12-09T00:00:00Z",
      tenant_id: "t1",
      principal_id: "alice",
      method: "PUT",
      path: "/api/v1/budgets/b1",
      action: "put",
      resource_kind: "budget",
      status_code: 200,
      duration_ms: 4,
    };
    api.route(
      "GET",
      "/api/v1/audit/export",
      {
        headers: { "Content-Type": "application/x-ndjson" },
        text: `${JSON.stringify(evt)}\n${JSON.stringify({ export_status: "complete", events: 1 })}\n`,
      },
      {
        headers: { "Content-Type": "application/x-ndjson" },
        text: `${JSON.stringify(evt)}\n${JSON.stringify({ export_status: "error", events: 1, error: "storage reset" })}\n`,
      },
      {
        headers: { "Content-Type": "application/x-ndjson" },
        text: `${JSON.stringify(evt)}\n`,
      },
    );

    const ok = await client.exportAuditEvents({ action: "put" });
    expect(ok.events).toHaveLength(1);
    expect(ok.trailer.exportStatus).toBe("complete");

    await expect(client.exportAuditEvents()).rejects.toSatisfy(
      (e: unknown) => e instanceof AiplexError && e.code === "AUDIT_EXPORT_FAILED",
    );

    await expect(client.exportAuditEvents()).rejects.toSatisfy(
      (e: unknown) => e instanceof AiplexError && e.code === "AUDIT_EXPORT_INCOMPLETE",
    );
  });

  it("supports Alerts, BudgetAdjustments (including nested adj_id and override groups), Egress, PriceCatalog, and Backfill", async () => {
    const { api, client } = await setup();
    api.route("POST", "/api/v1/alerts/webhooks/wh1/test", {
      json: { webhook_id: "wh1", event_id: "evt-1", status_code: 200, delivered: true, duration_ms: 15 },
    });
    api.route("POST", "/api/v1/budgets/b1/top-ups", {
      status: 201,
      json: { id: "adj-1", revision: 2, adjustment: { id: "adj-1", target_kind: "budget", target_id: "b1", scope_key: "principal:alice", entries: [] } },
    });
    api.route("DELETE", "/api/v1/budgets/b1/adjustments/budget%3Ateam/abc123", { status: 204 });
    api.route("POST", "/api/v1/egress/evaluate", { json: { decision: "allow", reservation_id: "rsv-1" } });
    api.route("POST", "/api/v1/egress/settle", { json: { settled: true, ledger_record_id: "ul-1" } });
    api.route("GET", "/api/v1/usage/price-catalog", {
      json: {
        source: "litellm",
        sources: ["litellm"],
        providers: ["openai"],
        meta: {},
        total: 1,
        entries: [{ provider: "openai", model: "gpt-4o", mode: "chat", upstream: "openai", per_mtok: {} }],
      },
    });
    api.route("POST", "/api/v1/usage/backfill", {
      json: { scanned: 25, priced: 20, skipped: 5, dry_run: true, next_cursor: "" },
    });

    const delivered = await client.testAlertWebhook("wh1");
    expect(delivered.delivered).toBe(true);

    const topUp = await client.createBudgetTopUp("b1", { scope_key: "principal:alice", amount: "25.00" }, 1);
    expect(topUp.revision).toBe(2);

    await client.voidBudgetAdjustmentEntry("b1", "budget:team/abc123", { revision: 2 });
    const delReq = api.requests.find((r) => r.method === "DELETE");
    expect(delReq?.path).toBe("/api/v1/budgets/b1/adjustments/budget%3Ateam/abc123");
    expect(delReq?.headers["if-match"]).toBe("2");

    const egEval = await client.evaluateEgress({ proxy_id: "p1", destination_host: "api.openai.com", destination_path: "/v1/chat/completions", method: "POST", wire_format: "openai" });
    expect(egEval.decision).toBe("allow");
    const egSettle = await client.settleEgress({ reservation_id: "rsv-1", http_status: 200 });
    expect(egSettle.settled).toBe(true);

    const entry = await client.getPriceCatalogEntry("openai/gpt-4o");
    expect(entry?.model).toBe("gpt-4o");

    const bf = await client.backfillUsageCosts({ dry_run: true });
    expect(bf.scanned).toBe(25);
    expect(bf.priced).toBe(20);
  });

  it("supports IdentityPlex OAuth/OIDC/UserProviders/Agents, SharedSkills, SharedAgents, Open A2A Gateway, Delegations H8, SkillInvocation unknown status, and tool invocation timeout=0/requestId", async () => {
    const { api, client } = await setup();
    api.route("POST", "/api/v1/identity/discover", {
      json: { discovery: { issuer: "https://idp.example", jwks_uri: "https://idp.example/jwks", suggested_preset: "oidc", suggested_kind: "user" }, iac: {} },
    });
    api.route("POST", "/api/v1/identity/oauth-profiles/gh/authorize", {
      json: { authorization_url: "https://github.com/login/oauth/authorize?...", state: "st-1", expires_at: "2026-12-09T01:00:00Z", redirect_uri: "https://cb" },
    });
    api.route("GET", "/api/v1/identity/oauth-profiles/gh/status", {
      json: { profile_id: "gh", connected: false, has_refresh_token: false, reason: "signed_out" },
    });
    api.route("GET", "/ap/ide-team/skills", {
      json: { shared_skills: [{ id: "code-review", name: "code-review", revision: 3, trust: { tier: "trusted", attested: true } }] },
    });
    api.route("GET", "/ap/ide-team/skills/code-review/bundle", {
      json: { id: "code-review", name: "code-review", version: "1.0.0", digest: "sha256:abc", files: [{ path: "SKILL.md", content: "# Review" }], trust: { tier: "trusted" } },
    });
    api.route("POST", "/api/v1/skills/invocations", {
      status: 201,
      json: { reported_at: "2026-12-09T00:00:00Z", id: "si-1", agent_id: "a1", instance_id: "i1", skill_name: "code-review", status: "unknown", started_at: "2026-12-09T00:00:00Z" },
    });
    api.route("POST", "/api/v1/a2a/shared/reviewer/invoke", {
      json: { agent_id: "reviewer", version: "1.0.0", digest: "sha256:def", request_id: "srv-1", output: "LGTM", trust: { tier: "emerging" } },
    });
    api.route("POST", "/api/v1/mcp/connections/conn1/invoke", {
      json: { content: [{ type: "text", text: "ok" }], isError: false },
    });
    api.route("POST", "/api/v1/a2a/connections/conn1/quarantine", {
      json: { quarantine: { active: true, reason: "under review" }, trust: { tier: "quarantined", quarantined: true } },
    });
    api.route("DELETE", "/api/v1/a2a/connections/conn1/quarantine", {
      json: { quarantine: { active: false }, trust: { tier: "unverified", quarantined: false } },
    });
    api.route("GET", "/api/v1/a2a/delegations", {
      json: {
        delegations: [
          {
            reported_at: "2026-12-09T00:00:00Z",
            updated_by: "callee-svc",
            updated_at: "2026-12-09T00:00:05Z",
            id: "del-1",
            caller_agent_id: "a1",
            callee_agent_id: "a2",
            caller_instance_id: "i1",
            callee_instance_id: "i2",
            task_type: "review",
            status: "completed",
            user_id: "alice",
            started_at: "2026-12-09T00:00:00Z",
          },
        ],
        next_cursor: "del-next",
      },
    });
    api.route("POST", "/ap/ap1/a2a/ag1", {
      json: { jsonrpc: "2.0", id: 1, result: { id: "task-1", status: { state: "completed" } } },
    });

    const oidc = await client.discoverOidc({ issuer: "https://idp.example" });
    expect(oidc.discovery.suggested_preset).toBe("oidc");

    expect((await client.quarantineAgentConnection("conn1", "under review")).trust).toMatchObject({ quarantined: true });
    expect((await client.clearAgentConnectionQuarantine("conn1")).trust).toMatchObject({ quarantined: false });

    const authStart = await client.startOauthAuthorization("gh");
    expect(authStart.state).toBe("st-1");
    expect(await client.getOauthStatus("gh")).toMatchObject({ connected: false, expiresAt: null, reason: "signed_out" });

    const skills = await client.listSharedSkills({ accessPoint: "ide-team", tags: { lang: "ts" }, minTrustTier: "trusted" });
    expect(skills[0]!.trust.attested).toBe(true);
    expect(api.requests.find((r) => r.path === "/ap/ide-team/skills")?.query["tag.lang"]).toBe("ts");

    const bundle = await client.getSharedSkillBundle("code-review", { accessPoint: "ide-team", version: "1.0.0" });
    expect(bundle.files[0]!.path).toBe("SKILL.md");

    const inv = await client.recordSkillInvocation({ agent_id: "a1", instance_id: "i1", skill_name: "code-review", status: "unknown" });
    expect(inv.status).toBe("unknown");

    const saRes = await client.invokeSharedAgent("reviewer", { input: "check" }, { clientRequestId: "cli-req-1", tags: { b: "2", a: "1" } });
    expect(saRes.output).toBe("LGTM");
    const saReq = api.requests.find((r) => r.path === "/api/v1/a2a/shared/reviewer/invoke")!;
    expect(saReq.headers["x-request-id"]).toMatch(/^[0-9a-f-]{36}$/i);
    expect(saReq.headers["x-client-request-id"]).toBe("cli-req-1");
    expect(saReq.headers["x-aiplex-tags"]).toBe("a=1,b=2");

    const toolRes = await client.callConnectionTool("conn1", { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name: "echo" } }, { requestId: "my-req-id" });
    expect(toolRes.content).toHaveLength(1);
    const toolReq = api.requests.find((r) => r.path === "/api/v1/mcp/connections/conn1/invoke")!;
    expect(toolReq.headers["x-request-id"]).toBe("my-req-id");

    const delPage = await client.listDelegationsPage({ limit: 10 });
    expect(delPage.nextCursor).toBe("del-next");
    expect(delPage.delegations[0]!.updatedBy).toBe("callee-svc");
    expect(delPage.delegations[0]!.updatedAt).toBe("2026-12-09T00:00:05Z");

    const taskRes = await client.sendA2aTask("ap1", "ag1", { message: "hello" });
    expect((taskRes.result as Record<string, unknown>)["id"]).toBe("task-1");
  });

  it("supports Unit 3 egress transformed bodies, SSE response_text, and RFC 9470 step-up fields", async () => {
    const { api, client } = await setup();
    api.route("POST", "/api/v1/egress/evaluate", {
      json: {
        decision: "require_approval",
        code: "APPROVAL_REQUIRED",
        elevation_id: "elv-ts-1",
        www_authenticate: 'Bearer error="insufficient_user_authentication", elevation_id="elv-ts-1"',
        transformed_body: { messages: [{ role: "user", content: "[REDACTED]" }] },
      },
    });
    api.route("POST", "/api/v1/egress/settle", {
      json: {
        settled: true,
        decision: "deny",
        hook_decision: "deny",
        transformed_text: 'data: {"delta":"[REDACTED]"}\n\n',
        transformed_body: { output: "redacted" },
      },
    });

    const evalRes = await client.evaluateEgress({
      proxy_id: "swp-1",
      destination_host: "api.openai.com",
      destination_path: "/v1/chat/completions",
      method: "POST",
      wire_format: "openai-chat",
      body: { model: "gpt-4o" },
    });
    expect(evalRes.decision).toBe("require_approval");
    expect(evalRes.elevation_id).toBe("elv-ts-1");
    expect(evalRes.www_authenticate).toContain("elv-ts-1");
    expect(evalRes.transformed_body).toEqual({ messages: [{ role: "user", content: "[REDACTED]" }] });

    const settleRes = await client.settleEgress({
      reservation_id: "res-ts-1",
      http_status: 200,
      response_content_type: "text/event-stream",
      response_text: 'data: {"delta":"secret"}\n\n',
    });
    const settleReq = api.requests.find((r) => r.path === "/api/v1/egress/settle")!;
    expect((settleReq.body as Record<string, unknown>)["response_text"]).toBe('data: {"delta":"secret"}\n\n');
    expect(settleRes.decision).toBe("deny");
    expect(settleRes.transformed_text).toBe('data: {"delta":"[REDACTED]"}\n\n');
    expect(settleRes.transformed_body).toEqual({ output: "redacted" });
  });
});
