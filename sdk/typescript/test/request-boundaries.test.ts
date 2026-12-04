import { describe, expect, it } from "vitest";
import { AiplexClient } from "../src/index.js";

describe("resource path boundaries", () => {
  for (const id of [
    ".", "..", "%2e%2e", "%252e%252e", "team/other", "team%2fother",
    "team%252fother", "team\\other", "%5c", "team\0other", "team\r\nother",
    " team", "team ", "%invalid", "%2509", "team\u007fother", "x".repeat(513),
  ]) {
    it(`rejects ${JSON.stringify(id)} before dispatch`, async () => {
      let calls = 0;
      const client = new AiplexClient({
        baseUrl: "https://api.example", token: "test-token",
        fetch: async () => { calls++; return new Response(null, { status: 204 }); },
      });
      await expect(client.deleteBudget(id, 1)).rejects.toBeInstanceOf(TypeError);
      expect(calls).toBe(0);
    });
  }

  it("encodes a safe resource ID and deletes only its endpoint", async () => {
    let requested = "";
    let revision: string | null = null;
    const client = new AiplexClient({
      baseUrl: "https://api.example", token: "test-token",
      fetch: async (url, init) => {
        requested = String(url);
        revision = new Headers(init?.headers).get("If-Match");
        return new Response(null, { status: 204 });
      },
    });
    await client.deleteBudget("team@apac:,$&+;= café!'()*?#", 7);
    expect(requested).toBe("https://api.example/api/v1/budgets/team@apac:,$&+;=%20caf%C3%A9%21%27%28%29%2A%3F%23");
    expect(revision).toBe("7");
  });
});
