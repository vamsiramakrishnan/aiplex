---
title: aiplex voice
sidebar_label: voice
description: "Dictate a prompt or talk to Gemini Live through an access point"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Open a local microphone and playback page. Start opens a metered
Gemini Live session through the selected AIPlex access point. Both modes
can incur charges. Review the transcript before using it in Antigravity.
The page cannot run commands or approve agent actions.

The browser never receives your AIPlex token. Keep the local link private.
Press Ctrl+C to stop. With --print, Return prompt writes your reviewed
text to stdout once and exits. No audio files are created.

Usage:
  aiplex voice <access-point> --model <model> [flags]

Examples:
  aiplex voice team --model projects/PROJECT/locations/REGION/publishers/google/models/MODEL
  aiplex voice team --model MODEL --setup-model projects/PROJECT/locations/REGION/publishers/google/models/MODEL --mode live

Flags:
  -h, --help[=true|false]      help for voice
      --mode string            Initial mode (dictate or live) (default "dictate")
      --model string           Access point model name or full Vertex model resource
      --no-open[=true|false]   Print a private local link instead of launching a browser
      --print[=true|false]     Return one reviewed prompt on stdout and send the link to stderr
      --setup-model string     Vertex model resource for setup when --model is a short name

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

