---
title: Share skills & browse Marketplace
description: Discover verified skills in the tenant Marketplace, publish immutable SKILL.md bundles, expose skills over SEP-2640 on MCP, and inspect corroborated trust metrics.
---

<div class="guide-meta">
  <span class="guide-meta__item"><strong>Time</strong> 5 min</span>
  <span class="guide-meta__item"><strong>Role required</strong> Teammate to discover/share; <code>admin</code> to attest or quarantine</span>
  <span class="guide-meta__item"><strong>Protocol</strong> SEP-2640 on <code>/ap/&lt;id&gt;/mcp</code> &amp; <code>/ap/&lt;id&gt;/skills</code></span>
</div>

Teams rarely want twenty slightly different versions of a repo review or release checklist pasted into separate prompts. AIPlex stores versioned **`SKILL.md` bundles** with SHA-256 content digests, filters visibility by sharing grants and policy, serves them automatically to compatible harnesses, and calculates trust tiers from observed usage.

## Step 1: Browse the Marketplace

Discover sanitized, sharing-authorized skills, tools, agents, and models available to your identity:

```bash
aiplex marketplace list --plane skill
aiplex marketplace list --plane skill --min-trust-tier trusted --query review
aiplex marketplace list --plane model -o wide
```

Unknown trust scores, distinct caller counts, and group counts always render as `unknown` rather than zero.

## Step 2: Publish, pull, share & fork `SKILL.md` bundles

Create and share a skill directory containing `SKILL.md` (and any helper scripts or assets):

```bash
# Publish initial immutable version 1.0.0 and share with the eng group
aiplex skills create go-review \
  --dir ./skills/go-review \
  --visibility shared \
  --grant group:eng:read,use \
  --notes "Initial Go code-review checklist"

# Pull an authorized bundle onto disk (verifies canonical SHA-256 digest)
aiplex skills pull go-review --out ./downloaded-skills/go-review

# Publish a new immutable version or fork into your own namespace
aiplex skills publish go-review --dir ./skills/go-review --version 1.1.0 --notes "Add error-handling checks"
aiplex skills fork go-review go-review-custom
```

Update visibility or add grants anytime with `aiplex skills share go-review --visibility tenant`.

## Step 3: Automatic exposure to coding harnesses

When a teammate connects a harness (or Branchyard via `aiplex connect <ap> --client branchyard --with-skills`), skills attached or visible through that access point are exposed automatically:

- **HTTP bundle API:** `/ap/<id>/skills`
- **SEP-2640 over MCP:** skills accessible on `/ap/<id>/mcp` appear as standard MCP prompt/skill resources for compatible MCP clients.

To inspect running SkillsPlex server instances, run `aiplex skills servers`.

## Step 4: Inspect earned trust & corroborated analytics

Trust tiers advance based on observed evidence (`unverified` → `emerging` → `trusted` → `verified`):

```bash
# Inspect trust score, Wilson lower bound, and distinct caller groups
aiplex skills trust go-review

# Compare usage, latency, cost, and version deltas across the Marketplace
aiplex marketplace analytics --since 7d -o wide
```

**Admin governance commands:**
- `aiplex skills attest go-review` — promote an audited version to `verified` (or revoke an attestation)
- `aiplex skills quarantine go-review --reason '<why>'`: refuse all calls of the latest version until `--clear` ([how trust is earned and lost](../library/a2a-skills-audit.md#how-trust-is-earned-and-lost))

<details>
<summary>Recording external skill invocations honestly (<code>--status</code> default is <code>unknown</code>)</summary>

When a client or orchestrator reports a skill invocation that ran locally outside the gateway:

```bash
aiplex skills record-invocation \
  --skill go-review \
  --agent my-agent \
  --instance <skill-server-id> \
  --status success
```

Important guarantees:
- **Recording is not execution:** `record-invocation` logs what the reporter stated; only the reporter's own credential (`reported_by`) is verified.
- **Omitting `--status` records `unknown` (never `success`):** AIPlex prints a note on stderr when `--status` is omitted so unverified telemetry never inflates trust tiers.
- **Corroborated vs reported:** `aiplex marketplace analytics` keeps gateway-corroborated pulls/executions separate from self-reported telemetry.

Inspect recorded history with `aiplex skills invocations --agent <id>`. Deep specs: [Marketplace & analytics](../library/marketplace.md) · [A2A & Skills discovery](../library/a2a-skills-audit.md) · [Console tour: SkillsPlex](./console.md#skillsplex)

</details>
