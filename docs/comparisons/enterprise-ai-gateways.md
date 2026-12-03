# Enterprise AI Gateways & Control Planes: 3P Paid Systems vs AIPlex (Apache 2.0 Forever)

This document compares AIPlex (100% Apache 2.0 licensed, zero enterprise paywall) against widely adopted third-party paid and open-core AI gateways and agent control planes as of late 2026.

Every AIPlex capability listed below reflects code in this repository, with clear separation between what is implemented and verified hermetically vs. what remains pre-1.0 or untested against live vendor infrastructure (see [project status](../project-status.md)).

## Executive summary: the enterprise paywall pattern

Across the 2026 AI gateway market, almost every commercial or open-core tool uses the same split: **basic single-node LLM routing is free, while everything a security team or multi-tenant platform org needs is gated behind a commercial license or SaaS margin**:

| Capability typically paywalled by 3P vendors | LiteLLM | Bifrost (Maxim) | Portkey (Prisma AIRS) | TrueFoundry | Kong AI Gateway | Cloudflare AI Gateway | **AIPlex (Apache 2.0 Forever)** |
| --- | --- | --- | --- | --- | --- | --- | --- |
| **License / pricing model** | MIT core + annual Enterprise license (quote-based) | Apache 2.0 core + custom Enterprise license | Small OSS gateway; SaaS Production (\$49/mo + per-100k req) & Enterprise | Proprietary SaaS/VPC (\$25/user/mo + req overage; Enterprise custom) | Apache 2.0 core + paid Konnect / Enterprise | Free core SaaS (edge proxy); Cloudflare cloud-only | **Apache 2.0 forever — every feature in one open repo** |
| **SSO / OIDC / Workforce Federation (>5 users)** | Enterprise (>5 users) | Enterprise | Paid / Enterprise | Included (paid) | Enterprise / Konnect | Cloudflare Access (SaaS) | **Included (Google WIF, Workspace, IAP, Entra ID, Okta, OIDC, RFC 7662 STS)** |
| **RBAC & Delegated / Multi-Tenant Orgs** | Enterprise (Organizations & delegated admins) | Enterprise | Paid / Enterprise | Included (paid) | Enterprise | Cloudflare Access | **Included (verified-identity tenancy, platform & tenant views, role bindings)** |
| **Persistent Control-Plane Audit Log** | Enterprise | Enterprise | Paid / Enterprise | Included (paid) | Enterprise | Logpush (paid tier) | **Included (content-free persistent audit trail + NDJSON SIEM export)** |
| **Multi-Node HA / Shared Persistence** | Self-managed Postgres + Redis | Enterprise (multi-node sync) | Managed SaaS / Enterprise | Managed / VPC | Enterprise | Global edge SaaS | **Included (PostgreSQL / Cloud SQL / AlloyDB / Aurora, Firestore, SQLite)** |
| **Hierarchical / Multi-Interval Budgets** | Virtual keys OSS; tag & model budgets, soft alerts Enterprise | OSS basic; Enterprise governance | Paid / Enterprise | Included (paid) | Enterprise plugins | USD caps (SaaS) | **Included (QuotaPlex: ACID rolling/tumbling/calendar, per-principal/actor, loans, webhooks)** |
| **Prompt & Tool Guardrails / Hooks** | Basic OSS; enterprise guardrails paid | Enterprise | Paid / Enterprise (50+ guardrails) | Included (paid) | Enterprise | Paid add-ons | **Included (request hooks, PII/secret redaction, HTTP sidecars, CEL tool policy rules)** |
| **MCP + A2A + LLM + Coding Harnesses in one plane** | LLM + basic MCP; separate pieces | LLM + MCP + Agent gateway | LLM + MCP GA (Enterprise) | LLM + MCP + Agent Identity | LLM + MCP + A2A (3.14 Enterprise) | LLM focus | **Included (LLMPlex + MCPlex + A2APlex + ClientPlex + SkillsPlex + QuotaPlex)** |
| **Zero-secret Cloud WIF & IAP** | API keys / basic cloud creds | Long-lived bearer keys | BYOK vault (SaaS/Ent) | OIDC + MDM scripts (paid) | Vault (Enterprise) | Secrets Store (SaaS) | **Included (10 agent WIF presets, 6 user presets incl. IAP, outbound STS/WIF)** |
| **MDM Fleet Distribution (Jamf / Intune / Fleet)** | Not native | Not native | Not native | Paid docs/scripts (`tfy-local-ai-setup`) | Not native | Not native | **Included (`pkg/mdm`, Console MDM Studio, `aiplex mdm export`, token-proxy daemons)** |
| **OpenTelemetry GenAI + Harness OTLP Ingest** | Callbacks / OTel | OTel export | OTel export (paid/Ent) | OTel GenAI | OTel AI policy (Ent) | Logpush | **Included (GenAI spans/metrics/logs, Prometheus, Grafana pack, OTLP harness ingest)** |
| **Native Provider Wire Fidelity** | OpenAI-translated primary | OpenAI-translated primary | OpenAI-translated primary | Unified + pass-through | Plugin-based | Pass-through + unified | **Native wire preserved (OpenAI, Anthropic, Gemini/Vertex, Bedrock, Azure, BusinessAICode)** |
| **Zero-secret / Unknown-never-zero Accounting** | Missing usage often `0` | Estimated | Estimated | Estimated | Estimated | Estimated | **Enforced invariant: unknown stays `null`/unknown; secrets are always references** |

