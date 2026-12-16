import { readFileSync } from "node:fs";
import { describe, expect, it, vi } from "vitest";
import { AiplexClient, AiplexError, isRevisionConflict, isRevisionRequired, parseRetryAfter } from "../src/index.js";
import { HTTPError, httpRequest, readHTTPError } from "../src/transport.js";

interface ErrorCase {
  name: string;
  status: number;
  headers: Record<string, string>;
  body?: unknown;
  text?: string;
  expect: { code: string; details?: Record<string, unknown>; revision_conflict: boolean; revision_required: boolean; retry_after_seconds: number | null; request_id: string | null; attempt_id?: string; etag?: string };
}

// The Go and Python SDK tests read the same file.
const fixture = JSON.parse(readFileSync(new URL("../../../schemas/control-plane/testdata/errors.json", import.meta.url), "utf8")) as { cases: ErrorCase[] };

const respond = (c: ErrorCase) => new Response(c.text ?? JSON.stringify(c.body), {
  status: c.status,
  headers: c.text === undefined ? { "Content-Type": "application/json", ...c.headers } : c.headers,
});

describe("shared error fixture", () => {
  it("has cases", () => expect(fixture.cases.length).toBeGreaterThan(0));

  for (const c of fixture.cases) {
    it(`client: ${c.name}`, async () => {
      const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "fixture-token-0000", fetch: vi.fn().mockResolvedValue(respond(c)) });
      const error = await client.getBudget("b").then(() => null, (e: unknown) => e);
      expect(error).toBeInstanceOf(AiplexError);
      const e = error as AiplexError;
      expect(e.statusCode).toBe(c.status);
      expect(e.code).toBe(c.expect.code);
      if (c.expect.details) expect(e.details).toEqual(c.expect.details);
      expect(e.isRevisionConflict).toBe(c.expect.revision_conflict);
      expect(e.isRevisionRequired).toBe(c.expect.revision_required);
      expect(isRevisionConflict(e)).toBe(c.expect.revision_conflict);
      expect(e.retryAfterMs).toBe(c.expect.retry_after_seconds === null ? null : c.expect.retry_after_seconds * 1000);
      expect(e.requestId).toBe(c.expect.request_id);
      expect(e.attemptId).toBe(c.expect.attempt_id ?? null);
      expect(e.etag).toBe(c.expect.etag ?? null);
    });

    it(`transport (browser): ${c.name}`, async () => {
      const error = await httpRequest("https://aiplex.invalid/api/v1/budgets/b", { fetch: vi.fn().mockResolvedValue(respond(c)) }).then(() => null, (e: unknown) => e);
      expect(error).toBeInstanceOf(HTTPError);
      const e = error as HTTPError;
      expect(e.code).toBe(c.expect.code);
      if (c.expect.details) expect(e.details).toEqual(c.expect.details);
      expect(isRevisionConflict(e)).toBe(c.expect.revision_conflict);
      expect(isRevisionRequired(e)).toBe(c.expect.revision_required);
      expect(e.retryAfterMs).toBe(c.expect.retry_after_seconds === null ? null : c.expect.retry_after_seconds * 1000);
      expect(e.requestId).toBe(c.expect.request_id);
      expect(e.attemptId).toBe(c.expect.attempt_id ?? null);
      expect(e.etag).toBe(c.expect.etag ?? null);
    });
  }
});

describe("revision predicates", () => {
  it("accept plain objects with status or statusCode, and nothing else", () => {
    expect(isRevisionConflict({ status: 409, code: "REVISION_CONFLICT" })).toBe(true);
    expect(isRevisionConflict({ statusCode: 412, code: "REVISION_CONFLICT" })).toBe(true);
    expect(isRevisionConflict({ status: 409, code: "CONFLICT" })).toBe(false);
    expect(isRevisionConflict({ status: 409 })).toBe(false);
    expect(isRevisionConflict(null)).toBe(false);
    expect(isRevisionConflict(new Error("REVISION_CONFLICT"))).toBe(false);
    expect(isRevisionRequired({ status: 428 })).toBe(true);
    expect(isRevisionRequired({ status: 428, code: "QUOTAPLEX_REQUIRED" })).toBe(false);
  });

  it("parse Retry-After as seconds or an HTTP date", () => {
    const now = Date.parse("Fri, 04 Dec 2026 06:00:00 GMT");
    expect(parseRetryAfter("60")).toBe(60000);
    expect(parseRetryAfter(" 0 ")).toBe(0);
    expect(parseRetryAfter("Fri, 04 Dec 2026 06:00:30 GMT", now)).toBe(30000);
    expect(parseRetryAfter("Fri, 04 Dec 2026 05:00:00 GMT", now)).toBe(0);
    for (const bad of [null, undefined, "", "soon", "1.5", "-5"]) expect(parseRetryAfter(bad)).toBeNull();
  });
});

describe("error code precedence", () => {
  it("retains a symbolic body code ahead of the fallback header", async () => {
    const response = new Response(JSON.stringify({ error: { code: "upstream_error", message: "unavailable" } }), {
      status: 503, headers: { "X-Aiplex-Error-Code": "FALLBACK_ERROR" },
    });
    expect((await readHTTPError(response)).code).toBe("upstream_error");
  });

  it("keeps a numeric JSON-RPC code when no symbolic code was returned", async () => {
    const response = new Response(JSON.stringify({ jsonrpc: "2.0", id: 1, error: { code: -32603, message: "unavailable" } }), { status: 503 });
    expect((await readHTTPError(response)).code).toBe("-32603");
  });
});
