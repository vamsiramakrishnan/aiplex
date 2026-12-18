# Connect an Anvil SDK to AIPlex

Keep your generated Python or TypeScript client. Send its MCP requests to a team access point. AIPlex checks the caller, applies configured limits and records the managed exchange. Anvil runs the reviewed operation and holds the downstream API credentials.

Use this guide with a trusted, compiled Anvil bundle and a running HTTPS MCP endpoint serving **one bundle**. A one-bundle fleet works too. For infrastructure plans and approved infrastructure changes, use the [Anvil deployment provider](anvil-deployment-provider.md).

## 1. Select operations

Use the generated `sdk/manifest.json`, separate from the source `anvil.yaml`. The first command lists eligible names. The second previews the exact connection. Both run offline.

```bash
manifest=generated/payments/sdk/manifest.json
aiplex mcp anvil payments --manifest "$manifest"
aiplex mcp anvil payments --manifest "$manifest" \
  --endpoint https://payments.example.com/mcp --tools payments_get_payment
```

The importer reads schema version 1. It accepts only explicitly selected read operations with no confirmation, human approval or idempotency-key requirement. It ignores the manifest's base URL and credentials. It never executes a bundle or uploads the manifest. Verify the bundle's origin and review the API operation yourself. A manifest cannot establish that a remote deployment runs the same code.

## 2. Create the connection and restrict access

Use an administrative context with access to the management API. The [portable Kubernetes package](kubernetes.md) can provision an operator identity named `anvil` for one origin. Alternatively use `--identity-ref NAME` for an existing approved bearer identity, or `--secret-ref NAME` for a tenant bearer secret reference. Configure the operator's network policy to allow that exact HTTPS origin first.

```bash
aiplex mcp anvil payments --manifest "$manifest" \
  --endpoint https://payments.example.com/mcp --tools payments_get_payment --apply
aiplex access-points create finance --tool payments --callers user --allow-users alice
```

Replace `alice` with the verified subject. The two commands create separate resources. Neither overwrites an existing one. For an existing access point, add the connection to its reviewed specification and preserve the other grants. Enforce access-point-only execution to close direct connection paths. With quota enforcement enabled, configure a binding for resource `payments` and operation `tools/call:payments_get_payment` before testing. See [tool metering](quotaplex-integration.md).

## 3. Check the caller's route

Switch to the employee's context and the public AIPlex address. This check lists tools on the aggregate endpoint, verifies that each selected name advertises `readOnlyHint=true` and prints SDK settings. It invokes no business operation.

```bash
aiplex mcp anvil payments --check finance --tools payments_get_payment
```

Run this before first use and after every connection revision. After 24 hours, an isolated read-only connection can refresh a previously verified positive hint on demand. AIPlex checks permission, lists one page in a separate session and checks the result before dispatch. Concurrent requests with the same identity and route can share that lookup within a replica. Missing, changed or unverifiable hints block the call. Run the check explicitly for later pages or if a policy needs fresh annotations before permitting discovery. AIPlex never retries a business operation to refresh a hint. A list can contact other connections exposed by the same access point. Use a dedicated access point to isolate discovery.

Use the returned URL and connector. Point the token file at a protected, rotating **AIPlex caller** credential. Keep the Kubernetes service token in the AIPlex pod.

```bash
export ANVIL_GATEWAY_URL=https://ai.example.com/ap/finance/mcp
export ANVIL_GATEWAY_CONNECTOR=payments
export ANVIL_GATEWAY_TOKEN_FILE=/run/secrets/aiplex-caller
```

With the generated payments Python SDK available, preview a request.

```python
from anvil_payments import PaymentsClient

plan = PaymentsClient().get_payment(payment_id="pay_123", dry_run=True)
print(plan)
```

The SDK sends `payments__payments_get_payment`. AIPlex removes the connection prefix and sends `payments_get_payment` to Anvil. A dry run still counts as a managed tool invocation. Check `aiplex usage records` for the caller, access point and tool. Anvil's internal requests require their own instrumentation.

