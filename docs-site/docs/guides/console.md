---
title: Console tour
description: A tour of the AIPlex Console, screen by screen for each Plex, with screenshots from a local stack that uses mock upstreams and seeded example data.
---

# Console tour

The Console is the web interface to the AIPlex API. It shows callers, access points, models, tools, agents, budgets, runs and the audit log, and lets an operator change what the signed-in roles may change. Prebuilt `aiplex` releases (and source builds created with `make console && make build`) embed the Console directly in the binary.

To open it locally, start the local stack with `aiplex dev --open` (or inspect its address with `aiplex dev status`). The steps are in the [5-minute quickstart](../getting-started/local-development.mdx). Local development mode accepts unauthenticated requests as admin, so keep it on loopback.

## About these screenshots

- They come from a local stack with mock model, MCP and agent upstreams and seeded example data. Nothing was called on a real provider.
- Prices are local fixtures, not provider prices. Where a price or token count is missing, the screen shows it as unknown, not zero.
- Runs were posted through the Tape ingest route. The local stack has no agent runtime.
- Delegations and skill invocations are reports from agents, not verified calls. The screens say so.
- Deployed MCP servers and A2A agents are records, not processes. On the local stack a deploy records the instance with its manifests, scopes and routes, and "running" means the deploy engine recorded success, not that a container is up.
- They show nothing about performance, scale or production use.

