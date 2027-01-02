---
title: aiplex join
sidebar_label: join
description: "Connect Claude Code and Codex on this machine with the link you were sent"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Sets this machine up with the link an administrator sent you:

  1. signs you in with your company account, in the browser
  2. checks that the access point in the link admits you
  3. sets up Claude Code and Codex, whichever are installed

Nothing is left to do by hand. The clients ask aiplex for a token when they
need one, and aiplex renews your sign-in. No token is written to their files.

The link holds no secret: what you may use depends on who you are. It is the
address of the deployment followed by /join, and the access point if there is
one, for example https://aiplex.example.com/join/engineering.

It is safe to run again, for example after installing another client. The
originals of changed files are backed up under ~/.aiplex/connect-backups.

Usage:
  aiplex join <link> [flags]

Examples:
  aiplex join https://aiplex.example.com/join/engineering
  aiplex join https://aiplex.example.com/join/engineering --client codex
  aiplex join https://aiplex.example.com/join/engineering --yes

Flags:
      --client strings        Set up this client even if it is not detected: claude-code or codex (repeat for both)
      --device[=true|false]   Sign in with a code, on a machine without a browser
  -h, --help[=true|false]     help for join
  -y, --yes[=true|false]      Do not ask before changing the clients' files (required without a terminal)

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

