---
title: aiplex auth
sidebar_label: auth
description: "Credential helpers for tools that fetch a token by running a command"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Credential helpers for tools that fetch a token by running a command

Usage:
  aiplex auth [flags]
  aiplex auth [command]

Examples:
  aiplex auth print-token

Available Commands:
  print-token   Print the access token this CLI would use, for a client's credential helper
  print-headers Print the Authorization header as JSON, for a client's MCP headers helper
  token-proxy   Run a zero-MITM loopback-only WIF token-refresh reverse proxy

Flags:
  -h, --help[=true|false]   help for auth

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex auth [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex auth print-token`

```text
Prints the current access token on stdout and nothing else, so a client can run
it as a credential helper: Claude Code's apiKeyHelper and Codex's
model_providers.<id>.auth.command do. "aiplex connect --write --token-helper"
configures exactly that, so the token never has to be written into a file.

The token comes from --token, AIPLEX_TOKEN or the current context, refreshed
when it is about to expire. Exits 3 when there is none or it has expired.
Treat the output as a secret.

Usage:
  aiplex auth print-token [flags]

Examples:
  aiplex auth print-token
  aiplex --context prod auth print-token

Flags:
  -h, --help[=true|false]   help for print-token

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

### `aiplex auth print-headers`

```text
Prints {"Authorization": "Bearer <token>"} with the token of "aiplex auth
print-token" and nothing else. Claude Code runs it as the headersHelper of an
MCP server, and Codex as its http_headers_helper. "aiplex join" and
"aiplex connect --write --token-helper" configure exactly that.

Exits 3 when there is no token or it has expired. Treat the output as a secret.

Usage:
  aiplex auth print-headers [flags]

Examples:
  aiplex auth print-headers
  aiplex --context prod auth print-headers

Flags:
  -h, --help[=true|false]   help for print-headers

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

### `aiplex auth token-proxy`

```text
Runs a local loopback-only reverse proxy that injects a fresh AIPlex access token
into requests forwarded to an access point, refreshing stored OAuth/OIDC tokens
automatically on demand and in the background.
Designed for harnesses (like Antigravity and Gemini CLI) that lack native credential-helper commands.

Usage:
  aiplex auth token-proxy <access-point> [flags]

Examples:
  aiplex auth token-proxy local --listen 127.0.0.1:8787

Flags:
      --ca-file string                 Custom PEM root CA bundle for TLS connections to the target AIPlex URL
      --cors-origin stringArray        Allowed exact browser Origin (repeatable, https or literal loopback http)
      --default-tag stringArray        Correlation key=value for access-point requests without X-AIPlex-Tags (repeatable)
  -h, --help[=true|false]              help for token-proxy
      --listen string                  Loopback listen address (host:port) (default "127.0.0.1:8787")
      --read-header-timeout duration   ReadHeaderTimeout on the loopback HTTP listener (default 10s)
      --refresh-interval duration      Token refresh interval (default 4m0s)
      --token-command string           Command to fetch token
      --token-timeout duration         Timeout for each token fetch (default 10s)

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

