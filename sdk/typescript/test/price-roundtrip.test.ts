import { readFileSync } from "node:fs";
import { describe, expect, it, vi } from "vitest";
import { AiplexClient } from "../src/index.js";
import { parseModelPrice, toWireModelPrice } from "../src/models.js";

// schemas/control-plane/testdata/price_full.json sets every price field the API
// accepts. A price read and written back keeps the fields the SDK does not model.
const PRICE = (JSON.parse(readFileSync(new URL("../../../schemas/control-plane/testdata/price_full.json", import.meta.url), "utf8")) as { price: Record<string, unknown> }).price;

const withFuture = (): Record<string, unknown> => ({ ...structuredClone(PRICE), x_future_selector: { region: "eu" } });

describe("model price round trip", () => {
  it("keeps every field", () => {
    const wire = withFuture();
    expect(toWireModelPrice(parseModelPrice(wire))).toEqual(wire);
  });

  it("putPrice after getPrice changes only the rate", async () => {
    const stored = withFuture();
    const record = { id: stored["id"], revision: 4, spec: stored };
    const fetch = vi.fn(async () => new Response(JSON.stringify(record), { status: 200, headers: { "Content-Type": "application/json" } }));
    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "fixture-token-0000", fetch });
    const got = await client.getPrice(String(stored["id"]));
    const price = { ...got.price, meters: { ...got.price.meters, input_tokens: { numerator: 3000000, denominator: 1000000 } } };
    await client.putPrice(price, got.revision);
    const [, init] = fetch.mock.calls[1] as unknown as [string, RequestInit];
    const want = structuredClone(stored) as { meters: Record<string, unknown> };
    want.meters["input_tokens"] = { numerator: 3000000, denominator: 1000000 };
    expect(JSON.parse(String(init.body))).toEqual(want);
  });

  it("does not restore a cleared modeled field from raw", () => {
    const price = parseModelPrice(structuredClone(PRICE));
    const out = toWireModelPrice({ ...price, serviceTier: null, tiers: [] });
    expect(out["service_tier"]).toBeUndefined();
    expect(out["tiers"]).toBeUndefined();
    expect(out["provider"]).toBe("openai");
    expect(out["batch"]).toBe(true);
  });
});
