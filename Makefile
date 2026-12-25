# AIPlex — Unified Control Plane for AI Agent Interactions
#
# Quick start (Go only; no Docker or cloud account):
#   make build && bin/aiplex dev   Local API + mock model + mock MCP server
#   make demo         Scripted end-to-end run of `aiplex dev` (CI-safe)
#   make e2e          End-to-end tests against the real binaries
#   make examples-test  Run the examples in examples/ against `aiplex dev`
#   make deps         Check the tools each workflow needs
#   make test         Run all tests
#
# Full local stack (Docker: Firestore emulator, Postgres, Hydra, Kratos, OPA):
#   make dev          Start local services + API
#
# GCP deployment:
#   make infra        Terraform apply
#   make deploy       Helm install
#   make verify       Health check + status

# GoReleaser version, pinned for both local and CI use (ci.yml, release.yml and
# tools/release-smoke.sh use the same value). Bump deliberately, with all four in step.
GORELEASER_VERSION := v2.20.0

.PHONY: help build build-api build-cli build-egress-extproc test lint run-local dev deps clean demo e2e e2e-race e2e-replicas resilience examples-test release-smoke update-price-catalog \
        infra infra-plan infra-destroy deploy deploy-dry verify \
        docker-up docker-down console console-screenshots

# ─── Configuration ──────────────────────────────────────

BINARY_API     := bin/aiplex-api
BINARY_CLI     := bin/aiplex
BINARY_EXTPROC := bin/aiplex-egress-extproc
GO          := go
GOFLAGS     := -trimpath
VERSION     := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
AIPLEX_BUILD_COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
LDFLAGS     := -s -w -X main.version=$(VERSION) -X main.commit=$(AIPLEX_BUILD_COMMIT)

# ─── Help ───────────────────────────────────────────────

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

# ─── Build ──────────────────────────────────────────────

build: build-api build-cli build-egress-extproc ## Build all binaries

build-api: ## Build AIPlex API server
	$(GO) build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINARY_API) ./cmd/aiplex-api

build-cli: ## Build AIPlex CLI
	$(GO) build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINARY_CLI) ./cmd/aiplex-cli

build-egress-extproc: ## Build standalone Envoy ext_proc egress bridge
	$(GO) build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINARY_EXTPROC) ./cmd/aiplex-egress-extproc

install-cli: build-cli ## Install CLI to $GOPATH/bin
	cp $(BINARY_CLI) $(shell $(GO) env GOPATH)/bin/aiplex

# ─── Test ───────────────────────────────────────────────

.PHONY: build-broker qualify-broker
build-broker: ## Build the Linux endpoint broker and Cloud KMS enrollment tool
	$(GO) build $(GOFLAGS) -o bin/aiplex-broker ./cmd/aiplex-broker
	$(GO) build $(GOFLAGS) -o bin/aiplex-broker-enroll ./cmd/aiplex-broker-enroll

qualify-broker: ## Run local broker, GCP signer and replay tests on Linux
	$(GO) test -count=1 ./cmd/aiplex-broker ./cmd/aiplex-broker-enroll ./pkg/processproof/...
	$(GO) test -count=1 ./internal/api ./pkg/resources ./internal/registry ./internal/registry/sqlstore -run 'BAIC.*(Process|Device|Managed)|Nonce'
	$(GO) test -count=1 ./pkg/envoylite ./cmd/aiplex-cli -run 'EgressProxy'

test: ## Run all tests
	$(GO) test ./... -v -count=1

test-short: ## Run tests (short mode)
	$(GO) test ./... -short

test-coverage: ## Run tests with coverage report
	$(GO) test ./... -coverprofile=coverage.out -covermode=atomic
	$(GO) tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report: coverage.html"

