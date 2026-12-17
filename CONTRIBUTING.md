# Contributing to AIPlex

Start a behavior change with the user outcome and the failure sequence that
could violate it. Update the [behavior contracts](docs/behavior-contracts.md)
and the required tests in `tools/qualification/behavior.py` before changing
the implementation. Reproduce the failure at the boundary that owns the
decision. Capture the caller's result and the final durable state. New runtime
packages must join this inventory. Run `make behavior` on Linux and include
the affected customer journey in the PR.

Keep customer names, tenant IDs, project settings and rollout data outside
the repository. Express differences through validated configuration or
policy. Use synthetic identities and reserved example domains in fixtures
and documentation. Keep public provider identifiers where a protocol
requires them.

For a resource that costs money over time, name its owner, lifetime and
retirement evidence. Test interruption immediately after creation, a lost
reply, retry and restart. Assert the number of live resources after recovery.

Keep changes focused and include tests. For public interface changes, check the [v1 compatibility policy](docs/compatibility.md) before regenerating contracts.

By contributing you agree that your contribution is licensed under the [Apache License 2.0](LICENSE) and that you will follow the [code of conduct](CODE_OF_CONDUCT.md). Report security issues privately, as described in [SECURITY.md](SECURITY.md).

## Build and run

You need Go 1.26.12 or newer (the version in `go.mod` wins) and `curl`. Run `make deps` to see which other tools each workflow needs.

```bash
git clone https://github.com/vamsiramakrishnan/aiplex.git
cd aiplex
make build                      # bin/aiplex and bin/aiplex-api
export PATH="$PWD/bin:$PATH"
aiplex dev                      # local API, mock model and MCP server on 127.0.0.1:8080
```

In a second terminal, `eval "$(aiplex dev env)"` exports `AIPLEX_URL`, `AIPLEX_TOKEN` and the SDK variables. `aiplex dev` is unauthenticated and loopback-only; do not expose it.

## Test

```bash
go build ./... && go vet ./...
go test ./... -count=1          # unit and integration tests (CI adds -race)
make e2e                        # real aiplex-api and aiplex binaries against local mock upstreams
make demo                       # scripted first run of `aiplex dev`; exits non-zero on failure
make examples-test              # every example in examples/, against `aiplex dev`
```

`make e2e-race` builds the API with the race detector. Some tests (the Firestore emulator lane) skip unless `FIRESTORE_EMULATOR_HOST` is set; see [production qualification](docs/production-qualification.md) to run them.

### Find a regression

