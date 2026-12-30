# Inspect a route and explain a request

Use InspectionPlex before deployment to find the hooks attached to a route. Use the managed usage ledger after a call to see what the gateway actually observed. An operator can use the Console’s **InspectionPlex** page or the CLI. Any authenticated caller can look up their visible records under **Usage → Explain a request**.

## Check a stored route

```sh
aiplex inspection coverage
aiplex inspection preview --surface genai
aiplex inspection preview --access-point ide --model gemini-pro
aiplex inspection preview --access-point ide --connection github -o json
```

`coverage` describes the wire adapters compiled into the running API. `preview` uses the current tenant’s saved hook policies and access-point configuration. It reports the ordered hooks, their policy revisions, fail-open settings, effective treatment of uninspectable input, non-text parts and streamed responses. The effective `streaming` value is shown as is, so `incremental` appears there. An access-point model includes the policies of **every configured backend**, including fallback backends. The first attempt that reaches the request hooks runs them before provider dispatch. Later attempts reuse the inspected request when the body is compatible. A direct surface resolves its tenant and surface hooks. A direct tool connection resolves its tenant and connection hooks. A tool binding on an access point adds the point’s hooks.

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
| `delivery=withheld` | The attempt selected to answer the caller withheld content. This includes withholding a provider error body. A response-phase streaming refusal can take place before dispatch. A refusal after part of an `incremental` stream was delivered is not `withheld`: its denying result carries rule `partial_delivery`. |
| `delivery=unknown` | The gateway has no end-client receipt proving delivery. A successful HTTP status or provider response cannot establish stream completion at the client. |
| `usage_bound` | `recorded` means saved counters with no incomplete-bound qualifier. `lower_bound`, `partial` and `ambiguous` preserve ledger uncertainty. Missing usage is `unknown`. Present zero counters are valid evidence. |
| `quota_state` | Current QuotaPlex state for a separately authorized attempt lookup. `unknown` covers absent receipts, unavailable quota data and undisclosed attempts. A reservation or settlement is accounting evidence. |
| `inspection` | The gateway’s hook decisions, phases, rule counts and policy revisions for this exchange. Historical results and synthetic gateway decisions can lack a revision. The receipt excludes content and credentials. |

The endpoint bounds correlation at 64 ledger reads and 128 visible records. When `truncated` is true, repeat the lookup for a specific child. An empty result means the retained ledger has no visible managed exchange for that ID. Calls that bypass AIPlex, delayed or failed ledger writes and retention expiry can yield empty results. Correlation describes visible recorded relationships. It does not certify the absence of other execution.