## Combine two connections in a Branchyard turn

Give each account its own connector ID and its own single-bundle endpoint. A composite can expose both through one client. With identical operations, select the connector explicitly. The generated connector names must match the connection IDs on the access point.

For read tools across any mix of Anvil and other MCP servers, [generate a single caller-scoped module](mcp-code.md). Run `aiplex mcp sdk finance --out finance.ts --watch` with Anvil on PATH, or choose `finance.py` for built-in generation. A failed list leaves the previous file intact. A complete list with a revoked grant can remove a method.

For the bundle-specific composite below, before publishing a new SDK, check every required connection as the caller. A server can disappear from an otherwise successful aggregate list. If a check fails, keep the previous package and investigate the route or the grant. The service still checks permissions on every invocation.

```bash
aiplex mcp anvil payments --check finance --tools payments_get_payment
aiplex mcp anvil archive --check finance --tools payments_get_payment
```

For a local, single-user test, use a separate token proxy for each turn. Set `CTX_SESSION_ID` to a short, non-sensitive session ID in the parent shell before launching [Branchyard](branchyard.md). Run the proxy in a trusted parent process.

```bash
aiplex auth token-proxy finance --listen 127.0.0.1:0 --default-tag "sj_run=$CTX_SESSION_ID"
```

Give the generated SDK the printed access-point URL with `/mcp` appended as `ANVIL_GATEWAY_URL` and set `ANVIL_GATEWAY_AUTH=proxy`. Keep the AIPlex token out of the child. Other processes that can reach this listener can use its credentials. Isolate the listener and stop it after the turn.

```python
from anvil_compose import Composite

client = Composite()
plans = {
    name: client.call("payments.payments.get", {"payment_id": "pay_123"},
                      connector=name, dry_run=True)
    for name in ("payments", "archive")
}
```

Use `aiplex usage records --tag "sj_run=$CTX_SESSION_ID"` to find the managed calls. The proxy only supplies defaults when access-point requests lack tags. Existing client tags take precedence. Tags are caller-controlled correlation data. Use the authenticated principal for policy and billing.

Branchyard's native connector gateway has its own grants and effect ledger. Its traffic does not automatically traverse AIPlex. Use this route for reviewed reads. See the [four-repository check](https://github.com/vamsiramakrishnan/aiplex/tree/main/tools/qualification/anvil) for the complete local setup.

## Protocol and limits

The optional `isolated-session` transport for MCP 2025-06-18 initialises a private upstream session, sends the initialised notification, performs one list or call and attempts bounded DELETE cleanup. It accepts JSON and finite SSE. It never automatically replays a tool call or shares upstream session IDs with clients. The operation deadline includes the handshake. Tool response bytes and duration measure the business operation. Existing stateless modes keep their behaviour.

- A failed handshake returns `UPSTREAM_SESSION_FAILED` before the tool call. Check protocol, auth, TLS and session affinity. Anvil stores sessions in memory. Use one replica or verify that the entire exchange reaches the same replica.
- A successful check establishes visibility. Actual invocation still needs runtime authorisation and quota. Do not configure retries for MCP POSTs in intermediaries.
- Multi-bundle fleets add a second prefix. This importer targets one bundle per endpoint. The importer does not translate write approvals or claim Go or Java client compatibility.
- The Console offers **Isolated session (Anvil)** for manual connections. Select exact tool names and credentials. Use **Check as me** to verify the selected read tools through an access point as the signed-in caller. Saving a connection or listing it directly cannot confirm caller access. Use the manifest importer for the read-only selection checks above.

[Repeat the real Anvil SDK test](https://github.com/vamsiramakrishnan/aiplex/tree/main/tools/qualification/anvil). The test uses a temporary scoped bearer and both generated SDKs against Anvil commit [91770d95](https://github.com/vamsiramakrishnan/anvil/tree/91770d95efe7c8d011ec452044a697f0be075b34) on loopback. It checks two attributed dry runs without sending a payment request.
