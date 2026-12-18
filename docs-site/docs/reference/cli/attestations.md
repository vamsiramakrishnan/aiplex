---
title: aiplex attestations
sidebar_label: attestations
description: "Record, inspect and offline-verify workspace snapshot attestations"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Record, inspect, and offline-verify signed workspace snapshot and sandbox
posture attestations correlated to AIPlex runs and requests.

Omitted file counts and boolean sandbox posture flags stay unknown (null / "-")
and are never coerced to 0 or false.

Usage:
  aiplex attestations [flags]
  aiplex attestations [command]

Aliases:
  attestations, attestation

Examples:
  aiplex attestations list --run-id run-123
  aiplex attestations get att_0123456789abcdef01234567
  aiplex attestations create -f snapshot.json
  aiplex attestations verify snapshot.json --pubkey-pem runner.pub.pem

Available Commands:
  list        List workspace snapshot attestations
  get         Inspect one workspace snapshot attestation
  create      Submit a workspace snapshot and sandbox posture attestation
  verify      Offline-verify a workspace attestation Ed25519 runner signature

Flags:
  -h, --help[=true|false]   help for attestations

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex attestations [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex attestations list`

```text
List workspace snapshot attestations

Usage:
  aiplex attestations list [flags]

Aliases:
  list, ls

Examples:
  aiplex attestations list
  aiplex attestations list --request-id req-123 -o json

Flags:
      --actor-id string     Filter by actor ID
  -h, --help[=true|false]   help for list
      --limit int           Maximum attestations to return (1 to 1000)
      --principal string    Filter by principal ID
      --request-id string   Filter by request ID
      --run-id string       Filter by run ID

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

### `aiplex attestations get`

```text
Inspect one workspace snapshot attestation

Usage:
  aiplex attestations get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex attestations get att_0123456789abcdef01234567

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

### `aiplex attestations create`

```text
Submit a workspace snapshot and sandbox posture attestation

Usage:
  aiplex attestations create [flags]

Examples:
  aiplex attestations create -f snapshot.json
  aiplex attestations create --run-id run-1 --before-tree-hash sha256:... --runtime bwrap

Flags:
      --access-point string             Access point ID
      --added-files int                 Added file count
      --after-tree-hash string          Workspace tree digest after execution (sha256:...)
      --before-tree-hash string         Workspace tree digest before execution (sha256:...)
      --canonical-uri string            Canonical capability URI
      --changed-files int               Changed file count
      --deleted-files int               Deleted file count
      --diff-digest string              Patch/diff digest (sha256:...)
  -f, --file string                     Read attestation JSON or YAML from file (or - for stdin)
  -h, --help[=true|false]               help for create
      --id string                       Optional attestation ID (att_...)
      --isolation-level string          Isolation level: kernel, container, microvm, none, or unknown
      --modified-files int              Modified file count
      --network-policy string           Network policy: deny_all, allowlist, unrestricted, or unknown
      --parent-snapshot-id string       Parent workspace snapshot ID
      --read-only-base[=true|false]     Whether the rootfs/base tree is mounted read-only
      --request-id string               Request ID
      --run-id string                   Run ID
      --runner-key-id string            Runner Ed25519 signing key ID
      --runner-pubkey-pem string        Path to runner Ed25519 PKIX PEM public key
      --runner-signature string         Base64 Ed25519 runner signature
      --runtime string                  Sandbox runtime: bwrap, container, microsandbox, direct, or unknown
      --seccomp-enforced[=true|false]   Whether seccomp enforcement is active
      --snapshot-id string              Workspace snapshot ID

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

### `aiplex attestations verify`

```text
Verify the canonical attestation hash and Ed25519 runner signature of a saved
WorkspaceAttestation JSON/YAML document without contacting an API server.

Reads from stdin when no file or "-" is passed.

Usage:
  aiplex attestations verify [file] [flags]

Examples:
  aiplex attestations verify attestation.json --pubkey-pem runner.pub.pem

Flags:
  -h, --help[=true|false]      help for verify
      --pubkey-base64 string   Pinned base64-encoded 32-byte Ed25519 public key
      --pubkey-pem string      Path to pinned Ed25519 PKIX PEM public key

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

