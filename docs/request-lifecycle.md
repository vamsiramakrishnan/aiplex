# Request lifecycle: order of checks

This is the one place that states the order in which AIPlex checks a request.
The guides for [access policies](access-policies.md), [request hooks](request-hooks.md), [policy rules on tool
calls](tool-policy-rules.md), [reliability and routing](reliability-and-routing.md)
and [budgets](budgets.md) link here instead of restating it. The order was read
from the code paths named under each list. Where a guide and this page differ,
the code wins and the guide should be fixed.

Before these transport-specific steps, the API selects the verified tenant and
pins a lifecycle admission. Registered suspended tenants are refused;
`AIPLEX_REQUIRE_REGISTERED_TENANT=true` also refuses an unregistered home. Managed
delegation retains the original revision. Dispatch callbacks recheck tenant
state, captured credential lifetime and current authority independently of quota
configuration. Requests admitted through an access point retain its policy and
revision even when direct routes are also allowed. See
[tenant authority and suspension](tenant-authority.md).

A check that refuses stops the request. Every refusal before the quota lease
reserves nothing and calls no provider. Every response that reaches the caller
passes the response hooks first, and every dispatched attempt is settled.

## Models

Code: `pkg/modelapi` `Gateway.ServeHTTP` and `prepareDispatch`
(`pkg/modelapi/gateway.go`, `pkg/modelapi/hooks.go`, `pkg/modelapi/execution.go`).

1. **Identity and access point.** The caller is verified; the tenant comes from
   that identity. Access-point admission (subjects, the access point's model
   list) applies before any model work. `/ap/{id}/v1/models` hides models
   unconditionally denied by `access-policy` rules.
2. **Model resolution.** The client-facing model name is resolved to a surface
   and native model; resource references in the body are checked for ownership.
3. **Grants and access policies.** The operation grant, the model grant
   (`llm:model:{model}`, `llm:surface:{surface}:{operation}`), and the unified
   `access-policy` stack (`tenant -> access_point -> model_surface`) are
   evaluated fail closed in `Authorize` (before capacity admission and hooks).
4. **Capacity admission** (`Admit`). Capacity gates refuse before any hook runs.
5. **Request hooks.** Redaction, size limits and sidecar hooks may transform the
   body or refuse it.
6. **Quota and budget lease** (QuotaPlex). Admission reserves the request's
   exposure against quota rules and against every budget it draws from. The lease
   is taken on the body that will be sent, after the transform and renewed host
   admission in step 5. Its replay fingerprint includes the tenant generation.
7. **Cache lookup** (only when the model sets `cache`). A hit serves the stored
   answer and skips steps 8 and 9; it still settles the lease, with zero money.
8. **Per-backend attempt.** The credential is obtained and the request is
   dispatched only after a final host admission check. With routing, steps 3, 4 (capacity), 6 and 8 run again for each
   attempt on its backend; step 5 runs once, on the first attempt, and later
   attempts reuse the hooked body with only the model name rewritten.
9. **Response hooks**, on the response that is delivered.
10. **Settlement and ledger.** The lease settles with the observed usage (or as
    uncertain); the usage record is written. An answer that broke off after it had
    begun ends with an [error event and a broken
    transfer](access-points.md#response-headers): the event once the lease is
    settled, the break once the usage record, the route outcome and the audit entry
    exist too.

Which wire formats response hooks inspect, and how streams are buffered, is
described in [request hooks](request-hooks.md#what-is-inspected-per-wire-format).
A WebSocket session checks its operation, `access-policy` rules, and request
hooks once at setup (`sessionHooks`); each exchange then takes its own lease.

## Tools

Code: `pkg/toolexec` `Gateway.ServeHTTP` (`pkg/toolexec/gateway.go`) and the
handler wiring in `internal/api/tool_connection_auth.go`,
`internal/api/tool_policy_rules.go` and `internal/api/quota_tool.go`.

1. **Transport and identity.** POST, JSON, the verified request context, and the
   connection named in the context. `tools/list` takes a separate path that
   filters the listing by the same allow, deny, scope, `toolpolicy`, and
   `access-policy` checks (see [policy rules](tool-policy-rules.md#toolslist)).
2. **Protocol.** The JSON-RPC `tools/call` is parsed; the tool must be in
   `execution.allowed_tools`.
3. **Connection lists.** `tools.allow` and `tools.deny`.
4. **Scope.** The caller's `mcp:tools:{name}` grant.
5. **`read_only`**, when set: the tool must be annotated `readOnlyHint: true`
   (an unknown annotation refuses).
6. **Policy rules and access policies.** The connection's `toolpolicy` rules, the
   access point's `toolpolicy` rules (for calls through an access point), and the
   unified `access-policy` stack (`plane: tool`) are evaluated fail closed. Every
   rule runs; a rule that cannot be evaluated refuses.
7. **Request hooks** (`InspectRequest`). A transformed body is parsed again so
   the lease and the dispatch describe the bytes sent.
8. **Quota lease** (`Prepare`), with the `Idempotency-Key` and funding headers.
9. **Credential.** The upstream credential is checked; delegated OAuth grants are
   rechecked before dispatch. Tenant/current-authority checks run before
   credential acquisition and again before the provider send.
10. **Upstream dispatch.** One attempt. A transport retry is made only when the
    tool is read-only; the retry re-sends the same patched body and does not run
    rules or hooks again.
11. **Response hooks**, then the terminal response is delivered.
12. **Ledger.** The lease is finished with the outcome; a tool call that does not
    establish terminal usage is recorded as uncertain.

`tools/list` uses its separate visibility authorizer and takes no tool-call quota
lease, but every credential-bearing discovery send/retry still invokes host
admission. A tenant or current-authority refusal is preserved through individual
and aggregate access-point discovery; it cannot become an empty successful list.

Shared skills (`GET /ap/{id}/skills`, `GET /ap/{id}/skills/{id}/bundle`,
`GET /api/v1/skills`) and A2A agents (`GET /ap/{id}/agents`,
`POST /ap/{id}/agents/{agent}/invoke`, `POST /ap/{id}/a2a/{agent}`,
`POST /api/v1/a2a/connections/{id}/invoke`, `GET /api/v1/a2a/shared`) likewise
enforce unified `access-policy` rules fail closed across both discovery filtering
and invocation, after admission and sharing/trust checks.

## Where the code and the guides were compared

- Request hooks, reliability and tool rules agree with the order above.
- Budget admission is part of the same quota lease (step 6 for models); it is not
  a separate step. A cache hit draws request-count budgets once and money budgets
  not at all (see [budgets](budgets.md#reservation-settlement-and-the-overshoot-bound)).
- The tool path has no capacity admission step; capacity gates apply to models
  only.
