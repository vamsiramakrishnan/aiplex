---
title: aiplex skills
sidebar_label: skills
description: "Inspect skill servers and skill invocations"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Inspect skill servers and skill invocations

Usage:
  aiplex skills [flags]
  aiplex skills [command]

Examples:
  aiplex skills servers
  aiplex skills invocations --agent tutor-agent

Available Commands:
  servers           List running SkillsPlex servers
  record-invocation Record a reported skill invocation; does not run the skill
  invocations       List recent skill invocations
  create            Create a shared skill and publish its initial bundle version
  list              List shared skills visible to you and their earned trust tiers
  get               Show metadata, versions, sharing grants and trust for one shared skill
  pull              Fetch a skill bundle, verify its canonical SHA-256 digest and write it to a directory
  publish           Publish a new immutable version of an existing shared skill
  share             Update visibility, grants or ownership on a shared skill
  fork              Fork an authorized skill version into your ownership with lineage provenance
  trust             Show the earned trust tier, Wilson lower bound and telemetry breakdown for a skill
  attest            Attest a skill version to the verified trust tier or revoke an attestation (admins)
  quarantine        Quarantine a skill digest or clear an active quarantine (operators)

Flags:
  -h, --help[=true|false]   help for skills

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex skills [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex skills servers`

```text
List running SkillsPlex servers

Usage:
  aiplex skills servers [flags]

Examples:
  aiplex skills servers

Flags:
  -h, --help[=true|false]   help for servers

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

### `aiplex skills record-invocation`

```text
Records one reported skill invocation in SkillsPlex history. Recording does
not run the skill, and a record does not prove that the skill ran, succeeded or
was authorized: it holds what the reporter said.

--status is the reported outcome, success or failed. Without it no status is
sent, and the API records the invocation as unknown; the command notes this on
stderr. For a failed record whose --error contains "missing scope:", the API
also records, best effort, a policy denial with reason reported_scope_missing.

Usage:
  aiplex skills record-invocation [flags]

Examples:
  aiplex skills record-invocation --agent tutor-agent --instance skills-abc --skill summarize --status success
  aiplex skills record-invocation --agent tutor-agent --instance skills-abc --skill summarize --status failed --error 'upstream timeout'

Flags:
      --agent string        Agent ID (required)
      --error string        Reported error text, for --status failed
  -h, --help[=true|false]   help for record-invocation
      --instance string     Skill server instance ID (required)
  -s, --skill string        Skill name (required)
      --status string       Reported outcome: success or failed (without it the API records unknown)
      --trace string        W3C trace id (optional)
  -u, --user string         User ID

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

### `aiplex skills invocations`

```text
List recent skill invocations. --limit caps how many are returned (1 to 1000, default 100).

Usage:
  aiplex skills invocations [flags]

Examples:
  aiplex skills invocations
  aiplex skills invocations --agent tutor-agent --limit 20
  aiplex skills invocations -o json

Flags:
      --agent string        Filter by agent ID
  -h, --help[=true|false]   help for invocations
      --limit int           Most invocations to return (1 to 1000) (default 100)
  -s, --skill string        Filter by skill name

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

### `aiplex skills create`

```text
Create a shared skill and publish its initial bundle version

Usage:
  aiplex skills create [<id>] (--dir <bundle-dir> | -f <manifest>) [flags]

Examples:
  aiplex skills create go-review --dir ./skills/go-review --visibility shared --grant group:eng:read,use
  aiplex skills create -f skill.yaml

Flags:
      --access-point string   Publish through an access point (/ap/<id>/skills)
      --description string    Short description of the skill
      --dir string            Directory containing SKILL.md and bundle files
  -f, --file string           Skill manifest file (JSON or YAML)
      --grant stringArray     Share grant as <kind>:<subject>:<verbs> (repeatable)
  -h, --help[=true|false]     help for create
      --name string           Display or frontmatter name (defaults to <id>)
      --notes string          Release notes for the initial version
      --owner-group string    Owning workforce group
      --tag stringArray       Metadata tag key=value (repeatable)
      --trigger stringArray   Trigger phrase or pattern (repeatable)
      --version string        Initial semantic/immutable version label (default 1.0.0)
      --visibility string     Visibility: private, shared or tenant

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

### `aiplex skills list`

```text
List shared skills visible to you and their earned trust tiers

Usage:
  aiplex skills list [flags]

Aliases:
  list, ls

Examples:
  aiplex skills list
  aiplex skills list --access-point local --min-trust-tier emerging -o wide
  aiplex skills list --visibility tenant -o json

Flags:
      --access-point string      Discover skills through an access point (/ap/<id>/skills)
      --created-by-kind string   Filter by creator kind: user, agent or client
  -h, --help[=true|false]        help for list
      --min-trust-tier string    Minimum trust tier: unverified, emerging, trusted or verified
      --owner string             Filter by owner principal ID
      --owner-group string       Filter by owner group
      --query string             Substring match on ID, name or description
      --tag stringArray          Match metadata tag key=value (repeatable)
      --visibility string        Filter by visibility: private, shared or tenant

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

### `aiplex skills get`

```text
Show metadata, versions, sharing grants and trust for one shared skill

Usage:
  aiplex skills get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex skills get go-review
  aiplex skills get go-review --access-point local -o json

Flags:
      --access-point string   Inspect through an access point
  -h, --help[=true|false]     help for get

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

### `aiplex skills pull`

```text
Fetch a skill bundle, verify its canonical SHA-256 digest and write it to a directory

Usage:
  aiplex skills pull <id> --out <dir> [--access-point <ap>] [--version <ver>] [--digest <sha256:...>] [--force] [flags]

Examples:
  aiplex skills pull go-review --access-point local --out ./skills/go-review
  aiplex skills pull go-review --version 1.0.0 --out ./skills/go-review -o json

Flags:
      --access-point string   Pull through an access point (enforces trust & CEL rules)
      --digest string         Expected canonical sha256:... digest to verify
      --force[=true|false]    Replace an existing non-empty directory not created by 'aiplex skills pull'
  -h, --help[=true|false]     help for pull
      --out string            Destination directory for verified bundle files (required)
      --version string        Immutable version to pull (default latest)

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

### `aiplex skills publish`

```text
Publish a new immutable version of an existing shared skill

Usage:
  aiplex skills publish <id> --dir <bundle-dir> --version <ver> [flags]

Examples:
  aiplex skills publish go-review --dir ./skills/go-review --version 1.1.0

Flags:
      --access-point string   Publish through an access point
      --description string    Updated skill description
      --dir string            Directory containing SKILL.md and bundle files (required)
  -h, --help[=true|false]     help for publish
      --notes string          Release notes for this version
      --revision uint         Expected current revision (If-Match)
      --version string        New immutable version label (required)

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

### `aiplex skills share`

```text
Update visibility, grants or ownership on a shared skill

Usage:
  aiplex skills share <id> [--visibility private|shared|tenant] [--grant <kind>:<subject>:<verbs> ...] [flags]

Examples:
  aiplex skills share go-review --visibility shared --grant group:eng-platform:read,use
  aiplex skills share go-review --visibility tenant --clear-grants

Flags:
      --access-point string         Update through an access point
      --clear-grants[=true|false]   Remove all explicit grants
      --grant stringArray           Replace grants with <kind>:<subject>:<verbs> (repeatable)
  -h, --help[=true|false]           help for share
      --owner-group string          Set owning workforce group
      --owner-principal string      Transfer owning principal ID (admins or current owner)
      --revision uint               Expected revision (defaults to current revision)
      --visibility string           Visibility: private, shared or tenant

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

### `aiplex skills fork`

```text
Fork an authorized skill version into your ownership with lineage provenance

Usage:
  aiplex skills fork <source-id> <new-id> [flags]

Examples:
  aiplex skills fork go-review my-go-review --visibility private

Flags:
      --access-point string     Fork through an access point
      --description string      Description override for the forked skill
  -h, --help[=true|false]       help for fork
      --name string             Name for the forked skill
      --owner-group string      Owning workforce group for the fork
      --source-version string   Source version to fork (default latest)
      --version string          Initial version on the fork (default 1.0.0)
      --visibility string       Visibility on the fork: private (default), shared or tenant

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

### `aiplex skills trust`

```text
Show the earned trust tier, Wilson lower bound and telemetry breakdown for a skill

Usage:
  aiplex skills trust <id> [flags]

Examples:
  aiplex skills trust go-review
  aiplex skills trust go-review --version 1.0.0 -o json

Flags:
      --access-point string   Inspect through an access point
      --digest string         Inspect trust for a specific sha256:... digest
  -h, --help[=true|false]     help for trust
      --version string        Inspect trust for a specific version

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

### `aiplex skills attest`

```text
Attest a skill version to the verified trust tier or revoke an attestation (admins)

Usage:
  aiplex skills attest <id> [--version <ver>] [--notes <text>] [--revoke] [flags]

Examples:
  aiplex skills attest go-review --version 1.0.0 --notes 'Reviewed by security'
  aiplex skills attest go-review --version 1.0.0 --revoke

Flags:
      --digest string         Exact sha256:... digest to attest or revoke
  -h, --help[=true|false]     help for attest
      --notes string          Audit notes for the attestation
      --revoke[=true|false]   Revoke an existing attestation
      --version string        Skill version to attest or revoke (default latest)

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

### `aiplex skills quarantine`

```text
Quarantine a skill digest or clear an active quarantine (operators)

Usage:
  aiplex skills quarantine <id> [--reason <text>] [--all-versions] [--clear] [flags]

Examples:
  aiplex skills quarantine go-review --reason 'Prompt injection regression'
  aiplex skills quarantine go-review --clear --reason 'Patched and verified'

Flags:
      --all-versions[=true|false]   Apply across all versions of the skill
      --clear[=true|false]          Clear manual or automatic quarantine
      --digest string               Exact sha256:... digest to quarantine or clear
  -h, --help[=true|false]           help for quarantine
      --reason string               Reason recorded on the quarantine entry
      --version string              Skill version to quarantine or clear (default latest)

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

