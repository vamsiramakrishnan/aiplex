---
title: aiplex fleet
sidebar_label: fleet
description: "Fleet rollouts: stage an enrollment bundle across developer devices and see the evidence"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
A fleet rollout moves one approved enrollment bundle per operating system
through an ordered list of rings, and records the evidence each enrolled device
returns. Your MDM product delivers the files; AIPlex records which devices
received the bundle, which developers signed in, which harness made a managed
model turn and which devices need attention. It does not run commands on
devices or change network policy.

  aiplex fleet rings create canary -f ring.yaml
  aiplex fleet rollouts create q1-policy -f rollout.yaml
  aiplex fleet devices enroll --agent fleet-devices --binding laptop-17 --ring canary --os macos
  aiplex fleet rollouts status q1-policy
  aiplex fleet rollouts promote q1-policy --reason "canary met its gate"

Devices and developers send device receipts with aiplex fleet report. See
docs/fleet-rollouts.md.

Usage:
  aiplex fleet [flags]
  aiplex fleet [command]

Examples:
  aiplex fleet rollouts list
  aiplex fleet rollouts status q1-policy

Available Commands:
  rings       Rings: cohorts of enrolled devices and the gate a rollout must meet
  rollouts    Rollouts: move an approved bundle through rings and decide when to go on
  devices     Enrolled devices: bind a device credential to a ring and an operating system
  report      Send device receipts: file checks, network probes, sign-in and model turns

