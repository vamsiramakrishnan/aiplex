# Project status: what is implemented, and what is not

AIPlex is **pre-1.0**. Interfaces, flags and output formats can change between releases. This page is the inventory behind the short status summary in the [README](../README.md): what exists, where each part stops, and what has and has not been run against live services.

For the meaning of the module names used below (LLMPlex, MCPlex and so on), see [naming and glossary](naming.md).

## Components

| Component | Language | State |
| --- | --- | --- |
| AIPlex API (`cmd/aiplex-api`) | Go | Runs locally in memory or SQLite WAL (`aiplex dev --persist`). Supports pluggable storage backends (`memory`, `sqlite`, `postgres`, `firestore`) via `AIPLEX_STORAGE_BACKEND`. SQLite WAL is covered by race-enabled unit/integration tests; PostgreSQL uses the shared `internal/registry/sqlstore` dialect engine; Firestore is covered against the Firestore emulator. Neither managed PostgreSQL nor managed Firestore has been run live in this repository. |
| AIPlex CLI (`cmd/aiplex-cli`) | Go | Builds and passes tests. Includes `aiplex dev` (with `--persist`), `aiplex mdm export`, `aiplex envoylite render`, `aiplex export`, and read-only enterprise MDM config fallback. |
| Console (`console/`) | React and TypeScript | Admin interface for single- and multi-tenant systems: Overview, the module screens, Tenants, Integrations (IAP, WIF, EnvoyLite, MDM, OTel), Audit log with NDJSON export, alert webhooks, Networking (read-only; plans are approved and run with `aiplex infra`), Platform and the price catalog importer. Screens follow [`console/DESIGN.md`](../console/DESIGN.md), and `console/src/__tests__/design_system.test.ts` enforces it. Embedded in the CLI binary when built first (`make console`). Screens are tested against mocked APIs; `console/e2e` drives the built Console against a local API. |
| `aiplex-authz` (`authz/`) | Rust | Scope and `/ap/<id>/...` authorization for the gateway `ext_authz` hook; supports RS256, ES256 (Google IAP), and ES384 with per-key algorithm pinning, opt-in `X-Goog-Iap-Jwt-Assertion`, and `x-jwt-sub` header injection; has its own tests in CI. |
| Go SDK (`sdk/`) | Go | Client for the API. |
| Python and TypeScript SDKs (`sdk/python/`, `sdk/typescript/`) | Python, TypeScript | Unpublished clients for the API: reads, and the admin writes the Go SDK has (budgets, model surfaces, tool connections, hook policies, usage configuration). Run against canned servers and the local development stack only (`make sdk-test`); `examples/` has one example for each. |
| Deployment (`deploy/`) | Terraform, Helm, Kubernetes, Ory config | Helm charts (including `api.storage` and `api.iap`) and vendor-neutral `deploy/observability/` manifests (OTel Collector, ServiceMonitor, PrometheusRule, Grafana dashboard). Helm charts are linted in CI; no deployment to a live cloud project is recorded in this repository. |
| Docs site (`docs-site/`) | Docusaurus | Builds with broken links as errors. |

## Modules

