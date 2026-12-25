# Access policies

Access policies (`kind: access-policy`, `/api/v1/policies`, evaluated by `pkg/accesspolicy`) provide one fail-closed rule model for controlling which callers can discover or invoke **models**, **MCP tools**, **shared skills**, and **A2A agents** across access points, model surfaces, and upstream connections.

Use access policies when you want one rule set to govern access across harnesses (`aiplex connect` and ClientPlex MDM profiles) and upstream providers—whether calls go through Business AI Code (BAIC), 3P Anthropic, 3P OpenAI, OpenAI-compatible endpoints, Vertex AI / Gemini Enterprise Agent Platform (GEAP), AWS Bedrock Runtime or Mantle, Azure OpenAI or Foundry, or Gemini Developer / Live APIs.

See [the request lifecycle](request-lifecycle.md) for where policy checks sit in the check pipeline, [authorization](authorization.md) for routes and grants, [policy rules on tool calls](tool-policy-rules.md) for MCP tool-level argument rules, and [ClientPlex](clientplex.md) for static client projections.

## Check a draft against both model backends

Suppose a rule should block `mock-gpt-ha` on the `local` access point. One backend might still admit the call. Check both before saving anything.

Start the local development stack with `aiplex dev --detach --quota-tariff`, then run `eval "$(aiplex dev env)"`. As an admin, open **Access points → Local development → Model simulation**. Select `mock-gpt-ha`, enable **Compare a draft policy** and choose **Compare policies**. The Console checks the current policy and the editable example in two separate reads. If the configuration or breaker state changes during the comparison, run it again.

The current policy should leave both backends eligible. The draft should block both and name rule `block-model`. Check the same condition in CI with two commands.

```bash
aiplex access-points simulate local --model mock-gpt-ha --expect eligible &&
aiplex access-points simulate local --model mock-gpt-ha --candidate - \
  --expect blocked --expect-rule preview-model-block/block-model -o json <<'YAML'
id: preview-model-block
scope: {kind: access_point, id: local}
planes: [model]
mode: enforce
default_effect: allow
rules:
  - id: block-model
    effect: deny
    subjects: {any: true}
    targets: {models: [mock-gpt-ha]}
YAML
```

`--candidate` accepts one JSON or YAML policy from a file or standard input. It replaces any policy with the same ID for this check only. `--expect` tests the overall outcome and exits 1 on a mismatch, keeping the report on stdout. The additional `--expect-rule policy-id/rule-id` check requires `--expect blocked` and a matching denial on every backend. It fails if no backend was evaluated, a different policy denied one route, or a missing grant, budget conflict or open breaker explains the block.

| Outcome | What to check next |
| --- | --- |
| `eligible` | The route reaches a backend that passed the simulated checks. Dispatch still checks credentials, hooks, capacity and remaining quota. |
| `blocked` | Check the access point's caller restrictions, then each backend's explanation and `code`, the error code a call gets. A denial before backend selection leaves the list empty. |
| `uncertain` | Read the incomplete checks. A pending approval, unverified groups or an unavailable budget tree can prevent a definite answer, even when another backend passes. |

The admin-only endpoint `POST /api/v1/access-points/{id}/simulate` uses your verified identity and the smallest plain and streaming request of the alias. It sends no model request, saves no policy and reserves no quota. Budget IDs show matching limits. The comparison price uses the routing weights in the report and does not predict a prompt's cost. See [routing](reliability-and-routing.md) for live selection. To test a hypothetical caller or group, use `aiplex policies explain`.

## How policies work

An access policy is a tenant-scoped JSON/YAML resource with:

