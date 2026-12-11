import { describe, expect, it, vi } from "vitest";
import {
  AiplexClient,
  AiplexError,
  parseAccessPointModel,
  parseBudgetSpec,
  parseUsageRecord,
  parseUsageSummaryGroup,
  toWireAccessPointSpec,
} from "../src/index.js";

function makeSummaryGroupWire(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    key: { billing_tier: "batch" },
    labels: {},
    bucket_start: null,
    records: 4,
    requests: 4,
    errors: 0,
    denied: 0,
    unknown_status: 0,
    distinct_principals: 1,
    distinct_workforce_users: 1,
    distinct_actors: 1,
    unknown_usage_records: 0,
    unknown_cost_records: 0,
    tokens: { input: 1000, output: 200 },
    tokens_unknown: {},
    cost: [],
    cached_response_records: 0,
    ...overrides,
  };
}

describe("Enterprise FinOps, self-service, discounts, seats, and export", () => {
  it("supports Budget.metering_basis, AccessPointModel.capabilities, and wire emission rules", () => {
    const budget = parseBudgetSpec({
      id: "eng-usd",
      limit: { unit: "usd", amount: "500.00" },
      window: { kind: "calendar", unit: "month" },
      metering_basis: "net",
    });
    expect(budget.metering_basis).toBe("net");

    const modelWithCaps = parseAccessPointModel({
      name: "gemini-2.5-pro",
      surface_ref: "vertex",
      capabilities: {
        input_token_limit: 1048576,
        output_token_limit: 65536,
        thinking_supported: true,
        default_tier: "pro",
      },
    });
    expect(modelWithCaps.capabilities).toEqual({
      input_token_limit: 1048576,
      output_token_limit: 65536,
      thinking_supported: true,
      default_tier: "pro",
    });

    const wireWithCaps = toWireAccessPointSpec({
      id: "ap-1",
      models: [modelWithCaps],
      tools: [],
      agents: [],
    });
    expect((wireWithCaps["models"] as Array<Record<string, unknown>>)[0]?.["capabilities"]).toEqual({
      input_token_limit: 1048576,
      output_token_limit: 65536,
      thinking_supported: true,
      default_tier: "pro",
    });

    const modelWithoutCaps = parseAccessPointModel({
      name: "gpt-4o",
      surface_ref: "openai",
    });
    expect(modelWithoutCaps.capabilities).toBeNull();
    const wireWithoutCaps = toWireAccessPointSpec({
      id: "ap-2",
      models: [modelWithoutCaps],
      tools: [],
      agents: [],
    });
    expect(
      Object.prototype.hasOwnProperty.call(
        (wireWithoutCaps["models"] as Array<Record<string, unknown>>)[0] ?? {},
        "capabilities",
      ),
    ).toBe(false);
  });

  it("parses UsageRecord and UsageSummaryGroup FinOps fields and preserves unknown vs zero", () => {
    const rec = parseUsageRecord({
      id: "rec-1",
      billing_tier: "batch",
      workflow_loop: "ci",
      actor_origin: "harness",
      gross_cost_usd: "1.2500",
      net_cost_usd: "1.0000",
      discount_id: "ent-2026",
      discount_pct: "20.0",
      productivity: {
        tool_calls_accepted: 5,
        tool_calls_modified: 1,
        tool_calls_rejected: 0,
        pr_correlation_id: "org/repo#42",
        pr_state: "merged",
      },
    });
    expect(rec.billingTier).toBe("batch");
    expect(rec.workflowLoop).toBe("ci");
    expect(rec.actorOrigin).toBe("harness");
    expect(rec.grossCostUsd).toBe("1.2500");
    expect(rec.netCostUsd).toBe("1.0000");
    expect(rec.discountId).toBe("ent-2026");
    expect(rec.discountPct).toBe("20.0");
    expect(rec.productivity).toMatchObject({
      toolCallsAccepted: 5,
      toolCallsModified: 1,
      toolCallsRejected: 0,
      prCorrelationId: "org/repo#42",
      prState: "merged",
    });

    const unknownRec = parseUsageRecord({ id: "rec-unknown" });
    expect(unknownRec.grossCostUsd).toBeNull();
    expect(unknownRec.netCostUsd).toBeNull();
    expect(unknownRec.discountId).toBeNull();
    expect(unknownRec.discountPct).toBeNull();
    expect(unknownRec.productivity).toBeNull();

    const grp = parseUsageSummaryGroup(
      makeSummaryGroupWire({
        gross_cost_usd: "10.00",
        net_cost_usd: "8.00",
        unknown_gross_cost_records: 2,
        unknown_net_cost_records: 2,
        productivity: {
          tool_calls_accepted: 8,
          tool_calls_modified: 2,
          tool_calls_rejected: 0,
          pr_correlated_events: 1,
          tool_acceptance_rate: null,
        },
      }),
    );
    expect(grp.grossCostUsd).toBe("10.00");
    expect(grp.netCostUsd).toBe("8.00");
    expect(grp.unknownGrossCostRecords).toBe(2);
    expect(grp.unknownNetCostRecords).toBe(2);
    expect(grp.productivity).toMatchObject({
      toolCallsAccepted: 8,
      toolCallsModified: 2,
      toolCallsRejected: 0,
      prCorrelatedEvents: 1,
      toolAcceptanceRate: null,
    });
  });

  it("sends FinOps UsageFilter fields and group_by dimensions on listUsageRecords and usageSummary", async () => {
    const fetcher = vi.fn().mockImplementation(async (input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname.endsWith("/summary")) {
        return new Response(
          JSON.stringify({ group_by: ["billing_tier", "workflow_loop", "actor_origin"], groups: [], records_scanned: 0, truncated: false }),
          { status: 200 },
        );
      }
      return new Response(JSON.stringify({ records: [], next_cursor: null }), { status: 200 });
    });
    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "tok", fetch: fetcher });

    await client.listUsageRecords({
      billingTier: "batch",
      workflowLoop: "background",
      actorOrigin: "harness",
    });
    const listUrl = new URL(String(fetcher.mock.calls[0]![0]));
    expect(listUrl.searchParams.get("billing_tier")).toBe("batch");
    expect(listUrl.searchParams.get("workflow_loop")).toBe("background");
    expect(listUrl.searchParams.get("actor_origin")).toBe("harness");

    await client.usageSummary(
      { billing_tier: "realtime", workflow_loop: "interactive", actor_origin: "direct" },
      { groupBy: ["billing_tier", "workflow_loop", "actor_origin"] },
    );
    const summaryUrl = new URL(String(fetcher.mock.calls[1]![0]));
    expect(summaryUrl.searchParams.get("billing_tier")).toBe("realtime");
    expect(summaryUrl.searchParams.get("workflow_loop")).toBe("interactive");
    expect(summaryUrl.searchParams.get("actor_origin")).toBe("direct");
    expect(summaryUrl.searchParams.get("group_by")).toBe("billing_tier,workflow_loop,actor_origin");
  });

  it("handles bulkBudgetAdjustments, /me endpoints, top-up workflows, and recordUsageProductivity", async () => {
    const requests: Array<{ method: string; url: string; body: unknown }> = [];
    const fetcher = vi.fn().mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input));
      const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
      requests.push({ method: init?.method ?? "GET", url: url.toString(), body });
      if (url.pathname === "/api/v1/budgets/b1/adjustments:bulk") {
        return new Response(
          JSON.stringify({
            id: "batch-1",
            budget_id: "b1",
            idempotency_key: "ik-1",
            request_sha256: "sha",
            created_at: "2026-12-01T00:00:00Z",
            total: 1,
            applied: 1,
            failed: 0,
            results: [{ row: 0, scope_key: "user:alice", status: "applied" }],
          }),
          { status: 200 },
        );
      }
      if (url.pathname === "/api/v1/me/budgets") {
        return new Response(
          JSON.stringify({
            principal_id: "alice",
            as_of: "2026-12-01T00:00:00Z",
            budgets: null,
            summary: null,
          }),
          { status: 200 },
        );
      }
      if (url.pathname === "/api/v1/me/usage") {
        return new Response(
          JSON.stringify({
            principal_id: "alice",
            bucket: "day",
            by_model: null,
            by_billing_tier: [makeSummaryGroupWire()],
            by_workflow_loop: null,
            by_window: null,
            totals: makeSummaryGroupWire({ key: {} }),
            records_scanned: 4,
            truncated: false,
            completeness: { complete: true, known_write_failures: 0 },
          }),
          { status: 200 },
        );
      }
      if (url.pathname === "/api/v1/me/top-up-requests" || url.pathname === "/api/v1/top-up-requests") {
        if ((init?.method ?? "GET") === "GET") {
          return new Response(JSON.stringify({ top_up_requests: null }), { status: 200 });
        }
        return new Response(
          JSON.stringify({
            id: "tu-1",
            tenant_id: "t1",
            budget_id: "b1",
            scope_key: "user:alice",
            principal_id: "alice",
            unit: "usd",
            requested_amount: "25.00",
            justification: "sprint",
            status: "pending",
            created_at: "2026-12-01T00:00:00Z",
            updated_at: "2026-12-01T00:00:00Z",
            expires_at: "2026-12-08T00:00:00Z",
          }),
          { status: 201 },
        );
      }
      if (url.pathname === "/api/v1/top-up-requests/tu-1" || url.pathname === "/api/v1/top-up-requests/tu-1/decide") {
        return new Response(
          JSON.stringify({
            id: "tu-1",
            tenant_id: "t1",
            budget_id: "b1",
            scope_key: "user:alice",
            principal_id: "alice",
            unit: "usd",
            requested_amount: "25.00",
            approved_amount: "20.00",
            justification: "sprint",
            status: "approved",
            created_at: "2026-12-01T00:00:00Z",
            updated_at: "2026-12-01T01:00:00Z",
            expires_at: "2026-12-08T00:00:00Z",
          }),
          { status: 200 },
        );
      }
      if (url.pathname === "/api/v1/usage/productivity") {
        return new Response(
          JSON.stringify({
            id: "rec-prod",
            productivity: { tool_calls_accepted: 4, pr_correlation_id: "org/repo#7", pr_state: "open" },
          }),
          { status: 201 },
        );
      }
      return new Response("not found", { status: 404 });
    });

    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "tok", fetch: fetcher });

    const bulk = await client.bulkBudgetAdjustments("b1", {
      idempotency_key: "ik-1",
      mode: "top_up",
      unit: "usd",
      items: [{ scope_key: "user:alice", amount: "10.00" }],
    });
    expect(bulk.applied).toBe(1);

    const myBudgets = await client.getMyBudgets();
    expect(myBudgets.budgets).toEqual([]);
    expect(myBudgets.summary).toEqual([]);

    const myUsage = await client.getMyUsage({
      principalId: "alice",
      bucket: "day",
      billingTier: "batch",
      workflowLoop: "ci",
      mergeSources: false,
    });
    expect(myUsage.by_model).toEqual([]);
    expect(myUsage.by_billing_tier).toHaveLength(1);
    const myUsageUrl = new URL(requests[2]!.url);
    expect(myUsageUrl.searchParams.get("merge_sources")).toBe("false");
    expect(myUsageUrl.searchParams.get("billing_tier")).toBe("batch");
    expect(myUsageUrl.searchParams.get("workflow_loop")).toBe("ci");

    expect((await client.listMyTopUpRequests({ status: "pending", limit: 10 })).top_up_requests).toEqual([]);
    const created = await client.createMyTopUpRequest({
      budget_id: "b1",
      requested_amount: "25.00",
      justification: "sprint",
    });
    expect(created.status).toBe("pending");
    expect((await client.listTopUpRequests({ budgetId: "b1" })).top_up_requests).toEqual([]);
    expect((await client.getTopUpRequest("tu-1")).status).toBe("approved");
    expect((await client.decideTopUpRequest("tu-1", { decision: "approve", approved_amount: "20.00" })).approved_amount).toBe("20.00");

    const prod = await client.recordUsageProductivity({
      client_request_id: "cr-1",
      tool_calls_accepted: 4,
      pr_correlation_id: "org/repo#7",
      pr_state: "open",
    });
    expect(prod.productivity?.toolCallsAccepted).toBe(4);
    expect(prod.productivity?.prCorrelationId).toBe("org/repo#7");
  });

  it("preserves CSV and JSONL output from exportUsage without JSON parsing, sends tag filters, and surfaces API errors", async () => {
    const csvPayload = "principal_id,gross_cost_usd,net_cost_usd\nalice,1.50,1.20\n";
    const jsonlPayload = '{"principal_id":"alice","net_cost_usd":"1.20"}\n{"principal_id":"bob","net_cost_usd":null}\n';
    const seenUrls: string[] = [];

    const fetcher = vi.fn().mockImplementation(async (input: RequestInfo | URL) => {
      const url = new URL(String(input));
      seenUrls.push(url.toString());
      const fmt = url.searchParams.get("format");
      if (fmt === "csv") {
        return new Response(csvPayload, { status: 200, headers: { "Content-Type": "text/csv" } });
      }
      if (fmt === "jsonl") {
        return new Response(jsonlPayload, { status: 200, headers: { "Content-Type": "application/x-ndjson" } });
      }
      return new Response(JSON.stringify({ code: "INVALID_QUERY", message: "bad filter" }), {
        status: 400,
        headers: { "Content-Type": "application/json" },
      });
    });

    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "tok", fetch: fetcher });

    const csv = await client.exportUsage(
      { billingTier: "batch", workflowLoop: "ci", actorOrigin: "harness", tags: { env: "prod" } },
      {
        format: "csv",
        group: "summary",
        by: ["billing_tier", "tag:env"],
        bucket: "day",
        mergeSources: false,
        includeZeroUsageSeats: true,
        tags: { team: "platform" },
      },
    );
    expect(csv).toBe(csvPayload);
    const csvUrl = new URL(seenUrls[0]!);
    expect(csvUrl.searchParams.get("format")).toBe("csv");
    expect(csvUrl.searchParams.get("group")).toBe("summary");
    expect(csvUrl.searchParams.get("by")).toBe("billing_tier,tag:env");
    expect(csvUrl.searchParams.get("bucket")).toBe("day");
    expect(csvUrl.searchParams.get("merge_sources")).toBe("false");
    expect(csvUrl.searchParams.get("include_zero_usage_seats")).toBe("true");
    expect(csvUrl.searchParams.get("billing_tier")).toBe("batch");
    expect(csvUrl.searchParams.get("workflow_loop")).toBe("ci");
    expect(csvUrl.searchParams.get("actor_origin")).toBe("harness");
    expect(csvUrl.searchParams.get("tag.env")).toBe("prod");
    expect(csvUrl.searchParams.get("tag.team")).toBe("platform");

    const jsonl = await client.exportUsage(undefined, { format: "jsonl", groupBy: ["model_id"] });
    expect(jsonl).toBe(jsonlPayload);

    await expect(client.exportUsage(undefined, { format: "parquet" })).rejects.toThrow(TypeError);
    await expect(client.exportUsage(undefined, { groupBy: ["model_id"], by: ["provider"] })).rejects.toThrow(TypeError);
    await expect(client.exportUsage()).rejects.toBeInstanceOf(AiplexError);
  });

  it("handles contract discounts and licensed seats CRUD & bulk updates", async () => {
    const calls: Array<{ method: string; path: string; ifMatch: string | null; active: string | null }> = [];
    const fetcher = vi.fn().mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input));
      const headers = new Headers(init?.headers);
      calls.push({
        method: init?.method ?? "GET",
        path: url.pathname,
        ifMatch: headers.get("If-Match"),
        active: url.searchParams.get("active"),
      });
      if (url.pathname === "/api/v1/usage/discounts" && (init?.method ?? "GET") === "GET") {
        return new Response("null", { status: 200 });
      }
      if (url.pathname.startsWith("/api/v1/usage/discounts/")) {
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        return new Response(
          JSON.stringify({
            id: "disc-1",
            revision: 2,
            spec: { id: "disc-1", effective_from: "2026-01-01T00:00:00Z", discount_pct: "12.5" },
          }),
          { status: 200 },
        );
      }
      if (url.pathname === "/api/v1/usage/licensed-seats" && (init?.method ?? "GET") === "GET") {
        return new Response("null", { status: 200 });
      }
      if (url.pathname === "/api/v1/usage/licensed-seats" && init?.method === "PUT") {
        return new Response(JSON.stringify({ total: 2, created: 1, updated: 1, failed: 0, errors: null }), {
          status: 200,
        });
      }
      if (url.pathname.startsWith("/api/v1/usage/licensed-seats/")) {
        if (init?.method === "DELETE") return new Response(null, { status: 204 });
        return new Response(
          JSON.stringify({
            id: "alice",
            revision: 4,
            spec: { principal_id: "alice", active: true, license_tier: "enterprise" },
          }),
          { status: 200 },
        );
      }
      return new Response("{}", { status: 404 });
    });

    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "tok", fetch: fetcher });

    expect(await client.listContractDiscounts()).toEqual([]);
    const d1 = await client.putContractDiscount({
      id: "disc-1",
      effective_from: "2026-01-01T00:00:00Z",
      discount_pct: "12.5",
    });
    expect(d1.revision).toBe(2);
    expect(calls[1]!.ifMatch).toBe("0");

    await client.putContractDiscount(
      "disc-1",
      { id: "disc-1", effective_from: "2026-01-01T00:00:00Z", discount_pct: "12.5" },
      2,
    );
    expect(calls[2]!.ifMatch).toBe("2");
    await client.getContractDiscount("disc-1");
    await client.deleteContractDiscount("disc-1", 2);
    expect(calls[4]!.ifMatch).toBe("2");

    expect(await client.listLicensedSeats({ active: false })).toEqual([]);
    expect(calls[5]!.active).toBe("false");

    const bulkSeats = await client.bulkPutLicensedSeats({
      seats: [
        { principal_id: "alice", active: true },
        { principal_id: "bob", active: false },
      ],
    });
    expect(bulkSeats.created).toBe(1);
    expect(calls[6]!.ifMatch).toBeNull();

    const seat = await client.putLicensedSeat("alice", { principal_id: "alice", active: true });
    expect(seat.spec.principal_id).toBe("alice");
    expect(calls[7]!.ifMatch).toBe("0");
    await client.getLicensedSeat("alice");
    await client.deleteLicensedSeat("alice", 4);
    expect(calls[9]!.ifMatch).toBe("4");
  });

  it("renders MDM requests with flash_lite tier and receives Egress/Tenant self-service URLs cleanly", async () => {
    const fetcher = vi.fn().mockImplementation(async (input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname.endsWith("/mdm/render")) {
        return new Response(JSON.stringify({ mdm_target: "jamf", os: "macos", files: [] }), { status: 200 });
      }
      return new Response(
        JSON.stringify({
          decision: "deny",
          reason_code: "BUDGET_EXHAUSTED",
          self_service_top_up_url: "https://aiplex.invalid/me/top-up-requests",
        }),
        { status: 200 },
      );
    });
    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "tok", fetch: fetcher });

    await client.renderMdm({
      access_point_id: "ap-1",
      base_url: "https://aiplex.invalid",
      mdm_target: "jamf",
      os: "macos",
      clients: ["claude-code"],
      guardrails: {},
      model_tiers: { flash_lite: "mock-gpt-mini" },
    });
    const egress = await client.evaluateEgress({
      proxy_id: "p1",
      destination_host: "api.openai.com",
      destination_path: "/v1/responses",
      method: "POST",
      wire_format: "openai",
    });
    expect(egress.self_service_top_up_url).toBe("https://aiplex.invalid/me/top-up-requests");
  });
});