| Module | What it does | Boundary |
| --- | --- | --- |
| **MCPlex** | Connect tools, register OAuth clients, authorize users and invoke configured tools | Tool connections, delegated OAuth, eight upstream auth types, allow/deny and read-only tool policy, and stateless JSON/finite-SSE execution. Registration alone does not execute or meter a tool. |
| **A2APlex** | Invoke native cloud agents, publish and share versioned reusable agents, and inspect delegation history | Google Reasoning Engines, Google Gemini Enterprise (`discoveryengine.googleapis.com`), AWS Bedrock/AgentCore, Foundry and Copilot connections, companion `agent-connection` sharing policies, immutable declarative/delegating `SharedAgent` versions with pinned `skill_refs`, actor-separated sessions and reported delegation chains. `aiplex dev` seeds one connection to a mock agent runtime on loopback. Opaque agent-internal model/tool calls need their own instrumentation. |
| **LLMPlex** | Configure model routes/surfaces and forward native model operations | HTTP/SSE/Live protocols, client wire facades, OpenAI/Anthropic/Azure (including Azure AI Foundry Anthropic Messages)/Bedrock (including Inference Profile ARNs and Mantle)/OpenAI-compatible/Gemini Developer provider surfaces, media and [batch](model-batches.md) operations, and stateful resource ownership. Available protocols and models are explicit operator configuration. |
| **ClientPlex** | Connect Antigravity, Codex, Gemini CLI and Claude clients to supported model endpoints | Client profiles, saved registrations, protocol checks and reviewed configuration fragments, built from the same code as `aiplex connect --write`. A registration field is used, refused, or named in a plan warning; `allowed_models` is not enforced by the client configuration. ClientPlex itself writes no workstation files, installs no clients, issues no credentials and grants no model access; the CLI's opt-in `aiplex connect --write` edits the client's config file ([harness onboarding](harness-onboarding.md)), and `aiplex mdm export` / the MDM Fleet Studio renders zero-secret Jamf/Kandji/Intune/FleetDM/OS packages ([enterprise integrations](integrations-iap-wif-envoylite-mdm.md)). A rendered plan stays `configured-unverified` until the installed client, provider access and deployment are qualified. |
| **SkillsPlex** | Publish, share, fork and pull content-addressed `SKILL.md` bundles, discover deployed skills and inspect invocation history | Canonical SHA-256 immutable bundle versions, tenant/group/principal/agent share grants, digest-pinned earned trust tiers, managed `skillsplex` ledger recording, plus deployed skill manifests and attributed audit records. |
| **QuotaPlex** | Share budgets and admission controls across supported execution paths | Allocations, multi-interval rolling/tumbling/calendar windows, per-principal/per-actor partitions, precedence overrides, prices, funding, budget holds, admitted rates, permits, scheduling and settlement. Opt-in; only explicitly covered paths are protected. |
| **InspectionPlex** | Preview effective hook policies and explain which rules ran on a managed request | The receipt names the executed policy revision when available. Its aggregate covers all runs. The selected backend attempt determines whether AIPlex withheld the response. See [inspection and request evidence](inspection-and-request-evidence.md). |
| **Networking** | Prepare private connectivity, identity and egress configuration | Native network artifacts and optional reviewed Anvil execution. Saved intent, successful apply and observed readiness are separate states. |

The shared identity layer verifies workforce, workload, native-agent, opt-in Google Cloud IAP (with BeyondCorp `google.access_levels`), and RFC 7662 STS introspected credentials, brokers outbound WIF/STS and service-account impersonation tokens (`gcp-wif-sts`, `gcp-sa-impersonation`, `azure-wif`, `aws-sts-web-identity`, plus `token_file` and `gcp_metadata_id_token` subject token sources), enforces registered `Agent.AllowedScopes` ceilings on delegated actors, and keeps principal and actor memberships separate. Agent tokens verify with RS256, ES256 and ES384, each bound to its key type, and with EdDSA (Ed25519) for the `branchyard` federation preset only; the gateway authorizer `aiplex-authz` verifies RS256, ES256, and ES384 with per-key algorithm binding and opt-in IAP ES256 assertions. Identity also connects native Google Agent Registry/IAM, AWS AgentCore Identity and Microsoft Entra Agent ID through scoped inventory, reviewed policy plans and durable apply receipts ([native governance](native-agent-governance.md)). See [module contracts](modules.md).

## Gateway features

