<picture>
  <source media="(prefers-color-scheme: dark)" srcset="brand/logo/aiplex-lockup-horizontal-reversed.svg">
  <img src="brand/logo/aiplex-lockup-horizontal.svg" width="190" alt="AIPlex">
</picture>

# Set AI quotas once. Use them across providers.

One control plane for managed and self-hosted AI. Give your team one URL for OpenAI, Gemini, your own vLLM server and MCP tools. Keep provider keys off laptops. See who called what and how much it cost when pricing is available.

Give engineering $500 a month, a developer 100 requests an hour and a CI agent 10 calls a minute. Model calls, tool calls and requests to other agents can draw from the same budget. Direct provider calls bypass AIPlex.

**New in 2.1** · [Run a verified MCP task](docs/mcp-task.md). Set a call or dollar budget, keep room for a second read to check the result, and retrieve the receipt after a disconnect.

[Compose MCP reads](docs/mcp-code.md) across servers in one expression. Give an agent just `search` and `execute` with `aiplex mcp code TEAM`, or keep one Python or TypeScript client up to date with `aiplex mcp sdk TEAM --out team.py --watch`. Each read has its own policy decision and usage record.

Running agents in sandboxes? [Reserve CPU, memory and scratch space](docs/sandboxplex.md) across runners. Your scheduler starts and stops the sandboxes.

## Try it locally

**One user runs out. The team still has 999 requests.** See it happen with a local mock model. No cloud account or API key required.

