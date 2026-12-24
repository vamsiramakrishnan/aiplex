# AIPlex Stateright Formal Verification Suite

This standalone Rust crate models AIPlex's highest-leverage concurrent state machines using [Stateright](https://github.com/stateright/stateright) (`0.31`) and bridges them to the Go implementation via a deterministic JSONL conformance trace.

It is intentionally kept outside `authz/` so the `aiplex-authz` data-path binary keeps zero model-checker dependencies.

## Models & Verified Properties

### 1. QuotaPlex Lifecycle, Outbox Fencing & Shared Concurrency (`src/quotaplex.rs`)
Models `pkg/quotaplex/{engine,lifecycle,outbox,concurrency}.go`:
- **State space:** 2 attempts (parent + child sharing a concurrency permit), budget (`limit`, `held`, `consumed`), concurrency (`active`, `references`), durable outbox (`absent | pending | processing(lease_owner, lease_active, generation) | settled`), backoff, and `RequireModelVersion`. `CompleteTerminal` and `ProcessTerminal` settle and acknowledge in one transaction, which can fail. Two workers of release 2.2 share the outbox, as they do during a rolling upgrade: they lease, settle and acknowledge in three transactions, can crash in between and can lose their lease.
- **Exhaustive BFS (`QuotaModel`):** **258,786** unique states verified.
  - `always`: At most one `DispatchClaim` (`fence == 1`) per attempt.
  - `always`: `budget_held >= 0`, `budget_consumed >= 0`, `budget_held + budget_consumed <= limit`.
  - `always`: Concurrency `active` stays in `[0, limit]` and parent's shared permit is never released while `ConcurrencyReferences > 0` or a child is active (`admitted | dispatching | unknown`).
  - `always`: Model version mismatches/missing required versions never settle.
  - `always`: Outbox never double-settles or allows a stale worker (`gen < work.generation`) to overwrite `settled`.
  - `sometimes`: An older worker's crash between `Settle` and its acknowledgement converges cleanly to `settled`, by another older worker or by one transaction of this version; parent settles while child holds permit until child settles.

### 2. Routing Circuit Breakers (`src/routing_breaker.rs`)
Models `pkg/routing/breaker.go` (`Breakers`, `Allow`, `Record`, `Release`, `Reset`):
- **Bug proved & fixed:** Without generation fencing on `Admission`, a stale `Release` or `Record` after `Reset` or across half-open epochs clears a newer live probe's `probing` flag (allowing concurrent half-open probes) or mutates the newer breaker epoch.
- **Exhaustive BFS (`BreakerModel::fixed`):** **5,645** unique states verified (`BreakerModel::buggy` asserts Stateright discovers both violations).
  - `always`: At most one in-flight probe per breaker epoch.
  - `always`: No stale `Admission` mutates a newer breaker epoch.
  - `sometimes`: Recovers from `open` via `half_open` probe to `closed`.

### 3. Provider Capacity Gate (`src/provider_gate.rs`)
Models `pkg/providerlimits/gate.go` (`Gate`, `Admit`, `Responded`, `Done`, `ProbeTimeout`, bounded scope table eviction):
- **Bug proved & fixed:** Arbitrary map-key eviction (`for k := range g.scopes { delete(g.scopes, k); break }`) could evict an actively probing scope (causing a duplicate concurrent probe on the next `Admit`) or a fresh `cleared` scope while pure cooling/stale entries existed. Priority eviction (`stale -> pure cooling -> cleared -> live probe`) preserves live probes and cleared memory while keeping `len(scopes) <= max_scopes`.
- **Exhaustive BFS (`GateModel::fixed`):** **85,045** unique states verified (`GateModel::buggy` asserts Stateright discovers all three eviction/probe violations).
  - `always`: Scope table stays within `max_scopes`.
  - `always`: Live probe is never evicted while a non-probing scope exists.
  - `always`: Fresh cleared scope is never evicted while a cooling/stale scope exists.
  - `always`: At most one live probe per scope while probing scopes fit capacity.
  - `sometimes`: Recovers via probe to `cleared`.

### 4. QuotaPlex Loans & Budget Conservation (`src/quotaplex_loans.rs`)
Models `pkg/quotaplex/{loans,engine,lifecycle}.go` (`GrantLoan`, `ReturnUnusedLoan`, `Admit`, `ClaimDispatch`, `Settle`, `Abort` between a lender budget and borrower budget across advancing clock ticks):
- **State space:** 2 loan slots (bounded by `MaxAmount` and `ProtectedFloor`, with distinct expiry ticks), 2 lender attempts + 2 borrower attempts (including one bounded overrun case and post-expiry reconciliation), clock ticks `0..=2`.
- **Exhaustive BFS (`LoanBudgetModel`):** **134,924** unique states verified.
  - `always`: Lender + borrower conservation (`Held + Consumed + Debited - Credited <= Limit` where bounded; `lender_available + borrower_available + lender.held + lender.consumed + borrower.held + borrower.consumed == lender.limit + borrower.limit`; `lender.debited == borrower.credited == sum(loan.outstanding) <= MaxAmount`).
  - `always`: `LoanInfo.Returned + Outstanding == Request.Amount`, `Returned >= 0`, `Outstanding >= 0`, `Held >= 0`, and phase (`open | expired_committed | closed`) matches `Outstanding`.
  - `always`: `ReturnUnusedLoan` never over-credits the lender or orphans the borrower, and never recalls held/consumed borrower capacity.
  - `always`: `GrantLoan` never violates `ProtectedFloor`; expired loans with `available > 0` block new borrower admissions (`loan_reconciliation_required`).
  - `sometimes`: Loan granted -> borrower admits & settles using loaned headroom -> unused remainder returned -> lender reclaims headroom and admits previously blocked work; expired loan late abort blocked until reconciled; overrun settlement leaves return safe with zero recall.

