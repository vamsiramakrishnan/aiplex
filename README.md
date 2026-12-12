<picture>
  <source media="(prefers-color-scheme: dark)" srcset="brand/logo/aiplex-lockup-horizontal-reversed.svg">
  <img src="brand/logo/aiplex-lockup-horizontal.svg" width="190" alt="AIPlex">
</picture>

**One control plane for your team’s AI models, MCP tools, skills, agents, and budgets.**

Instead of scattering API keys, per-tool tokens, and spending guardrails across laptops and CI runners, AIPlex puts approved models, remote MCP servers, reusable skills, A2A agents, and budgets behind one team URL (`/ap/<id>/...`). Teammates sign in with SSO; upstream credentials stay on the server.

## Install & 2-minute quickstart

Install via Homebrew or the release install script, then launch a local mock stack (mock OpenAI/Anthropic/Gemini models, mock MCP tools, mock agent, and web Console) with no cloud account or API key required:

```bash
# macOS & Linux (Homebrew)
brew install vamsiramakrishnan/tap/aiplex

# Or curl install script (macOS, Linux, Git Bash on Windows)
# curl -fsSL https://raw.githubusercontent.com/vamsiramakrishnan/aiplex/main/install.sh | bash

aiplex dev --detach
# Use a fresh shell for the local SDK settings.
eval "$(aiplex dev env)"
aiplex config check
aiplex doctor --client
aiplex dev try
aiplex dev status
```

`config check` explains the effective context, URL and token source offline. `doctor --client` checks the API and signed-in identity without requiring Google Cloud or Kubernetes tools.

In the Console, choose **Set up a client**, pick an access point and a client, then review the preview command. For Claude Code, run

```bash
aiplex connect local --client claude-code --write --dry-run
```

Remove `--dry-run` to apply the reviewed changes. Follow the CLI instructions, send a request and verify it in **Usage**. Antigravity setup adds the MCP server only. Model routing needs separate configuration.

When finished, run `aiplex dev stop` and close this shell to drop the local SDK settings.

<details>
<summary>Other install methods (build from source, Docker container, .deb / .rpm / .apk packages)</summary>

- **From source** (requires Go 1.25+, Make, and Node.js 22+ for the embedded web Console):

  ```bash
  git clone https://github.com/vamsiramakrishnan/aiplex.git
  cd aiplex && make console && make build
  ./bin/aiplex dev --detach && ./bin/aiplex dev try
  ```

