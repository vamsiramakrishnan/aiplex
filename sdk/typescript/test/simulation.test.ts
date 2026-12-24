import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { AiplexClient, AiplexError, parseSimulation } from "../src/index.js";
import { startFakeApi } from "./helpers/fakeServer.js";

const fixture = JSON.parse(readFileSync(new URL("../../../schemas/control-plane/testdata/simulation.json", import.meta.url), "utf8"));
const request = { model: fixture.model, candidate: { id: "preview", scope: { kind: "tenant" }, mode: "enforce" } };

describe("access point simulation", () => {
  it("sends the draft once and decodes the shared fixture", async () => {
    const api = await startFakeApi();
    try {
      api.route("POST", "/api/v1/access-points/local/simulate", { json: fixture });
      const client = new AiplexClient({ baseUrl: api.url, token: "test" });
      expect(await client.simulateAccessPoint("local", request)).toEqual(fixture);
      expect(api.requests.map(r => r.body)).toEqual([request]);
      await expect(client.simulateAccessPoint("local/a", request)).rejects.toThrow();
    } finally { await api.close(); }
  });

  it("rejects stale, ambiguous or incomplete results", () => {
    const [first, second] = fixture.candidates;
    const unknown = { ...second, decision: "uncertain" };
    for (const patch of [
      { outcome: "blocked" }, { model: "other" }, { access_point_id: "other" }, { notes: [] },
      { candidates: null }, { candidates: [] }, { candidates: [unknown, first] },
      { candidates: [{ ...first, breaker: "open" }] }, { candidates: [{ ...first, budget_known: false }] },
      { candidates: [{ ...first, code: 503 }] }, { candidates: [{ ...first, price_amount: "NaN" }] }, { candidates: [{ ...first, price_known: "false" }] }, { candidates: [{ ...first, decision: "unknown" }] },
    ]) expect(() => parseSimulation({ ...fixture, ...patch }, "local", request.model)).toThrow(AiplexError);
    const mixed = { ...fixture, candidates: [unknown, first], outcome: "uncertain" };
    expect(parseSimulation(mixed, "local", request.model).outcome).toBe("uncertain");
  });
});
