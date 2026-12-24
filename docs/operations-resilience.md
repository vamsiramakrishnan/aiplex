# Run failure drills before a rollout

A successful response can hide two failed provider calls. A failed response can
hide a committed charge. Run these drills when changing retry, storage or
accounting code. They check the HTTP response, provider calls, usage records
and durable budget together.

## Reproduce the checks

Run from the repository root with Go 1.26.12 or later and Make.

```bash
make resilience
```

This builds the CLI and API, uses temporary SQLite files and sends requests to
two loopback providers. The API restarts with its database intact. PostgreSQL
runs only when `AIPLEX_TEST_POSTGRES_DSN` points to a database. Use a disposable
local database with permission to create and drop a schema. The test injects
a constraint failure inside its own schema and removes that schema at cleanup.
An unset DSN produces an explicit skip.

| Drill | What must hold |
| --- | --- |
| Storage rejects quota admission | The client gets HTTP 503, no internal database detail and zero upstream attempts. Neither provider receives a request. |
| The primary returns HTTP 503 | Each of 16 requests tries the primary twice and reaches the backup once. The second phase sends 16 requests to the recovered primary. |
| Restart after recovery | All 32 successful requests match their attempt histories by client request ID. The request budget records 64 completed exchanges. The next request gets HTTP 429 before dispatch. |
| Two stores share a ten-token budget | Exactly ten of 24 one-token admissions succeed. The remaining 14 get budget denials. A database error fails the drill. |
| The charge commits and the acknowledgement fails | One token is consumed and nine remain held. Reopening the database preserves the lease. After expiry, recovery settles all ten once. A second scan sees no pending work. No dispatch claim can be reused. |
| A stream breaks after sending data | The router keeps the partial response on its original backend. No fallback provider runs. |

The outage fixture disables the breaker so every caller exercises retry and
fallback. The routing tests separately check breaker recovery, retry delays,
stateful requests and denied callers. The fixture's request budget counts
completed attempts, including the 503s. Provider invoices can use different
rules. See [how retries affect accounting](reliability-and-routing.md).

## Increase the load

```bash
AIPLEX_RESILIENCE_SCALE=25 make resilience
```

The scale ranges from 1 to 100. At 25, four workers send 400 requests during
the outage and 400 after recovery. The test checks all 1,600 provider attempts,
including records on later usage pages. It prints client latency for each
phase.

At scale 100, the workers send 3,200 requests and expect 6,400 provider
attempts. The disposable API uses `AIPLEX_CALLER_RATE_LIMIT_RPM=4000` so the
workload and setup calls fit in one minute even on a fast machine. The default
development limit is 1,200. The drill keeps the usual timeouts and verifies
that the final HTTP 429 reports `QUOTA_BUDGET_EXHAUSTED`. A caller rate
limit rejection fails the test.

To run only this drill with the API race detector enabled, use

```bash
E2E_RACE=1 go test -tags e2e ./tests/e2e -run '^TestResilienceProviderRecovery$' -count=1 -v
```

The separate 4,000-principal benchmark measures the in-memory quota engine.
Neither measurement predicts deployed capacity. Qualify network partitions,
managed database failover, billing and latency with your production topology
before setting an SLO.

## Investigate a real incident

1. Record the request ID, `X-Aiplex-Attempts` and HTTP status. Check
   `aiplex usage records --request-id "$REQUEST_ID" -o json`. Inspect the
   attempt order and the serving backend. For an incomplete stream, inspect
   the quota attempt even when the HTTP status was 200.
2. Compare `aiplex budgets status "$BUDGET_ID" -o json` with
   `aiplex quota attempt "$ATTEMPT_ID" -o json`. Use the quota attempt ID
   from the ledger or `aiplex quota inventory attempts`.
3. Inspect `aiplex quota inventory terminal-pending --limit 50 -o json` and
   `aiplex quota unknown -o json`. A pending acknowledgement can follow
   a committed settlement. Restore database access and let the worker retry
   settlement. Do not resubmit a provider operation to repair accounting.
4. If an attempt stays unknown, retain its hold and collect provider evidence
   for [reviewed reconciliation](quotaplex-administration.md). See
   [acknowledgement and recovery](quotaplex-integration.md#acknowledgement-and-recovery)
   for lease and retry behavior.