Results from a [shadow policy](request-hooks.md#shadow-mode) appear in `inspection` with `shadow: true`. Their `would_deny`, `would_transform` or `would_error` markers describe what the policy would have done. They do not change the record's hook decision or `delivery`, and they are not evidence that a rule was enforced.

## Verify a named inspection policy

For a Fleet rehearsal, send a synthetic test case through the rollout’s access point as the developer who signed in on the device. Set `REQUEST_ID` to the gateway’s `X-Aiplex-Request-Id` response header value. Inspect the exchange, then submit the ID as that developer.

```sh
aiplex requests explain "$REQUEST_ID" -o json
aiplex fleet report content-policy --request-id "$REQUEST_ID"
```

Fleet requires exactly one managed LLMPlex record for the same tenant, developer, access point and request ID. Matching multiple records returns `EXCHANGE_AMBIGUOUS`.

| Rollout configuration | What earns an `enforced` receipt |
| --- | --- |
| No `content_policy` | A retained result shows a configured hook denied the exchange. Fleet records `hook_denied` and the hook ID. A size limit qualifies. A synthetic gateway refusal on its own yields `UNRELATED_DENY`. |
| Named `content_policy` | One retained result matches the rollout’s `policy/hook` ID, policy revision and phase, with `decision=deny` and a positive count for the expected rule. Fleet records `rule_matched` and the hook ID. |

For example, pin the Model Armor hook `privacy/armor` at revision 7 with phase `request` and rule `sdp_match`. Check the positive case with a synthetic sensitive-data sample and a negative control that trips only a size limit. The positive case should earn `rule_matched`. The size-limit case should yield `UNRELATED_DENY`. Model Armor reports `model_armor_match` for a different filter match and `sdp_no_match` when the sensitive-data detector found no match. The revision identifies the AIPlex policy used for that call. An administrator can change the Google template under the same resource name. Verification against a live Model Armor template requires running the rehearsal in that deployment.

The aggregate decision and fail-open flag cover every evaluated hook result. The gateway retains up to 64 details in execution order, prioritizing denials and other consequential outcomes when full. `inspection.omitted_results` counts discarded details. A missing result or unknown revision leaves a named claim unverified. A later policy edit cannot supply the missing evidence.

Use a single-attempt route for a response-phase rehearsal. A routed receipt combines hook results across attempts. On new records, `inspection.response_withheld` describes only the attempt selected to answer. For example, a discarded backend can record a denial while a fallback succeeds. With multiple attempts, an otherwise qualifying response denial alone yields `MULTIPLE_ATTEMPTS` for both generic and named rehearsals because the detail has no attempt ID. A qualifying request-phase denial can still establish the claim. See [Fleet rehearsal outcomes](fleet-rollouts.md#content-policy-rehearsal).

## Recover a control-plane write

The usage explanation covers managed workload traffic. For a tenant update that returns `TENANT_VIEW_UNAVAILABLE`, the tenant handler has already saved the revision and failed while building the response view. Reload the tenant with its normal authenticated read, compare the current revision and desired configuration, then issue any further edit against the revision just read. Replaying a stale mutation can conflict with an intervening edit. For a transport failure with no response, commit status remains unknown until verified through the resource or an authoritative write receipt. Operator audit events can correlate a mutation and gateway status, but a generic 503, missing audit event or quota attempt supplies no proof of a particular committed revision.

## Map coverage of every route

Use the route coverage map to list the hooks configured on every stored route. It is an operator-only view. The CLI command is:

```sh
aiplex inspection coverage --routes
aiplex inspection coverage --routes -o json
```

The API route is `GET /api/v1/inspection/routes` with the optional query keys `limit` and `cursor`. It needs the operator role. The tenant comes from the verified identity only; a `tenant` query key returns 400. Any other query key also returns 400.

The map lists these routes for the caller's tenant:

- every stored model surface (direct);
- every stored tool connection (direct);
- every access point combined with each model, using the union of that model's backend surfaces;
- every access point combined with each tool connection.

Each route is resolved with the same resolver that `preview` and the gateway use. A route key has one of these forms: `surface/<id>`, `connection/<id>`, `access_point/<ap>/model/<name>`, `access_point/<ap>/connection/<ref>`, or `access_point/<ap>` for an access point whose configuration does not decode.

`coverage` without `--routes` still prints the wire adapter catalog described above. It does not read stored routes.

### Status

A status reports which phases have a mandatory hook configured. A hook is mandatory unless its `fail_open` setting is true.

| Status | Meaning |
| --- | --- |
| `none` | The route has no configured hooks. |
| `fail_open_only` | The route has hooks, but every one is `fail_open`. Nothing is mandatory. |
| `request_only` | At least one mandatory hook runs on the request phase. No mandatory hook runs on the response phase. |
| `response_only` | At least one mandatory hook runs on the response phase. No mandatory hook runs on the request phase. |
| `request_and_response` | Mandatory hooks run on both phases. This is the only status the CLI counts as fully covered. |
| `unknown` | The access point does not decode, so its configuration cannot be read. Never counted as covered. |

The status uses every hook on the route, including hooks that the listing omits. It reports configuration only.

### Flags

| Flag | Meaning |
| --- | --- |
| `stream_uninspected` | A model route has a mandatory response hook, but its effective `streaming` value is `passthrough_uninspected`. Streamed responses pass through without inspection. |
| `allows_uninspectable` | A mandatory hook has `on_uninspectable` set to `allow`. A body that the hook cannot inspect is allowed through. |

The `streaming` field shows the route's effective streaming value as it is. A route with no flags has neither condition. Flags are never null in the response; an empty list means none.

### Pages and limits

- `limit` defaults to 100 and must be between 1 and 500. Any other value returns 400.
- `cursor` is the base64url encoding of the last route key on the previous page. It may be at most 1024 bytes. A cursor that is not base64url or is longer than 1024 bytes returns 400. A cursor that names no current route is accepted; the page starts at the first key after it, so a walk continues when the last route of a page is deleted.
- Routes are sorted by key. Each page returns the routes whose keys come after the cursor.
- `total_routes` is the number of routes in the tenant at the time of that request.
- `next_cursor` is present only when more routes remain.
- Each route lists at most 32 hooks. When a route has more, `omitted_hooks` gives the number left out. The status and flags still use all of its hooks. Shadow hooks are listed apart, in `shadow_hooks`, also at most 32, with `omitted_shadow_hooks`.
- The map is computed on each request and keeps no state. If configuration changes between two page requests, later pages can show different routes or statuses. A walk over all pages is not a snapshot.
- If any store read or policy load fails, the endpoint returns 503 with no route data. It never returns a partial list.
- The CLI with `--routes` follows `next_cursor` with a page limit of 500. It stops with an error after 200 pages or when a cursor repeats, and prints no partial result as complete.

The CLI table shows the route, status, hooks, streaming value and flags. Its summary line counts every route whose status is not `request_and_response`, including `unknown`, as not covered.

### Not covered

Every response includes `not_covered`, a fixed list of traffic that this map does not list. An empty page, or a page where every route is covered, does not mean that all traffic is inspected. The list is:

- `a2a_agents`
- `skills`
- `websocket_sessions`
- `egress_callout_routes`
- `batch_and_file_content`
- `mcp_methods_other_than_tools_call`
- `access_point_memory`

MemPlex traffic through an access point (the `aiplex_memory__*` MCP tools and the `/ap/{id}/memory/{namespace}` REST routes) does not run tenant hook policies and is not listed as a route.

The CLI prints the same entries on a "Not listed here" line.

### What the map does not show

A status reports configuration, not proof that content was inspected. The map does not check scanner health, detector settings, whether the wire format has an extractor for the operation a client uses, dangling surface references, or traffic that bypasses AIPlex. Use a managed exchange and `aiplex requests explain` to see what the gateway observed.

This feature has not been validated against a large tenant, and this document makes no performance claim about it.
