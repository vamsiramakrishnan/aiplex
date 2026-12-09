---
title: Create a team access point
description: Put your team's models, MCP tools, and shared skills behind one URL, limit which groups can enter, and inspect caller permissions.
---

<div class="guide-meta">
  <span class="guide-meta__item"><strong>Time</strong> 5 min</span>
  <span class="guide-meta__item"><strong>Role required</strong> <code>admin</code> or <code>deployer</code></span>
  <span class="guide-meta__item"><strong>Outcome</strong> One <code>/ap/&lt;id&gt;/...</code> URL for models, tools, skills &amp; A2A</span>
</div>

An **access point** is the single stable URL (`/ap/<id>/...`) that coding tools, SDKs, and agents point at. Instead of handing every laptop upstream API keys and separate tool URLs, teammates sign in once and talk to their team access point.

Behind the scenes, an access point binds together:
- **Models** mapped from short team aliases (for example `gpt-4o-mini=openai`).
- **MCP tool connections** exposed at `/ap/<id>/mcp`.
- **Who can enter** via verified group memberships (`--allow-groups`) and caller kinds.
- **Policies, hooks, and spend limits** evaluated before any request leaves your network.

## Step 1: Create the access point

Before creating an access point, add at least one [model surface](./llmplex.mdx) or [MCP tool connection](./mcplex.mdx) (or test immediately on `aiplex dev`, which seeds `local-models` and `local-tools`).

```bash
aiplex access-points create eng-ide \
  --model mock-gpt=local-models \
  --tool local-tools \
  --allow-groups eng
```

Verify what callers will see and inspect existing access points:

```bash
aiplex access-points list
aiplex access-points get eng-ide
```

![An access point detail view showing its connected model, tools, and admission rules](/img/console/access-point.webp)

## Step 2: Connect a tool and inspect caller access

Generate configuration for a coding tool pointed at your new access point (previewing for a specific group first if desired):

```bash
aiplex connect eng-ide --client claude-code --group eng
aiplex connect eng-ide --client claude-code --write --dry-run
```

Then check **who** can enter and **what** each caller can actually reach after group admission and access policies are evaluated:

```bash
aiplex who
aiplex who --kind agent
aiplex who agent local-agent
```

## Step 3: Monitor routing health and purge caches

Check weighted model routing state, circuit breakers, or clear cached answers for an access point:

```bash
aiplex access-points routing eng-ide
aiplex access-points purge-cache eng-ide
```

<details>
<summary>Full declarative workflow: <code>apply -f</code>, revisions, QoS plans, and production requirements</summary>

For GitOps or CI/CD workflows, export an access point to YAML, edit it, and apply it with optimistic revision checking:

```bash
aiplex access-points get eng-ide -o yaml > eng-ide.yaml
aiplex access-points apply -f eng-ide.yaml
```

You can also inspect how an access point's QoS tier translates into QuotaPlex budget controls without activating them yet:

```bash
aiplex access-points quota-plan eng-ide
```

Module requirements: model routes require `llmplex`, MCP routes require `mcplex`, shared skills require `skillsplex`, budgets require QuotaPlex, and shareable client snippets require `AIPLEX_PUBLIC_URL` to be set on the server. See [Access points specification](../library/access-points.md) and [Request lifecycle concepts](../concepts/request-path.md) for the exact evaluation order.

</details>
