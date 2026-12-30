---
title: aiplex connect
sidebar_label: connect
description: "Print an access point configuration for your coding harness or SDK"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Run without arguments to find clients on PATH and existing settings files.
With an API selected, discovery lists up to 20 visible access points.

Preview changes with --dry-run, apply with --write, then compare the files
with --check. Each action can infer a single detected client and a single
visible access point. Unattended writes (--yes) require both IDs.

Add --all to plan, write or check every client detected on this machine for
one access point. It is not atomic across clients; with --all, --yes requires
the access point ID.

Check exits 5 if the files differ or cannot prove the configuration. Add
--request-id to check that a specific managed model request succeeded for
your principal through that access point. This reads the ledger and never
sends a model request. JSON and YAML previews and checks omit file contents.

AIPlex merges settings after confirmation and backs up the originals under
~/.aiplex/connect-backups. It refuses invalid JSON or TOML files. Use --undo
to restore the most recent backup. Files reference $AIPLEX_TOKEN or a stored
context via --token-helper. Complete any printed shell steps before use.

Claude Code, Codex and Gemini CLI support user settings. Branchyard uses
./branchyard.toml by default, or --scope user or --file PATH. Antigravity
support covers the MCP server list only. Model settings stay print-only.

For snippets, give an access point without an action. The default profile is
generic. Operators can use --group to preview a verified group's models.

Usage:
  aiplex connect [access-point] [flags]

Examples:
  aiplex connect
  aiplex connect --dry-run
  aiplex connect local --client codex --write
  aiplex connect local --all --dry-run
  aiplex connect local --all --check
  aiplex connect local --client codex --check -o json
  aiplex connect local --client codex --check --request-id req-0123456789abcdef
  aiplex connect --undo --client codex
  aiplex connect ide --client claude-code --group interns
  aiplex connect local --client gemini-cli --dry-run --with-telemetry aiplex
  aiplex connect ide --client branchyard --dry-run --scope user
  aiplex connect ide -o json

Flags:
      --all[=true|false]            Every supported client detected on this machine; use with --dry-run, --write or --check
      --audience string             With --client branchyard --auth turn-token: expected JWT audience bound in AIPlex agent federation
      --auth string                 With --client branchyard: backend auth mode ('key', 'token-proxy', or 'turn-token')
      --check[=true|false]          Compare the planned client files with disk and exit 5 on drift
      --client string               Client profile ID, gemini-cli, branchyard, or generic (default "generic")
      --dry-run[=true|false]        Preview the changes from --write or --undo without editing any files
      --file string                 With --write and --client branchyard: the branchyard.toml to edit, created when missing (default: ./branchyard.toml, which must exist)
      --group string                Preview effective models and snippets for one verified group (operator preview; cannot combine with --write)
      --group-provider string       User identity provider ID the group and user members belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help[=true|false]           help for connect
      --model string                With --write: model to select, instead of the first one the access point offers on the client's API
      --request-id string           With --check, verify the model request identified by X-Aiplex-Request-Id in the usage ledger
      --scope string                Inspect or edit user or project files (default project for Branchyard, user otherwise) (default "user")
      --telemetry-protocol string   With --write and --with-telemetry: override OTLP protocol inference ('http' or 'grpc')
      --token-helper[=true|false]   With --write: let the client fetch its token dynamically via credential helper / token-proxy (claude-code, codex, branchyard)
      --undo[=true|false]           Restore the most recent backup made by --write (for --client, or the latest of any)
      --with-skills[=true|false]    With --client branchyard: also configure [skills] backend pointing at the AIPlex access point
      --with-telemetry string       With --write: also point the client's own OpenTelemetry export at this OTLP endpoint, or 'aiplex' for this deployment's own receiver, which records the client's usage events as reported records (prompts stay redacted; the token is never written)
      --write[=true|false]          Merge the configuration into the client's own config file (shows a diff, backs up first)
  -y, --yes[=true|false]            Do not ask for confirmation (required without a terminal)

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

