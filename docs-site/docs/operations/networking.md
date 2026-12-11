---
title: Networking and Anvil
description: Prepare private connectivity, identity and egress configuration, and optionally execute reviewed plans through Anvil.
---

# Networking and Anvil

The Networking module prepares private connectivity, identity and egress configuration as native network artifacts, with optional reviewed execution through Anvil. Saved intent, a successful apply and observed readiness are separate states.

Anvil is an optional provider for infrastructure actions that AIPlex does not model natively. It is not a second identity authority, an automatic IaC compiler, or a replacement for the native networking plans.

## Enforcement topologies: Gateway vs. Envoy `ext_proc` egress proxy

Choose the ingress/egress boundary based on whether clients point their SDK base URL at AIPlex or connect directly to upstream provider hosts through an outbound proxy:

| Mode | Traffic path | What it enforces |
| --- | --- | --- |
| **Access Point Gateway (`/ap/<id>/...`)** | Client → AIPlex → Upstream | Identity/WIF, CEL `AccessPolicy`, request hooks, cross-protocol bridges, multi-backend failover, QuotaPlex metering, and ledger evidence |
| **Envoy `ext_proc` forward proxy (`aiplex-egress-extproc`)** | Client → Envoy + `aiplex-egress-extproc` → Provider host | Authenticated identity attribution + pre-flight QuotaPlex `evaluate` and post-response `settle` on unmodified client traffic to governed hosts |

<details>
<summary>Envoy ext_proc forward-proxy topology, auth-host exemptions, and SSE settlement</summary>

1. **Start the external-processing sidecar (`aiplex-egress-extproc`):** runs Envoy `ext_proc` gRPC enforcement backed by AIPlex `/api/v1/egress/evaluate` and `/api/v1/egress/settle`:

   ```bash
   aiplex-egress-extproc \
     --listen-addr 127.0.0.1:9444 \
     --health-addr 127.0.0.1:9445 \
     --aiplex-url https://aiplex.example.com \
     --proxy-id egress-prod-1 \
     --access-point team-default \
     --identity-header X-Aiplex-Caller-Identity \
     --exempt-auth-hosts sts.googleapis.com,oauth2.googleapis.com,accounts.google.com,iamcredentials.googleapis.com
   ```

2. **Render Envoy `egress_proxy` configuration (`aiplex envoylite render`):** requires `--mode standalone` or `--mode docker-compose` (auto-disabling gateway `authz_mode`), strips proxy auth/identity headers before forwarding upstream, and accepts verified `--egress-proxy-*` options:
   - `--egress-proxy-ext-proc-upstream`: Envoy cluster upstream pointing at `aiplex-egress-extproc`
   - `--egress-proxy-governed-hosts` / `--egress-proxy-exempt-auth-hosts`: governed AI hosts vs. bypassed token-exchange hosts (`sts.googleapis.com`, `oauth2.googleapis.com`, `accounts.google.com`, `iamcredentials.googleapis.com`)
   - `--egress-proxy-identity-header`, `--egress-proxy-timeout-ms`, `--egress-proxy-max-request-body-bytes` (8 MiB default), `--egress-proxy-stream-idle-timeout-seconds`
3. **O(1) SSE streaming settlement & fail-closed disconnects:** request bodies are buffered up to the configured cap (`--max-request-body-bytes`) for pre-flight quota evaluation, while SSE response streams accumulate token usage incrementally in O(1) memory without buffering full model outputs. If a client or upstream drops mid-stream before final usage arrives, settlement explicitly marks `usage_unknown=true` rather than recording zero usage.

**Verification status:** verified in CI with hermetic Go unit, `-race`, and E2E tests plus local Docker Envoy integration tests (`envoylite`); customer production Secure Web Gateway (SWG), corporate IdP, and live enterprise egress topologies are environment-specific and have not been run in CI.

</details>

## Commands

```bash
aiplex resources list network-profile
aiplex resources plan --help
aiplex envoylite render --help
aiplex infra approve --help      # review and approve a saved plan
aiplex infra execute --help
aiplex infra observe --help
aiplex infra receipt --help
```

Network profiles and deployment intents are tenant resources under `/api/v1/network/`.

## Pages

| Topic | Page |
| --- | --- |
| Enforced egress with Envoy `ext_proc` and `aiplex-egress-extproc` | [Enforced egress](../library/enforced-egress.md) |
| Where networking sits among the connected modules | [Connected Plexes](../library/connected-plexes.md#native-networking-and-anvil-fallback) |
| Anvil objects, host configuration, integrity, execution and recovery | [Anvil deployment provider](../library/anvil-deployment-provider.md) |
| Evidence required before production | [Production qualification](../library/production-qualification.md) |
