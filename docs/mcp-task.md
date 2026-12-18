# Run a verified MCP task

Use `aiplex mcp task` when a check needs its own call limit, a fresh
verification read and a receipt. The AIPlex API runs both expressions under
the caller's permissions, without asking a model to plan or judge the run.
For an interactive query that only needs the result, use [code mode](mcp-code.md).

## Check a result locally

Start a fresh local stack with mock tools and a USD tariff. This example
uses Bash and `jq`. The first expression adds two counts. The second reads
the expected total from the mock echo tool and compares the two strings.

```bash
aiplex dev --detach --quota-tariff --no-default-origins
eval "$(aiplex dev env)"
cat > check.json <<'JSON'
{
  "source": "call('local-tools__add', input.counts).content[0].text",
  "verify": "call('local-tools__echo', {'text': input.input.expected}).content[0].text == input.value",
  "input": {"counts": {"a": 5, "b": 7}, "expected": "12"},
  "max_calls": 2,
  "verify_calls": 1,
  "max_usd": "0.004",
  "verify_usd": "0.002"
}
JSON
aiplex mcp task local --plan check.json > plan.json
cat plan.json
```

Expect `planned` and a 64-character contract digest. Planning checks the
program against the caller's catalog without invoking the tools or holding
funds. Inspect the tool definitions with `aiplex mcp sdk local`. Review the
expressions and limits, then pin the contract and run the check.

```bash
pin=$(jq -er '.contract | select(test("^[0-9a-f]{64}$"))' plan.json)
jq --arg pin "$pin" '.contract = $pin' check.json > reviewed.json
aiplex mcp task local --run reviewed.json --key counts-1
aiplex mcp task local --get counts-1
```

Expect `passed` and two tool calls. Each costs USD 0.002 under the
[local tariff](budgets.md). Try the same program with an incorrect expected
total. This run should print `failed` and exit nonzero. Both calls still count.

```bash
jq '.input.expected = "13"' reviewed.json > mismatch.json
aiplex mcp task local --run mismatch.json --key counts-2
```

Stop the fixture with `aiplex dev stop`. The default store is in memory.
Use a persistent store if you need to look up receipts after a restart.

## Decide what the verifier proves

The API gives a task up to 90 seconds. Both phases use
[bounded CEL](mcp-code.md#changes-failures-and-limits) and must each execute
at least one read. The work expression (`source`) receives
the original `input`. The verifier (`verify`) receives the result as
`input.value` and the original input as `input.input`. It must return a boolean.

The example tests agreement with a supplied value. For a release check, read
the artifact digest from the release and compare it against a separate build
receipt for the same commit and platform. Review the verifier and its data
sources. A fresh call alone cannot establish that the source is independent,
accurate or current. Limit access to reviewed read-only tools.

The [release and fleet examples](https://github.com/vamsiramakrishnan/aiplex/tree/v2.1.0/examples/mcp-task)
show how to compare two sources for the same target.

## Set the limits

| Field | Effect |
| --- | --- |
| `max_calls`, `verify_calls` | Set a total of 2–32 calls. Work gets up to `max_calls - verify_calls` calls. The verifier gets up to `verify_calls`. Each phase needs at least one call. |
| `max_usd`, `verify_usd` | Optional pair of decimal strings. Work can spend up to `max_usd - verify_usd`. The verifier draws from the remaining total. Both amounts must be positive and the reserve must be smaller than the total. |

Each admission includes settled charges, outstanding holds and the next
call's maximum charge. QuotaPlex checks the task and all applicable ordinary
limits together. The verification reserve only protects capacity inside this
task. Another task can exhaust a shared budget. A policy change can stop the
next call. A lost reply leaves uncertain charges held pending reconciliation.

Dollar limits use gross USD before discounts at the configured tariff. They
require a known positive price. Provider invoices can differ from these
internal charges.

## Reuse a reviewed check in CI

Commit the reviewed task with its `contract` pin. The pin covers both
expression strings, the limits and every referenced tool's name,
description and input and output schemas, including references in unused
branches. Changing the input or adding an unrelated tool leaves it valid.
Each caller still needs permission. Review input constraints separately.
If the contract changes, inspect the dependency and review a new plan before
updating the pin.

With the CI identity signed in and `TEAM` set to the access point, use a
unique key for each intended run. This example uses the GitHub Actions run ID.

```bash
aiplex mcp task "$TEAM" --run reviewed.json --key "counts-${GITHUB_RUN_ID}"
```

`--run` succeeds only for `passed`. A negative verdict is `failed`.
`incomplete` means the task could not establish a verdict. The receipt omits
the raw input and result. Check two fields even if the check failed.

- `attempts` links each phase to its request and attempt IDs. The API records
  the ID before admission. A `pending` attempt has no recorded quota decision
  yet. Use `aiplex usage records --request-id ID` to look up a specific call.
- `budgets` separates `settled` from `held`. Divide the integer amounts by
  ten raised to the reported `scale`. For example, `4000` at scale `6` means
  USD 0.004. The reserve is part of the total. Never add it to the spend.

After a disconnect, use the same caller, access point and key to inspect the
receipt. Lookup skips discovery and tool calls, so a connector outage alone
does not prevent you from reading it.

```bash
aiplex mcp task "$TEAM" --get "counts-${GITHUB_RUN_ID}"
```

Successful lookup can return `running`, `failed` or `incomplete` as well as
`passed`. Check the receipt's `state` before continuing. If a process stops
before recording the verdict, lookup reports `incomplete` after the deadline.
Late accounting evidence can change the balances without changing the verdict.

Use 1–64 ASCII letters, digits, dots, underscores or hyphens for the key.
Start with a letter or digit. The API retains the key with the attempts,
even after the task expires. Repeating the same request with its key reads
the receipt without dispatching again. Changing the request under that key
fails. Never switch to a fresh key automatically after an uncertain response.