- **`scope`**: where in the hierarchy the policy sits (`tenant`, `access_point`, `model_surface`, or `tool_connection`, plus `id` for non-tenant scopes).
- **`planes`**: optional plane filter (`model`, `tool`, `skill`, `agent`). Empty means the policy can evaluate across any plane its rules target.
- **`mode`**: `enforce` (blocks denied calls) or `audit` (evaluates every rule, emits OTel telemetry and ledger `audit_policy_rules`, and records audit hits without blocking valid requests; corrupt stored policies still fail closed on load—see [Audit mode, ledger, and OTel telemetry](#audit-mode-ledger-and-otel-telemetry)).
- **`default_effect`**: `allow` (denylist posture: permit unless a matching `deny` rule fires or an evaluation fails closed) or `deny` (allowlist posture: permit only when a matching `allow` rule fires and no `deny` rule fires). Empty defaults to `allow`.
- **`subjects`**: optional policy-level selector so the policy applies only when the caller matches (for example a specific group, principal, workload, role, or scope).
- **`rules`**: ordered rules (`id`, `effect: allow | deny`, `planes`, `subjects`, `except`, `targets`, optional CEL `when`, `message`, optional `expires_at`).

### Evaluation order and monotonic narrowing

Requests evaluate across the scope hierarchy from broad to narrow:

```
tenant  ──▶  access_point  ──▶  model_surface / tool_connection
```

1. **Monotonic narrowing**: Every applicable enforcing policy in the stack must admit the request. A policy on `access_point`, `model_surface`, or `tool_connection` can add restrictions, but it can never override a `deny` (or unmet allowlist) from a broader scope.
2. **Deny wins within a policy**: Inside a single policy, any matching `deny` rule denies immediately. Otherwise `allow` rules match for `default_effect: deny`, or non-denied calls pass for `default_effect: allow`.
3. **Fail closed**: If stored policies cannot be read or compiled, a policy or CEL expression evaluates to an error, or a group-sensitive rule is reached when the caller's group membership is unverified (`caller.groups_known == false`), the request is refused—never permitted by default.

## Resource format

```yaml
id: interns-no-frontier
description: Restrict interns from frontier models across all providers
scope:
  kind: tenant
planes:
  - model
mode: enforce
default_effect: allow
rules:
  - id: deny-opus-and-frontier-for-interns
    effect: deny
    subjects:
      groups:
        - source: source-corp
          id: interns
    targets:
      models:
        - "claude-opus-*"
      model_labels:
        tier:
          - frontier
    when: 'model.provider != "mock" || model.alias != ""'
    message: interns cannot invoke frontier or Opus models
```

Key limits enforced at save time (`pkg/accesspolicy.Policy.Validate`):

- At most **64** rules per policy and **64** rules per scope (`MaxRules`, `MaxRulesPerScope`).
- At most **128** selector entries per list field (`MaxSelectorItems`) and **32** keys in `targets.model_labels` (`MaxLabelKeys`, max **64** bytes per key).
- At most **256** bytes per glob/RE2 pattern (`MaxPatternBytes`), **1024** bytes and **256** AST nodes per CEL `when` expression (`MaxExpressionBytes`, `MaxASTNodes`), and **10,000** runtime CEL cost units (`MaxEvalCost`).
- At most **200** bytes for rule `message` and **500** bytes for `description` (`MaxMessageBytes`, `MaxDescriptionBytes`), printable UTF-8 only.

## Caller and source-qualified group matching

Callers are matched solely from the verified identity token and resolved directory context (`subjects` / `except` inside a policy or rule):

| Field | Matches |
| --- | --- |
| `any` | Matches any verified caller (subject to `except`). |
| `groups` | List of `{source, id}` `GroupRef` objects. When `source` is omitted on a static/CLI policy, `id` matches across verified group IDs; when `source` is set (such as `source-corp` or `okta/pool-1`), both source and group ID must match. |
| `principals` | Verified `principal_id` values (`glob_match` supported). |
| `subjects` | Verified raw/pool subject identifiers. |
| `workloads` | Verified actor/workload identifiers. |
| `roles` | Verified AIPlex roles (`admin`, `deployer`, `viewer`, `agent`). |
| `scopes` | Verified OAuth scopes / grants. |

**Unknown group membership never degrades to empty:** When the identity verifier marks `caller.groups_known == false` (for example, missing, stripped, or overage group claims), any policy or rule that inspects `subjects.groups`, `except.groups`, or CEL `caller.groups` / `caller.group_refs` / `in_group(...)` fails closed with `503 ACCESS_POLICY_UNAVAILABLE` (or `access_policy_unavailable` on MCP JSON-RPC) rather than pretending the caller belongs to no groups. Rules that do not target the requested resource or inspect groups still allow unrelated requests to proceed.

## Cross-provider model targeting

Model rules operate on normalized metadata across every LLMPlex protocol wire (BAIC, Anthropic Messages & Message Batches, OpenAI Chat Completions, Responses, Realtime WebSocket, Batches & Files, OpenAI-compatible, Vertex AI / GEAP, AWS Bedrock Runtime & Bedrock Mantle, Azure OpenAI & Foundry, and Gemini Developer / Live APIs):

| Target field | Source |
| --- | --- |
| `targets.models` | Matches either the caller-facing access-point alias (`model.alias`, e.g. `claude-opus-4-6`) OR the resolved canonical model ID (`model.id`, e.g. `claude-opus-4-6` on native/routed calls). Supports glob patterns (`*`, `?`, `[...]`). |
| `targets.native_models` | Matches the upstream surface's `native_model` (for example a Vertex publisher model path, Bedrock ARN/inference profile, or Azure deployment name). |
| `targets.providers` | Matches `surface.EffectiveProvider()` / provider ID (`anthropic`, `openai`, `openai-compatible`, `bedrock`, `azure-openai`, `gemini-developer`, `businessaicode`, `vertex`, `geap`, `mock`, etc.). |
| `targets.protocols` | Matches the wire protocol (`anthropic-messages`, `openai-chat`, `openai-responses`, `openai-realtime`, `vertex-generate`, `gemini-generate`, `bedrock-invoke`, `google-businessaicode`, etc.). |
| `targets.surfaces` | Matches the saved `model-surface` ID (`surface.id`). |
| `targets.operations` | Matches the catalog operation ID (for example `anthropic.messages`, `bedrock.converse`, `bedrock-mantle.messages`, `openai.v1.responses`, `businessaicode.generateContent`). |
| `targets.model_labels` | Matches operator-defined labels from `ModelSurface.ModelLabels` (map of `label_key -> [glob patterns]`), letting you gate models by logical capability tags such as `tier: [frontier]` or `compliance: [hipaa]` across multiple cloud providers at once. |
| `targets.access_points` | Matches the access point ID (`/ap/<id>`). |

All non-empty target fields within a single rule AND together; within a single list field (`models`, `providers`, `model_labels[k]`, etc.), values OR together. If all target fields are omitted (`targets.IsZero()` with `any: false`), the rule matches no target unless `any: true` is set explicitly.

A [batch](model-batches.md#models-of-a-batch) can name several models. The policies decide about each of them, and one denied model refuses the batch with a message that starts with that model. Operations on something that exists already, such as `openai.v1.batches-get` or `openai.v1.files-content`, name no model, so no `targets.models` rule matches them. A policy with `default_effect: deny` needs a rule that allows them by `targets.operations`.

Model access policies run inside LLMPlex's per-backend `Authorize` callback on every protocol wire **and** inside backend-routing selection, capacity-exempt paths, and WebSocket handshakes, preventing a denied caller from switching to another provider wire or alias for the same canonical model or surface.

## Planes, discovery, and refusals

The same `access-policy` engine governs all four workload planes:

| Plane | Invocation enforcement | Discovery hiding | Denial & error codes |
| --- | --- | --- | --- |
| **`model`** | Every `/ap/{id}/...` model wire, routed backend selection, native gateway (`/api/v1/llm/...`), and WebSocket upgrade (`/v1/realtime`, `BidiGenerateContent`) | `/ap/{id}/v1/models` hides models unconditionally denied for the caller | HTTP `403` (`X-Aiplex-Error-Code: ACCESS_POLICY_DENIED`) or `503` (`ACCESS_POLICY_UNAVAILABLE`) rendered in the wire's native error schema |
| **`tool`** | `/ap/{id}/mcp` `tools/call` and `POST /api/v1/mcp/connections/{id}/invoke` (evaluated after `toolpolicy` rules) | Aggregate and per-connection `tools/list` hides tools unconditionally denied when independent of `args` and `request.time` | Access-point MCP: JSON-RPC `-32001` with `data.reason` `access_policy_denied` or `access_policy_unavailable`; direct connection invoke: HTTP `403` / `503` |
| **`skill`** | Shared skill bundle pulls: `GET /ap/{id}/skills/{id}/bundle`, and `GET /api/v1/skills/{id}/versions/{version}` for the owner and operators, or with `?access_point=<id>` | `GET /ap/{id}/skills` and `GET /api/v1/skills` filter denied skills | HTTP `403 ACCESS_POLICY_DENIED` or `503 ACCESS_POLICY_UNAVAILABLE`. The direct route answers anybody else with `403 ACCESS_POINT_REQUIRED` before it reads a policy. |
| **`agent`** | Access-point agent invoke (`POST /ap/{id}/agents/{agent}/invoke` and `POST /ap/{id}/a2a/{agent}`), direct A2A connection invoke (`POST /api/v1/a2a/connections/{id}/invoke`), and shared agent invoke (`POST /api/v1/a2a/shared/{id}/invoke`) | `GET /ap/{id}/agents` and `GET /api/v1/a2a/shared` filter denied agents | HTTP `403 ACCESS_POLICY_DENIED` or `503 ACCESS_POLICY_UNAVAILABLE` (with `X-Aiplex-Error-Code` on `/ap/{id}`) |

### Interaction with `toolpolicy`

On MCP tool calls and `tools/list`, existing connection/access-point `pkg/toolpolicy` rules continue to run first, and unified `access-policy` rules targeting `plane: tool` run alongside them. If either fails or denies, the call is denied and the tool is hidden from listings. `pkg/toolpolicy` also shares `path_under`, `url_host`, `lower`, and source-qualified `caller.group_refs` / `in_group(...)` helpers directly with `pkg/accesspolicy`.

## Audit mode, ledger, and OTel telemetry

Setting `mode: audit` lets operators roll out new rules safely before switching to `mode: enforce`:

- **Usage ledger (`pkg/usageledger.Record`)**:
  - Blocked calls record `error_class: "access_policy_denied"` (or `"access_policy_unavailable"`), `policy_id`, and `policy_rule`.
  - Allowed calls with matching audit-mode rules record up to 16 `policy_id:rule_id` entries in `audit_policy_rules`.
- **OpenTelemetry (`pkg/telemetry`)**:
  - Counter `aiplex.access_policy.decisions` tracks every evaluation using strictly **bounded attributes**: `aiplex.access_policy.plane` (`model`, `tool`, `skill`, `agent`), `aiplex.access_policy.mode` (`enforce`, `audit`), and `aiplex.access_policy.decision` (`allow`, `deny`, `error`). High-cardinality policy or rule IDs are never attached as metric labels.
  - Execution spans record `aiplex.access_policy.decision` plus `aiplex.access_policy.id` and `aiplex.access_policy.rule` when a deciding policy/rule fires.

## CEL expression environment

Optional `when` expressions are compiled and type-checked at save time (`PUT /api/v1/policies/{id}`). Available top-level objects:

- `caller`: `principal`, `subject`, `kind`, `workload`, `groups_known` (`bool`), `groups` (`list<string>`), `group_refs` (`list<{source, id}>`), `roles`, `scopes`, `auth_method`.
- `access_point`: `id`, `group_provider`, `labels`.
- `request`: `tenant_id`, `method`, `path`, `protocol`, `operation`, `alias`, `client_kind`, `trace_id`, `time` (`timestamp`, UTC).
- `model`: `id`, `alias`, `native_model`, `provider`, `protocol`, `operation`, `surface_id`, `labels`.
- `surface`: `id`, `provider`, `protocol`, `origin`, `location`, `publisher`.
- `tool`: `connection_id`, `name`, `title`, `tool_set`, `annotations` (`read_only`, `destructive`, `idempotent`, `open_world`).
- `args`: request/tool JSON object (up to `64 KiB` on tool invocations).
- `skill` / `agent`: resource identity, `owner`, `tenant_id`, `visibility`, `tags` / `skills`, and `trust`.
- `trust`: `available`, `verified`, `tier`, `digest`, `attested`, `quarantined`, `has_metrics`, `deduplicated_uses`, `distinct_principals`, `distinct_non_owner_principals`, `distinct_groups`, `success_rate`, `wilson_lower_bound`, `trust_score`.

Built-in pure CEL helpers: `lower(s)`, `path_under(path, root)`, `url_host(url)`, `any_in(a, b)`, `glob_match(val, pattern)`, and `in_group(caller.group_refs, id)` / `in_group(caller.group_refs, source, id)`.

## Dry-run API, CLI, SDK, and ClientPlex projection

### API endpoints

All `/api/v1/policies` routes require an `operator` (`admin` or `deployer`) within the verified tenant:

| Method & Path | Purpose |
| --- | --- |
| `GET /api/v1/policies/` | List tenant access policies with current revisions |
| `GET /api/v1/policies/{id}` | Fetch one access policy |
| `PUT /api/v1/policies/{id}` | Create (`If-Match: 0`) or replace (`If-Match: <rev>`) after schema + CEL validation |
| `DELETE /api/v1/policies/{id}` | Delete (`If-Match: <rev>`, positive revision required) |
| `POST /api/v1/policies/explain` | Dry-run the full tenant/AP/surface stack (plus an optional unsaved `candidate`) against sample `EvalInput` |
| `POST /api/v1/policies/project` | Compute static per-group `Allowed` / `Denied` model projection for an access point (`access_point_id` + `group`) |
| `POST /api/v1/policies/{id}/test` | Dry-run a single saved policy or inline `policy` against sample `EvalInput` |

Dry-run endpoints write no usage ledger records and mutate no stored resources. Typed methods for all seven endpoints are available across:

- **Go SDK (`sdk/aiplex`)**: `ListPolicies`, `GetPolicy`, `PutPolicy`, `DeletePolicy`, `ExplainPolicy`, `ProjectPolicies`, and `TestPolicy`
- **TypeScript SDK (`sdk/typescript`)**: `listPolicies`, `listPoliciesPage`, `getPolicy`, `putPolicy`, `deletePolicy`, `explainPolicy`, `projectPolicies`, and `testPolicy`
- **Python SDK (`sdk/python`)**: `list_policies`, `list_policies_page`, `get_policy`, `put_policy`, `delete_policy`, `explain_policy`, `project_policies`, and `test_policy`
- **Web Console (`/policies`)**: operator UI for listing, JSON editing (`If-Match`), deleting, dry-run stack explaining, and group model projecting, plus tenant `access_policies` resource counts and usage ledger `policy_id`/`policy_rule` filtering.

Tenant policy stacks compile and validate once per resource store revision (`VersionedStore`) and automatically invalidate when any `access-policy` resource is saved or removed. Declarative organization configs (`aiplex org init|validate|apply`) also manage `access_policies` alongside tenants, access points, and budgets.

### CLI workflow (`aiplex policies`)

Quickly add or update group-based model restrictions without hand-writing YAML:

```bash
# Block Opus and frontier-labeled models for the interns group from provider "corp"
aiplex policies deny-model interns-no-opus \
  --group interns --group-provider corp \
  --model "claude-opus-*" --label tier=frontier \
  --message "interns cannot use Opus models"

# Create an allowlist policy for an engineering group
aiplex policies allow-model eng-frontier \
  --group eng --group-provider corp \
  --model "claude-sonnet-4-5" --provider anthropic \
  --access-point ide

# Save or replace a full YAML/JSON policy with optimistic concurrency
aiplex policies apply interns-no-opus -f policy.yaml

# Dry-run the full stack before saving a candidate policy
aiplex policies explain --model claude-opus-4-6 --group interns --access-point ide --candidate policy.yaml

# Dry-run one policy rule directly
aiplex policies test interns-no-opus --model claude-opus-4-6 --group interns --group-provider corp

# Convert legacy tool-connection or access-point rules into access policies (dry-run or --apply)
aiplex policies migrate --connection github --access-point ide
aiplex policies migrate --connection github --access-point ide --apply

# Inspect and remove policies
aiplex policies list
aiplex policies get interns-no-opus -o yaml
aiplex policies delete interns-no-opus --revision 1 --yes
```

`aiplex policies migrate` rewrites legacy `toolpolicy` expressions (`tool.connection` → `tool.connection_id`, `tool.annotations.{read_only,destructive,idempotent,open_world}` → `*_hint`, `caller.agent` → `caller.workload`, `caller.client` → `request.client_kind` with verification warning, and explicit refusal on `request.time` prompting migration to `expires_at`).

### Projecting policies to harnesses

Harnesses configured with ClientPlex can now reference an AIPlex access point directly as `destination_ref` (`/ap/<id>`, with three-way collision refusal against `model-surface` and `client-destination`), and operators can project group model allowlists into client artifacts with `aiplex policies project`:

```bash
# Inspect static effective allow/deny status for one or more groups
aiplex policies project --access-point ide --group interns --group eng

# Render Claude Apps Gateway GroupModelRule YAML/JSON (merging groups with identical model sets)
aiplex policies project --access-point ide --group interns --group eng --format claude-gateway

# Render Antigravity allowed_models + default_model projection for one group
aiplex policies project --access-point ide --group eng --format antigravity

# Auto-project MDM bundles for a caller group
aiplex mdm export --target files --os macos --access-point ide --clients antigravity,branchyard --group interns
```

In Go, `clientplex.ProjectClaudeGatewayPolicies` and `clientplex.ProjectAntigravityModels` turn `[]accesspolicy.GroupProjection` into sorted rules/lists and emit explicit warnings whenever conditional CEL/request-time rules cannot be represented statically in a client config—leaving runtime enforcement authoritative on the AIPlex access point. Both `POST /api/v1/clients/registrations/{id}/plan` (optional `group`, `groups`, `access_point_id`, `desktop` request body) and `POST /api/v1/integrations/mdm/render` (`group` / `group_source`) support the same automatic group projection.

