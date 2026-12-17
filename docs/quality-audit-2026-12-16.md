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

These remain after this change (see [high availability](high-availability.md)):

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

1. Bump to Go 1.26 and patch `x/net` and `otel` (6 reachable HTTP/2 vulnerabilities). Then add `govulncheck` as a required check and turn on Dependabot.
2. Add API load shedding and an in-flight gauge, then autoscale on it.
3. Replace `internal/auth/jwks.go` with `golang-jwt` and a keyfunc cache. Consolidate retry, SSE and caching into shared packages.
4. Generate EnvoyLite from typed protos and validate them with `envoy --mode validate`. Fix the connection buffer limit and add an overload manager.
5. Add operator-based mutation testing (`gremlins`), Rego mutation, ClusterFuzzLite, Schemathesis and `oasdiff`.
6. Port `plexlint` to `go/analysis` with SARIF output.
7. Add a shared upstream-fake library and test-size labels. Add `goleak` and `-shuffle=on`.
