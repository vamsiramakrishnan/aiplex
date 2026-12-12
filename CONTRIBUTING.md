# Contributing to AIPlex

Keep changes focused and include tests. For public interface changes, check the [v1 compatibility policy](docs/compatibility.md) before regenerating contracts.

By contributing you agree that your contribution is licensed under the [Apache License 2.0](LICENSE) and that you will follow the [code of conduct](CODE_OF_CONDUCT.md). Report security issues privately, as described in [SECURITY.md](SECURITY.md).

## Build and run

You need Go 1.25 or newer (the version in `go.mod` wins) and `curl`. Run `make deps` to see which other tools each workflow needs.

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

### Console

```bash
npm --prefix console ci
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
