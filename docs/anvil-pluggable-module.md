# Anvil as a Pluggable Module for AIPlex and Branchyard

For the shipped integration, see [Connect an Anvil SDK](anvil-mcp.md) and [Kubernetes and Istio](kubernetes.md). The proposal below predates that integration. Multi-tenant fleet federation, shared approval protocols and catalogue exchange remain design work.

This design specifies the exact changes needed in [Anvil](https://github.com/vamsiramakrishnan/anvil) so that one Anvil runtime, bundle format, and fleet gateway plugs cleanly into **both** [AIPlex](https://github.com/vamsiramakrishnan/aiplex) (the org-wide control plane for models, tools, agents, skills, identity, and budgets) and [Branchyard](https://github.com/vamsiramakrishnan/branchyard) (the multi-agent branch runner and meta-harness).

## Original design constraints

The original integration used **two incompatible, host-specific paths**:

| Dimension | Current Branchyard path (`anvil` PR #91 / contract v2) | Current AIPlex path (`pkg/deployment/anvil.go`) | Friction |
| --- | --- | --- | --- |
| **Inbound auth** | Hardcoded `ANVIL_INBOUND_AUTH_MODE=branchyard` (`packages/mcp-runtime/src/inbound-auth.ts`) requiring `by_grants`, `by_tenant`, `by_purpose="connect"`, `by_manifest` | Subprocess env `ANVIL_PRINCIPALS` synthesized per `anvil run` call | One Anvil fleet cannot authenticate both AIPlex access-point tokens and Branchyard turn tokens, nor multi-tenant issuers |
| **Vault owner key** | Hardcoded `by:v1:sha256([iss, by_tenant, sub])` (`branchyardCredentialOwner`) | Operator-owned subprocess env / host secrets | AIPlex MCPlex OAuth connections and Branchyard user connections cannot share one org vault |
| **Execution lifecycle** | Long-lived HTTP fleet (`anvil serve mcp --fleet --http`) over MCP + `POST /call/<tool>` | Fresh Node.js subprocess (`anvil run --input <file> --mcp direct`) per call | Cold-start overhead on AIPlex; no shared quota/policy extension hook on fleet routes |
| **Discovery & packaging** | Local `anvil` CLI shells out to `anvil package harness`, `connectors index`, `connectors compose`; `install --from` takes a local dir only | Host-local bundle directories pinned in `AIPLEX_CONNECTIONS_FILE` | Both hosts require local Node + Anvil trees on disk; no HTTP/OCI catalog pull or SkillsPlex integration |
| **Approvals & effects** | `X-Anvil-Effect` header + `_meta.stage` + `by_grants[].confirm="allow"` (ADR-0030) | `--dry-run` plan digest + host `ApprovalVerifier` + `ResourceJournal` | Two unrelated confirmation and audit protocols over the same AIR semantics |
| **Deployment target** | `anvil deploy gateway --branchyard-url ...` hardcodes Branchyard env & file vault | `anvil deploy cloud-run\|kubernetes` emits plan-only single-bundle files | No `anvil target aiplex` emitter and no host-neutral fleet deployment |

## Six Concrete Changes in Anvil

### 1. Host-Neutral Federated Inbound Auth & Grant Adapter (`anvil.host-auth/v1`)

**Files to change in Anvil:** `packages/mcp-runtime/src/inbound-auth.ts`, `packages/mcp-runtime/src/inbound-claims.ts`, `packages/runtime/src/grants.ts`, `packages/cli/src/commands/serve-fleet-http.ts`.

- Replace the hardcoded `"branchyard"` branch inside `InboundAuthMode` with a pluggable **`federated`** mode supporting **multiple trusted issuers simultaneously** (`ANVIL_INBOUND_ISSUERS_FILE` or extension-registered `HostAuthProfile`s), with built-in presets for `aiplex`, `branchyard`, and `oidc`.
- Normalize host-specific claims into one neutral `VerifiedHostCaller` struct:
  - `authority` (issuer / trust domain)
  - `tenant` (mapped from `aiplex:tenant:<id>` / `tenant_id` / `by_tenant`; never optional on multi-tenant fleets)
  - `subject` + optional RFC 8693 `actor` (`act.sub`)
  - `purpose`: `"invoke"` | `"connect"` (mapping `by_purpose="connect"` or scope `anvil:connect`)
  - `grants`: neutral `GrantEntry[]` (parsed from `by_grants`, `anvil_grants`, or mapped from AIPlex MCP scopes `mcp:tools:<connector>:*`)
  - `auditContext`: opaque low-cardinality string map (`branch`, `turn`, `dag`, `manifest`, `access_point`, `request_id`) written verbatim to audit lines.
- Generalize vault owner keys to `v2:sha256([authority, tenant, subject])` while keeping a read-only fallback for existing `by:v1:...` vault records so existing Branchyard deployments upgrade without data loss.

### 2. Fleet-Level Extension Slots (`FleetExtension`)

**Files to change in Anvil:** `packages/runtime/src/extensions.ts`, `packages/mcp-runtime/src/fleet.ts`, `packages/cli/src/commands/serve-fleet-http.ts`.

Today `RuntimeExtension` hooks (`policy`, `observer`, `ledgers`, `credentials`, `transport`, `identityAuthorizers`) only attach inside single-bundle `ExecuteContext`. Promote extensions to first-class **fleet hooks**:

- `inboundAuth`: register custom token verifiers (e.g., AIPlex SPIFFE/mTLS or Branchyard local `KeyRing`) without forking `inbound-auth.ts`.
- `quota`: `reserve(ctx) -> Lease` / `settle(lease, outcome)` / `release(lease)` hooks around tool dispatch, matching AIPlex QuotaPlex's `Prepare`/`ObserveUsage` semantics fail-closed.
- `tenantCatalog`: dynamic per-tenant bundle lookup (`resolveBundle(tenant, connectorId)`) so multi-tenant gateways mount and revoke tenant bundles without process restarts.
- `audit`: structured sink receiving `ExecutionRecord` plus `auditContext`, `effect`, `request_id`, and W3C `traceparent`.

### 3. Multi-Tenant Fleet Router & Embedded Worker Mode

**Files to change in Anvil:** `packages/cli/src/commands/serve-fleet-http.ts`, `packages/cli/src/commands/serve.ts`, `packages/cli/src/commands/run.ts`.

- Support **tenant-scoped bundle mounting** where a bundle directory or catalog entry is bound to a verified tenant ID (matching AIPlex's `resources.Store` tenant partitioning and Branchyard's `TenantPolicy`). A caller in tenant A receives `404` for bundles mounted only for tenant B; cross-tenant idempotency keys are prefixed with `[tenant, principal, connector, operation]`.
- Add a **persistent worker mode** (`anvil worker --socket <unix-path>` or `--stdio-jsonrpc`) speaking the same pinned-bundle `plan` / `execute` / `tools/list` / `tools/call` protocol as `anvil run` — allowing AIPlex's `pkg/deployment` and `pkg/toolexec` (as well as Branchyard's local gateway) to invoke Anvil with zero Node.js cold-start latency while keeping strict `bundleHash` verification and process isolation.

### 4. HTTP/OCI Catalog API & SkillsPlex-Compatible Packaging

**Files to change in Anvil:** `packages/cli/src/commands/harness-package.ts`, `packages/cli/src/commands/package-oci.ts`, `packages/cli/src/commands/install.ts`, `packages/cli/src/commands/serve-fleet-http.ts`.

- Expose a read-only **Catalog & Package HTTP API** on the fleet gateway (authorized by the caller's verified grants):
  - `GET /v1/catalog/connectors` — lists granted connectors, `bundle_hash`, `icon`, `certificationStatus`.
  - `GET /v1/catalog/connectors/{id}/search.json` — serves canonical `anvil.search/v1`.
  - `GET /v1/catalog/connectors/{id}/skill` — serves lean `SKILL.md` + `reference/`.
  - `GET /v1/catalog/connectors/{id}/package.tar.gz` — immutable digest-pinned harness package.
- Let Branchyard implement a `RemoteCatalogPackager` against this API (or OCI registry pull) behind its existing `Packager` trait (`crates/branchyard/src/connectors/packager.rs`), eliminating the requirement for local `node` + `anvil` CLI on every Branchyard host or worker.
- Teach `anvil package` to emit a **SkillsPlex-compatible skill bundle** (canonical `aiplex-skill-bundle-v1\0` SHA-256 digest over `SKILL.md`, `search.json`, and `schemas/`), so Anvil connector skills can be published to AIPlex `SkillsPlex`, attested/quarantined centrally, and pulled into Branchyard via `by skills pull`.
- Finish `anvil install --from oci://...` and make the installed `bin/anvil` launcher self-contained (not dependent on the installing source checkout).

### 5. Unified Plan → Approve → Execute → Effect Receipt Contract

**Files to change in Anvil:** `packages/cli/src/commands/serve-fleet-rest.ts`, `packages/mcp-runtime/src/effects.ts`, `packages/runtime/src/executor.ts`.

Unify Branchyard's effect contract (`ADR-0030`) and AIPlex's deployment provider contract (`docs/anvil-deployment-provider.md`) into one wire protocol:

- Add `POST /plan/<tool>` (and MCP `_meta.anvil.plan = true`): runs dry-run policy + validation and returns a canonical `plan_digest` binding `(bundleHash, operationId, canonicalInputDigest, targetOrigin, effectClass)`.
- Accept a signed **`X-Anvil-Approval`** receipt (or `_meta.anvil.approval`) bound to `plan_digest` on `POST /call/<tool>` and MCP `tools/call`:
  - AIPlex mints it from `POST /api/v1/network/plans/{digest}/approve`.
  - Branchyard mints it from its human approval deck (`[approvals]` / `Needs you`).
- Always return uniform structured headers (`X-Anvil-Operation-Id`, `X-Anvil-Bundle-Hash`, `X-Anvil-Effect`, `X-Anvil-Ledger-Outcome`) and propagate W3C `traceparent` + `X-Client-Request-Id`, so both AIPlex's UsageLedger/InspectionPlex and Branchyard's EffectProxy/Trajectory consume identical evidence.

### 6. Host-Agnostic Deployment & `anvil target aiplex`

**Files to change in Anvil:** `packages/cli/src/commands/deploy-gateway.ts`, `packages/cli/src/commands/target/`, `packages/generators/src/`.

- Generalize `anvil deploy gateway` from `--branchyard-url` only to `--host aiplex|branchyard|multi` with `--issuer`, `--jwks-uri`, `--vault-backend firestore|file`, and optional `--aiplex-url` (for OTLP export via `ANVIL_OTEL_EXPORTER=otlp`).
- Add **`anvil target aiplex <bundle>`** (parallel to `anvil target gemini-enterprise`) that emits:
  1. An AIPlex `ToolConnection` spec (with pinned upstream endpoint, `AllowedTools`, read-only/mutation metadata, and `bundleHash` provenance) ready for `aiplex resources apply tool-connection`.
  2. Starter CEL `toolpolicy.Rule` entries derived from AIR risk/confirmation rules.
  3. A `SkillsPlex` skill bundle ready for `aiplex skills publish` (or `by skills publish`).
  4. An optional `deployment-intent` binding for infrastructure bundles (`aiplex infra`).

## Resulting Three-System Topology

```text
Developer / Branchyard Server (multi-tenant)
   │  Ed25519 turn-token (or token-proxy)
   ▼
AIPlex Access Point (/ap/<id>/...)  ◄─── aiplex org apply + render-branchyard
   ├── LLMPlex  → Models (QuotaPlex + UsageLedger + OTLP)
   ├── SkillsPlex / AgentPlex → Attested skills (incl. Anvil connector skills) & shared agents
   └── MCPlex   → Pluggable Anvil Fleet Gateway (federated auth, QuotaPlex hook, Firestore+KMS vault)
                    ├── Compiled enterprise APIs (OpenAPI, SOAP, gRPC, GraphQL)
                    ├── Unified Plan → Approve → Execute → X-Anvil-Effect receipts
                    └── HTTP/OCI Catalog → Branchyard RemoteCatalogPackager & tools search
```

In local/standalone mode, Branchyard can still connect directly to an Anvil fleet gateway using the exact same `anvil.host-auth/v1` and `X-Anvil-Effect` contracts; in org-wide mode, AIPlex sits in front as the default control plane for models, skills, agents, budgets, telemetry, and Anvil-compiled enterprise tools.
