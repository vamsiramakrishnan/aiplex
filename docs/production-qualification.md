# Production qualification

The implementation has repeatable mechanism tests, a real-emulator CI lane and a
local billing-evidence comparator. None of these supplies provider credentials,
provisions a cloud project, certifies native billing equivalence or grants a
provider throughput reservation. Qualify the exact deployment/profile combination
before enabling hard limits.

Run `make behavior` to verify the [behavior contracts](behavior-contracts.md)
across runtime packages on Linux. Run `make mutate` to check that deliberate
regressions fail the designated assertions. Use
`bash tools/qualification/version-skew.sh` for persistent upgrade and rollback
journeys from v2.2.0, v1.6.0 and v1.5.0. Its mixed-version checks use the original feature set.

## Measure gateway work

Measure admission independently from the provider. A successful lookup still
needs a current policy decision. A faster parser must preserve every byte of
the stream and the same settlement decision after a disconnect.

```bash
GOMAXPROCS=2 go test -run '^$' -bench '^(BenchmarkQuotaScheduledFlow|BenchmarkQuotaHostPrepareReplay)$' -benchmem -count=3 -benchtime=500ms ./internal/api ./internal/apiserver
GOMAXPROCS=2 go test -run '^$' -bench '^(BenchmarkSSEFraming|BenchmarkSSEGateway)$' -benchmem -count=5 -benchtime=400ms ./pkg/modelapi
```

These are local medians on Linux amd64 with Go 1.26.12. The comparison
uses identical benchmark inputs on the integrated voice and session cleanup
branches before and after the gateway changes. Each stream has 256 deltas.
The figures measure heap allocation per operation. They cannot predict
service latency, provider throughput or production replica count.

| Operation | Bytes before | Bytes after | Allocations before | Allocations after |
| --- | ---: | ---: | ---: | ---: |
| Prepare a replay with 64 accounts | 110,481 | 33,343 | 1,169 | 225 |
| Select a scheduled flow among 1,024 routes | 216 | 0 | 5 | 0 |
| Frame one stream | 123,009 | 33,040 | 771 | 4 |
| Chat stream with enforced controls | 2,142,946 | 1,519,175 | 51,001 | 40,133 |
| Gemini stream with enforced controls | 2,129,833 | 1,525,403 | 47,239 | 37,448 |

The gateway retains one private control projection per tenant and one
route index per scheduler pool. Stream scratch storage belongs to a reader.
Use the upstream duration and observed concurrency to measure total memory
with representative frame sizes, slow readers and cancellations.

### Calls that share one budget

A tenant-wide budget, or a tenant-wide limit on open calls, is one record that every
call changes: before it is sent, and again when it is booked. On PostgreSQL the calls
lock that record for the length of one commit. A replica puts the calls that wait for
the same record into one transaction, at most 64 of them, so a higher rate means larger
transactions and not a longer queue. What limits the rate is the time of a commit and
the round trip to the database. The number of callers does not matter.

Before a call is sent there are two transactions: one reserves the budget, one claims the
right to send the call. They are apart on purpose. If a replica stops between them, the
call was certainly not sent, and its reservation is released. After a single one nobody
could tell, and the reservation would have to stay.

`loadtest quota` measures this on your own database. It needs no API and no provider.
It starts calls at a fixed average rate through several connection pools, one for each
replica, in a schema that it removes afterwards. It fails if budget stays held or a
booking is missing.

```bash
go build -o bin/loadtest ./tools/loadtest
AIPLEX_LOADTEST_DATABASE_URL='postgres://...' bin/loadtest quota -rate 33 -duration 30s -replicas 4
```

Measured on 2026-12-24, 8 seconds per rate. All calls ran, and all were booked by the
replica that sent them.

| Calls per second | Added before the call (p50 / p95 / p99) | Booking after the call (p50 / p95 / p99) |
| ---: | --- | --- |
| 33 | 17 / 31 / 48 ms | 14 / 31 / 46 ms |
| 100 | 43 / 84 / 103 ms | 38 / 75 / 95 ms |
| 200 | 82 / 164 / 237 ms | 78 / 163 / 224 ms |

For comparison, 2.2.0 under the same load. At 8 calls per second it ran all calls and
added 68 / 346 / 438 ms. At 33 calls per second it ran 197 of 264 and added 3.6 / 7.7 /
8.0 s. 49 of the 197 could not be booked when they ended, and 3 of these never were.

