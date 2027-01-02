# Changelog

AIPlex follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html) for the [supported interfaces](https://github.com/vamsiramakrishnan/aiplex/blob/v2.5.3/docs/compatibility.md). This log follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

One link connects a whole team. Each person signs in with the company account and runs one command, and Claude Code and Codex work, with nothing to set by hand.

### Added

- `aiplex join <link>` signs a person in, checks that the access point serves them and sets up Claude Code and Codex. The link, `<public URL>/join/<access point>`, holds no secret. It opens a page with the command. The Console shows it on the access point's page, `aiplex connect <access point>` prints it. See [Roll out to a team](https://github.com/vamsiramakrishnan/aiplex/blob/main/docs/team-rollout.md). The chart's route sends `/join` to the API; add it to a route of your own.
- The setup check `SIGN_IN_NOT_RENEWED` names an identity provider whose sign-in does not ask for a refresh token.
- `GET /ap/{id}/v1/models` names, in `granted_protocols`, the protocols on which the caller may call each model. The list itself does not check the grant of the surface.
- `aiplex auth print-headers` prints the request headers that an MCP client needs, as JSON.

### Changed

- `aiplex connect --token-helper` also covers the MCP server of Claude Code and Codex in user scope. They no longer need `AIPLEX_TOKEN` exported in the shell that starts them. Run the command again to change an existing setup.
- `aiplex login` waits for its turn when many people sign in at once from one address, or the deployment sheds load, instead of failing with HTTP 429 or 503.

### Fixed

- Claude Code and Codex stay signed in after `aiplex login` with a company identity provider. Until now `aiplex auth print-token`, which they run for a new token, sent the renewal to AIPlex's own token endpoint instead of the provider's, so the person had to sign in again whenever a token ran out. A sign-in now records where it is renewed. A session of an older release is renewed at the provider that issued its token. Several clients on one machine now renew one at a time: a provider that replaces the refresh token on every use could end the session when two did it at once.
- `aiplex login` asks Google for a refresh token, and says so when a provider returned none, with the setting that changes it.
- `aiplex login` reports a deployment that fails or cannot be reached, instead of "Device sign-in is unavailable".
- `aiplex auth print-token` tells a session that has ended from a provider that cannot be reached.
- `aiplex connect` and the Console's connect dialog offer a client whose protocol a model speaks through a [bridge](https://github.com/vamsiramakrishnan/aiplex/blob/main/docs/model-surfaces.md#opt-in-cross-protocol-bridges-accesspointmodelbridge-and-backendsbridge). They refused it, although its calls were answered. A model with several backends is offered on the protocols that it is served on, and no longer on those of its first backend.

## [2.5.3] - 2027-01-02

Long prompts pass through the gateway faster and with less memory: a streamed chat of 512 KiB through a model alias takes 1.6 ms instead of 12.1 ms in the in-process gateway benchmark. Behaviour is unchanged.

### Changed

- A model call with a long prompt costs less. A coding agent sends its whole conversation in every request, and the gateway passed over those bytes five times or more and held several copies of them. An access point now [reads and checks a request body once](https://github.com/vamsiramakrishnan/aiplex/blob/v2.5.3/docs/model-surfaces.md#a-request-body-is-read-and-checked-once). What is accepted, refused and sent to the provider is unchanged. `BenchmarkLongPrompt` on one machine, medians of 5, against a fake provider in the same process: a streamed chat of 512 KiB through a model alias took 12.1 ms and 9.0 MiB of memory before and takes 1.6 ms and 2.1 MiB now; of 4 MiB, 96.3 ms and 72.8 MiB before, 11.0 ms and 17.6 MiB now. Sending the same bytes without a gateway takes 0.28 ms and 1.6 ms. Short prompts cost the same as before. These are not latency claims for a deployment.
- Vertex AI surfaces find `gs://` references in a request without decoding it: checking a body of 512 KiB took 2.6 ms and 1.2 MB of memory before and takes 0.74 ms and 1 KB now.

## [2.5.2] - 2026-12-31

After an outage, AIPlex resumes traffic as soon as the backend accepts a probe. This release also frees concurrency slots held by completed nested calls and fixes quota configuration copies after a policy handover.

### Changed

- `AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN` defaults to `1m` instead of `5m`. After a long outage, an access-point model with one backend is tried again after at most a minute. Set `5m` to keep the previous limit. A longer `AIPLEX_UPSTREAM_BREAKER_COOLDOWN` needs no maximum of its own; it is then not doubled. The bundled alert `AIPlexCircuitBreakerOpen` now also fires for a breaker that keeps opening for less than two minutes.
- The log line of a circuit breaker that closes is no longer left out when the breaker opened less than a minute before.

### Fixed

- Nested calls share the place of their parent in a limit on open calls. If the provider ended the call of the parent without a usage report (`provider_ended`) while one of them was still running, the place is now free again when the last of them is over. Since 2.3.3 it stayed taken until the parent was settled, so the limit refused calls that it had room for: for good, if nobody reconciled the parent and `AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER` was off. The next recovery pass also frees the places that earlier releases kept. This concerns programs that embed [QuotaPlex](https://github.com/vamsiramakrishnan/aiplex/blob/v2.5.2/docs/quotaplex-core.md) and nest calls. The API nests calls only for shared agents, whose own call no provider can end.
- `aiplex db migrate --scope config` copies the quota policies, quarantined bindings and allocations to a target with the same active policy, also after that target has [handed over a policy](https://github.com/vamsiramakrishnan/aiplex/blob/v2.5.2/docs/quotaplex-integration.md#roll-out-a-changed-policy). Since 2.3.3 it took the record of such a handover, which `values-ha.yaml` turns on, for another active policy: it left them out and reported that the target has an active quota configuration of its own. If that was wrong for a copy of yours, run it again.
- After an outage, an access-point model with one backend no longer refuses other calls with `503 NO_BACKEND_AVAILABLE` while the first call streams its answer. The `2xx` response head of that probe now closes the [circuit breaker](https://github.com/vamsiramakrishnan/aiplex/blob/v2.5.2/docs/reliability-and-routing.md#models-with-one-backend) and, with `AIPLEX_BREAKER_BACKEND=store`, deletes the shared deadline. If the answer breaks off before another call has ended well, the breaker opens again for twice as long, as after any failed probe. Models with `backends`, `routing` or `cache` are unchanged.
- The [circuit breaker](https://github.com/vamsiramakrishnan/aiplex/blob/v2.5.2/docs/reliability-and-routing.md#circuit-breakers) learns at once that the provider has opened a WebSocket session. Before, it learned that only when the session ended, or not at all. After an outage, a session that was the probe therefore kept other calls away from the backend until it ended: they got `503 NO_BACKEND_AVAILABLE`, or went to the next backend if there was one. Now the opened session closes the breaker. Any other opened session takes back the sessions that did not open before it, which used to add up. Failures of other calls still count, and how a session ends still changes nothing.
- For models with `backends`, `routing` or `cache`, a WebSocket session that AIPlex refused after the upgrade, before it asked the provider, was recorded as `ok` and counted as a success for the breaker. It is now recorded as `not_granted`, `capacity_refused` or `refused`, and does not count. For a model with one backend, a `101` without a valid handshake no longer counts as a success.

### Upgrade

Read [Upgrade from 2.5.1](https://github.com/vamsiramakrishnan/aiplex/blob/v2.5.2/docs/compatibility.md#upgrade-from-251).

## [2.5.1] - 2026-12-31

With a SQLite database file, a model call no longer waits behind the usage ledger's write: 1.8x faster with one caller and 2.9x with four callers at once in the in-process gateway benchmark. Behaviour is unchanged.

### Changed

- A SQLite file database in WAL mode reads resources (get, list pages and kind fingerprints) on up to four `query_only` connections beside the one that writes, so a model call no longer waits behind the usage ledger's write. Writes, transactions, quota, replay claims, usage, audit and sessions stay on the writer; memory databases, `cache=shared` URIs, databases outside WAL mode and exclusive locking keep one connection, and PostgreSQL is unchanged. `BenchmarkGatewayModelCallSQLite` on one machine, medians of 6: 0.85 ms before, 0.47 ms after; with four callers at once (`BenchmarkGatewayModelCallSQLiteParallel`), 0.61 ms before, 0.21 ms after.

## [2.5.0] - 2026-12-30

A model call costs less: 4.9x less time and 45x less memory per call in the in-process gateway benchmark with memory stores, and 2.1x less time and 4.4x less memory with SQLite stores. Behaviour is unchanged; the numbers are from in-process benchmarks against a fake provider, not from a deployment.

### Changed

- A model call through an access point costs less. Measured in-process against a local fake provider with `go test ./internal/api -run '^$' -bench BenchmarkGatewayModelCall -benchtime 2000x` on a shared 4-CPU container: a median of 2.4 ms, 3.3 MB and 1,758 allocations per call before; 0.48 ms, 74 KB and 694 allocations after. These numbers include the fake provider and the loopback round trip, and are not a latency claim for a deployment.
- The in-memory usage ledger, used when no database is configured, no longer copies a tenant's history on each record. With 100,000 records stored, one append took 170 ms and 141 MB before and 5.3 µs and 2.4 KB after.
- The provider catalog is built once per process, compiled operation path patterns are reused (at most 4,096 of at most 512 bytes), and saved surfaces and access points are decoded once while their stored bytes are unchanged (at most 4,096 of each, specifications up to 64 KiB). Every call still reads the record from the store, so a change applies to the next call.
- A model call with one surface reads that surface from the store once instead of four times; the access point is still read five times, once to admit the call and four times to catch an edit or revocation while it waits. A tenant's contract discounts are listed once per change instead of on every priced call. With SQLite stores (`BenchmarkGatewayModelCallSQLite`), a routed call makes 7 reads instead of 9.
- With SQLite stores, the per-call queries (resource reads, the resource page list, kind fingerprints and the usage insert) are prepared once per store instead of parsed on every call, and usage records that are already waiting are written in one transaction, up to 32, with a savepoint per record so a refused record does not drop the others. PostgreSQL keeps one transaction per record and unprepared statements. `BenchmarkGatewayModelCallSQLite` on the same container: a median of 3.4 ms, 417 KB and 2,321 allocations per call before; 1.6 ms, 95 KB and 1,193 allocations after.
- A routed model call reads its body's model and stateful fields in one pass, copies the request fewer times, skips attributes on spans that are not recording, and validates its usage record without allocating.

## [2.4.1] - 2026-12-30

### Fixed

- Saving a shadow hook policy through a client that drops its mode can no longer turn on enforcement. An edit must explicitly keep shadow mode or select enforcement. A rejected edit leaves the revision unchanged.
- Strict readers can send `X-AIPlex-Inspection-View: enforcing` to omit shadow observations from inspection previews, usage records and request explanations, including history. Default responses retain the full evidence.
- The usage contract now describes the actual unknown cost response, which contains only `basis: unknown`. Known costs still require a scale. Replace older validators that require a scale for unknown costs.

### Upgrade

Finish upgrading all policy writers and serving replicas before enabling shadow policies. [Read the rollback steps](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.1/docs/compatibility.md#upgrade-from-233) before returning to 2.3.3. Removing just the mode from a shadow policy would enforce its hooks.

## [2.4.0] - 2026-12-30

### Added

- `aiplex clients verify <registration-id>` checks that [a client token reaches AIPlex](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/clientplex.md#verify-a-client). Before, a client plan stayed `configured-unverified` for ever. The command sends one small, billable model request with the client's token (`--credential-env` or `--credential-context`), and `POST /api/v1/clients/registrations/{id}/verification` (operator) judges it from the usage ledger. A plan says `verified` only while the registration and access point revisions still match. A request that finished more than 15 minutes ago, or a record dated more than one minute after the check, gets `409 VERIFICATION_REQUEST_TOO_OLD`. It proves one request with that token, not that the installed client sent it or that bypass is blocked, and it has not been validated against a live identity provider or a real client.
- `aiplex connect <access-point> --all` plans [every detected client](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/harness-onboarding.md#one-command-for-every-detected-client---all) with one of `--dry-run`, `--write` or `--check`. Setting up a workstation took one run for each client. `--check` exits 5 when any detected client is not current, a print-only plan included. A plan error stops every client before anything is written, but the writes are not atomic: if one fails, the earlier ones stay, and the command prints how to undo each. It has not been run against installed clients.
- Access points accept [A2A 0.3 clients](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/a2a-skills-audit.md#a2a-03-clients): `message/send` and `message/stream` for A2A connections and shared agents, beside the unchanged `tasks/*` methods, and an agent card for each agent at `/ap/{id}/a2a/{agent}/.well-known/agent-card.json`. The gateway spoke only the `tasks/*` methods before. A task ID and a context ID belong to the first caller that binds them, and another caller gets `403 TASK_FORBIDDEN` or `403 CONTEXT_FORBIDDEN`. A2A 1.0 is not supported, and nothing has been tried with a real A2A SDK or agent.
- The guide says [what is metered inside an agent call](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/a2a-skills-audit.md#what-an-agent-spends-inside), and tests now show it. A shared agent's model calls are recorded and limited as calls of the caller who invoked it. The calls inside a native or external agent are not seen, and its token usage stays unknown.
- `AIPLEX_BREAKER_BACKEND=store` [shares open circuit breakers](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/reliability-and-routing.md#shared-circuit-breakers) between replicas. Each replica had to see its own failures before it stopped calling a failing provider. Now a replica that opens a breaker publishes until when, and the others refuse until then. It works on PostgreSQL and SQLite only, the default stays `memory`, and the API does not start with `store` on the memory or Firestore backends. Failure counts and probes stay per replica, and when the store cannot be read a replica uses its own breaker. It has not been validated in a cluster or under load.
- `aiplex llm check-usage` checks that [each model surface still reports token usage](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/usage-ledger.md#daily-usage-check). It sends one small request for each surface through the access points named with `--access-point`, and reads what the ledger recorded. The requests are billable, so nothing is sent without `--send-billable-requests`, or when more than `--max-requests` (default 25) are planned. Streaming, WebSocket, media, moderation, rerank and batch surfaces are not checked. It is tested against a fake server only.
- A tool connection with a `sampling` block answers [sampling requests during a tool call](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/mcp-runtime-authorization.md#sampling-during-a-tool-call). A tool server that asked for a model answer got no answer. The model call now runs through the caller's own access point, under the caller's policy, quota and ledger. It works only for `tools/call` on `/ap/{id}/mcp` with `execution.mode` `isolated-session`, takes text only, and no person reviews the prompts. It has not been validated against third-party tool servers.
- Response hooks can [inspect a model stream as it arrives](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/request-hooks.md#incremental-inspection) with `streaming: incremental`. Before, a stream was inspected only after it had been buffered whole. The newest `hold_back_bytes` of text (default 1024, from 256 to 8192) are held back. It works only for OpenAI Chat Completions and Anthropic Messages SSE and with local hooks that can only deny. A deny can come after part of a match has reached the caller, for example when the match is longer than the held text. A refusal after any byte is recorded as `partial_delivery`, and Fleet does not count it as enforced. It has not been validated against live providers or SDKs.
- A hook policy with `mode: shadow` [records what its hooks would have decided](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/request-hooks.md#shadow-mode). Before, a new hook policy could only be tried by enforcing it. A shadow policy runs beside the enforcing ones, cannot change a request or response, and writes results marked `shadow: true` to the request evidence. The first rule is `would_deny`, `would_transform` or `would_error` when the hook would have denied, replaced text or failed. The egress callout and `ext_proc` paths do not run shadow hooks. A relayed or `incremental` stream and a relayed raw body are recorded as `shadow_not_read`. A cache hit has a shadow response result only when an enforcing response hook inspects it. Shadow hooks run before delivery and add their run time. Fleet refuses a rollout that names a shadow policy with `policy_is_shadow`. 2.3.3 cannot read a policy with `mode`, so [do not save one while it still runs](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/compatibility.md#upgrade-from-233). The Console does not mark shadow results yet. It has not been run against live scanners or Model Armor.
- `GET /api/v1/inspection/routes` (operator) and `aiplex inspection coverage --routes` [map the hooks on every stored route](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/inspection-and-request-evidence.md#map-coverage-of-every-route). `preview` showed one route at a time. The map reports configuration, not proof that content was inspected, and lists what it leaves out, A2A agents and skills among them. Hooks of shadow policies do not count toward a route's status or flags, and are listed apart as `shadow_hooks`.

### Changed

- A tool whose schema drifted from its pin in `enforce` mode is [quarantined](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/tool-connection-auth.md#schema-drift-quarantine). Before, only the listing failed and calls of the tool still ran. Now they are refused with `TOOL_SCHEMA_QUARANTINED` until an administrator accepts a digest, with `aiplex mcp connections accept-schema` or the API. `aiplex mcp connections schema <id>` shows what is quarantined. Drift is seen only when the tools are listed through AIPlex.
- A tool server that returns an MCP task handle instead of a result is refused with `UPSTREAM_TASK_UNSUPPORTED`. The call was settled as complete although the work could still be running. Now [the quota hold stays](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/quotaplex-integration.md#calls-without-a-final-usage-report) until it is reconciled, or expires if `AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER` is set. AIPlex does not run MCP tasks.
- A Gemini Live [usage message without any known counter](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/model-metering-profiles.md#websocket-sessions) no longer settles the session at zero: the hold stays and the usage is unknown. A counter that a later message omits or sends as `null` keeps its last value instead of dropping to 0, which could make input tokens negative. That value may be lower than the true one. Not validated against the live Vertex service.

### Upgrade

Read [Upgrade from 2.3.3](https://github.com/vamsiramakrishnan/aiplex/blob/v2.4.0/docs/compatibility.md#upgrade-from-233).

## [2.3.3] - 2026-12-29

### Added

- `gemini-agentic-text` admits [inline images and PDFs](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.3/docs/model-metering-profiles.md#inline-images-and-pdfs). A coding agent that opened a screenshot got `400 QUOTA_UNBOUNDED_REQUEST`, and so did every later turn of that conversation. In an estimate an image counts as 1,120 tokens instead of the size of its data.
- `AIPLEX_QUOTA_POLICY_HANDOVER`, in the chart `api.rollout.policyHandover`, lets replicas with the previous quota policy keep serving for up to an hour after a new revision is active. Without it they refuse every metered call until the rollout has replaced them, as in 2.3.0. [Roll out a changed policy](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.3/docs/quotaplex-integration.md#roll-out-a-changed-policy) says what applies during a handover, that both sides need this version, and how to undo a change.
- `AIPLEX_MAX_IN_FLIGHT_BODY_BYTES` limits the [sum of the request bodies](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.3/docs/high-availability.md#load-shedding) that a replica holds for gateway calls, by default to an eighth of `GOMEMLIMIT`. A call that does not fit gets `503 SERVER_OVERLOADED` with `Retry-After`. Many long prompts at once could exhaust the memory of a replica and end all its calls.

- An access-point model with one backend has a [circuit breaker](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.3/docs/reliability-and-routing.md#models-with-one-backend), as each backend of a routed model has. After five consecutive failures of the provider (`5xx`, broken connections and streams; not `429`) its calls get `503 NO_BACKEND_AVAILABLE` with `Retry-After` for 30 seconds, before quota admission and before anything is sent. Then one probe is sent; each failed probe doubles the time, up to 5 minutes. During an outage every call used to take a reservation and a place among the open calls, reach the provider and fail. Set it with `AIPLEX_UPSTREAM_BREAKER_FAILURES` (`0` turns it off), `AIPLEX_UPSTREAM_BREAKER_COOLDOWN` and `AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN`. The breakers are per replica. A new counter, `aiplex.routing.breaker.refusals`, counts the refused calls.

### Changed

- `503 NO_BACKEND_AVAILABLE` of a routed model whose backends all have an open breaker says in `Retry-After` when the first of them lets a probe through, instead of always `1`.
- A model call lets go of its prompt when the provider begins to answer. 2.3.0 kept copies of it in memory until the answer had ended.
- A model call copies its prompt fewer times while it is checked: valid JSON is checked on its own bytes, and the check just before dispatch reuses the result of admission when nothing changed. A 4 MB Gemini call allocates about 25 bytes per prompt byte instead of about 50. With 16 concurrent 6 MB prompts on `aiplex dev` the API's peak memory grew by 267 to 341 MB instead of 482 to 488 MB ([memory and long prompts](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.3/docs/high-availability.md#memory-and-long-prompts)).
- A call that the provider, tool server or agent ended without a usage report gives back [its place among the open calls](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.3/docs/quotaplex-integration.md#calls-without-a-final-usage-report) at once. It keeps its reservation, and its reason is `provider_ended`. With `AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER` it is booked within seconds instead of after that time.
- `500`, `503` and `504` of a Google model on Vertex release the reservation, because Google charges only for a `200`. Partner models, the Gemini Developer API and Business AI Code keep it as before.
- `values-ha.yaml` gives each API pod 4 GiB instead of 1 GiB, because of [long prompts](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.3/docs/high-availability.md#memory-and-long-prompts).
- `values-ha.yaml` ends cancelled calls after 5 minutes and other calls without a usage report after 10 minutes. Both times take precedence over those in the quota file. Set them to `"0"` until the last 2.2.0 pod has stopped.
- `values-ha.yaml` hands a replaced quota policy over for 10 minutes.
- A replica whose quota policy has been replaced asks its callers to try again: `503 QUOTA_CONFIGURATION_INACTIVE` with `Retry-After: 5` and a message of its own.
- `400 QUOTA_UNBOUNDED_REQUEST` names the part of the request that a text profile refuses.

### Upgrade

Read [Upgrade from 2.3.0](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.3/docs/compatibility.md#upgrade-from-230).

## [2.3.2] - 2026-12-29

### Added

- Administrators can now check setup and billing from their coding agent. `aiplex mcp serve` adds five read-only admin tools: `setup_checks` (the `aiplex doctor --setup` report), `quota_deployment_plan` (the plan behind `aiplex quota deployment-file`, as a summary plus the full plan), `billing_config` (which billing settings the server has and which are missing), `price_sync_plan` (what a price sync from the Google Cloud billing account would write; it writes nothing, and an administrator applies a reviewed plan in the Console or with `aiplex usage prices sync --apply`) and `billing_reconcile` (the `aiplex usage reconcile` report, computed on the server). Unpriced models and records of unknown cost are reported as unknown, never zero. Refusals name the missing role, billing setting or Google permission. The Claude Code `aiplex-gcp-setup` skill now walks an administrator through setup checks, price sync, the quota file, reconciliation, the MDM bundle and the egress bridge. These tools are tested against fake API servers only. See [harness onboarding](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.2/docs/harness-onboarding.md#aiplex-mcp-serve).
- Console: administrators get a [Setup page](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.2/docs/cli.md#setup-checks) that runs the setup checks, grouped by severity, with a copy button for each fix command. It also downloads a fresh quota file from the deployment plan, showing the plan's warnings, unpriced models and validation; merging into an existing multi-tenant file stays with `aiplex quota deployment-file --from`. The prices page can [sync prices from Google Cloud](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.2/docs/price-sync.md#from-the-console): it checks prices, applies only the rows you select, and refuses a stale plan. SKU mapping entries drafted by a model are saved only after each one is accepted, and concurrent edits are refused. A [Billing reconciliation](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.2/docs/usage-ledger.md#from-the-console) screen compares recorded cost with the Cloud Billing export per day, access point and surface, with totals per currency and the unattributed bucket, and shows unknown cost as unknown or a lower bound, never 0. All three screens use the server's Google identity.
- Administrators can now sync model prices from the deployment's Google Cloud billing account and reconcile the usage ledger with the Cloud Billing export from the API, using the server's own Google identity (Application Default Credentials or workload identity; no keys in configuration). New admin routes under `/api/v1/billing`: `GET /config`, a per-tenant reviewed SKU mapping (`GET`/`PUT /price-mapping`, guarded by its digest), `POST /price-mapping/draft` (a model drafts entries through an access point, in process and with the admin's own credential; nothing is stored), `POST /prices/plan` (writes nothing) and `POST /prices/apply` (refused with 409 `PRICE_PLAN_STALE` when the plan changed), and `POST /reconcile` (the same report as `aiplex usage reconcile -o json`). Configure them with `AIPLEX_BILLING_ACCOUNT`, `AIPLEX_BILLING_EXPORT_TABLE`, `AIPLEX_BILLING_SERVICE` and `AIPLEX_BILLING_JOB_PROJECT`; the setup check `BILLING_NOT_CONFIGURED` (info) names what is missing. Mapping entries can now be `rejected`. The Go SDK has a method for each route. Tested against loopback fakes only. See [price sync from the API and Console](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.2/docs/price-sync.md#from-the-api-and-console).

## [2.3.1] - 2026-12-29

### Added

- [Live acceptance](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.1/docs/production-qualification.md#live-acceptance) for a staging deployment: `tools/qualify_enterprise_agy.sh --live --phase` runs `identity`, `priced`, `snapshot`, `recheck`, `coverage` and `reconcile`. Each phase is bounded, stops at its first unexpected answer and reports reason codes, never tokens, prompts or response bodies. The priced phase sends three calls only when each caller has one request left, and at most two reach the provider. Coverage runs on an enrolled workstation and fails on any direct path to a governed model host.
- `--live --phase preflight` checks every prerequisite of live acceptance at once, with no model calls, and prints the operator command that fixes each gap.
- `aiplex quota deployment-file` writes the quota file (`AIPLEX_QUOTA_FILE`) from the saved model surfaces, tool connections and agent connections: a request-count binding for every operation, the next policy revision with its expected digest, and the checks a replica runs at boot, which must pass before anything is written. Configured bindings are kept; with `--from` the rest of the current file is too. See [generate the file from what is saved](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.1/docs/quotaplex-integration.md#generate-the-file-from-what-is-saved).
- **Pin Vertex AI surfaces to Provisioned Throughput or pay-as-you-go.** A Vertex surface can set [`consumption`](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.1/docs/model-surfaces.md#provisioned-throughput-or-pay-as-you-go-consumption): `"dedicated"` uses Provisioned Throughput only (over the order is a 429, not a pay-as-you-go charge), `"shared"` uses pay-as-you-go only. Callers can never choose. Not yet: ledger recording of the mode, rate limits from Provisioned Throughput capacity, or a test against a live order.
- `aiplex mdm bundle` writes everything an MDM administrator uploads for macOS, Windows and Linux, plus a README with upload steps, the CLI install line, a verify command and a canary note. It checks the access point and each harness against the API first, and writes no credentials. `aiplex mdm export` no longer defaults `--access-point` to `default`. [Guide](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.1/docs/integrations-iap-wif-envoylite-mdm.md#one-command-for-the-whole-upload-aiplex-mdm-bundle)
- `aiplex usage reconcile` checks the usage ledger against the Google Cloud Billing export in BigQuery once a day. For each UTC day, access point and surface it compares the billed cost (gross, or net of credits with `--compare net`) with AIPlex's settled and estimated cost. It shows unknown costs as unknown, never converts currencies, and lists unlabelled Vertex AI cost separately as unattributed. It marks the newest two days incomplete, and exits 1 when a complete day is outside `--tolerance`. It has been tested against BigQuery fakes only, not a live billing export ([daily reconciliation](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.1/docs/usage-ledger.md#daily-reconciliation-with-the-cloud-billing-export)).
- `aiplex usage prices sync` writes model prices from what a Google Cloud billing account actually pays, contract prices included, read from the Cloud Billing Pricing API. A reviewed mapping file says which SKU is which model and meter. `--draft-with <access-point>/<model>` lets a model propose entries, which are saved as `proposed` and never applied until a person accepts them. Accepted entries must pass exact checks first: token units only, one tier, exact conversion, one SKU per meter, and both input and output priced. Anything else stays unpriced and is listed. Not yet validated against a live billing account. See [price sync](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.1/docs/price-sync.md#checks-before-anything-is-written).
- **Price books from saved prices.** `aiplex quota deployment-file` and `GET /api/v1/quota/deployment-plan` now render QuotaPlex `price_books` from the tenant's saved `model-price` records, so budgets and the usage ledger use one price. A book is rendered only where it prices a model exactly: bindings with a `model_version`, with no tiers, selectors or effective dates, and in the money meter's currency and scale. Every other model is listed in `unpriced` with the reason and stays unknown cost, never zero. Unchanged books keep their revision. See [price books from saved prices](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.1/docs/quotaplex-integration.md#price-books-from-saved-prices).
- Vertex AI calls now carry server-set `aiplex_surface`, `aiplex_access_point` and `aiplex_tenant` [billing labels](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.1/docs/usage-ledger.md#billing-labels-on-vertex-ai-calls), so the Cloud Billing export can be grouped the same way as the usage ledger. Google models get them in the request body and Claude on Vertex in the `X-Vertex-AI-Labels` header. Callers cannot set or override `aiplex_*` labels, and a surface can opt out with `billing_labels: false`. Labels count only on pay-as-you-go traffic, the Claude header is unverified, and nothing has been checked against a live billing export.
- Setup mistakes that used to fail silently are now reported with the command that fixes them. `aiplex doctor --setup` and `GET /api/v1/setup/checks` (admin) find role bindings that match nobody, operations without a quota binding, budgets or access point QoS without QuotaPlex, budgets that match no call, unpriced access point models and missing identity sources. The API logs the same findings at boot. See [setup checks](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.1/docs/cli.md#setup-checks).

### Changed

- The Helm chart now runs the egress bridge by default: Envoy and `aiplex-egress-extproc` in one pod, wired to the chart's own API, with `egress.enabled: false` to leave it out ([egress bridge in the chart](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.1/docs/enforced-egress.md#the-egress-bridge-in-the-helm-chart), [chart values](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.1/docs/kubernetes.md#the-egress-bridge-is-on-by-default)). `aiplex envoylite render --egress` renders the bridge with one flag and takes the API URL and access point from the CLI context. Envoy now strips the caller-token header on exempt token hosts as well. The bridge is not a CONNECT proxy, and direct provider paths must still be blocked in the network.

## [2.3.0] - 2026-12-25

### Added

**Budgets and quota**

- Calls of a replica that was killed become `unknown` about a minute later, with the reason `replica_lost`, instead of holding budget out of sight. Calls that a drain cuts off are booked before the replica exits.
- [Provisional settlement](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/quotaplex-integration.md#calls-without-a-final-usage-report): when an operator lets calls without a final usage report end by age, they are booked with what the provider reported and an estimate of the text that was sent and received. Budget views show how many requests were booked that way (`estimated_requests`).
- `aiplex quota inventory attempts --state admitted|dispatching|unknown --older-than 1h`, the same filters in the API, the SDKs and the Console.
- `aiplex_quota_settlement_backlog` and `aiplex_quota_settlement_oldest_age_seconds` show usage reports that wait to be booked. `aiplex doctor` reports `QUOTA_SETTLEMENT_BACKLOG`, and the alert `AIPlexQuotaSettlementBacklog` fires after five minutes. `aiplex quota inventory terminal-pending` and the Console list them with the reason of the last failure.
- `loadtest quota` measures on your own PostgreSQL database what a shared budget adds to a call.
- `aiplex doctor` names a saved budget that the API cannot read (`BUDGETS_UNREADABLE`), and the commands that print and replace it. Such a budget can be replaced in place.

**Calls to models, tools and agents**

- [Time limits for upstream calls](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/connected-plexes.md#time-limits-for-upstream-calls): `network.connect_timeout`, `network.response_header_timeout` and `network.request_timeout` in the connections file. Durations in that file can be text, such as `"300s"`. The API logs the limits in force when it starts.
- The log line [`upstream call failed`](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/observability.md#failed-upstream-calls) names the model, tool or agent, the phase, whether the request was sent, and the time limit that ended the call.
- A new replica fetches its first tokens and opens its first connections to upstreams [before its port opens](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/high-availability.md#first-calls-of-a-new-replica), so that its first calls do not wait for them.
- Operators can [quarantine an agent connection and clear it](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/a2a-skills-audit.md#how-trust-is-earned-and-lost): `aiplex a2a connections quarantine <id>` with `--reason` and `--clear`, `POST` and `DELETE /api/v1/a2a/connections/{id}/quarantine`, and the SDKs. Nothing could clear a quarantined connection before.

**Limits, load shedding and the audit log**

- Metric `aiplex.audit.events_lost` and Prometheus rule `AIPlexAuditEventsLost` for events that did not reach the [audit log](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/authorization.md#audit-log). `aiplex.audit.mutations` now counts only the events that did.

**Delegated OAuth sessions**

- Access tokens of delegated OAuth sessions in use are [refreshed in the background](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/identityplex.md#access-tokens) before they expire, so that calls do not wait for the provider.
- When a delegated OAuth session cannot be used, the answer, the log and the metrics `aiplex_oauth_session_storage_errors_total` and `aiplex_oauth_token_refreshes_total` say why.
- Metric `aiplex.oauth.sessions_not_stored` and Prometheus rule `AIPlexOAuthSessionsNotStored` for refreshed sessions that only the memory of a replica holds. [Do not restart it](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/identityplex.md#one-refresh-at-a-time) until they are stored.

**Alerts and monitoring**

- `GET /api/v1/alerts/event-types` has `event_types` with the severities, the meaning and the detail keys of every alert. `aiplex alerts events` and the Console show them, and the Go, Python and TypeScript SDKs return them.
- Metric `aiplex.alerts.deliveries` and Prometheus rule `AIPlexAlertDeliveryFailed` for alerts that a webhook did not get. `aiplex.budget.threshold_crosses` is now counted.

**Command line, bulk files and moving data**

- `aiplex export` lists what the bundle holds and what it leaves out, on stderr and in `skipped_sections`. `aiplex import` prints what a bundle does not hold, and its dry run fails with the name of every reference that is neither in the bundle nor in the tenant.
- `aiplex db migrate --escape-text` copies rows with [text that PostgreSQL cannot store](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/storage-and-databases.md#text-that-postgresql-cannot-store), such as a path with a zero byte in the audit log of 2.2.0. Without it the command names these rows, and copies nothing. An audit event with escaped text no longer verifies in the copy, and the command says so.
- `aiplex budgets get` shows `self_service_topup: false` and the refusal message.
- `aiplex approvals get` shows the justification of a request. For a batch it names the models that need the approval.

**Simulation and storage**

- `aiplex access-points simulate`, the API, the SDKs and the Console name the error code a call would get from each blocked backend.

**Deployment**

- `values-ha.yaml` marks API pods with `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`, so that a node scale-down does not cut streams. [Node scale-down and eviction](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/high-availability.md#node-scale-down-and-eviction) explains the cost and what it does not stop.

**Documentation**

- [Alert webhooks](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/alerts.md) describes the request, its signature, retries and limits.
- The guides name every environment variable that AIPlex reads, and the [configuration page](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs-site/docs/operations/configuration.md) has a row with the default for every setting in `internal/config/config.go`. Tests compare the settings, defaults, error codes and metric names of the guides, the routes written with their method, the commands in shell blocks and the chart's values with the product, so a wrong one fails CI.
- [In-cluster upstreams](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/high-availability.md#in-cluster-upstreams) explains why a few API replicas can keep a few pods of a model server busy while the others are idle, and what helps.

### Changed

**Budgets and quota**

- On PostgreSQL, calls that share a budget wait for each other for the length of one commit. In 2.2.0 they failed each other's serialization checks and started over. With one tenant-wide budget, four replicas and 33 calls a second, 2.2.0 refused a quarter of the calls and added 3.6 s to the median of the others. Now all of them run and the median is 17 ms ([measurement](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/production-qualification.md#calls-that-share-one-budget)).
- A call that still waits too long is refused with `503 QUOTA_BUSY` and `Retry-After: 1`. In 2.2.0 this was `503 QUOTA_UNAVAILABLE`, which now means that the quota store failed.
- Budget status leaves out top spenders until an admin asks with `--top-spenders` or `include_top_spenders=true`. They are summed from the usage ledger, which timed out on budgets with many calls. An empty list now means that nobody has spent; if the ledger cannot be read or has no record of what the counters show, the field is missing.
- A budget's `refusal_message` may have 512 characters, as documented, and `display_name` 128, in any script. 2.2.0 counted bytes and stopped at 256 and 128. Read the [upgrade notes](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/compatibility.md#upgrade-from-220) before you use longer texts with 2.2.0 replicas running.
- The refusal of a budget and its alert name the amount that is only reserved for calls that are not settled. Both said "exhausted" when such calls held everything and nothing was spent.
- A refusal by a parent budget shows the parent's `refusal_message` and leaves out the top-up link when the parent sets `self_service_topup: false`. The parent's ID, name and amounts stay withheld.
- The message of a budget's refusal also reaches users of `aiplex mcp code` and of its Python client, and clients of Gemini Live sessions in the close reason. They saw only the code. `aiplex voice` does not show it.
- The close reason of a WebSocket session that is refused after its start is the code followed by the message. Quota refusals had the code alone, and refusals by an access policy the message alone.

**Calls to models, tools and agents**

- Model, tool, agent and A2A calls wait up to 300 seconds for the response headers. The limit was 15 seconds, so a model that needed longer for its first byte was cut off. Connecting is limited to 10 seconds, and a dead connection is found within 45 seconds.
- A model, tool or agent call that gets no complete answer has one status and code, with or without quota: `504 UPSTREAM_TIMEOUT` after a time limit, `502 UPSTREAM_UNAVAILABLE` without response headers, and `502 UPSTREAM_RESPONSE_INCOMPLETE` when the answer broke off. The message and `X-Should-Retry` say whether a repeat can run and be billed twice. An answer that arrived and that AIPlex holds back, for example because quota could not record it, has `X-Should-Retry: false`.
- A tool call that the tool has answered, but that quota could not record, is refused with JSON and `dispatch: responded` instead of plain text. An A2A answer that quota holds back has the quota's own status and code instead of `502 A2A_UPSTREAM_READ_ERROR`.
- A complete answer without usage, or whose usage lacks a figure that the quota meters, is delivered under quota once its call is recorded as unknown. The call keeps its hold, and the ledger class is `usage_missing`. Such an answer used to be refused, or a stream lost its last event.
- A WebSocket session whose provider connection is lost closes with `1011` and the reason `UPSTREAM_RESPONSE_INCOMPLETE` instead of `1001`.
- The `credit_card` rule of request hooks finds only numbers that begin and are grouped [like those of payment cards](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/request-hooks.md#redact). It masked one in ten of all numbers with 13 to 19 digits, among them Unix times and serial numbers.

**Limits, load shedding and the audit log**

- `429 RATE_LIMITED` says in `Retry-After` how many seconds the caller's window still lasts, instead of always `60`.
- `AIPLEX_RATE_LIMIT_BACKEND=store` needs PostgreSQL or SQLite. With another storage backend the API refuses to start instead of counting per replica.
- The per-caller rate limit no longer counts `POST /auth/token-hook`, which Hydra calls for every token, `POST /api/v1/egress/settle`, whose refusal lost the usage of a finished call, and the public documents that a client reads before it signs in.
- The per-caller rate limit and the share of one caller are checked before the API reads anything about the caller from the database. A caller that ignores its refusals no longer takes database connections from the others.
- The [audit log](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/authorization.md#audit-log) leaves out requests that a rate limit or load shedding refused, requests to paths without a route, and callbacks without their secret. Everybody could write such events without a limit. The metrics and the server log still show them.
- The audit events of refused and failed requests are stored in the background, up to 200 in one transaction. A caller whose change succeeded still gets the answer after its event is stored.
- A path or query that does not decode to UTF-8 without NUL is refused with `400 INVALID_REQUEST`. On PostgreSQL such a request was a `500` or `503`, and the audit entry of a mutation was lost.
- Load shedding has a third lane, `self_service`, for the routes that any signed-in caller may use. The lane follows the route's policy class instead of its path, so such a caller can no longer fill the slots that operators and connectors need.
- One caller can hold at most three quarters of the gateway or self-service slots of a replica. Requests above that get `429 RATE_LIMITED` with the reason `caller_share`. Settlements of the egress processor count in a share of their own.
- `TRUSTED_PROXY_HOPS` also applies to the per-caller limits. When it is set, callers without a valid token are told apart by their address instead of sharing one limit. What a client itself writes into `X-Forwarded-For` is not read any more; an invalid or very long entry used to make the client count as the proxy.
- `aiplex_http_requests_shed_total` has the label `lane`, and refusals are logged once per lane and reason every ten seconds with the caller that holds the most slots.

**Delegated OAuth sessions**

- A sign-out, a new sign-in or a refused grant of a delegated OAuth session applies to every replica at once. In 2.2.0 other replicas used the old session until their cache expired. Each replica now reads a [record](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/identityplex.md#session-record) of the session before every use, so the default of `AIPLEX_OAUTH_SESSION_CACHE_TTL` is `5m` instead of `30s`.
- A sign-out of a delegated OAuth session keeps the grant until the provider has revoked it. `502 OAUTH_REVOKE_FAILED` says which step is missing, and a repeated request [continues there](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/identityplex.md#finish-a-sign-out). 2.2.0 destroyed the grant also when the revocation had failed.
- Delegated OAuth sessions are refused in the same way for models, tools, agents and live sessions: `401 DELEGATED_OAUTH_REQUIRED` with the reason and the sign-in path when the user has to sign in, and `503 CREDENTIAL_UNAVAILABLE` with the reason and `Retry-After` when the session cannot be used for now.

**Alerts and monitoring**

- An alert webhook saved without `enabled` is on. It used to be saved switched off without a word. Webhooks that were saved that way stay off until you save them again.
- `quota.unknown_exposure` goes to each webhook once an hour for all replicas together. Every replica used to send it every 30 seconds.

**Command line, bulk files and moving data**

- `aiplex db migrate` opens the source for reading only and refuses one that is missing, empty or at another schema version. It compares the copy with the source before it commits, checks that the source did not change meanwhile, and creates SQLite files with mode 0600. It accepts `host=... dbname=...` addresses and refuses address forms it does not know. A dry run also asks whether a PostgreSQL target can be written, and ends with the error and exit code that the copy would end with. The command prints a line on stderr before each table, and its report has the new fields `unstorable_rows`, `unstorable` and `escape_text`.
- `aiplex db migrate --scope config` also copies [what was decided about quotas](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/storage-and-databases.md#copy-only-the-configuration): the active policies, quarantined bindings and the allocations of the organization. Without them the policies had to be activated again before an API started on the copy, and a tenant that draws from the organization was refused.
- `aiplex export` leaves out alert webhooks whose URL can hold a credential: those for Slack and PagerDuty, and those with a query string. `skipped_sections` names each one with the command that creates it again.
- Administrators read saved agent bindings without the grant `aiplex:governance:read:bindings`, so `aiplex export` works with the `admin` role alone. Every other caller still needs the grant.
- `aiplex budgets bulk-adjust` sends 1,000 rows per request. A repeat with the same key continues where the command stopped, also for a file that 2.2.0 sent in one request. When the rate limit of the API is reached, the command says how long it waits and goes on. It exits with `1` if a row was not applied or, in a dry run, is not valid. 2.2.0 exited with `0`.
- `POST /api/v1/budgets/{id}/adjustments:bulk` finishes a request that it accepted even if the caller disconnects. If the server itself stopped, the same request finishes the run once 6 minutes have passed since the last attempt began, also a run of 2.2.0. It keeps overrides that were set or changed after the run first began. Until then `409 BULK_ADJUSTMENT_PENDING` says in `Retry-After` how long that takes. 2.2.0 refused the key for ever.
- A second row for the same scope in one `adjustments:bulk` request fails and names the first, unless both are top-ups with an `entry_id` of their own. 2.2.0 credited both top-ups, and of two overrides it kept only the last. `aiplex budgets bulk-adjust` refuses such a file before it sends anything.

**Simulation and storage**

- `aiplex access-points simulate` runs the checks of a live call instead of a copy of some of them, for the plain and the streaming request. A check with `--expect eligible` can now fail for an alias whose calls already fail.

**Deployment**

- On PostgreSQL, API replicas that start at the same moment take turns within a second. A replica that found another one checking the schema waited five seconds before it asked again.
- Server log lines that packages write through Go's `log/slog`, and those of the standard logger, now have the same format as all others. They used to be plain text between the JSON lines.
- Helm: `api.concurrency.adminMaxQueued` is 64 instead of 32, `adminMaxInFlight: 0` is accepted, `api.drainTimeout` must be whole seconds or minutes, and `api.podAnnotations` values must be strings. The variables of `api.storage.pool` are refused in `api.env`.

### Fixed

**Budgets and quota**

- A usage report could be lost when the database was busy at the end of a call, and its budget stayed held. The report is now accepted and booked in one transaction, and kept for a later try if that cannot commit.
- A stream whose caller leaves between the provider's last event and the end of the answer is booked with its final usage. That usage was dropped, and the call held its budget.
- `AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER` covers every caller that leaves. It missed those that stopped reading or closed the connection while an answer was written, and those of tools, agents and metered WebSocket sessions. Their calls held their budget.
- A response on a token-metered Realtime or Responses session that failed, was cancelled or ended incomplete is settled with the usage that the provider reports for it. It used to stay held. A Gemini Live window that is cut off keeps the usage reported so far.
- Calls that end while the quota store is out of reach, for example during a database failover, are booked when it is back. In 2.2.0 their usage was lost and they held their budget without a trace.
- A prompt that Google blocks is settled with the usage it reports. It used to stay unknown.
- A model call under quota holds its request body twice in memory while it waits for the provider, like a call without quota. It was four times.
- An MCP resource or prompt request that was never sent is settled at zero, and the size of its answer is no longer counted twice in the usage ledger.
- `aiplex quota unknown`, the metrics and automatic release read a list of open attempts instead of every attempt ever recorded. On a tenant with many recorded calls, 2.2.0 released calls long after the configured time.
- The unknown amounts in `GET /api/v1/me/budgets` covered only the first 2,000 recorded calls of a caller.
- Callers of models, tools and agents read the whole text of a budget refusal. A text over 512 bytes was cut, or replaced by "Too Many Requests".
- A caller who leaves no longer gets the calls of others refused. Calls that need the saved changes of an allowance or the contract discounts at the same moment share one read. It ended with the call that had begun it, and the others got `503 QUOTA_BUDGETS_UNAVAILABLE` or `503 QUOTA_DISCOUNTS_UNAVAILABLE`. The log now names the reason of the second one too.

**Calls to models, tools and agents**

- A slow or failing provider was answered with `503 EXECUTION_UNAVAILABLE` under quota, without a line in the log. The caller now gets the failure itself, and a provider's own error unchanged.
- A model stream or another body that breaks off or reaches its time limit no longer ends like a complete answer. The caller gets an [error event](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/access-points.md#response-headers) in its own protocol and a broken transfer, or a `502` or `504` if it has received nothing yet.
- The circuit breaker and `fallback.on` see provider errors, time limits and broken answers of calls under quota.
- A WebSocket session that the provider refuses is logged, has the ledger class `upstream_error`, and counts for the route and its circuit breaker. It was recorded like a session that had run.
- A damaged event of an Anthropic model that is served through a bridge ends the stream with the error `bridge_error`. The event was left out, and the answer looked complete.
- The provider's own `X-Should-Retry` reaches the caller with the provider's errors.
- Image, audio, file and batch calls, and sessions under a request quota, release their budget when no connection to the provider was obtained. They kept it held.
- A stream that the provider ends with an error event is settled as one request under a request quota. Only Bedrock's were. The others stayed unknown and held their budget.
- A provider event without its `response` on such a session no longer stops the API process.
- A caller that disconnects is recorded as `client_disconnected` for tools and agents too, not as a failure of the tool or agent. A call that it did not wait for no longer counts as a `502` in `http_server_request_duration_seconds` and the audit log.
- An agent whose delegated call broke off gets a `502` instead of a shortened result.
- When a child of a managed delegation fails, its error reaches the caller also if the use of the agent itself cannot be recorded. The caller got a `503` about the quota instead.
- A redirect from an A2A agent is an error, `502 UPSTREAM_A2A_ERROR`. One with a JSON body was passed on as the agent's answer.
- A2A calls without streaming were cut after 15 seconds in total. The device broker gave up after 90 seconds without response headers, although its guide promises ten minutes.
- The generated EnvoyLite configuration no longer ends calls on `/api/v1/llm`, `/api/v1/mcp` and `/api/v1/a2a` after 60 seconds.
- A panic is logged with the request ID and its stack, and nothing is appended to an answer that had begun.
- A WebSocket close reason is never cut in the middle of a character.
- Calls that find the credential of a tool server or the token of `aiplex auth token-proxy` expired at the same moment ask for a new one once. A call that looked just before the new one was stored asked again.
- Five failed calls in a row, also those of one caller, locked an agent, an agent connection or a skill for the whole tenant, and so did the refusal of five callers by a policy. The lock stayed when the agent worked again. [Only an operator, or the negative feedback of three people](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/a2a-skills-audit.md#how-trust-is-earned-and-lost), does that now, and only failures of the agent itself count against its trust.
- The usage ledger said that an agent had failed when AIPlex had no credential for it or could not build the call. Such a call has the class [`invocation_failed`](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/usage-ledger.md#error-classes) now. A shared agent whose model or child call was refused has the class of that refusal, or `forbidden`.
- A clear of a quarantine overwrote one that another operator set while it ran. The newer decision holds now, and the clear [ends with `409 QUARANTINE_CHANGED`](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/a2a-skills-audit.md#how-trust-is-earned-and-lost) and its reason.
- Saving a model surface, even without a change, took the files, batches, stored responses, caches and interactions away from the callers who had made them, and an open batch held its quota. They [stay with their owner](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/model-surfaces.md#stateful-isolation) now, and callers get back what up to 19 saves on 2.2.0 had taken.

**Memory**

- Numbers in a JSON value of a memory entry are stored as they were sent. One in ten timestamps in milliseconds was taken for a card number, and the whole value came back as one string with `[CREDIT_CARD]` in it. Masks [change only strings](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs-site/docs/guides/memplex.mdx#step-1-create-a-namespace-with-explicit-sharing--quotas) now.
- A token or key in a JSON value of a memory entry is refused also when it is written with JSON escapes or stands after a line break. It was stored.

**Limits, load shedding and the audit log**

- The shared per-caller rate limit (`AIPLEX_RATE_LIMIT_BACKEND=store`) works on PostgreSQL, also when several replicas start at the same moment, and holds for all replicas together. When the database cannot count, each replica applies the limit on its own; the log, `aiplex_http_rate_limit_fallbacks_total` and the alert `AIPlexSharedRateLimitUnavailable` say so.
- A request body that stops arriving no longer holds its slot without a limit. The request is answered `408 REQUEST_BODY_TIMEOUT` (retryable) after `AIPLEX_READ_HEADER_TIMEOUT`; slow uploads that keep 16 KiB per second are not affected.
- An unfinished request body or an open Console tab no longer uses up the drain budget of a replica that shuts down.
- The audit event of a mutation is kept when the client disconnects before the response, and when many changes are made at the same time. On PostgreSQL, 2.2.0 lost some of the events when eight or more changes ran in parallel.

**Delegated OAuth sessions**

- With a session location or key configured, every replica asked Secret Manager for the metadata of every delegated session after a restart, and calls were refused with 503 when the quota for metadata requests was used up. The check now runs once per stored version, and a throttled request is repeated.
- A user whose delegated session is stored outside the configured location or key can repair it by signing in again. In 2.2.0 every sign-in failed until an administrator deleted the old secret.
- Every refusal of a delegated session names why it ended, such as `invalid_rapt`, until the user signs in again. In 2.2.0 only the first one did.
- Replicas [take turns](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/identityplex.md#one-refresh-at-a-time) with a refresh token, and a sign-out during a refresh revokes the token that comes out of it. Two replicas could send the same refresh token, and a provider that replaces it on every use could end the grant for that.
- A replica keeps a new refresh token that Secret Manager does not take, and stores it later. 2.2.0 dropped it and sent the used one again, so the user could have to sign in again.
- After a failed refresh a replica asks the provider again when its `Retry-After` has passed, at most a minute later, or without one after 5 seconds. Every call of the user used to repeat the request.
- When a delegated session cannot be stored in the configured location or key, the log event `oauth_session_policy_mismatch` has the expected and the actual storage, and the `409` answer says to compare them.
- The status of a delegated session that has expired and has no refresh token says `connected: false` with the reason `session_required`, as calls do.
- When Secret Manager is throttled or unavailable, reading a secret ends after about 8 seconds with that reason instead of a time-out. This also holds for the secrets of tool connections and alert webhooks. At most 64 requests of a replica wait like this, so that an outage of Secret Manager leaves room for calls that need no secret.
- Without a configured location or key, storing a delegated session takes one write request less: AIPlex creates the secret only when it is missing.
- A failed Secret Manager read no longer discards a delegated access token that is still valid.
- An upstream `401` makes the next call refresh the delegated token. In 2.2.0 the next call used the same token again.
- `aiplex identity reconcile-sessions` counts secrets without a live version as `empty` instead of failing on them.

**Alerts and monitoring**

- A threshold alert is raised only after the call that crossed the threshold is committed.
- Alert webhooks: a delivery that fails with a network error, 408, 429 or 5xx is repeated for up to 15 minutes with the same `X-Aiplex-Delivery`. Every result is logged; before, an answer such as 401 left no trace.
- Alert webhooks: a more severe alert is never suppressed because a similar one was sent less than 30 seconds earlier.
- Alert webhooks: `quota.provider_limit_expiry` and `quota.binding_exposure_changed` reach each webhook once for all replicas and restarts, and are offered again until the receiver accepts them.
- `aiplex alerts events` and the API list `quota.binding_exposure_changed` and `quota.provider_limit_expiry`.
- Budget threshold alerts are sent once, also when a recovery worker books the usage, and no longer read the budget balances twice on every call.
- `budget.exhausted` alerts are sent for denied egress evaluations, and approval alerts with a long resource URI are no longer lost.
- The TypeScript SDK's `listAlertEventTypes()` reads the API's answer instead of throwing.
- The alert `AIPlexUnknownCostSpike` fires for successful model calls without a cost, no longer for tool calls without a tariff, refused calls and counted tokens. `AIPlexOTLPIngestFailures` no longer fires for telemetry that AIPlex accepts and does not record.

**Command line, bulk files and moving data**

- `aiplex budgets bulk-adjust`, `aiplex import`, `aiplex usage licensed-seats sync` and every other command that reads a file no longer refuse a file with more than 10,000 values.
- `aiplex db migrate` no longer creates and copies an empty database when `--from` is mistyped, no longer takes a `host=...` address for a file name, and no longer prints parts of a quoted password.
- `aiplex db migrate` into PostgreSQL no longer reads the whole usage ledger again for every row it copies.
- A PostgreSQL server that limits long statements or idle transactions no longer ends `aiplex db migrate`. The copy lifts `statement_timeout`, `idle_in_transaction_session_timeout` and `transaction_timeout` for its own transactions.
- `aiplex db migrate` also refuses to copy a database onto itself when the two addresses are written differently. 2.2.0 compared only how the addresses were written.
- `adjustments:bulk` recognizes a repeat with an equal amount (`"1.0"` and `"1.00"`) or scope, like the route for a single top-up.
- An `adjustments:bulk` row whose `entry_id` was granted before and removed fails with `entry_id already granted`. 2.2.0 said `resource revision conflict`.
- The API sets `created_at` of a budget override itself: the time when its terms last changed. A limit that was changed in the Console kept its old time, and `aiplex budgets adjustments set` stored none.
- An OAuth profile that the server refuses to use is listed and can be read, so an administrator can correct or delete it, and `aiplex export` holds it. 2.2.0 left it out of the list and answered `409` for it.
- A PostgreSQL URL with an unescaped `@` in the password is refused with a message that says so. The API used to look for the part behind the `@` as a host, and wrote it to the log.
- `aiplex export` works for the administrator of a tenant other than the home tenant. The bundle then names `role_bindings` as left out.
- `aiplex export` and `aiplex import` wait when the per-caller rate limit is reached, and an import reads what the tenant holds by listing each section once. 2.2.0 took the `429` for a failure and asked for every entry, so a large tenant could not be imported.
- `aiplex import` saves a resource after those that it refers to, such as a parent budget before the budgets below it. An access point and a client registration that refer to each other can be imported too: the access point admits nobody until both are saved. Bundles that 2.1.0 wrote can be read.
- A second `aiplex import` no longer reports a conflict for role bindings that the first one created.
- A budget with a field that the command does not know no longer stops `aiplex export`, `aiplex budgets list` or the MCP tool `list_budgets`. The list shows `unknown` for its values and names the field on stderr. `aiplex budgets get -o json` prints it as it is stored, and `aiplex budgets update -f` shows its limit, windows, parent and members before it replaces the budget.
- JSON files may hold characters written as a surrogate pair, as Python writes an emoji, and `\/`. The CLI refused both. `aiplex org` still does.
- `aiplex budgets update --self-service-topup` and `--refusal-message ""` remove the field from the saved budget.

**Simulation and storage**

- A delegation whose reported `error` contains NUL is refused with 400. On PostgreSQL one such report made `GET /api/v1/a2a/delegations?agent_id=` fail for every agent. Reports that are already stored no longer do that.
- `aiplex access-points simulate` reported `eligible` for a model without a quota binding, although every call to it is refused. The Overview reports such models, tool connections and agents too.
- Each call read the revision of every saved resource of the tenant to notice configuration changes. It now reads one short table, however much is configured.
- Writers of different resources no longer fail each other on PostgreSQL. Writers of the same resource wait, and the later one gets a revision conflict.
- Later pages of usage and audit listings no longer read all pages before them on PostgreSQL.
- Reads and writes of one stored resource on PostgreSQL no longer scan all resources of its kind while the database has no statistics for them.
- On PostgreSQL the roles and the grants of a caller are read in one statement. It was a transaction of five, six times per model call, and a change of both could be seen in part.
- When two replicas create the same resource at the same moment on PostgreSQL, the second gets `REVISION_CONFLICT` instead of an internal error.

**Deployment**

- `LOG_LEVEL=warning` writes warnings and errors, and an empty `LOG_LEVEL` means `info`. Both used to switch the log off.
- A replica that shuts down [stores and sends what it still holds](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/production-qualification.md#graceful-shutdown-and-drain) side by side, and exits at most 10 seconds after the drain. It used to go through usage records, audit events, alerts, modules and forwarded telemetry one after another. A database, webhook or collector that did not answer could hold it up until the pod was killed, and what came later was lost. A change whose request the end of the drain cuts off still gets its audit event.
- Helm: an upgrade changes a variable that both the chart and `api.env` set, such as `LOG_LEVEL`. The Deployment had it twice, and an upgrade could leave the old value in effect. Read the [upgrade notes](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/compatibility.md#helm-chart).
- Helm: a number of 1,000,000 or more in a values file reaches the API as an integer. `usage.otlp.maxBodyBytes: 16777216` was passed as `1.6777216e+07`, and the API did not start.

**Documentation**

- Documentation: the control-plane rate limit is 600 a minute, not 1,200; there is no `503 RATE_LIMIT_UNAVAILABLE`, a replica counts for itself while the shared store is down; the lane metric is `aiplex_http_lane_requests_in_flight`; the exposure states are `quarantined` and `using_full_provider_limits`; OTLP bodies may be 8 MiB, 32 MiB decompressed.
- The [OpenAPI document](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/schemas/control-plane/openapi.json) declares `amount_decimal` in the costs of the Overview. A client that checks answers against the document refused them.

### Security

- Whoever could call an agent and knew the ID of an A2A task could read, continue and cancel the task of another caller on the invoke routes of a connection, an access point or a shared agent. On `/ap/{id}/a2a/{agent}` a second spelling of the ID in the request, such as `ID`, got past the check if the agent ignores letter case. [A task belongs to the caller who started it](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/a2a-skills-audit.md#open-a2a-protocol-gateway-well-knownagentjson-and-a2aagent) on every route now, and others get `403 TASK_FORBIDDEN`.
- A model that a caller may not use could run in a batch on several models, or in the lines of an uploaded batch input file: the grants and access policies were not asked for it, and a file could also name a model that the surface does not serve. The caller now needs the rights to [every model of a batch](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/model-batches.md#models-of-a-batch).
- `batches.results(id)` of the official Anthropic SDKs for Python and TypeScript sent the caller's AIPlex token to the provider, because AIPlex passed on the provider's address in `results_url`. The usage of these results was missing in the ledger, and the batch held its quota. The field now has [the path of the results in AIPlex](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/model-batches.md#settlement). See [what to do about tokens that went out](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/compatibility.md#model-batches-and-stored-responses).
- Whoever created a memory namespace with the ID of a deleted one could read entries of the old owner. A delete could leave some behind: when the client went away, when the store failed, or when somebody wrote at the same moment. An entry now belongs to its namespace and not to the ID, and a delete that failed [can be repeated](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs-site/docs/guides/memplex.mdx#step-2-store-read-and-search-entries). What 2.2.0 left behind cannot be read either.

### Upgrade

Read [Upgrade from 2.2.0](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/compatibility.md#upgrade-from-220).

If 2.1.0 replicas still use the same database, do not set `self_service_topup` or `refusal_message`, which are new in 2.2.0: one budget with either of them makes 2.1.0 refuse all calls of the tenant. Remove both before a rollback to 2.1.0. See [Upgrade from 2.1.0](https://github.com/vamsiramakrishnan/aiplex/blob/v2.3.0/docs/compatibility.md#upgrade-from-210).

## [2.2.0] - 2026-12-21

### Added

- Direct SQLite <-> PostgreSQL store migration via `aiplex db migrate` (`--from` / `--from-env`, `--to` / `--to-env`, `--scope all|config`, `--dry-run`, `--overwrite`), excluding ephemeral PKCE pending states and expired nonces while preserving revisions, tombstones, `configuration_head.generation`, usage projections, and verifiable audit hash chains with post-copy row-count and content-digest verification.
- Fail-closed paginated `aiplex export` (`aiplex.export/v2` JSON/YAML, zero-secret guard) and topological idempotent `aiplex import` (`--dry-run`, `--on-conflict fail|skip|update`).
- Per-budget `self_service_topup: false` and custom `refusal_message` (`--self-service-topup`, `--refusal-message`) for emergency-block budgets.
- Separate route-class per-caller RPM limits (`AIPLEX_CALLER_RATE_LIMIT_RPM` for `/ap`, `AIPLEX_ADMIN_RATE_LIMIT_RPM` for `/api/v1`, health/metrics probes exempt) and optional shared SQL store backend (`AIPLEX_RATE_LIMIT_BACKEND=store`).
- Reserved admin/control-plane load-shedding priority lane (`AIPLEX_ADMIN_MAX_IN_FLIGHT`, `AIPLEX_ADMIN_MAX_QUEUED`; Helm `api.concurrency.adminMaxInFlight` / `adminMaxQueued`) and protocol-native `503 SERVER_OVERLOADED` bodies on `/ap`.
- Optional bounded auto-reconciliation for `client_disconnected` and aged unknown quota attempts (`AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER`, `AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER`), plus per-user `unknown_held` / `unknown_attempts` visibility in `GET /api/v1/me/budgets`, `aiplex me budgets`, and Console `/me`.
- Metrics and webhook alerts for binding quarantine/fallback transitions (`quota.binding_exposure_changed`, `aiplex.quota.binding_exposure_changes`), provider-limit expiry (`quota.provider_limit_expiry`, `aiplex.quota.provider_limit.expired`, `aiplex.quota.provider_limit.expiring_soon`), `503 QUOTA_UNAVAILABLE` categorization (`aiplex.quota.unavailable_errors`), and auto-reconciled attempts (`aiplex.quota.auto_reconciled`), surfaced in `aiplex doctor`.
- Bounded per-replica delegated OAuth session cache (`AIPLEX_OAUTH_SESSION_CACHE_TTL`, default `30s`) invalidated on refresh, revocation, re-consent, and upstream `401`, plus immutable Secret Manager version compliance caching to eliminate steady-state `GetSecretVersion` quota usage.

### Fixed

- `/ap` `DELEGATED_OAUTH_REQUIRED` responses now include `details.reason` (such as `invalid_rapt`, `invalid_grant`, `session_storage_policy_mismatch`) and `authorize_path`, including inside `google.rpc.ErrorInfo.metadata`.
- Google/BAIC/Vertex `429 QUOTA_BUDGET_EXHAUSTED` responses now include `remaining`, `reservation`, and `budget_id` in `google.rpc.ErrorInfo.metadata` when disclosed.
- Budget top-up idempotency compares amounts numerically (`"1.0"` equals `"1.00"`).
- Controlled SSE streams defer HTTP 200 header commit until first-frame validation (returning HTTP `502` on pre-header model-version drift instead of `200` with an empty body) and emit protocol-native SSE error events on mid-stream drift while preserving cumulative usage counters.
- Plain `aiplex access-points simulate` now checks binding quarantine state and `provider_limits` expiry instead of reporting `eligible`.
- `get -o json|yaml` outputs wrapped under `spec`, `policy`, or `price` now roundtrip directly into `policies apply`, `hooks policies set`, `usage prices set -f`, `resources apply`, `mcp connections add -f`, `clients register -f`, and `quota policy-validate`.
- Delegated OAuth refreshes that change only `access_token`, `expires_at`, and/or `id_token` (e.g., Google `openid` scope) stay in memory without creating a new Secret Manager version; incompatible replication/CMEK secrets log a warning naming the secret and mismatch reason and return `401 DELEGATED_OAUTH_REQUIRED` (`session_storage_policy_mismatch`).
- Reduced per-call SQL database round trips via per-request `module_resources` kind-fingerprint caching, single-transaction binding readiness checks, batched quota balance/attempt reads, and synchronous per-check access/tenant memoization; `503 QUOTA_UNAVAILABLE` now logs and categorizes the underlying store error.
- Console `/me` budget progress bars now reflect committed exposure (`spent + held`) rather than `spent` alone, and Console `/quotaplex` supports `older_than` filtering on unknown attempts.

## [2.1.0] - 2026-12-19

### Added

- Run a [read-only MCP task](https://github.com/vamsiramakrishnan/aiplex/blob/v2.1.0/docs/mcp-task.md) with `aiplex mcp task TEAM`. Set aside calls and optional gross USD for a verifier that makes a fresh read. Each tool call still needs permission and enough quota under the caller’s ordinary limits.
- Pin the reviewed expressions, limits and tool schemas for CI. Look up a run by key after a lost reply without repeating the calls. The receipt keeps the verdict separate from outstanding charges.

### Fixed

- A burst of 20 receipts for one device could return a premature `FLEET_EVIDENCE_BUSY` response. The gateway now retries revision conflicts up to 19 times within the same total backoff budget.

### Upgrade

[Upgrade all API replicas](https://github.com/vamsiramakrishnan/aiplex/blob/v2.1.0/docs/compatibility.md#upgrade-from-200) before enabling tasks. Existing MCP clients, code mode and SDKs keep their current behavior.

## [2.0.0] - 2026-12-18

### Added

- Run `aiplex mcp code TEAM` as a stdio server exposing `search` and `execute`. Compose read-only MCP tools across connections with bounded CEL. Each call keeps its own policy, quota and usage record.
- Run `aiplex mcp sdk TEAM --out team.py --watch` to keep one Python client current. Use `team.ts` with [Anvil connectors sdk](https://github.com/vamsiramakrishnan/anvil/pull/110) for typed TypeScript. Incomplete discovery leaves the last complete file intact. A stale catalog fails before the first tool dispatch.
- Verify a Branchyard turn with two Anvil servers, one program and a shared model and tool budget. Straitjacket retrieves each preview by JSON pointer.

### Upgrade

Upgrade all gateway replicas before opting into the new commands. Existing access-point URLs and MCP clients continue to work. See the [local walkthrough](https://github.com/vamsiramakrishnan/aiplex/blob/v2.0.0/docs/mcp-code.md) and [upgrade notes](https://github.com/vamsiramakrishnan/aiplex/blob/v2.0.0/docs/compatibility.md#upgrade-from-190).

## [1.9.0] - 2026-12-18

### Added

- Attach default correlation tags to untagged access-point requests with `aiplex auth token-proxy --default-tag key=value`. Existing client tags take precedence.
- Check a local Branchyard turn with a composed Anvil client and Straitjacket using `tools/qualification/anvil/check.sh --companions`. The check covers separate connector identities, a shared request budget, refusal before a second model dispatch and a connector outage.

## [1.8.0] - 2026-12-17

Version 1.7.0 was prepared but never tagged; its changes ship in this release.

### Added

- Shed load past a process-wide in-flight limit (512 in flight, 256 queued for at most 2 s by default, set under `api.concurrency`). Overloaded requests get 503 with `Retry-After` and `SERVER_OVERLOADED`; health, readiness and metrics are exempt. New in-flight, queue and shed metrics. Not load-tested.
- Deploy a [high-availability path](https://github.com/vamsiramakrishnan/aiplex/blob/v1.8.0/docs/high-availability.md) with `values-ha.yaml`: optional OPA, `aiplex-authz` and collector autoscaling with disruption budgets, gateway traffic policies, image digests and a `values.schema.json` that rejects typos.
- Bound the session reconciliation CronJob with deadlines, resources and a non-root, read-only pod security context.
- Check every pull request with `govulncheck`, `gosec`, `cargo-deny`, `actionlint`, `hadolint`, kubeconform, `oasdiff` and Schemathesis, and run fuzzing, mutation, load and fault-injection jobs nightly. A `Required checks passed` job aggregates CI.

- Render a managed business sign-in pilot with `aiplex mdm hub-enterprise`. Direct sign-in alone provides no AIPlex quota enforcement. Use approved egress for supported model calls. Native speech routing still needs device evidence.
- Map product requirements to behavioral contracts, customer journeys, mutation checks and independently tested components with `python3 -B tools/qualification/behavior.py --trace`. Test persistent upgrades from both 1.5.0 and 1.6.0.
- Audit historical delegated versions with `aiplex identity reconcile-sessions --project example-project`. Use a separate operator identity. Destruction requires an explicit apply flag and a cap. Scheduled reconciliation is off by default.

- Run `aiplex doctor --voice` before enrolling Antigravity Hub users. The offline report flags gateway configurations that disable native speech. It never claims microphone, entitlement or native routing verification.
- [Dictate a prompt or talk to Gemini Live](https://github.com/vamsiramakrishnan/aiplex/blob/v1.8.0/docs/voice.md) through a team access point with `aiplex voice talk --model "$VOICE_MODEL"`. Review your words before copying them into Antigravity. Add `--mode live` for spoken replies or `--print` to return one reviewed prompt to a script.
- Both modes use a separate, potentially billable Vertex Live session. Antigravity Hub's built-in microphone and Business AI Code entitlements are unchanged.

### Changed

- Build with Go 1.26.12 and update `x/net`, `otel`, grpc and pgx; `govulncheck` reports no reachable vulnerabilities.
- Verify gateway JWTs with `golang-jwt` and `go-jose`. Keys with private material, RSA keys over 4096 bits, low-order Ed25519 keys and mismatched certificates are now refused.
- Generate EnvoyLite ingress and egress bootstraps from typed Envoy protos, validated before writing. Pin Envoy to v1.40.2 by digest. Add an overload manager, header and HTTP/2 limits, 1 MiB connection buffers and configurable ext_proc keepalive.
- Share one retry, `Retry-After` and SSE implementation across the gateway, SDK and tools. Quota admission retries now use full jitter with the same mean.
- Send WebSocket pings every 15 s and close a peer silent for 45 s on voice and every gateway session relay. A silent client's session settles as a lower bound.
- Publish `amount_decimal` and `gross_amount_decimal` on cost objects in the OpenAPI document, matching what the API already returned.

- Keep short-lived access-token renewals in bounded broker memory when the authoritative grant is unchanged. Persist rotations before use. Replicas can refresh independently.
- Reuse quota policy projections, index scheduled routes and share frame parsing across streaming modes. Coordinate overlapping PostgreSQL budget admissions before acquiring connections. Keep database enforcement across replicas.

### Fixed

- Refuse an ext_proc request body that does not end the stream; it was previously passed without inspection when trailers were skipped.
- Treat a lone carriage return as a line end in MCP streams, so a request hidden inside an SSE comment is rejected.
- Keep the injected bearer token when a client sends `Connection: Authorization` to the token proxy, which no longer adds `X-Forwarded-*` headers.
- Verify gateway JWTs in the OPA scope policy with the `cert` constraint.
- Give each API replica its own `service.instance.id`, so replicas no longer write the same metric series.
- Return directory errors from the membership cache instead of a generic "unavailable", and share one directory read between concurrent misses.

- Pause refresh on unresolved predecessor cleanup, expire new temporary tool secrets and release terminal enrollment state. Existing secret retention needs a separate audit.
- Preserve exact integer revisions through CLI YAML output and apply. Reuse cancellable watch loops and standard map sorting.

- Point user-level Antigravity gateway plans at `~/.gemini/config/config.json`. Review any older plan before applying it. Existing user files are untouched.
- Count Gemini Live usage and track session ownership when JSON arrives in binary WebSocket messages. Upgrade the gateway before distributing the voice CLI. Existing ledger entries are unchanged.

### Upgrade

- Helm: `opa.image` and `otel.image` are now maps (`repository`, `tag`, `digest`), and `values.schema.json` rejects unknown keys in the sections the chart owns. Check your values with `helm template` before upgrading.
- Clients that receive 503 `SERVER_OVERLOADED` should honour `Retry-After`. Raise `api.concurrency` if your measured load needs it.
- Go importers: `pkg/policy` is removed.

## [1.6.0] - 2026-12-17

### Connect a client, recover a stream and reconcile a charge

- Keep one selected context through diagnosis and connection setup. Stop before writing a stale plan. Check backup integrity and stop a pending restore if a reviewed file changes.
- Treat a cancelled probe as neutral. A failed upstream read after streaming begins counts against provider health. Never replay committed bytes. Preserve provider retry delays even when replacing an oversized error.
- Require ordered completion evidence for streamed messages, Bedrock and media. Stop reading on a failed downstream flush. Keep uncertain usage open for reconciliation.
- Fence recovery workers before accepting a charge. Retain unresolved exposure if the evidence index disagrees with the attempt. Start each lease after waiting for storage.
- Protect replacement fleet rollouts during delayed cleanup. Respect intervening edits and pauses. Return the recorded sandbox receipt on an identical retry from a replica with a lagging clock.
- Make [behavior contracts](https://github.com/vamsiramakrishnan/aiplex/blob/v1.6.0/docs/behavior-contracts.md) part of qualification. Exercise both CLI and server upgrade orders, a persistent database, rollback, provider faults and lost replies.

### Business AI Code gateway and quota administration

- Keep delegated sessions through client configuration errors and transient refresh failures. Explain when Google session policy requires a new sign-in. Retire superseded Secret Manager versions and support regional replication and customer-managed keys for delegated sessions (`AIPLEX_OAUTH_SESSION_LOCATION`, `AIPLEX_OAUTH_SESSION_KMS_KEY`; grant `roles/cloudkms.cryptoKeyEncrypterDecrypter` on the KMS key to the secret project's Secret Manager service agent `service-<PROJECT_NUMBER>@gcp-sa-secretmanager.iam.gserviceaccount.com`, not the API service account — see `docs/gcp-permissions.md`).
- Give portal connectors named budget grants with `budget_adjuster`. A retry of an identical keyed top-up returns the existing grant. Inline adjustment edits preserve other entries and use revision checks.
- Report the balance, required hold and reset from the same admission decision. Use model selectors when labeling partner budgets on shared Business AI Code surfaces.
- Optionally reserve disjoint token groups at their highest verified rate. Warn before limit evidence expires and isolate expiry to its binding. Allow continued service under independently attested full limits after an overrun. Keep hard quarantine for model drift and any overrun outside those limits.

### Upgrade

Upgrade all replicas, schedulers and policy writers before enabling new policy fields or the adjuster role. Follow the [shared deployment procedure](https://github.com/vamsiramakrishnan/aiplex/blob/v1.6.0/docs/quotaplex-integration.md) with the unchanged manifest first. Existing grants do not acquire retroactive claims. Inventory older session versions separately. New writes retire the direct predecessor only. Drain affected reservations and remove new policy fields before rollback. A local tariff and reservation do not establish a ceiling on the upstream bill.

## [1.5.0] - 2026-12-16

### Verify the application before reserving spend

- Pilot an opt-in [Linux endpoint broker](https://github.com/vamsiramakrishnan/aiplex/blob/v1.5.0/docs/endpoint-broker.md) with a cooperating client. Sign device assignments with Cloud KMS, forward each request with a device key and reject stale Fleet enrollments. Stock Antigravity remains outside this integration.
- Require client certificates on a standalone [EnvoyLite listener](https://github.com/vamsiramakrishnan/aiplex/blob/v1.5.0/docs/egress-identity.md#connect-a-managed-broker-directly) without editing generated YAML.
- Mount public verifier settings through Helm on GKE. Choose a single-use claim per assertion in Firestore, PostgreSQL or SQLite. Existing deployments keep their replay format. [Pause and drain](https://github.com/vamsiramakrishnan/aiplex/blob/v1.5.0/docs/process-replay.md) before switching formats or rolling back.
- Require the entire managed request body to match its proof. Keep existing user authentication, budgets and settlement independent.

### Keep native Business AI Code reservations until usage is known

- Keep the hold when a response supplies only an HTTP status or leaves the charge uncertain. Keep the reservation when tool prompts or cache writes add charges outside the configured tariff.
- [Rehearse a weekly USD 0.20 budget offline](https://github.com/vamsiramakrishnan/aiplex/blob/v1.5.0/docs/business-ai-code-qualification.md) and reconcile recorded attempts. Verify account prices and enforceable request bounds before relying on a provider charge ceiling.

### Upgrade

The broker is a separate Linux download for amd64 and arm64. Process verification stays opt-in. Upgrade all API replicas and the chart before activation. Test a protected pilot route with a cooperating client before enforcing the policy. A deployment running v1.4.0 cannot validate device assignments. Keep that route closed on downgrade.

## [1.4.0] - 2026-12-15

### Set a weekly Antigravity allowance without changing Google sign-in

- Reserve the maximum cost of each native Business AI Code generation against both a developer and a shared USD budget. Settle at the admitted model rates and retain the hold when usage is uncertain. [Configure per-user limits](https://github.com/vamsiramakrishnan/aiplex/blob/v1.4.0/docs/business-ai-code-spend.md).
- Count Google reasoning tokens separately from candidate output, including streamed responses where reasoning exceeds the visible answer.
- Require confirmed token admission with `aiplex-egress-extproc --require-baic-token-budget`. Connect Envoy to an [approved identity service](https://github.com/vamsiramakrishnan/aiplex/blob/v1.4.0/docs/egress-identity.md) without patching its generated configuration.
- [Block or release a developer from an existing spend portal](https://github.com/vamsiramakrishnan/aiplex/tree/v1.4.0/examples/baic-portal). With a Business AI Code policy, replicas read matching adjustments directly from the shared store.
- Check gateway aliases and generation bindings before dispatch with `aiplex access-points simulate --expect-baic-version`. Diagnose changed meters, stale policy revisions and pending version mismatches.
- Reject new partitioned budget writes that specify only filters and would match no members. Existing records remain readable.

### Upgrade

Upgrade API replicas, schedulers, policy writers and processors before enabling the new controls. Verify rates and enforceable upper bounds for each model. Local prices do not establish a provider bill. A provider overrun can exceed a reservation. Pause generation and reconcile outstanding holds before downgrading.

## [1.3.1] - 2026-12-15

- Use the same budget counter selection for replay, preview and admission. Reject missing dimensions instead of silently drawing from a shared counter.
- Keep grant and catalog digests consistent across reordered specifications. Exercise repeated recovery of outstanding Business AI Code dispatches.

## [1.3.0] - 2026-12-14

### Take control of Business AI Code spend

- Stop generation when only included usage is approved, or require a named gross cost budget before any potentially paid request. The same tenant policy covers managed model calls and native egress.
- Give an approved fallback its own spending cap. A missing budget or unpriced request blocks dispatch. [Configure Business AI Code spending](https://github.com/vamsiramakrishnan/aiplex/blob/v1.3.0/docs/business-ai-code-spend.md).
- Partition saved budgets by developer and canonical model or project. Replay candidate request and gross USD budgets against a local usage export with `aiplex budgets replay`.
- Return the originating developer’s budget explanation on a refused delegated task.
- Require a signed, short-lived request assertion from a managed endpoint broker to restrict Business AI Code to approved Antigravity builds.
- Check application identity separately from client configuration and request routing. The CLI reports exactly what the ledger can prove.
- Apply new controls after upgrading every gateway, policy writer and scheduler. Existing deployments keep their policy until an operator opts in.

## [1.2.1] - 2026-12-13

### SandboxPlex upgrades

- Follow the [upgrade and rollback guide](https://github.com/vamsiramakrishnan/aiplex/blob/v1.2.1/docs/sandboxplex.md#upgrade-and-roll-back-sandboxplex) before enabling storage budgets. An AIPlex 1.1 policy writer can erase a storage limit even with the current revision. Drain every reservation before switching modes and use fresh yards for a Branchyard 0.8 rollback.
- This patch leaves runtime accounting unchanged. The [published-package tests](https://github.com/vamsiramakrishnan/branchyard/blob/a9fc0868b49e0f279dcdfeaee9fb1def4187fb44/tools/sandboxplex_compat/results.md) covered AIPlex 1.1.0 and 1.2.0 with Branchyard 0.8.0 and 0.9.0. The staged path passed. Five mixed-version cases remained unsafe.

### Verification

- Run [source checks](https://github.com/vamsiramakrishnan/aiplex/blob/v1.2.1/docs/production-qualification.md#review-a-change) to catch ignored sandbox writes and missing lease IDs or generations. The extended checks exercise the scheduler contract. Incomplete analysis exits with code 2.
- The Helm upgrade and rollback test waits for the namespace’s default service account before creating the PostgreSQL fixture. This avoids a race on new clusters.

## [1.2.0] - 2026-12-13

### Shared storage and delegated sandboxes

- Set `max_storage_mib` in a [SandboxPlex policy](https://github.com/vamsiramakrishnan/aiplex/blob/v1.2.0/docs/sandboxplex.md) to share one scratch storage budget across Docker and Kubernetes runners. Failed cleanup holds capacity until the scheduler confirms removal.
- Pin a child to the active parent's generation. AIPlex checks the scheduler identity, provider, image, network policy, deadline and total resources of all direct children. Each child needs its own slot and cleanup receipt.
- Use [Branchyard 0.9](https://github.com/vamsiramakrishnan/aiplex/blob/v1.2.0/docs/branchyard.md) for managed Kubernetes Agent Sandboxes or delegated turns. The scheduler controls the runtime. Reserved MiB alone provide no evidence of usage or cost.

### Upgrade

Existing Docker runners can keep their current settings. Upgrade every API replica, policy writer and scheduler before enabling the new fields. Drain outstanding reservations before switching storage modes. To roll back, settle all storage reservations and generation-pinned children and remove the storage limit before restoring the older API.

## [1.1.0] - 2026-12-13

### Compute admission for shared runners

- Use [SandboxPlex](https://github.com/vamsiramakrishnan/aiplex/blob/v1.1.0/docs/sandboxplex.md) to limit simultaneous sandboxes, CPU, memory and lifetime per tenant. Preview a request with `aiplex sandboxes admit` before reserving capacity.
- Inspect outstanding leases, bind them to a runtime and reconcile interrupted cleanup. Expired and uncertain reservations retain capacity until the scheduler or administrator confirms what happened.
- Follow the [Branchyard guide](https://github.com/vamsiramakrishnan/aiplex/blob/v1.1.0/docs/branchyard.md) to connect models independently from compute policy.

### Upgrade

Existing model routes need no changes. Deploy the API before enabling managed runners. Configure an explicit tenant policy and keep operator credentials on the scheduler. The API does not start containers or calculate a cloud compute bill.

## [1.0.1] - 2026-12-13

### Reliability and verification

- Prevent premature batch completion when settlement is pending. Surface failures to record unknown dispatches, cancel reservations or persist grant expiry. Return a sanitized 503 if task ownership storage is unavailable.
- Limit a redaction run to 65,536 candidate matches and 4 MiB of text before and after masking. Over-limit requests receive `inspect_limit`.
- Wait for budget metadata before opening a deep-linked top-up form. Format large usage counts in linear time.
- Add [local enterprise acceptance](docs/production-qualification.md#enterprise-acceptance), archive checks, type-aware lint, mutation tests and reproducible SQLite failure schedules.

## [1.0.0] - 2026-12-12

### Compatibility

- The control-plane contract covers 183 operations. CI compares wire formats and authorisation metadata with the v0.9.0 baseline. It also runs the previous CLI against the current API and the current CLI against the previous API.
- New disposable cluster tests exercise a two-replica PostgreSQL upgrade and rollback, TLS routing through an existing Gateway and refusal by Istio when the workload identity or path changes. A separate test verifies administrator handover and revocation across API restarts.

### Changed

- The Console distinguishes saving an Anvil connection from listing its tools and verifying an access point as the caller. **Check as me** checks discovery without executing a tool. Changing the selection or revision clears the result.
- An isolated read-only connection can renew a previously verified positive annotation after it expires. First use and connection edits still require discovery. Failed renewal blocks dispatch. Tool calls are never replayed.

### Upgrade notes

- Keep the same chart profile and namespace. Back up the database, install the API first and verify identity, access points and metering before rolling out clients. The portable chart targets existing infrastructure. Full-chart deployments should stay on the full chart.
- Read the [upgrade and rollback guide](https://github.com/vamsiramakrishnan/aiplex/blob/v1.0.0/docs/compatibility.md) for supported interfaces and limits.

## [0.9.0] - 2026-12-12

### Added

- Run `aiplex mcp anvil` to inspect a generated SDK manifest offline, select read tools and create a connection. Use `--check` to verify discovery as the SDK caller. Python and TypeScript clients use the same access point as other MCP callers.
- The Console and CLI can open an isolated MCP 2025-06-18 session per list or call. Each operation has a bounded handshake, fresh authorisation and best-effort cleanup. AIPlex never retries these tool calls.
- The portable Helm package starts the API with external identity and PostgreSQL in a single namespace. Attach an existing Gateway API listener, restrict its Istio service account to access points and optionally scale on API container CPU. A disruption budget and rolling update strategy protect availability.
- The Anvil chart option projects a rotating, audience-specific Kubernetes token for one tenant and HTTPS MCP endpoint. It connects to an existing Anvil deployment.

### Upgrade notes

- Use the portable package for a new installation. Keep existing full-chart installations on the full chart. Switching profiles can remove resources. Chart-created namespaces are now retained on uninstall. The aggregate access point reserves the connection name `aiplex_memory` for built-in memory tools.
- The Anvil importer requires a fresh read-only annotation. Run `--check` before first use, after edits and at least once within each 24-hour interval. Use one Anvil replica or verify session affinity.

## [0.8.0] - 2026-12-12

### Added

- Run `aiplex connect` to discover clients and accessible endpoints. Preview changes with `--dry-run`, apply with `--write` and verify with `--check`. Add `--request-id` to check the signed-in caller's managed request. The Console can open Usage for that exact ID.
- Administrators can compare a saved route with a draft access policy in the Console, CLI, Go, TypeScript and Python. `aiplex access-points simulate` shows backend decisions, comparison prices and matching budgets without provider calls or quota reservations. Use `--expect` and `--expect-rule` in CI.
- `aiplex fleet rollouts drift` groups unresolved devices by next action. Filter by ring or OS and use `--check` for deployment gates. Pin reviewed bundle digests in MDM to guard against unintended changes. Incomplete device reports withhold deployment advice.

### Fixed

- Concurrent SQLite writers reserve the writer slot before reading the transaction snapshot. Cancelled requests can leave the database queue promptly.
- Client setup rejects mismatched server responses and stops if it cannot show a preview. The TypeScript SDK decodes the fleet report's stage and decision fields correctly.

### Testing

- `make resilience` exercises database contention, lost acknowledgements, upstream outages, restart recovery and persisted limits. Browser tests now apply, verify and restore five client configurations in temporary homes, compare policy decisions and triage a staged rollout.

## [0.7.0] - 2026-12-12

### Added

- Pipe a token into `aiplex login --token-stdin` to keep it out of process arguments and shell history.
- Run `aiplex config check` for an offline explanation of context, URL and credential selection. Run `aiplex doctor --client` to verify API health and identity without a cloud or Kubernetes toolchain.
- Choose a client from Overview or Home, preview its settings, and check the latest managed request in Usage. Search access points by name or resource. Copy preview, apply and restore commands for Claude Code, Codex, Gemini CLI, Antigravity and Branchyard.

### Changed

- The Console loads screens on demand, supports task searches from the keyboard and gives each page a descriptive browser title. A failed screen download offers a reload without losing navigation.
- CLI contexts require HTTPS or loopback HTTP. Overriding the server URL no longer sends a saved credential to a different server. Review scripts that use HTTP on private networks or repoint a signed-in context.

### Fixed

- Cross-tab sign-in changes clear private view state and ignore stale verification results. A temporary identity service outage no longer erases a shared token.
- Conflicts preserve unsaved access point edits. Failed and incomplete usage reads stay visible. Batch, quota and run screens check the relevant permissions before requesting data.

### Testing

- Console and CLI pull requests now exercise real setup commands and key browser journeys. Scheduled checks cover desktop and phone layouts, both themes, role boundaries, accessibility and read-only navigation.

## [0.6.2] - 2026-12-12

### Fixed

- Routing preserves explicit empty retry and fallback lists. A breaker opening during a retry cannot authorize a disallowed fallback, and a stateful request cannot select an owner excluded by the price policy.
- QuotaPlex checks queued settlement evidence on replay, isolates discount snapshots, rejects overflowing charges and reports the longest wait across applicable rate limits.
- Batch settlement requires distinct results across output and error files, with explicit failure evidence. Provider accounting checks conflicting cache counters, duration precision and arithmetic overflow.
  For an unsettled OpenAI batch with both an output file and an error file recorded before this upgrade, retrieve both files again so AIPlex can verify that no item occurs twice.

### Testing and releases

- Added nightly fuzz checks for settlement replay, pricing arithmetic, batch metering, transcription duration and routing policy round trips.
- Added a manual GitHub Actions path to create a version tag on a tested main commit and run the existing draft release process.

## [0.6.1] - 2026-12-11

### Added

- **Override-group 20K bulk adjustments & UTF-8 prefix pagination (`pkg/resources`, `internal/api/budget_adjustments_bulk.go`):** Prefix-indexed `ListPage` pagination (`?limit=&cursor=`) across Memory, SQLite, Postgres (`COLLATE "C"`), and Firestore (with UTF-8 rune-safe `PrefixUpperBound` and tombstone continuation), chunked `ApplyChunkedBatch` (`MaxBatchChunkOps = 250`, `MaxBatchChunkBytes = 4 MiB`), prefix-paginated/chunked execution on `POST /api/v1/budgets/{id}/adjustments:bulk`, and `POST /api/v1/budgets/override-groups/{group}/adjustments:bulk` (32 MiB POST carve-out, up to 25,000 items, deterministic `bulk-<sha256[:24]>` top-ups, `< 2 KiB` receipt).
- **Imported licensed-user roster & zero-usage reconciliation (`pkg/roster`, `internal/api/licensed_roster.go`):** Admin endpoints `GET /api/v1/usage/licensed-roster`, `POST /api/v1/usage/licensed-roster:sync`, and `DELETE /api/v1/usage/licensed-roster/{roster_id}`, plus `?include_zero_usage_seats=true[&roster_id=...]` reconciliation on `GET /api/v1/usage/summary` and `GET /api/v1/budgets/{id}/status` with strict `unknown != zero` (`null` on omitted/truncated metrics).
- **Runtime tenant contract discounts (`pkg/quotaplex`, `pkg/usageledger`, `PriceCatalogHandler.Import`):** Effective-dated non-overlapping UTC `ContractDiscount` rules (`1..10000` bps, up to 64 windows) applied via exact `*big.Rat` math across QuotaPlex pre-dispatch holds/settlements, `lowest_cost` routing, and `usageledger` estimates/backfill/summaries (`gross_amount`, `gross_amount_decimal`, `gross_exact`, `discount_basis_points`, `discount_id`).
- **Dynamic Antigravity MDM discovery & pinned-model ACL checks (`pkg/mdm`, `internal/api`):** Added `ModelDiscovery` (`--model-discovery static|dynamic`) to omit static `models.list` on Antigravity clients when dynamic discovery via `/v1beta/models` is enabled, and enforced `PinnedClientModels` (`PINNED_MODEL_DENIED`) checks in API and CLI.
- **BAIC billing attribution & rate-limited failover (`pkg/modelapi`, `pkg/routing`):** Explicit `AllowOverage`, `BillingMode`, `billing_tier` preservation (`unknown` when overage is enabled rather than assuming `included_pool`), `BAIC_OVERAGE_BILLING_TIER_UNKNOWN` diagnostics across BAIC surfaces, `routing.fallback.on_rate_limited`, and Envoy `ext_proc` single-hop scope invariant tests (`pkg/egresscallout/extproc`).

### Changed

- **Anthropic prompt caching across protocol bridges (`pkg/modelapi/bridge`):** Outbound `genai-to-anthropic` and `openai-chat-to-anthropic` bridges serialize `system` as structured block arrays splitting stable prefix blocks from volatile tail markers, skip `thinking`/`redacted_thinking`/empty blocks, and place `ephemeral` breakpoints on the penultimate cacheable block (preserving caller markers via `QuotaHost.allowsAnthropicCacheControl`). Inbound `anthropic_request.go` validates and intentionally strips `cache_control` when bridging to OpenAI Chat or GenAI.
- **OpenAPI contract, CLI docs & 3-SDK parity (`schemas/control-plane/openapi.json`, `sdk/aiplex`, `sdk/python`, `sdk/typescript`):** Updated OpenAPI spec, generated CLI reference docs (`docs-site/docs/reference/cli/mdm.md`), runtime key guards, Go/Python/TypeScript SDK models, and paginated adjustment / override-group bulk / roster client methods.

## [0.6.0] - 2026-12-11

### Added

- **Budget metering basis & bulk adjustments (`pkg/budgets`, `pkg/quotaplex`, `internal/api`)**: Added `metering_basis` (`"net"` default when active contract discounts apply vs `"gross"` pre-discount list price, failing closed on unknown prices unless `on_unknown_cost: "allow_and_flag"`) for `cost` budgets, and idempotent bulk adjustments (`POST /api/v1/budgets/{id}/adjustments:bulk`) supporting `dry_run`, up to 20,000 items (`16 MiB` request limit), SHA-256 request-conflict checks, targeted `AdjustmentCache` invalidation, and persisted run summaries capped at 2,000 rows (`512 KiB`) with `results_truncated` metadata on large replays.
- **Self-service developer `/me` endpoints, HTTP 429 top-up deep-links & approver queue (`internal/api`, `pkg/budgets`, `pkg/tenants`, `pkg/egresscallout/extproc`)**: Added `/api/v1/me/budgets`, `/api/v1/me/usage`, and `/api/v1/me/top-up-requests` (`GET`/`POST`), plus `/api/v1/top-up-requests`, `/api/v1/top-up-requests/{id}`, and two-phase CAS Ed25519-receipted `/api/v1/top-up-requests/{id}/decide` blocking self-approval and delegated/agent deciders. Added tenant `self_service_topup_url` and `AIPLEX_SELF_SERVICE_TOPUP_URL` deep-links emitted on direct `QUOTA_BUDGET_EXHAUSTED` HTTP 429 responses (`X-Aiplex-Budget-ID`, `X-Aiplex-Top-Up-URL`, `Link: <url>; rel="quota-topup"`, protocol payloads, and Envoy `ext_proc`).
- **FinOps attribution, contract discounts, productivity telemetry & exports (`pkg/usageledger`, `pkg/pricecatalog`, `pkg/otlpingest`, `internal/apiserver`)**: Added `billing_tier` (`included_pool|1p_payg|3p_payg|unknown`), `workflow_loop` (`inner_loop|outer_loop|unknown`), and verified-identity `actor_origin` (`human|agent|unknown`) columns and SQLite/PostgreSQL migrations (`00004_finops_dimensions.sql`); effective-dated `contract-discount` rules (`/api/v1/usage/discounts`) with dual `gross_cost_usd`/`net_cost_usd` tracking; read-only HMAC-pseudonymized `finops_viewer` role; `POST /api/v1/usage/productivity` and allowlisted OTLP productivity metrics (`aiplex.tool.accepted`, `aiplex.tool.modified`, `aiplex.tool.rejected`, `aiplex.pr.correlated`); `GET /api/v1/usage/export` (CSV/JSONL with formula-injection neutralization and `licensed-seat` zero-usage seats under `/api/v1/usage/licensed-seats`); and a non-blocking metadata-only BigQuery REST v2 `insertAll` tee sink (`AIPLEX_BIGQUERY_*`).
- **Dynamic model discovery, capabilities, prompt-cache injection & MDM tier pinning (`internal/api`, `pkg/modelapi`, `pkg/mdm`)**: Added live `AccessPolicy` filtering and capability metadata (`input_token_limit`/`inputTokenLimit`, `output_token_limit`/`outputTokenLimit`, `thinking_supported`/`thinking`, `default_tier`/`defaultTier`) across `/ap/{id}/v1/models` and `/ap/{id}/v1beta/models` (preserving `nil` unknown vs `0`), opt-in `prompt_cache_injection: auto|off` (up to 4 Anthropic `cache_control: {"type":"ephemeral"}` breakpoints preserving caller markers) on `anthropic-messages` and `vertex-anthropic` surfaces, and MDM `model_tiers.flash_lite` projection to `models.tiers.flashLite`.
- **CLI & MCP surfaces (`cmd/aiplex-cli`, `internal/mcpserve`)**: Added `aiplex me` (`budgets`, `usage`, `top-up-request`, `top-up-requests`), `aiplex top-ups` (`list`, `approve`, `reject`), `aiplex budgets bulk-adjust`, `aiplex usage export`, `aiplex usage discounts`, and `aiplex usage licensed-seats`, plus new capability, FinOps, `--metering-basis`, `--prompt-cache-injection`, and `--flash-lite-model` flags. Expanded `aiplex mcp serve` from 31 to 34 read-only tools with `my_budgets`, `my_usage`, and `list_top_up_requests`.

### Changed

- Updated `docs/budgets.md`, `docs/usage-ledger.md`, `docs/google-agent-governance.md`, `docs/model-surfaces.md`, `docs/project-status.md`, and `AGENTS.md` to document the v0.6.0 enterprise governance, FinOps, self-service quota, and dynamic discovery interfaces alongside hermetic vs live verification boundaries, and added the `tools/qualify_enterprise_agy.sh` + `tests/e2e/enterprise_qualification_test.go` qualification suite (`--hermetic` default plus opt-in `--live` probes).

### Fixed

- **16 MiB bulk router cap & `putResource` 413 mapping (`internal/apiserver`, `internal/api`)**: Allowed `POST /api/v1/budgets/{id}/adjustments:bulk` and bulk `PUT /api/v1/usage/licensed-seats` up to `16 MiB` in `mountServerMiddleware` while keeping the `1 MiB` control limit elsewhere (including single-seat `/usage/licensed-seats/{id}`), and mapped `*http.MaxBytesError` in `putResource` to `413 REQUEST_TOO_LARGE`.
- **Native 401 `WWW-Authenticate` preservation (`internal/api`)**: Preserved pre-set `WWW-Authenticate` challenge headers (such as RFC 6750 `delegated_oauth_required`) in `writeNativeError` instead of overwriting them with plain `"Bearer"`.
- **Top-up atomicity, rollback & rolling window handling (`internal/api`)**: Validated approved top-up amount precision before claiming decisions, moved receipt/audit persistence and failure rollback around decision/adjustment finalization, propagated `409 QUOTA_BUDGET_AMBIGUOUS` in `/api/v1/me/budgets`, and resolved rolling-duration windows for expiring `/me` top-ups.
- **Bulk adjustment canonical hashing & cache invalidation (`internal/api`)**: Normalized UTC `expires_at`, cleared `expires_in_seconds` when `expires_at` is set, and trimmed item strings in `canonicalBulkRequestHash`; removed `AdjustmentCache` `localBumps` suppression so external writes remain visible.
- **Egress metadata continuity, FinOps unknown-record honesty & CLI/SDK filter fixes (`pkg/egresscallout`, `pkg/usageledger`, `pkg/quotaplex`, `internal/api`, `sdk/aiplex`, `cmd/aiplex-cli`, `console`)**: Preserved verified `ActorID`/`ClientID`/`Tags`/`APLabels` and contract-discount pricing across egress `Evaluate -> Settle`, counted BigQuery `insertAll` JSON decode failures, fixed `UsageExportOptions.Group` / `aiplex usage export --group` string filtering, exposed budget completeness and unknown contracted USD record counts across CLI and Console (`/me`, `/overview`), and added pre-benchmark `runtime.GC()` with `AIPLEX_STRICT_SCALE_SLA=1` strict `<5ms` p99 gating.

### Verified (Hermetic vs Live Boundaries)

- **Hermetic-verified**: Go unit and `-race` tests across SQLite, tmpfs PostgreSQL, and in-memory stores plus loopback HTTP/gRPC mocks and `tools/qualify_enterprise_agy.sh` (`TestQuotaPlexScale4kConcurrentPrincipalsSub5msP99` + `TestEnterpriseQualification*` in `tests/e2e/enterprise_qualification_test.go`) covering budget `metering_basis`, 4,000-principal `<5ms` p99 QuotaPlex admission/settlement benchmarks, 20,000-row idempotent bulk adjustments, delegated OAuth session isolation/refresh, BAIC pool-to-Vertex spillover with contract discounts, two-phase CAS Ed25519-receipted top-ups, FinOps attribution/discounts/masking/CSV export/BigQuery tee sink, dynamic `AccessPolicy` model filtering, Anthropic prompt-cache breakpoint injection, and Envoy `ext_proc` 6-wire streaming + 429 deep-links.
- **Not live-cloud-qualified**: `tools/qualify_enterprise_agy.sh --live` and direct live Google Cloud Vertex AI, Business AI Code, BigQuery streaming `insertAll`, live Cloud Identity directory APIs, and production Envoy forward proxy clusters have not been executed against live cloud accounts in this environment.

## [0.5.0] - 2026-12-11

### Added
- **Custom tumbling budget anchors & non-uniform group refresh windows (#57, #60):** Optional RFC 3339 UTC `window.anchor` on `kind: "tumbling"` budgets (defaults to `2024-01-01T00:00:00Z`; rejected on `calendar`/`rolling` with `400 INVALID_SPEC`), `--anchor` / `--clear-anchor` CLI flags, TypeScript/Python SDK and Console Budgets UI support, and `POST /api/v1/budgets/preview` diagnostics reporting winning vs. superseded `override_group` budgets, resolved `window_start`/`window_end`, and equal-precedence tie conflicts alongside expiring `top_up` adjustments without counter resets.
- **1P & 3P surface / model-prefix scoping (#57, #60):** Bounded `members.surfaces` and case-sensitive printable-ASCII `members.model_prefixes` selectors on QuotaPlex budgets (`--surface`, `--model-prefix`), CLI/SDK/Console parity, and enterprise E2E matrix verification of fail-closed `on_unknown_cost: "deny"` pricing and CEL model RBAC on shared Vertex surfaces.
- **Safe multi-backend 1P/3P quota fallback & Business AI Code guardrails (#58):** Canonical post-request-hook client body retention across fallback attempts so `routing.fallback.on_quota_denied: next_backend` re-translates cleanly across differing upstream wires (such as BAIC -> Vertex PayGo) without `ROUTE_BODY_MISMATCH`, strict no-failover-after-first-byte protection, protocol-native non-retryable HTTP `429` (`Retry-After`, `X-Should-Retry: false`, `QUOTA_BUDGET_EXHAUSTED`), UA passthrough & `entitlement.userTier` pinning defaults, and `BAIC_SHARED_SA_WITH_PER_PRINCIPAL_BUDGET` diagnostics across `aiplex doctor`, overview diagnostics, budget preview, and quota-plan APIs.
- **Envoy `ext_proc` egress callout bridge & forward-proxy preset (#59):** New `pkg/egresscallout/extproc` engine and `cmd/aiplex-egress-extproc` release binary/container (`ghcr.io/vamsiramakrishnan/aiplex-egress-extproc`) enforcing QuotaPlex custom windows and 1P/3P `AccessPolicy` rules across all 6 egress wires (`businessaicode`, `cloudcode-pa`, `genai`, `anthropic`, `openai`, `antigravity-web`) with `O(1)` streaming SSE usage accumulation, `usage_unknown=true` disconnect/truncation safety, and `aiplex envoylite render` `EgressProxy` presets exempting auth/token hosts (`sts.googleapis.com`, `oauth2.googleapis.com`).
- **Durable Firestore audit store, H10 deployment readiness, & H16 tenant-scoped agents (#54):** Durable Firestore audit store backend, deployment readiness probes, and tenant-scoped agent isolation.
- **Enterprise documentation & playbooks (#60):** Updated `docs/budgets.md`, `docs/enforced-egress.md`, `docs/google-agent-governance.md`, `docs/reliability-and-routing.md`, and progressive-disclosure `docs-site` playbooks (`quotaplex`, `llmplex`, `policies-and-safety`, `networking`) with Gateway vs. Envoy `ext_proc` trade-offs and verified examples.

### Changed & Hardened
- **P0 boundary, egress, & cross-surface cohesion (#53):** Hardened step-up approvals, egress boundaries, and cross-surface invariants.
- **Zero `time.Sleep` tests & AST/structural hygiene (#55, #56):** Eliminated all fixed `time.Sleep` waits in tests (`test_sleeps: 0/0`), decomposed `server.go` and `connected.go` into cohesive modules under complexity/length ratchets, and added hermetic E2E matrix coverage across Workstreams 1–4.

## [0.4.0] - 2026-12-10

### Added

- **Verifiable Trust Ledger & Audit Checkpoints (`pkg/receipts`, `/api/v1/audit/checkpoint`, `aiplex audit`)**: hash-chained execution receipts with Ed25519-signed checkpoints and offline/online chain verification.
- **JIT Step-Up Consent & RFC 9470 Challenges (`pkg/elevation`, `/api/v1/approvals`, `aiplex approvals`)**: time- and use-bounded approval requests and grants bound to canonical resource capability URIs, canonicalized arguments/model request payloads, access point IDs, policy/rule IDs, conjunctive stacked approver requirements, and a canonical policy-context digest, plus reviewer queue visibility for configured non-operator approver groups.
- **MemPlex v2 & Cross-Endpoint Policy Enforcement (`pkg/memplex`, `pkg/sharing`, `/api/v1/memory`, `/ap/{id}/memory`, MCP)**: tenant- and group-shared namespaced memory with quota/TTL eviction, pre-write hook screening, hybrid search, and unified tenant policy enforcement across both direct control-plane and access-point routes.
- **Signed Workspace Attestations & Alert Webhooks (`pkg/attestation`, `pkg/alerts`, `/api/v1/attestations`, `/api/v1/alerts`)**: verifiable workspace snapshot attestations and configurable tenant alerting on policy denials and step-up approval events.
- **Cross-Plex Cohesion & Hardening (`#50`)**: shared outbound circuit breakers, strict multi-tenant locking, expanded OpenTelemetry telemetry, and Go/TypeScript/Python SDK + CLI + MCP + Console parity.

### Changed

- **User-Journey Documentation & Site Overhaul (`#51`)**: reorganized user onboarding guides, Docusaurus documentation architecture, and README around task-first progressive workflows.

### Fixed

- Preserved monotonic narrowing (`min` TTL, `min` max uses, OR justification, and conjunctive approver requirements) across all matching `require_approval` rules and stacked policy scopes (`pkg/accesspolicy`).
- Bound model approval digests to the canonicalized request payload (`ModelFacts`/request body) and invalidated reused grants across access points or policy updates.
- Enforced tenant memory access policies on direct `/api/v1/memory/namespaces/{id}/entries` and `/search` routes in addition to `/ap/{id}/memory`.

## [0.3.1] - 2026-12-08

### Security & Reliability

- **Strict JSON nesting depth cap (`MaxJSONDepth = 128`)**: bounded recursion in `modelapi.ValidateJSON` so deeply nested arrays/objects return validation errors instead of exhausting the Go stack.
- **Fail-closed audit exports**: return `503` when the audit store is unavailable or the first page fails, and emit an `ExportTrailer` record marking `complete`, `truncated`, or `error` outcomes.
- **Detached egress callout quota abort**: run `QuotaAborter` on `context.WithoutCancel(ctx)` with a 5-second timeout and log abort failures when backend writes fail.
- **Consistent caller-kind resolution**: unified caller classification in `CallerKindOf` and wired `resourceStore` into `EnvoyAuthorize` with fail-closed `503 AUTHZ_UNAVAILABLE` handling so `X-Aiplex-Caller-Kind` matches access-point routing.
- **Fuzzing & parser differential suite (`F1`–`F2`)**: added 7 new Go fuzz targets (`FuzzStrictJSONDifferential`, `FuzzJSONRPCIDParity`, `FuzzOTLPIngestLogs`, `FuzzWebSocketUsageExtractors`, `FuzzParseRetryAfter`, `FuzzRetryAfter`, `FuzzParseSince`) plus nightly matrix workflow (`.github/workflows/fuzz.yml`).

### Fixed

- **Quota lease settlement accounting**: routed previously discarded `Lease.Finish` calls through `finishLease` with structured error logging and the `aiplex.quota.lease_finish_failed` metric, enforced by a hygiene ratchet (`swallowed_finish_errors: 0`).
- **Unknown reported token counts & WebSocket null handling**: made reported usage token count fields `*int64` (`internal/models`) and decoded WebSocket usage integers via `*int64` (plus NaN/Inf rejection in `transcriptionUsage`) so missing/`null` counts never become `0`.
- **SDK `Retry-After` overflow guard**: clamped parsed delay-seconds in `sdk/aiplex` before duration multiplication (`maxRetryAfter = 24h`) so large headers such as `9999999999` never wrap negative.
- **JSON-RPC correlation ID parity**: aligned `toolexec.rpcID` with `a2aprotocol.rpcID` (trim, trailing-token check, non-empty string IDs).
- **AtomicScheduler single-clock evaluation (`F4`)**: removed redundant mid-transaction clock read in `AtomicScheduler.status` so `Get` and `Enqueue` evaluate queue validity and deadline expiry against one consistent timestamp.
- **Window duration overflow guard**: replaced unchecked day multiplications in `ParseSince` across API overview, MCP tools, and CLI with an overflow-checked shared helper.

### Performance

- **Precompiled custom redaction regexes (`F3`)**: cached custom RE2 patterns in an LRU cache and precompiled `RedactConfig` rules once during `hooks.Resolve` / `Policy.Resolved()` instead of recompiling per request.

### Changed

- **Server wiring & complexity decomposition**: consolidated `ConnectedHandler` dependencies into `connectedDeps` (removing post-construction field mutations) and decomposed `newServer` into focused helpers backed by a file complexity ratchet (`maxCyclo=25`, `maxLines=120`).
- **Shared validator & header helpers**: deduplicated Code Assist security headers into `applyCodeAssistHeaders` and consolidated 19 reserved-key case-variant loops under `HasCaseVariantKey`.
- **Dead code, static analysis & supply-chain reproducibility (`F4`–`F6`)**: removed unreachable legacy code; enabled `unused`, `ineffassign`, `staticcheck` (excluding `ST*`), and PR `errcheck`/`gocyclo`/`funlen` in CI; added `tools/hygiene` ratchets for `pkg/ -> internal/` boundaries, workflow SHA pinning, and Dockerfile digest pinning; pinned GitHub Actions SHAs and Docker base digests (alongside `go 1.25.0` in `go.mod`) + added `.dockerignore`; regenerated and CI-gated CLI reference docs; added GUITAR-style depth-3 Console crawler (`console/e2e/crawl.mjs`) and `.github/workflows/nightly-e2e.yml`.

## [0.3.0] - 2026-12-08

### Enterprise identity, federation & AccessPolicies

- **Unified fail-closed CEL `AccessPolicy` (`pkg/accesspolicy`)**: Enforced across LLMPlex (every model wire), MCPlex, A2APlex, and SkillsPlex, with `/api/v1/policies` CRUD and dry runs, compiled policy cache, org config `access_policies`, policy-aware `aiplex connect` (`--group`), `aiplex policies` CLI (including legacy `aiplex policies migrate`), read-only MCP `list_access_policies` & `explain_access_policy`, usage-ledger/audit policy attribution (`policy_id`, `policy_rule`, `audit_policy_rules`), OpenAPI/Go/Python/TypeScript SDK parity, and the Console Policies page.
- **IdentityPlex without mandatory WIF**: `pkg/identityplex` module, `google-cloud-identity` multi-label group lookups (`discussion_forum`, `security`, `dynamic`) via `gcp-adc` or `gcp-sa-impersonation`, `GET /.well-known/aiplex-auth`, `OAuthProfile` CRUD, CLI `aiplex identity` & `aiplex login`, and plane-agnostic `delegated-oauth` PKCE S256 broker backed across replicas by CAS `ResourcePendingStateStore` (falling back to in-memory `PendingStateStore` when `resources.Store` is unconfigured).
- **QuotaPlex enterprise scale**: `CounterID` lineage preserving active counters across tier changes, `override_group` precedence with `counter_scope`, and O(1) SHA-256 `budget-adjustment` overrides and expiring `top_up` grants (plus checked `ApplyAdjustments`, API/CLI/Console support) designed for 4,000+ per-user × per-model overrides without expanding past the 128-budget ceiling.

### LLMPlex, browser clients & egress governance

- **Thinking & reasoning bounds**: Fail-closed mutual-exclusion checks, strict output+thought token exposure caps, and overrun quarantine across Gemini `thinking_level`/`thinkingLevel` (incl. Business AI Code), Anthropic `adaptive`/`output_config.effort`, and OpenAI/Bedrock Converse `reasoning_effort`/`reasoning`.
- **New surfaces, FIM & symmetric protocol bridges**: Google Cloud Code PA (`v1internal`) surface and GenAI facade, FIM `/v1/completions`, opt-in symmetric cross-protocol bridges (`genai-to-anthropic`, `openai-chat-to-anthropic`, `anthropic-to-openai-chat`, `anthropic-to-genai` for unary and SSE streams), and stateless `prefix_hash` Rendezvous routing affinity (`routing.affinity.mode`).
- **Browser / Antigravity Web, MDM & egress callouts**: `clientplex` `antigravity-web` profiles (`managed-egress` / `gateway-bridge`, `google-cloudcode-pa`, `delegated-oauth`), `AccessPoint.browser_policy` CORS with hardened path/smuggling checks, EnvoyLite AP-only callout routes (`--allow-egress-callout`, `--browser-origins`), durable CAS `ResourceReservationStore` `/api/v1/egress/evaluate` and `/settle` (`egress_callout` ledger source), zero-secret Chrome/Edge Enterprise MDM bundles (`aiplex mdm export`), and the Chrome MV3 companion extension scaffold (`integrations/chrome-enterprise/`).

### MCPlex, A2APlex, Marketplace & Non-Invasive Skills Observability

- **MCPlex & A2APlex cohesion**: SHA-256 canonical MCP `schema_pin` audit/enforcement (`TOOL_SCHEMA_DRIFT`), durable CAS `ResourceSessionStore` (`mcp-session` with ownership checks and `DELETE` revocation), governed `resources/*` and `prompts/*` primitives, open `ProviderA2A` (`"a2a"`), A2A protocol gateway (`GET /ap/{id}/.well-known/agent.json`, strict JSON-RPC 2.0 `POST /ap/{id}/a2a/{agent}` with `ResourceTaskStore`), companion `agent-connection-acl`, and live HMAC-SHA256 `DeduplicatingSink` alert webhooks (`trust.quarantined`, `tool.schema_drift`).
- **Marketplace & analytics (`pkg/marketplace`)**: Unified fail-closed, secret-free catalog (`GET /api/v1/marketplace`) across `skill`, `tool`, and `agent` planes with `AccessPolicy` gating and ACL sharing, plus operator-only `GET /api/v1/marketplace/analytics` separating authoritative `managed`/`egress_callout` counts from advisory `reported` counts with exact minor-unit decimal costs, nearest-rank p50/p95 latencies, version deltas, `unknown != zero` fidelity, `aiplex marketplace`, and MCP `search_marketplace`/`marketplace_analytics`.
- **Non-Invasive Skills Observability (Native OTel + Trace Corroboration)**: Ingests unmodified harness skill signals on `/otlp/v1/logs` (`claude_code.skill_activated`, `plugin_*`, `Skill` `tool_result`, `gemini_cli` `tool_call`, `gen_ai.skill.*`, `codex.skill_invocation`) and allowlisted Delta `codex.skill.injected` metrics on `/otlp/v1/metrics` without recording LLM/Cumulative metrics; MDM and `aiplex connect --with-telemetry` set `OTEL_LOG_TOOL_DETAILS=1`, `CLAUDE_CODE_PROPAGATE_TRACEPARENT=1`, and `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1` (prompts stay disabled) plus Codex metrics exporter; Marketplace analytics corroborates `reported` records against `managed` trace evidence (`corroborated_reported_calls`, `uncorroborated_reported_calls`).
- **MCP SEP-2640 (`io.modelcontextprotocol/skills`)**: Aggregate `/ap/{id}/mcp` advertises `experimental["io.modelcontextprotocol/skills"]`, serves caller-visible skills (`skills/list`, `skills/get`, `resources/read`, and `resources/directory/read`) over `skill://{id}` and `skill://{id}/{path}` with byte-exact SHA-256 manifests, zero-oracle 404 masking, `AccessPolicy`/`skill_rules`/quarantine enforcement, and QuotaPlex `skills/mcp_read` metering.

### Validation

- Validated hermetically across the Go build/vet/race & full test suites, `tools/hygiene`, OpenAPI/SDK/JSON Schema contract checks, Python `pytest` (194 passed, 1 skipped), TypeScript SDK checks/tests (214 passed, 1 skipped), Console Vitest (66 files, 909 tests) and build, Rust `authz` formatting/clippy/unit tests, and Python packaging unit tests. Not exercised live against enterprise Google Workspace/Cloud Identity directories, live Chrome/Edge MDM fleets, or live Antigravity Web sessions.

## [0.2.1] - 2026-12-06

Hardening release implementing all 14 OpenWorker audit findings across security, metering, authorization parity, graceful shutdown, and release hygiene.

- **Security & authorization**: refused non-loopback `Host` (`DEV_HOST_REFUSED`) and untrusted `Origin` (`DEV_ORIGIN_REFUSED`) requests in dev mode; pinned the OPA Envoy image by digest (`openpolicyagent/opa:1.23.0-envoy@sha256:b6eb5f80...`); added shared scope vectors (`policies/scope_vectors.json`), bidirectional `known_deviations.json`, Rust/OPA/Helm/K8s policy sync tests, and a pinned `opa` v1.23.0 CI job.
- **Tool dispatch, metering & observability**: added additive `dispatch` (`not_sent | unknown | responded | cached`), `may_still_be_running`, and `automatic_retry` fields on tool-call error bodies plus `not_sent` on usage records and Python/TypeScript SDK models; unified server-side `Retry-After` parsing with NaN guard and 24 h cap; replaced string-prefix admission reason checks with a closed reason/category set; counted usage-ledger write failures (`aiplex_usage_record_write_failed_total`) and exposed summary `completeness`; added Prometheus alerts for stale and absent quota-unknown scans; retired unsourced hand-typed template prices in favor of `pricecatalog` or explicit unknown pricing.
- **Shutdown, contracts & hygiene**: added SIGTERM draining (`/readyz` 503, retryable refusal of new metered admissions, in-flight drain budget, and Helm/K8s `terminationGracePeriodSeconds` + `preStop`); added `contracts/skill-bundle-digest/v1/` shared digest vectors; added test-hygiene baseline (`internal/testutil/wait`, `os/exec` allowlist), doc-facts verification, and manifest/tag/changelog version lockstep (`tools/versionlockstep`).

## [0.2.0] - 2026-12-06

Minor release adding multi-tenant org blueprints (`aiplex org`), the `aiplex tenants` CLI and Go SDK, multi-tenant Agent and User Federation, deeper Branchyard integration, and the unified Anvil pluggable-module architecture specification.

### Multi-tenant org blueprints and tenant lifecycle

- Added `aiplex tenants` (`current`, `list`, `get`, `create`, `suspend`, `activate`, `delete`) and corresponding Go SDK methods (`sdk/aiplex/tenants.go`), shell completions, and refusal remediation hints.
- Added declarative multi-tenant org manifests (`version: aiplex.org/v1`) via `aiplex org init`, `validate`, `apply`, and `render-branchyard`, generating multi-tenant Branchyard `server.json` (per-tenant `turn-token` `models` and `skills`), per-tenant developer `branchyard.toml`, `aiplex-env.sh`, and `bootstrap-federation.sh`.
- Added live multi-tenant discovery for Agent Federation (`AIPLEX_AGENT_FEDERATION=multi-tenant`) and User Federation (`AIPLEX_USER_FEDERATION=multi-tenant`) alongside `TenantSourceFederation` pool-backed tenant resolution, failing closed on cross-tenant subject collisions.

### Branchyard, Anvil, and ecosystem integration

- Extended `aiplex connect --client branchyard --write` with `--scope user` (`~/.config/branchyard/config.toml`), `--auth key|token-proxy|turn-token` with `--audience`, and `--with-skills`.
- Fixed Branchyard MDM template generation (`pkg/mdm/mdm.go`) to emit valid per-wire `api`/`url`/`control_plane = "aiplex"` backends, routes, telemetry, and `[skills]`, and expanded `PresetBranchyard` federation plans.
- Added the unified Anvil pluggable-module architecture spec (`docs/anvil-pluggable-module.md`) and cross-referenced Branchyard, Anvil, and Straitjacket across README, AGENTS.md, CLI help, and guides.

## [0.1.1] - 2026-12-05

Patch release adding the Stateright formal verification suite, fixing two concurrency bugs proved by model checking, and updating release installation and Homebrew tap publishing.

### Formal verification and concurrency fixes

- Added the standalone Rust Stateright suite (`formal/stateright/`) modeling four concurrent state machines: QuotaPlex lifecycle/outbox fencing/shared concurrency (112,684 states), QuotaPlex loans and budget conservation (134,924 states), routing circuit breakers (5,645 states), and provider capacity gate eviction (85,045 states), bridged to Go via deterministic JSONL trace conformance and `LinearizabilityTester` histories across `MemoryStore` and SQLite `sqlstore`.
- `pkg/routing/breaker.go`: fenced `Admission` with monotonically increasing generation tokens so stale `Release` or `Record` calls after `Reset` or across half-open epochs cannot clear a newer live probe or mutate a newer breaker epoch.
- `pkg/providerlimits/gate.go`: replaced arbitrary map-key eviction at `maxScopes` with tiered priority eviction (`stale > pure cooling > cleared > live probe`) so active probes and fresh cleared memory are preserved.

### Packaging and installation

- `install.sh` resolves the latest release via GitHub's un-rate-limited redirect instead of the GitHub API.
- Release publication workflow syncs `Formula/aiplex.rb` to `vamsiramakrishnan/homebrew-tap`.

## [0.1.0] - 2026-12-05

First tagged release of AIPlex (pre-1.0). Exercised against the Gemini Developer API and z.ai (see [model providers](docs/model-providers.md#exercised-against-live-providers)). Not exercised against OpenAI or Anthropic first-party endpoints, provider invoices or a live cloud project; see the README's project status.

### Fleet rollouts and device evidence

- Administrators can roll out an approved bundle per operating system in rings. Each device enrolls with its own agent identity binding. Devices report file state and network probes. Developers present an enrollment code and a managed request ID for inference or content-policy evidence. Re-enrollment rotates the code and isolates the new enrollment’s evidence.
- A rollout becomes active after it acquires all ring and OS claims. An interrupted create can resume. Promotion and completion check the ring gate and record any override with its reason. Offline, stale and unknown devices do not count toward the verified total. After a device moves, Fleet rechecks the access point before counting its prior inference or rehearsal.
- Use the Console, `aiplex fleet`, or the Go SDK to inspect results and make decisions. All 16 Fleet operations are in the public control-plane contract. Python and TypeScript clients can use their existing transports. [Fleet guide](docs/fleet-rollouts.md) · [Validation and staging limits](docs/project-status.md#fleet-rollouts-and-device-evidence)

### InspectionPlex receipts

- Managed request receipts record the policy revision that ran. The aggregate includes every evaluated hook result, with up to 64 detail rows and a count of omitted rows. On a routed call, the receipt records whether the attempt selected to answer withheld its response.
- A named Fleet rehearsal requires a denial from the expected hook, revision, phase and rule. An unrelated size-limit denial cannot verify a sensitive-data rule. A response denial from a discarded attempt cannot verify the final response. [Inspect a route and explain a request](docs/inspection-and-request-evidence.md)

### Reliability and routing

- An access-point model can list several `backends` with a `routing` block: `priority`, `weighted` or `lowest_cost` order (an unknown price is never assumed cheap), same-backend retries (opt-in; by default only for connection failures and 429/503/529), fallback to the next backend, and a per-backend circuit breaker (in memory, per API process). Nothing is retried or failed over after a byte was sent to the caller, and stateful requests never fall over. Each attempt takes its own grants check, capacity admission, quota lease and credential; request hooks run once. See `docs/reliability-and-routing.md`.
- An exact-match response cache per access-point model, off unless configured, scoped to the principal by default, in memory per process; a hit is recorded with cost basis `cached` and the original usage in `cached_response_usage`.
- Ledger records of routed exchanges carry `attempts`, `backend`, `routing_strategy` and `cache`; `aiplex access-points routing` shows live breaker state and `aiplex usage records -o wide` the attempts. A provably unsent attempt now settles its quota lease at zero.
- Tool calls: one retry after a transport failure for `tools/list` and for tools annotated `readOnlyHint: true`.
- Not measured for performance and not exercised against real providers' failures.

### Tool policy rules and the MCP Registry

- Policy rules on tool calls: `tools.rules` on a tool connection (and `tools[].rules` on an access point's tool entry, which can only add restrictions) are CEL expressions over `tool` (name, connection, MCP annotations), `args`, `caller` (kind, principal, groups with `groups_known`, agent, client), `access_point` and `request.time`, with `effect` `deny` or `allow`. They run after the name lists, the `mcp:tools` scope and `read_only`: the first matching deny refuses, and once a set has an allow rule a call matching none is refused. Expressions are type-checked when saved (unknown fields, non-boolean results and oversize expressions are rejected) and limited in size, cost and arguments (64 KiB); a rule that cannot be evaluated refuses the call (`tool_policy_error`), as do unknown group membership read without a guard, an absent annotation and damaged saved rules. Helpers: `path_under`, `url_host`, `any_in`, `lower` and RE2 `matches` with a literal pattern. `tools/list` hides a tool only when every call would be refused without arguments or time. Refusals are JSON-RPC `-32001` with `data.reason` and `data.rule`, and record `error_class` `tool_policy_denied` or `tool_policy_error` with `tool_policy_rule` in the ledger, the span attributes `aiplex.tool_policy.*` and the `aiplex.tool_policy.decisions` metric; arguments are never recorded. `POST /api/v1/mcp/connections/{id}/rules/test` is an operator-only dry run with a per-rule trace. `aiplex mcp connections rules list|add|remove|set|test`; `get` shows the rules. The engine increases the `aiplex-api` binary from 33,055,012 to 39,285,028 bytes (linux/amd64, `-trimpath -ldflags "-s -w"`). See `docs/tool-policy-rules.md`.
- MCP Registry import: `aiplex mcp registry search|show|import` read the official registry (or `--registry` / `AIPLEX_MCP_REGISTRY`) from the CLI and import a `streamable-http` remote as an ordinary tool connection with a proposed auth block (secret headers become secret references you create; the command prints which), a `provenance` block (registry, name, version, retrieval time, SHA-256 of the server.json) and a read-only default. Local packages and legacy SSE remotes are listed as not importable. Registry content is validated strictly, redirects are not followed, and import never approves the server's origin. Tools come from `--allow-tools` or an explicit `--probe`. See `docs/mcp-registry-import.md`.
- `GET /ap/{id}/v0.1/servers` also answers in the MCP Registry response shape (`servers[]` of `{server, _meta}`, server.json schema 2025-12-11) next to the existing catalog members.
- Deployment notes: how to build and push the `aiplex-authz` image (the release pipeline does not build it), and the dashboard denials route documented as `admin`-only.

### SDKs and Console

- Preserve attempt receipts across the SDKs and guide tool callers to the receipt after an uncertain result. The Console preserves tenant tags and decimal budgets across edits and reloads tenant changes that committed before a detail-view failure.
- Go SDK (`sdk/`) for the API. The Go client's `Error` carries `TraceID`, and the CLI prints it beside the request ID.
- Unpublished Python (`sdk/python`, package `aiplex`) and TypeScript (`sdk/typescript`, `@aiplex/sdk`) clients for the HTTP API, mirroring the Go SDK's covered routes; tested with `make sdk-test`, against `aiplex dev`.
- React Console covering the above, embedded in the CLI when built first; role-aware, so each view shows what the signed-in roles may do; brand identity and design tokens applied.
- The Go SDK and the CLI reach what the API already had: a run's effects, obligations and budget charges, the runs health check and paging over run events (`aiplex runs effects|obligations|budgets|health`, `runs events --from-seq --limit`); IAM role bindings (`aiplex iam roles`, `iam role-bindings list|get|apply|delete`, `iam validate-principal`, `identity user-providers invalidate-membership`); A2APlex (`aiplex a2a invoke`, `a2a delegations list|get|update|chain`, `a2a connections list|get|delete`); tool connections (`aiplex tool-auth register <connection>`, `aiplex mcp connections call <id> <tool>`); and paging and filters (`catalog list --page --page-size`, `skills invocations --limit`, `get instance <id> --history`, `usage config`). Replacing a role binding requires the file to state its scopes. Input the client refuses exits with code 2 before any request. Not exercised against a connected cloud agent or a live authorization server.
- `aiplex health` sends the CLI's token on its `/api/v1` probes only, does not follow redirects and treats only 2xx as healthy; `aiplex doctor` checks the token with `/api/v1/iam/whoami` and prints its roles. Before, both reported failures on a healthy deployment outside development mode.
- The Python and TypeScript SDKs have the admin operations of the Go SDK: budgets (list, get, put, delete, preview), model surface put, delete and capacity, tool connection put and delete, hook policies (list, get, put, delete, test), usage configuration and feedback listing. Writes carry the revision in `If-Match`, stored fields an SDK does not model are written back unchanged, and a value the server did not send is `None` or `null`, never 0. Both read the per-TTL cache-write counters.
- Console: a Role bindings tab on the Permissions page; an access point's routing state and cache purge; a Budgets tab under QuotaPlex with create, edit, delete and preview; a Hooks screen with a dry run (the editor takes the JSON document the API returns; YAML files are applied with `aiplex hooks policies set -f`); seconds metering for Live voice in the surface editor; a client registration prefilled from a profile; a run's effects, obligations and charges. The command palette is built from the navigation, so it follows the signed-in roles and the enabled modules. A value the API did not send is shown as unknown on the Dashboard and in lists, and figures kept after a failed refresh say when they were last refreshed. Tested with the API mocked, not against a live server.
- Examples for the Python and TypeScript SDKs (`examples/sdk-python`, `examples/sdk-typescript`); `make examples-test` runs them when `EXAMPLES_INSTALL_SDKS=1`.
- Console, MCPlex (operators): add and delete a tool connection, list its tools through the gateway, and add, move, replace, remove and dry-run its policy rules. No input takes a secret value; reference fields, pasted specifications and URLs are checked for known token shapes and for URLs carrying credentials, and a refusal never repeats what was typed. A secret with no recognisable shape in a free-text field is not caught. Tested with the API mocked.
- CLI: `ls`, `show`, `describe` and `rm` work as aliases of `list`, `get` and `delete` (or `remove`) on every group; shell completion offers resource ids for the commands that take one, from GET list routes only, one page, with nothing printed and nothing written (no token refresh, no `~/.aiplex` created), and nothing offered when the API cannot be reached, refuses the request, or the stored sign-in has expired; every command has a one-line description, and `aiplex get agent` and the runs commands no longer print internal terms. Each of the three is applied from one place and checked by a test that walks the command tree.
- The Python and TypeScript SDKs read `tool_response_bytes` and `tool_duration_milliseconds` on a usage record (absent stays `None` or `null`), and the Python tool-connection model carries `max_response_bytes` and `max_duration_seconds` (the TypeScript SDK passes the execution block through as stored). The Console shows both counters on a usage record, in bytes and milliseconds as stored, with unknown shown as unknown and no totals computed.
- Console redesigned to `console/DESIGN.md`: one UI primitive per pattern in `src/components/ui`, every screen built from them, and `src/__tests__/design_system.test.ts` enforcing the checkable rules (semantic colors, headings, buttons, sentence case). Tested with the API mocked.
- Console screenshots of each Plex's screens in the README and a new Console tour guide on the docs site, captured from a local stack with mock upstreams and seeded example data (prices are local fixtures; runs come through Tape ingest). `make console-screenshots` regenerates them.

### Packaging and install

- AIPlex now ships as a single self-contained binary (`aiplex`) combining the CLI, API server (`aiplex serve`), local mock stack (`aiplex dev`, which re-executes `aiplex serve`), embedded Console (`aiplex console`), and stdio MCP server (`aiplex mcp serve`). `cmd/aiplex-api` remains a thin wrapper around `internal/apiserver` for the lean `ghcr.io/vamsiramakrishnan/aiplex-api` distroless container image.
- The release workflow (on a `v*` tag, with `workflow_dispatch` rehearsal support) drafts a GitHub Release with single-binary archives (`linux`/`darwin`/`windows` × `amd64`/`arm64`), native Linux packages (`.deb`, `.rpm`, `.apk`), `checksums.txt`, Syft SBOMs, keyless Cosign signatures, GitHub Build Provenance Attestations, a cross-platform Homebrew formula (`Formula/aiplex.rb` for macOS and Linux, pushed to `vamsiramakrishnan/homebrew-tap` when `HOMEBREW_TAP_TOKEN` is set), and multi-arch distroless container images (`ghcr.io/vamsiramakrishnan/aiplex`, `ghcr.io/vamsiramakrishnan/aiplex-api`). GoReleaser is pinned to v2.20.0.
- `install.sh` installs the single `aiplex` binary atomically (staging and smoke-testing `aiplex version` before replacing the target), fails closed on missing or mismatched `checksums.txt`, and supports `--prefix`, `--dir`, `--completions`, `--verify-attestation`, `--verify-cosign`, `--no-modify-path`, `--dry-run`, and `--uninstall`.

### Local development

- `aiplex dev` starts the API in memory on loopback with a built-in mock provider and MCP server, seeds an access point `local`, signs you in as a local admin, and prints next steps. The mock provider has four models, one per wire: `mock-gpt` (OpenAI Chat Completions), `mock-responses` (OpenAI Responses), `mock-claude` (Anthropic Messages) and `mock-gemini` (Gemini generateContent). `aiplex dev env` exports `AIPLEX_URL`, `AIPLEX_TOKEN` and, with the mock provider, the base-URL and key variables read by the OpenAI, Anthropic and Gemini SDKs. `--provider openai|anthropic|gemini --api-key-env NAME` forwards to a real provider.
- `aiplex dev token --user NAME [--role none|deployer|admin] [--groups a,b]` prints a one-hour token for another local caller, `NAME@localhost`, to see what a caller with no role, a deployer or another admin gets. In development mode, a request to `/api/...` with a credential that does not verify is refused with `401 INVALID_CREDENTIAL`.
- `aiplex dev` can admit a second caller with `--allow-users name@localhost`.
- `make demo` scripts a first run; `make e2e` runs the real binaries against local mock upstreams; `make deps` reports the tools each workflow needs.
- Loopback JWKS issuer and a local agent registry in development mode.
- `aiplex dev --detach` runs the local stack in the background, with its output in `~/.aiplex/dev.log`. `aiplex dev status` says whether it runs and where, and `aiplex dev stop` stops it. A second `aiplex dev` is refused. `--allow-origin` lets the local API call one more upstream origin.
- The `aiplex dev` summary ends with numbered "Try next" steps, and says plainly when the Console is not built into the binary.
- Release binaries embed the built Console; a source build says how to build it (`make console && make build`).
- `aiplex dev` starts the API with user and agent identity federation enabled and runs three stand-in issuers on loopback (`idp`, `workload`, `unconfigured`); nothing is trusted until a provider or binding is applied. `aiplex dev token --issuer idp|workload|unconfigured` mints a token from one and prints the configuration to apply. A second tool connection, `local-tools-keyed`, needs an API key held behind a secret reference. The stand-in issuers are not real identity providers: no external IdP and no directory group lookup is exercised.
- `aiplex dev` starts a deterministic mock agent runtime on loopback and seeds the agent connection `local-agent`; `aiplex a2a invoke local-agent --operation query` works and is recorded with usage and cost unknown. In development mode only, an agent connection may use plain http on a loopback address. Skills and deployed agent instances are still not available locally (they need a cluster), and `aiplex skills servers` and `aiplex a2a agents` say so when their list is empty.

### Harness onboarding

- `aiplex connect <access-point> --client claude-code|codex|gemini-cli --write` merges the connection settings into the client's own config file after showing a diff, with a timestamped backup under `~/.aiplex/connect-backups`, `--dry-run`, `--yes` for scripts and `aiplex connect --undo`. It refuses files that are not valid JSON or TOML and never writes a token value (`--token-helper` uses `aiplex auth print-token`). `--with-telemetry <otlp-endpoint>` sets the client's own OpenTelemetry export, never prompt logging. See `docs/harness-onboarding.md`.
- `aiplex mcp serve`: a stdio MCP server with read-only tools (`whoami`, `list_access_points`, `get_connect_config`, `list_models`, `usage_summary`, `usage_records`) using your own token.
- `aiplex auth print-token` for client credential helpers.
- `integrations/claude-code` (plugin with three skills), `integrations/gemini-cli` (extension) and a root `AGENTS.md`; a test checks that every `aiplex` command in them exists.
- Gemini CLI's base URL and Antigravity's configuration are printed as remaining steps, not written: Gemini CLI has no settings key for the base URL, and Antigravity's config location is not documented.

### Branchyard

- An AIPlex access point can be the model backend of [Branchyard](docs/branchyard.md), a separate product that runs coding agents on git branches and gives each turn a model gateway. `aiplex connect <access-point> --client branchyard` prints the `branchyard.toml` tables (a `[secrets]` reference, one backend per wire marked `control_plane = "aiplex"`, one route per model), and `--write` merges them into an existing file after a diff, keeping comments and other tables, with backup and `--undo`. It refuses a route that would send a model past AIPlex, leaves an existing `[secrets]` reference and already-correct entries as they are, never writes or prints a token, and writes nothing if the result differs from the original plus the intended entries.
- Every response under `/ap/{id}/` carries `X-Aiplex-Request-Id` (the `request_id` of the ledger record, when the call wrote one), and every refusal whose body AIPlex wrote carries `X-Aiplex-Error-Code`, an upper-case code. An error relayed from a provider never carries it, and a provider cannot set either header. [Access points](docs/access-points.md#response-headers) lists the codes and which refusals have a ledger record.
- The usage list and summary take exact filters `request_id`, `client_request_id` and `trace_id` (`aiplex usage records --client-request-id ID`, the same fields in the Go, Python and TypeScript SDKs), so the record of one call can be found from the caller's id or from AIPlex's. For these lookups the CLI follows empty pages and exits 1 if it stops at its page bound without an answer.
- Agent identity federation verifies EdDSA tokens bound to Ed25519 keys for one new preset, `branchyard`, so a Branchyard server can authenticate with a token it signs instead of a stored AIPlex token. The preset derives the key set URL, the subject `branchyard:<tenant>`, the required claim `by_purpose = aiplex` and a one-hour maximum lifetime; every other preset verifies exactly RS256, ES256 and ES384 as before. `aiplex dev token --issuer branchyard --tenant NAME` mints such a token from a loopback stand-in.
- `aiplex dev` allows the tag keys `by_branch`, `by_turn` and `by_harness`.
- The ledger record of a refused call (an unknown model, or a routed model refused before a backend was chosen) carries the call's tags, access point and caller kind, like a successful call's record. It had the client request id only, so usage grouped by a tag left out that tag's refused calls.
- `aiplex connect --client branchyard` follows Branchyard's new rule for a configuration that has both an AIPlex backend and a plain one: in a configuration with an AIPlex backend, a call no route names goes to the AIPlex backends of its API or is refused by Branchyard, and a plain backend is sent only the models its routes name (and the model list). The note the command prints about calls no route matches says so instead of the earlier rule, and with `--write` (and `--dry-run`) it notes each plain backend of your `branchyard.toml` that no route names, which would otherwise lose the calls it used to take, and says to add a route for it (a last `model = "*"` route sends it everything no earlier route names); a `generic` backend gets its own note, since Branchyard can no longer reach it. The command does not write that route: which models go to a provider directly is the operator's decision. AIPlex serves requests as before; the guide's "No mixing" and status sections are updated, and the live run has not been repeated under the new rule.
- Validated on 14 November 2026 by running Branchyard's real `by` against a real `aiplex dev` with mock providers and a stand-in agent (no model): two scenarios of 24 checks each (a stored token; a token a Branchyard server signs, verified through the `branchyard` preset), recorded in the Branchyard repository; [the guide](docs/branchyard.md#status-what-was-tested) lists what they showed. Not validated: a Branchyard server with an `https` issuer or a Cloud KMS key, a real model or coding agent through Branchyard, a deployed AIPlex.
- Not done: tools through the MCP endpoint, harness telemetry, a person's identity, and budgets that match on a branch. The gateway authorizer `aiplex-authz` verifies RS256 only, so a Branchyard-signed token works on the managed path and not on the gateway path.

### Harness telemetry, tags and feedback

- An OTLP/HTTP receiver (`POST /otlp/v1/logs`, `/metrics`, `/traces`; protobuf or JSON, gzip, bounded) records a coding harness's usage events as `source=reported` ledger records under the sender's verified identity: Claude Code `api_request` and `api_error`, Codex `response.completed`, Gemini CLI `api_response` and `api_error`. Metrics and traces are accepted and not recorded, so a request is not counted twice. Retries are idempotent; unmapped signals can be forwarded to your collector (`AIPLEX_OTLP_FORWARD`). `aiplex connect --write --with-telemetry aiplex` points a client at it without writing the token to a file. Mappings come from the harnesses' documentation; only Claude Code was run against a real client.
- Cost basis `reported` for a cost a harness reported. Summaries keep managed and reported records in separate groups, leave out reported records that share an explicit key with a managed record, and say so (`source_split`, `excluded_correlated_reported`, `notes`); `merge_sources=true` adds them together. The dashboard and overview roll-ups count managed records only.
- Record `tags` from access point `labels` and an operator-allowlisted `X-AIPlex-Tags` header (`tag.<key>` filter, `tag:<key>` grouping, a per-key cap with an `(other)` bucket). Append-only record feedback (`POST /api/v1/usage/records/{id}/feedback`, `aiplex usage feedback`), shown in the record and in summaries (`feedback=true`, `-o wide`) with "without feedback" counted apart.
- The Console shows trace and span ids with copy buttons, a trace viewer link (`AIPLEX_TRACE_URL_TEMPLATE`), a source badge and the harness.
- Managed `tools/call` requests carry the exchange's trace context in `params._meta` as well as the HTTP headers; the rest of the request is relayed byte for byte. Agent exchanges with known final usage are counted in the GenAI token counters.

### Request hooks

- Hook policies (`/api/v1/hooks/policies`, `aiplex hooks policies list|get|set|delete|test`, operators only) bind ordered hooks to the tenant, an access point, a model surface or a tool connection; narrower scopes add hooks and cannot remove a broader one. Hooks run on model requests and responses (OpenAI Chat, OpenAI Responses, Anthropic Messages, Gemini, Bedrock Converse, embeddings) and MCP `tools/call` arguments and results, after admission and before the quota lease, and can allow, deny with a safe message (HTTP 403 `hook_denied` in the caller's protocol) or mask text. Built-in `redact` (pattern rules, not a guarantee of PII removal) and `size_limit`, and an `http` sidecar hook with the AIPlex contract and Presidio and LLM Guard adapters (written from their documentation; not run against the services). Fail closed: a sidecar that cannot decide refuses the request unless `fail_open` is set. Streams under a response hook are refused by default, or buffered and re-emitted for OpenAI Chat and Anthropic. WebSocket sessions are refused on a hooked scope. Decisions are in the usage ledger (`hooks`, filter `hook_decision`), spans and metrics, without content. See `docs/request-hooks.md`.
- `streaming: buffer` also buffers, inspects and re-emits Gemini and OpenAI Responses streams; every repeated copy of the text in a Responses stream is rewritten. For all four stream formats, a stream that ends a line with a lone carriage return, has no blank line after its last event, or is cut off inside an event is refused instead of relayed uninspected. Tested against recorded fixtures, not live providers.

### Observability

- OpenTelemetry in `aiplex-api`: a SERVER span per HTTP request and a CLIENT span per managed model, tool and agent exchange, named and attributed per the GenAI and MCP semantic conventions. Those conventions are in Development status; the revision AIPlex follows and every name are in `pkg/telemetry/semconv.go`. See `docs/observability.md`.
- OTLP export is off unless `OTEL_EXPORTER_OTLP_ENDPOINT` (or a per-signal endpoint) is set. `aiplex dev --otel <url>` sets it for a local run. `GET /metrics` is served either way.
- W3C trace context is continued from a valid inbound `traceparent` and sent upstream to model, tool and agent endpoints by default (`AIPLEX_TRACE_PROPAGATE_UPSTREAM=false` strips it). Every usage record carries `trace_id` and `span_id`, so a record can be found in a trace.
- Metrics cover request and exchange duration, token counters for the model plane (known and final values only), known cost, unknown cost and usage, quota denials and upstream errors. No principal, request, record or trace ID is a metric attribute.
- Prompts, completions, tool arguments and results, and credentials are not recorded. Tests plant secrets in the prompt, the caller token, the query string and a provider key header and fail if one reaches a span.
- `GET /metrics` needs `AIPLEX_METRICS_TOKEN` (see the behaviour changes below).
- The Helm chart's `otel.enabled` wires the endpoint, and its collector (pinned image) runs under its own identity and exports to Cloud Trace and Cloud Monitoring. The export path has been tested only against an in-process OTLP/HTTP receiver, not a real collector.

### Access points and usage

- Access points: one stable URL per audience (`/ap/{id}/...`) in front of models, MCP tools and skills, with caller-kind admission, model aliases, optional QoS scope, native error shapes, and wires for OpenAI (chat, responses, embeddings, images, audio), Anthropic Messages, Gemini, Azure OpenAI (including `api-key` header and path shapes), Bedrock and WebSocket sessions.
- A single-pane overview of callers and what each can reach (`aiplex who`, `aiplex access-points`, `aiplex connect`).
- A tenant-scoped usage ledger for managed and reported exchanges, with filters and grouping (by model, user, source, error class, usage bound and batch), explicit usage bounds, and non-token units and modality splits. Unknown values stay unknown.
- A price catalogue: a pinned, trimmed snapshot of LiteLLM's public list prices (MIT, third-party data, see `THIRD_PARTY_NOTICES.md`) embedded in the CLI. `aiplex usage prices catalog search|show|import` creates ordinary price resources, with an optional `source` label, from the models you choose. Nothing is priced automatically; imported cost is `estimated`, a snapshot that can be stale, and pricing a price cannot express (context-length tiers, audio or image token rates) needs `--accept-partial`. `make update-price-catalog` refreshes the pin.
- Guided creation from flags: `aiplex access-points create`, `aiplex mcp connections create|list|get|test|delete`, `aiplex llm surfaces create`, and `aiplex usage prices set <model> --input-per-mtok ... --output-per-mtok ...`. The file forms (`apply -f`, `prices set -f`) remain for full specifications.
- Usage tables fit the terminal width, and show the caller by a readable name (`principal_display`, `actor_display`) instead of a principal hash. `aiplex usage records -o wide` adds a `PRINCIPAL ID` column, and `summary -o wide` adds the columns the default tables leave out. Summaries label empty groups `(no model)` and `(no tool)`.
- Cost objects carry `amount_decimal`, the exact decimal form of `amount`.
- `GET /api/v1/dashboard/stats` totals the last 24 hours from the usage ledger. Cost and tokens are `null` when unknown, with `daily_unknown_cost_records`, `daily_unknown_usage_records` and `usage_source` alongside.
- `aiplex connect <access-point>` works for any caller the access point admits. Callers without an operator role get a reduced response. `--client claude-desktop` is refused with a reason, because that client needs a Claude apps gateway server.
- `aiplex validate` runs the same checks as `aiplex apply`, and `apply` validates first. Under `aiplex dev`, instances in a manifest are skipped with a message.
- `aiplex llm surfaces get` and `aiplex clients get` print a readable summary by default. Use `-o json` or `-o yaml` for the full specification.
- Destructive commands (`delete`, `undeploy`, `delete-context`) refuse to run without a terminal unless `--yes` is given.
- CLI errors name the cause and give hints, such as `Did you mean` for a mistyped ID. Every command uses fixed exit codes (0 to 6, listed in `aiplex --help`), `--debug` shows the raw API error, and destructive commands ask on a terminal unless `--yes` is given.

### Metering

- Prices can carry context-length `tiers` (the whole request is priced at the tier once the total input, cache included, exceeds a threshold), a `service_tier` selector, per-modality token rates (`input_audio_tokens` and the other splits), a one-hour cache-write rate (`cache_write_1h_tokens`) and per-call `server_tool.<kind>` meters. A price that rates one non-text modality of a direction must rate the others the record reports; positive one-hour writes, server-tool counts and Gemini tool-use prompt tokens without a rate leave the cost unknown. Tier rules are imported only where the provider's rule was confirmed (Anthropic over 100K input tokens, OpenAI over 272K); Gemini, xAI, Azure OpenAI, Bedrock and Vertex Claude tiers still need `--accept-partial`. 148 of 780 catalogue entries need it.
- Records carry `service_tier` (OpenAI `service_tier`, Anthropic `usage.service_tier`, Gemini `usageMetadata.serviceTier`) and `server_tools` (Anthropic `server_tool_use`, OpenAI built-in tool call items in Responses output, Gemini `billedToolCalls`), and usage carries `cache_write_1h_tokens` and `tool_use_prompt_tokens`. A Gemini modality list that adds up to the prompt count makes the unlisted modalities reported zeros.
- Estimated costs keep their unrounded amount in `cost.exact` and name the price in `cost.price_id`; summaries add exact values and round up once instead of adding rounded amounts. The rounding rule (up, at the price's scale) is documented.
- models.dev is a second pinned catalogue snapshot (MIT, `THIRD_PARTY_NOTICES.md`). `catalog search` and `show` display both sources and flag meters they disagree on; `catalog import --source litellm|models.dev` chooses, and an import of a model the sources disagree on is refused until `--source` is given. `make update-price-catalog` refreshes both. The import dry run no longer says "needs --accept-partial" when the flag was given.
- `aiplex usage prices backfill` and `POST /api/v1/usage/backfill` (admin) price records written before a price existed, using the price effective at each record's time. The cost becomes `estimated` with `backfilled_at` and `price_id`; settled and estimated costs are never changed, runs are idempotent and bounded (cursor), and Firestore updates only while the cost is still unknown. Records and summaries filter on `cost_basis`.
- Cache-write tokens are recorded and priced per time-to-live (`cache_write_5m_tokens`, `cache_write_30m_tokens`, `cache_write_1h_tokens`, `cache_write_12h_tokens`), each a subset of `cache_write_tokens`. A positive 1h or 12h count with no rate of its own makes the cost unknown; 5m and 30m are the providers' defaults and fall under the base cache-write rate unless separately priced.
- An OpenAI-compatible surface can declare `provider.usage_semantics: "deepseek"`: DeepSeek's cache-hit and cache-miss counts are checked against the prompt total, a consistent split records the hit as cached input, and anything else leaves the cache split unknown. The LiteLLM importer reads DeepSeek's cache-hit rate where it equals the cache-read rate. Built from DeepSeek's documentation, not validated against the live API.
- A live voice session (`openai.v1.live`) can be metered by session seconds: `websocket.metering: "seconds"` with a maximum session length on the surface, and a quota binding with the `voice-seconds` profile. Admission reserves the maximum; settlement uses the length the provider confirms on a clean close, rounded up; a session with no confirmed length stays unknown and keeps its reservation until reconciled. Not validated against live OpenAI billing.
- Every managed tool call's ledger record carries `tool_response_bytes` and `tool_duration_milliseconds`. A quota binding with the `tool-usage` profile can reserve and settle either or both, from the connection's own `max_response_bytes` and `max_duration_seconds`; a mapped meter with no bound is refused before the tool server is contacted. Only a complete response is a size: a cut-off, reset, timed-out or failed call is unknown in the ledger and keeps its reservation. A compressed response is counted and bounded by its decompressed size. Not validated against a real tool server.
- Bedrock `InvokeModel` responses of Amazon Nova v1, Amazon Titan Text and Meta Llama 3 Instruct are read for usage (non-streaming, advisory: it never settles a token-metered lease). The family is chosen from the model id, never from the body. Built from AWS's documentation, not validated against live AWS.

### Models (LLMPlex)

- Native provider surfaces for OpenAI, Anthropic, Azure OpenAI, Bedrock, Gemini Developer, Google Cloud and OpenAI-compatible endpoints, over HTTP, SSE and WebSocket, with credentials as references.
- Usage and rate-limit observation per provider format, covered by a conformance harness over fixtures built from provider documentation (see the [coverage matrix](docs/reference/usage-formats/coverage.md)).
- Media operations and model batches with settlement, provider-capacity cooldown and headroom gate, and Envoy `LLMRoute` generation for gateway routing.
- Gemini Live on the Gemini Developer API (`gemini.live.connect`), relayed with the surface's API key in the `x-goog-api-key` header only. One session is one request-count admission; its usage is advisory and token metering is refused. Tested against recorded fixtures and a fake upstream, not the live API.
- An access point serves a model alias on multipart requests (audio transcription and translation, image edits), where it used to answer 503.
- Anthropic Messages on Bedrock's second endpoint family (`bedrock-mantle.messages`, host `bedrock-mantle.{region}.api.aws`), with the gateway's AWS identity signed for the service name `bedrock-mantle` or a Bedrock API key held as a secret reference. The origin must be exactly the documented host for the surface's region, and a surface cannot mix Mantle and Bedrock Runtime operations. Metering equals the Bedrock Runtime Messages path for the same response. Built from AWS's documentation and tested against fake upstreams, not live AWS.

### Tools, agents, skills and clients

- MCPlex: tool connections with eight upstream auth types, delegated OAuth, allow/deny and read-only tool policy, and stateless JSON and finite-SSE execution.
- A2APlex: connections to Google, AWS, Foundry and Copilot agents, with actor-separated sessions and reported delegation history; Agent Card discovery.
- SkillsPlex: skill discovery and reported invocation history.
- ClientPlex: client profiles and reviewed configuration plans for Antigravity, Codex and Claude clients.
- ClientPlex plans and `aiplex connect --write` build their settings from one package and are compared byte for byte in tests. New plans: a Claude Code token helper and a Gemini CLI profile (gateway key only). `credential_env` names the variable the launcher holds the credential in; when it is not the client's own variable the plan binds the credential to it and adds a shell line copying it across.

### Identity and authorization

- Agent identity federation with cross-cloud presets, bindings and a token dry run; workforce user identity federation with directory group lookups; authoritative membership; native agent governance for Google, AWS and Microsoft Entra.
- Default-deny route policy by mounted pattern; tenant taken from the verified identity only; hardened CORS and request IDs.
- Forwarded-address headers (`X-Forwarded-For`, `Forwarded`, `X-Real-IP`) are ignored unless `TRUSTED_PROXY_HOPS` names the number of proxies in front of the API. In development mode, an anonymous request that carries one of them is refused with `403 PROXIED_DEVELOPMENT_REQUEST`.
- `aiplex-authz`, a Rust `ext_authz` service, and a Rego scope policy.
- Agent tokens signed ES384 verify, with each algorithm bound to one key type (RS256 to RSA, ES256 to P-256, ES384 to P-384); the AWS preset requests ES384. Not validated against a live AWS account. `aiplex-authz` still verifies RS256 only.

### Quota (QuotaPlex)

- Opt-in budgets and admission for covered managed paths: unequal token, money and request allocations, periods, loans, admitted rates, concurrency, weighted scheduling, durable evidence and restart-safe settlement. Hard limits need qualification per deployment.
- A cost budget can count priced managed tool calls with `include_tool_calls` (off by default; deployment actions are excluded). A priced and an unpriced request sharing one cost budget under `on_unknown_cost: allow_and_flag` no longer fail with "budget state shape mismatch".
- Attempts left in the `unknown` state are reported: their count, the oldest dispatch time and the exposure held per meter (`aiplex quota unknown --older-than`, the `aiplex.quota.unknown.*` gauges, and one warning per tenant per scan once the oldest is older than `unknown_warn_after`). This reports and warns; it does not notify anyone or resolve an attempt.
- Budgets on the Firestore stores are exercised on the Firestore emulator with two engines (requests, tokens and cost). Not run against managed Firestore.

### Platform and deployment

- Deploy engine and catalog federation, declarative `aiplex apply`, Helm chart, Terraform modules, Kubernetes manifests and Ory configuration under `deploy/`. A Firestore emulator lane in CI covers registry and quota storage.
- Networking plans with optional reviewed Anvil execution.
- Least-privilege Google Cloud setup. `aiplex platform preflight` tests, with `testIamPermissions`, the permissions the Terraform needs for the features `terraform.tfvars` enables, checks the APIs and billing, and names the narrowest predefined role for each gap. `aiplex platform apply` runs it first and refuses on failure. `aiplex init` no longer asks for Owner or Editor. An optional custom deployer role is in `deploy/iam/aiplex-deployer-role.yaml`. See `docs/gcp-permissions.md`. Not run against a live project.
- Runtime grants narrowed: the API reads only secrets named with the `aiplex-` prefix (IAM condition) and has a custom role for writing them; Firestore access is limited to the default database where IAM allows; the API has namespaced Kubernetes RBAC with no ClusterRole; the AlloyDB proxy, the OpenTelemetry collector and the Firestore exporter have their own service accounts; the external agent service account no longer holds token creator on itself. A test fails the build if `deploy/` grants `roles/owner`, `roles/editor` or a project-level admin role outside an allowlist.
- Deployment hardening: runtime grants, namespaces (Terraform creates `aiplex-system` with Helm adoption metadata), DNS and certificate authorization, the Terraform state bucket (a `PROJECT_ID-aiplex-tfstate` bucket with versioning), and a per-client-IP Cloud Armor throttle.

### Behaviour changes

- A generated request id is `req-<16 hex>-<n>` (it was `req-<n>`, which repeated after a restart and across replicas). The id appears in `X-Request-Id`, `X-Aiplex-Request-Id`, error bodies and the ledger's `request_id`. A caller's `X-Request-Id` of the generated form, the old `req-5` included, is replaced by a fresh id; any other valid caller id is kept as before.
- The request-hook refusal header `X-Aiplex-Error-Code` is upper case (`HOOK_DENIED`, `HOOK_UNAVAILABLE`, `HOOK_POLICY_UNAVAILABLE`); it was lower case. Response bodies are unchanged.
- On `GET /api/v1/usage/records` and `/usage/summary`, a query string that does not parse is a `400` (the malformed pair was dropped before), and so is an empty value for `request_id`, `client_request_id` or `trace_id`. The Python and TypeScript clients refuse an empty value for those three before sending.
- AIPlex's own `502` and `503` answers under `/ap/{id}/` (for example when the provider could not be reached) carry `X-Aiplex-Error-Code`; a proxy that treats the header as final does not retry them elsewhere. The `101` of a WebSocket upgrade carries `X-Request-Id` and `X-Aiplex-Request-Id`.
- A provider's `401` or `403` (and the Gemini Developer API's `400 API_KEY_INVALID`) is the gateway's own credential being refused. It is now a `502` in the provider's error shape with the code `upstream_credential_rejected` and ledger `error_class` `upstream_auth`, not a relayed `401`. Operators see the surface id in the error details. An OpenAI-family `429 insufficient_quota` and a Bedrock `ServiceQuotaExceededException` are classed `upstream_quota_exhausted`; their responses are unchanged.
- A caller the access point admitted that names an unknown model gets a ledger record (`error_class` `model_not_found`, bounded `model_id`) as well as the 404. A price without a `service_tier` selector no longer matches a record served on `flex` or `priority`, and a positive one-hour cache write needs a one-hour rate: both are `unknown` cost instead of the standard or five-minute rate.
- The `anthropic` provider takes an optional `base_path` for an Anthropic-compatible endpoint served under a path prefix.
- A request carrying the AIPlex token in `Authorization` and a different provider key in `x-api-key` (Claude Code with `ANTHROPIC_API_KEY` set) is still refused, with a message that names the header to remove and says the key reached the gateway in transit; the key value is not logged, stored or put in spans.
- The Go SDK's `Error` carries `TraceID`, and the CLI prints it beside the request ID.
- Usage summaries split managed and reported records by default (`--source`, `source_split`); the dashboard and the `/api/v1/overview` roll-ups count managed records only. `usage summary --by budget` and `--budget` count managed records only, because reported records never draw from a budget.
- Tool `tools/list` exchanges are recorded in the ledger with operation `tools/list` (and no tool name).
- A cache hit on a model with `cache` takes the request-count budget only: request-count budgets draw one, cost and token budgets draw nothing.
- `aiplex apply` converges: each resource is reported as created, updated or unchanged, and `--dry-run` reports the same without writing.
- In-cluster deploys use the Kubernetes API from a small built-in client instead of `kubectl`, and the API's namespaced Role grants only create, patch and delete on the kinds it renders (no reads). Existing deployments need the Helm upgrade in [Upgrading an existing deployment](#upgrading-an-existing-deployment). Objects `kubectl` created keep its field manager until the API takes them over.
- The Helm chart now renders the Gateway (`deploy/helm/aiplex/templates/gateway.yaml`).
- Homebrew distribution is a macOS cask, not a formula. GoReleaser is pinned to v2.20.0.
- A provider's `secret_ref` must start with `aiplex-` when Secret Manager is configured. A reference without the prefix is refused when the provider is saved, with a message that names the rule. Name those secrets `aiplex-...`.
- `GET /metrics` needs `AIPLEX_METRICS_TOKEN` as a bearer token. Without the variable it answers 503, except in development mode on loopback. The public gateway does not route `/metrics`; scrape the `aiplex-api` service inside the cluster.
- `aiplex platform apply` refuses to run when the preflight fails. `--skip-preflight` overrides the check with a warning.
- The console image is unprivileged nginx (`nginxinc/nginx-unprivileged`) that listens on 8080 as uid 101. Rebuild it from `console/Dockerfile` before upgrading the chart; the old `nginx:alpine` image will not start with the new security settings.
- `OTEL_ENDPOINT` is deprecated in favour of `OTEL_EXPORTER_OTLP_ENDPOINT`. It is used only when the standard variable is unset, and a warning is logged.
- The runs routes require a tenant by default. A caller with no tenant and no cross-tenant scope gets 403 `TENANT_REQUIRED`, and an identity that names more than one tenant gets 403 `TENANT_AMBIGUOUS`. Give run readers an `aiplex:tenant:<id>` scope before upgrading, or set `AIPLEX_REQUIRE_TENANT=0` on a single-tenant deployment (it logs a warning at startup). Development mode is unchanged.
- Multipart requests served by an access point or the model gateway are read by one strict parser. An upload outside the subset that curl, the OpenAI Python SDK, requests and Node produce (a `name*` or `boundary*` parameter, a folded header, or a file name containing a backslash or a double quote, for example) is refused with 400.
- A record with 12-hour cache writes priced by an imported catalogue price is now `unknown`, where it was charged at the base cache-write rate; add a `cache_write_12h_tokens` rate to price it.
- The dashboard denials route honours `limit` from 1 to 1000 and refuses any other value with 400; it used to return 50 whatever was asked.
- Go SDK: a malformed resource id is an `InputError` on every call, and the CLI exits with code 2 for it where some commands exited 1. `RunsHealth` and `UsageConfig` fields are pointers, so an absent value can be told from zero or empty. A non-JSON error body's first line (printable characters only, at most 300) is the error message, where it used to be the HTTP status text.
- ClientPlex registrations: a field that promises control the plan cannot deliver is refused when written, and a stored registration carrying it gets no plan (409 naming the field) until it is removed: `allowed_models` in direct mode, and `managed` on a client with no managed configuration (Codex, Gemini CLI, Antigravity direct). Any other field with no effect is accepted and named in a plan warning. `allowed_models` is not enforced by the client configuration; the destination's own model list decides what is served. The `platform` field, which nothing read, is removed: a PUT carrying it is refused, and a stored registration carrying it still reads and plans, so drop it before writing the document back.
- No default client follows a redirect any more: the Go, Python and TypeScript SDK clients, and the CLI's sign-in, token-refresh and dev-token requests. A 301, 302, 303, 307 or 308 from the API is the error `redirect_refused`, naming only the scheme and host it pointed at. The Go and TypeScript clients used to follow, which could carry a token or a device code to the redirect target. If a proxy in front of the API redirects (http to https, for example), point `AIPLEX_URL` at the final address.
- An agent runtime's 401 or 403 on `a2a invoke` is answered as 502 `AGENT_CREDENTIAL_REJECTED` and recorded with the class `upstream_auth`; it used to pass through as the API's own 401 or 403, which read as the caller's token being refused.
- A Bedrock `InvokeModel` response under a model id that names a vendor other than Anthropic is no longer read by the Anthropic parser, whatever its shape. Ids that name no vendor are read as before.
- MCP tool discovery (the deploy engine's and the CLI's) uses the official MCP Go SDK through one package, `pkg/mcpdiscover`. A server that answers only a bare `tools/list` without `initialize` is no longer accepted by discovery. Gateway-side MCP forwarding is unchanged.
- Idempotent operator actions use `singleflight` and a size-capped expiring cache: two identical requests arriving together run the handler once, and the action runs detached from the first caller's cancellation (its deadline still applies), so a client disconnect cannot cause a second execution.
- Run operator actions (redrive, reconcile, cancel, signal, compensate, compact) on an API server without `TAPE_URL` are refused with 503 `TAPE_UNAVAILABLE` and recorded as `failed` in the operator audit trail. They used to answer 202 and do nothing, and compact also marked the run compacted. Development mode refuses them too: there is no simulated success, so `aiplex dev` cannot redrive or cancel a run (it does not pass `TAPE_URL` from your shell). `GET /api/v1/runs/_health` reports `operator_actions_available`, `aiplex runs health` prints it, and the Console disables the action buttons with the reason when it is `false`. The actions' other errors use the AIPlex JSON shape too (400 `BAD_REQUEST`, 502 `TAPE_ERROR`), where they were plain text.
- The dashboard's live `stats` event sends `null` for a figure whose store read failed, where it used to send `0`. The Console then shows the figure from `GET /api/v1/dashboard/stats` instead.
- With agent or user identity federation enabled (`AIPLEX_AGENT_FEDERATION=enabled` or `AIPLEX_USER_FEDERATION=enabled`), a group role binding now matches only if it sets both `provider` and `pool_id`, as it already had to with more than one static identity source. It used to match on the group name alone otherwise, so the same group label from another identity domain could inherit its role. Bindings without both pins are now ignored, and the Console warns about bindings that would be ignored. Federated users use pool `user-federation/<tenant>` and agents `agent-federation/<tenant>`. Explicit grants to a principal and bindings from `AIPLEX_ROLE_BINDINGS_FILE` (which already require both) are unchanged.
- Outbound tool token exchange uses only the credential the identity middleware verified, with its verified expiry. It used to read the `Authorization` or `X-Goog-Iap-Jwt-Assertion` header again, so an ignored header could change what was forwarded. An identity with no verified credential now supplies no subject token.
- The API verifier no longer holds its signing-key cache lock while it fetches a key set, so a slow fetch for an unknown key ID does not delay requests signed with a cached key. Expired keys are still refused and failed fetches still back off for one minute.
- Outside development mode the API always uses the live Kubernetes client: the pod's service account in a cluster, otherwise the current context of `KUBECONFIG` or `~/.kube/config`. It used to fall back to a no-op client whenever `KUBERNETES_SERVICE_HOST` was unset, so a deploy outside a cluster could return 201 with a running instance that did not exist. The API still starts without Kubernetes credentials; a deploy request without them now fails with 500 `DEPLOY_ERROR` and records a failed instance. Development mode keeps the no-op client, even inside a cluster. See `docs/helm-identity-config.md`.
- SQL usage reads (`GET /api/v1/usage/records/{id}`, the list and summary routes, and cost backfill) now exclude records older than `AIPLEX_USAGE_RETENTION` (default 90 days), and feedback reads exclude expired feedback; before, SQLite and PostgreSQL returned them. Expired rows are not deleted. Backfill now refuses an unknown cost and reports success only for a committed update. The in-memory ledger uses `AIPLEX_USAGE_RETENTION` too, where it always kept 90 days.
- Sparse SQL usage filters now run on indexed projections before decoding at most `limit + 1` records. The earlier bounded post-filter scan could hide older matches. Audit free-text searches and filtered Firestore pages still return a `next_cursor` when their scan bound is reached, including on an empty page; keep following the cursor until it is absent. See `docs/persistence-contracts.md`.
- Python and TypeScript SDK clients refuse a resource ID before sending when it is empty, has surrounding whitespace, is over 512 UTF-8 bytes, is `.` or `..`, contains `/`, `\`, NUL or a line break, or contains malformed or nested percent-encoding (an ID such as `a%2Fb`, `%2e%2e` or `100%` was sent and could be rewritten to another path; it is now a `ValueError` or `TypeError`). Subject IDs that need a slash use the overview `id` query parameter, as before.
- The Go, Python and TypeScript pagers stop with an error (`pagination_stalled` in Python and TypeScript) on any cursor they have already visited; they used to catch only a cursor repeated twice in a row. Empty pages that carry a fresh cursor are still followed.
- A failed deploy that recorded a failed instance returns `details.instance_id` with `DEPLOY_ERROR`; the Console links to that instance. Other `DEPLOY_ERROR` answers carry no instance ID.
- `aiplex llm usage -o json` prints `{records, next_cursor}`, where it printed a bare array and dropped the cursor; `--cursor` continues from it. An empty page with a cursor is reported as a scan that stopped early, not as no match.
- The CLI's usage backfill, `llm batches list --all` and the Go SDK's `ListConnectionTools` stop with an error when the server repeats a cursor; `ListConnectionTools` also returns an error, not a partial list, when 20 pages still end with a cursor.
- `aiplex dev --persist` keeps what you changed in the local database across restarts. It used to overwrite the seeded access points, model surfaces, tool connections and prices with defaults on every start. Now only the loopback endpoint fields of the built-in IDs are refreshed, and a stored built-in surface that no longer matches the selected `--provider`, `--model` or wire stops startup with an error and writes nothing to it. The error names the stored and selected values. Keep the same flags, or copy the resource to a custom ID before replacing it. To reset, stop the stack and move or remove `~/.aiplex/dev/aiplex.db` (and its `-wal` and `-shm` files).
- `aiplex dev` removes `AIPLEX_STORAGE_BACKEND`, `AIPLEX_DATABASE_URL` and `AIPLEX_SQLITE_PATH` from the API's environment, so a shell set up for a real database no longer points the unauthenticated local API at it; `--persist` sets its own SQLite path. It also removes `TAPE_URL` and `AIPLEX_RETENTION_ENABLED`, so the local API cannot send operator actions to a Tape your shell points at. A relative `--api-bin` (for example `bin/aiplex-api`) is resolved against your working directory before the API starts.
- `make run-local` honors `HOST` and `PORT` from the environment (defaults `0.0.0.0` and `8080`).
- `make update-price-catalog` without `COMMIT` now pins the upstream LiteLLM head, as its help says; it used to pass AIPlex's own short commit. The build commit variable is now `AIPLEX_BUILD_COMMIT`. `make console-dev` runs `npm run dev`; it called an npm script that does not exist.
- Revision conflicts are classified by code in every client. The Python `AiplexError.is_revision_conflict` and the TypeScript `AiplexError.isRevisionConflict` were true for any 409 and false for a 412; they are now true for `REVISION_CONFLICT` with either status (configuration objects, tenants and alert webhooks answer 412) and for a 412 with no code, and false for other 409 refusals such as `QUOTAPLEX_REQUIRED`, `BUDGET_HAS_CHILDREN` and `ROUTE_IN_USE`. The Go `IsRevisionConflict` now also matches a 412 with no code from a response (it matched only a hand-built error). New in all three: `IsRevisionRequired` / `is_revision_required` / `isRevisionRequired` for 428 `REVISION_REQUIRED` and `PRECONDITION_REQUIRED`; Python `retry_after` and TypeScript `retryAfterMs` from `Retry-After`; the request ID and `X-Aiplex-Error-Code` read from headers when the body has none. `schemas/control-plane/testdata/errors.json` is the shared fixture. The CLI's advice after a conflict follows the verb: `create`, `replace` and a pinned `--expected-revision` no longer say that running the command again applies the change on top of the latest revision.
- Go SDK: `ListAccessPoints` refuses the caller views the API returns to a caller without an operator role (an `InputError` naming `ListVisibleAccessPoints`), as `ListAccessPointsPage` already did; it returned records with an empty specification and revision 0. The Python `list_access_points` and `list_access_points_page` and the TypeScript `listAccessPoints` and `listAccessPointsPage` refuse caller views with the same message instead of a parse error about a missing revision or specification. `aiplex access-points list` shows such a caller the access points that admit it (ID, name, URL), and `-o json` prints those caller views instead of empty records. ID completion for access points uses caller views, so it works for every role. `aiplex list delegations` and `aiplex list denials` take `--limit` (and `--agent` for delegations), and say when the list is as long as the limit, as `aiplex a2a delegations list` does; `list delegations` shows an unfinished delegation's duration as unknown, not `-`. New: `ListPolicyDenialsWithOptions`.
- CLI refusals: every API refusal ends with its request ID and trace ID, not only 5xx answers. A 403 is explained by its code: `TENANT_REQUIRED`, `TENANT_AMBIGUOUS`, `TENANT_MISMATCH`, `TRUST_POLICY_DENIED`, `SHARE_ACCESS_DENIED`, `DIGEST_MISMATCH`, `CALLER_NOT_ALLOWED`, `MODEL_NOT_ALLOWED`, `ACCESS_POINT_REQUIRED`, `OAUTH_AGENT_DENIED` and `PROXIED_DEVELOPMENT_REQUEST` no longer read as a missing role. A write that timed out (any method but GET, HEAD and OPTIONS) says its outcome is unknown and that the API may have carried it out, instead of only "did not answer in time"; the exit code is still 6. A budget exhaustion shows the `Retry-After` the API sent.
- CLI refusals: the remaining published tenant authority codes are explained by code. A 409 `TENANT_CHANGED` used to end with "Nothing was changed."; it now says the tenant's directory changed after admission, that it is not a conflict on your resource, and that it does not show that earlier provider work did not happen, and it names the request's own usage records (`aiplex usage records --request-id <id>` and `--parent-request-id <id>`) to check before starting a new request. 403 `TENANT_SUSPENDED` and `TENANT_NOT_REGISTERED` name an authorized deployment administrator as the recovery (the CLI has no tenant command, and a role does not help), say that `PUT /api/v1/tenants/{id}` replaces the whole specification rather than patching `status`, and say that suspension denies new managed execution, not every read. 503 `TENANT_UNAVAILABLE` and `AUTHORIZATION_UNAVAILABLE` say that current state could not be established, not that a permission was revoked or the data is empty, and that the refusal does not show whether earlier work ran; 503 `TENANT_VIEW_UNAVAILABLE` says the tenant write committed and was not undone, so reload before any further change. `aiplex mcp connections call` and `test` now give tenant and current-access outages the same explanation instead of a plain "retry", and print the request and trace IDs of every gateway 503. Exit codes are unchanged (3, 5 and 1). The Go, Python and TypeScript whoami models now say that `tenancy_mode` is absent when the API could not establish it, which means unknown, not single-tenant. See [the CLI guide](docs/cli.md#tenant-authority-refusals).
- Tool-call errors and attempt receipts: `aiplex mcp connections call` no longer says a tool "may already have completed" for the 503s the API sends only before dispatch (`TOOL_CONFIGURATION_UNAVAILABLE`, `TOOL_EXECUTION_UNAVAILABLE`, `HOOK_POLICY_UNAVAILABLE`, `QUOTA_UNAVAILABLE`); it says they authorize no dispatch and do not show whether an earlier attempt ran, and for `TOOL_CONFIGURATION_UNAVAILABLE` it points at the connection's settings and the caller's delegated grant (`aiplex tool-auth status`). A 503 `CREDENTIAL_UNAVAILABLE` on a call now says the gateway's first try may already have reached the tool, since a retry fetches the credential again. A tool server's JSON-RPC error whose `data` is not an object, or whose `reason` or `rule` is not a string, is reported as the tool's error again, not as "tools/call returned no result". In the Go SDK, `ToolCallError` gains `AttemptID` and unwraps to `*aiplex.Error` only for the gateway's own refusals (those marked with `X-Aiplex-Error-Code`): a tool server's error body and its `X-Request-ID` no longer pose as an AIPlex refusal code or request ID, so `errors.As` with an `*aiplex.Error` target and the `Is*` helpers no longer match a tool server's own error. The CLI shows such an error as the tool server's answer, with exit 1, even when the tool server uses -32003 or a `quota_*` reason (it used to say "refused by budget" or "denied"), keeps printing its attempt lookup, and no longer shows the tool server's request ID as AIPlex's. See [the CLI guide](docs/cli.md#debugging).
- Console tenant edits: **Edit** explains a tenant read it cannot trust for editing (a missing or mismatched `ETag`, an incomplete record, an invalid body) instead of reporting "Check the network connection and API URL". See [tenant authority](docs/tenant-authority.md).
- CLI legacy spellings print a note on stderr and keep working: `aiplex a2a delegate` (now hidden from help) says that it only records reported delegation history and names `aiplex a2a delegations record`; `aiplex resources put` names `resources apply`; and the positional `<file> <revision>` form names `-f` and `--expected-revision` and says that such a revision is pinned. Standard output, including `-o json`, is unchanged. `--revision` on `resources apply` is not deprecated, since most write commands use that flag.
- `aiplex who`: a caller with no `last_seen` reads "not found", not "never", since the API's lookup is bounded; without a ledger, or when tenant-wide usage is withheld from a non-admin, it reads "unknown", and the message no longer says the ledger is not configured when the caller only lacks the admin role. When the usage scan stopped at its bound, a caller with no records in the part scanned shows unknown usage instead of the `0` the API fills in, and the table says its figures are lower bounds. `-o json` is unchanged.
- `aiplex usage` filters: the help for `--user`, `--agent` and `--client` names the principal, the delegated actor and the OAuth client, and says that a workload calling as itself is a principal (found with `--user`, not `--agent`). The filters are unchanged.
- Python and TypeScript SDKs: writing back a price that was read (`put_price(get_price(id).price)`, `putPrice(...)`) no longer drops `provider`, `effective_from`, `effective_until`, `batch`, `image_size`, `image_quality`, `source` or a field the SDK does not know. Before, an edit to one rate removed the price's selectors and effective window, so records could match another price or none. A field the SDK models and you clear stays cleared. `schemas/control-plane/testdata/price_full.json` holds every price field; the Go SDK test checks the API accepts it.
- Docs: an LLM route's `budget` is described as what it is, a warning-only reporting threshold compared with usage reported to `POST /api/v1/llm/usage`; it never refuses a request. The API reference called it a cost and token limit. `aiplex llm routes` still prints it as "Budget: $N/day" (a display label; it does not enforce a limit).
- `aiplex skills record-invocation` takes `--status success|failed` and `--error`, and refuses any other status before sending a request (exit 2). Without `--status` it still sends no status, so the API still records the invocation as success, but it now says so on stderr. Its output no longer says that the agent "invoked" the skill: it says that a reported invocation was recorded, with its ID and status, and that recording does not run the skill or prove that it ran. `-o json` output is unchanged. The Go SDK documents that an empty `RecordSkillInvocationRequest.Status` is recorded as success.
- CLI: writes that send a whole specification now print "Replaced" instead of "Updated" when the resource already existed ("Created" when it did not): `budgets create --update`, `budgets update -f`, `access-points create --update`, `access-points apply`, `llm surfaces add --update`, `identity user-providers apply` and `agents identity bind --replace`. `budgets update` without `-f` still prints "Updated". `-o json` output, flags and command names are unchanged. The help text, conflict hints and guides now say that `--update` and `--replace` replace the whole specification at the current revision and remove fields you do not repeat.
- `aiplex whoami` and the Go, Python and TypeScript SDKs now show what `GET /api/v1/iam/whoami` returns about the delegated actor (`actor_id`, `actor_subject`), the OAuth client (`authorized_party`) and the tenant the request resolved to (`tenant_id`, `home_tenant`, `tenancy_mode`, `deployment_scoped`). The CLI prints Principal (the canonical ID, with the email only as a label), Actor, OAuth client, Tenant, Groups, Roles and Grants on separate lines. A tenant the API did not report shows as unknown. Grants shows only the request's effective scopes, so a delegated actor no longer appears to hold the principal's group grants. `whoami --server -o json|yaml` keeps every field the API returned, and `-o yaml` now uses the JSON field names.
- `aiplex doctor` no longer says "Authenticated" because a token is stored. Its CLI Configuration check names the token's source and says it is not yet verified; for a stored token it adds the expiry recorded in `credentials.json`: a warning with `aiplex login --context <name>` (or a restart of `aiplex dev` for a local API) when it has expired and no refresh token is stored, information that the CLI will try to refresh it when one is, and "expiry unknown" when none is recorded or it cannot be read. "Authenticated" now comes only from the `/api/v1/iam/whoami` check, and the stored token is refreshed once, just before that check, instead of when doctor starts. An empty stored token counts as no token. The expiry inside a `--token` or `AIPLEX_TOKEN` token is not read, and no part of a token is printed. See `docs/cli.md`.
- `aiplex status` and the `aiplex tui` dashboard no longer label usage as "LLM" or round its cost. The 24-hour block is managed usage on every plane, read from the usage ledger summary, and each cost total is printed exactly with its currency and basis; a known USD 0.004 used to show as `$0.00`. A refused summary reads `not visible to your roles` and an unavailable one `unavailable`, never an amount. The delegation count is outside the 24-hour block and says that it counts every recorded delegation, since the API applies no time window to it. "Planes: N active" is now "Planes with instances: N" there and in `aiplex health`, because failed and stopped instances count, and the SkillsPlex instance count is listed. `aiplex status -o json` is unchanged.
- `aiplex a2a delegations list` and `aiplex list delegations` now show `REPORTED BY` in the default table. This is the identity taken from a verified credential, or `unknown` when the record has none. `delegations get` and `delegations record` label the caller, callee and user as reported (`Reported caller`, `Reported callee`, `Reported user`), and the `--caller`, `--callee` and `--user` help says the values are not verified. `a2a shared create`/`publish` help now says that `--delegate` makes a managed invocation of the agent connection and records no delegation history. It also says that `--tool-ref` and `--subagent-ref` are descriptive references that are never called or spawned; `a2a shared get` shows them as declared, not executed. `-o json` output and all flags are unchanged.
- CLI sign-in: the expiry recorded for a stored token, which decides when the CLI refreshes it, is the token's own `exp` claim when it is a JWT, then the `expires_in` the sign-in or refresh returned, and only then 24 hours. Before, every token was recorded as lasting 24 hours, so a one-hour access token (the TTL in `deploy/ory/hydra.yaml`) was not refreshed and commands failed with 401 for the rest of the day. A refresh during a command no longer prints "Credentials stored in ..." to standard output, which broke `-o json` output, and keeps the stored refresh token when the token endpoint does not return a new one. `aiplex login` still prints where it stored the token.
- `aiplex doctor` reports a `current_context` in `config.json` that names no defined context as a failure, with `aiplex config use-context`; it panicked.
- `aiplex agents user-scopes set` now takes `--expected-revision N`. It sends that revision as `If-Match` without reading the grants first, so a list another admin changed since your `get` is refused (exit 5, `412 REVISION_CONFLICT`) and nothing is written. The command no longer silently undoes that admin's change. Without the flag it still reads the current revision and writes at it, but first prints on stderr which grants it removes and adds. It now says "Replaced grants for <principal> (revision N)" (or "Created" when no list was stored) instead of "Updated scopes", and `user-scopes get` shows the revision. `-o json` is unchanged. The Go SDK's `SetUserScopes` doc comment now says it reads the revision itself and replaces whatever list is stored, and points to `SetUserScopesAtRevision` for a write at a revision you read.
- `aiplex agents` (and `list agents`, `get agent`, and the `agents` list of an `aiplex apply` manifest) now says it manages OAuth agent registrations, and its help points to `a2a shared`, `a2a agents`, `a2a connections` and `who agent` for the other things called agents. `aiplex quota balance` help now says it reads one QuotaPlex budget counter by the key `quota inventory budgets` lists, not a saved budget by ID. `docs/naming.md` now defines tenant, home tenant, identity pool, group, funding account, payer, budget, policy budget, OAuth agent registration and shared agent. No command or flag was renamed.
- `aiplex access-points apply -f`, `budgets update -f` and `budgets create --update` send the revision of a record file (the record `get -o yaml` or `-o json` prints) in `If-Match` as it is, instead of reading the current one. A stale file is now refused with exit 5 rather than replacing every change made since it was read. A bare specification is still written at the revision read just before the write. On these commands and on `access-points create --update`, `--expected-revision` pins a revision explicitly. A value that differs from the file's revision is refused with exit 2 before any request. On `budgets update` it needs `-f`, and on `create` a positive value needs `--update`. `budgets create -f` and `budgets update -f` now accept the record form. The human output adds a line naming the expected revision and whether it was pinned or read; `-o json` is unchanged. After a conflict on a pinned revision the CLI no longer advises running the same command again. A conflict on `create --update` is no longer explained as an existing resource.
- CLI: `budgets create`, `budgets update` (`--add/--remove group=…/user=…`), `budgets preview` and `access-points create` take `--group-provider <user-provider-id>`. It qualifies group names and user subjects with that user identity provider's issuer and principal pool, as the API does for users it verifies; before, members from a provider other than your own never matched. An unknown provider fails with exit 4 before anything is written. Without the flag, human output now names the identity provider and pool the members were resolved against.
- Docs: `docs/consumer-cohesion-2026-12-04.md` records what each request stage proves, the consumer gap matrix (what this release fixed in the CLI, SDKs and docs, and what is proposed to the API and Console owners) and the backend handoffs.

### Upgrading an existing deployment

An existing deployment needs steps before the Helm upgrade: the secret, Firestore, backup, DNS, namespace and collector identity changes, among others. Read `docs/gcp-permissions.md`, [Upgrading an existing deployment](docs/gcp-permissions.md#upgrading-an-existing-deployment), and run `terraform plan` (or `aiplex platform apply` without `--yes`) before approving. None of these steps has been exercised against a live project.

- Before enabling agent or user identity federation, add `provider` and `pool_id` to every group role binding that must keep working.
- Drain or reconcile active shared-concurrency quota attempts on the old version, then upgrade every API replica together. Plans written before shared permits recorded their owner can carry zero concurrency demand without `owner_attempt_id`; the new engine refuses to extend or release such a permit and does not infer an owner. Non-shared plans are unaffected. See `docs/quotaplex-core.md`.
- Deployments outside Kubernetes that relied on the no-op client need a kubeconfig, or must stop deploying instances; see `docs/helm-identity-config.md`.
- Usage records older than the retention window stop appearing in SQL reads at upgrade, though they stay in the database until you delete them.

### Documentation, brand and project files

- Code-verified guides under `docs/` (including the observability, harness onboarding and Google Cloud permissions guides), a Docusaurus site that renders them with broken links as errors, a generated CLI reference, API reference pages, the brand system (logo, tokens, icons, architecture diagram), and `CONTRIBUTING.md`, `SECURITY.md`, `CODE_OF_CONDUCT.md` and issue and pull request templates.
- Examples under `examples/`, run by `make examples-test` against `aiplex dev`.
- Release mechanics: GoReleaser builds `aiplex` and `aiplex-api` archives with checksums and a changelog; `install.sh` installs both.
- The API reference states the role each route needs and the code it returns, corrected from a running API: 43 read routes were documented as open to any verified identity and are operator-only, and the 403 code is `ROLE_REQUIRED`. `tools/apidoc-authz-check.py` repeats the check.
- `docs/naming.md` defines the vocabulary (plex, caller, surface, wire, connection) and `docs/project-status.md` holds the inventory of what is implemented and validated; the README carries the summary.

[Unreleased]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.5.3...HEAD
[2.5.3]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.5.2...v2.5.3
[2.5.2]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.5.1...v2.5.2
[2.5.1]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.5.0...v2.5.1
[2.5.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.4.1...v2.5.0
[2.4.1]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.4.0...v2.4.1
[2.4.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.3.3...v2.4.0
[2.3.3]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.3.2...v2.3.3
[2.3.2]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.3.1...v2.3.2
[2.3.1]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.3.0...v2.3.1
[2.3.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.2.0...v2.3.0
[2.2.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.1.0...v2.2.0
[2.1.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v2.0.0...v2.1.0
[2.0.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v1.9.0...v2.0.0
[1.9.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v1.8.0...v1.9.0
[1.8.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v1.6.0...v1.8.0
[1.6.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v1.5.0...v1.6.0
[1.5.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v1.4.0...v1.5.0
[1.4.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v1.3.1...v1.4.0
[1.3.1]: https://github.com/vamsiramakrishnan/aiplex/compare/v1.3.0...v1.3.1
[1.3.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v1.2.1...v1.3.0
[1.2.1]: https://github.com/vamsiramakrishnan/aiplex/compare/v1.2.0...v1.2.1
[1.2.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v1.1.0...v1.2.0
[1.1.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v1.0.1...v1.1.0
[1.0.1]: https://github.com/vamsiramakrishnan/aiplex/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.9.0...v1.0.0
[0.9.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.6.2...v0.7.0
[0.6.2]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.6.1...v0.6.2
[0.6.1]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.3.1...v0.4.0
[0.3.1]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.2.1...v0.3.0
[0.2.1]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/vamsiramakrishnan/aiplex/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/vamsiramakrishnan/aiplex/releases/tag/v0.1.0
