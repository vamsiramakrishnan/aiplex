# Managed client files and fleet qualification

Use the same exported enrollment for machine-level `aiplex mdm plan`, `apply` and `verify`. Run the native client as the developer to verify that it consumed the setting. An approved file on disk and a model request recorded against the intended AIPlex access point answer different questions.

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

To record which devices applied a bundle, which developers signed in and which harness made a managed model turn, see [fleet rollouts and device evidence](fleet-rollouts.md).
