import { describe, it, expect, beforeEach, afterEach } from "vitest";
import {
  AiplexClient,
  assertCanonicalSpecification,
  parseBudgetPreview,
  parseBudgetSpec,
  parseUsageRecord,
  toWireBudgetPreview,
  type BudgetPreviewConflict,
  type BudgetPreviewOverrideGroup,
  type BudgetPreviewResolvedWindow,
  type BudgetPreviewSuperseded,
} from "../src/index.js";
import { startFakeApi, type FakeApi } from "./helpers/fakeServer.js";

const MEMBER = {
  id: "team",
  unit: "cost",
  currency: "USD",
  limit: "250.000000",
  spent: "12.500000",
  reserved: "1.000000",
  remaining: "236.500000",
  window: { start: "2026-11-01T00:00:00Z", end: "2026-12-01T00:00:00Z" },
};

describe("budgets", () => {
  let api: FakeApi;
  let client: AiplexClient;

  beforeEach(async () => {
    api = await startFakeApi();
    client = new AiplexClient({ baseUrl: api.url, token: "test-token" });
  });

  afterEach(async () => {
    await api.close();
  });

  it("reads member and operator status views; operator fields are null, not zero", async () => {
    api.route("GET", "/api/v1/budgets/team/status", { json: MEMBER });
    api.route("GET", "/api/v1/budgets/org/status", {
      json: { ...MEMBER, unknown_cost_requests: 3, estimated_requests: 2, children: [{ id: "c" }] },
    });
    const member = await client.getBudgetStatus("team");
    expect(member.spent).toBe("12.500000");
    expect(member.remaining).toBe("236.500000");
    expect(member.windowEnd).toBe("2026-12-01T00:00:00Z");
    expect(member.unknownCostRequests).toBeNull();
    expect(member.estimatedRequests).toBeNull();
    expect(member.children).toEqual([]);
    const op = await client.getBudgetStatus("org");
    expect(op.unknownCostRequests).toBe(3);
    expect(op.estimatedRequests).toBe(2);
    expect(op.children).toEqual([{ id: "c" }]);
    await expect(client.getBudgetStatus("")).rejects.toThrow();
  });

  it("asks for top spenders on request only", async () => {
    api.route("GET", "/api/v1/budgets/team/status", { json: { ...MEMBER, top_spenders: [{ principal_id: "alice" }] } });
    await client.getBudgetStatus("team");
    expect(api.requests.at(-1)!.query).toEqual({});
    const st = await client.getBudgetStatus("team", { includeTopSpenders: true });
    expect(api.requests.at(-1)!.query).toEqual({ include_top_spenders: "true" });
    expect(st.topSpenders).toEqual([{ principal_id: "alice" }]);
  });

  it("filters usage by budget and parses budget_ids", async () => {
    api.route("GET", "/api/v1/usage/records", { json: { records: [{ id: "ul_1", budget_ids: ["org", "team"] }] } });
    const page = await client.listUsageRecords({ budgetId: "team" });
    expect(page.records[0]?.budgetIds).toEqual(["org", "team"]);
    expect(api.requests.at(-1)?.query["budget_id"]).toBe("team");
    expect(parseUsageRecord({ id: "ul_2" }).budgetIds).toEqual([]);
  });

  it("parses custom window anchor and 1P/3P member selectors while rejecting invalid types or aliases", () => {
    const spec = parseBudgetSpec({
      id: "multi-1p",
      windows: [
        {
          id: "biweekly",
          limit: { unit: "cost", currency: "USD", amount: "75.00" },
          window: { kind: "tumbling", hours: 336, anchor: "2026-03-10T06:00:00Z" },
        },
      ],
      members: {
        principals: ["alice"],
        surfaces: ["vertex-shared"],
        model_prefixes: ["gemini-", "claude-"],
      },
    });
    expect(spec.windows?.[0]?.window.anchor).toBe("2026-03-10T06:00:00Z");
    expect(spec.members?.surfaces).toEqual(["vertex-shared"]);
    expect(spec.members?.model_prefixes).toEqual(["gemini-", "claude-"]);

    expect(() =>
      parseBudgetSpec({
        id: "bad-anchor",
        limit: { unit: "requests", amount: "10" },
        window: { kind: "tumbling", hours: 24, anchor: 123 },
      }),
    ).toThrow(/expected string/);
    expect(() =>
      assertCanonicalSpecification("Budget", {
        id: "alias-test",
        window: { kind: "tumbling", hours: 24, Anchor: "2026-03-10T06:00:00Z" },
      }),
    ).toThrow(/canonical spelling/);
    expect(() =>
      assertCanonicalSpecification("Budget", {
        id: "alias-test",
        members: { Surfaces: ["vertex-shared"] },
      }),
    ).toThrow(/canonical spelling/);
    expect(() =>
      assertCanonicalSpecification("Budget", {
        id: "alias-test",
        members: { Model_prefixes: ["gemini-"] },
      }),
    ).toThrow(/canonical spelling/);
  });

  it("serializes surface in toWireBudgetPreview and parses enhanced preview diagnostics with clean omission when absent", () => {
    expect(
      toWireBudgetPreview({
        subject: { principal: "alice" },
        surface: "vertex-shared",
      }),
    ).toEqual({
      subject: { principal: "alice" },
      surface: "vertex-shared",
    });
    expect(
      toWireBudgetPreview({
        subject: { principal: "alice" },
        surface: "",
      }),
    ).toEqual({
      subject: { principal: "alice" },
    });

    // Legacy server omits all new optional fields.
    const legacy = parseBudgetPreview({
      hypothetical: true,
      plane: "llmplex",
      draws: [
        {
          id: "legacy-budget",
          direct: true,
          unit: "requests",
          limit: "100",
          window: { kind: "calendar", unit: "day" },
        },
      ],
      skipped: [],
      notes: [],
    });
    expect("surface" in legacy).toBe(false);
    expect("superseded" in legacy).toBe(false);
    expect("overrideGroups" in legacy).toBe(false);
    expect("conflicts" in legacy).toBe(false);
    const legacyDraw = legacy.draws[0]!;
    expect("counterScope" in legacyDraw).toBe(false);
    expect("windowStart" in legacyDraw).toBe(false);
    expect("windowEnd" in legacyDraw).toBe(false);
    expect("resolvedWindows" in legacyDraw).toBe(false);

    // Enhanced server includes resolved_windows, counter_scope, override_groups, superseded, and conflicts.
    const rw: BudgetPreviewResolvedWindow = {
      windowStart: "2026-03-10T06:00:00Z",
      windowEnd: "2026-03-24T06:00:00Z",
      unit: "requests",
      limit: "100",
    };
    const sup: BudgetPreviewSuperseded = {
      id: "low-tier",
      overrideGroup: "tiers",
      precedence: 0,
      winnerId: "high-tier",
      winnerPrecedence: 10,
    };
    const conflict: BudgetPreviewConflict = {
      overrideGroup: "tie-grp",
      precedence: 20,
      budgetIds: ["tie-a", "tie-b"],
      message: "equal precedence",
    };
    const group: BudgetPreviewOverrideGroup = {
      overrideGroup: "tie-grp",
      conflict,
    };
    const enhanced = parseBudgetPreview({
      hypothetical: true,
      plane: "llmplex",
      surface: "vertex-shared",
      draws: [
        {
          id: "high-tier",
          direct: true,
          reasons: ["surface:vertex-shared"],
          unit: "requests",
          limit: "100",
          window: { kind: "tumbling", hours: 336, anchor: "2026-03-10T06:00:00Z" },
          window_start: "2026-03-10T06:00:00Z",
          window_end: "2026-03-24T06:00:00Z",
          resolved_windows: [
            {
              window_start: "2026-03-10T06:00:00Z",
              window_end: "2026-03-24T06:00:00Z",
              unit: "requests",
              limit: "100",
            },
          ],
          counter_scope: "budget",
        },
      ],
      skipped: [],
      superseded: [
        {
          id: "low-tier",
          override_group: "tiers",
          precedence: 0,
          winner_id: "high-tier",
          winner_precedence: 10,
        },
      ],
      override_groups: [
        {
          override_group: "tie-grp",
          conflict: {
            override_group: "tie-grp",
            precedence: 20,
            budget_ids: ["tie-a", "tie-b"],
            message: "equal precedence",
          },
        },
      ],
      conflicts: [
        {
          override_group: "tie-grp",
          precedence: 20,
          budget_ids: ["tie-a", "tie-b"],
          message: "equal precedence",
        },
      ],
      notes: [],
    });
    expect(enhanced.surface).toBe("vertex-shared");
    expect(enhanced.draws[0]!.counterScope).toBe("budget");
    expect(enhanced.draws[0]!.resolvedWindows).toEqual([rw]);
    expect("windowId" in enhanced.draws[0]!.resolvedWindows![0]!).toBe(false);
    expect("currency" in enhanced.draws[0]!.resolvedWindows![0]!).toBe(false);
    expect(enhanced.superseded).toEqual([sup]);
    expect("displayName" in enhanced.superseded![0]!).toBe(false);
    expect("reasons" in enhanced.superseded![0]!).toBe(false);
    expect(enhanced.overrideGroups).toEqual([group]);
    expect("winnerId" in enhanced.overrideGroups![0]!).toBe(false);
    expect("winnerPrecedence" in enhanced.overrideGroups![0]!).toBe(false);
    expect("superseded" in enhanced.overrideGroups![0]!).toBe(false);
    expect(enhanced.conflicts).toEqual([conflict]);

    const multiWindow = parseBudgetPreview({
      hypothetical: true,
      plane: "llmplex",
      draws: [
        {
          id: "multi-draw",
          direct: true,
          unit: "cost",
          currency: "USD",
          limit: "250.00",
          window: {},
          windows: [
            {
              id: "burst-5h",
              limit: { unit: "cost", currency: "USD", amount: "25.00" },
              window: { kind: "rolling", hours: 5 },
            },
            {
              id: "cycle-14d",
              limit: { unit: "cost", currency: "USD", amount: "250.00" },
              window: { kind: "tumbling", hours: 336, anchor: "2026-03-01T00:00:00Z" },
            },
          ],
        },
      ],
      skipped: [],
      notes: [],
    });
    expect(multiWindow.draws[0]!.window).toEqual({ kind: "rolling", hours: 5 });
    expect(multiWindow.draws[0]!.windows).toEqual([
      {
        id: "burst-5h",
        limit: { unit: "cost", currency: "USD", amount: "25.00" },
        window: { kind: "rolling", hours: 5 },
      },
      {
        id: "cycle-14d",
        limit: { unit: "cost", currency: "USD", amount: "250.00" },
        window: { kind: "tumbling", hours: 336, anchor: "2026-03-01T00:00:00Z" },
      },
    ]);

    expect(() =>
      parseBudgetPreview({
        hypothetical: true,
        plane: "llmplex",
        draws: [
          {
            id: "single-empty-window",
            direct: true,
            unit: "requests",
            limit: "10",
            window: {},
          },
        ],
        skipped: [],
        notes: [],
      }),
    ).toThrow(/expected string/);
  });
});