| Feature | What it does | Guide |
| --- | --- | --- |
| Request hooks | Redact, size-limit or refuse prompts, responses and tool calls; HTTP sidecar hooks; dedicated-identity Model Armor block decisions; buffered inspection of supported responses | [request hooks](request-hooks.md) |
| Enforced ingress | Opt-in required access-point admission and pinned IAP assertions; Envoy AP-only routes and external-processing configuration | [enforced egress](enforced-egress.md) |
| Routing, retry, fallback, cache | Priority, weighted or lowest-cost backend order; retries and fallback; circuit breakers; opt-in exact-match response cache | [reliability and routing](reliability-and-routing.md) |
| Budgets | Multi-interval (rolling, tumbling, custom-anchor calendar), shared or per-principal/per-actor budgets with override precedence across models, tools (`include_tool_calls`), native/shared agents (`include_agent_calls`) and skill pulls (`include_skill_calls`) | [budgets](budgets.md) |
| Tool, skill & agent policy rules | CEL expressions over tool calls, skill bundles (`skill_rules`) and agents (`agent_rules`), including `trust` facts and dry runs | [policy rules on tool calls](tool-policy-rules.md) |
| Sharing and earned trust | Tenant-scoped visibility (`private`, `shared`, `tenant`), explicit grants, lineage forks, and Sybil-resistant digest-pinned trust tiers (`quarantined`..`verified`) from managed ledger telemetry | [A2A and Skills](a2a-skills-audit.md#managed-shared-skills-shared-agents-and-earned-trust), [access points](access-points.md) |
| MCP Registry import | Import streamable-HTTP remotes from the official registry as tool connections | [MCP Registry import](mcp-registry-import.md) |
| Harness telemetry | Claude Code, Codex, Gemini CLI and Antigravity usage over OTLP, recorded as `reported` ledger records | [harness onboarding](harness-onboarding.md), [observability](observability.md) |
| Price catalogue | Two pinned snapshots (LiteLLM, models.dev); backfill prices records written before a price existed | [usage ledger](usage-ledger.md) |
| Antigravity & WIF token proxy | `connect --write` writes its MCP server list; `aiplex auth token-proxy` injects rotating WIF/OIDC Bearer tokens on loopback for clients without a credential helper | [harness onboarding](harness-onboarding.md) |
| Branchyard | An access point as the model backend of Branchyard's per-turn model gateway: `connect --client branchyard` writes the backends into `branchyard.toml`, response headers mark AIPlex's own refusals and name the request, usage records can be found by the caller's request id, and a federation preset lets a Branchyard server authenticate with a token it signs | [Branchyard](branchyard.md) |
| Python and TypeScript SDKs | Unpublished clients for the API | [Python](../sdk/python/README.md), [TypeScript](../sdk/typescript/README.md) |
| Request lifecycle | The order of checks for models and tools | [request lifecycle](request-lifecycle.md) |
| Pluggable storage & OTel pack | SQLite WAL, PostgreSQL (Cloud SQL/AlloyDB/RDS/Aurora/Azure/Neon), Firestore, and vendor-neutral OTel Collector/ServiceMonitor/PrometheusRule/Grafana manifests | [storage and databases](storage-and-databases.md), [observability](observability.md) |
| Persistent audit, tenants & alerts | Content-free control-plane audit log with SIEM NDJSON export (persisted by the SQLite and PostgreSQL backends; in memory otherwise), single- and multi-tenant directory management, and HMAC-SHA256 alert webhooks. A tenant's `suspended` status blocks new managed execution at admission and before dispatch ([tenant authority](tenant-authority.md)). Not yet: nothing sends budget or policy alert events, so a webhook receives only the test ping; suspending a tenant does not cancel an already dispatched stream or external work. | [storage and databases](storage-and-databases.md) |
| IAP, WIF, EnvoyLite & MDM | Google Cloud IAP verification, SSRF-guarded OIDC discovery + multi-cloud IaC, standalone EnvoyLite bundles, and zero-secret Jamf/Kandji/Intune/FleetDM MDM packages | [enterprise integrations](integrations-iap-wif-envoylite-mdm.md) |
| 3P paid gateway comparison | Feature-by-feature comparison against commercial AI gateways under Apache 2.0 forever | [enterprise AI gateways comparison](comparisons/enterprise-ai-gateways.md) |

## QuotaPlex

QuotaPlex supports unequal token, money and request allocations, independent human and agent attribution, fixed, anchored, aligned rolling (up to 32 sub-buckets) and custom-anchor calendar periods, explicit budget loans, atomic admission, rate limits, concurrency and weighted scheduling. LLMPlex, MCPlex and A2APlex keep their native protocols; QuotaPlex owns admission and accounting. A request-count profile measures the managed exchange; it does not measure an async job's lifetime or an agent's internal work.

| Capability | Implemented | Still missing |
| --- | --- | --- |
| Membership | Verified group claims, a signed authority, RFC 7662 STS introspection, and on-demand directory group lookups for user identity providers (Entra, Google Cloud Identity, Okta); independent principal/actor views | Native directory synchronization and distributed revocation event consumers |
| Allocations | Unequal budgets, multi-window (`windows[]`), aligned rolling (up to 32 sub-buckets) and custom-anchor calendar periods, `per_principal` / `per_actor` dynamic partitions, `override_group` precedence, exact prices, and explicit loans | Split charging, currency conversion, automatic lending and population rebalance |
| Model/tool metering | Supported native text profiles, with each provider format's observation status in the [usage-format coverage matrix](reference/usage-formats/coverage.md); media-unit and batch-usage bindings ([batches](model-batches.md)); stateless JSON/finite-SSE tool call counts; WebSocket sessions as one request-count admission with advisory usage, or per-response and allowance-window token metering on opt-in surfaces ([details](model-providers.md#websocket-sessions)); live voice sessions by session seconds on opt-in surfaces ([details](model-metering-profiles.md)); cache-write tokens per time-to-live; a tool call's response bytes and duration, recorded always and metered by the opt-in `tool-usage` profile ([details](quotaplex-integration.md)); advisory usage for Nova, Titan Text and Llama 3 Bedrock `InvokeModel` bodies | Async job billing, Gemini Live audio by time, cache and server-tool profiles, tool rows, and token metering (exact, or for streams) for non-Messages Bedrock InvokeModel bodies |
| Recovery | Durable evidence, restart-safe settlement and reviewed reconciliation | Native provider status/usage lookup adapters; long-running renewal and acknowledged cancellation |
| Enforcement coverage | Exact bindings on supported managed API paths; access-point QoS that fails closed without a covering control | Automatic Envoy/direct-route interception and authenticated remote admission/settlement RPC |
| Operations | Policy preview/export, attempt/balance inspection, loans and corrections in API/CLI/Console; a report of attempts left in the unknown state (count, age and exposure held, as an API filter, a CLI command, gauges and a threshold warning) | Isolated shadow evaluation, runtime coverage qualification and notification delivery for aging unknown exposure |
| Throughput | Shared admitted-demand rates, concurrency and atomic weighted capacity admission; opt-in provider-limit cooldown and headroom gate per surface and replica ([details](model-providers.md#capacity-policy)) | Provider capacity reservation, stream token pacing, preemption and provider minimum-throughput guarantees |

Existing Envoy routes and direct provider calls do not automatically pass through this quota path. Admitted tokens/s and requests/s are separate from actual provider generation throughput. Hard limits need verified provider bounds, prices, identity sources and routing for each enabled profile.

## Usage coverage

The [usage-format coverage matrix](reference/usage-formats/coverage.md) lists, per provider, surface and transport, whether usage is `exact`, `advisory` or `unsupported`. It has 50 exact rows, 13 advisory and 4 unsupported. "Exact" means the gateway reproduces the recorded fixture; the fixtures are recorded or documented provider responses, not live calls.

## Validation

What has been validated, from the repository's own tests and CI:

- Go unit and integration tests, an end-to-end suite that runs the real `aiplex-api` and `aiplex` binaries against local mock upstreams (`make e2e`), and a scripted first run (`make demo`).
- Provider usage formats replayed from fixtures built from provider documentation.
- Firestore transactions and recovery against the official Firestore emulator, and budgets on the Firestore stores with two engines sharing them (no overshoot under concurrent admission, one settlement or release per hold, one threshold event, unknown cost counted as unknown, the same balances after a restart).
- Console tests and build, Helm lint, Rust tests, and JSON schema checks.
- Generated Envoy configuration in an actual Envoy container against local HTTP
  and gRPC fixtures: large prompts, credential/query isolation, original-method
  authorization, request and buffered-response denial, AP-only routes, exact
  health exceptions, and processor outage. The dedicated CI job records the
  runtime image digest; it does not deploy a production inspection service.
- Config merge, diff, backup and undo for the three client files, the stdio MCP server, OpenTelemetry export to an in-process OTLP receiver, the Google Cloud preflight against a fake Google API, and the price catalogue import. Each uses isolated homes, fixtures or fakes.

Exercised against live services ([details](model-providers.md#exercised-against-live-providers), [harness onboarding](harness-onboarding.md#validation-status)):

- The Gemini Developer API and z.ai (as `openai-compatible` and through the `anthropic` provider). Ledger usage matched the provider's responses.
- Claude Code, Gemini CLI and Codex loading the files `aiplex connect --write` writes. Codex was run against the mock model only. Antigravity CLI loaded its MCP server entry; a model turn was not observed.
- Claude Code telemetry sent to the OTLP receiver and recorded as reported usage.
- Branchyard's real `by` against a real `aiplex dev` on 14 November 2026, with mock providers and a stand-in agent (no model): the configuration `connect --client branchyard --write` produces, the ledger join by Branchyard's call id, the tags, a refusal being final, an outage failing closed, and a Branchyard server (`by serve` on loopback) authenticating with a token it signs, verified through the `branchyard` federation preset. The records are in the Branchyard repository ([details](branchyard.md#status-what-was-tested)).

Not validated:

- A fleet-wide Antigravity native-sign-in interception deployment, included BAIC
  seat/billing preservation through a gateway, a live IAP credential broker,
  live Model Armor/SDP results, or a production Envoy `ext_proc` deployment. Content
  decisions are tested against generated-client protocol fixtures and mock
  Google authentication. Envoy configuration is checked with official protobuf
  types and an actual container with mock services; the production processor is
  separately deployed. Network enforcement and
  installed-client behavior need the [acceptance checks](enforced-egress.md#prove-enforcement-before-enabling-it-for-a-fleet).

- Any run against live OpenAI or Anthropic first-party endpoints, or against Azure, Bedrock or Vertex.
- Any comparison of AIPlex's usage or cost figures against a provider invoice, and the Presidio and LLM Guard adapters against the real services.
- A deployment to a live cloud project, and load, availability or backup-restore behaviour. The Google Cloud permissions table, the preflight, the custom deployer role and the narrowed runtime grants have not been run against a live project.
- Production workstation enrollment on macOS and Windows. Hosted CI exercises native managed-file permissions and CLI configuration on both platforms. Other gaps include the container image build and push, the Homebrew cask and budgets on managed Firestore.
- For [the Branchyard integration](branchyard.md#status-what-was-tested): a Branchyard server with an `https` issuer or a Cloud KMS signing key, a real model or coding agent through Branchyard, and the new usage filters on the Firestore emulator.
- Features built from provider documentation and run only against fixtures and fake upstreams: Gemini Live on the Gemini Developer API (API-key header authentication on that endpoint was not observed working), Anthropic Messages on the Bedrock Mantle endpoint (the SigV4 service name is taken from AWS's count-tokens page), Anthropic Messages on Azure AI Foundry (`azure.anthropic.messages`), Bedrock Inference Profile ARNs, `google-gemini-enterprise` Discovery Engine calls (`assist`, `stream-assist`, `search`, `answer`, `converse` and `X-Goog-User-Project`), outbound WIF/STS token exchange and impersonation (`gcp-wif-sts`, `gcp-sa-impersonation`, `azure-wif`, `aws-sts-web-identity`), RFC 7662 STS token introspection, `aiplex auth token-proxy`, DeepSeek usage semantics, live voice metering by seconds against OpenAI's billing, ES384 agent tokens against a live AWS account, and buffered inspection of Gemini and Responses streams.
- Identity federation against a real identity provider through `aiplex dev`: its three issuers are loopback stand-ins. Console screens against a live deployment. ClientPlex plans against installed clients (the Claude Code token helper and the Gemini CLI profile included). Agent invocation against a real cloud agent runtime (the local one is a mock), tool-call size and duration against a real tool server, and usage for Nova, Titan Text and Llama 3 bodies against live AWS. SkillsPlex and deployed agent instances cannot be exercised under `aiplex dev`, which has no cluster. `aiplex a2a invoke` against a connected cloud agent, and `aiplex tool-auth register` against a live authorization server.
- OpenTelemetry export to a real collector, Jaeger, Cloud Trace or Cloud Monitoring. The telemetry overhead has not been measured.
- The price catalogue is a third-party snapshot (LiteLLM, retrieved 2026-11-10; see [`THIRD_PARTY_NOTICES.md`](../THIRD_PARTY_NOTICES.md)). Its prices have not been checked against provider price pages, and discounts and commitments are not reflected.
- Cost shown by `aiplex dev` is from placeholder prices. The local development server is unauthenticated and must stay on loopback.

See [SECURITY.md](../SECURITY.md) for the security model's current limits.

## Fleet rollouts and device evidence

Fleet gates each ring on an approved bundle and the evidence required by its rollout. Each enrollment pins a verified agent identity binding and has its own evidence key. A developer's sign-in receipt ties their authenticated identity to the enrollment code they presented. A shared binding counts as one device. A copied code establishes neither physical presence nor device ownership. The CLI, Console and Go SDK expose Fleet. The public contract includes its routes. Python and TypeScript have no Fleet convenience methods. [Fleet guide](fleet-rollouts.md)

| Evidence | What passed |
| --- | --- |
| Gate and recovery tests | After a device moves, the gate rechecks inference and content-policy evidence against the destination access point, even when the bundle digest and policy rule match. An interrupted create stays in `preparing` until it claims every ring/OS pair and activates. Tests cover concurrent resume, ring retirement and receipts arriving across re-enrollment. [Gate tests](../pkg/fleet/derive_test.go) |
| 100 simulated devices | Two tenants (70 and 30 devices) exercised real handlers and the usage ledger in one process. The simulation covered refused and successful promotion, interrupted creates, receipt replay and a rollback completed with a recorded gate override. It used seeded ledger records for the named content-policy scenarios. [Simulation](../internal/api/fleet_sim_test.go) · [Merge-condition scenarios](../internal/api/fleet_sim_conditions_test.go) |
| Real CLI and API on Linux | The binaries enrolled a device through a loopback issuer, verified developer sign-in and a managed inference receipt, and refused promotion while files had yet to converge. A named `size_limit` rehearsal matched `max_chars` at the pinned revision. Repeating it after a policy edit returned `POLICY_REVISION_MISMATCH`. [End-to-end test](../tests/e2e/fleet_test.go) |
| Native file permissions | Linux CI checked a protected presence file with two local accounts. Hosted macOS and Windows jobs wrote and read back native permissions. Those runners skip the two-account check. [CI on the merged commit](https://github.com/vamsiramakrishnan/aiplex/actions/runs/47456705017) |

Fleet caps reports at 5,000 devices. Truncated counts leave the gate unmet. Advancing then requires an explicit override and a recorded reason. Staging still needs a real MDM delivery and device issuer on each OS, file access under the MDM service identity, directory-backed readers, egress through the enterprise proxy, deployed ledger timing and device clock skew. The binary test leaves system files unconverged. Full device convergence under MDM and a live Model Armor `sdp_match` canary remain open. [Staging procedure](fleet-rollouts.md#staging-procedure)

## InspectionPlex receipts

A mounted gateway test denied a request, edited the policy, then explained the original denial at its original revision. It also distinguished two hooks with the same local name in different policies by reporting the qualified hook and matched rule. Receipt tests exercised more than 64 results, retained a late denial, counted omitted details, and preserved a fail-open outcome in the aggregate. A routed test distinguished a discarded backend’s response denial from the disposition of the attempt that answered. [Policy revision test](../internal/api/inspection_revision_test.go) · [Bounded summary tests](../pkg/usageledger/hooks_bounded_test.go) · [Routed response test](../internal/api/hooks_bounded_test.go) · [Inspection CI run](https://github.com/vamsiramakrishnan/aiplex/actions/runs/47429636720)

A named Fleet rehearsal needs the qualified hook, phase, AIPlex policy revision and rule from the managed exchange. A missing historical revision or missing result leaves the claim unverified. For a named response denial, the rehearsal requires a single attempt to attribute the decision. A live scanner, the configuration of its externally administered template and enforcement on routes outside AIPlex require deployment evidence. [Inspection evidence guide](inspection-and-request-evidence.md#verify-a-named-inspection-policy)

## Managed shared-agent delegation

A2APlex can invoke a bounded tree of digest-pinned shared agents under one admitted access point. Local mounted API tests cover lineage, partial completion, replay refusal and a USD ceiling across two mock model calls. Concurrent QuotaPlex tests cover root and tenant holds. Separate worker credentials and live provider billing require additional qualification. See [pinned child agents](a2a-skills-audit.md#invoke-pinned-child-agents).
