---
title: Harness onboarding & Branchyard
description: Choose between local aiplex connect writes, centrally tracked client registrations, Branchyard multi-agent integration, and multi-tenant organization manifests.
---

<div class="guide-meta">
  <span class="guide-meta__item"><strong>Time</strong> 5 min</span>
  <span class="guide-meta__item"><strong>Clients</strong> Claude Code, Codex CLI, Gemini CLI, Antigravity, Branchyard</span>
  <span class="guide-meta__item"><strong>Safety</strong> Keep credentials out of project files</span>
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

Each Branchyard branch can make several model calls. To investigate a bill or refusal, start with one call and match it to its AIPlex usage record.

1. [Connect the repository](/docs/getting-started/connect-client?client=branchyard#choose-your-coding-tool) and review which project settings you trust. The local token proxy uses your AIPlex session.
2. After a turn, run `by explain BRANCH` with your branch name. The Ledger line shows the lookup command when a request ID is available. For every call, check `calls[].control_plane.request_id` in `by explain BRANCH --json`. A local refusal before dispatch can have no AIPlex request ID.
3. Run `aiplex usage records --request-id ID` with that value. Compare the model, status and client request ID with the event. The client request ID should match Branchyard’s `control_plane.call_id`.

When your access point records the `by_dag` tag, compare spend across delegation trees.

```bash
aiplex usage summary --by tag:by_dag --since 7d -o wide
```

**If the sandbox cannot start**, check [SandboxPlex allocations](../library/sandboxplex.md). When a managed launch is recorded, the Compute line in `by explain BRANCH` gives you the [`aiplex sandboxes get` command](../reference/cli/sandboxes.md) to inspect the lease. A model budget can have credit left while all compute slots are in use. Branchyard owns execution and cleanup. AIPlex records the reservation separately from the model request.

For a shared Branchyard server, [configure signed turn credentials](../library/branchyard.md) and bind the correct issuer and audience. A project’s model settings do not register that issuer.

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
