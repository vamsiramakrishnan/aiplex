# Managed client files and fleet qualification

## Set up one developer workstation

To connect many people to a running deployment, send them one link: see [Roll out to a team](team-rollout.md).

Run `aiplex connect` to see which clients have a command on `PATH` or a configuration file. Discovery checks file metadata and executable names without reading client settings or running a client. With a deployment selected, it also lists the first 20 visible access points. On a fresh machine it shows how to start the local mock deployment.

Try the full flow on a local stack with Codex. Preview the changes before editing your real user settings. Run the final command to restore the backup if you want to revert this setup.

```bash
aiplex dev --detach
aiplex connect
aiplex connect local --client codex --dry-run
aiplex connect local --client codex --write
aiplex connect local --client codex --check
aiplex connect --undo --client codex
```

To plan, write or check every client detected on this machine for one access point, add `--all`: `aiplex connect local --all --dry-run`, `aiplex connect local --all --write` or `aiplex connect local --all --check`. A client counts as detected when its command is on `PATH` or its configuration file exists. That is not proof that the client is installed or signed in, and a client that is only on `PATH` gets a new file on `--write`, unless its plan is print-only. Each client has its own backup and undo (`aiplex connect --undo --client <client>`). The writes are not atomic across clients. One plan error or one refused flag stops every client before anything is written. A print-only plan is not an error: `--write` prints its fragment and writes the other clients. `--check --all` exits 5 when any detected client is not current, including a manual or print-only plan. Drift means the files differ from what AIPlex would write now with the flags given now; pass the same write-time options. This flow is not validated against real installed clients. See [Harness onboarding](harness-onboarding.md#one-command-for-every-detected-client---all).

Discovery, preview and check never edit client files or refresh credentials. If your session has expired, sign in again. You can omit an ID for preview, interactive apply or check when AIPlex finds exactly one candidate. A partial access point list always requires an explicit choice. Scripts that write with `--yes` must supply both IDs. A write checks the reviewed files again before replacing them, backs them up and reads the results back from disk.

Use the same options each time, including `--token-helper`, `--model`, `--scope` and `--file` where applicable. Discovery and writes use user settings by default for Claude Code, Codex, Gemini CLI and Antigravity. Codex requires user scope. Branchyard defaults to an existing `./branchyard.toml`. Use `--scope user` for its user profile or `--file PATH` to select or create a specific file.

### Verify what changed

`--check -o json` and `--dry-run -o yaml` show the client, access point, file paths and actions without file contents. Preview succeeds when it can build a plan. Check exits 5 for a difference, a manual plan or a requested exchange it cannot confirm from complete ledger results.

| File state | Meaning | Next step |
| --- | --- | --- |
| `current` | Reapplying this plan would leave the files unchanged. | Complete any shell steps from the preview and restart the client. |
| `changes_required` | At least one file needs creating or updating. | Run `--dry-run` with the same options, review the diff and then use `--write`. |
| `manual` | The plan has no writable file to compare. | Check the selected access point and destination. For Branchyard, choose an existing project or pass `--file PATH`. |

A file check cannot establish that a process loaded its settings. Gemini CLI needs the printed shell environment. Antigravity writes only an MCP entry. Configure model routing separately.

For an existing model request, take the `X-Aiplex-Request-Id` response header and run the following against the same deployment and principal.

```bash
aiplex connect local --client codex --check --request-id "$REQUEST_ID" -o json
```

`managed_request: verified` means the ledger contains a successful managed model exchange for that request ID, tenant, principal and access point. The check makes no model calls. The separate `process_identity: unverified` field means this ledger lookup cannot establish which executable opened the connection, even when the exchange is verified. Client reports and MCP requests do not qualify. This evidence cannot identify the application that sent the request, establish when it loaded the configuration or prove that other traffic follows this route. If the ledger write is delayed, repeat the check without resending the request.

## Deploy managed settings

`aiplex mdm bundle --access-point <id>` writes the payloads for all three operating systems and a `README.txt` with upload and verify steps ([one command for the whole upload](integrations-iap-wif-envoylite-mdm.md#one-command-for-the-whole-upload-aiplex-mdm-bundle)); push it to a canary group first. Use the same exported enrollment for machine-level `aiplex mdm plan`, `apply` and `verify`. Run the native client as the developer to verify that it consumed the setting. An approved file on disk and a model request recorded against the intended AIPlex access point answer different questions.

| Client | Linux | macOS | Windows |
| --- | --- | --- | --- |
| Claude Code | `/etc/claude-code/managed-settings.json` | `/Library/Application Support/ClaudeCode/managed-settings.json` | `Program Files\ClaudeCode\managed-settings.json` |
| Codex requirements | `/etc/codex/requirements.toml` | `/etc/codex/requirements.toml` | `ProgramData\OpenAI\Codex\requirements.toml` |
| Codex provider and MCP configuration | `/etc/codex/managed_config.toml` | `/etc/codex/managed_config.toml` | `~/.codex/managed_config.toml` in each developer’s profile |
| Gemini CLI system settings | `/etc/gemini-cli/settings.json` | `/Library/Application Support/GeminiCli/settings.json` | `ProgramData\gemini-cli\settings.json` |

**Claude Code.** The model credential uses the selected AIPlex context through `apiKeyHelper`. The permission-bypass control lives under `permissions.disableBypassPermissionsMode`. On HTTPS deployments the additive policy publishes the AIPlex MCP endpoint through `managedMcpServers`. Choosing exclusive managed MCP servers adds a sibling `managed-mcp.json` and a managed allowlist. Configure the access point’s public URL and advertised OAuth authorization server for interactive MCP sign-in. Verify the settings source with `/status`, then check the connection with `/mcp` and `claude mcp list`. [Managed settings](https://code.claude.com/docs/en/managed-settings) · [Managed MCP](https://code.claude.com/docs/en/managed-mcp)

**Codex.** Machine enrollment installs administrator requirements on all three operating systems. On Windows, the exporter also emits the provider configuration as a user-context artifact. Deploy it to each intended profile through your user management workflow, including users who first sign in after laptop enrollment. Review existing user content before replacement. Inspect Codex’s loaded configuration and send a model request under that user’s identity. macOS managed preferences and cloud policy can supersede file settings. [Codex managed configuration](https://developers.openai.com/codex/enterprise/managed-configuration/)

**Gemini CLI.** Use the generated launcher in the developer’s session. It sets the API base URL and selects the managed settings for that process. On macOS the launcher is `/Library/Application Support/aiplex/bin/aiplex-gemini`. On Windows its PowerShell script reads the machine’s Common Application Data known folder. Restart the process following configuration changes. [Gemini settings locations and precedence](https://geminicli.com/docs/reference/configuration/#settings-files)

## Management executable

Deploy the reviewed CLI under `/opt/aiplex/bin/aiplex` on macOS and Linux or `Program Files\AIPlex\bin\aiplex.exe` on Windows before assigning the MDM script. Each script checks the pinned executable and its ancestors before starting it. macOS checks extended ACLs as well as ownership and mode. Windows verifies administrator, SYSTEM or TrustedInstaller ownership, rejects reparse points, and checks effective allow entries for write, deletion and security descriptor changes. Keep the package manager responsible for replacing the binary and repairing permission drift.

## Existing fleets

1. Export the new enrollment and provide the old approved manifest as the previous version. Enrollment can retire the exact superseded Claude, Codex and Gemini destinations and the former macOS Gemini launcher when the approved bytes and administrative ownership match. A locally modified policy produces a conflict for its owner to review.
2. Run a canary under the identity used by MDM. Windows manifests display standard paths beginning with `C:\ProgramData` or `C:\Program Files`. Native enrollment resolves them with the Windows known-folder API. The installer creates new directories and files with a protected ACL granting administrators and SYSTEM write access and built-in Users read/execute. It validates existing parent ownership, ACLs and reparse points. Escalate an ownership conflict to the current package owner before changing an existing vendor ACL. [Windows known folders](https://learn.microsoft.com/en-us/windows/win32/shell/knownfolderid) · [Protected Windows ACLs](https://learn.microsoft.com/en-us/windows/win32/secauthz/security-descriptor-string-format)
3. On macOS the installer recognizes the root-owned system alias from `/etc` to `/private/etc`, verifies its canonical ancestors and rejects unexpected symlinks. A root-owned directory writable by the built-in administrator group is eligible. User-writable paths and extended ACL write grants require administrator review. Place enterprise-managed helpers in the protected deployment location in the bundle.
4. Exercise first install, update, removal, rollback, and a deliberately changed local file on each supported client version. Sign in as an existing and a new developer, confirm the selected tenant and provider, and make a request whose access-point usage can be checked before expanding the rollout. Maintain independent provider-egress policy for mandatory inspection. [Mandatory routing](enforced-egress.md)

To record which devices applied a bundle, which developers signed in and which harness made a managed model turn, see [fleet rollouts and device evidence](fleet-rollouts.md). The `fleet-device.json` file that `aiplex fleet report files|network` writes next to the system CLI configuration is not readable by every local user. It is owned by the administrator account and readable only by the assigned OS user (`--presence-user`) or one configured group (`--presence-group`), and the report requires one of the two. Its [permissions on each OS](fleet-rollouts.md#receipts) have not been validated on real macOS or Windows devices.
