---
title: Connect & invoke AI agents
description: Call cloud agents behind pinned connections, discover deployed A2A Agent Cards, publish reusable shared agents, and inspect reported delegation history.
---

<div class="guide-meta">
  <span class="guide-meta__item"><strong>Time</strong> 5–10 min</span>
  <span class="guide-meta__item"><strong>Protocols</strong> Google A2A (<code>/.well-known/agent.json</code>) &amp; cloud connectors</span>
  <span class="guide-meta__item"><strong>Endpoints</strong> <code>/ap/&lt;id&gt;/a2a/&lt;agent&gt;</code></span>
</div>

AIPlex connects both sides of agent-to-agent traffic: calling remote cloud agents (Google Agent Engine, AWS Bedrock Agents, Azure Foundry, Microsoft Copilot Studio) through pinned **agent connections**, and exposing deployed or **shared agents** over standard A2A endpoints on your access points.

## Option A: Call a cloud agent connection

An agent connection stores the remote agent's endpoint and the server-side identity reference used to authenticate to it (`gcloud`/WIF, AWS STS, Entra Managed Identity), so callers never handle cloud credentials directly:

```bash
# Apply an agent connection spec, then inspect and invoke it
aiplex resources apply agent-connection bedrock -f connection.yaml
aiplex a2a connections list
aiplex a2a invoke bedrock --operation invoke --payload '{"input":"summarize recent errors"}'
```

Share access with your team or check its trust summary:

```bash
aiplex a2a connections share bedrock --visibility shared --grant group:eng:read,invoke
aiplex a2a connections trust bedrock
```

## Option B: Discover deployed A2A agents & shared agents

For A2A-native agents running behind AIPlex:

```bash
# List deployed A2A agents and fetch a specific Agent Card
aiplex a2a agents
aiplex a2a card <agent-id>
```

Through an access point, compatible harnesses and HTTP clients discover cards at `/ap/<id>/.well-known/agent.json` and invoke agents at `/ap/<id>/a2a/<agent>`.

You can also publish, share, fork, attest, and invoke reusable **shared agent** definitions:

```bash
aiplex a2a shared list
aiplex a2a shared invoke <agent-id> --payload '{"task":"review diff"}'
```

## Step 3: Inspect delegation chains & usage

Inspect recorded handoffs between agents and tie agent invocations back to shared team spend:

```bash
aiplex a2a delegations list --agent research-agent
aiplex a2a delegations chain <delegation-id>
aiplex usage records --caller-kind agent --since 24h -o wide
```

<details>
<summary>What is verified vs self-reported in delegation records</summary>

`aiplex a2a delegations record` lets orchestrators log when one agent hands work to another. Treat delegation history accurately:
- **`reported_by` is verified:** derived from the reporter's authenticated AIPlex identity.
- **Caller, callee, and end-user fields are reported:** recording a delegation does not run the call or cryptographically prove that the remote agent executed on the named user's behalf unless backed by an actual gateway-mediated A2A call and workload federation ([Sign in with SSO & agent identity](./identity.mdx)).

Deep specs: [Connected Plexes](../library/connected-plexes.md) · [A2A and Skills discovery](../library/a2a-skills-audit.md) · [Marketplace & analytics](../library/marketplace.md) · [Console tour: A2APlex](./console.md#a2aplex)

</details>
