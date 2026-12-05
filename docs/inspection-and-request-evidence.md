# Inspect a route and explain a request

Use InspectionPlex before deployment to find the hooks attached to a route. Use the managed usage ledger after a call to see what the gateway actually observed. An operator can use the Console’s **InspectionPlex** page or the CLI. Any authenticated caller can look up their visible records under **Usage → Explain a request**.

## Check a stored route

```sh
aiplex inspection coverage
aiplex inspection preview --surface genai
aiplex inspection preview --access-point ide --model gemini-pro
aiplex inspection preview --access-point ide --connection github -o json
```

`coverage` describes the wire adapters compiled into the running API. `preview` uses the current tenant’s saved hook policies and access-point configuration. It reports the ordered hooks, their policy revisions, fail-open settings, effective treatment of uninspectable input, non-text parts and streamed responses. An access-point model includes the policies of **every configured backend**, including fallback backends. The gateway runs the resolved chain on the request before choosing a backend. A direct surface resolves its tenant and surface hooks. A direct tool connection resolves its tenant and connection hooks. A tool binding on an access point adds the point’s hooks.

InspectionPlex is included in the default module list. Deployments that supply an explicit `AIPLEX_MODULES` list must include `inspectionplex` to serve catalog and preview requests. The existing workload hook pipeline enforces its configured policies independently of the discovery module.

The preview requires an admin or deployer role. The coverage catalog requires authentication. Previewing a missing binding returns 404, an invalid selector returns 400, and unreadable policy configuration returns 503. An empty hook list means the selected route has no matching configured hooks. A preview uses the current configuration and records the access-point and policy revisions it read. Policies and access points can change between preview and dispatch. Credential health, actual scanner availability and successful provider inspection require a real managed exchange. The preview never sends sample content.

The Model Armor adapter invokes `sanitizeUserPrompt` for model inputs and MCP tool inputs and results. It invokes `sanitizeModelResponse` for model outputs. A configured streaming mode of `buffer` requires a compatible wire and the full bounded response. `passthrough_uninspected` leaves streamed outputs uninspected. MCP supports a single terminal result in its supported event-stream form. A2A messages, WebSocket sessions and arbitrary third-party HTTP have no generic Model Armor wire adapter. Review a stored policy’s phases and the chosen template’s detectors to establish exactly where PII scanning applies. The catalog has no knowledge of template detector settings or unobserved client traffic.

For mandatory inspection, apply a tenant-wide or surface policy to every reachable route, or restrict clients to approved access points and enforce provider egress outside AIPlex. An access-point-only policy covers that point’s routes. Administering laptop environment variables, installing an MCP server and authenticating through IAP do not establish where a provider-bound connection went. See [managed ingress and endpoint enrollment](integrations-iap-wif-envoylite-mdm.md).

## Follow a managed exchange

```sh
aiplex requests explain req-123
aiplex requests explain req-123 -o json
```

Use the gateway’s `X-Aiplex-Request-Id` response value. The CLI, Console and SDK read the same tenant-scoped `GET /api/v1/usage/requests/{id}/explanation` resource. It includes only visible managed ledger records and their visible descendants. An admin can read the tenant’s records. Other identities see their own principal/actor records. Each traversal step applies tenant and identity restrictions again. Managed agent exchanges include `root_request_id` and `delegation_run_id` when the gateway issued a run. Looking up a root follows visible agent children and their managed provider exchanges. Non-admin views replace backend identities with positional labels. Reported records are excluded. An ID alone grants no access.

| Observation | What the evidence establishes |
| --- | --- |
| `dispatch=responded` | The native transport observed provider response headers or an upstream routing attempt recorded an HTTP status. A provider error is still a response. |
| `dispatch=cached` | The gateway served a response-cache hit. The attempt list shows any other backend activity in this exchange. |
| `dispatch=unknown` | No definitive response or cache observation is available. Older records, early policy refusals and transports without response observations can have this state. |
| `delivery=withheld` | The attempt selected to answer the caller withheld content. This includes withholding a provider error body. A response-phase streaming refusal can take place before dispatch. |
| `delivery=unknown` | The gateway has no end-client receipt proving delivery. A successful HTTP status or provider response cannot establish stream completion at the client. |
| `usage_bound` | `recorded` means saved counters with no incomplete-bound qualifier. `lower_bound`, `partial` and `ambiguous` preserve ledger uncertainty. Missing usage is `unknown`. Present zero counters are valid evidence. |
| `quota_state` | Current QuotaPlex state for a separately authorized attempt lookup. `unknown` covers absent receipts, unavailable quota data and undisclosed attempts. A reservation or settlement is accounting evidence. |
| `inspection` | The redacted hook summary recorded during this exchange, including skipped, denied or errored decisions when present. Each hook result carries the `policy_revision` it ran from, or none when the revision is unknown (absent is never a match; synthetic policy results have none). Content and credentials are excluded. |

The endpoint bounds correlation at 64 ledger reads and 128 visible records. When `truncated` is true, repeat the lookup for a specific child. An empty result means the retained ledger has no visible managed exchange for that ID. Calls that bypass AIPlex, delayed or failed ledger writes and retention expiry can yield empty results. Correlation describes visible recorded relationships. It does not certify the absence of other execution.

## Verify a named inspection policy

For a rollout rehearsal, save the access point, hook name, policy revision, phase and expected rule from the approved configuration. Send an approved synthetic fixture through that access point with the enrolled user’s identity. Use its request ID to read the managed exchange. A generic `deny` can come from a size limit, an unsupported wire or another policy.

For example, a sensitive-data rehearsal for the Model Armor hook `privacy/armor` at revision 7 expects a result with `id=privacy/armor`, `policy_revision=7`, the selected phase, `decision=deny` and a positive `sdp_match` rule count. `model_armor_match` identifies a different filter match. `sdp_no_match` records the configured detector’s result on the inspected input. The revision identifies the AIPlex policy loaded for the call. A separately administered Google template can change under the same resource name.

Each new exchange stores an overall decision and whether any hook failed open, including outcomes outside its 64 retained detail rows. `inspection.omitted_results` counts discarded detail rows. When the expected result is absent from a truncated summary or an older row lacks a revision, the named claim remains unverified. Looking up today’s policy cannot recover historical evidence.

On a routed request the summary covers evaluated attempts. `delivery=withheld` describes the attempt selected to answer. A denial on an earlier attempt can coexist with a successful fallback. For a rehearsal that requires attributing final withholding to one named rule, use a single-attempt route or independent per-attempt evidence. A client delivery receipt and a managed hook result establish different facts.

## Recover a control-plane write

The usage explanation covers managed workload traffic. For a tenant update that returns `TENANT_VIEW_UNAVAILABLE`, the tenant handler has already saved the revision and failed while building the response view. Reload the tenant with its normal authenticated read, compare the current revision and desired configuration, then issue any further edit against the revision just read. Replaying a stale mutation can conflict with an intervening edit. For a transport failure with no response, commit status remains unknown until verified through the resource or an authoritative write receipt. Operator audit events can correlate a mutation and gateway status, but a generic 503, missing audit event or quota attempt supplies no proof of a particular committed revision.