Flags:
  -h, --help[=true|false]   help for fleet

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex fleet [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex fleet rings`

```text
A ring is a named cohort of enrolled devices with a gate. A fleet rollout moves
past a ring only when the ring's gate is met: a share of its devices verified,
a least number of verified devices, and at most so many failed or in conflict.

  aiplex fleet rings create canary -f ring.yaml

where ring.yaml is:

  id: canary
  display_name: Canary laptops
  gate: {min_verified_percent: 100, min_verified_devices: 1, max_failed_devices: 0}

A ring is removed in two steps. 'retire' refuses new references to it (rollout
creates, device enrollments and device moves) while existing devices and rollouts
keep resolving it. 'delete' then removes a retired ring that no device and no
rollout, in any state, still lists.

  aiplex fleet rings retire canary
  aiplex fleet rings delete canary --yes

Usage:
  aiplex fleet rings [flags]
  aiplex fleet rings [command]

Examples:
  aiplex fleet rings list
  aiplex fleet rings get canary

Available Commands:
  list        List rings
  get         Show one ring
  create      Create a fleet ring from a file
  update      Replace a fleet ring from a file
  retire      Refuse new references to a ring so it can be deleted
  reinstate   Allow new references to a retired ring again
  delete      Delete a fleet ring

Flags:
  -h, --help[=true|false]   help for rings

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex fleet rings [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rings list`

```text
List rings

Usage:
  aiplex fleet rings list [flags]

Aliases:
  list, ls

Examples:
  aiplex fleet rings list
  aiplex fleet rings list -o json

Flags:
  -h, --help[=true|false]   help for list

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rings get`

```text
Show one ring

Usage:
  aiplex fleet rings get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex fleet rings get canary
  aiplex fleet rings get canary -o yaml > ring.yaml

Flags:
  -h, --help[=true|false]   help for get

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rings create`

```text
Create a fleet ring from a file

Usage:
  aiplex fleet rings create <id> [flags]

Examples:
  aiplex fleet rings create canary -f ring.yaml

Flags:
  -f, --file string         JSON or YAML specification, or - for stdin
  -h, --help[=true|false]   help for create

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rings update`

```text
Replaces a ring's gate, names and retired flag. A specification file without retired reinstates a retired ring, so start from 'get -o yaml'.

The file replaces the whole specification. It may be a bare specification or the
record printed by 'aiplex fleet rings get -o yaml'. A record's revision is pinned: the
write is refused (exit 5) if the ring has changed since the record was read.
--expected-revision pins a revision explicitly. A bare specification is written
at the revision read just before the write.

Usage:
  aiplex fleet rings update <id> [flags]

Examples:
  aiplex fleet rings update canary -f ring.yaml
  aiplex fleet rings get canary -o yaml > ring.yaml   # edit, then:
  aiplex fleet rings update canary -f ring.yaml

Flags:
      --expected-revision uint   Revision the ring must be at (pinned, not read for you). Default: the revision of a record file, else the current one
  -f, --file string              JSON or YAML specification or record, or - for stdin
  -h, --help[=true|false]        help for update

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rings retire`

```text
Marks the ring retired. A retired ring is refused by rollout create, device
enroll and device move (FLEET_RING_RETIRED). Devices and rollouts that already
list it keep resolving it and its gate still applies. This is the step before
'aiplex fleet rings delete', which also needs every device and rollout that lists
the ring to be gone. 'aiplex fleet rings reinstate' undoes it.

The write is made at the ring's current revision, read just before it, or at
--expected-revision; a ring that changed since is refused (exit 5).

Usage:
  aiplex fleet rings retire <id> [flags]

Examples:
  aiplex fleet rings retire canary

Flags:
      --expected-revision uint   Revision the ring must be at (pinned, not read for you). Default: the current revision, read just before the write
  -h, --help[=true|false]        help for retire

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rings reinstate`

```text
Clears the ring's retired flag, so rollout creates, device enrollments and device moves may name it again.

The write is made at the ring's current revision, read just before it, or at
--expected-revision; a ring that changed since is refused (exit 5).

Usage:
  aiplex fleet rings reinstate <id> [flags]

Examples:
  aiplex fleet rings reinstate canary

Flags:
      --expected-revision uint   Revision the ring must be at (pinned, not read for you). Default: the current revision, read just before the write
  -h, --help[=true|false]        help for reinstate

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rings delete`

```text
Deletes a ring that is retired and that no device and no rollout lists, in any state (completed and rolled-back rollouts included). Retire the ring first, then delete or move the devices and rollouts that still list it. Enrolled devices keep their ring name until you change them.

Usage:
  aiplex fleet rings delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex fleet rings delete canary --yes

Flags:
  -h, --help[=true|false]   help for delete
  -y, --yes[=true|false]    Do not ask for confirmation (required when there is no terminal)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex fleet rollouts`

```text
A fleet rollout names one approved enrollment bundle digest per operating system
(the digest 'aiplex mdm plan' prints), the rings it moves through in order, the
access point whose managed model turns count as evidence, and the evidence a
device needs before it counts as verified.

  aiplex fleet rollouts create q1-policy -f rollout.yaml
  aiplex fleet rollouts status q1-policy
  aiplex fleet rollouts promote q1-policy --reason "canary met its gate"

Each decision (promote, pause, resume, rollback, complete) needs a reason and is
recorded with the revision it was made against. A decision that would move past
a ring whose gate is not met is refused unless you add --override-gate; the
override is recorded. access_point, bundles, rings and content_policy cannot
change after creation: create a new rollout for a new bundle.

A create first records the rollout as preparing, takes one claim per ring and
operating system, then activates it in one revision-checked write. While it is
preparing no device targets it and no gate is evaluated. If a create is
interrupted, repeating the same create finishes it; a different specification
for the same ID is refused (FLEET_ROLLOUT_EXISTS), and so is any change to a
preparing rollout. Delete a preparing rollout to give up on it.

A rollout names the evidence its content-policy rehearsal must show. Without
content_policy the rehearsal is generic: it shows that a managed hook denied the
exchange, not which hook or why. To name the rule, add to the specification:

  content_policy: {hook: policy/hook, policy_revision: 3, phase: request, rule: sdp_match}

AIPlex checks the hook, revision and phase against the tenant's hook policies at
create. For Model Armor sensitive-data protection the positive rule is sdp_match.

Usage:
  aiplex fleet rollouts [flags]
  aiplex fleet rollouts [command]

Examples:
  aiplex fleet rollouts list
  aiplex fleet rollouts status q1-policy

Available Commands:
  list        List fleet rollouts
  get         Show one fleet rollout and its decisions
  create      Create a fleet rollout from a file
  update      Replace a fleet rollout from a file
  delete      Delete a fleet rollout
  status      Show each ring's gate and each device's evidence
  drift       Group unverified rollout targets by their next safe action
  promote     Move the rollout to the next ring
  pause       Pause an active rollout
  resume      Resume a paused rollout
  rollback    Roll back to the previous bundle
  complete    Complete the rollout, or finish its rollback

Flags:
  -h, --help[=true|false]   help for rollouts

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex fleet rollouts [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rollouts list`

```text
List fleet rollouts

Usage:
  aiplex fleet rollouts list [flags]

Aliases:
  list, ls

Examples:
  aiplex fleet rollouts list
  aiplex fleet rollouts list -o json

Flags:
  -h, --help[=true|false]   help for list

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rollouts get`

```text
Show one fleet rollout and its decisions

Usage:
  aiplex fleet rollouts get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex fleet rollouts get q1-policy
  aiplex fleet rollouts get q1-policy -o yaml > rollout.yaml

Flags:
  -h, --help[=true|false]   help for get

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rollouts create`

```text
Creates the rollout from a specification file. The create records the rollout as
preparing, takes one claim per ring and operating system, verifies them and then
activates the rollout in one revision-checked write. If it is interrupted, run
the same create again: it finishes the same rollout. A different specification
for the same ID is refused (FLEET_ROLLOUT_EXISTS).

The specification may name the rule a content-policy rehearsal must show:

  content_policy: {hook: policy/hook, policy_revision: 3, phase: request, rule: sdp_match}

hook is the usage-ledger hook ID, policy_revision the hook policy's current
revision, phase request or response. AIPlex checks them against the tenant's hook
policies (FLEET_CONTENT_POLICY_UNKNOWN). For Model Armor sensitive-data
protection the positive rule is sdp_match. Without content_policy the rehearsal is
generic and shows only that a managed hook denied the exchange. content_policy
cannot change after create.

Usage:
  aiplex fleet rollouts create <id> [flags]

Examples:
  aiplex fleet rollouts create q1-policy -f rollout.yaml

Flags:
  -f, --file string         JSON or YAML specification, or - for stdin
  -h, --help[=true|false]   help for create

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rollouts update`

```text
Changes a rollout's name, required evidence or freshness. A file that carries status is sent as it is and the server refuses it; a record printed by get has its status removed.

The file replaces the whole specification. It may be a bare specification or the
record printed by 'aiplex fleet rollouts get -o yaml'. A record's revision is pinned: the
write is refused (exit 5) if the rollout has changed since the record was read.
--expected-revision pins a revision explicitly. A bare specification is written
at the revision read just before the write.

Usage:
  aiplex fleet rollouts update <id> [flags]

Examples:
  aiplex fleet rollouts update q1-policy -f rollout.yaml
  aiplex fleet rollouts get q1-policy -o yaml > rollout.yaml   # edit, then:
  aiplex fleet rollouts update q1-policy -f rollout.yaml

Flags:
      --expected-revision uint   Revision the rollout must be at (pinned, not read for you). Default: the revision of a record file, else the current one
  -f, --file string              JSON or YAML specification or record, or - for stdin
  -h, --help[=true|false]        help for update

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rollouts delete`

```text
Deletes a rollout that is preparing, completed or rolled back. An active, paused or rolling-back rollout cannot be deleted. Deleting a preparing rollout releases the ring claims it took.

Usage:
  aiplex fleet rollouts delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex fleet rollouts delete q1-policy --yes

Flags:
  -h, --help[=true|false]   help for delete
  -y, --yes[=true|false]    Do not ask for confirmation (required when there is no terminal)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rollouts status`

```text
Shows, for one fleet rollout, each ring's counts and whether its gate is met, and
each device's state and the state of each kind of evidence. Offline, stale and
unknown devices are counted separately and never as verified. Add -o wide for
the content-policy and network columns.

Usage:
  aiplex fleet rollouts status <id> [flags]

Examples:
  aiplex fleet rollouts status q1-policy
  aiplex fleet rollouts status q1-policy -o wide

Flags:
  -h, --help[=true|false]   help for status

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rollouts drift`

```text
Read one rollout snapshot. List one next step per unverified target, including
offline devices and missing evidence. Filter by ring or OS to scope the check.
--action filters only the displayed devices. Counts cover the entire scope.
Use -o wide or -o json for the approved bundle digests.

No device or rollout is changed. With --check, exit 5 unless the report
is complete and the scope contains at least one target, all verified.

Usage:
  aiplex fleet rollouts drift <id> [flags]

Examples:
  aiplex fleet rollouts drift q1-policy --ring canary --check
  aiplex fleet rollouts drift q1-policy --os linux --action deploy_bundle -o json

Flags:
      --action string        Show only this action without narrowing the check
      --check[=true|false]   Exit 5 for incomplete reports, empty scope or any unverified target
  -h, --help[=true|false]    help for drift
      --os string            Limit the scope to macos, linux or windows
      --ring string          Limit the scope to this rollout ring

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rollouts promote`

```text
Promotes the rollout so the next ring receives the desired bundle. Every ring that already receives it must meet its gate, or the decision is refused (exit 5) unless you add --override-gate with a reason that explains the override.

The decision is made against the rollout's revision: the current one, read just
before the decision, or the one you give with --expected-revision. A rollout that
has changed since is refused (exit 5). The reason is recorded with the decision.

Usage:
  aiplex fleet rollouts promote <id> [flags]

Examples:
  aiplex fleet rollouts promote q1-policy --reason "canary met its gate"
  aiplex fleet rollouts promote q1-policy --reason "canary met its gate" --expected-revision 4 --yes

Flags:
      --expected-revision uint       Revision the rollout must be at (pinned, not read for you). Default: the current revision, read just before the decision
  -h, --help[=true|false]            help for promote
      --override-gate[=true|false]   Proceed although a ring's gate is not met; the override is recorded with the decision
      --reason string                Why you are making this decision (recorded with it)
  -y, --yes[=true|false]             Do not ask for confirmation (required when there is no terminal)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rollouts pause`

```text
Pauses the rollout. Rings that already received the bundle keep their expected bundle.

The decision is made against the rollout's revision: the current one, read just
before the decision, or the one you give with --expected-revision. A rollout that
has changed since is refused (exit 5). The reason is recorded with the decision.

Usage:
  aiplex fleet rollouts pause <id> [flags]

Examples:
  aiplex fleet rollouts pause q1-policy --reason "canary met its gate"
  aiplex fleet rollouts pause q1-policy --reason "canary met its gate" --expected-revision 4 --yes

Flags:
      --expected-revision uint       Revision the rollout must be at (pinned, not read for you). Default: the current revision, read just before the decision
  -h, --help[=true|false]            help for pause
      --override-gate[=true|false]   Proceed although a ring's gate is not met; the override is recorded with the decision
      --reason string                Why you are making this decision (recorded with it)
  -y, --yes[=true|false]             Do not ask for confirmation (required when there is no terminal)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rollouts resume`

```text
Resumes a paused rollout at the stage it stopped at.

The decision is made against the rollout's revision: the current one, read just
before the decision, or the one you give with --expected-revision. A rollout that
has changed since is refused (exit 5). The reason is recorded with the decision.

Usage:
  aiplex fleet rollouts resume <id> [flags]

Examples:
  aiplex fleet rollouts resume q1-policy --reason "canary met its gate"
  aiplex fleet rollouts resume q1-policy --reason "canary met its gate" --expected-revision 4 --yes

Flags:
      --expected-revision uint       Revision the rollout must be at (pinned, not read for you). Default: the current revision, read just before the decision
  -h, --help[=true|false]            help for resume
      --override-gate[=true|false]   Proceed although a ring's gate is not met; the override is recorded with the decision
      --reason string                Why you are making this decision (recorded with it)
  -y, --yes[=true|false]             Do not ask for confirmation (required when there is no terminal)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rollouts rollback`

```text
Moves every promoted ring's expected bundle back to its previous_digest. Deliver the rollback through your MDM with the bundles reversed; devices then report the previous bundle. Rollback restores the previous approved endpoint policy files on devices that apply the previous bundle. Network policies administered independently, such as mandatory egress routing or provider allowlists, are not changed by this rollback and may still be active.

The decision is made against the rollout's revision: the current one, read just
before the decision, or the one you give with --expected-revision. A rollout that
has changed since is refused (exit 5). The reason is recorded with the decision.

Usage:
  aiplex fleet rollouts rollback <id> [flags]

Examples:
  aiplex fleet rollouts rollback q1-policy --reason "canary met its gate"
  aiplex fleet rollouts rollback q1-policy --reason "canary met its gate" --expected-revision 4 --yes

Flags:
      --expected-revision uint       Revision the rollout must be at (pinned, not read for you). Default: the current revision, read just before the decision
  -h, --help[=true|false]            help for rollback
      --override-gate[=true|false]   Proceed although a ring's gate is not met; the override is recorded with the decision
      --reason string                Why you are making this decision (recorded with it)
  -y, --yes[=true|false]             Do not ask for confirmation (required when there is no terminal)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet rollouts complete`

```text
Completes an active rollout on its last ring when every ring meets its gate, or marks a rolling-back rollout as rolled back when every promoted ring's devices report the previous bundle.

The decision is made against the rollout's revision: the current one, read just
before the decision, or the one you give with --expected-revision. A rollout that
has changed since is refused (exit 5). The reason is recorded with the decision.

Usage:
  aiplex fleet rollouts complete <id> [flags]

Examples:
  aiplex fleet rollouts complete q1-policy --reason "canary met its gate"
  aiplex fleet rollouts complete q1-policy --reason "canary met its gate" --expected-revision 4 --yes

Flags:
      --expected-revision uint       Revision the rollout must be at (pinned, not read for you). Default: the current revision, read just before the decision
  -h, --help[=true|false]            help for complete
      --override-gate[=true|false]   Proceed although a ring's gate is not met; the override is recorded with the decision
      --reason string                Why you are making this decision (recorded with it)
  -y, --yes[=true|false]             Do not ask for confirmation (required when there is no terminal)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex fleet devices`

```text
An enrolled device pins one agent identity binding (an agent and a binding ID)
to a pseudonymous device ID, a ring and an operating system. The device's
principal is derived from the binding. It holds no hostname, serial number or
user name. Devices are enrolled one binding at a time, and each enrollment has
its own ID that its evidence is kept under, so enrolling a device again starts
with no evidence.

  aiplex fleet devices enroll --agent fleet-devices --binding laptop-17 --ring canary --os macos

The device reports with that binding's credential. A device that reports before
it is enrolled is refused (FLEET_DEVICE_NOT_ENROLLED). A shared service credential
is one identity: any number of machines using it report as one device.

Usage:
  aiplex fleet devices [flags]
  aiplex fleet devices [command]

Examples:
  aiplex fleet devices list
  aiplex fleet devices get dev-0123456789abcdef01234567

Available Commands:
  list        List enrolled devices
  get         Show an enrolled device and the state of each kind of evidence
  enroll      Enroll a device's agent identity binding in a ring
  update      Change an enrolled device's ring or operating system
  delete      Remove an enrolled device

Flags:
  -h, --help[=true|false]   help for devices

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex fleet devices [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet devices list`

```text
List enrolled devices

Usage:
  aiplex fleet devices list [flags]

Aliases:
  list, ls

Examples:
  aiplex fleet devices list
  aiplex fleet devices list -o json

Flags:
  -h, --help[=true|false]   help for list

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet devices get`

```text
Show an enrolled device and the state of each kind of evidence

Usage:
  aiplex fleet devices get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex fleet devices get dev-0123456789abcdef01234567
  aiplex fleet devices get dev-0123456789abcdef01234567 -o json

Flags:
  -h, --help[=true|false]   help for get

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet devices enroll`

```text
Pins one agent identity binding (an agent and a binding ID, see 'aiplex agents
identity') to a ring and an operating system (macos, linux or windows). The
device's principal is derived from the binding, never supplied, and the device ID
from the tenant and that principal, so enrolling the same binding twice is
refused (FLEET_DEVICE_ALREADY_ENROLLED). The device reports with the binding's
own credential, and a device receipt is refused unless it carries that
binding's verified evidence. An unknown (FLEET_BINDING_NOT_FOUND), disabled
(FLEET_BINDING_DISABLED) or unsuitable (FLEET_BINDING_UNSUITABLE) binding is
refused, and so is a retired ring (FLEET_RING_RETIRED). Each enrollment gets its
own enrollment ID; deleting and enrolling the device again starts with no
evidence and a new presence code.

Usage:
  aiplex fleet devices enroll --agent <agent> --binding <binding> --ring <ring> --os <os> [flags]

Examples:
  aiplex fleet devices enroll --agent fleet-devices --binding laptop-17 --ring canary --os macos

Flags:
      --agent string        Agent registration (client ID) the binding belongs to
      --binding string      Agent identity binding ID
  -h, --help[=true|false]   help for enroll
      --os string           Operating system: macos, linux or windows
      --ring string         Ring ID

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet devices update`

```text
Changes the ring or operating system of an enrolled device. The principal cannot
change: enroll the new credential as another device. The change is made at the
current revision, read just before the write, or at --expected-revision.

Usage:
  aiplex fleet devices update <id> [flags]

Examples:
  aiplex fleet devices update dev-0123456789abcdef01234567 --ring broad

Flags:
      --expected-revision uint   Revision the device must be at (pinned, not read for you). Default: the current revision, read for you
  -h, --help[=true|false]        help for update
      --os string                Operating system: macos, linux or windows
      --ring string              Move the device to this ring

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet devices delete`

```text
Removes the enrollment. The device credential keeps working for everything else; its device receipts are refused until it is enrolled again.

Usage:
  aiplex fleet devices delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex fleet devices delete dev-0123456789abcdef01234567 --yes

Flags:
  -h, --help[=true|false]   help for delete
  -y, --yes[=true|false]    Do not ask for confirmation (required when there is no terminal)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex fleet report`

```text
A device receipt is one observation sent to AIPlex. The device sends two kinds,
with the device credential, in the system management context:

  aiplex fleet report files --bundle enrollment.json --presence-user alice --token-file /path/to/device-token
  aiplex fleet report network --provider openai --presence-user alice --token-file /path/to/device-token

The first writes fleet-device.json, next to the system CLI configuration, with the
device ID and a presence code, readable only by the device's assigned OS user
(--presence-user) or by one configured group (--presence-group). The developer sends the other kinds from that
device, as themselves, after aiplex login:

  aiplex fleet report sign-in --bundle enrollment.json
  aiplex fleet report inference --request-id <X-Aiplex-Request-Id> --harness claude-code
  aiplex fleet report content-policy --request-id <X-Aiplex-Request-Id>

AIPlex checks sign-in against the developer's verified credential, and inference
and content-policy against its own usage ledger. File and network results are
what the device says about itself.

The presence code in that file shows that the authenticated developer presented
the code the device's last report wrote. It is a bearer code, so a copy can be
presented elsewhere. It does not show physical presence, device ownership or
where a model call came from.

Usage:
  aiplex fleet report [flags]
  aiplex fleet report [command]

Examples:
  aiplex fleet report files --bundle enrollment.json --presence-user alice --token-file /path/to/device-token
  aiplex fleet report sign-in --bundle enrollment.json

Available Commands:
  files          Report whether this device's system files match the approved bundle
  network        Report whether this device can reach a model provider directly
  sign-in        Report this developer's sign-in on this device
  inference      Report a managed model turn for this device
  content-policy Report a content-policy rehearsal for this device

Flags:
  -h, --help[=true|false]   help for report

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex fleet report [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet report files`

```text
Runs the check 'aiplex mdm verify' runs, without changing any managed file, and
sends the digest and the per-path actions to AIPlex as a device receipt. If the
check itself fails, the receipt carries a bounded reason code (OS_MISMATCH,
UNTRUSTED_PATH, BUNDLE_INVALID or CHECK_FAILED), never the error text.

Run it in the device's system management context with the device credential.
It then writes fleet-device.json next to the system CLI configuration with the
device ID and a presence code; the code is not printed. The file is owned by the
account that runs the command and readable only by the device's assigned OS user
(--presence-user) or, on a shared workstation, by one configured group
(--presence-group). One of the two is required, and a reader that does not exist
is refused before anything is sent. Every device report replaces the file, so a
re-enrolled device's new code overwrites the old one.

The presence code in that file shows that the authenticated developer presented
the code the device's last report wrote. It is a bearer code, so a copy can be
presented elsewhere. It does not show physical presence, device ownership or
where a model call came from.

The token comes from --token-file (or - for stdin); it is never a flag value.

Usage:
  aiplex fleet report files --bundle FILE|- [flags]

Examples:
  aiplex fleet report files --bundle enrollment.json --presence-user alice --token-file /path/to/device-token
  aiplex fleet report files --bundle enrollment.json --previous previous.json --presence-group dev-workstation --token-file /path/to/device-token

Flags:
      --bundle string           Enrollment JSON from mdm export, or - for stdin
  -h, --help[=true|false]       help for files
      --presence-group string   OS group that may read fleet-device.json, for shared workstations: a group of exactly the users to allow
      --presence-user string    OS user who may read fleet-device.json: the device's assigned user (one of --presence-user and --presence-group is required)
      --previous string         Previously approved enrollment JSON, when the bundle is not a transition
      --token-file string       File containing the device token, or - for stdin (default: the normal credentials)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet report network`

```text
Tries a direct TLS connection to the provider's public API host
(api.openai.com, api.anthropic.com or generativelanguage.googleapis.com on port
443), without the HTTP proxy settings, and reports one of:

  blocked    the connection did not complete
  reachable  the connection completed
  failed     the probe could not run (reason PROBE_FAILED)

A completed connection through a TLS-inspecting proxy that the device trusts is
reported as reachable: the probe cannot see where the proxy sends the traffic.
Run it in the device's system management context with the device credential.
Like the files report it rewrites fleet-device.json, so it takes the same
--presence-user or --presence-group, and one of them is required.

The presence code in that file shows that the authenticated developer presented
the code the device's last report wrote. It is a bearer code, so a copy can be
presented elsewhere. It does not show physical presence, device ownership or
where a model call came from.

Usage:
  aiplex fleet report network --provider openai|anthropic|google [flags]

Examples:
  aiplex fleet report network --provider openai --presence-user alice --token-file /path/to/device-token

Flags:
  -h, --help[=true|false]       help for network
      --presence-group string   OS group that may read fleet-device.json, for shared workstations: a group of exactly the users to allow
      --presence-user string    OS user who may read fleet-device.json: the device's assigned user (one of --presence-user and --presence-group is required)
      --provider string         Provider to probe: openai, anthropic or google
      --token-file string       File containing the device token, or - for stdin (default: the normal credentials)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet report sign-in`

```text
Runs the check 'aiplex mdm verify-user' runs and reports its results: whether the
device's named enterprise context and the developer's active context match the
bundle, and where the effective URL came from (context, --url, AIPLEX_URL or
default), without the context's name. AIPlex checks the report against your
verified credential. Run it as yourself after aiplex login, on a device whose
device receipt has been sent.

Usage:
  aiplex fleet report sign-in --bundle FILE|- [flags]

Examples:
  aiplex fleet report sign-in --bundle enrollment.json

Flags:
      --bundle string       Enrollment JSON from mdm export, or - for stdin
  -h, --help[=true|false]   help for sign-in

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet report inference`

```text
Reports the request ID of a managed model turn (the X-Aiplex-Request-Id the access point returned). AIPlex checks it against its usage ledger: it must be a completed managed model exchange at the rollout's access point, by you.

First waits up to ten seconds for the request to appear in 'aiplex requests explain'
for you, then sends the receipt either way: the server records a request it cannot
find yet as pending, and running the command again later is fine. --harness names
what sent the request (claude-code, codex, gemini-cli, antigravity, branchyard or
other); it is a label, and AIPlex verifies the exchange, not the program.

Usage:
  aiplex fleet report inference --request-id ID [flags]

Examples:
  aiplex fleet report inference --request-id req-0123456789abcdef --harness claude-code

Flags:
      --harness string      What sent the request: claude-code, codex, gemini-cli, antigravity, branchyard or other
  -h, --help[=true|false]   help for inference
      --request-id string   The X-Aiplex-Request-Id the access point returned

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex fleet report content-policy`

```text
Reports the request ID of a rehearsal turn that a request hook denied at the rollout's access point. AIPlex checks it against its usage ledger.

First waits up to ten seconds for the request to appear in 'aiplex requests explain'
for you, then sends the receipt either way: the server records a request it cannot
find yet as pending, and running the command again later is fine. --harness names
what sent the request (claude-code, codex, gemini-cli, antigravity, branchyard or
other); it is a label, and AIPlex verifies the exchange, not the program.

Usage:
  aiplex fleet report content-policy --request-id ID [flags]

Examples:
  aiplex fleet report content-policy --request-id req-0123456789abcdef --harness claude-code

Flags:
      --harness string      What sent the request: claude-code, codex, gemini-cli, antigravity, branchyard or other
  -h, --help[=true|false]   help for content-policy
      --request-id string   The X-Aiplex-Request-Id the access point returned

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

