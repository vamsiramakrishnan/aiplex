# Two checks to review and reuse

From the repository root, run both checks against in-process fixtures.

```sh
go test ./examples/mcp-task -run '^TestReviewedTaskExamples$' -count=1 -v
```

The tests execute the JSON files with the real CEL runtime. They use no
network, model or cloud credentials. For a live check, expose the read-only
tools below through one QuotaPlex-enabled access point. These are example
connector contracts. The local development stack does not supply them.
Each tool returns the fields below in MCP `structuredContent`.

## Release

`release.json` checks one artifact. Set the input to the exact release ID,
tag and target. A target contains repository, commit, platform and artifact
filename. Each connector must derive its answer from the named source.

| Tool | Required evidence |
| --- | --- |
| `releases__artifacts` | Look up the repository, tag and platform. Return `complete` and `records`, including drafts. Each record has `release_id`, `tag`, `target`, `draft` and the observed artifact's `sha256`. |
| `builds__receipt` | Find the signed build receipt for the target. Return `verified`, the attested `target` and its `sha256`. |
| `tap__resolve` | Resolve the current formula for the repository and platform. Return its actual `release_id`, `tag`, `target` and `sha256`. |

Use string IDs and lowercase hexadecimal SHA-256 digests. Never fill a
missing field from the query. The check requires exactly one public match
and agreement with both independent reads. It does not run an installer.

## Fleet

`fleet.json` compares the assigned population with measured traffic. Both
tools receive the full input scope and must return the observed `scope`
and a boolean `complete`. Require unique device IDs in ascending order.

- `inventory__assigned` returns `ids` from the pinned assignment revision.
- `traffic__observations` returns `records` with exactly `id`,
  `identity_verified`, `routed` and `direct_blocked` for each observed
  device during that policy window. Derive each flag from independent
  evidence. An installed configuration alone proves none of them.

An empty assignment, partial observation set, missing device, unknown
flag or different scope cannot pass. Keep each cohort within the
[task limits](../../docs/mcp-task.md).

## Pin after review

Choose a template, replace its input and inspect the actual tool schemas.
With `TEAM` set to the access point, plan the check and review the digest.

```sh
file=examples/mcp-task/release.json
aiplex mcp sdk "$TEAM"
aiplex mcp task "$TEAM" --plan "$file" > plan.json
cat plan.json
```

Save the approved contract with the task. Use one retry key per intended
run. Repeating that key retrieves the receipt. Keep the pin in source
control and investigate drift before approving any replacement.

```sh
pin=$(jq -er '.contract | select(test("^[0-9a-f]{64}$"))' plan.json)
jq --arg pin "$pin" '.contract = $pin' "$file" > reviewed.json
aiplex mcp task "$TEAM" --run reviewed.json --key check-001
```
