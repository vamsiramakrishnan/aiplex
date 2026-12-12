# Choosing an AI gateway

Start with the decision your team needs to make. If an existing gateway already enforces the right policy on every route, another proxy adds latency and another place to debug. If you need to decide whether to expand a coding-tool rollout, look for evidence that connects managed settings, developer identity, policy decisions and spend.

This guide covers **AIPlex v0.8.0**. We reviewed the linked product documentation on 12 December 2026. We have not run a comparative benchmark. Confirm the edition, deployment model and support terms before buying.

## Which alternatives should you test?

### Open-source gateways and their commercial editions

| Start with | When the requirement is | What to check |
| --- | --- | --- |
| [LiteLLM](https://docs.litellm.ai/) | Broad provider compatibility, a Python SDK, MCP tools and A2A agents. | [Budget reservation](https://docs.litellm.ai/docs/proxy/budgets) can reserve estimated costs for eligible requests. Its coverage depends on scope and pricing. Check what happens on an unpriced route and after a cancelled stream. |
| [Bifrost](https://getbifrost.ai/pricing) | An OpenAI-compatible endpoint, virtual keys, routing rules and [hierarchical budgets](https://docs.getbifrost.ai/features/governance/budget-and-limits). | Map customers, teams and keys to your actual identities. Verify the features available in your chosen edition. |
| [agentgateway](https://agentgateway.dev/docs/kubernetes/latest/documentation/about/overview/) or [Agent Router](https://theagentrouter.ai/) | Your platform team already runs Kubernetes or Envoy and wants to reuse gateway policy or telemetry. | Trace an actual model call through your existing ingress. Identify which component owns each retry and each billable attempt. |

### Commercial and managed platforms

| Start with | When the requirement is | What to check |
| --- | --- | --- |
| [TrueFoundry](https://www.truefoundry.com/ai-gateway) | Governing coding assistants across employee laptops. Its [setup utility](https://github.com/truefoundry/tfy-local-ai-setup) discovers and configures Claude Code and Codex. | Run an upgrade on an already configured laptop. Identify the caller behind a managed request. Compare the report with the assigned device list. |
| [Portkey](https://portkey.ai/features/observability) | Tracing requests and applying [built-in guardrails](https://portkey.ai/features/guardrails). | Inspect a failed run. Check how much of the prompt and tool payload operators can see, where logs reside and how to delete them. |
| [Kong](https://developer.konghq.com/ai-gateway/get-started-with-ai-agent/) or [Azure API Management](https://learn.microsoft.com/en-au/azure/api-management/genai-gateway-capabilities) | Extending the API management platform your team already operates. | Verify which credentials reach the backend and which identity the gateway uses to meter and authorize requests. |
| [Google Cloud Agent Gateway and Apigee](https://docs.cloud.google.com/gemini-enterprise-agent-platform/govern?hl=en) | A Google Cloud deployment using agent identities, IAM and Model Armor. | Trace both an agent and the employee who delegated work. Check the direct provider path as well as the managed route. |
| [Cloudflare AI Gateway](https://developers.cloudflare.com/ai-gateway/features/unified-billing/) | Managed billing and [edge caching](https://developers.cloudflare.com/ai-gateway/features/caching/). | Compare the logging, billing and retention settings for your own credentials and provider access managed by Cloudflare. |

## Where AIPlex fits

Consider AIPlex when you want to operate an Apache 2.0 control plane yourself and need **the same rollout to answer all three questions**.

1. **Which laptops need attention?** [Client setup](../managed-client-paths.md) previews a change, checks the result and supports undo. [Fleet](../fleet-rollouts.md) groups unresolved devices by next action and withholds delivery advice on incomplete reports. Your device management system (MDM) delivers bundles. Compare its assignment list with enrollments because missing laptops are absent from the gate.
2. **Would a fallback defeat a proposed restriction?** [Simulate a draft](../access-policies.md#check-a-draft-against-both-model-backends) with `--expect blocked --expect-rule preview-model-block/block-model` using the example policy. The check fails if one backend is eligible or an outage explains the denial. Simulation uses the signed-in administrator and a representative stateless request. Test other identities, hooks and remaining quota at dispatch.
3. **Whose budget paid for the work?** Use [organization allocations](../organization-allocation.md) for a shared ceiling and [quota policies](../quotaplex-allocation-and-metering.md) for separate principal and actor limits. An agent's internal calls require their own instrumentation. Compare the [usage coverage](../reference/usage-formats/coverage.md) for each protocol with the provider's billing export.

## Run the same pilot on both systems

Choose the closest alternative above. Keep the clients, upstreams, identities, budgets and failure schedule fixed. Record the versions, enabled features, operator time and manual steps.

| Exercise | Evidence to collect |
| --- | --- |
| Enroll two users in different groups behind the same edge. Revoke one user's access. | The two identities have distinct decisions and charges. In [required IAP mode](../enforced-egress.md), authenticate each human at IAP. A broker with a shared service account collapses their identities. |
| Leave one assigned laptop unenrolled and modify another laptop's managed file. Pause, then roll back. | Compare assigned, enrolled and verified counts. Record every write after the pause and compare restored files with their original bytes. A request ID alone cannot establish which local process sent it. |
| Fail the primary, cancel a stream, interrupt settlement and restart the gateway. | Match provider attempts to holds, settlements and unresolved charges by request ID. No duplicate charge should appear. AIPlex includes [local failure drills](../operations-resilience.md). |
| Reconcile one provider billing period. | List unmatched requests, unpriced usage and unexplained cost differences separately. The [billing comparator](../production-qualification.md) needs provider evidence supplied by the operator. |

Review [what has run against live services](../project-status.md#validation) before relying on a result. AIPlex has local recovery and emulator coverage. Production workstation enrollment, managed database failover and provider invoice reconciliation still need live qualification.