Regenerate them with `make console-screenshots`. It starts a fresh local stack, seeds it, captures every screen at 1440 by 900 pixels in the light theme and stops the stack. See the [Console README](https://github.com/vamsiramakrishnan/aiplex/blob/main/console/README.md#screenshots) for what it needs.

## Workspace

The workspace screens are shared by every Plex: who is calling, which access points exist and what was recorded. See [Access points and the single pane](./access-points.md).

![The Overview screen with four counts (tracked callers, access points, requests in 24 hours and unpriced records), a banner about denied requests and a table of callers.](/img/console/overview.webp)

Overview summarises the deployment for a time range: tracked callers, access points, requests, unpriced records and denials. The callers table lists agents, users and clients that appeared in the ledger or are named by an access point.

### Connect a client and verify traffic

Choose **Set up a client** in Overview and select an access point. The Console shows the resources and quota coverage for that endpoint. Choose a client, copy the preview command and run it from a terminal signed in to the same AIPlex deployment. Use `aiplex config check` to check the target and `aiplex doctor --client` to verify your identity.

Use **Verify client files** after applying the settings. Send a request from your client. Paste the `X-Aiplex-Request-Id` response header in **Request ID** and select **Check request ID**. **View managed requests** opens Usage with the same time range, access point, source and ID. Leave the ID blank to inspect the latest managed request from any caller on that access point.

![Client setup showing the local access point, a client chooser and the last request with its status and request ID.](/img/console/client-setup.webp)

Here the gateway received the request and refused it because the caller used all four requests in the example budget. **Show denied requests** opens the matching Usage records for the time range.

### Access points and usage

![The Access points screen listing the access points of the tenant with their members and what they expose.](/img/console/access-points.webp)

Access points are the team endpoints (`/ap/{id}/...`) that harnesses and workloads connect to. Create one here and see what each exposes.

![The detail of the local access point: who may call it, the four mock models and the local-tools connection it exposes, quality of service and routing.](/img/console/access-point.webp)

An access point's detail shows who may call it, the models and tools it exposes, its quality-of-service limits and its routing state. Use Connect a client to prepare a harness for it.

### Test an access policy before saving it

As an administrator, open **Access points → local → Model simulation**. Choose `mock-gpt-ha`, select **Compare a draft policy** and run **Compare policies**. The example denies the alias. Both the primary backend and its fallback should name the same blocking rule. Edit the draft to see the difference.

![Comparison of current eligibility and the blocking rule on both mock backends.](/img/console/model-simulation.webp)

The two previews use your signed-in identity and read current settings separately. Repeat the comparison if someone edits the route or policies during the check. The displayed price uses the input and output weights shown under the results. The ledger records the actual request cost when known. **Uncertain** means a check could not be completed. No model traffic, approval or quota reservation results from the preview. [Routing checks and limitations](../library/reliability-and-routing.md)

### Inspect a request

![The Usage screen: filters for time range, plane, status, model, tool and access point, and a usage summary grouped by model.](/img/console/usage.webp)

Usage lists the records of model and tool calls in the usage ledger, with totals and a summary you can group by any field (model, caller, access point, error class and more). Filter by time range, plane, status, model, tool or access point; More filters adds the caller, source, error class and batch. Missing usage and prices stay unknown. See the [usage ledger](../library/usage-ledger.md).

## InspectionPlex

Open **InspectionPlex → Effective policy** to preview the hooks for a model surface, an access-point model or a tool connection. To investigate a call that already ran, open **Usage → Explain a request** and paste its `X-Aiplex-Request-Id`. A hook result with a recorded revision shows which policy ran even after an administrator edits it. [Inspection and request evidence](../library/inspection-and-request-evidence.md)

## LLMPlex

Model providers, routes and surfaces. See [Models & failover routing](./llmplex.mdx).

![The LLMPlex Routes tab: three routing rules, each sending a model's requests to weighted provider backends, with fallbacks and a daily budget.](/img/console/llmplex-routes.webp)

A routing rule sends requests for a model to weighted backends, with an optional fallback rule and daily budget. A disabled backend gets no traffic. Change a route here instead of in each harness.

![The LLMPlex Costs tab with request, token and cost totals and a per-model table where unknown values are shown as unknown.](/img/console/llmplex-costs.webp)

Costs sums requests, tokens and cost from the usage ledger for the last 24 hours, per model. The prices are local fixtures. Records without usage or a price are counted as unknown and are not added into the totals.

![The LLMPlex Surfaces tab: model surfaces with their provider, protocol, operations, models, credential reference and capacity policy.](/img/console/llmplex-surfaces.webp)

A surface fixes which operations and models callers may use on one provider endpoint, over one wire protocol. Its credential is a secret reference, never a value. See [model surfaces](../library/model-surfaces.md).

## MCPlex

MCP servers, the catalog and tool connections. See [MCP tools & schema pin](./mcplex.mdx).

![The MCPlex Instances tab listing three deployed MCP servers with their template, status and number of tools.](/img/console/mcplex-servers.webp)

Instances lists the MCP servers deployed from the catalog. Locally these are recorded instances with no server behind them, and their tools come from the catalog template; "running" means the deploy was recorded.

![The MCPlex Catalog tab: six MCP server templates, such as Web fetch, Filesystem and PostgreSQL (read-only), each with a Deploy button.](/img/console/mcplex-catalog.webp)

The catalog lists the servers you can deploy. Here it comes from a seed file used for the screenshots.

![The MCPlex Tool connections tab: three connections with their auth type, tool policy and number of rules, and buttons to edit auth, tools and rules.](/img/console/mcplex-connections.webp)

Tool connections point at MCP servers you host elsewhere. Each holds its upstream auth as a secret reference and its tool policy.

![The policy rules of the local-tools connection: a table of two deny rules and a form to add a rule.](/img/console/mcplex-rules.webp)

Policy rules decide allow or deny on a tool call from the tool, its arguments, the caller and the time. Add, remove or replace rules here (the dry-run form is below the rules). The server checks each expression when it is saved. See [policy rules on tool calls](../library/tool-policy-rules.md).

![The result of a dry run: decision deny, the message the caller would see and a per-rule trace showing which rule matched.](/img/console/mcplex-dry-run.webp)

A dry run evaluates the rules against a sample call and shows the decision and a per-rule trace. It tests only the rules. Nothing is stored or recorded.

## A2APlex

Agents that other agents can call, and the delegations between them. See [A2APlex](./a2aplex.md).

![The A2APlex Agents tab showing two deployed A2A agents, support-agent and research-agent, both running, with their task types, and the agent card of research-agent opened as JSON.](/img/console/a2aplex-agents.webp)

Agents lists the A2A agents deployed through AIPlex. View agent card fetches the card from the agent's endpoint with your session and shows it as JSON. Locally these are recorded instances with no agent process behind them, and their card comes from the template and instance data; "running" means the deploy was recorded.

![The A2APlex Delegations tab: recent delegations with caller, callee, task, status, duration and trace, under a note that they are reports, not verified calls.](/img/console/a2aplex-delegations.webp)

Delegations lists the most recent delegations that agents reported. They are reports, not verified calls, and the screen says so. A duration an agent did not report is shown as unknown.

## ClientPlex

Harness onboarding. See [Harnesses and ClientPlex](./clientplex.md).

![The ClientPlex screen: supported client profiles such as Claude Code, Codex and Gemini CLI, and four registrations with their profile and mode.](/img/console/clientplex-registrations.webp)

A profile describes a client and the modes and wire protocols it supports. A registration binds a profile to a principal and a destination; start one from a profile.

![The connection plan of a registration with support status configured-unverified, warnings, a credential reference, a settings.json fragment, a shell fragment and the required hosts.](/img/console/clientplex-plan.webp)

A registration's plan lists warnings, the credential reference, the configuration fragments to review and the hosts required. It modifies no files. A plan marked `configured-unverified` still needs a connection test from the installed client.

## SkillsPlex

Skill manifests and reported invocations. See [SkillsPlex](./skillsplex.md).

![The SkillsPlex Servers tab: two skill servers, pr-reviewer and research-desk, with their bundle and skills.](/img/console/skillsplex-servers.webp)

Servers lists the skill servers deployed through AIPlex and the skills each serves. Locally these are recorded instances, not running processes.

![The SkillsPlex Invocations tab: the 100 most recent invocations reported by agents, with agent, skill, server, status, duration, trace and user.](/img/console/skillsplex-invocations.webp)

Invocations lists what agents reported, under a note that these are reports, not verified calls. A duration or user that was not reported shows as unknown.

## QuotaPlex

Budgets and what each call reserved or spent. See [Set budgets & track spend](./quotaplex.mdx).

![The QuotaPlex Records section: five budget records with their rule, meter, amount consumed and limit, money shown in USD, and one opened record with its window and its limit, consumed, held, credited and debited amounts.](/img/console/quotaplex-records.webp)

The Overview tab shows the active policy and lists what QuotaPlex holds, such as budgets, one page at a time, with each record's rule, meter, amount consumed and limit. Amounts take the meter's unit from the policy: money in its currency at the meter's scale, other meters as counts. An amount whose meter is not in the policy is shown with its unit as unknown. Opening a record shows its fields, with the raw record under them. You can also inspect an attempt by id. Unknown work keeps its hold; a timeout does not establish zero usage.

![The QuotaPlex Budgets tab: a table of budgets with limit, window, used, remaining and thresholds reached, and the details of one budget.](/img/console/quotaplex-budgets.webp)

Budgets cap spend, tokens or requests for a team or project, with live counters. Open one to see its members, thresholds, threshold events and top spenders. Create, edit, delete and preview budgets here. The budgets in the screenshot are tiny example limits.

## Operations

Open **Fleet → Rollouts** and choose a rollout. Filter unresolved devices by ring, operating system or the next action. A missing receipt calls for fresh evidence. A conflict calls for review. For a deployment, compare the target and previous digests with your approved bundles before using the MDM preview. For a recorded request, select **Explain** to inspect its ledger entry. Administrators can promote a ring or record an override with a reason. [Fleet rollouts and device evidence](../library/fleet-rollouts.md)

For registered agents and their runs, see [SSO & agent identity](./identity.mdx) and [Durable runs](./runs.md).

![The Agents screen: two registered agents, and for one its allowed scopes and two workload identities.](/img/console/agents.webp)

Agents lists the OAuth clients registered as agents. Open one to see its allowed scopes and the workload identities that let it authenticate from another cloud without a stored secret.

![The Runs screen: a table of three runs with status, effects, unknown effects, obligations and denials, and the timeline of one run, whose operator actions are disabled with the reason that TAPE_URL is not set on the API server.](/img/console/runs.webp)

Runs shows durable agent runs and one run's timeline, with the operator actions redrive, reconcile, signal, cancel and compensate. The actions are sent to Tape; when the API server has no `TAPE_URL` they are disabled and the reason is shown under them. The runs in the screenshot were posted through the Tape ingest route. The local stack has no agent runtime and no Tape.

![The Hooks screen: two hook policies and a dry run in which an email address in the sample text is redacted.](/img/console/hooks.webp)

Hooks redact, limit or inspect traffic. The dry run sends sample text to a policy's test route and shows the output and which hooks ran. Redaction is pattern matching, not a guarantee that personal data is removed.

## Governance

![The Audit log: filters for resource kind, action and search, and a table of control-plane changes with time, action, resource, principal, status and duration.](/img/console/audit.webp)

The audit log is a content-free record of control-plane changes, each tied to its principal. Filter it, or export it as SIEM NDJSON. Secrets and prompts are never logged.

![The Integrations screen on the Google IAP tab: fields for the expected audience and access levels, generated Helm values and a GKE backend policy.](/img/console/integrations.webp)

Integrations generates configuration for Google Cloud IAP, workload identity federation, EnvoyLite, MDM fleets and OpenTelemetry. It only generates text to copy; nothing here changes the running system.
