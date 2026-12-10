import test from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const bridge = require("./policy_bridge.js");

function withMockChrome(managedConfig) {
  globalThis.chrome = {
    storage: {
      managed: {
        async get() {
          return managedConfig;
        },
      },
    },
  };
}

test("evaluateEgressCall sends canonical EvaluateRequest and honors decision === allow", async () => {
  withMockChrome({
    aiplex_base_url: "https://aiplex.example.com",
    access_point_id: "web-ap",
    egress_callout_url: "https://aiplex.example.com/api/v1/egress",
    mode: "managed-egress",
    allowed_workspace_domains: ["example.com"],
  });

  const calls = [];
  const origFetch = globalThis.fetch;
  globalThis.fetch = async (url, init) => {
    calls.push({ url, init });
    return new Response(
      JSON.stringify({
        decision: "allow",
        reservation_id: "res_123",
        hook_decision: "transform",
        transformed_body: { prompt: "[REDACTED]" },
      }),
      { status: 200, headers: { "Content-Type": "application/json" } }
    );
  };
  try {
    const out = await bridge.evaluateEgressCall({
      targetUrl: "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-pro:generateContent",
      method: "POST",
      wireFormat: "genai",
      body: { contents: [{ parts: [{ text: "SECRET" }] }] },
      bearerToken: "tok-abc",
    });
    assert.equal(out.allowed, true);
    assert.equal(out.reservation_id, "res_123");
    assert.deepEqual(out.transformed_body, { prompt: "[REDACTED]" });
    assert.equal(calls.length, 1);
    assert.equal(calls[0].url, "https://aiplex.example.com/api/v1/egress/evaluate");
    const sent = JSON.parse(calls[0].init.body);
    assert.equal(sent.proxy_id, "chrome-enterprise");
    assert.equal(sent.destination_host, "generativelanguage.googleapis.com");
    assert.equal(sent.destination_path, "/v1beta/models/gemini-2.5-pro:generateContent");
    assert.equal(sent.wire_format, "genai");
    assert.equal(sent.access_point_id, "web-ap");
    assert.equal(sent.target_url, undefined);
  } finally {
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
  }
});

test("evaluateEgressCall propagates step-up approval metadata on deny", async () => {
  withMockChrome({
    aiplex_base_url: "https://aiplex.example.com",
    access_point_id: "web-ap",
    egress_callout_url: "https://aiplex.example.com/api/v1/egress",
    mode: "managed-egress",
  });

  const origFetch = globalThis.fetch;
  globalThis.fetch = async () =>
    new Response(
      JSON.stringify({
        decision: "deny",
        code: "APPROVAL_REQUIRED",
        message: "approval needed",
        elevation_id: "elev_99",
        www_authenticate: 'Bearer error="insufficient_user_authentication"',
      }),
      { status: 200, headers: { "Content-Type": "application/json" } }
    );
  try {
    const out = await bridge.evaluateEgressCall({
      targetUrl: "https://api.openai.com/v1/chat/completions",
      method: "POST",
      wireFormat: "openai",
      bearerToken: "tok-abc",
    });
    assert.equal(out.allowed, false);
    assert.equal(out.reason, "APPROVAL_REQUIRED");
    assert.equal(out.elevation_id, "elev_99");
    assert.ok(out.www_authenticate.includes("insufficient_user_authentication"));
  } finally {
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
  }
});

test("settleEgressCall posts SettleRequest and checkHealth targets /readyz", async () => {
  withMockChrome({
    aiplex_base_url: "https://aiplex.example.com",
    access_point_id: "web-ap",
    egress_callout_url: "https://aiplex.example.com/api/v1/egress",
    mode: "managed-egress",
  });

  const seenUrls = [];
  const origFetch = globalThis.fetch;
  globalThis.fetch = async (url, init) => {
    seenUrls.push({ url, method: init.method, body: init.body });
    if (url.endsWith("/readyz")) {
      return new Response(JSON.stringify({ status: "ok" }), { status: 200 });
    }
    return new Response(
      JSON.stringify({
        settled: true,
        decision: "deny",
        hook_decision: "deny",
        code: "HOOK_DENIED",
      }),
      { status: 200, headers: { "Content-Type": "application/json" } }
    );
  };
  try {
    const health = await bridge.checkHealth({ bearerToken: "tok-abc" });
    assert.equal(health.ok, true);
    assert.equal(seenUrls[0].url, "https://aiplex.example.com/readyz");

    const settled = await bridge.settleEgressCall({
      reservationId: "res_123",
      httpStatus: 200,
      responseContentType: "text/event-stream",
      responseText: 'data: {"choices":[{"delta":{"content":"hi"}}]}\n\n',
      bearerToken: "tok-abc",
    });
    assert.equal(settled.settled, true);
    assert.equal(settled.decision, "deny");
    assert.equal(seenUrls[1].url, "https://aiplex.example.com/api/v1/egress/settle");
    const sent = JSON.parse(seenUrls[1].body);
    assert.equal(sent.reservation_id, "res_123");
    assert.equal(sent.http_status, 200);
    assert.ok(sent.response_text.includes("data:"));
  } finally {
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
  }
});

test("evaluateEgressCall allows targetUrl with Vertex/Azure query strings", async () => {
  withMockChrome({
    aiplex_base_url: "https://aiplex.example.com",
    access_point_id: "web-ap",
    egress_callout_url: "https://aiplex.example.com/api/v1/egress",
    mode: "managed-egress",
  });

  const sentBodies = [];
  const origFetch = globalThis.fetch;
  globalThis.fetch = async (_url, init) => {
    sentBodies.push(JSON.parse(init.body));
    return new Response(
      JSON.stringify({ decision: "allow", reservation_id: "res_qs" }),
      { status: 200, headers: { "Content-Type": "application/json" } }
    );
  };
  try {
    for (const targetUrl of [
      "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
      "https://example.openai.azure.com/openai/deployments/gpt-4o/chat/completions?api-version=2024-06-01",
    ]) {
      const out = await bridge.evaluateEgressCall({
        targetUrl,
        method: "POST",
        wireFormat: "genai",
        bearerToken: "tok-abc",
      });
      assert.equal(out.allowed, true, `expected allowed for ${targetUrl}, got ${JSON.stringify(out)}`);
    }
    assert.equal(
      sentBodies[0].destination_path,
      "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse"
    );
    assert.equal(
      sentBodies[1].destination_path,
      "/openai/deployments/gpt-4o/chat/completions?api-version=2024-06-01"
    );
  } finally {
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
  }
});
