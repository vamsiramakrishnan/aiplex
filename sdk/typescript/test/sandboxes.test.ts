import { describe, expect, it, vi } from "vitest";
import { AiplexClient, type SandboxPolicy } from "../src/index.js";

const policy: SandboxPolicy = {
  max_concurrent: 1, max_cpu_millis: 500, max_memory_mib: 512, max_storage_mib: 4096,
  max_lifetime_seconds: 60, providers: ["local"],
};
const lease = `{"id":"lease-1","state":"settled","generation":9007199254740993,"actor":"scheduler",
  "reserved_at":"2026-05-01T00:00:00Z","expires_at":"2026-05-01T00:01:00Z","policy_revision":1,
  "receipt":{"id":"r1","runtime_id":"rt1","outcome":"destroyed","cpu_millis_seconds":0}}`;

describe("sandbox allocations", () => {
  it("uses conditional writes and rejects conflicting policy revisions before sending", async () => {
    const fetch = vi.fn().mockResolvedValueOnce(new Response(JSON.stringify({ ...policy, revision: 1 })));
    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "session", fetch });
    const created = await client.putSandboxPolicy(policy, 0);
    expect(created.max_storage_mib).toBe(4096);
    const init = fetch.mock.calls[0]?.[1] as RequestInit;
    expect(new Headers(init.headers).get("If-Match")).toBe("0");
    expect(JSON.parse(String(init.body))).toEqual(policy);
    await expect(client.putSandboxPolicy(created, 0)).rejects.toThrow(/revision/);
    await expect(client.getSandboxLease("..")).rejects.toThrow();
    expect(fetch).toHaveBeenCalledTimes(1);
  });

  it("round trips reserved storage independently of unknown usage", async () => {
    const response = lease.replace('"state"', '"storage_mib":1024,"parent_id":"parent","parent_generation":9007199254740995,"state"');
    const fetch = vi.fn().mockResolvedValueOnce(new Response(response));
    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "session", fetch });
    const request = { attempt_id: "build", storage_mib: 1024, parent_id: "parent", parent_generation: 9007199254740995n };
    const reserved = await client.reserveSandbox(request);
    const init = fetch.mock.calls[0]?.[1] as RequestInit;
    expect(String(init.body)).toContain('"parent_generation":9007199254740995');
    expect(String(init.body)).toContain('"storage_mib":1024');
    expect(reserved.storage_mib).toBe(1024);
    expect(reserved.parent_generation).toBe(request.parent_generation);
    expect(reserved.receipt?.storage_bytes_seconds).toBeUndefined();
  });

  it("preserves exact generation numbers and missing meter readings", async () => {
    const fetch = vi.fn().mockResolvedValueOnce(new Response(lease)).mockResolvedValueOnce(new Response(lease));
    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "session", fetch });
    const { id, generation, receipt } = await client.getSandboxLease("lease-1");
    expect(generation).toBe(9007199254740993n);
    expect(receipt?.cpu_millis_seconds).toBe(0);
    expect(receipt?.storage_bytes_seconds).toBeUndefined();
    await client.settleSandbox({ id, generation, receipt });
    const init = fetch.mock.calls[1]?.[1] as RequestInit;
    expect(String(init.body)).toContain('"generation":9007199254740993');
    expect(String(init.body)).not.toContain("storage_bytes_seconds");
  });

  it("refuses an incomplete list response", async () => {
    const fetch = vi.fn().mockResolvedValueOnce(new Response("{}"));
    const client = new AiplexClient({ baseUrl: "https://aiplex.invalid", token: "session", fetch });
    await expect(client.listSandboxLeases()).rejects.toThrow(/leases/);
  });
});
