# Use an assertion once across API replicas

Set `"replay_store": "nonce"` in the [process verifier file](business-ai-code-process-verification.md)
to claim each valid assertion with one conditional insert. This avoids rewriting
a shared JSON shard on every request. Omit the field to retain the existing
shard format on an upgrade.

## Choose the shared store

Use the same [database](storage-and-databases.md) for every API replica.
The claim key is a SHA-256 digest of the verified tenant, assertion namespace
and random nonce. A key rotation keeps the same replay history. A claim lasts
through assertion expiry plus 60 seconds for clock skew. Storage cleanup can
lag. Always issue a fresh assertion for a new client attempt.

| Backend | Setup and retention |
| --- | --- |
| Firestore Native | Enable TTL on the `expires_at` timestamp in collection group `aiplex_nonces`. Exempt the field from automatic single-field indexing to avoid indexing sequential timestamps. The [Terraform configuration](../deploy/terraform/firestore.tf) contains both settings for the default database. Apply equivalent settings to the actual database if using `FIRESTORE_DATABASE`. |
| PostgreSQL, including Cloud SQL | Migration `00005_nonce_claims.sql` adds `aiplex_nonces` and its expiry index. Grant the API access to insert, select and delete rows and lock them during cleanup. |
| SQLite | The same migration runs on startup. Use a persistent local file on a single host. |

Firestore creates a document only if the key is absent. When contention
aborts the write, AIPlex retries the same conditional create up to four times
with randomized delays. An existing document means replay. If contention
persists or the result is uncertain, AIPlex refuses dispatch. Budget for one
document write per successful claim and eventual TTL deletion. Missing TTL
causes storage growth. SQL removes up to 256 expired claims on the first
attempt and every 64 attempts thereafter per store. Idle SQL databases retain
expired records until traffic resumes.

## Switch formats or roll back

The two formats have separate replay histories. **Never serve traffic with
both formats active.** For a new deployment, start all replicas with one format.
For an existing deployment, use this sequence in either direction.

1. Block new protected requests at ingress, pause proof issuance and drain
   pending admissions. Keep direct provider routes blocked.
2. Allow all outstanding proofs to expire. Wait at least 90 seconds after the
   last issuance for the 30-second maximum lifetime and 60-second skew margin.
   Verify clock health before reopening.
3. Set the same format on all replicas. For rollback to older verifiers,
   remove the field and retain the additive SQL migration.
4. Check readiness and send one signed test request to a mock upstream.
   Reuse the same proof against another replica. Expect one dispatch in
   total and `403 APPROVED_PROCESS_REQUIRED` on replay. An unavailable store
   must yield `503 PROCESS_VERIFICATION_UNAVAILABLE` before dispatch.
5. Resume issuance and traffic only after the checks pass.

Follow the same pause and expiry procedure before moving to a different
database or recovering from a backup that may have lost recent claims.
An assertion can be consumed before budget refusal. A fresh proof does
not establish that an earlier model request was free or safe to retry.

## Reproduce the storage checks

```sh
go test -race ./pkg/resources ./internal/registry ./internal/registry/sqlstore -run Nonce -count=1 -v
go test ./internal/registry/sqlstore -run '^$' -bench '^BenchmarkSQLiteNonceClaims$' -benchtime=10000x -count=3 -benchmem
```

The tests race 12 requests across two adapters. Local checks use SQLite WAL
and the Firestore Go SDK against an in-process gRPC fixture. Set
`FIRESTORE_EMULATOR_HOST` and `AIPLEX_TEST_POSTGRES_DSN` for the additional
emulator and disposable PostgreSQL tests. Those tests skip when unconfigured.
The benchmark measures serial storage calls only. Qualify end-to-end latency,
burst traffic, failover and TTL cleanup on the target deployment separately.
