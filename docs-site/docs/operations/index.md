---
title: Deploy & operate
description: Configure databases and secrets, roll out non-secret configs to developer laptops via MDM, enforce gateway authorization and edge proxies, and check production readiness.
---

<div class="guide-meta">
  <span class="guide-meta__item"><strong>Audience</strong> Platform, Security &amp; IT teams</span>
  <span class="guide-meta__item"><strong>Targets</strong> Cloud Run, GKE / Helm, EnvoyLite, Jamf / Kandji / Intune / FleetDM</span>
</div>

Use these guides when moving AIPlex from a local sandbox into shared staging or production infrastructure.

| Goal | Guide |
| --- | --- |
| Install AIPlex onto Cloud Run or GKE with Terraform & Helm | [Deploy to Google Cloud](../getting-started/install-platform.md) |
| Configure storage backends, secret references, modules & env vars | [Environment & storage](./configuration.md) |
| Package zero-secret MDM bundles & stage fleet ring rollouts | [Roll out to developer laptops](./workstation-rollout.mdx) |
| Verify gateway scope enforcement & `ext_authz` checks | [Gateway authorization policy](./authorization-policy.md) |
| Configure private networking, Anvil, PSC & IAP edge controls | [Networking & Anvil](./networking.md) |
| Verify security, persistence & failover gates before hard limits | [Production readiness checklist](../library/production-qualification.md) |
| Compare AIPlex capabilities against third-party AI gateways | [Comparison with 3P AI gateways](../library/comparisons/enterprise-ai-gateways.md) |

## Day-two platform health commands

```bash
aiplex platform status
aiplex doctor
aiplex health
aiplex status
aiplex modules list
aiplex upgrade # alias for: aiplex platform apply
```

<details>
<summary>Helm identity configuration & independent module composition</summary>

- [Identity configuration for Helm](../library/helm-identity-config.md) — mounting pinned identity and connection files in Kubernetes.
- [Independent modules](../library/modules.md) — composing `llmplex`, `mcplex`, `skillsplex`, `a2aplex`, `quotaplex`, and storage independently.
- [Fleet rollouts & device evidence specification](../library/fleet-rollouts.md) — full state model behind ring gates and device receipts.

</details>