---

## Detailed system-by-system comparison

### 1. LiteLLM (Open Source MIT vs Enterprise)
- **Strengths:** Massive provider catalog (100+ providers), broad Python ecosystem adoption, familiar virtual-key UX, simple OpenAI-compatible facade.
- **Commercial paywall:** Enterprise gates SSO beyond 5 users, Organizations (outer multi-tenant layer above Teams), delegated admin roles, audit logs, SCIM, tag-based budgets, model-specific budgets per key, soft budget alerts, and multi-region HA.
- **Operational & architectural trade-offs:** Python runtime overhead under high concurrency, mandatory self-managed PostgreSQL + Redis for production features, and OpenAI-centric translation that can drop provider-native features (Anthropic cache-TTL nuances, Gemini Live, Business AI Code).
- **How AIPlex bridges & beats the gap:** Single compiled Go binary + Rust `aiplex-authz`, native wire forwarding across OpenAI/Anthropic/Gemini/Vertex/Bedrock/Azure/BusinessAICode, QuotaPlex ACID multi-interval rolling/calendar budgets, zero-paywall SSO/WIF/IAP/RBAC/audit logs/alerting webhooks, plus SQLite (zero-ops local) and PostgreSQL (production) support.

### 2. Bifrost by Maxim AI (Apache 2.0 Core vs Enterprise)
- **Strengths:** High-throughput Go runtime, Apache 2.0 core, built-in MCP support, strong single-node benchmark latency.
- **Commercial paywall:** Multi-node replica clustering/sync, SSO, RBAC, audit logs, guardrails, custom plugins, and Vault/KMS secret integration require Bifrost Enterprise. Service workloads still rely heavily on long-lived bearer keys, and policy changes lack native approval workflows.
- **How AIPlex bridges & beats the gap:** All enterprise governance—multi-replica SQL/Firestore persistence, SSO/WIF/IAP, RBAC, persistent audit log, request hooks, CEL tool rules, native cloud governance plans with approval receipts, and EnvoyLite edge packaging—is Apache 2.0 forever. Short-lived cryptographic WIF/STS tokens replace static service keys.

### 3. Portkey (Prisma AIRS AI Gateway)
- **Strengths:** Polished SaaS admin UI, low-friction `$49/mo` entry tier, 50+ built-in guardrails, semantic caching, GA MCP gateway on Enterprise.
- **Commercial paywall:** The self-hosted OSS gateway is minimal; the admin console, RBAC/SSO, multi-tenant workspaces, guardrails, MCP governance, and log retention beyond 10k/mo require paid SaaS or Enterprise contracts (with data transiting vendor cloud unless paying for hybrid/Enterprise).
- **How AIPlex bridges & beats the gap:** Full self-hosted React Admin Console embedded in the CLI and deployable as an unprivileged container, zero data exfiltration (strictly content-free ledger and telemetry), full in-VPC/on-prem control plane, and Apache 2.0 forever.