## Go <-> Stateright Conformance & Linearizability Bridges

### Sequential Trace Conformance
`pkg/quotaplex/stateright_conformance_test.go` drives the real Go `quotaplex.Engine` + `MemoryStore` (including failed settlements and lost commit replies via `terminalFailStore`) across parent-child shared concurrency, completion, a lost commit reply, takeover from an older worker, model-version mismatch, and abort scenarios, and compares every step against [`traces/quotaplex_conformance.jsonl`](traces/quotaplex_conformance.jsonl).

`formal/stateright/src/quotaplex.rs` (`replay_checked_in_go_conformance_trace` and `verify-trace`) replays the same JSONL trace through the Rust state machine and asserts step-by-step equivalence.

To regenerate the conformance trace from Go after an intentional QuotaPlex change:

```bash
AIPLEX_STATERIGHT_WRITE_TRACE=1 go test ./pkg/quotaplex -run TestQuotaPlexStaterightTraceConformance -count=1
```

### Concurrent Linearizability Verification (`src/linearizability.rs`)
`QuotaSpec` implements `stateright::semantics::SequentialSpec` for the multi-operation QuotaPlex lifecycle (`Admit`, `ClaimDispatch`, `Settle`, `Abort`, `GrantLoan`, `ReturnUnusedLoan`, `BudgetBalance`), verified by Stateright's `LinearizabilityTester`.

Concurrent Go `-race` tests record real invoke/return JSONL histories across the stores (serialized strictly at invoke/return call boundaries to preserve exact real-time happens-before order):
- `pkg/quotaplex/stateright_linearizability_test.go` (`MemoryStore`) -> [`traces/linearizability_memory.jsonl`](traces/linearizability_memory.jsonl)
- `internal/registry/sqlstore/quota_stateright_test.go` (`sqlstore` SQLite) -> [`traces/linearizability_sqlite.jsonl`](traces/linearizability_sqlite.jsonl)
- The same operations on two replicas that share a PostgreSQL database -> [`traces/linearizability_postgres.jsonl`](traces/linearizability_postgres.jsonl)

`cargo test --locked` verifies the checked-in histories with `LinearizabilityTester` and also asserts negative cases (concurrent double `ClaimDispatch` win, stale `BudgetBalance` read after `GrantLoan`) are rejected.

To regenerate the recorded linearizability histories and verify live Go runs directly with Stateright:

```bash
AIPLEX_STATERIGHT_WRITE_TRACE=1 AIPLEX_STATERIGHT_VERIFY=1 go test -race ./pkg/quotaplex -run TestQuotaPlexMemoryStoreLinearizability -count=1
AIPLEX_STATERIGHT_WRITE_TRACE=1 AIPLEX_STATERIGHT_VERIFY=1 go test -race ./internal/registry/sqlstore -run TestSQLiteQuotaPlexLinearizability -count=1
AIPLEX_TEST_POSTGRES_DSN=postgres://... AIPLEX_STATERIGHT_WRITE_TRACE=1 AIPLEX_STATERIGHT_VERIFY=1 go test -race ./internal/registry/sqlstore -run TestPostgresQuotaPlexLinearizability -count=1
```

## CI Wiring

`.github/workflows/ci.yml` runs the `stateright` job (mirroring `authz`) on every push/PR: `cargo fmt --check`, `cargo clippy --locked --all-targets -- -D warnings`, and `cargo test --locked` in `formal/stateright`.

## Commands

Run all formal checks, trace conformance, and linearizability verification:

```bash
cd formal/stateright
cargo fmt --check
cargo clippy --locked --all-targets -- -D warnings
cargo test --locked
cargo run --locked -- check
cargo run --locked -- verify-trace traces/quotaplex_conformance.jsonl
cargo run --locked -- verify-linearizability traces/linearizability_memory.jsonl
cargo run --locked -- verify-linearizability traces/linearizability_sqlite.jsonl
```

Launch the interactive Stateright Explorer UI (manual only):

```bash
cd formal/stateright
cargo run --locked -- explore quotaplex 127.0.0.1:3000
# or: loans | breaker | gate
```