- **Docker container** (`ghcr.io/vamsiramakrishnan/aiplex:latest`) and **`.deb` / `.rpm` / `.apk` packages**: see the [GitHub Releases](https://github.com/vamsiramakrishnan/aiplex/releases) page or the [Install guide][docs-install].
- **Local Docker emulator stack** (Postgres, Redis, Firestore/Hydra/OPA emulators): see [Docker stack][docs-docker].

</details>

## Start with your goal

| What you want to do | Guide | Key commands |
| --- | --- | --- |
| Try locally or wire Claude Code, Codex, Gemini CLI, Antigravity, or Branchyard | [5-minute quickstart][docs-local] · [Connect your tool][docs-connect] | `aiplex dev`, `aiplex connect` |
| Put models, MCP tools & groups behind one team URL with budgets | [Access points][docs-ap] · [Budgets & QuotaPlex][docs-quota] | `aiplex access-points create`, `aiplex budgets create` |
| Configure model failover, CEL tool rules, schema pinning & shared skills | [Models][docs-llm] · [MCP tools][docs-mcp] · [Skills & Marketplace][docs-skills] | `aiplex llm surfaces`, `aiplex mcp connections`, `aiplex marketplace` |
| Deploy to Google Cloud, connect SSO, redact PII & roll out to laptops | [Deploy platform][docs-platform] · [SSO & identity][docs-identity] · [Workstation rollout][docs-mdm] | `aiplex platform apply`, `aiplex policies`, `aiplex mdm export` |
| Integrate Go / TypeScript / Python SDKs, REST API, or A2A agents | [SDKs][docs-sdk] · [REST API][docs-api] · [Agents & A2A][docs-a2a] | `aiplex a2a invoke`, `aiplex mcp serve` |

## What’s inside

- **Credentials off developer laptops:** upstream LLM keys and MCP tokens stay behind `--secret-ref` on the server; laptops use browser SSO, `aiplex auth print-token`, or loopback `aiplex auth token-proxy`.
- **Safe harness integration:** `aiplex connect <ap> --write` merges settings safely after JSON/TOML parsing, previewing diffs, and backing up `~/.aiplex/connect-backups` (`--undo` rolls back).
- **Model failover & bridges:** route aliases across weighted backends with `prefix_hash` cache affinity and opt-in cross-protocol translation (`genai` ↔ `anthropic` ↔ `openai-chat`).
- **MCP guardrails & schema pinning:** filter downstream MCP tools with CEL rules (`rules test` before saving), SHA-256 `schema_pin` drift detection, and per-user OAuth (`aiplex tool-auth`).
- **Shared budgets that fail closed:** atomic reserve-and-settle USD, token, or request caps (`--include-tool-calls`, `--include-agent-calls`) that refuse unpriced calls by default instead of guessing `$0.00`.
- **Inspectable observability & unknown semantics:** missing token counts, prices, trust scores, and cache ratios stay `unknown` (never `0`); inspect any refusal with `aiplex requests explain <id>` or export verified SIEM NDJSON with `aiplex audit export`.

## Web Console preview

Open `http://127.0.0.1:9090` with `aiplex dev --open` (or see the full [Console tour][docs-console]). Screenshots come from a seeded local mock stack:

| Overview & callers | Per-model token & cost ledger |
| --- | --- |
| [![AIPlex Console Overview](docs-site/static/img/console/overview.webp)][docs-console] | [![LLMPlex per-model usage and costs](docs-site/static/img/console/llmplex-costs.webp)][docs-console] |
| **MCP tool policy dry-run** | **Shared budgets & thresholds** |
| [![MCPlex CEL policy dry-run](docs-site/static/img/console/mcplex-dry-run.webp)][docs-console] | [![QuotaPlex budgets and spend thresholds](docs-site/static/img/console/quotaplex-budgets.webp)][docs-console] |

<details>
<summary>60-second shared budget demo (models, MCP tools &amp; agents on one USD cap)</summary>

```bash
aiplex dev --quota-tariff --detach
eval "$(aiplex dev env)"
aiplex dev try
aiplex budgets status dev-team-daily
aiplex dev stop
```

`--quota-tariff` seeds placeholder prices across the mock models (`local-models`), mock MCP tools (`local-tools`), and `local-agent`, enforcing a shared `dev-team-daily` budget before calls run.

</details>

## Project status

The gateway, CLI, web Console, local mock stack, and end-to-end integration tests run today—and have been exercised live against **Gemini Developer API**, **z.ai**, and local Claude Code / Gemini CLI / Codex harness setups (plus Claude Code OTLP telemetry). Managed cloud integrations (first-party OpenAI/Anthropic upstream accounts, Cloud SQL, Firestore, GKE/Helm apply, Model Armor HTTP sidecars, webhook targets, and MDM vendor delivery) are implemented and unit/contract-tested, with live environment qualification tracked in [`docs/project-status.md`](docs/project-status.md).

## Related projects

- [branchyard](https://github.com/vamsiramakrishnan/branchyard) — multi-agent branch runner and meta-harness that integrates natively with AIPlex for org models, telemetry, skills, agents, and federated multi-tenant servers.
- [anvil](https://github.com/vamsiramakrishnan/anvil) — compile API specs (OpenAPI, SOAP/WSDL, gRPC, GraphQL) into reviewed MCP servers, CLIs, and SDKs for AIPlex and Branchyard.
- [straitjacket](https://github.com/vamsiramakrishnan/straitjacket) — lossless context sidecar for coding agents with `sj_run` usage-ledger attribution.

## Documentation & contributing

- **Full documentation site:** [vamsiramakrishnan.github.io/aiplex][docs]
- **Architecture & internal specs:** [Architecture & deep specifications][docs-specs] (stored in [`docs/`](docs/) in this repository)
- **Contributing:** [`CONTRIBUTING.md`](CONTRIBUTING.md) · **License:** [`LICENSE`](LICENSE)

[docs]: https://vamsiramakrishnan.github.io/aiplex/docs
[docs-install]: https://vamsiramakrishnan.github.io/aiplex/docs/getting-started
[docs-local]: https://vamsiramakrishnan.github.io/aiplex/docs/getting-started/local-development
[docs-connect]: https://vamsiramakrishnan.github.io/aiplex/docs/getting-started/connect-client
[docs-platform]: https://vamsiramakrishnan.github.io/aiplex/docs/getting-started/install-platform
[docs-docker]: https://vamsiramakrishnan.github.io/aiplex/docs/getting-started/docker-stack
[docs-ap]: https://vamsiramakrishnan.github.io/aiplex/docs/guides/access-points
[docs-llm]: https://vamsiramakrishnan.github.io/aiplex/docs/guides/llmplex
[docs-mcp]: https://vamsiramakrishnan.github.io/aiplex/docs/guides/mcplex
[docs-skills]: https://vamsiramakrishnan.github.io/aiplex/docs/guides/skillsplex
[docs-a2a]: https://vamsiramakrishnan.github.io/aiplex/docs/guides/a2aplex
[docs-quota]: https://vamsiramakrishnan.github.io/aiplex/docs/guides/quotaplex
[docs-identity]: https://vamsiramakrishnan.github.io/aiplex/docs/guides/identity
[docs-console]: https://vamsiramakrishnan.github.io/aiplex/docs/guides/console
[docs-mdm]: https://vamsiramakrishnan.github.io/aiplex/docs/operations/workstation-rollout
[docs-sdk]: https://vamsiramakrishnan.github.io/aiplex/docs/reference/sdk
[docs-api]: https://vamsiramakrishnan.github.io/aiplex/docs/api/overview
[docs-specs]: https://vamsiramakrishnan.github.io/aiplex/docs/library/access-points
