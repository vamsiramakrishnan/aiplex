---
title: aiplex mdm
sidebar_label: mdm
description: "Render zero-secret enterprise MDM bundles for developer fleets"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Render deterministic, zero-secret enterprise MDM packages (Jamf Pro,
Kandji, Microsoft Intune, FleetDM/osquery, or raw OS system policy files)
for coding harnesses and the loopback aiplex auth token-proxy daemon.

Usage:
  aiplex mdm [flags]
  aiplex mdm [command]

Examples:
  aiplex mdm bundle --access-point eng --out ./mdm-eng
  aiplex mdm export --target jamf --os macos --access-point eng --base-url https://ai.example.com

Available Commands:
  bundle         Write every file an MDM administrator uploads, checked against the access point
  verify-user    Check this developer's effective CLI endpoint against enrollment
  export         Export a zero-secret MDM fleet bundle
  hub-enterprise Render business sign-in policy for an approved Antigravity Hub cohort
  plan           Preview system file changes and conflicting existing policy
  apply          Apply an approved system-file enrollment
  verify         Verify system files against an approved enrollment

Flags:
  -h, --help[=true|false]   help for mdm

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex mdm [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex mdm bundle`

```text
Writes one directory with the payloads for macOS (.mobileconfig and install
script), Windows (Intune OMA-URI JSON and PowerShell remediation and detection)
and Linux (managed files and install script), plus README.txt with the upload
steps, the line that installs the AIPlex CLI (the token helper the harnesses
call) and the command to verify one laptop.

The access point comes from --access-point, or is the only access point the
current context can see. With neither, the command fails and lists the access
points you can see. It never assumes an access point. The access point must
exist and admit you; each harness is checked against it, and one it cannot
serve is left out (or, when named in --clients, fails the command).

No token, API key or client secret is written. Harnesses get their credential
on the laptop from 'aiplex auth print-token' after the developer signs in.

Usage:
  aiplex mdm bundle [flags]

Examples:
  aiplex mdm bundle --access-point eng --out ./mdm-eng
  aiplex mdm bundle --access-point eng --os macos,windows --clients claude-code,antigravity
  aiplex mdm bundle --access-point eng --base-url https://ai.example.com -o json

Flags:
      --access-point string        Access point ID (default: the only access point the current context can see)
      --base-url string            Public HTTPS URL laptops use (default: the current context's API URL)
      --clients strings            Harnesses to include (default: claude-code,codex,gemini-cli,antigravity, keeping those the access point serves)
      --context-name string        CLI context name written to laptops (default "enterprise")
  -h, --help[=true|false]          help for bundle
      --linux-target string        Linux MDM: files, fleet or intune (default "files")
      --macos-target string        macOS MDM: jamf, kandji, intune, fleet or files (default "jamf")
      --organization string        Organization name placed in MDM profiles (default "AIPlex Enterprise")
      --os strings                 Operating systems to render: macos, windows, linux (default [macos,windows,linux])
      --out string                 Directory to write (default ./aiplex-mdm-<access point>); must be empty or absent
      --token-proxy[=true|false]   Include the loopback token-proxy service for Gemini CLI and Antigravity (default true)
      --windows-target string      Windows MDM: intune, fleet or files (default "intune")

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

### `aiplex mdm verify-user`

```text
Check this developer's effective CLI endpoint against enrollment

Usage:
  aiplex mdm verify-user [flags]

Examples:
  aiplex mdm verify-user --bundle enrollment.json

Flags:
      --bundle string       Enrollment JSON from mdm export, or - for stdin
  -h, --help[=true|false]   help for verify-user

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

### `aiplex mdm export`

```text
Export a zero-secret MDM fleet bundle

Usage:
  aiplex mdm export [flags]

Examples:
  aiplex mdm export --target jamf --os macos --access-point eng --base-url https://ai.example.com --clients claude-code,codex
  aiplex mdm export --target intune --os windows --access-point eng --base-url https://ai.example.com --clients antigravity-web --allowed-workspace-domains corp.example.com --out-dir ./mdm-intune

Flags:
      --access-point string                            AIPlex access point ID (default: the only access point the current context can see; otherwise required)
      --allowed-workspace-domains strings              Workspace domains permitted for hosted browser sign-in (Chrome/Edge AllowedDomainsForApps)
      --base-url string                                AIPlex public HTTPS URL (defaults to current CLI context)
      --block-unmanaged-antigravity-web[=true|false]   Disable guest/incognito profiles and restrict unmanaged antigravity.google browser access
      --clients strings                                Clients to include (claude-code,codex,gemini-cli,antigravity,antigravity-acp,antigravity-web,chrome-enterprise,edge-enterprise,branchyard)
      --context-name string                            Managed CLI context name (default "enterprise")
      --default-model string                           Optional default model ID
      --disable-bypass-permissions[=true|false]        Lock out dangerous permission bypass modes (default true)
      --egress-callout-url string                      AIPlex egress callout base URL for companion extension managed storage
      --extension-id string                            32-character Chrome/Edge companion extension ID to force-install
      --extension-update-url string                    HTTPS update URL for force-installed companion extension (requires --extension-id)
      --flash-lite-model string                        Optional Flash Lite tier model ID
      --group string                                   Project policy-allowed models for a verified caller group
      --group-provider string                          User identity provider ID the group and user members belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help[=true|false]                              help for export
      --managed-only[=true|false]                      Enforce managed-only hooks, MCP servers, and permissions (default true)
      --managed-origins strings                        Exact canonical HTTPS/loopback origins allowed for browser companion extension runtime_allowed_hosts
      --model-discovery string                         Antigravity model discovery mode: static (emit models.list) or dynamic (omit models.list for /v1beta/models discovery)
      --organization string                            Organization name placed in MDM profiles (default "AIPlex Enterprise")
      --os string                                      Target OS: macos, windows, or linux (default "macos")
      --out-dir string                                 Write rendered artifacts under this directory
      --pinned-client-model strings                    Lightweight/fast-tier models pinned by the client that must remain permitted by access policy
      --previous string                                Previous enrollment.json to embed in installers and drift checks
      --proxy-pac-url string                           Corporate forward-proxy / SWP PAC URL for managed Chrome/Edge
      --target string                                  MDM platform: jamf, kandji, intune, fleet, or files (default "jamf")
      --telemetry[=true|false]                         Point client OTel export at AIPlex /otlp (default true)
      --token-proxy[=true|false]                       Include launchd/systemd/Task Scheduler token-proxy daemon (default true)
      --token-proxy-addr string                        Loopback listen address for aiplex auth token-proxy (default "127.0.0.1:8787")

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

### `aiplex mdm hub-enterprise`

```text
Pin Hub to a Gemini Enterprise project, location and licence. Writes no device settings. Existing gateway policies remain in effect. Direct sign-in alone provides no AIPlex quota enforcement. Confirm approved egress coverage and run aiplex doctor --voice on each pilot device.

Usage:
  aiplex mdm hub-enterprise [flags]

Examples:
  aiplex mdm hub-enterprise --os macos --project example-project --location global --out-dir pilot

Flags:
  -h, --help[=true|false]   help for hub-enterprise
      --location string     Enterprise licence location (global, us or eu)
      --os string           Target OS (macos, windows or linux)
      --out-dir string      New directory for administrator review of admin_settings.json and enrollment.json
      --project string      Google Cloud project ID for enterprise licence lookup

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

### `aiplex mdm plan`

```text
Preview system file changes and conflicting existing policy

Usage:
  aiplex mdm plan [flags]

Examples:
  aiplex mdm plan --bundle enrollment.json

Flags:
      --bundle string                   Enrollment JSON from mdm export, or - for stdin
      --expect-digest string            Require the approved SHA-256 of the desired enrollment before inspecting or changing files
      --expect-previous-digest string   Pin the previous SHA-256 as well when checking a transition
  -h, --help[=true|false]               help for plan
      --previous string                 Previously approved enrollment JSON for upgrades, removals or rollback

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

### `aiplex mdm apply`

```text
Apply an approved system-file enrollment

Usage:
  aiplex mdm apply [flags]

Examples:
  aiplex mdm apply --bundle enrollment.json

Flags:
      --bundle string                   Enrollment JSON from mdm export, or - for stdin
      --expect-digest string            Require the approved SHA-256 of the desired enrollment before inspecting or changing files
      --expect-previous-digest string   Pin the previous SHA-256 as well when checking a transition
  -h, --help[=true|false]               help for apply
      --previous string                 Previously approved enrollment JSON for upgrades, removals or rollback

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

### `aiplex mdm verify`

```text
Verify system files against an approved enrollment

Usage:
  aiplex mdm verify [flags]

Examples:
  aiplex mdm verify --bundle enrollment.json

Flags:
      --bundle string                   Enrollment JSON from mdm export, or - for stdin
      --expect-digest string            Require the approved SHA-256 of the desired enrollment before inspecting or changing files
      --expect-previous-digest string   Pin the previous SHA-256 as well when checking a transition
  -h, --help[=true|false]               help for verify
      --previous string                 Previously approved enrollment JSON for upgrades, removals or rollback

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

