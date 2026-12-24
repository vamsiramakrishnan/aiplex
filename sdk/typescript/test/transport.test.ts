import { readFileSync } from "node:fs";
import { describe, expect, it, vi } from "vitest";
import { AiplexClient, parseAccessPointSpec, parseBudgetSpec, parseCapabilityList, parseUsageRecord } from "../src/index.js";
import { assertLocalPath, httpRequest, parseJSON, queryParams, revisionHeader, stringifyJSON } from "../src/transport.js";
import { consumeSSE } from "../src/sse.js";

const fixture = (name: string) => JSON.parse(readFileSync(new URL(`../../../schemas/control-plane/testdata/${name}.json`, import.meta.url), "utf8"));
const schema = JSON.parse(readFileSync(new URL("../../../schemas/control-plane/openapi.json", import.meta.url), "utf8"));

describe("shared HTTP and wire mechanisms", () => {
  it("uses exact integers through GET/edit/PUT, with no token in diagnostics", async () => {
    const wire = fixture("access-point");
    const raw = JSON.stringify({ id: wire.id, revision: 2, spec: wire }).replace('"spec":{', '"spec":{"future_counter":9007199254740993,');
    const fetcher = vi.fn().mockResolvedValueOnce(new Response(raw)).mockResolvedValueOnce(new Response(raw));
    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "session", fetch: fetcher });
    const record = await client.getAccessPoint(wire.id);
    record.spec.displayName = "Renamed";
    await client.putAccessPoint(record.spec, record.revision);
    const init = fetcher.mock.calls[1]?.[1] as RequestInit;
    expect(init.body).toContain('"future_counter":9007199254740993');
    expect(init.redirect).toBe("manual");
    expect(init.headers).toMatchObject({ Authorization: "Bearer session", "If-Match": "2" });
    expect(parseJSON(stringifyJSON({ big: 9007199254740993n, zero: 0, unknown: null }))).toEqual({ big: 9007199254740993n, zero: 0, unknown: null });
    expect(parseJSON('{"n":9007199254740993}', "string")).toEqual({ n: "9007199254740993" });
    expect(() => parseJSON('{"n":1e-500}')).toThrow();
    for (const token of ['9007199254740993e0', '9007199254740993.0', '9.007199254740993e15']) expect(() => parseJSON(`{"n":${token}}`)).toThrow(/exact safe integer/);
  });

  it("refuses rounded integer/revision values and retains unknown usage", () => {
    expect(() => revisionHeader(Number.MAX_SAFE_INTEGER + 1)).toThrow();
    expect(revisionHeader(9007199254740993n)).toBe("9007199254740993");
    expect(() => revisionHeader(0n, true)).toThrow();
    expect(revisionHeader(9223372036854775807n)).toBe("9223372036854775807");
    expect(() => revisionHeader(9223372036854775808n)).toThrow();
    expect(() => parseUsageRecord({ id: "u", requests: Number.MAX_SAFE_INTEGER + 1 })).toThrow();
    expect(parseUsageRecord({ id: "u", usage: null, cost: { basis: "unknown" } }).usage).toBeNull();
    expect(parseUsageRecord({ id: "u" }).callerGroups).toBeNull();
    expect(parseUsageRecord({ id: "u", caller_groups: [] }).callerGroups).toEqual([]);
  });

  it.each([new Headers({ 'content-type': 'text/plain', authorization: 'old' }), [['CONTENT-TYPE', 'text/plain'], ['AUTHORIZATION', 'old']], { 'content-type': 'text/plain', AUTHORIZATION: 'old' }])("normalizes HeadersInit and forces one canonical JSON content type", async (headers) => {
    const fetcher = vi.fn().mockResolvedValue(new Response('{}'));
    await httpRequest('/api/v1/test', { headers: headers as HeadersInit, json: { exact: 9007199254740993n }, token: 'current', fetch: fetcher });
    const init = fetcher.mock.calls[0]?.[1] as RequestInit;
    expect(new Headers(init.headers).get('content-type')).toBe('application/json');
    expect(new Headers(init.headers).get('authorization')).toBe('Bearer current');
    expect(Object.keys(init.headers!).filter(k => k.toLowerCase() === 'content-type')).toHaveLength(1);
    expect(init.body).toBe('{"exact":9007199254740993}');
  });

  it("shares exact filter keys, false booleans and nonempty correlations", async () => {
    expect(queryParams({ batch: false, tags: { experiment: "a/b" }, parent_request_id: "p" }).toString()).toBe("batch=false&tag.experiment=a%2Fb&parent_request_id=p");
    expect(() => queryParams({ parent_request_id: "" })).toThrow();
    const fetcher = vi.fn().mockResolvedValue(new Response('{"records":[]}'));
    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "session", fetch: fetcher });
    await client.listUsageRecords({ resourceId: "r", operation: "invoke", skillName: "s", resourceDigest: "sha256:d", parentRequestId: "p", batch: false });
    const url = new URL(fetcher.mock.calls[0]?.[0]);
    expect(Object.fromEntries(url.searchParams)).toEqual({ resource_id: "r", operation: "invoke", skill: "s", resource_digest: "sha256:d", parent_request_id: "p", batch: "false" });
  });

  it("accepts every schema filter and names real SDK operations", () => {
    for (const path of Object.values(schema.paths) as Record<string, { [key: string]: any }>[]) {
      for (const operation of Object.values(path)) {
        // Fleet operations have no convenience method yet; fleet-contract.test.ts covers them.
        if (!operation["x-aiplex-clients"].typescript) { expect(operation.operationId).toMatch(/Fleet/); continue; }
        expect(typeof (AiplexClient.prototype as any)[operation["x-aiplex-clients"].typescript]).toBe("function");
      }
    }
    const wire = fixture("access-point");
    expect(Object.keys(wire).sort()).toEqual(Object.keys(schema.components.schemas.AccessPoint.properties).sort());
    expect(Object.keys(parseAccessPointSpec(wire).raw!).sort()).toEqual(Object.keys(wire).sort());
  });

  it.each(["budget", "budget-windows"])("reads all current %s fields without changing nulls or exact money", (name) => {
    const wire = fixture(name);
    wire.future = { empty: [], unknown: null, generation: 9007199254740993n };
    expect(parseBudgetSpec(wire)).toEqual(wire);
  });

  it("rejects contradictory availability, including ready simulation", () => {
    const c = { id: "tape.actions", module: "tape", enabled: true, configured: false, ready: false, simulated: true, state: "simulated" };
    expect(parseCapabilityList({ capabilities: [c] }).capabilities[0]).toEqual(c);
    expect(() => parseCapabilityList({ capabilities: [{ ...c, ready: true }] })).toThrow();
    expect(() => parseCapabilityList({ capabilities: [{ ...c, enabled: false, state: 'disabled' }] })).toThrow();
    expect(() => parseCapabilityList({ capabilities: [{ ...c, id: '' }] })).toThrow();
    expect(() => parseCapabilityList({ capabilities: null })).toThrow();
  });

  it("combines request cancellation with timeout and ignores late response data", async () => {
    const controller = new AbortController();
    const fetcher = vi.fn(async () => { controller.abort(); return new Response('{}'); });
    await expect(httpRequest("/api/v1/test", { signal: controller.signal, timeoutMs: 10000, fetch: fetcher })).rejects.toMatchObject({ name: "AbortError" });
    const canceled = new AbortController(); canceled.abort();
    const unused = vi.fn();
    await expect(httpRequest("/api/v1/test", { signal: canceled.signal, fetch: unused })).rejects.toMatchObject({ name: "AbortError" });
    expect(unused).not.toHaveBeenCalled();
  });

  it("keeps browser paths local and excludes tokens from nested API refusals", async () => {
    for (const path of ["https://evil.invalid", "//evil.invalid", "/\\evil.invalid", "/x#fragment"]) expect(() => assertLocalPath(path)).toThrow();
    const fetcher = vi.fn().mockResolvedValue(new Response('{"code":"DENIED","message":"session denied","details":{"session":"session"}}', { status: 403 }));
    await expect(httpRequest("/api/v1/test", { token: "session", fetch: fetcher })).rejects.toMatchObject({ status: 403, code: "DENIED", message: "[redacted] denied", details: { "[redacted]": "[redacted]" } });
    const redirect = vi.fn().mockResolvedValue(new Response('', { status: 307, headers: { Location: 'https://session.example.invalid/private' } }));
    await expect(httpRequest('https://aiplex.invalid/test', { token: 'session', fetch: redirect })).rejects.toMatchObject({ code: 'redirect_refused', message: expect.not.stringContaining('session') });
  });

  it("keeps the AIPlex session when only a connection needs a sign-in", async () => {
    const refuse = async (code: string) => {
      const onUnauthorized = vi.fn();
      const fetcher = vi.fn().mockResolvedValue(new Response(JSON.stringify({ code, message: "sign in" }), { status: 401 }));
      await expect(httpRequest("/api/v1/test", { token: "session", fetch: fetcher, onUnauthorized })).rejects.toMatchObject({ status: 401, code });
      return onUnauthorized.mock.calls.length;
    };
    expect(await refuse("UNAUTHENTICATED")).toBe(1);
    expect(await refuse("DELEGATED_OAUTH_REQUIRED")).toBe(0);
  });

  it("uses the same resource page envelope and preserves empty-page continuation", async () => {
    const fetcher = vi.fn().mockImplementation(async () => new Response('{"records":[],"next_cursor":"opaque","scanned":12}'));
    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "session", fetch: fetcher });
    expect(await client.listAccessPointsPage()).toEqual({ records: [], nextCursor: "opaque", scanned: 12 });
    expect(await client.listBudgetsPage(5, "opaque")).toEqual({ records: [], nextCursor: "opaque", scanned: 12 });
    expect(await client.listBudgetAdjustmentsPage("seat", 5, "opaque")).toEqual({ records: [], nextCursor: "opaque", scanned: 12 });
    expect(await client.listOverrideGroupAdjustmentsPage("grp", 5, "opaque")).toEqual({ records: [], nextCursor: "opaque", scanned: 12 });
    expect(new URL(fetcher.mock.calls[1]?.[0]).searchParams.get("cursor")).toBe("opaque");
  });

  it("reads scoped caller pages and operator records without fabricating policy or scan totals", async () => {
    const page = { records: [{ id: 'team', display_name: 'Team', endpoints: [{ kind: 'openai', url: '/ap/team/openai/v1' }] }], next_cursor: 'visible' };
    const fetcher = vi.fn().mockImplementationOnce(async () => new Response(JSON.stringify(page)))
      .mockImplementationOnce(async () => new Response(JSON.stringify({ records: [{ id: 'team', revision: 2, spec: { id: 'team', display_name: 'Team', subjects: { principals: ['private'] } } }] })))
      .mockImplementationOnce(async () => new Response('{"code":"ACCESS_POINT_PAGE_UNAVAILABLE","message":"bounded scan could not produce a safe continuation"}', { status: 503 }));
    const client = new AiplexClient({ baseUrl: 'https://aiplex.invalid', token: 'session', fetch: fetcher });
    const visible = await client.listVisibleAccessPointsPage(1);
    expect(visible).toEqual({ records: [{ id: 'team', displayName: 'Team', endpoints: [{ kind: 'openai', url: '/ap/team/openai/v1' }] }], nextCursor: 'visible', scanned: null });
    expect((await client.listVisibleAccessPointsPage(1, 'visible')).records).toEqual([{ id: 'team', displayName: 'Team', endpoints: [] }]);
    await expect(client.listVisibleAccessPointsPage()).rejects.toMatchObject({ statusCode: 503, code: 'ACCESS_POINT_PAGE_UNAVAILABLE' });
  });
});

describe("maintained SSE parser adapter", () => {
  const stream = (parts: Uint8Array[]) => new ReadableStream<Uint8Array>({ start(c) { for (const part of parts) c.enqueue(part); c.close(); } });
  it("handles BOM, lone CR, mixed endings, UTF-8 boundaries and empty data", async () => {
    const bytes = new TextEncoder().encode('\ufeff: comment\revent: changed\rdata: café\rdata:\r\rdata: last\n\n');
    const seen: [string, string][] = [];
    await consumeSSE(stream([...bytes].map((b) => new Uint8Array([b]))), (event, data) => seen.push([event, data]));
    expect(seen).toEqual([["changed", "café\n"], ["message", "last"]]);
  });
  it("does not emit an unterminated event and enforces the configured bound", async () => {
    const onEvent = vi.fn();
    await consumeSSE(stream([new TextEncoder().encode('data: unfinished')]), onEvent);
    expect(onEvent).not.toHaveBeenCalled();
    await expect(consumeSSE(stream([new TextEncoder().encode('data: ' + 'x'.repeat(1_048_577))]), onEvent)).rejects.toThrow('Event too large');
  });
});
