---
title: aiplex doctor
sidebar_label: doctor
description: "Diagnose your setup and say what to fix"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Runs a comprehensive diagnostic of your AIPlex setup:
  - CLI configuration and credentials
  - GCP project access, and the deployer permissions, APIs and billing
    the Terraform needs (same check as aiplex platform preflight)
  - Kubernetes cluster connectivity
  - API server health
  - Auth services (Hydra/Kratos)
  - Certificate and DNS status
  - Common permission and networking issues

Use --client on a workstation to check the CLI, API health and identity
without cloud tooling or operator access. Use config check to work offline.

Use --voice to inspect Antigravity Hub gateway settings offline. This checks
the administrator file, this process's environment and the user file. No
microphone, sign-in or network access is needed. A successful command means
the report was produced. Only a native pilot can verify voice access.

Use --setup (admin role) to ask the API for setup mistakes that otherwise
fail silently: role bindings that match nobody, operations without a quota
binding, budgets QuotaPlex cannot enforce or that match no call, models
without a price, and missing identity sources. Each finding names the command
that fixes it. The command exits non-zero when any finding is an error.

Usage:
  aiplex doctor [flags]

Examples:
  aiplex doctor
  aiplex --context prod doctor --client
  aiplex doctor --setup
  aiplex doctor --setup -o json

Flags:
      --client[=true|false]   Check only CLI settings, API health and identity
  -h, --help[=true|false]     help for doctor
      --setup[=true|false]    Ask the API for setup mistakes and the commands that fix them (admin role)
      --voice[=true|false]    Inspect Antigravity Hub settings for native voice conflicts offline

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