Start in a fresh shell without `AIPLEX_URL`, `AIPLEX_TOKEN` or `AIPLEX_CONTEXT` overrides. Install with Homebrew or use a [release binary](https://github.com/vamsiramakrishnan/aiplex/releases).

```bash
brew install vamsiramakrishnan/tap/aiplex
aiplex dev --detach --quota --no-default-origins
aiplex budgets create personal --user developer@localhost \
  --unit requests --amount 1 --window rolling --hours 1
aiplex dev try
aiplex dev try
```

The first call prints the mock reply and a usage record. The second **should fail** with `QUOTA_BUDGET_EXHAUSTED` and name `personal`. Check both balances.

```bash
aiplex budgets status personal
aiplex budgets status dev-team-daily
```

| Budget | Limit | Spent | Remaining |
| --- | ---: | ---: | ---: |
| Personal, rolling hour | 1 | 1 | 0 |
| Team, UTC day | 1,000 | 1 | 999 |

Raise only the personal limit. Spend the extra request on an MCP tool using the same identity.

```bash
aiplex budgets update personal --amount 2
aiplex mcp connections call local-tools echo --args '{"text":"hello"}'
aiplex budgets status personal
```

The tool returns `hello`. Personal spend is now two requests. Run `aiplex dev stop` to discard the demo, or leave it running to [connect a coding tool](#connect-a-coding-tool).

[Five-minute walkthrough][docs-local] · [Set team and agent quotas][docs-quota] · [Connect managed or self-hosted models][docs-llm]

<details>
<summary>Other install methods (build from source, Docker container, .deb / .rpm / .apk packages)</summary>

- **Install script** (macOS, Linux or Git Bash) — review [install.sh](install.sh) or download a [signed release](https://github.com/vamsiramakrishnan/aiplex/releases).
- **From source** (requires Go 1.26.12+, Make, and Node.js 24.15+ on the 24 LTS line or Node.js 26 LTS for the embedded web Console):

  ```bash
  git clone https://github.com/vamsiramakrishnan/aiplex.git
  cd aiplex && make console && make build
  export PATH="$PWD/bin:$PATH"
  ```

- **Docker container** (`ghcr.io/vamsiramakrishnan/aiplex:latest`) and **`.deb` / `.rpm` / `.apk` packages**: see the [GitHub Releases](https://github.com/vamsiramakrishnan/aiplex/releases) page or the [Install guide][docs-install].
- **Local Docker emulator stack** (Postgres, Redis, Firestore/Hydra/OPA emulators): see [Docker stack][docs-docker].

</details>

## Connect a coding tool

The demo has spent both personal requests. To allow more mock calls, run `aiplex budgets update personal --amount 10`. For Codex, preview the changes before writing to your configuration files. [Branchyard users can skip to repository setup](#use-branchyard-in-a-repository).

```bash
aiplex connect
aiplex connect local --client codex --dry-run
aiplex connect local --client codex --write
aiplex connect local --client codex --check
```

The first command discovers clients and visible access points. The preview shows the diff. The write asks for confirmation and backs up your files. The last check compares those files with the intended settings. To check traffic, add `--request-id` with the value of the `X-Aiplex-Request-Id` response header.

Use `aiplex connect --undo --client codex` to restore the previous settings. [Connect Claude Code, Codex, Gemini CLI, Antigravity or Branchyard][docs-connect].

### Connect a whole team

On a shared deployment, send everybody one link. Each person signs in with the company account and runs one command, which sets up Claude Code and Codex: `aiplex join https://aiplex.example.com/join/engineering`. See [Roll out to a team](docs/team-rollout.md).

### Speak a prompt for Antigravity

For Hub's built-in microphone, use [managed Gemini Enterprise sign-in](docs/voice.md)
and confirm the route with `aiplex doctor --voice`. Add [approved enterprise
egress](docs/egress-identity.md) for per-user control of covered Business AI Code
calls. Speech coverage needs its own evidence.

Enterprise Gateway disables native voice and dictation. If you need that
route, `aiplex voice talk --model "$VOICE_MODEL"` opens a separate, billable
Vertex Live session. Review the prompt before pasting it into Antigravity.
Use `--mode live` for spoken replies.

### Decide what happens when Antigravity runs out of credits

[Stop generation or cap paid usage](docs/business-ai-code-spend.md). Keep native Google sign-in behind an enforced proxy, or give a managed route a separate budget for Vertex. [Verify the sending app](docs/endpoint-broker.md) on managed Linux laptops with a cooperating client. Stock Antigravity can use spend limits independently.

### Use Branchyard in a repository

With [Branchyard](https://github.com/vamsiramakrishnan/branchyard) installed and the local stack running, preview the project settings from your repository. This sends no model request.

```bash
by models connect local --dry-run
```

For a team deployment, replace `local` with your access point. The [Branchyard guide](docs/branchyard.md) covers applying the settings, reviewing trust and tracing a call. Operators can [limit concurrent sandboxes](docs/sandboxplex.md) independently. Branchyard manages the runtime on a host or Kubernetes. AIPlex checks slots, CPU, memory and optional storage for each reservation, including delegated work.

When finished with the local stack, run `aiplex dev stop` and close the shell to drop the temporary environment variables.

## Start with your goal

[Deploy on Kubernetes](docs/kubernetes.md) · [Connect Anvil’s generated SDKs](docs/anvil-mcp.md) · [Limit Branchyard sandbox capacity](docs/sandboxplex.md)

| What you want to do | Guide | Key commands |
| --- | --- | --- |
| Try locally or wire Claude Code, Codex, Gemini CLI, Antigravity, or Branchyard | [5-minute quickstart][docs-local] · [Connect your tool][docs-connect] | `aiplex dev`, `aiplex connect` |
| Put models, MCP tools & groups behind one team URL with budgets | [Access points][docs-ap] · [Budgets & QuotaPlex][docs-quota] | `aiplex access-points create`, `aiplex budgets create` |
| Configure model failover, CEL tool rules, schema pinning & shared skills | [Models][docs-llm] · [MCP tools][docs-mcp] · [Skills & Marketplace][docs-skills] | `aiplex llm surfaces`, `aiplex mcp connections`, `aiplex marketplace` |
| Deploy to Google Cloud, connect SSO, redact PII & roll out to laptops | [Deploy platform][docs-platform] · [SSO & identity][docs-identity] · [Workstation rollout][docs-mdm] | `aiplex platform apply`, `aiplex policies`, `aiplex mdm export` |
| Integrate Go / TypeScript / Python SDKs, REST API, or A2A agents | [SDKs][docs-sdk] · [REST API][docs-api] · [Agents & A2A][docs-a2a] | `aiplex a2a invoke`, `aiplex mcp serve` |

## Diagnose a rollout

| Question | Check |
| --- | --- |
| Which URL and credentials will the CLI use? | Run `aiplex config check` offline, then `aiplex doctor --client` to verify identity. |
| Will the proposed rule block every fallback? | [Test a draft](examples/policies/block-model.yaml) with `--expect blocked --expect-rule preview-model-block/block-model`. An open circuit alone cannot satisfy the rule check. |
| Why did a real request fail or cost money? | Open **Usage** by request ID or run `aiplex requests explain <id>`. Missing prices remain unknown. |
| Is a rollout safe to advance? | Run `aiplex fleet rollouts drift <id> --ring canary --check`. [Review device evidence](docs/fleet-rollouts.md) before promotion. |
| What happens during an outage? | Run [`make resilience`](docs/operations-resilience.md) from a source checkout. It checks dispatch counts, retries, settlement and recovery. |

## Web Console preview

Open `http://127.0.0.1:9090` with `aiplex dev --open` (or see the full [Console tour][docs-console]). Screenshots come from a seeded local mock stack:

| Overview & callers | Per-model token & cost ledger |
| --- | --- |
| [![AIPlex Console Overview](docs-site/static/img/console/overview.webp)][docs-console] | [![LLMPlex per-model usage and costs](docs-site/static/img/console/llmplex-costs.webp)][docs-console] |
| **MCP tool policy dry-run** | **Shared budgets & thresholds** |
| [![MCPlex CEL policy dry-run](docs-site/static/img/console/mcplex-dry-run.webp)][docs-console] | [![QuotaPlex budgets and spend thresholds](docs-site/static/img/console/quotaplex-budgets.webp)][docs-console] |

[![The saved model route and an unsaved deny rule evaluated side by side](docs-site/static/img/console/model-simulation.webp)][docs-console]

<details>
<summary>60-second shared budget demo (models, MCP tools &amp; agents on one USD cap)</summary>

Stop any existing demo with `aiplex dev stop` first.

```bash
aiplex dev --quota-tariff --detach --no-default-origins
aiplex dev try
aiplex mcp connections call local-tools echo --args '{"text":"hello"}'
aiplex a2a invoke local-agent --operation query
aiplex budgets status dev-team-daily
aiplex dev stop
```

On AIPlex 1.2.1 these three calls settled at USD 0.005 against a USD 25 daily budget. The tariffs are local examples.

</details>

## Project status

AIPlex 2.0 preserves the [published control-plane contract](docs/compatibility.md). See the [upgrade and rollback guide](docs/compatibility.md#upgrade-from-190) before changing a deployment. The default checks use local providers, test databases and emulators. Before deploying to a cloud account or pushing an MDM change, check the [qualification record](docs/project-status.md) for that integration.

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