The calls took 1.5 seconds on average. They came from 500 callers through four replicas
and drew from one tenant budget, one budget per caller and one tenant-wide limit on open
calls. PostgreSQL 16.16 ran on two cores of a 4-core container and the replicas on the
other two. A proxy added 1 ms to every round trip, and every commit was delayed by 2 ms,
because a local disk confirms a commit faster than a managed database does.

A [fair scheduler](quotaplex-integration.md#membership-configuration-and-administration-mechanisms)
carries much less, because every call of a pool also changes the queue of that pool. The
same setup with `-scheduler`:

| Calls per second | Calls that ran | Added before the call (p50 / p95 / p99) |
| ---: | ---: | --- |
| 4 | 32 of 32 | 71 / 256 / 285 ms |
| 8 | 64 of 64 | 143 / 310 / 432 ms |
| 16 | 103 of 128 | 1.2 / 3.2 / 3.7 s |

The other 25 calls were refused with `QUOTA_BUSY`.

These figures show how the added time grows with the rate. They are not a capacity claim
for another database. In production, two [metrics](observability.md) show that the
database does not keep up: `aiplex_quota_unavailable_errors_total` with the reason
`serialization_conflict` counts the calls refused with `QUOTA_BUSY`, and
`aiplex_quota_settlement_backlog` the bookings that wait.

To compare two versions of the code, run the benchmark of two pools that compete for one
budget. It needs `AIPLEX_TEST_POSTGRES_DSN`, the URL of a **disposable local** database.
Check its admitted requests per second and its exhausted retries together: an error that
is returned quickly makes the time per attempt look better.

```bash
GOMAXPROCS=2 go test ./internal/registry/sqlstore -run '^TestPostgresQuotaSharedBudget$' -bench '^BenchmarkPostgresSharedQuotaAdmission$' -benchmem -benchtime=400x -count=3
```

## Enterprise acceptance

Start with `bash tools/qualify_enterprise_agy.sh --plan` to list the cases without
starting any services. Run `go mod download` once to populate the module cache.
Then run `make qualify` on an idle machine with Go 1.26.12+ and Python 3.10+.
This command always selects local mode, ignores inherited provider, target and
proxy settings, and disables Go downloads. It does not need cloud credentials.

| Local evidence | What must hold |
| --- | --- |
| Client journeys | Connect and undo client settings, exercise the installed CLI with a model, a tool and a delegated agent, inspect the resulting usage, and preserve saved edits after a restart. |
| Signed identities | The API verifies locally issued identities. Alice and Bob share engineering. Carol uses sales. Claim overrides in request headers have no effect. A peer or the same subject in a second tenant cannot retrieve Alice's record. Missing membership refuses dispatch. |
| Group budget and restart | Two requests spend the two engineering slots. Sales still has one of two available. An exhausted caller gets 429 before and after API replacement. The provider journal stays at three calls. SQLite retains record IDs, attempt IDs, the budget window and balances. |
| Routing | A final quota denial stops by default. A separate explicit policy permits spillover from the included pool to a metered surface. The provider failure drill checks recovery and actual upstream attempts. |
| Attribution and reconciliation | Three successful mock calls produce 42 tokens, USD 0.003000 gross and USD 0.002600 net under a fixture tariff. A fourth request is refused. Its usage stays unknown. An independent fixture statement matches all three settled attempts. A one-millionth USD difference must fail. |
| Other invariants | Delegated OAuth isolation, token refresh and revocation, six inspection formats, disconnect handling, 20,000 bulk adjustments and concurrent SQLite writers remain covered. |
| Performance | The original in-memory test requires admission, settlement and the full operation each to stay below 5 ms at p99 for 4,000 principals. It also holds 4,000 permits concurrently. Use `make perf` to isolate it. |

The runner rejects skipped, missing and duplicate required tests. A failed
latency check still allows functional checks to run and fails the overall run.
The local report identifies mock evidence. A passing run establishes behavior
with the fixture issuer, price book and provider responses only.

### Check the binary that will ship

```sh
make certify BINARY=/absolute/path/to/extracted/aiplex
bash tools/qualify_enterprise_agy.sh --artifact /absolute/path/to/extracted/aiplex --repeat 3
```

The same executable runs the CLI and `aiplex serve`. Go builds the test driver.
The driver does not rebuild the application or accept a second source checkout.
The report records the executable SHA-256 and checks it again after the run.
Each repetition starts fresh stacks. Any failure fails the command, even if a
later attempt passes. The artifact check covers the HTTP scenarios. Storage
unit tests and the in-memory timing measurement run separately.

The PR snapshot uses the extracted Linux amd64 archive. The release workflow
tests the installed archive after GoReleaser creates its draft, before the
remaining release steps. This check cannot prevent uploads that already occurred.
The scheduled job retains timing and repeated-run summaries for 14 days.

### Compare clients

With the Python SDK dependencies installed, a built TypeScript SDK and Node 22,
run `make cross-client BINARY=/absolute/path/to/aiplex`. A private development
stack issues two signed identities. Python creates a shared one-request budget.
HTTP returns 200 then 429 with zero upstream attempts on the second call. CLI,
Python and TypeScript must agree on both usage records and the final balance.
A stale revision cannot overwrite the budget.

The separate Playwright `enterprise` flow runs with `QUOTA_TARIFF=1`. It compares
each displayed balance, request ID, token count and settled charge to the CLI
and mock response. The caller can open their own record. Searching by the
administrator's exact request ID yields no rows and direct lookup returns 404.

### Live acceptance

Run these phases in order against one identified, isolated staging deployment.
Get separate approval for the phases that send paid traffic or restart the API.
Each phase is bounded and stops at its first unexpected answer. Reports carry
identifiers, counts and reason codes. They never carry a token, a prompt or a
response body.

Prepare the deployment once:

- Two callers from the deployment's identity provider, in one tenant, with
  verified group membership. Keep their short-lived tokens in files.
- One access point with one priced model surface, and the model and surface
  grants for both callers. A role binding on their shared group gives both at
  once. With identity federation on, or more than one identity source, a
  binding that does not name the issuer and pool matches nobody.
- A request budget of one call per caller whose members name both callers, by
  user or by group. The priced phase reads `/api/v1/me/budgets` to bound spend,
  and that list holds only budgets that match the caller's identity.
- An independent spend limit at the provider for the staging project.

```sh
export AIPLEX_URL=https://aiplex.staging.example.com
export AIPLEX_ACCESS_POINT=eng
export AIPLEX_TOKEN_FILE=$PWD/caller.token AIPLEX_PEER_TOKEN_FILE=$PWD/peer.token
export AIPLEX_LIVE_MODEL=gemini-2.5-flash
q=tools/qualify_enterprise_agy.sh
```

| Phase | Command | What must hold | Traffic |
| --- | --- | --- | --- |
| Preflight | `bash $q --live --phase preflight` | Every prerequisite above at once: settings, both token files, readiness, two distinct signed-in callers in one tenant with verified membership, the model listed for both, a surface grant held by both, and exactly one request left for each. The model list checks only the model grant, so preflight also reads each caller's grants; it sees that a surface grant is held, not that it covers the surface serving the model. Each failed check names the command that fixes it. When both callers hold a verified group from one issuer and pool, the fix is one role binding and one budget for that group; otherwise it names each caller's principal ID. | 7 GETs, no model calls |
| Read | `bash $q --live` | Readiness, the caller's budget response and at least one named model. | 3 GETs |
| Identity | `bash $q --live --phase identity` | Two distinct principals in one tenant, both with verified membership. Four forged identity headers change neither answer. A refusal with 400, 401 or 403 also passes. | 6 GETs |
| Priced | `bash $q --live --phase priced --evidence run.json --approve-model-calls 3` | Before any call, each caller has exactly one request left and no spent budget. The caller and the peer each get one settled call. Its record names them, the access point and the model version, with input and output token counts and a settled cost. The caller's second call gets `429 QUOTA_BUDGET_EXHAUSTED` and its record shows no attempt. | 3 model calls, at most 2 reach the provider, at most 40 reads |
| Snapshot | `bash $q --live --phase snapshot --evidence run.json` | Records both callers' balances and the run's records. | Reads only |
| Recheck | After one API restart on the same store and issuer: `bash $q --live --phase recheck --evidence run.json` | The same records and balances. | Reads only |
| Coverage | On an enrolled workstation, after one turn of the installed client: `bash $q --live --phase coverage --request-id <X-Aiplex-Request-Id>` | No direct IPv4 or IPv6 TLS connection to a governed model host succeeds. With `AIPLEX_LIVE_BACKEND_URL`, the API backend does not answer a caller token. The request is a successful exchange of that caller through the access point. | No model calls |
| Reconcile | `bash $q --live --phase reconcile --evidence run.json --provider provider.jsonl` | The run's settlements, exported to `run.quota.jsonl`, match the normalized provider evidence exactly. See [compare billing evidence](#compare-billing-evidence). | Reads only |

Each call sends the fixed text `Reply OK` with at most eight output tokens, no
tools, no streaming and no retries. The priced phase writes `run.json` with mode
`0600` even when it fails. A call whose answer was lost is stored with outcome
`unknown` and is never resent: settle it from the provider journal before you
run the phase again.

An admission refusal is recorded as `denied` with error class
`quota_budget_exhausted`, no attempt and no provider status. That record is the
evidence of no dispatch: this path sends no `X-Aiplex-Attempts` header and does
not mark `not_sent`.

The coverage phase opens its own sockets and ignores proxy settings. `--host`
replaces the default hosts (`aiplatform.googleapis.com`,
`generativelanguage.googleapis.com`, `cloudcode-pa.googleapis.com`,
`businessaicode.googleapis.com`, `api.anthropic.com` and `api.openai.com`).
`--blocked-status 403` counts a corporate proxy's block page as closed. Any
other answer over TLS with a trusted certificate is an open path. The result
keeps `process_identity: unverified`: the ledger cannot name the program that
sent the request.

Preflight does not stop at its first gap: it prints every check, then
`Live preflight failed:` and the names of the failed checks. Its fixes are
commands for the operator, such as `aiplex budgets create` or
`aiplex agents user-scopes set`; it changes nothing itself.

Any other failure prints `Live <phase> failed: <reason>`, for example
`budget_not_one_request`, `forged_claim_changed_identity`, `refusal_dispatched`
or `direct_path_open aiplatform.googleapis.com/ipv4`.

Evidence: `tools/qualification/test_live.py` runs every phase against a
deployment double. It covers lost answers, forged claims, unknown usage, a
dispatched refusal, open paths and a one-unit billing difference. On 29 December
2026 the read, identity, priced, snapshot, recheck and reconcile phases passed
against `aiplex dev --quota-tariff --persist` behind a loopback TLS proxy. Recheck
ran without a restart, because `aiplex dev` starts a new issuer each time and
the callers' principal IDs change. Coverage reported open direct IPv4 paths from
that unmanaged container, as it should. Preflight, against `aiplex dev
--quota-tariff`, first reported the missing model grants and budget for both
callers. With only the model grant set, the model list passed and the
surface grant check still failed. After the commands it printed, with the
surface name filled in, preflight passed and so did the priced phase. With
both callers in one group, the printed group role binding (role `viewer`, the
issuer and pool pinned) and group budget were the whole setup: preflight and
the priced phase passed with no per-user grant. No phase has run against a staging
deployment with a live identity provider, a live provider or a real invoice.

## Review a change

Run this from the repository root with Git and Python 3.11 or newer.
The default run checks source. Add `--extended` to run the behavioral
tests too. Include `--peer` only when both repositories are checked out. It checks
that the two copies of the sandbox request fixture match byte for byte.

```bash
python3 tools/analyze.py
python3 tools/analyze.py --extended --report-dir /tmp/before
python3 tools/analyze.py --extended --peer ../branchyard --json
```

The default check uses the Go compiler's package graph and the
`plexlint` rules. Cache dependencies with `go mod download` first.
If the compiler reports an error, the final count disagrees with the
diagnostics, or more diagnostics follow the summary, the analyzer exits
with code 2. Run `bash tools/plexlint/check.sh` to inspect the raw output.

`--extended` posts the Branchyard scheduler fixture through the local
AIPlex API. It checks parent generation, missing fields and the first
MiB over the shared limit. `make mutate` verifies that the assertions
detect a stale parent, missing storage accounting and a renamed unit.
These local checks do not exercise a live cluster or billing system.

Exit 0 means every selected check passed. Exit 1 means findings. Exit 2
means analysis was incomplete, even if another check produced findings.
Use a separate `--report-dir` for each run you want to keep. Reusing a
directory clears its previous JSON and SARIF files before analysis.
If Git cannot identify the commit or either report fails to write,
the command exits 2. Use `--debug` locally to see analyzer exceptions.

The JSON report names the checkout's HEAD, so uncommitted edits can give
two reports the same revision. The reports contain locations, rules, guidance and timings.
CI annotates the affected files and retains `analysis.json` and
`analysis.sarif` in `aiplex-analysis` for 14 days.

### Compare results and record feedback

After changing the code, run the same checks again. The comparison counts
new, persistent and cleared occurrences. A line moving within a file keeps
its fingerprint. Editing the line or moving it to another file can change
the fingerprint. A cleared finding alone cannot prove a fix.

```bash
python3 tools/analyze.py --extended --report-dir /tmp/after
python3 tools/analysis_feedback.py /tmp/before/analysis.json /tmp/after/analysis.json
```

For a local vote, append `--votes /tmp/review-votes --vote FINGERPRINT useful caught-bug`
to the comparison command. Replace `FINGERPRINT` with the hash from either
report. Use `--help` for other reason codes. Run with `--votes /tmp/review-votes`
to include saved votes. Each fingerprint gets one vote per project. Votes
measure reviewer opinion and never suppress diagnostics. Failed scans or
different sets of checks cannot be compared.

### Use the checks with a coding agent

With Branchyard already configured, pass
`--check "python3 tools/analyze.py --extended"` and
`--goal "Resolve the reported issue and pass analysis" --goal-rounds 1`
to `by run` for at most one follow-up turn. Use the normal budget and
approval settings for the harness. Running the analyzer on its own makes
no model calls. Keep the full CI suite and review the proposed diff.

## Automated evidence

| Check | What runs | Boundary |
| --- | --- | --- |
| Repository tests | Go race tests, SDK/CLI checks, Console tests/build, schemas, Rust authorization, Helm | Hermetic contracts and actual local HTTP/SSE/SDK fixtures |
| Firestore emulator CI | Seven existing registry CRUD cases plus quota/configuration qualification tests | Native Firestore SDK transactions against the official emulator, without cloud credentials |
| Concurrent quota replicas | Two clients/engines compete for one budget, monetary cap, rate bucket and concurrency limit | Exactly six admissions at the configured burst; claim race has one winner |
| Restart and outbox | Persist unknown attempt + native terminal evidence, replace clients/engine, upgrade prices, run recovery | Original prices and outstanding holds survive; terminal replay does not charge twice |
| Configuration CAS | Concurrent legacy configuration writes, tombstone recreation, dependency generation check | One CAS winner; stale writers cannot overwrite a new incarnation |
| Transaction rollback | Stage a quota record, return an error, read through another client | Failed callback leaves no committed record |
| Billing comparison | Strict local JSONL validation and exact per-attempt comparison | Compares supplied evidence only; source normalization/provenance remains explicit |

`FIRESTORE_EMULATOR_HOST` is absent in the ordinary Go job, so emulator-only tests
skip there. The dedicated **Firestore emulator** job sets it and runs those tests
against a bounded-lifetime local service. CI saves its test JSONL and emulator log
for seven days. The SDK is pinned to `592.0.0`; that release requires Java 25 for
the emulator, so the lane installs Temurin 25. No Google authentication action or
cloud write is needed.

To repeat locally with a compatible Java installation and the pinned Google Cloud
CLI, start the service in one terminal:

```sh
gcloud components install cloud-firestore-emulator
gcloud emulators firestore start --host-port=127.0.0.1:8787 --project=aiplex-emulator
```

Then run the same bounded test selection in another:

```sh
FIRESTORE_EMULATOR_HOST=127.0.0.1:8787 go test -race ./internal/registry \
  -count=1 -timeout=4m \
  -run '^(TestFirestore(Instance|Agent|Template|DeployHistory|UserScopes|LLMRouteConfig|RoleBinding)|TestQuotaEmulator.*)$'
```

The qualification tests use fresh random emulator project IDs and independent
SDK clients. Closing/reopening those clients tests process replacement while the
emulator retains its data. It does **not** test restoration of a managed Firestore
backup, production IAM, composite-index enforcement, regional latency or live
service contention behavior.

## Admission cost

Repeat the reference-backend measurements on a controlled machine:

```sh
go test ./pkg/quotaplex -run '^$' -bench 'BenchmarkQuota' \
  -benchtime=100x -benchmem -count=5
```

The three cases measure compiled policy resolution, admission, and the complete
admit/claim/settle path. They include real accounting allocations/JSON snapshots;
no provider or directory calls occur inside these transactions. The memory
backend's retained history grows during each run. Results are CPU/allocation
baselines, not Firestore latency, production throughput or an admission SLA.
For deployment measurements record p50/p95/p99 admission latency, retries,
transaction aborts and recovery lag separately from provider TTFT and output rate.
Use the intended tenant/rule fanout and replica count; report denied and unknown
attempts rather than excluding them from the sample.

## Compare billing evidence

Normalize independently obtained provider evidence and QuotaPlex settlement into
one JSON object per attempt. Both files use the same documented meter mapping and
currency scale:

```json
{"tenant_id":"example","attempt_id":"attempt-1","model_version":"resolved-model-v1","counters":{"uncached_input_tokens":7,"output_tokens":2},"money":{"USD":{"scale":6,"amount":11}},"evidence_ref":"reviewed-provider-receipt"}
```

Counters are nonnegative int64 quantities. Currency amounts are nonnegative
integers in the declared scale: `11` at scale `6` means USD `0.000011`. A model
version is mandatory. Use a separate record/mapping for credits or other invoice
adjustments; they are not raw inference usage. The tool rejects duplicate fields,
duplicate tenant/attempt identities, floats, scientific notation, booleans used as
quantities, overflows, empty files and oversized input.

```sh
python3 tools/qualification/compare_billing.py \
  --quota quota-settlements.jsonl --provider provider-evidence.jsonl
```

Exit `0` means all records, counters, model versions and currency amounts match;
`1` means a comparison difference; `2` means invalid evidence. The report contains
bounded identifiers/reason codes, not prompts, tokens or raw provider payloads.
`--money-tolerance N` permits only an explicitly declared absolute monetary
difference in each currency's existing scale. It never tolerates missing attempts,
changed versions, raw counter differences, currencies or scales. Default is exact.

A provider export may aggregate calls, apply volume contracts, round at another
boundary, or arrive later than settlement. Establish that mapping and its timing
before using this gate. The comparator does not manufacture per-request native
billing records, inspect prices, verify an `evidence_ref`, or establish source
authenticity. Retain the original export, normalization revision, contract/price
reference, collection interval and file hashes with the comparison report.

For a daily check of the ledger against Google Cloud Billing, rather than per-attempt
evidence, `aiplex usage reconcile` reads the Cloud Billing export in BigQuery grouped by the
`aiplex_access_point` and `aiplex_surface` labels and exits `1` when a complete day is outside
tolerance. See [daily reconciliation](usage-ledger.md#daily-reconciliation-with-the-cloud-billing-export).
It has not been run against a live billing export.

## Deployment and recovery drill

1. **Fix the tested generation.** Record application/image revision, active quota
   policy and host manifest digests, membership authority/key version, provider
   bounds/prices, enabled execution profiles and actual route attachments.
2. **Exercise the target identities.** Use real workforce and autonomous/delegated
   agent principals. Test source-qualified overlapping groups, revocation within
   the configured freshness bound, credential renewal and cross-tenant refusal.
   A directory adapter fixture is not a live IdP qualification.
3. **Prove traffic coverage.** Follow an actual Antigravity/Codex/Claude or native
   API call through the intended gateway. Confirm receipt correlation and native
   credential destination. Test that a configured protected route cannot reach an
   unmetered direct backend. Native provider availability, enterprise entitlement
   and licensed gateway sign-in are deployment-specific evidence.
4. **Exercise uncertainty.** Interrupt a response after dispatch, stop the API,
   expire an undispatched admission, rotate a membership/price generation, and
   restart on the same backend. Known terminal evidence must settle once; unknown
   work must retain exposure and must not resubmit a native write.
5. **Drill backup restoration in an isolated target.** Stop new protected
   dispatch, record/fence the active generation, capture the managed database
   backup/export and the independent provider invocation journal, and restore to
   a separate database. Restore all quota kinds together: policies/price books,
   attempts/claims, holds/rates/permits, evidence/work indexes, loans, scheduler
   state, configuration generations and administrative receipts. Never restore
   balances alone or reset scheduler/bucket state to recover capacity.
6. **Reconcile the restoration boundary.** Identify native work that may have
   committed after the backup point. Retain its exposure and use trusted native
   observations or reviewed reconciliation; a restored absence is not proof that
   the provider did no work. Keep dispatch disabled until deduplication and
   accounting checks are complete. Test with a non-production target first.
7. **Shadow, then enforce.** Compare independently collected native evidence with
   the ledger over each supported billing profile. Set explicit bounds for
   admission latency, transaction errors, pending-evidence age and unresolved
   holds. Enable a small covered cohort before increasing traffic.

Application rollback must preserve the durable accounting generation and must
understand its stored schema. A stale binary failing readiness is preferable to
restarting with empty balances or replaying unknown work. Roll forward with a
compatible fix when an older binary cannot safely interpret current state.

## Graceful shutdown and drain

On the first `SIGTERM` or `SIGINT`, `aiplex-api` (and `aiplex serve`) enters a
draining state rather than immediately aborting in-flight work:

1. `GET /readyz` immediately answers HTTP `503` with `{"status":"draining","code":"SERVER_DRAINING"}`
   and `Retry-After: 5`.
2. New metered execution admissions (model, tool, and agent invocations on
   `/ap/{id}/...` and `/api/v1/{llm,mcp,a2a}/...`) are refused with HTTP `503`,
   `X-Aiplex-Error-Code: SERVER_DRAINING`, and `Retry-After: 5`.
3. Already-admitted in-flight metered attempts continue to completion up to
   `AIPLEX_DRAIN_TIMEOUT` (default `25s`). Once in-flight attempts finish, the
   HTTP server shuts down cleanly and exits `0`.
4. If the drain budget expires with requests still open, the server logs the
   remaining `open_attempts` count and closes the connections. A request that is cut
   off gets up to 5 seconds to book its usage and to store its audit event. A call
   that is cut off ends like one whose client left, as
   [partial usage](quotaplex-core.md#partial-usage-and-provisional-settlement) with the
   reason `client_disconnected`, not as an open attempt without an owner. The server
   then exits non-zero. A second `SIGTERM` or `SIGINT` during the drain does the same at
   once.
5. Before it exits, the server stores and sends what it still holds: usage records,
   audit events, bookings, refreshed OAuth sessions, alerts and forwarded telemetry. All
   of this runs side by side, and ends with step 4 at most 8 seconds after the drain. Only
   the alerts wait for the last bookings, which can raise one. A receiver that does not
   answer therefore cannot use up the time of the others. What is lost is logged. The last
   metrics and traces have 2 more seconds.

The Helm chart (`deploy/helm/aiplex/templates/api.yaml` and `values.yaml`) and
raw Kubernetes manifest (`deploy/k8s/aiplex-api.yaml`) configure
`AIPLEX_DRAIN_TIMEOUT=25s`, a 5-second native `lifecycle.preStop.sleep` pause
(Kubernetes 1.30 or later, requiring no shell in the distroless image), and
`terminationGracePeriodSeconds: 45`. Of these 45 seconds, 15 remain after the pause and
the drain. The server needs 10 of them at most.

A stream that takes longer than the drain budget is cut off by every rollout. Set
`AIPLEX_DRAIN_TIMEOUT` above your longest stream, and the termination grace period above
the sum of pause, drain budget and 10 seconds. If a pod is killed before it could book
its calls, another replica [marks them unknown](quotaplex-core.md#open-attempts-and-lost-replicas)
about a minute later.

Evidence: hermetic (`internal/apiserver/drain_test.go`,
`internal/apiserver/server_test.go` and `tests/deploy_drain_test.go`). Not done: a live
Kubernetes rolling update.

## Sources

- [Firestore emulator](https://docs.cloud.google.com/firestore/native/docs/emulator)
- [Cloud CLI 592.0.0 release notes](https://docs.cloud.google.com/sdk/docs/release-notes#59200_2026-11-03)
- [setup-gcloud inputs](https://github.com/google-github-actions/setup-gcloud#inputs)
- [Managed QuotaPlex integration](quotaplex-integration.md)
- [Quota administration and reconciliation](quotaplex-administration.md)