sdk-test: ## Run the Python (sdk/python, in .venv) and TypeScript (sdk/typescript) SDK suites; installs their dependencies
	python3 -m venv sdk/python/.venv
	sdk/python/.venv/bin/pip install -q -e 'sdk/python[test]'
	sdk/python/.venv/bin/python -m pytest sdk/python -q
	cd sdk/typescript && npm ci --no-audit --no-fund && npm test

demo: ## Scripted first run of `aiplex dev`: agent, model, MCP, harness preview, usage (exits non-zero on failure)
	@bash tools/demo.sh

release-smoke: ## Build the release archive for this machine, install it with install.sh and run aiplex dev from it
	@bash tools/release-smoke.sh

e2e: ## End-to-end tests: real aiplex-api + aiplex CLI against local mock upstreams
	$(GO) test -tags e2e ./tests/e2e/ -count=1 -v

e2e-race: ## End-to-end tests with aiplex-api built with the race detector
	E2E_RACE=1 $(GO) test -tags e2e ./tests/e2e/ -count=1 -v

e2e-replicas: ## End-to-end tests on two API replicas and PostgreSQL (needs AIPLEX_TEST_POSTGRES_DSN)
	E2E_REPLICAS=2 $(GO) test -tags e2e ./tests/e2e/ -count=1 -v

resilience: ## Exercise quota recovery, provider outages and load against local fixtures
	$(GO) test ./internal/registry/sqlstore ./pkg/quotaplex -run '^Test((SQLite|Postgres)Resilience|QuotaPlexScale4kConcurrentPrincipals)' -count=1 -v
	$(GO) test -tags e2e ./tests/e2e -run '^Test(ResilienceProviderRecovery|ReliabilityAndRouting|RoutingQuotaDenialIsFinalByDefault)$$' -count=1 -v

examples-test: ## Run the examples in examples/ against `aiplex dev` (EXAMPLES_INSTALL_SDKS=1 installs the OpenAI SDKs temporarily)
	@bash examples/test.sh