### 4. TrueFoundry AI Gateway
- **Strengths:** One of the strongest enterprise single-pane-of-glass portals in 2026: unified LLM + MCP + Agent Identity, OIDC + MDM enforcement guides for Claude Code & Codex, OTel GenAI conventions, managed zero-ops DB, and optional self-hosted model inference hosting.
- **Commercial paywall:** Fully proprietary SaaS/VPC subscription (`$25/user/month` + request overages, custom Enterprise).
- **How AIPlex bridges & beats the gap:** Delivers an Apache 2.0 single-pane-of-glass admin portal for single & multi-tenant management, first-class MDM Fleet Distribution Studio (Jamf `.mobileconfig`, Kandji, Intune OMA-URI/PowerShell, FleetDM osquery, plus `launchd`/`systemd` token-proxy daemons), deep OTel GenAI + Grafana/Prometheus pack, and managed-DB compatibility (Cloud SQL, AlloyDB, AWS Aurora, Azure PostgreSQL). *Honest difference:* AIPlex is a control plane and gateway; it does not provision GPU inference clusters or host model weights (unlike TrueFoundry's compute plane).

### 5. Kong AI Gateway & Agent Gateway (Konnect)
- **Strengths:** Battle-tested API gateway lineage, Kubernetes-native, A2A governance (3.14), deep plugin ecosystem for orgs already standardized on Kong.
- **Commercial paywall:** Konnect unified control plane, enterprise AI plugins (advanced guardrails, semantic cache, OTel AI policy), multi-workspace analytics, RBAC, and SSO require Kong Enterprise / Konnect licenses.
- **How AIPlex bridges & beats the gap:** Purpose-built from day one for AI protocols (SSE streaming, WebSockets, Live voice, prompt caching, MCP JSON-RPC, A2A, coding harnesses), with EnvoyLite standalone/sidecar packaging so teams can pair Envoy's data plane with AIPlex's Apache 2.0 control plane without buying Konnect.

### 6. Cloudflare AI Gateway
- **Strengths:** Zero-infrastructure global edge proxy, instant adoption, unified billing, edge caching, Cloudflare Access identity integration.
- **Architectural boundary:** SaaS-only; prompts and logs transit Cloudflare's cloud, and identity/controls lock into the Cloudflare ecosystem. Not viable for air-gapped, regulated VPC, or multi-cloud private-connectivity workloads.
- **How AIPlex bridges & beats the gap:** Runs inside your own VPC, Kubernetes cluster, VM, or laptop (`aiplex dev`), supports Private Service Connect / AWS PrivateLink / Azure Private Endpoint plans, keeps all telemetry content-free, and never forces vendor cloud transit.

### 7. Agent Router (formerly Envoy AI Gateway) & Solo.io AgentGateway
- **Strengths:** Pure Apache 2.0 CNCF/AAIF high-performance data planes (Envoy C++ and Rust) for LLM, MCP, and A2A traffic.
- **Complementary gap:** Focus primarily on the Kubernetes data plane and routing CRDs; they do not ship a turnkey multi-tenant admin portal, QuotaPlex multi-interval rolling/calendar budgets with loans & reconciliation, MDM workstation fleet exporters, or multi-cloud WIF/IAP onboarding wizards.
- **How AIPlex bridges & integrates:** AIPlex integrates directly with Envoy via **EnvoyLite** (`pkg/envoylite/`, standalone/sidecar `envoy.yaml`, Envoy Gateway `SecurityPolicy`, upgraded ES256/ES384/IAP-aware `aiplex-authz`, and unified `/internal/envoy/authorize`), turning Envoy into a governed data plane backed by AIPlex's full Apache 2.0 control plane.

---

## Honest boundaries: where paid SaaS platforms still lead today

AIPlex is **pre-1.0** and documents its gaps explicitly (see [project status](../project-status.md)):

1. **Managed hosting & SLA:** AIPlex is self-hosted software. You run the binary/container and your database (though PostgreSQL support lets you offload DB operations to Cloud SQL, AlloyDB, RDS/Aurora, or Neon).
2. **Semantic caching:** AIPlex provides an opt-in exact-match response cache; it does not yet ship embedding-based semantic caching (which carries tenant-isolation and false-reuse risks).
3. **Model weight hosting / GPU orchestration:** AIPlex governs access to managed and self-hosted model endpoints (e.g., vLLM, Vertex, Bedrock); it does not schedule GPU pods.
4. **Live-provider qualification:** Many newer provider surfaces, OTel export pipelines, and cloud deployments have been verified hermetically against fixtures and emulators rather than long-running live cloud soak tests.
5. **Pre-built third-party ML guardrail catalog:** AIPlex provides built-in redaction/size/regex request hooks, CEL tool-policy rules, and an HTTP sidecar contract (compatible with Presidio, LLM Guard, etc.) rather than bundling 50+ proprietary hosted ML classifiers.