| Command | Scope |
| --- | --- |
| `make check BASE=HEAD` | Fast local Go feedback on working-tree changes. `BASE=origin/main` includes branch changes. The selector follows production imports and imports used only by tests. Missing files, other inputs, inactive build tags and an empty diff select all ordinary Go packages. Changes under `tests/e2e` also run the tagged suite. CI keeps full coverage. |
| `make lint BASE=origin/main` | Go vet including E2E, AIPlex checks, golangci-lint v2.15.0 including changed-code complexity and error checks, and Console ESLint. Run `npm --prefix console ci` once first. |
| `make presubmit` | Lint, ordinary Go packages under the race detector, Console tests, qualification tool tests and the behavior and mutation checks. |
| `make mutate` | Build temporary Go overlays. Each unchanged test must pass, then fail at the intended assertion. A build failure, stale edit, timeout or unrelated failure earns no credit. For one case run `python3 tools/qualification/mutate.py --only repeat-settlement`. |
| `make simulate` and `make replay CASE=42:12` | Run three seeded schedules or replay the first 12 operations of seed 42. Use `CASE=42` for all steps. Two SQLite connections and independent engines check balances against a small accounting model after each operation. The scheduler interleaves clients serially under virtual time. Concurrent writer tests cover actual contention. |
| `make verify-histories` | Rust and Cargo required. Verify three freshly generated histories per store against Stateright. Checked-in traces stay unchanged. |
| `make qualify`, `make certify BINARY=...`, `make cross-client BINARY=...` | [Enterprise acceptance](docs/production-qualification.md#enterprise-acceptance) with simulated providers. |

### Test hygiene and test strength

| Check | What it enforces |
| --- | --- |
| `-shuffle=on` | CI runs Go tests in random order. A test that passes only after another one is order-dependent: restore any process-wide state (flags, overrides, environment) in `t.Cleanup`. Reproduce a failure with the seed CI prints: `go test -shuffle=<seed> ./pkg/...`. |
| `goleak` | Concurrent packages have a `leak_test.go` with `goleak.VerifyTestMain`. A goroutine still running after the tests fails the package; stop servers, close clients and drain workers in the test. |
| `go test ./tools/hygiene` | Ratchets in `tools/hygiene/baseline.json`: no `time.Sleep` in tests, and the number of `time.Now` reads in tests may only fall. Inject a fixed clock instead. Lower the baseline when you remove some. |
| Patch coverage | On pull requests, `tools/patch-coverage.py` requires 60% of the changed executable Go lines to run under the main test job and prints the uncovered ones. Locally: `go test -coverprofile=cover.out ./pkg/x && python3 -B tools/patch-coverage.py --profile cover.out --base origin/main --allow-unmeasured`. |
| Property tests | `pgregory.net/rapid` properties state invariants over generated inputs: access-policy narrowing (`pkg/accesspolicy/narrowing_property_test.go`) and memory, SQLite and PostgreSQL store equivalence (`internal/registry/sqlstore/store_equivalence_property_test.go`; PostgreSQL with `AIPLEX_TEST_POSTGRES_DSN`). Run more cases with `-rapid.checks=10000`; a failure prints a replay command. |
| Fuzzing | Every Go `Fuzz*` target must be in the `.github/workflows/fuzz.yml` matrix (`python3 -B tools/check-fuzz-matrix.py`). Run one with `go test -run='^$' -fuzz='^FuzzName$' -fuzztime=60s ./pkg/x`. The Rust targets are in `authz/fuzz`: `cd authz && cargo +nightly fuzz run check_authorization`. |
| Rego mutation | `python3 -B tools/mutate-rego.py` mutates `policies/*.rego` and requires `opa test` to kill every mutant, except the equivalent ones listed with a reason in `tools/mutate-rego-allowlist.json`. CI runs it in the OPA job. |
| Go mutation | `tools/mutation-ratchet.py` runs gremlins (v0.9.1) nightly on the packages in `tools/mutation-baseline.json` and fails when a package's efficacy (killed / (killed + lived)) drops more than the recorded tolerance. `--update` only raises baselines. |

`tools/plexlint/check.sh` reads compiler export data for production files at
the module root and in subpackages in the current Go build. Pass a package
argument to narrow diagnostics.
`TENANT001` detects HTTP inputs in tenant assignments, fields and arguments,
including single-use local aliases. `QUOTA002` detects discarded quota lifecycle errors. `STORE001`
covers selected durable writes and task ownership. `SANDBOX001` flags
discarded admission or transition errors. `SANDBOX002` checks lease IDs and
generations in transition request literals. The checks use declared
Go methods and result types. They do not follow arbitrary values through
wrappers. Keep the HTTP authorization and fault-injection tests.

Run `make analyze` to include the Branchyard request fixture. See
[analysis reports](docs/production-qualification.md#review-a-change) for
machine-readable results, comparisons, local feedback and agent checks.

### Console

```bash
npm --prefix console ci
npm --prefix console run lint
npm --prefix console test
npm --prefix console run build   # tsc, then vite build into console/built
```

Build the Console before `make build` if you want it embedded in the CLI (`aiplex dev` serves it when present).

### Rust authorization service

```bash
cd authz
cargo fmt --check
cargo clippy --locked --all-targets -- -D warnings
cargo test --locked
```

### Documentation site

```bash
cd docs-site
npm ci
npm run build          # fails on broken links and anchors
npm run check:links
npm run typecheck
```

Feature documentation lives in `docs/*.md` and is the single source of truth; the site renders it. Hand-written pages are in `docs-site/docs/`. Do not copy `docs/` files into the site. See [docs-site/README.md](docs-site/README.md).

### Brand assets

Files under `brand/` are generated or checked by scripts; read [brand/README.md](brand/README.md) first. `python3 brand/scripts/validate.py` must pass.

### Security and supply-chain checks

`.github/workflows/security.yml` runs on every pull request, on `main` and weekly. Each tool is pinned; the versions below are the ones the workflow installs.

| Check | Run locally | Policy |
| --- | --- | --- |
| `govulncheck` | `go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...` | No reachable vulnerability in the module or the standard library. |
| `gosec` | `go run github.com/securego/gosec/v2/cmd/gosec@v2.30.0 -exclude-generated -severity high -confidence high ./...` | High severity and high confidence only. Suppress a false positive in place with `// #nosec <rule> -- <reason>`. |
| `actionlint` | `go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12` (with `shellcheck` on `PATH`) | Includes shellcheck on every `run:` script. |
| `hadolint` | `docker run --rm -v "$PWD:/src:ro" -w /src hadolint/hadolint@sha256:e34c5043282e5d76212d5aff8e0cf002fb9348d6ccf19bd487b4a4675a16ff6d hadolint --config .hadolint.yaml Dockerfile` | Ignored rules and their reasons are in `.hadolint.yaml`. |
| `cargo-deny` | `cd authz && cargo deny --locked check` (cargo-deny 0.22.3) | `authz/deny.toml`: RustSec advisories, allowed licenses, no wildcard versions, crates.io only. |
| `kubeconform` | `bash tools/kubeconform.sh` (needs `helm` and kubeconform v0.8.0) | Renders the base chart and every overlay, then validates with `-strict` against pinned schemas. No kind is skipped. |

In `ci.yml`, the `required` job needs every other job and fails if any failed or was cancelled, so branch protection can require that one check plus `Security checks passed`. Add a new CI job to its `needs` list; the Security workflow fails if one is missing. Dependabot (`.github/dependabot.yml`) proposes weekly, grouped minor and patch updates for Go, npm, Cargo, GitHub Actions, Docker base images and the schema checker's pip pin.

## Conventions

- Fail closed: a missing policy, price, identity or upstream answer refuses the request.
- Unknown is never zero: record and show missing usage or cost as unknown.
- Secrets are references, never values, and must not reach logs, responses or the usage ledger.
- The tenant comes from the verified identity only.
- Every new API route needs an entry in `cmd/aiplex-api/route_policy.go`, with a test.
- Change behaviour and its guide in `docs/` together. State limits plainly; do not add performance claims without a recorded measurement.

[CLAUDE.md](CLAUDE.md) has the same orientation in short form.

## Commits and pull requests

The history uses short, imperative commit subjects with an optional area prefix, for example:

```text
Add make demo, make e2e and make e2e-race; make deps checks what each workflow needs
access points: report reference lookup outages as unavailable
brand: add a dark brand sheet
docs: add network and platform API reference
CLI: model surfaces, provider catalog, capacity, batches, usage units and modality
```

Use a body to explain why when it is not obvious. Keep a change, its tests and its docs in one commit or one pull request.

Pull requests are merged from a topic branch with a merge commit (`Merge pull request #N from ...`). To open one:

1. Branch from `main`.
2. Make the change with tests, and run the checks above for the parts you touched.
3. Fill in the pull request template: what changed, why, and how you verified it. Say what you did not verify.
4. Keep it small enough to review; open an issue first for a large change.

## Versioning and releases

Release versions are kept in lockstep across component manifests and verified by `go test ./tools/versionlockstep` (which also runs at the start of `.github/workflows/release.yml` on `v*` tags). Before cutting a `vX.Y.Z` tag, the release maintainer bumps all of the following in one commit:

| File | Field(s) | Notes |
| --- | --- | --- |
| `deploy/helm/aiplex/Chart.yaml` | `version`, `appVersion` | Both must equal `X.Y.Z` |
| `console/package.json` | `version` | Must equal `X.Y.Z` |
| `docs/kubernetes.md` | `version` in the chart download example | Must equal `X.Y.Z` |
| `authz/Cargo.toml` | `[package].version` | Must equal `X.Y.Z` (update `authz/Cargo.lock` if needed) |
| `CHANGELOG.md` | `## [X.Y.Z] - YYYY-MM-DD` | Dated heading required before tagging |

The Go binaries (`cmd/aiplex-cli` and `cmd/aiplex-api`) receive their version from the Git tag via GoReleaser `-ldflags` during the release workflow, so they do not store a separate hardcoded version file.

Maintainers can also run **Cut release** from the Actions tab on `main`.
Enter the new tag and the full commit SHA after CI passes on that commit.
The workflow checks the manifest versions and changelog, creates an annotated
tag without overwriting existing tags, and starts **Release** at that tag.
If dispatch fails after the push, run **Release** on the existing tag.
Wait for the installer smoke test and attestations to pass before publishing
the draft. Publishing triggers the usual Homebrew update.

To run an individual nightly fuzz target locally, for example:

```sh
go test -run='^$' -fuzz='^FuzzSettlementReplay$' -fuzztime=60s ./pkg/quotaplex
```

Keep any minimized reproducer as a regression test. The ordinary Go suite
runs the complete seed corpus. The nightly jobs spend their time on mutations.
