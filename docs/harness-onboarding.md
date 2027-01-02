# Harness onboarding

How to sign in to AIPlex, manage delegated OAuth sessions, point a coding agent (Claude Code, Codex, Gemini CLI, Antigravity) or Branchyard's model gateway at an access point, configure browser/OS MDM policies, and let that agent inspect AIPlex itself. Five pieces:

| Piece | What it is |
| --- | --- |
| `aiplex login` and `aiplex identity` | Discovers sign-in methods via `GET /.well-known/aiplex-auth`, runs PKCE S256 login (or device flow), and authorizes per-user `delegated-oauth` profiles |
| `aiplex join <link>` | Signs a person in and sets up Claude Code and Codex, in one command |
| `aiplex connect <access-point> --client <client> --write` | Merges the connection settings into the client's own config file, with a diff, a backup and an undo |
| `aiplex mcp serve` | A stdio MCP server with read-only tools, using your own token |
| `aiplex mdm export` and `integrations/` | Zero-secret OS/browser MDM packages (`chrome-enterprise`, `edge-enterprise`, `antigravity-web`, harnesses), a Claude Code plugin, a Gemini CLI extension, and `AGENTS.md` |

AIPlex does not install the client binary. It writes configuration only when you ask, and only the files listed below.

## Signing in (`aiplex login`) and `aiplex identity`

```sh
aiplex identity discover                # inspect GET /.well-known/aiplex-auth
aiplex login                            # PKCE S256 login to active context (falls back to --device)
aiplex login --context prod --provider okta
aiplex login --device                   # force RFC 8628 device authorization grant
aiplex login --token "$AIPLEX_TOKEN"    # store an explicit token in ~/.aiplex/credentials.json

# Delegated downstream OAuth (e.g., Workspace connectors without GCP WIF)
aiplex identity oauth-profiles list
aiplex identity authorize google-ws     # loopback 127.0.0.1:0/callback PKCE flow (or --code --state)
aiplex identity status google-ws
aiplex identity revoke google-ws
```

When `--device` is omitted, `aiplex login` queries `GET /.well-known/aiplex-auth`, excludes `delegated_oauth` profiles, opens the browser for S256 PKCE authorization on an ephemeral loopback callback (`127.0.0.1:0/callback`), exchanges the code directly at `token_endpoint` (no redirects followed), validates expiry, and writes `~/.aiplex/credentials.json`. Use `aiplex identity authorize <profile-id>` (with `--no-browser` / `--no-listen` / `--code` `--state` in headless environments) to grant or inspect per-user `delegated-oauth` sessions ([IdentityPlex](identityplex.md)).

## `aiplex join`

```bash
aiplex join https://aiplex.example.com/join/engineering
```

One command for a person who was sent a link. It signs in, checks that the access point serves this person, and sets up Claude Code and Codex, whichever are installed, as `aiplex connect --write --token-helper` would. [Roll out to a team](team-rollout.md) describes the administrator's side.

