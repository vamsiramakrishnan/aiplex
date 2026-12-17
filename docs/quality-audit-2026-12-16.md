# AIPlex quality audit — 16 December 2026

## Scope and method

This audit reviewed the two open pull requests and the whole repository at `7b44e96` (the head of `fix/session-lifecycle`, PR #84). It looked for anti-patterns, code bloat, hand-rolled code where a hardened library exists, gaps against advanced testing practice, and deployment gaps for high availability and concurrency.

Seven independent reviewers each took one dimension:

- **Judgement reviews:** PR #84, PR #83, hand-rolled code and bloat, testing maturity, and deployment/HA/Envoy.
- **Mechanical scans:** a regex and `wc` scan of the Go code, and a scan of CI and the supply chain.

Mechanical tools ran where they could give an answer:

- `golang.org/x/tools/cmd/deadcode`
- `govulncheck`
- OPA 1.23.0 (the version CI pins)
- `helm` 3.16
- `kubeconform` against the Envoy Gateway v1.4.1 CRD schemas, with unknown fields rejected
- Go native fuzzing

Every finding marked **Confirmed** was reproduced before it was written down. **Reported** findings come from code reading and were not reproduced. Where a reviewer was wrong, the correction is in [Corrections](#corrections).

This is not a security assessment or a production qualification. No live provider, cluster or database was used.

## Follow-up status — 17 December 2026

After the audit, this branch was rebased onto the v1.7.0 integration branch (PR #85), which contains PRs #83 and #84. Their findings were fixed here, together with most of the repository-wide findings. This section records what is fixed, what was deliberately not done, and what is still open. The sections after it keep the audit as it was written on 16 December.

**Validation status.** Every item marked Fixed has tests or checks in the repository. CI runs the full suite on every push. None of it has been run against live providers, Secret Manager, Cloud Monitoring, a cluster or a load test, unless a row says otherwise.

### PR #84 — session lifecycle

| Finding | Status | What changed |
| --- | --- | --- |
| Destroy grace uses `time.Now()` directly | Fixed (`36f1600`) | An injectable `SessionClock` with `Now` and `Grace` (default one hour). Tests pin the boundary 1 ns inside, exactly at and 1 ns outside the grace. |
| Duplicated hand-rolled page loop | Fixed (`36f1600`) | One generic `paged` helper, with the same stop condition and wait before every page. |
| One sentinel for about 25 causes | Fixed (`36f1600`) | A typed `SessionError` with seven kinds that carries only the gRPC code, never provider text or secret names. `errors.Is(err, errSessionHistory)` still holds. Reports count failures by kind. |
| `splitVersion` result discarded | Fixed (`36f1600`) | Fails closed with an unexpected-name error. |
| Magic `2 * time.Minute` | Fixed (`36f1600`) | The documented constant `toolSessionExpiryMargin`. |
| CronJob without deadlines, resources or a pod security context | Fixed (`21312b5`) | Adds a starting deadline (300 s), an active deadline (1800 s), resources, a non-root pod security context with the RuntimeDefault seccomp profile, a read-only root filesystem with a `/tmp` emptyDir, and dropped capabilities. `backoffLimit` stays 0, because a retried `--apply` run would spend its destroy budget again. |
| Unmeasured claims in project status | Fixed (`1c6b9ae`) | Labelled as measured against in-memory fakes only. The `rate.NewLimiter(4, 1)` pace is stated as chosen without a recorded basis. |

### PR #83 — voice and Gemini Live

| Finding | Status | What changed |
| --- | --- | --- |
| Release version bumps in a feature PR | No longer applies | The bumps now sit in the v1.7.0 release PR (#85). |
| Browser code with no lint or type check | Fixed (`d6855f1`) | `// @ts-check` with JSDoc types. `make voice-test` runs the audio tests, ESLint and `tsc --noEmit`, pinned to the Console's versions; `.github/workflows/voice.yml` runs it. |
| No read deadlines or ping/pong | Fixed (`f285114`, `1c59fb6`) | A shared WebSocket heartbeat in `pkg/modelapi` sends a ping every 15 s and closes a peer silent for 45 s. Both voice sockets use it, and so does every gateway session relay (Realtime, Responses, Live). A silent client's session settles as a lower bound. The intervals have not been checked against live Google or OpenAI endpoints. |
| Second Gemini Live parser; unguarded `raw[0]` | Fixed (`d2b73f3`, `1c59fb6`) | Gateway metering and the voice CLI share one `LiveServerMessage` decoder, which rejects empty input and `null`. New fuzz target `FuzzLiveServerMessage`. |
| Limits duplicated between Go and JS | Fixed (`1c59fb6`) | The Go constants reach the page in a `<meta>` element, so the `default-src 'none'` CSP is unchanged. A test checks that the page values equal the constants. |
| Wall-clock bounds in WebSocket tests | Fixed (`494bc08`) | The tests wait on events instead. |

### Hand-rolled code and bloat

| Finding | Status | What changed |
| --- | --- | --- |
| EnvoyLite renders Envoy YAML by string concatenation | Fixed (`84e578a`, `c86a0e8`) | Every one of 27 configuration variants is decoded into go-control-plane protos with unknown fields rejected, and every nested typed config is validated. The ingress and egress bootstraps are now built from typed protos and checked before any YAML is written. A CI workflow runs `envoy --mode validate` on every variant. This found and fixed one deprecated `ext_authz` field. The Compose and Envoy Gateway manifests are not Envoy protos and remain templates (40 writes left, from about 170). |
| Hand-written JWT/JWKS verification | Fixed (`c7c7cb3`, `77169f9`, `d1edb4b`) | Signatures and claims are checked by `golang-jwt/v5` with an algorithm allowlist, and keys are decoded with `go-jose/v4`. A key is used only when its type and curve allow exactly the token's algorithm. Concurrent refreshes share one fetch through `singleflight`. A contract test pinned the old behaviour before the switch. Stricter than before: keys carrying private material, RSA keys over 4096 bits, low-order Ed25519 keys and certificates that do not match their key are refused. New fuzz target `FuzzJWKSVerify`. `jwks.go` did not shrink (461 lines against 434): the limits it enforces still need code. |
| Two OIDC discovery implementations | Not done | They try different discovery URLs, match the issuer differently and use different network-safety clients. A shared helper would need a switch for each difference. |
| Two near-identical federation engines | Fixed (`a2a8d24`) | Both call one engine in `pkg/internal/tokencheck`. The public API and every reason string are unchanged. |
| Preset table as Go literals | Not done, deliberately | Each preset needs a Go `derive` function, so moving presets to data would split them and trade compile-time checks for runtime decoding of security-relevant fields. |
| About 12 bespoke TTL caches and 2 hand-rolled single-flights | Mostly fixed (`ecceed8`, `537ec24`, `313c942`) | Three hand-rolled flights now use `x/sync/singleflight`. Six caches moved onto `golang-lru`. Kept, with reasons in the commits: caches bounded by bytes, keyed by version, serving stale results under generation fences, or living for one request. `expirable.LRU` fit no site. The migration exposed two membership bugs, both fixed (`313c942`). |
| At least 5 retry implementations and 2 `Retry-After` parsers | Mostly fixed (`9e2288f`) | `pkg/retry` holds the shared backoff, retry loop, parser and writer. Moved: routing, the SDK, ext_proc, toolexec, fleet, quota admission and six `Retry-After` writers. Kept: the quota outbox's persisted schedule, `providerlimits`' hash-derived jitter, the SQL write-transaction loop (it must never retry a commit whose outcome is unknown) and header pass-through. Quota admission now uses full jitter (0–2×, same mean). |
| About 8 SSE parsers and writers | Mostly fixed (`c129157`, `a9694e9`, `8b16317`, `d8dc289`) | `pkg/sse` is one bounded WHATWG decoder and writer, used by egress usage, MCP streams, A2A, the bridge and the API's stream writers. New fuzz target `FuzzDecoderChunking`. Kept: the byte-exact relay reader in `modelapi` and the byte-preserving hook rewriters. |
| 308 unreachable functions | Partly fixed (`d98490e`) | Unreachable `internal/` functions deleted: 308 → 294 without `-test`, 37 → 29 with it. Unused exported `pkg/` and `sdk/` API is public and was kept; the follow-up report lists it. |
| `internal/cliconfig` shim; unused `pkg/policy` | Fixed (`19e5621`, `1dc7e50`) | Both deleted. A second shim, `internal/harness/fragment`, was found and deleted too (`496c0d9`). |
| `pkg/toolpolicy` overlaps `pkg/accesspolicy` | Open; migration planned | Both define their own CEL helpers, and `any_in` and `tier_at_least` behave differently in each (see new findings). Plan: settle on toolpolicy's stricter behaviour, build its environment from `CELCoreFunctions`, alias the shared types, then migrate `tools.rules` with `aiplex policies migrate`. |
| Very large functions | Partly fixed (`136e89f`, `7509a37`) | `mergeBranchyard` is split into named phases. `executeSharedAgentInvocation` is left: its child execution and settlement path is the least covered and holds dense shared state. `initCmd` is left: 4.6% coverage. |

### Deployment

| Finding | Status | What changed |
| --- | --- | --- |
| No API load shedding or in-flight metric | Fixed (`cc9a49d`, `10648fa`) | A process-wide limit (default 512 in flight, 256 queued for at most 2 s) returns 503 with `Retry-After` and `SERVER_OVERLOADED`. Health, readiness and metrics are exempt. New metrics: `aiplex_http_requests_in_flight`, `_queued`, `_shed_total{reason}` and queue wait. The chart sets the limits under `api.concurrency`. `values-ha.yaml` shows how to autoscale on in-flight requests (opt-in, needs a metrics adapter). Not load-tested. |
| EnvoyLite connection buffers, no overload manager or protocol limits | Fixed (`edd9cd8`) | Listener and cluster buffers are 1 MiB, and the body limit applies only where bodies are buffered. Tested against Envoy 1.40.2: a 3 MiB body passes a 4 MiB limit, and a body over the limit gets 413 without reaching the provider. Envoy enforces the limit in chunks of about 16 KiB, as before. Also adds an overload manager, header limits, rejection of headers with underscores, HTTP/2 limits, keepalive, outlier detection and connect-only retries. |
| Buffered gateway-mode ext_proc responses | Kept, now bounded | That processor is an operator's content inspector. With `STREAMED`, a refusal could not withhold chunks already sent. The limit and the reason are documented. |
| OPA and `aiplex-authz` unscaled; one OTel collector | Fixed (`10648fa`) | Optional HPAs (minimum 2, since both fail closed), with disruption budgets, spread and surge-only rollouts. The collector gets the same past one replica. This also found and fixed missing `service.instance.id` on API pods, which made every replica write the same Cloud Monitoring series (not checked against live Cloud Monitoring). |
| Images referenced by tag; Compose pinned `v1.34-latest` | Fixed (`10648fa`, `fbde48c`) | `image.digest` for api, console, authz, OPA and the collector. The collector is pinned by digest by default. Envoy moved to `v1.40.2` pinned by digest (1.34 is out of support), and a test keeps every reference equal. The raw `deploy/k8s` collector manifest still uses a tag. |
| No `values.schema.json` | Fixed (`10648fa`) | A draft-07 schema, strict where the chart owns the section. A typo such as `api.replcas` now fails to render. |

### Toolchain and supply chain

| Finding | Status | What changed |
| --- | --- | --- |
| Go 1.25; reachable `x/net` and `otel` vulnerabilities | Fixed (`bc0ce17`) | `go 1.26.12`, `x/net` 0.64.0 and `otel` 1.47.0. `govulncheck` reported 56 vulnerabilities on Go 1.25 (48 of them in the standard library); it now reports 0. `go-chi/chi` 5.1.0 has advisories in code we do not call; it is left for Dependabot. |
| No SAST or vulnerability scanning | Fixed (`8a2e550`, `c7d3d2b`, `ed86e0e`, `f780223`, `c8424a2`) | New `security.yml`: `govulncheck`, `gosec` (high severity and confidence; 29 findings reviewed, all false positives, each annotated with its reason), `actionlint`, `hadolint` (the authz image now runs as a non-root user), `cargo-deny` (fixed four crate advisories and removed the unmaintained `chrono`) and kubeconform. kubeconform validates six renders, 242 resources, with no kinds skipped. |
| No dependency update automation | Fixed (`42dabc6`) | Dependabot covers Go, npm, cargo, GitHub Actions, Docker and pip, weekly with grouped updates. |
| Mutable Cloud Build tags | Fixed (`1432841`) | Images are tagged with `$COMMIT_SHA`, and later steps use `tag@digest`. |
| No aggregate required check | Fixed (`49605cd`) | A `required` job needs every ci.yml job, and `actionlint` fails if a job is left out. Branch protection should require `Required checks passed` and `Security checks passed`. |
| CodeQL | Not done | A repository administrator needs to enable default setup; its action is not pinned here. |

### Testing

| Practice | Status | What changed |
| --- | --- | --- |
| Fuzzing | Mostly fixed | 27 Go targets run nightly, and a check keeps the matrix complete. New targets cover Live messages, JWKS verification, `Retry-After`, the SSE decoder, the OpenAI → Anthropic → OpenAI request round trip and ext_proc message sequences (which found a bypass; see new findings). Three `cargo-fuzz` targets for `authz/` run nightly (`a5ca61a`). Not done: ClusterFuzzLite, because its action is not pinned here. |
| Contract testing | Fixed (`d09fd0e`) | `oasdiff` fails a pull request on breaking API changes. Schemathesis runs against `aiplex dev`, with known failures kept in a baseline. It found five real mismatches between the spec and the implementation; they are listed below as open. |
| Mutation testing | Partly fixed (`1afd94f`, `15b3b47`) | Rego mutation runs in CI: 91 mutants, all non-equivalent ones killed, 19 new Rego tests. `gremlins` runs nightly with a ratchet. Baselines are recorded for `pkg/accesspolicy` (56.2%) and `pkg/budgets` (76.8%). `internal/auth` and `pkg/quotaplex` have no baseline yet, and `cargo-mutants` for `authz/` is not finished. |
| Property and model-based testing | Fixed (`f305ee6`, `32a37ae`) | `rapid` properties for access-policy narrowing, and a store-equivalence property over memory, SQLite and Postgres. The equivalence test found that the memory store ordered policy denials differently from SQL and Firestore; that is fixed. |
| GUI testing | Fixed (`b9c7449`, `9048cdd`, `466d336`) | Playwright is pinned. The crawler records a screen → action → screen graph (72 nodes, 58 edges), and edge coverage (31 of 58) is ratcheted. axe found nine serious violation patterns; all are fixed in shared primitives. Visual baselines cover five screens in light and dark. An eight-journey smoke run with axe runs on every pull request. |
| System-under-test harness | Fixed (`fb92576`, `651f6e5`) | `internal/testutil/upstream` provides shared fakes for OpenAI, Anthropic, Gemini, OIDC and MCP, with fault injection and record and replay. `devstack` and 11 test files use them. Test sizes are defined in CONTRIBUTING.md, and a ratchet enforces tags for large tests. |
| Tricorder-style analysis | Fixed (`c97220f`) | `plexlint` runs as `go/analysis` analyzers with suggested fixes and SARIF output, and works under `go vet -vettool`. SARIF is kept as a CI artifact, because no upload action is pinned here. |
| Flakiness and hermeticity | Fixed (`27ee3d4`, `0b34dbd`, `8cfc9a9`) | `goleak` runs in 16 concurrent packages, and CI runs tests with `-shuffle=on`. That exposed one order-dependent test, now fixed. A ratchet caps `time.Now` reads in tests (556). |
| Coverage | Fixed (`0b34dbd`) | CI writes a coverage profile, and pull requests must cover 60% of changed Go lines. It has not yet run in GitHub Actions. |
| Load, soak and chaos | Fixed (`962981d`) | Nightly `vegeta` load runs with thresholds, and four toxiproxy fault profiles. Under faults, usage is recorded as unknown, never zero. Benchmarks are compared with `benchstat` on pull requests, without blocking. Local numbers are in the workflow and are not a performance claim. |

### New findings while fixing

- **ext_proc body bypass (security, fixed in `1b34284`).** A request body that arrived before end of stream got CONTINUE without being evaluated, which bypasses inspection when trailers are skipped. It is now refused with 400. Found by the new `FuzzExtProcProcessSequences`.
- **MCP stream validation (security, fixed in `c129157`).** A server-initiated request hidden after a carriage return inside an SSE comment was accepted. The shared decoder treats a lone CR as a line end, as the specification requires. A regression test covers it.
- **Token proxy dropped its bearer token (fixed in `28ef4ab`).** A client sending `Connection: Authorization` stripped the injected token. The proxy now uses `ReverseProxy.Rewrite`, and it no longer adds `X-Forwarded-*` headers.
- **Every API replica wrote the same metric series (fixed in `10648fa`).** API pods sent no `service.instance.id`.
- **Membership cache (fixed in `313c942`).** A caller that just missed the cache could start a second directory read. After an invalidation, the directory's own error was replaced by a generic "unavailable".
- **Memory store ordering (fixed in `32a37ae`).** `ListPolicyDenials` ordered results differently from SQL and Firestore.
- **Deprecated `ext_authz` field (fixed in `84e578a`).** The ingress used `http_service.authorization_request.allowed_headers`. It now uses `allowed_headers`.
- **Policy helpers disagree (open).** `any_in` compares by strict CEL equality in `toolpolicy` but by string form in `accesspolicy`, so `1` equals `"1"` only in the latter. `tier_at_least` with an invalid tier is an error in one and `false` in the other.
- **API responses that do not match the OpenAPI spec (four open, recorded in the Schemathesis baseline):**
  - Cost items carry `amount_decimal` and `gross_amount_decimal`, which the spec did not allow (fixed: the generator now publishes both derived fields, and `tools/contracts/oasdiff-ignore.txt` records why the `oasdiff` gate accepts them).
  - A cost with basis `unknown` omits the required `scale`.
  - Two list endpoints return a bare array when no cursor is given.
  - `GET mcp/connections/{id}` returns extra properties.
  - `simulate` returns 503 when quota is off in development mode.

### Still open

- The `toolpolicy` and `accesspolicy` migration, and the two policy-helper differences above.
- The four remaining spec mismatches above.
- Mutation baselines for `internal/auth` and `pkg/quotaplex`, and `cargo-mutants` for `authz/`.
- ClusterFuzzLite and CodeQL, which need actions or settings this repository does not have.
- Splitting `executeSharedAgentInvocation` and `initCmd`, and the remaining unused exported API.
- A clock injected into `JWKSVerifier` (`jwt.WithTimeFunc`), to remove its tests' wall-clock reads.
- The raw `deploy/k8s` collector manifest still uses a tag, and `ci.yml` pulls `aiplex-ci-tools:latest`.
- The new contract, load, Console and coverage workflows have only been run locally.

## Confirmed defects fixed in this change

| # | Defect | Evidence | Fix |
| --- | --- | --- | --- |
| 1 | **The OPA ext_authz policy denied every token.** `io.jwt.decode_verify` was given the key set under `"jwks"`, which is not a constraint it accepts. The builtin errors, `verified_token` is undefined, and `allow` is false. All 25 Rego tests stub `verified_token`, so none exercised the real call. | `opa eval --strict-builtin-errors`: `unknown token validation constraint: jwks`. With the chart's rendered policy and data and a real RS256 token: the old policy denies, the fixed policy allows. | `"cert": jwks` in all three copies. Six tests now sign real tokens: valid, wrong issuer, wrong audience, expired, foreign key, missing JWKS. Reverting the fix fails one of them. |
| 2 | **The Helm chart gave OPA no key set at all.** The policy reads `data.aiplex.{issuer,audience,jwks}` and nothing in the chart supplied them. OPA also had no probes, no disruption budget, and no restart when its files changed. | Code reading and a render. | `opa.jwt` values feed an `opa-data` ConfigMap. Render fails if OPA enforces gateway policies without a key set. Readiness uses `/health?plugins`. Added a PDB, spread, surge-only rollouts and a checksum annotation. |
| 3 | **`values-prod.yaml` could not render.** A bare `global:` key with only commented children is null in YAML, which erases the chart's globals, so `otel-collector.yaml` dereferences nil. | Rendering the base chart with the prod overlay fails on `main`. | `global:` commented out, with a warning. |
| 4 | **CI's `helm lint` checks no templates.** Without `helm dependency build` (the Ory subcharts), lint skips rendering. A template containing `{{ fail "boom" }}` lints clean. | Reproduced with helm 3.16. | New `tools/check-chart-overlays.py` renders every overlay offline and asserts the HA path. It runs in the `helm` CI job. |
| 5 | **Multi-replica API on per-pod state.** A fixed `api.replicas > 1` (without `availability`) and a store resolving to `memory` or `sqlite` gives each pod its own quota, reservations and replay state. The existing guard only ran with `availability` or `autoscaling`. | Code reading of `server_storage.go` plus a render. With the defaults, `auto` resolves to Firestore because `GCP_PROJECT` is set, so the default install was **not** affected. | The chart resolves `auto` the way the server does and refuses per-pod stores for any multi-replica API. |
| 6 | **Istio VirtualService cut streams and replayed metered calls.** `timeout: 30s` killed model streams. `retryOn: gateway-error,…,unavailable` retried POSTs that may already have reached a provider. `maxRequestsPerConnection: 10` and `maxConnections: 100` capped each calling proxy at 100 concurrent streams. | Code reading of `deploy/k8s/mesh/traffic-management.yaml`. | No route timeout. Retries only on `connect-failure,refused-stream`. 4096 connections, with no per-connection request cap. |
| 7 | **Envoy Gateway rate limit was keyed on a client-settable header.** `x-jwt-sub` is set by ext_authz but was never stripped at the listener. `pkg/envoylite` strips it; the Helm path did not. A caller could choose its own bucket on routes without ext_authz. The limits were also hard-coded. | Code reading. The feature is opt-in (`envoyGatewayPolicies: false` by default). | `ClientTrafficPolicy` removes identity headers with `earlyRequestHeaders`, and the rules are configurable. Schema-validated, not run against a live Envoy Gateway. |
| 8 | **Envoy Gateway streams were bounded by Envoy's 15s route default.** The GKE path sets 1h; the Envoy Gateway path set nothing. | Reported from Envoy defaults. Not reproduced on a live gateway. | `BackendTrafficPolicy` sets `requestTimeout: 3600s`, least-request balancing, safe-only retries and passive outlier detection. |
| 9 | **The ext_proc gRPC server had no keepalive policy or connection age.** gRPC's default 5-minute minimum ping interval answers Envoy `connection_keepalive` pings with `GOAWAY too_many_pings`. Without `MaxConnectionAge`, scale-out never rebalances Envoy's long-lived connections. | Code reading of `cmd/aiplex-egress-extproc/main.go`. | Flags and env for keepalive, minimum ping time, max streams and connection age, with tests. |
| 10 | **The Postgres pool was hard-coded** (25 per replica) and not checked against `maxReplicas`. | Code reading of `sqlstore/store.go`. | `AIPLEX_DB_*` settings and `ConnMaxIdleTime`. `api.storage.pool` in Helm, with an 80%-of-`max_connections` guard. |
| 11 | **Reachable vulnerabilities.** `govulncheck` finds 10 reachable vulnerabilities in 4 modules. | `govulncheck ./...` | Bumped `grpc` to 1.83.2 (server panic on a missing `:authority`, reachable from the ext_proc server) and `pgx` to 5.9.2. The `golang.org/x/net` (6 vulnerabilities) and `otel` fixes need Go 1.26 and are left for a toolchain PR. |
| 12 | **Gaps in the fuzz matrix.** `FuzzQuotaSettlementHistory` was declared but never scheduled, and nothing detected that. | `tools/check-fuzz-matrix.py` | Scheduled. The check runs in the lint job. Nightly fuzzing keeps its corpus across runs. |

The new SSE fuzz targets (`FuzzSSEUsageChunking` and `FuzzSSEFrameReader`) found no defects in about 2.2 million executions. To show they can find one, a planted CR/LF-across-chunks bug in `SSEUsageAccumulator.Feed` was caught in about 1 second.

## Anti-patterns in the open pull requests

### PR #84 — Recover missed OAuth cleanup and expire abandoned tool secrets

The PR fails closed throughout. It ties two new mutations in `mutate.py` to named tests, and separates the operator identity from the gateway's. Remaining anti-patterns:

| Severity | Where | Anti-pattern | Suggested fix |
| --- | --- | --- | --- |
| Medium | `internal/secrets/reconcile.go:171,180,293,312`; `ephemeral.go:20` | The one-hour destroy grace uses `time.Now()` directly. Tests offset from the real clock, so the exact grace boundary cannot be tested. `toolauth.Runtime` already has an injectable clock. | Inject `now func() time.Time` and a `Grace` duration. |
| Medium | `reconcile.go:128–150, 192–215` | The same hand-rolled page loop appears twice and reaches into `PageInfo()` internals. | A generic `paged` helper. |
| Medium | `reconcile.go:117–334` | One sentinel (`errSessionHistory`) covers about 25 causes. Operators cannot tell an RPC failure from an ambiguous history. | Typed, wrapped error kinds, still redacted at the CLI. |
| Medium | `templates/session-reconciliation.yaml` | The CronJob has no `startingDeadlineSeconds` or `activeDeadlineSeconds`. Under `concurrencyPolicy: Forbid`, a hung `--apply` run blocks every later run. Also missing: resources, pod-level `securityContext` and a `/tmp` volume. | Add them as values with safe defaults. |
| Low | `reconcile.go:228,292` | Discards `splitVersion`'s error and `ok`. | Enforce the invariant. |
| Low | `ephemeral.go:27` | A magic `2 * time.Minute`, repeated in a test. | A named constant. |
| Low | `docs/project-status.md` | "100 refresh attempts made no provider exchanges" measures an in-memory fake. The `rate.NewLimiter(4,1)` rate has no recorded basis. | Label both as unmeasured against Secret Manager. |

The date changes in the test diffs are not time-bomb fixes. They replace a real Entra tenant GUID with a placeholder.

### PR #83 — Voice dictation and Gemini Live

The local server is well hardened:

- It binds loopback only, checks the exact `Host` header and a single exact `Origin`, and requires a per-run key sent as a WebSocket subprotocol.
- The CSP is `default-src 'none'`.
- Both peers have read limits, and buffers are bounded.

Remaining anti-patterns:

| Severity | Where | Anti-pattern | Suggested fix |
| --- | --- | --- | --- |
| Medium | `Chart.yaml`, `console/package.json` | Release version bumps inside a feature PR. The feature cannot be reverted or backported on its own. | Bump in a release PR, or derive from the tag. |
| Medium | `cmd/aiplex-cli/voice/*.js` | About 480 lines of browser code (microphone, WebSocket, key handling) with no lint or type check. `tools/voice/audio.test.mjs` has no `make` target. | Extend the Console ESLint config, add `// @ts-check`, and add `make voice-test`. |
| Medium | `voice_session.go:27–48, 115–188` | No read deadlines, ping/pong or pong handler on either socket. A half-open peer is noticed only by a 2-minute application timer, while an upstream session holds quota. | Rolling read deadlines and a ping ticker, shared with `pkg/modelapi/websocket.go`. |
| Medium | `voice_wire.go:50–175` | A second parser for Gemini Live server messages, separate from `pkg/modelapi/live.go`. Schema drift could make metering and the UI disagree. It also uses an unguarded `raw[0]` index. | One shared envelope type. |
| Low | Go and JS | Timeouts and sizes are duplicated across languages, and are already 3s apart. | Serve the limits from Go. |
| Low | `pkg/modelapi/websocket_test.go` | Wall-clock bounds in tests. | Event-driven waits. |

## Hand-rolled code and bloat

Ranked by risk reduced and lines removable. Line estimates are the reviewer's and were not checked function by function.

| Finding | Evidence | Hardened replacement | Est. lines |
| --- | --- | --- | --- |
| EnvoyLite renders Envoy YAML with about 170 `WriteString`/`Fprintf` calls (`pkg/envoylite`, 1,620 lines), although `go-control-plane` is already a dependency. No schema check is possible. | `grep` | Build typed bootstrap protos, emit with `protojson`, and run `envoy --mode validate` in CI. | 500–900 |
| JWT/JWKS verification hand-written in `internal/auth/jwks.go` (434 lines): RSA/EC key construction, `ecdsa.Verify` with manual `big.Int` splitting, its own refresh coalescing. `golang-jwt/v5` is already used in four other packages. | Code reading | `golang-jwt` parser with an algorithm allowlist, plus a keyfunc cache (`singleflight` and an expirable LRU). OIDC discovery is also hand-written in two places. | 250–300 |
| Two near-identical federation engines: `userfederation/verify.go` and `agentfederation/verify.go`, each with an `Evaluate` of about 270 lines. A 296-line preset table is written as Go literals. | `diff` | A shared generic engine; presets as embedded data. | 600–900 |
| About 12 bespoke TTL caches and 2 hand-rolled single-flights. 40 files combine a mutex, a string-keyed map and `time.Time`. `golang-lru/v2` is used in only 3 files. | `grep` | `lru/v2/expirable` and `x/sync/singleflight`. | 800–1,500 |
| At least 5 retry/backoff implementations and 2 `Retry-After` parsers (`routing/timing.go`, `toolexec/retry.go`, `providerlimits/gate.go`, `quotaplex/outbox.go`, `connections/delegated_oauth.go`). | `grep` | One `pkg/retry` package, or `cenkalti/backoff/v5`. | 300–500 |
| About 8 SSE parsers and writers (`modelapi`, `hooks`, `egresscallout`, `a2aprotocol`, `bridge`, `devstack`). | `grep` | One bounded `pkg/sse` reader and writer. The new fuzz oracles carry over to it. | 400–600 |
| 308 functions unreachable from any `main`. Top packages: `modelapi` 36, `internal/api` 29, `governance` 27, `hygiene` 18. Some are public API used only by tests or importers. | `deadcode ./...` | Review per package. | 3,000–5,000 (suspected) |
| `internal/cliconfig` is a 28-line re-export shim. `pkg/policy` has no importers. `pkg/toolpolicy` overlaps `pkg/accesspolicy`; confirm before merging. | `grep` | Delete the shim and the dead package; plan the migration. | 600–800 |
| 45 production files are over 1,000 lines. The largest functions are `executeSharedAgentInvocation` (724 lines), `mergeBranchyard` (458) and `initCmd` (432). | `wc`, AST | Split by phase. | — |

Things that are **not** problems:

- HTTP clients nearly always set timeouts (3 of 30 production sites do not).
- Configuration goes through `go-envconfig`.
- Rate limiting uses `x/time/rate`.
- `quotaplex`'s credit math is domain logic, not a reinvented limiter.
- There are 0 TODO/FIXME markers and 1 `nolint`.

## Testing maturity against advanced practice

| Practice | What exists | Gap | Recommendation |
| --- | --- | --- | --- |
| **Fuzzing** | 21 targets, all nightly at 60s each, several with differential oracles (`*Parity`, `*Differential`). | Seeds only on PRs. Until this change: no corpus persistence and nothing checking the matrix was complete. Not fuzzed: provider wire translation beyond Vertex, JWT claims, MCP decoding, ext_proc message handling, access-policy decoding, `/ap/{id}` routing, and Rust `authz/`. No OSS-Fuzz or ClusterFuzzLite. | ClusterFuzzLite in PR (code-change) mode plus a batch run. Next targets: the bridge round-trip (`openai→anthropic→openai`) and `extproc.Server.Process` with a fake stream. `cargo-fuzz` for `authz/`. |
| **Contract-driven testing** | A generated `openapi.json` checked in CI. Each SDK checks the contract. `cross_client.py`. 119 provider usage fixtures. Behaviour contracts bound to tests. | No consumer-driven contracts. No spec-driven conformance against a running server. No breaking-change gate. Provider fixtures are hand-curated with no drift detection. | Schemathesis stateful runs against `aiplex dev`, `oasdiff` on PRs, and a scheduled re-record-and-diff of provider fixtures. |
| **Mutation testing** | `mutate.py`: 19 curated mutants, each tied to a named test. | Not operator-based. No score. A small fraction of packages. Rego, Rust and TypeScript are not covered. Finding 1 above is exactly what operator mutation of the Rego would have caught. | `gremlins` nightly on `quotaplex`, `accesspolicy`, `budgets` and `internal/auth`, with a ratcheted score. `cargo-mutants` for `authz/`. Keep `mutate.py` as the curated set. |
| **Property and model-based testing** | Stateright models for quota, breaker and provider gate, replayed against Go histories. Deterministic simulation with replay. | No `rapid`/`testing/quick`. Access-policy narrowing monotonicity and store equivalence (memory, SQLite, Postgres) are not stated as properties. | `pgregory.net/rapid` stateful tests for both. |
| **GUI testing (GUITAR-style)** | 77 vitest files, a design-system rule test, and a nightly Playwright depth-3 crawler. | No event-flow graph or coverage, no accessibility (axe) checks, no visual baselines. Playwright is not a pinned dependency. Nothing runs on PRs. | Emit a screen→action→screen graph from `crawl.mjs` and report edge coverage. Add `@axe-core/playwright` and `toHaveScreenshot`. Run a smoke subset on PRs. |
| **System under test (SUT) harness** | `tests/e2e` starts the real binaries against mock upstreams. `aiplex dev` and `devstack` provide a hermetic stack. | Fakes are per-test (`httptest.NewServer` in 291 files). No shared provider-fake library. No small/medium/large test taxonomy. | `internal/testutil/upstream` with record-and-replay fakes for OpenAI, Anthropic, Gemini, OAuth and MCP, reused by `devstack`. Size labels enforced by `tools/hygiene`. |
| **Tricorder-style analysis** | `go vet`, golangci-lint (`staticcheck`, `unused`, `ineffassign`), PR-only `gocyclo`/`funlen`/`errcheck` on new code, `plexlint` domain rules with a problem matcher, and the `hygiene` ratchet. | `plexlint` is built on `go/parser` and is not a `go/analysis` analyzer, so it cannot compose with `go vet -vettool` or offer suggested fixes. No SARIF upload. No `govulncheck`, `gosec`, CodeQL, `cargo-deny` or dependency automation. | Port `plexlint` to `analysis.Analyzer` with `SuggestedFixes`. Upload SARIF. Add `govulncheck` once the Go 1.26 bump lands, and `errorlint`, `bodyclose`, `contextcheck` and `noctx` on new code. |
| **Flakiness and hermeticity** | `time.Sleep` in tests is ratcheted to zero. `-race` runs on the main jobs. | No `-shuffle=on` or `goleak`. 515 `time.Now()` calls in tests. 40 `t.Parallel()` calls across 1,037 test files. | `-shuffle=on` with the seed printed, `goleak.VerifyTestMain` for the concurrent packages, and ratchets for `time.Now()` in tests. |
| **Coverage** | `make test-coverage` locally. | Not measured or gated in CI. No differential coverage. | `-coverprofile` with patch-coverage gating, and `go build -cover` for e2e binaries. |
| **Load, soak and chaos** | `make perf` (manual, 4,000 principals) and `make resilience`. | No open-loop load or soak in CI. No fault injection at the Envoy layer. No benchmark history. | Nightly `k6`/`vegeta` against SLO thresholds. Envoy `fault` filter and `toxiproxy` profiles in the `envoy-ingress` job. `benchstat` history. |

## Supply chain and CI

Already strong:

- All 99 action references are pinned to a full SHA.
- Top-level `permissions` are least privilege.
- Dockerfiles use distroless, non-root images pinned by digest.
- Releases carry SBOMs, cosign signatures and provenance attestations.

Gaps:

- No dependency update automation (Dependabot or Renovate), so the pins go stale silently.
- No SAST or vulnerability scanning: `govulncheck`, CodeQL, `gosec`, Trivy, `hadolint`, `actionlint` and `cargo-deny` are all absent.
- `deploy/cloudbuild/cloudbuild.yaml` uses mutable image tags.
- No aggregate "required checks" job.
- No `kubeconform` run on rendered manifests.

## Deployment gaps still open

As written on 16 December; see [Follow-up status](#follow-up-status--17-december-2026) for what has since been fixed, and [high availability](high-availability.md):

- **No API load shedding.** There is no process-wide in-flight limit or adaptive concurrency, and no in-flight metric to autoscale on.
- **EnvoyLite connection buffers.** The generator sets `per_connection_buffer_limit_bytes` to the full body limit (8 MiB × every connection). It configures no overload manager, HTTP/2 limits, `max_request_headers_kb` or cluster outlier detection.
- **Buffered gateway-mode ext_proc.** The default response mode is `BUFFERED`, which holds whole streams in memory.
- **Unscaled authz workloads.** OPA and `aiplex-authz` have no HPA. The OTel collector defaults to one replica.
- **Image references.** API, authz and Console images are referenced by tag, not digest. The Compose output pins `envoyproxy/envoy:v1.34-latest`.
- **No schema for chart values.** There is no `values.schema.json`.

## Corrections

The reviewers overreached in three places. The record:

- "The default chart runs two replicas on memory storage." Not with default values: `global.projectId` is set, so `auto` resolves to Firestore. The risk is real only with an explicit per-pod store or an empty project, and that is what the new guard covers.
- "The raw OPA PDB selects nothing." The raw manifests use `app: opa-ext-authz` on both the PDB and the Deployment. The mismatch exists only between the raw manifests and the Helm chart, which are separate install paths.
- "The Envoy Gateway SecurityPolicy has a duplicated `extAuth`." It does not. The render is valid against the CRD schema.

## Roadmap

As written on 16 December. Items 1 to 4, 6 and 7 are done, and most of 5; see [Follow-up status](#follow-up-status--17-december-2026) for the rest.

1. Bump to Go 1.26 and patch `x/net` and `otel` (6 reachable HTTP/2 vulnerabilities). Then add `govulncheck` as a required check and turn on Dependabot.
2. Add API load shedding and an in-flight gauge, then autoscale on it.
3. Replace `internal/auth/jwks.go` with `golang-jwt` and a keyfunc cache. Consolidate retry, SSE and caching into shared packages.
4. Generate EnvoyLite from typed protos and validate them with `envoy --mode validate`. Fix the connection buffer limit and add an overload manager.
5. Add operator-based mutation testing (`gremlins`), Rego mutation, ClusterFuzzLite, Schemathesis and `oasdiff`.
6. Port `plexlint` to `go/analysis` with SARIF output.
7. Add a shared upstream-fake library and test-size labels. Add `goleak` and `-shuffle=on`.
