---
title: Harness onboarding & Branchyard
description: Choose between local aiplex connect writes, centrally tracked client registrations, Branchyard multi-agent integration, and multi-tenant organization manifests.
---

<div class="guide-meta">
  <span class="guide-meta__item"><strong>Time</strong> 5 min</span>
  <span class="guide-meta__item"><strong>Clients</strong> Claude Code, Codex CLI, Gemini CLI, Antigravity, Branchyard</span>
  <span class="guide-meta__item"><strong>Safety</strong> Never writes secrets or raw tokens to disk</span>
</div>

Most developers only need [Connect your coding tool](../getting-started/connect-client.mdx) (`aiplex connect <ap> --client <name> --write`). When you manage teams of harnesses, orchestrated **Branchyard** agents, or multiple AIPlex tenants together, use **ClientPlex** registrations and `aiplex org`.

## Quick `aiplex connect` vs centrally registered clients

| Workflow | Use when | Key commands |
| --- | --- | --- |
| **Direct developer setup** | Teammates run the CLI on their own laptops against one access point. | `aiplex connect <ap> --client claude-code --write` |
| **Central ClientPlex registration** | You want explicit OAuth `azp`/client tracking, centrally reviewed config plans, and attribution per harness in usage ledgers. | `aiplex clients register --file cursor.json` and `aiplex clients plan <id>` |

Inspect built-in harness profiles and active registrations:

```bash
aiplex clients profiles
aiplex clients list
```

![ClientPlex plan output in the web Console showing non-secret harness snippets](/img/console/clientplex-plan.webp)

## Connect Branchyard multi-agent workflows

**Branchyard** orchestrates parallel branches of agents and reports workflow DAG tags (`by_dag`, `by_branch`) alongside token usage. Wire Branchyard cleanly to an AIPlex access point:

```bash
# Write [models.backends], [[models.routes]], telemetry & shared skills into branchyard.toml
aiplex connect prod --client branchyard \
  --with-telemetry aiplex \
  --with-skills \
  --token-helper \
  --write --dry-run
```

For headless Branchyard servers authenticating worker turns with EdDSA assertions instead of local CLI sessions, pass `--auth turn-token --audience https://aiplex.example.com`.

Once branches run, break down spend and prompt-cache efficiency per DAG workflow:

```bash
aiplex usage summary --by tag:by_dag --since 7d -o wide
```

## Declare multi-tenant organizations (`aiplex org`)

When running multiple teams or tenants across AIPlex and Branchyard, capture tenants, trust federation, and generated configs in one reviewed `org.yaml` (`version: aiplex.org/v1`):

```bash
aiplex org init --out org.yaml --name acme
aiplex org validate -f org.yaml
aiplex org apply -f org.yaml --dry-run
aiplex org apply -f org.yaml
aiplex org render-branchyard -f org.yaml --out ./deploy/branchyard
```

`render-branchyard` generates multi-tenant `server.json`, per-tenant `branchyard.toml` fragments, and matching AIPlex federation bootstrap manifests.

<details>
<summary>What <code>client</code> caller identity means vs <code>user</code> and <code>agent</code></summary>

When a token carries an OAuth authorized party (`azp`) that matches a ClientPlex registration (and does not declare a separate delegated workload `actor_id`), AIPlex attributes the caller kind accurately across gateway admission, policy evaluation, and `X-Aiplex-Caller-Kind` upstream headers. See [Callers concepts](../concepts/callers.md), [ClientPlex contracts](../library/clientplex.md), and [Branchyard integration](../library/branchyard.md).

</details>
