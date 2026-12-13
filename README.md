<picture>
  <source media="(prefers-color-scheme: dark)" srcset="brand/logo/aiplex-lockup-horizontal-reversed.svg">
  <img src="brand/logo/aiplex-lockup-horizontal.svg" width="190" alt="AIPlex">
</picture>

**Give a team one URL for models, MCP tools and agents. Keep provider credentials on the server.**

AIPlex checks each caller, enforces policy and budgets, and records managed requests. Developers keep their coding tools. Operators can trace a request from a laptop to a backend, test a proposed rule, and see which devices still need attention.

[Connect Branchyard](docs/branchyard.md) · [Limit sandbox capacity](docs/sandboxplex.md) · [Deploy on Kubernetes with an existing Gateway and Istio](docs/kubernetes.md) · [Connect Anvil’s generated SDKs](docs/anvil-mcp.md)

## Try it locally

Install the binary on macOS or Linux. This example runs against local mock providers with a shared budget. It requires no cloud account or API key.

```bash
brew install vamsiramakrishnan/tap/aiplex
aiplex dev --detach --quota-tariff --open
eval "$(aiplex dev env)"
aiplex access-points simulate local --model mock-gpt-ha --expect eligible
aiplex dev try
```

`simulate` checks both backends without sending a prompt. `dev try` sends one mock request and looks up its ID in the usage ledger. In **Access points → local → Model simulation**, choose **Compare a draft policy** to see which rule would stop each backend.

[![The saved model route and an unsaved deny rule evaluated side by side](docs-site/static/img/console/model-simulation.webp)][docs-console]

<details>
<summary>Other install methods (build from source, Docker container, .deb / .rpm / .apk packages)</summary>

- **Install script** (macOS, Linux or Git Bash) — review [install.sh](install.sh) or download a [signed release](https://github.com/vamsiramakrishnan/aiplex/releases).
- **From source** (requires Go 1.25+, Make, and Node.js 22+ for the embedded web Console):

  ```bash
  git clone https://github.com/vamsiramakrishnan/aiplex.git
  cd aiplex && make console && make build
  ./bin/aiplex dev --detach && ./bin/aiplex dev try
  ```

- **Docker container** (`ghcr.io/vamsiramakrishnan/aiplex:latest`) and **`.deb` / `.rpm` / `.apk` packages**: see the [GitHub Releases](https://github.com/vamsiramakrishnan/aiplex/releases) page or the [Install guide][docs-install].
- **Local Docker emulator stack** (Postgres, Redis, Firestore/Hydra/OPA emulators): see [Docker stack][docs-docker].

</details>

## Connect a coding tool

For Codex, preview the changes before writing to your configuration files. [Branchyard users can skip to repository setup](#use-branchyard-in-a-repository).

```bash
aiplex connect
aiplex connect local --client codex --dry-run
aiplex connect local --client codex --write
aiplex connect local --client codex --check
```

The first command discovers clients and visible access points. The preview shows the diff. The write asks for confirmation and backs up your files. The last check compares those files with the intended settings. To check traffic, add `--request-id` with the value of the `X-Aiplex-Request-Id` response header.

Use `aiplex connect --undo --client codex` to restore the previous settings. [Connect Claude Code, Codex, Gemini CLI, Antigravity or Branchyard][docs-connect].

### Use Branchyard in a repository

With [Branchyard](https://github.com/vamsiramakrishnan/branchyard) installed and the local stack running, preview the project settings from your repository. This sends no model request.

```bash
by models connect local --dry-run
```

For a team deployment, replace `local` with your access point. The [Branchyard guide](docs/branchyard.md) covers applying the settings, reviewing trust and tracing a call. Operators can [limit concurrent sandboxes](docs/sandboxplex.md) independently. Branchyard manages the runtime on a host or Kubernetes. AIPlex checks slots, CPU, memory and optional storage for each reservation, including delegated work.

When finished with the local stack, run `aiplex dev stop` and close the shell to drop the temporary environment variables.

## Start with your goal

| What you want to do | Guide | Key commands |
| --- | --- | --- |
| Inspect reserved sandbox capacity | [SandboxPlex](docs/sandboxplex.md) | `aiplex sandboxes policy get`, `aiplex sandboxes list` |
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

AIPlex 1.x preserves the [published control-plane contract](docs/compatibility.md). See the [upgrade and rollback guide](docs/compatibility.md#upgrade-from-090) before changing a deployment. The default checks use local providers, test databases and emulators. Before deploying to a cloud account or pushing an MDM change, check the [qualification record](docs/project-status.md) for that integration.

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