- The link is the public URL of the deployment, `/join`, and the access point. `GET /join` and `GET /join/{access point}` serve a public page with the command. The page does not say whether the access point exists, and a command never contains the `Host` header of a request.
- A context for the same address is used again, and so is its sign-in. Otherwise a new context is made, named after the host. The current context does not change, except when there was none.
- A client is set up only if this person has the [grants](access-points.md#admission-is-not-a-grant) for a model on the protocol that the client speaks, and with such a model. The other client is left alone, with the reason, also when the access point does not speak its protocol. Nothing is written for a person without access. A deployment older than this command does not say which protocols are granted; then a listed model is enough.
- A model counts on each protocol that the access point serves it on, [bridges](model-surfaces.md#opt-in-cross-protocol-bridges-accesspointmodelbridge-and-backendsbridge) included.
- A person who was added to a group runs the same command again. Groups are in the token, so a stored sign-in without access to all of it is renewed first, without a browser. If there is still no access at all, join signs in again. If one client still has none, it prints the command for a new sign-in, for providers that renew a token with the old groups.
- Join also signs in again if the stored sign-in cannot be renewed, or is from another provider than the one in the link. A new sign-in takes the place of the stored one only if it has access, so a wrong link or account does not disconnect clients that work. Where there is no way to sign in, a token stored with `aiplex login --token-stdin` is used, with a warning about when it ends.
- `--device` is refused with a link that names a provider, because the device flow does not offer a choice.
- The helper is written with the absolute path of `aiplex`, because a client that an IDE starts may have another `PATH`.
- It warns when `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_BASE_URL`, `AIPLEX_TOKEN` or `AIPLEX_URL` is set: a client would use that instead of the sign-in.
- Undo it with `aiplex connect --undo --client claude-code` and `--client codex`.

## `aiplex connect --write`

```bash
aiplex connect local --client claude-code --write --dry-run   # diff only
aiplex connect local --client claude-code --write             # diff, confirm, write
aiplex connect --undo --client claude-code                    # restore the latest backup
```

Supported clients and the files they touch (user scope; paths are under your home directory):

| Client | Files | What is merged |
| --- | --- | --- |
| `claude-code` | `~/.claude/settings.json`, `~/.claude.json` (or `$CLAUDE_CONFIG_DIR/settings.json` and `$CLAUDE_CONFIG_DIR/.claude.json` when `CLAUDE_CONFIG_DIR` is set) | `env.ANTHROPIC_BASE_URL`, `env.ANTHROPIC_MODEL`; the access point's MCP server under top-level `mcpServers` (which also exposes `io.modelcontextprotocol/skills` SEP-2640 when `skillsplex` is enabled); with `--with-telemetry aiplex`, also sets `OTEL_LOG_TOOL_DETAILS=1`, `CLAUDE_CODE_PROPAGATE_TRACEPARENT=1`, and `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1` (keeping `OTEL_LOG_USER_PROMPTS` off) |
| `claude-code --scope project` | `./.claude/settings.local.json`, `./.mcp.json` | The same, for this project only |
| `codex` | `~/.codex/config.toml` (or `$CODEX_HOME/config.toml`) | `model_provider`, `model`, `[model_providers.aiplex]`, `[mcp_servers.aiplex-<id>]`; with `--with-telemetry aiplex`, also emits `[otel]` `metrics_exporter` pointing to `/v1/metrics` alongside log export so Delta `codex.skill.injected` metrics arrive without prompt capture |
| `gemini-cli` | `~/.gemini/settings.json` (`./.gemini/settings.json` with `--scope project`) | `mcpServers.aiplex-<id>`, `security.auth.selectedType = "gemini-api-key"`, `model.name` (the first Google GenAI model of the access point, or `--model`) |
| `antigravity` | `~/.gemini/config/mcp_config.json` (`./.agents/mcp_config.json` with `--scope project`) | MCP only: `mcpServers.aiplex` = the stdio server `aiplex mcp serve`. The access point's own MCP endpoint is not written (see below). Model and gateway settings stay print-only |
| `branchyard` | `./branchyard.toml` (must exist), `~/.config/branchyard/config.toml` with `--scope user`, or the file named with `--file` (created when missing) | `[secrets] aiplex` (or `auth = "token-proxy"` with `--token-helper`), `[models.backends.aiplex-<id>-{anthropic,openai,genai,google-businessaicode}]`, optional `[models.telemetry]` (`--with-telemetry aiplex`), and one `[[models.routes]]` per model. See [Branchyard](#branchyard) |

### What it does to your files

- **Merge, never replace.** Unrelated keys, their values and their order stay. A key AIPlex sets is overwritten with the access point's value. A key AIPlex does not set is never removed by a later run (use `--undo`).
- **Refuse, do not overwrite.** A file that is not valid JSON (or TOML) makes the command exit non-zero without touching it. So does a JSON value that is the wrong type, such as `env` being a string.
- **Show a diff first.** Each changed file is shown as a unified diff. On a terminal you are asked to confirm. Without a terminal the command refuses unless you pass `--yes`.
- **Reject a stale preview.** Before backing up or restoring files, AIPlex checks that their contents, presence and permissions still match the displayed preview. It checks again before each replacement. If another process edited a file while confirmation was open, the command refuses and asks you to rerun it to review the current file. Each replacement is atomic; a multi-file edit is not a filesystem transaction.
- **Existing secrets are never displayed.** Your files may already hold credentials (an `ANTHROPIC_API_KEY` in `env`, a bearer token in an MCP header, OAuth fields in `~/.claude.json`). The diff, for `--write`, `--dry-run` and `--undo`, is computed over redacted copies of both sides; the bytes that are merged, written, backed up and restored are the real ones, and the redacted form is never written. See "Redaction" below.
- **Back up first.** The original of every changed file is copied to `~/.aiplex/connect-backups/<timestamp>-<client>/` with a `manifest.json` (paths, modes, SHA-256 of before and after; no file contents besides the copies, no token). The directory is `0700` and its files `0600`. Backups hold your original config files, so treat them as you treat the originals.
- **Write atomically.** A temporary file in the same directory is renamed over the target. Existing permissions are kept; files AIPlex creates are `0600`. A symlinked config file (dotfile managers) is edited through the link.
- **Idempotent.** Running the same command twice produces no diff, writes nothing and makes no second backup.
- **Undo.** `aiplex connect --undo [--client c]` shows the diff back to the backup, asks for confirmation, then restores it, or removes a file that did not exist before. Changes you made to those files since the backup are lost; the diff shows them. Each backup can be undone once; a second `--undo` goes to the one before it.

`HOME` is respected, so a test or container can use an isolated home.

### Tokens are never written

Configuration refers to a token and never contains one. Without `--token-helper`, the model-side credential and the MCP header both read the `AIPLEX_TOKEN` environment variable:

- The MCP entries use `Authorization: Bearer ${AIPLEX_TOKEN}` (Claude Code, Gemini CLI) or `bearer_token_env_var = "AIPLEX_TOKEN"` (Codex).
- Codex's provider uses `env_key = "AIPLEX_TOKEN"`.
- Claude Code settings files cannot reference an environment variable, and its model credential comes from `ANTHROPIC_AUTH_TOKEN` or `apiKeyHelper`. Without `--token-helper`, the command prints the remaining step (`export ANTHROPIC_AUTH_TOKEN="$AIPLEX_TOKEN"`) instead of writing a value.
- With `--token-helper`, the MCP server of Claude Code and Codex also asks `aiplex`: `headersHelper` in `~/.claude.json` and `http_headers_helper` in `config.toml` run `aiplex --context NAME auth print-headers`, which prints `{"Authorization": "Bearer ..."}`. An entry that read `AIPLEX_TOKEN` is replaced. Project scope keeps the variable, because `.mcp.json` is shared with people whose contexts have other names.
- `--token-helper` writes `apiKeyHelper: "aiplex --context NAME auth print-token"` for Claude Code, `[model_providers.aiplex.auth]` with `command = "aiplex"`, `args = ["--context", "NAME", "auth", "print-token"]` for Codex, and `auth = "token-proxy"` with `token_proxy = { access_point = "<id>" }` (omitting `[secrets]`) for Branchyard. For Claude Code and Codex, NAME is the context in effect for the `connect` command (`--context`, `AIPLEX_CONTEXT` or the current context): the client runs the helper later, where it would otherwise resolve the default context and return the wrong token. The name is shell-quoted in the single-string form. Because the helper reads a stored token, `--token-helper` on Claude Code and Codex is refused when the context in effect has none (credentials from `--token`, `AIPLEX_TOKEN` or `AIPLEX_URL` only): create and sign in to a context first with `aiplex config set-context NAME --url URL` and `aiplex login --context NAME`. Re-running with the same context is a no-op; a different context is a visible diff. `aiplex --context NAME auth print-token` prints that context's token (flag, `AIPLEX_TOKEN`, or the stored token, refreshed) and exits 3 if there is none. `aiplex` must be on the client's `PATH`; the shell quoting is for POSIX shells.

Gemini CLI and Antigravity have no file-based credential helper setting. For static or short-lived environment tokens, `aiplex connect` prints `export GOOGLE_GEMINI_BASE_URL=<genai base URL>` and `export GEMINI_API_KEY="$AIPLEX_TOKEN"` (Gemini CLI). For rotating OIDC / WIF tokens, run the loopback-only token proxy (`aiplex auth token-proxy <access-point> --listen 127.0.0.1:0`), which confines paths strictly to `/ap/<access-point>/` and `/otlp/v1/`, strips placeholder client API keys (`x-goog-api-key`, `x-api-key`, `api-key`), cookies and forwarding headers (`X-Forwarded-*`, `Forwarded`), and injects the current, periodically refreshed `Authorization: Bearer` token from the CLI's signed-in context without installing a local TLS CA. A client's `Connection` header cannot remove the injected token. Antigravity log events (`antigravity.*`) sent to `/otlp/v1/logs` are also mapped into `source=reported` usage records.

The command ends with a "Still to do by hand" list of exactly the parts a file cannot hold.

### Redaction

What is displayed is redacted; what is written is not. Where a file parses (JSON, or TOML) the walk is structure-aware; otherwise it falls back to lines.

- A string under a key whose name contains (case-insensitive) `token`, `secret`, `password`, `passwd`, `passphrase`, `api_key`, `apikey`, `api-key`, `authorization`, `credential`, `cookie`, `session`, `private_key`, `client_secret`, `refresh`, `bearer` or `oauth`, or has `auth` as a whole segment (`auth`, `x-auth`, `userAuth`; not `author`), is shown as `[redacted]`. Everything below such a key is redacted too, except under a bare `auth` table or `token_proxy` table, where only strings with sensitive names or credential shapes are (so `command`, `args`, `access_point`, and `auth = "token-proxy"` stay readable).
- A string that looks like a credential is redacted under any key: `Bearer` or `Basic` followed by a literal, `sk-`, `sk-ant-`, `ghp_`/`gho_`/`ghs_`/`ghu_`/`ghr_`, `github_pat_`, `AIza`, `xox*-`, `glpat-`, `AKIA`, `ya29.`, a JWT shape (`eyJ...`), and any 32-or-more-character string of letters, digits and `_-+/=.` that mixes letters and digits and has high entropy (not a URL or path). Such tokens inside a longer string (a URL or command line) are replaced in place. The heuristic leans toward redacting, so a long identifier may be hidden unnecessarily.
- A value that is only an environment reference stays visible: `${AIPLEX_TOKEN}`, `$VAR`, `Bearer ${VAR}`. So do `apiKeyHelper` (a command), and values of `env_key` and `*_env_var`/`*_env` keys (names of variables). Numbers and booleans are not redacted.
- JSON is pretty-printed identically on both sides for display, so a compact file does not appear as one line. In TOML, every secret value found by the parse is also removed wherever it occurs in the text (multi-line strings included), and `key = value` pairs, inline tables included, are redacted by name.
- A file that does not parse is redacted line by line with the same rules. If a line is very long, or the content is not UTF-8, only "N lines changed; content not shown" is printed.
- A change that differs only inside redacted values is reported as "a value changed; content redacted", never as up to date.

Backups are exact copies of your original files, so they contain whatever secrets those files held. They are created `0600` in a `0700` directory. The manifest holds paths, modes and SHA-256 hashes only. Error messages for an invalid file name the file and the parser's reason, not its content.

### One command for every detected client (`--all`)

```bash
aiplex connect local --all --dry-run     # preview every detected client
aiplex connect local --all --write       # one confirmation, then write each client
aiplex connect local --all --check       # compare every detected client
```

`--all` takes one access point and plans each supported client it detects. It uses the same planning and writing as `--client`, one client at a time, with the same backups and the same per-file checks. Its limits:

- **Detection is not proof of installation.** A client is detected when its command is on `PATH` or its configuration file exists. Being on `PATH` alone is enough, so a client with no configuration file gets a new one on `--write`, unless its plan is print-only. Detection does not show that the client is installed or signed in. Use `--scope` to limit which files are looked at, or `--client` to choose one client.
- **One problem stops every client.** `--all` plans every detected client before anything is written. If one client's plan fails (for example, invalid JSON or TOML, or the access point has no endpoint for that client), the command fails and writes nothing. The same applies to a refused flag and to two clients on one file. Such a plan error stops `--dry-run`, `--write` and `--check` until the client is fixed, removed, excluded with `--scope` or handled on its own with `--client`.
- **A print-only (manual) plan is not an error.** An example is the `by` command on `PATH` with no `branchyard.toml` in the current project. `--all --write` prints that client's fragment, writes the other clients and exits 0. `--all --check` exits 5 every time because of that client.
- **Refused flags.** `--all` needs exactly one of `--dry-run`, `--write` or `--check`. It refuses `--undo`, `--group`, `--client`, `--model`, `--file`, `--auth`, `--audience`, `--with-skills` and `--request-id`, and it refuses an empty access point ID. `--yes` requires the access point ID. `--write` with `-o json` or `-o yaml` is refused. Use `--dry-run -o json` for machine output.
- **Confirmation and writes.** `--write` shows every client's diff, then asks once. Without a terminal it needs `--yes`. Each client gets its own backup under `~/.aiplex/connect-backups` and its own manifest. The writes are not atomic across clients. If one client fails after others were written, AIPlex stops, names the clients already written and prints the undo command for each (`aiplex connect --undo --client <client>`). The failed client gets an undo command too when its backup was made. Undo one client at a time.
- **Drift is not a `drift` command.** `--check` compares each detected client with what AIPlex would write now, using the flags you pass now. It does not remember the flags used at write time. Pass the same `--token-helper`, `--with-telemetry` and `--scope` as at write time, or a difference is reported that is not a change in the files. `--check` with `-o json` reports each client's state, file paths and actions without file contents.
- **Exit codes.** `--check` exits 5 when any detected client is not `current`. That includes `changes_required` and `manual`. A print-only plan has no file to compare and is treated as not current. The message names each client that differs.
- **Not validated against real installed clients.** The tests use temporary home directories with stub configuration files. Nothing in this repository has run `--all` against installed clients.

The `--all` flow does not change what a client file holds or how a single client is written. Limits from the sections above still apply, including the printed "Still to do by hand" steps.

### Codex TOML

TOML libraries drop comments and reorder keys, so the Codex file is edited as text. AIPlex owns two delimited blocks (`# >>> aiplex connect ...` and `# <<< aiplex connect ...`): top-level keys at the start of the file, and the tables at the end. Everything else is left byte for byte. An existing top-level `model` or `model_provider` line is commented out with `# aiplex disabled: `, not deleted. After editing, the whole file is parsed and compared with the original: if anything outside the blocks would differ, or the result is not valid TOML (for example you already have an `[otel]` table or your own `[model_providers.aiplex]`), the command refuses and writes nothing. Codex ignores `model_providers` and `otel` in a project `.codex/config.toml`, so `--scope project` is refused for Codex.

The Responses provider and its owned paths come from the same structured
fragment as a [ClientPlex plan](clientplex.md#shared-configuration-for-connect).
Environment mode references `AIPLEX_TOKEN` with `env_key` and sets
`requires_openai_auth = false`. Helper mode uses the provider's `auth` table,
with `timeout_ms = 5000` and `refresh_interval_ms = 0`, and omits both competing
environment/provider-auth settings. On the next reviewed write, an older
helper block gains the explicit timing and drops `requires_openai_auth`.
The writer does not take ownership of `web_search`; a user's existing preference
and comment survive, even though a print-only registration plan defaults it to
`disabled`. Backup, stale-preview checks and undo remain the same for either
authentication mode. Direct Google Cloud configuration is a separate ClientPlex
mode and is not rewritten into an AIPlex gateway provider.

### Branchyard

`aiplex connect <id> --client branchyard --write` configures Branchyard’s model gateway.
It merges the `[models]` tables into the existing `./branchyard.toml`. To configure a user,
pass `--scope user` for `~/.config/branchyard/config.toml`. To name a file or create
one, use `--file PATH` instead.

The CLI marks each AIPlex backend with `control_plane = "aiplex"` and creates routes
for supported models across `anthropic`, `openai`, `genai` and `google-businessaicode`.
It preserves other routes and refuses a route mixing AIPlex and plain backends.
The config references `AIPLEX_TOKEN` or uses `auth = "token-proxy"` with `--token-helper`.
The CLI never writes a token value.

`--with-telemetry aiplex` adds `[models.telemetry]` targeting the first AIPlex backend
over `http/protobuf`. The CLI refuses other telemetry targets and the `--model` flag.
See [Branchyard](branchyard.md) for the full integration.

### `--with-telemetry <otlp-endpoint>`

Also sets the client's own OpenTelemetry export, where it has one. Prompt text is never exported: nothing enabling it is written, and for Codex `log_user_prompt = false`. If your Claude Code settings already set `OTEL_LOG_USER_PROMPTS=1`, the command says so and leaves it.

| Client | Written |
| --- | --- |
| `claude-code` | `CLAUDE_CODE_ENABLE_TELEMETRY=1`, `OTEL_METRICS_EXPORTER=otlp`, `OTEL_LOGS_EXPORTER=otlp`, `OTEL_EXPORTER_OTLP_PROTOCOL`, `OTEL_EXPORTER_OTLP_ENDPOINT` in `env`. User scope only: Claude Code ignores these variables in project settings, so `--scope project` with this flag is refused |
| `codex` | `[otel]` with `log_user_prompt = false` and an `otlp-http` (default, `/v1/logs` added when the endpoint has no path) or `otlp-grpc` (port 4317) exporter. Codex's `[otel]` exports log events |
| `gemini-cli` | `telemetry.enabled`, `otlpEndpoint`, `otlpProtocol` (`grpc` or `http`), `logPrompts: false` |
| `branchyard` | (`--with-telemetry aiplex` only) `[models.telemetry]` with `backend = "aiplex-<id>-<first_api>"` and `protocol = "http/protobuf"` |

The protocol is chosen from `--telemetry-protocol` (`http` or `grpc`) when passed, else inferred from the endpoint: port `4317` is treated as gRPC, anything else as OTLP over HTTP. Whether an external endpoint accepts that is not checked.

This is the client's own telemetry. AIPlex's telemetry (its spans and metrics, and the
collector a Helm install runs) is described in [observability](observability.md). Pointing it
at a collector does not put it in the usage ledger; sending it to AIPlex itself does:

### Telemetry into the usage ledger

`--with-telemetry aiplex` is a shorthand for this deployment's own OTLP receiver
(`<AIPlex URL>/otlp`, taken from the URLs the server advertises for the access point, else the
URL the CLI is using). AIPlex reads the harness's log events into the usage ledger as
`source=reported` records (see [observability](observability.md#harness-telemetry-received-over-otlp)
for what is mapped, limits and idempotency), authenticating the sender with the AIPlex token.

The token is never written to a file. Where the client can only take a literal header value in
a file, the command writes nothing for the header and prints the step:

| Client | Written | Printed, to run in the shell that starts the client |
| --- | --- | --- |
| `claude-code` | The usual `--with-telemetry` environment, with `OTEL_EXPORTER_OTLP_ENDPOINT` set to `<AIPlex URL>/otlp`. | `export OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer $AIPLEX_TOKEN"`. Claude Code's settings `env` holds literal values, so the header is not written. |
| `codex` | `[otel]` with an `otlp-http` exporter at `<AIPlex URL>/otlp/v1/logs` and `headers = { "Authorization" = "Bearer ${AIPLEX_TOKEN}" }`. Codex posts to the endpoint exactly as given, so the logs route is named. | Nothing extra. The `${...}` form is Codex's documented placeholder for header values; the combination `Bearer ${AIPLEX_TOKEN}` has not been run against a live Codex. If it does not expand, the export is refused with `401`, and nothing leaks. |
| `gemini-cli` | `telemetry` with `otlpEndpoint` set to `<AIPlex URL>/otlp` and `otlpProtocol` `http`. | `export GEMINI_TELEMETRY_OTLP_HEADERS="Authorization=Bearer $AIPLEX_TOKEN"`. Whether Gemini CLI appends `/v1/logs` to the endpoint has not been checked. |
| `branchyard` | `[models.telemetry]` routing OTLP HTTP protobuf telemetry through the access point's first AIPlex backend (`aiplex-<id>-<first_api>`). | Nothing extra beyond the backend's credential (`AIPLEX_TOKEN` or `--token-helper`). |

`antigravity` is print-only for model traffic and writes only its MCP server list, so
`--with-telemetry` (including `aiplex`) is refused for it; it has no documented telemetry export
to point at AIPlex.

Prompt text stays off, as with any `--with-telemetry` target.

## Gemini Enterprise AI developer tools and Antigravity

AIPlex implements selected model and control operations for Antigravity, including
native [Business AI Code surfaces](model-surfaces.md#google-cloud-business-ai-code-surfaces)
and a GenAI generation facade. That is different from intercepting every request
an installed App, CLI, IDE, browser or tool process sends. `connect --write` for
Antigravity changes **MCP only** and says so before the diff. Its model settings
remain a reviewed, separately applied plan; ACP has no `--write` adapter.

### Antigravity Enterprise Gateway mode

Before choosing this route, run `aiplex doctor --voice` on the workstation.
Enterprise Gateway disables native dictation and live conversation. See
[the three native voice checks](voice.md) if Hub speech is required.
The [Hub user gateway file](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/connect-enterprise-gateway)
is `~/.gemini/config/config.json`. MCP and ACP have separate files.

The [documented enterprise gateway](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/deploy-enterprise-gateway)
replaces normal Google sign-in. Google's centralized-service-account deployment
uses PAYG rather than included seat quota. An AIPlex BAIC upstream is a separate
implementation choice whose live entitlement and billing treatment remain
unqualified. Do not infer subscription preservation from a successful protocol
translation, WIF exchange, client registration or MCP handshake.

An access point can serve these configured paths:

- GenAI model discovery and selected short operations under
  `/ap/<id>/v1beta/models/`, and configured full publisher/model paths.
- Native BAIC operations under
  `/ap/<id>/<version>/projects/<project>/locations/<location>:<verb>` and
  selected global operations such as `:fetchLicenses`.
- For a BAIC model surface, the short GenAI facade translates **generateContent
  and streamGenerateContent** into the installed BAIC generation operation. It
  does not expose every Gemini API operation or arbitrary upstream URL.
- Selected telemetry acknowledgement verbs validate caller admission and bounded
  JSON, then acknowledge without model execution. Native `:sendTelemetry` is
  forwarded only to an explicitly configured BAIC operation; it is not a generic
  acknowledgement. SSE responses are flushed by the gateway.

Every model, operation, identity and policy still needs an allowed server-side
configuration. Unknown operations fail closed. The route catalog does not show
which routes a particular installed client will actually use.

### Environment variables and authentication

The following sources were checked on **2026-12-04**. Vendor minimum versions are
not a substitute for testing the version installed on the workstation.

| Client path | Supported settings and environment | Scope and evidence |
| --- | --- | --- |
| Antigravity enterprise gateway | `gateway.enabled/url/wireProtocol` in managed settings; `AGY_LLM_GATEWAY_URL`, `AGY_LLM_GATEWAY_API_KEY`, `AGY_LLM_GATEWAY_WIRE_PROTOCOL`; optional `AGY_LLM_GATEWAY_CA_CERT` (`SSL_CERT_FILE` fallback), `AGY_LLM_GATEWAY_MODELS`, `AGY_LLM_GATEWAY_HEADERS` | [Google gateway configuration](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/connect-enterprise-gateway). App >=2.15.0, agy >=1.2.15, ACP >=1.3.0 are the documented gateway minimums. The wire is GenAI or OpenAI Chat; ACP is GenAI only. Gateway mode replaces Google sign-in. |
| Antigravity with normal Google sign-in | `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` for supported components; corporate trust in the OS root store | [Google transport guidance](https://docs.cloud.google.com/docs/security/compliance/deploy-antigravity-us-public-sector). The Visual Studio extension is explicitly excluded from HTTP proxy support. Qualify each App/CLI/IDE build and enforce egress separately. No native BAIC endpoint-override variable is emitted by AIPlex. |
| agy Gemini API-key provider | `modelProvider: "gemini"` in `~/.gemini/antigravity-cli/settings.json`, `GEMINI_API_KEY`, optional `GOOGLE_GEMINI_BASE_URL` | [Antigravity authentication](https://antigravity.google/docs/install). This selects a separate API-key flow without a Google account session. It is not a BAIC seat-sign-in override. The page specifies no minimum version for that setting; AIPlex's writer does not enable it. |
| Gemini CLI API-key gateway | `security.auth.selectedType: "gemini-api-key"`, `GOOGLE_GEMINI_BASE_URL`, `GEMINI_API_KEY` | [Gemini configuration](https://geminicli.com/docs/reference/configuration/). The base URL applies to API-key authentication, not normal Google OAuth / Code Assist sign-in. The repository records a model turn with Gemini CLI 0.67.0; that does not qualify other client versions. |
| Gemini CLI corporate proxy and CA | `HTTP_PROXY` / `HTTPS_PROXY`; `NODE_USE_SYSTEM_CA=1` where supported by the Node runtime, or `NODE_EXTRA_CA_CERTS` naming an approved CA file | [Enterprise proxy guidance](https://geminicli.com/docs/cli/enterprise/) and [TLS troubleshooting](https://geminicli.com/docs/resources/troubleshooting/). These are Node/Gemini transport settings, not Antigravity native BAIC endpoint controls. Tool subprocesses need their own network enforcement. |

`AGY_LLM_GATEWAY_PROXY_URL` is described in the Antigravity
[changelog](https://antigravity.google/docs/changelog) for gateway transport. It
is not emitted here and is not treated as a normal Google-sign-in endpoint
switch. Gemini CLI's `CODE_ASSIST_ENDPOINT` is documented for development and
testing; AIPlex does not treat it as a supported Antigravity BAIC interception
contract.

To retain normal Google sign-in, keep the enterprise gateway disabled in the
administrator and user settings and avoid the Gemini API-key provider override.
Configure the approved corporate **forward proxy**, for example:

```sh
export HTTPS_PROXY="http://proxy.corp.example:3128"
export HTTP_PROXY="$HTTPS_PROXY"
export NO_PROXY="localhost,127.0.0.1,::1"
agy
```

This example preserves the client authentication choice; it does not establish
mandatory inspection. An HTTPS CONNECT tunnel can carry encrypted payloads that
the proxy cannot inspect. Certificate deployment, supported TLS inspection,
fail-closed processing and restrictions on bypass routes are separate controls.
Do not use AIPlex's reverse-proxy token listener as `HTTPS_PROXY`. See
[enforced egress](enforced-egress.md).

Managed administrator settings take precedence over gateway environment
variables. Desktop launchers and IDE processes may not inherit a terminal's
shell profile. For ACP, pass the gateway environment through the IDE agent
configuration and deploy this **separate per-user** file:

```json
{"auth":{"type":"gateway"}}
```

Its target is `~/.gemini/antigravity-acp/settings.json`; gateway/model policy
belongs in the administrator settings file. Generated fragments do not verify
that either file was loaded by the real IDE.

### AIPlex credentials, loopback and IAP

The token proxy can be used when a client cannot refresh an AIPlex credential
itself. Run it in the developer's signed-in AIPlex context, then point only the
intended gateway client at its chosen loopback URL. The listener confines paths
to `/ap/<access-point>` (or `/ap/<access-point>/...`) and `/otlp/v1/`, replaces
placeholder credentials (`Authorization`, `Cookie`, `X-Api-Key`,
`X-Goog-Api-Key`, `Api-Key`, `X-Goog-Iap-Jwt-Assertion`) with the current
AIPlex bearer token, refreshes that token periodically, and refuses requests when
it has no usable token. It is not a TLS-intercepting forward proxy, a Google
sign-in session, or an IAP login bridge.

For local browser extensions or web clients on loopback, pass repeatable
`--cors-origin` flags (`https://` or literal loopback `http://127.0.0.1`,
`localhost`, `[::1]`; no wildcards, paths, queries, or fragments):

```sh
aiplex auth token-proxy engineering --listen 127.0.0.1:18443 \
  --cors-origin https://antigravity.google
```

With CORS enabled (and even without `--cors-origin`), `token-proxy` enforces
browser CSRF guards fail closed: duplicate `Origin` or `Sec-Fetch-Site` headers,
unlisted `Origin` values, and `Sec-Fetch-Site: cross-site` requests without an
allowlisted `Origin` return `403`. Valid `OPTIONS` preflight requests answer
`204` (`Vary: Origin`, `Access-Control-Allow-Methods: GET, POST, OPTIONS`,
`Access-Control-Max-Age: 3600`, never `Access-Control-Allow-Credentials`), and
upstream CORS response headers are stripped before adding the validated header.

Antigravity gateway clients supply a gateway credential in `Authorization` and
do not mint an identity token for an IAP audience. Putting a gateway key or a
native Google access token in front of IAP does not solve that requirement.
The [gateway deployment guidance](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/deploy-enterprise-gateway)
warns about this authentication conflict. Use a separately supported edge
identity arrangement and verify it with the intended client. These onboarding
artifacts do not create one.

### Custom BAIC upstream: implemented mechanics and qualification limit

A configured `google-businessaicode` surface can use an explicit
`gcp-wif-sts` identity profile with `subject_token_source: "inbound_jwt"`, pinned
entitlement/model values, and an operator-selected billing project. The adapter
validates its generation payload and uses the configured credential path.
QuotaPlex can enforce configured model, token and monetary limits when their
required pricing and usage semantics are available. Those limits do not model
or attest to Google's included subscription pool.

The BAIC routing, GenAI translation and WIF exchange have been tested against
hermetic upstreams. Included seats, account licensing, overage allocation, live
billing and actual ACP/App model turns need provider and installed-client
qualification. No automatic "$0 Vertex cap workaround" or preservation of
included seats is promised.

## Managed Gemini, ACP, and Enterprise Browser MDM (`aiplex mdm`)

`aiplex mdm` (top-level subcommands `export`, `plan`, `apply`, `verify`; or the
API equivalent `POST /api/v1/integrations/mdm/render`) renders zero-secret MDM
bundles; `export` does not apply MDM policy, start a daemon, log a developer in,
or observe model traffic. For example:

```sh
aiplex mdm export --target files --os linux --access-point eng \
  --base-url https://ai.example.com --context-name enterprise \
  --clients gemini-cli,antigravity-acp --token-proxy \
  --token-proxy-addr 127.0.0.1:18443 --out-dir ./mdm-bundle

# Enterprise Chrome / Edge / Antigravity Web policies (Jamf, Kandji, Intune, or OS files)
aiplex mdm export --target intune --os windows --access-point eng \
  --base-url https://ai.example.com --clients antigravity-web \
  --allowed-workspace-domains corp.example.com \
  --proxy-pac-url https://swp.corp.example/proxy.pac \
  --extension-id abcdefghijklmnopabcdefghijklmnop \
  --egress-callout-url https://ai.example.com/api/v1/egress \
  --managed-origins https://antigravity.google \
  --out-dir ./mdm-browser
```

The `--clients` flag accepts `claude-code`, `codex`, `gemini-cli`, `antigravity`,
`antigravity-acp`, `antigravity-web`, `chrome-enterprise`, `edge-enterprise`, and
`branchyard`. Browser policy flags are `--allowed-workspace-domains`,
`--proxy-pac-url`, `--block-unmanaged-antigravity-web`, `--extension-id`,
`--extension-update-url` (requires `--extension-id`), `--egress-callout-url`, and
`--managed-origins` (zero secrets permitted). See
[managed Chrome and Edge MDM](enforced-egress.md#managed-chrome-and-edge-mdm-with-the-mv3-companion)
and [`integrations/chrome-enterprise/`](../integrations/chrome-enterprise/README.md)
for OS target paths and SWP enforcement boundaries.

The bundle now includes a `README.md`, structured `next_steps`, system settings,
and a Gemini launcher. Review the files before deploying them. The launcher is
installed as `/usr/local/bin/aiplex-gemini` on Linux,
`/Library/Application Support/aiplex/bin/aiplex-gemini` on macOS, or
`C:\ProgramData\aiplex\bin\aiplex-gemini.ps1` on Windows. It sets the model URL and
system-settings path for the child process, selects API-key authentication,
and forwards normal Gemini arguments. It never writes credential values.

Without `--token-proxy`, the launcher obtains the selected context's credential
once using `aiplex --context NAME auth print-token`, refusing an empty, multiline
or failed result. Ambient `AIPLEX_TOKEN`, `AIPLEX_URL` and `AIPLEX_CONTEXT` do not
select a different helper credential. Developers must first sign in to the
matching context and restart the launcher after token expiry. With
`--token-proxy`, model, MCP and enabled telemetry URLs use the configured
loopback listener; the launcher supplies a non-secret marker that the proxy
replaces. Proxy addresses must be loopback with a fixed nonzero port. Remote
AIPlex base URLs must use HTTPS and contain no credentials, query or fragment.

Antigravity and ACP select the remote AIPlex URL when no daemon is requested;
ACP no longer silently selects an unprovisioned loopback listener. Both select
loopback only when the bundle includes its daemon definition. The export states
how to supply gateway credentials to the actual process. Per-user ACP settings
are intentionally not installed into an administrator's home by system scripts.

After installing system files, each developer must sign in and activate the
user-session daemon: load the launchd agent, enable the systemd user unit, or
register and start the Windows scheduled task. Merely writing a plist, unit or
XML task does not activate it. Verify the configured AIPlex executable path and
listener. Local HTTP gateway acceptance, App/IDE inheritance, Windows task
activation, Chrome/Edge MDM fleet rollout, and actual installed-client behavior
remain qualification steps.

Managed Gemini settings require API-key authentication with
`security.auth.enforcedType` as described in the
[enterprise guide](https://geminicli.com/docs/cli/enterprise/). They are used with
the companion launcher; a developer who can run another binary can bypass a
launcher. MDM file-presence checks are not ownership/content checks and do not
prove traffic enforcement. Match an authorized model request to managed usage,
then test direct-provider denial and the required inspection failure path
separately. MCP connectivity and reported telemetry are insufficient evidence.

## `aiplex mcp serve`

A stdio MCP server. Configure a client with the command `aiplex mcp serve` (for Codex: `codex mcp add aiplex -- aiplex mcp serve`; for Antigravity: `aiplex connect <access-point> --client antigravity --write`); the Claude Code plugin and Gemini CLI extension below do this for you. It uses the CLI's current context and token, so the tools see what you see.

| Tool | Returns |
| --- | --- |
| `whoami` | The API's whoami answer: principal, email, provider, groups, roles, scopes, the tenant the request resolved to, and the delegated actor and OAuth client when the token names them |
| `list_access_points` | The access points visible to the caller (uses the overview roll-up for operators and falls back to caller-visible access points on `403` for non-operators) |
| `get_connect_config` | What `aiplex connect` prints, for an access point and client |
| `list_models` | The models an access point offers, their protocols and the base URLs |
| `usage_summary` | Totals of the caller's own usage (including `cache_hit_ratio` and `uncached_input_tokens` when known), with filters (`tags`, `budget_id`, `plane`, `model_id`, `skill`, `resource_id`, `operation`, `resource_digest`, `access_point_id`, `status`, `source`, `error_class`, `policy_id`, `policy_rule`, `harness`, `since`, `until`, `merge_sources`, `feedback`) and optional `group_by` (including `policy_id` and `policy_rule`) |
| `usage_records` | A page (at most 100) of the caller's own records, with filters (`tags`, `trace_id`, `request_id`, `parent_request_id`, `client_request_id`, `budget_id`, `plane`, `model_id`, `tool_name`, `skill`, `resource_id`, `operation`, `resource_digest`, `access_point_id`, `status`, `source`, `error_class`, `policy_id`, `policy_rule`, `harness`, `cost_basis`, `usage_bound`, `batch`, `hook_decision`, `since`, `until`; `since` defaults to 7d unless an exact correlation ID is given) |
| `get_usage_record` | Full detail for one usage record by ID, including `budget_ids`, routing `attempts`, `hooks`, `policy_id`, `policy_rule`, `audit_policy_rules`, `tool_policy_rule`, `tags` and `feedback` |
| `get_usage_config` | The deployment's usage settings, including `tag_keys_allowed` (for example `by_dag`, `by_branch`) |
| `budget_status` | Spent, reserved, remaining and window for one budget ID (works for budget members and operators), with `include_top_spenders` for admins |
| `list_budgets` | Tenant budgets (operators; non-operators receive an actionable hint to call `budget_status` with the budget ID) |
| `list_access_policies` | Tenant access policies visible to an operator (`GET /api/v1/policies/`) |
| `explain_access_policy` | Explain the effective access-policy stack decision (`allow`/`deny`/`audit` hits) for synthetic request facts (`POST /api/v1/policies/explain`) |
| `list_shared_skills` | Shared skills visible to the caller, optionally filtered by `access_point`, `owner`, `owner_group`, `visibility`, `min_trust_tier`, `query` and `tags`, with digest-pinned `trust` summaries |
| `get_skill_trust` | Earned trust summary (tier, attestation, quarantine, deduplicated uses, distinct non-owner principals, Wilson 95% lower bound, feedback) for a skill version or digest |
| `list_shared_agents` | Shared agents visible to the caller, optionally filtered by `access_point`, `owner`, `owner_group`, `visibility`, `min_trust_tier`, `query` and `tags`, with digest-pinned `trust` summaries |
| `get_agent_trust` | Earned trust summary for a shared agent or access-point agent |

Administrators (admin role in the tenant) also get five setup and billing tools. Each computes or reads and writes nothing; a non-admin gets an error that names the role and the CLI command to ask an administrator for.

| Tool | Returns |
| --- | --- |
| `setup_checks` | The setup check report of `aiplex doctor --setup` (`GET /api/v1/setup/checks`): each finding with its severity and the command that fixes it, plus counts by severity |
| `quota_deployment_plan` | A summary and the full plan of `aiplex quota deployment-file` (`GET /api/v1/quota/deployment-plan`, optional `concurrency`): validation, policy reference, bindings generated, kept and dropped, price books and unpriced models. Nothing is activated |
| `billing_config` | Whether the server is configured to read Google Cloud billing (`GET /api/v1/billing/config`): billing account, export table, service, the server's Google identity kind, the missing settings, and whether price sync (needs the billing account) and reconciliation (needs the export table) can each run |
| `price_sync_plan` | The price sync plan (`POST /api/v1/billing/prices/plan`, optional `replace`) with counts by status, the models that could be applied, each `kept_manual` price with the server's reason, and counts of unpriced models and skipped SKUs. It writes nothing; an administrator applies a reviewed plan in the Console (**Sync from Google Cloud**), with the SDK's `ApplyBillingPrices` (the plan's digest and the same `replace`), or with local credentials through `aiplex usage prices sync --apply` ([price sync](price-sync.md)) |
| `billing_reconcile` | The report of `aiplex usage reconcile -o json`, computed on the server (`POST /api/v1/billing/reconcile`, optional `since`, `until`, `tolerance`, `compare`), with a summary of rows by status and the currencies whose AIPlex total is a lower bound ([reconciliation](usage-ledger.md#daily-reconciliation-with-the-cloud-billing-export)). The query bills BigQuery bytes to the server's job project |

Models without a price and records of unknown cost are reported as unknown, never as zero, by all five. The billing tools need the server's setting for their route (`price_sync_plan` the billing account, `billing_reconcile` the export table); otherwise they return `BILLING_NOT_CONFIGURED` with the missing settings and a hint to call `billing_config`. A refusal by Google (`BILLING_PERMISSION_DENIED`) names the permission the server's identity lacks; an unreadable saved mapping, an unavailable usage ledger and a truncated usage summary each get their own hint. The tools call the Go SDK's billing methods, which read the API's flat `{"code", "message"}` error envelope. They are tested against fake API servers that encode the server's own types (`internal/mcpserve/tools_admin_test.go`), not against a live billing account or export.

Every tool is annotated read-only (`readOnlyHint`), and there are no mutating tools. Usage queries are filtered to the caller's own principal. Unknown counts, costs, `cache_hit_ratio` and `uncached_input_tokens` stay unknown, as in the CLI. Tool errors carry the API's message and next steps, and tokens are scrubbed from both `content` and `structuredContent`. Diagnostics go to stderr; stdout carries only protocol messages.

The pinned official MCP Go SDK owns protocol framing, negotiation, concurrent
request handling and cancellation. AIPlex retains the qualified revisions
`2026-07-28`, `2025-11-25` and `2025-06-18`. Legacy clients perform the
`initialize` handshake; sessionless requests carry both
`io.modelcontextprotocol/protocolVersion` and
`io.modelcontextprotocol/clientCapabilities` in their per-request `_meta`.
The server answers `server/discover`; an explicitly unsupported metadata version
returns `UnsupportedProtocolVersion` with the supported revisions.

Inbound newline-delimited frames have a 1 MiB limit, including their delimiter.
A byte-counting reader enforces that bound before SDK decoding, including when
the decoder reads ahead into a pipelined frame. A malformed or oversized frame
closes the session with an error. Cancellation can interrupt a concurrent tool
request and reaches its upstream API context; server cancellation also cancels
active API requests before the SDK drains the session, then closes a closable
input to unblock its reader. These behaviors are qualified locally with the official
SDK and hermetic API fixtures in
[MCP protocol tests](../internal/mcpserve/protocol_test.go) and
[server tests](../internal/mcpserve/server_test.go). This is not a new live-client
interoperability claim. Read-only tools, caller scoping, credential scrubbing and
protocol-only stdout remain AIPlex's responsibility.

To investigate a denial, call `usage_records` with `status` `denied`, inspect the
record with `get_usage_record` (`error_class`, `tool_policy_rule`, `budget_ids`),
and check `budget_status` or `whoami`.

## Integrations

- `integrations/claude-code/`: a Claude Code plugin with the skills `aiplex-onboard`, `aiplex-usage` and `aiplex-gcp-setup`, and an `.mcp.json` that launches `aiplex mcp serve`. Try it with `claude --plugin-dir ./integrations/claude-code`. A plugin cannot set the base URL or a credential (plugin settings carry only `agent` and `subagentStatusLine`), which is why `connect --write` exists.
- `integrations/gemini-cli/`: a Gemini CLI extension (`gemini-extension.json` and a `GEMINI.md` context file). Link it with `gemini extensions link ./integrations/gemini-cli`.
- `integrations/chrome-enterprise/`: zero-secret Chrome/Edge Manifest V3 companion scaffold (`manifest.json`, `managed_schema.json`, `policy_bridge.js`) paired with `aiplex mdm export --clients antigravity-web|chrome-enterprise|edge-enterprise`.
- Codex and Antigravity: register the stdio server with `codex mcp add aiplex -- aiplex mcp serve` (Codex) or `aiplex connect <access-point> --client antigravity --write` (Antigravity).
- `AGENTS.md` at the repository root: harness-neutral instructions to onboard a machine and to work in the repository.

A test walks the CLI's command tree and fails if any `aiplex` command or flag in these instruction files does not exist.

## Validation status

Config shapes follow the vendors' documentation for Claude Code (settings, MCP, monitoring, authentication, plugins), Codex (config file and reference), Gemini CLI (MCP, configuration, extensions), Antigravity (`antigravity`, `antigravity-acp`, and `antigravity-web` Enterprise Gateway, Business AI Code, and Chrome/Edge Enterprise policy settings) and the MCP specification.

Tested: file merging, diffs, backup, undo, idempotence and token absence (unit and end-to-end tests against `aiplex dev` with an isolated home), the MCP handshake, `tools/list`, `tools/call`, and aggregate `/ap/{id}/mcp` SEP-2640 (`io.modelcontextprotocol/skills` `skills/list`, `skills/get`, `resources/read`, `resources/directory/read`) over HTTP and stdio, `aiplex login` PKCE discovery and fallback (`cmd_login_test.go`), `aiplex identity` OAuth profile/authorize/status/revoke flows (`cmd_identity_test.go`), `google-businessaicode` / `google-cloudcode-pa` / Antigravity Enterprise Gateway routing, WIF STS token exchange, `aiplex auth token-proxy` (including `--cors-origin` and `Sec-Fetch-Site` CSRF refusal tests in `cmd_token_proxy_cors_test.go`), Chrome/Edge MDM policy rendering (`pkg/mdm/browser_test.go`, `pkg/mdm/mdm_test.go`), and OTLP skill/model log & allowlisted Delta `codex.skill.injected` metric ingestion plus read-time trace corroboration against hermetic mock upstreams under `-race`. The managed Gemini POSIX launchers are executed with fake local credential/client programs to verify literal quoting, context selection, model/MCP/telemetry route consistency, failed-credential refusal and argument/exit-code preservation. Windows PowerShell, Windows Registry `.reg` / Intune OMA-URI, macOS `.mobileconfig`, and daemon definitions are rendered and checked as artifacts, not exercised on Windows/macOS hosts or enrolled browser fleets. Live Google Cloud `businessaicode.googleapis.com` / `cloudcode-pa.googleapis.com` subscription endpoints, live Google Workspace OIDC / Cloud Identity flows, live Chrome Web Store / enrolled Chrome/Edge fleet deployments of `integrations/chrome-enterprise/`, live client OTLP skill-event/SEP-2640 runs, and live JetBrains/Zed `antigravity-acp` sessions or hosted `antigravity.google` sessions were not called in CI.

### Observed with real clients

Each client was started with an empty `HOME`, the files `connect --write` produced and `aiplex dev`. Environment variables that override settings files (`CLAUDE_CODE_*`, `ANTHROPIC_*`, for example `CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST`, which an environment may already set) must be removed from the client's environment.

| Client and version | Works | Not exercised or does not work |
| --- | --- | --- |
| Claude Code 2.1.322 | A headless `claude -p` turn through `/ap/local/v1/messages` against the mock Anthropic model, with `ANTHROPIC_AUTH_TOKEN` or with `--token-helper` (`apiKeyHelper`), recorded in the ledger. `claude mcp list` shows the stdio server connected. `claude plugin validate integrations/claude-code` passes and the plugin loads with its three skills. A turn through z.ai's Anthropic-compatible endpoint, including a tool call, completes. Logs and metrics exported to `/otlp/v1/logs` and `/otlp/v1/metrics` are stored as reported records (harness version, session id, prompt id, request id, token counts, cost basis `reported`). | Sends no `X-Client-Request-Id` or `traceparent` to a gateway by default; see the correlation note below. |
| Gemini CLI 0.67.0 | `gemini -p` against the mock Gemini model and against the Gemini Developer API through `aiplex dev --provider gemini`, with the written `settings.json`, `GOOGLE_GEMINI_BASE_URL` and `GEMINI_API_KEY`. `gemini mcp list` shows the server connected. `gemini extensions link integrations/gemini-cli` works. | Telemetry (the mapping comes from documentation). |
| Codex CLI 0.167.0 | `codex exec` against the mock Responses model with the written `config.toml`, with `env_key` and with `--token-helper` (`[model_providers.aiplex.auth]`). `codex mcp list` shows the server. | A real OpenAI upstream, telemetry (the mapping comes from documentation and Codex's source) and the Codex header placeholder form. |
| Antigravity CLI `agy` 1.5.4 | `agy mcp list` lists the entry written by `connect --write`. The CLI uses `~/.gemini/config/mcp_config.json` (`mcpServers.<name>.serverUrl` and `headers`). | The CLI sends `Authorization: Bearer ${AIPLEX_TOKEN}` literally and does not expand environment variables, so AIPlex writes only the stdio server and leaves the access point's MCP endpoint as a manual step. A model turn (needs a Google sign-in) and the Antigravity IDE and App are not exercised. |

Receiver limits: harness telemetry over gRPC is not supported (the receiver is OTLP/HTTP only), and Gemini CLI's endpoint path handling has not been checked.

Behaviour of the real clients that affects setup:

- **Claude Code sends `anthropic-beta` headers** (`claude-code-20250219`, `interleaved-thinking-2025-05-14`, `context-management-2025-06-27` and others, which change between versions). A surface refuses a beta that is not in its `provider.anthropic_betas`, so a request with an unlisted beta fails with 400. `aiplex dev` seeds the betas observed with 2.1.322 on its Anthropic surfaces. A surface you create yourself needs the same list, and a later Claude Code version may need more.
- **An `ANTHROPIC_API_KEY` in Claude Code's settings `env` conflicts.** Claude Code sends it as `x-api-key` next to the AIPlex token, the access point answers 401 `conflicting credentials`, and your provider key has been sent to AIPlex. `connect --write` warns when it finds one; it does not remove it.
- **Gemini CLI needs `security.auth.selectedType`** (otherwise "Invalid auth method selected") and chooses its own models. It remaps names (a request for `gemini-3.5-flash` went to `gemini-3.8-flash`) and uses a flash-lite model for routing, so the access point has to offer every model the CLI may ask for, not only the one you configure.
- Claude Code prints "doesn't recognize the model" for a gateway model name and assumes a 200k window; this is a warning only.
- Codex warns that it has no metadata for a gateway model name, and prints an error for any other MCP server in your config that it cannot reach.

### Correlating managed and reported records

By default a Claude Code reported record has no key shared with the managed record of the same turn, so a summary shows them as separate groups and excludes nothing; the pair is not de-duplicated. With `CLAUDE_CODE_PROPAGATE_TRACEPARENT=1` and `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1`, Claude Code sends a `traceparent` and its log events carry the same trace id (with a different span id from the one it propagated). Trace-level correlation (see the [usage ledger](usage-ledger.md#sources-in-summaries)) then pairs them and the summary leaves the reported record out (`excluded_correlated_reported`).

### Telemetry for other collectors

`--with-telemetry aiplex` points a client at the receiver without writing the token to a file. The settings for other collectors have not been checked against a client that exports, or received by an external collector. `~/.claude.json` (or `$CLAUDE_CONFIG_DIR/.claude.json` when `CLAUDE_CONFIG_DIR` is set to an absolute path) is also written by Claude Code itself; the command warns to run it while no session is open.