update-price-catalog: ## Refresh both price catalogue snapshots to pinned upstream commits: make update-price-catalog [COMMIT=<litellm sha>] [MODELSDEV_COMMIT=<models.dev sha>] (default: current upstream heads)
	@commit="$(COMMIT)"; if [ -z "$$commit" ]; then commit=$$(git ls-remote https://github.com/BerriAI/litellm.git refs/heads/main | cut -f1); fi; \
	mdcommit="$(MODELSDEV_COMMIT)"; if [ -z "$$mdcommit" ]; then mdcommit=$$(git ls-remote https://github.com/sst/models.dev.git HEAD | cut -f1); fi; \
	echo "pinning litellm $$commit and models.dev $$mdcommit"; cd pkg/pricecatalog && $(GO) run ./gen -commit $$commit && $(GO) run ./genmodelsdev -commit $$mdcommit && $(GO) test . ./gen ./genmodelsdev -count=1

e2e-aiplex-tape: ## Run the AIPlex+Tape end-to-end demo as an in-process smoke test
	$(GO) test ./tests/... -run "AIPlexTape" -v -count=1

# ─── Lint ───────────────────────────────────────────────

.PHONY: check presubmit lint-go lint-console qualify behavior mutate simulate replay perf certify verify-histories cross-client
BASE ?= HEAD
export BASE CASE BINARY
GOLANGCI_VERSION := 2.15.0

check: ## Test changed Go packages and dependents since BASE (default HEAD)
	python3 -B tools/qualification/affected.py --base "$$BASE"

.PHONY: analyze
analyze: ## Analyze tenant, accounting and sandbox contracts with local doubles
	python3 -B tools/analyze.py --extended

lint-go: ## Run vet and the same Go lint checks as CI
	$(GO) vet ./...
	$(GO) vet -tags=e2e ./tests/e2e/...
	python3 -B tools/analyze.py
	@golangci-lint version | grep -Fq 'version $(GOLANGCI_VERSION) ' || { echo "Need golangci-lint v$(GOLANGCI_VERSION)"; exit 1; }
	golangci-lint run
	golangci-lint run --enable=gocyclo,funlen,errcheck --new-from-rev="$$BASE"

lint-console: ## Check React hooks, control flow and regex complexity
	npm --prefix console run lint

lint: lint-go lint-console ## Run Go and Console linters

.PHONY: voice-test
tools/voice/node_modules/.package-lock.json: tools/voice/package-lock.json
	npm --prefix tools/voice ci --no-audit --no-fund

voice-test: tools/voice/node_modules/.package-lock.json ## Test, lint and type check the aiplex voice page (cmd/aiplex-cli/voice)
	npm --prefix tools/voice test
	npm --prefix tools/voice run lint
	npm --prefix tools/voice run typecheck

presubmit: lint ## Run lint, Go race tests, Console tests, qualification tools and mutation checks
	$(GO) test -race -count=1 ./...
	npm --prefix console test
	python3 -B -m unittest discover -s tools/qualification -p 'test_*.py' -v
	$(MAKE) mutate

qualify: ## Run local enterprise acceptance with mock providers and strict p99
	bash tools/qualify_enterprise_agy.sh --hermetic

perf: ## Check 4,000 principals with the strict 5 ms p99 bound on an idle host
	bash tools/qualify_enterprise_agy.sh --perf

certify: ## Run enterprise scenarios against a prebuilt unified BINARY
	@test -n "$$BINARY" || { echo 'Pass BINARY=/path/to/aiplex'; exit 2; }
	bash tools/qualify_enterprise_agy.sh --artifact "$$BINARY"

cross-client: ## Use CLI and both SDKs against one local mock stack
	python3 -B tools/qualification/cross_client.py --binary "$${BINARY:-bin/aiplex}" --typescript

behavior: ## Verify required behavior across all runtime packages on Linux
	python3 -B tools/qualification/behavior.py

mutate: behavior ## Check that targeted regressions trip the intended assertions
	python3 -B tools/qualification/mutate.py

simulate: ## Exercise two quota engines with SQLite recovery, and replicas that share an OAuth session, under virtual time
	env -u AIPLEX_REPLAY_CASE $(GO) test ./internal/registry/sqlstore -count=1 -v -run '^TestSQLiteQuotaReplay$$'
	AIPLEX_SIMULATE_SCHEDULES="$${AIPLEX_SIMULATE_SCHEDULES:-100}" $(GO) test ./internal/connections -count=1 -v -run '^TestDelegatedSessionFleet$$'

replay: ## Replay one SQLite schedule or failing prefix, e.g. CASE=42:12
	@test -n "$$CASE" || { echo 'Pass CASE=seed or CASE=seed:steps'; exit 2; }
	AIPLEX_REPLAY_CASE="$$CASE" $(GO) test ./internal/registry/sqlstore -count=1 -v -run '^TestSQLiteQuotaReplay$$'

verify-histories: ## Verify fresh execution histories in Stateright (PostgreSQL if AIPLEX_TEST_POSTGRES_DSN is set)
	AIPLEX_STATERIGHT_WRITE_TRACE=0 AIPLEX_STATERIGHT_VERIFY=1 $(GO) test ./pkg/quotaplex ./internal/registry/sqlstore -count=3 -v -run '^Test(QuotaPlexMemoryStore|SQLiteQuotaPlex|PostgresQuotaPlex)Linearizability$$'

# ─── Run ────────────────────────────────────────────────

run-local: ## Run API server locally (HOST and PORT from the environment, default 0.0.0.0:8080)
	HOST=$${HOST:-0.0.0.0} PORT=$${PORT:-8080} LOG_LEVEL=debug \
		$(GO) run ./cmd/aiplex-api

dev: docker-up run-local ## Start local deps + API server

# ─── Dev with Tape ──────────────────────
#
# Brings up the full AIPlex ↔ Tape pipeline locally:
#   1. Builds tape-server from the sibling durable-agents checkout
#      (or skips with a clear error if it's not there).
#   2. Starts tape-server on 127.0.0.1:7878 in the background.
#   3. Starts the AIPlex API with TAPE_URL + TAPE_INGEST_TOKEN wired.
# The user runs the agent + sink separately (see
# examples/aiplex-tape-treasury/README.md). Ctrl-C kills both.
TAPE_REPO ?= ../durable-agents
TAPE_BIN  ?= $(TAPE_REPO)/tape/server/target/release/tape-server
TAPE_INGEST_TOKEN ?= dev-token-aiplex-tape

dev-tape: ## Start AIPlex API with tape-server alongside (full pipeline locally)
	@if [ ! -d "$(TAPE_REPO)" ]; then \
		echo "✗ Tape repo not at $(TAPE_REPO). Clone vamsiramakrishnan/durable-agents alongside this repo."; \
		exit 1; \
	fi
	@if [ ! -x "$(TAPE_BIN)" ]; then \
		echo "→ Building tape-server (one-time)..."; \
		cd $(TAPE_REPO)/tape/server && cargo build --release; \
	fi
	@echo "→ Starting tape-server on 127.0.0.1:7878..."
	@$(TAPE_BIN) --listen 127.0.0.1:7878 --store "sqlite:/tmp/aiplex-dev-tape.db" >/tmp/tape-server.log 2>&1 & \
		TAPE_PID=$$!; \
		echo "  tape-server PID=$$TAPE_PID (logs: /tmp/tape-server.log)"; \
		trap "echo '→ Stopping tape-server'; kill $$TAPE_PID 2>/dev/null" EXIT INT TERM; \
		sleep 1; \
		echo "→ Starting AIPlex API with TAPE_URL + TAPE_INGEST_TOKEN wired..."; \
		HOST=0.0.0.0 PORT=8080 LOG_LEVEL=debug \
		TAPE_URL=tape://127.0.0.1:7878 \
		TAPE_INGEST_TOKEN=$(TAPE_INGEST_TOKEN) \
		TAPE_INGEST_RPS=1000 \
		$(GO) run ./cmd/aiplex-api

# ─── Docker Compose (Local Dev) ─────────────────────────

docker-up: ## Start local development services
	docker compose up -d
	@echo ""
	@echo "Services running:"
	@echo "  Firestore: localhost:8086"
	@echo "  PostgreSQL: localhost:5432"
	@echo "  Hydra:      localhost:4444 (public), localhost:4445 (admin)"
	@echo "  Kratos:     localhost:4433 (public), localhost:4434 (admin)"
	@echo "  OPA:        localhost:8181"

docker-down: ## Stop local development services
	docker compose down

docker-clean: ## Stop and remove all local data
	docker compose down -v

# ─── Console (React) ────────────────────────────────────

console: ## Build React console
	cd console && npm ci && npm run build
	@echo "Console built: console/built/ (run make build-cli to embed it in bin/aiplex)"

console-screenshots: build ## Regenerate the Console screenshots in docs-site/static/img/console (fresh local stack, seeded)
	@[ -f console/built/index.html ] || (cd console && npm ci && npm run build)
	@work=$$(mktemp -d) && trap 'console/e2e/run.sh stop "$$work"' EXIT && \
	  echo "harness workdir (logs): $$work" && \
	  export AIPLEX_CATALOG_SEED_FILE=$(CURDIR)/console/e2e/docs/catalog.json TAPE_INGEST_TOKEN=docs-tape-ingest \
	    QUOTA_TARIFF=1 API_PORT=18170 CONSOLE_PORT=19170 && \
	  console/e2e/run.sh start "$$work" && \
	  node console/e2e/docs-screens.mjs --harness "$$work/harness.json" --console http://127.0.0.1:19170 $(SCREENSHOT_ARGS)

console-dev: ## Start React dev server
	cd console && npm run dev

# ─── Infrastructure (Terraform) ─────────────────────────

infra-plan: ## Preview infrastructure changes
	cd deploy/terraform && terraform init && terraform plan

infra: ## Apply infrastructure (GKE, AlloyDB, Firestore, etc.)
	cd deploy/terraform && terraform init && terraform apply

infra-destroy: ## Destroy all infrastructure (use with caution)
	@echo "This will destroy ALL GCP resources. Ctrl+C to abort."
	@sleep 5
	cd deploy/terraform && terraform destroy

# ─── Deploy (Helm) ──────────────────────────────────────

deploy-dry: ## Dry-run Helm install
	helm install aiplex deploy/helm/aiplex \
		--namespace aiplex-system --create-namespace \
		--dry-run --debug

deploy: ## Deploy AIPlex to GKE via Helm
	helm upgrade --install aiplex deploy/helm/aiplex \
		--namespace aiplex-system --create-namespace \
		--wait --timeout 10m

deploy-dev: ## Deploy with dev overlay values
	helm upgrade --install aiplex deploy/helm/aiplex \
		--namespace aiplex-system --create-namespace \
		--values deploy/helm/aiplex/values.yaml \
		--values deploy/helm/aiplex/values-dev.yaml \
		--wait

deploy-prod: ## Deploy with prod overlay values
	helm upgrade --install aiplex deploy/helm/aiplex \
		--namespace aiplex-system --create-namespace \
		--values deploy/helm/aiplex/values.yaml \
		--values deploy/helm/aiplex/values-prod.yaml \
		--wait --timeout 10m

undeploy: ## Remove AIPlex from GKE
	helm uninstall aiplex --namespace aiplex-system

# ─── Verify ─────────────────────────────────────────────

verify: build-cli ## Run health check + status
	./$(BINARY_CLI) health
	@echo ""
	./$(BINARY_CLI) status

# ─── Dependencies ───────────────────────────────────────

setup: ## Install tools + CLI, run aiplex init
	@chmod +x setup.sh && ./setup.sh

deps: ## Check the tools each workflow needs
	@need=$$(sed -n 's/^go \([0-9.]*\).*/\1/p' go.mod); \
	if command -v go >/dev/null 2>&1; then \
		have=$$(go env GOVERSION | sed 's/^go//'); \
		if [ "$$(printf '%s\n%s\n' "$$need" "$$have" | sort -V | head -1)" = "$$need" ]; then echo "  [ok]   go $$have (go.mod needs $$need)"; \
		else echo "  [FAIL] go $$have is older than $$need (go.mod); install a newer Go: https://go.dev/dl"; fi; \
	else echo "  [FAIL] go not found; install Go $$need+: https://go.dev/dl"; fi
	@echo "  Local (aiplex dev, make demo, make e2e): Go only."
	@for t in node:"Console build (make console)" docker:"make dev" terraform:"cloud infrastructure" helm:"cloud deploy" kubectl:"cloud deploy" gcloud:"cloud deploy"; do \
		name=$${t%%:*}; use=$${t#*:}; \
		if command -v $$name >/dev/null 2>&1; then echo "  [ok]   $$name ($$use)"; else echo "  [--]   $$name not found (only needed for $$use)"; fi; \
	done

# ─── Release ────────────────────────────────────────────

release-tool: ## Install the pinned goreleaser ($(GORELEASER_VERSION)) into GOPATH/bin
	$(GO) install github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION)

release-check: ## Validate .goreleaser.yaml
	goreleaser check

release-dry: ## Build release archives locally into dist/ (no publish, docker, signing, SBOM)
	goreleaser release --snapshot --clean --skip=publish,docker,sign,sbom

release: ## Publish a release from the current tag (CI does this on a v* tag; requires GITHUB_TOKEN)
	goreleaser release --clean

# ─── Clean ──────────────────────────────────────────────

clean: ## Remove build artifacts
	rm -rf bin/ aiplex-api aiplex-cli dist/ coverage.out coverage.html
	$(GO) clean -cache
