---
title: Access points and the single pane
description: Create access points, connect clients to them, and see every caller and what it can reach.
---

# Access points and the single pane

An [access point](../concepts/access-points.md) is one stable URL in front of models, tools and skills. The single pane is the overview API plus the `aiplex who` and `aiplex connect` commands.

## Manage access points

```bash
aiplex access-points list
aiplex access-points create ide-platform-team --model gpt-4o-mini=openai --tool search --allow-groups eng
aiplex access-points create entra-eng --model gpt-4o-mini=openai --allow-groups eng --group-provider entra
aiplex access-points apply -f ide.yaml
aiplex access-points get ide-platform-team
aiplex access-points quota-plan ide-platform-team
aiplex access-points delete ide-platform-team --yes
```

`create` builds the access point from flags: `--model name=surface` (a saved model surface, under a client-facing name), `--tool` (a tool connection) and the `--allow-*` flags. It needs at least one `--model` or `--tool`. With no `--allow-*` flag, every verified caller of the kinds in `--callers` is admitted. `--allow-groups` and `--allow-users` subjects are qualified with the identity provider you are signed in with, and the output names it; a same-named group of another identity provider does not match. `--group-provider <user-provider-id>` qualifies them with a configured [user identity provider](../library/user-identity-federation.md) instead, and a provider that does not exist is refused before anything is written. `--update` replaces the whole specification of an existing access point at its current revision, so anything you do not give again is removed: `--callers` returns to its default (`user,agent,client`), and with no `--allow-*` flag every verified caller of those kinds is admitted. The output says `Replaced`. QoS classes and expose lists are not flags; use `apply -f` for them.

`apply` creates the access point named by the file's `id`, or replaces its whole specification; fields the file omits are removed. A file that is the record printed by `aiplex access-points get <id> -o yaml` carries its revision, and `apply` sends that revision as it is, so a change made since the record was read is refused (exit 5) instead of overwritten. A bare specification is written at the revision read just before the write. `--expected-revision N` pins a revision explicitly and must agree with the record's. `delete` needs `--yes` when there is no terminal. `quota-plan` renders the QoS block as QuotaPlex controls for review and activates nothing. Specification fields and rules: [Access points and the single pane](../library/access-points.md#specification).

## Connect a client

```bash
aiplex connect ide-platform-team
aiplex connect ide-platform-team --client claude-code
```

`--client` takes a profile the access point can serve. `claude-desktop` is refused: it needs a Claude apps gateway server, not an access point.

## See every caller

```bash
aiplex who --kind agent
aiplex who agent tutor-agent
aiplex who user PRINCIPAL_ID --since 7d
```

`aiplex who` shows how a caller authenticates, the models, tools and skills it can reach with the reason for each, quota coverage and recent usage. Unknown is shown as "unknown", never as zero. There is no user directory: known users are those named by an access point or seen in the usage ledger.

## Requirements

Model routes need `llmplex`, MCP routes need `mcplex`, skills need `skillsplex`, QoS needs QuotaPlex, and `connect` needs `AIPLEX_PUBLIC_URL`. Details: [Enable](../library/access-points.md#enable). Callers authenticate through [agent identity federation](../library/agent-identity-federation.md) or [user identity federation](../library/user-identity-federation.md), and every exchange is recorded in the [usage ledger](../library/usage-ledger.md).

API: [Access points](../api/access-points.md) and [Overview pane](../api/overview-pane.md).

## In the Console

![The detail of the local access point: who may call it, the models and tools it exposes, quality of service and routing.](/img/console/access-point.webp)

An access point's detail shows who may call it, what it exposes and how its traffic is routed. Use Connect a client to prepare a harness.

![The Access points screen: five access points with their callers, what each exposes and its quota coverage.](/img/console/access-points.webp)

The list shows every access point of the tenant.

![The Overview screen: counts of callers, access points, requests and unpriced records, and a table of callers.](/img/console/overview.webp)

Overview is the single pane: tracked callers, access points, requests, unpriced records and denials.

More screens are in the [Console tour](./console.md#workspace). Screenshots come from a local stack with mock upstreams and seeded example data; see [About these screenshots](./console.md#about-these-screenshots).
