package harness

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/harnessfragment"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// TokenEnv is the environment variable every written file refers to.
const TokenEnv = "AIPLEX_TOKEN"

// DefaultHelper is the credential helper command written by --token-helper
// when no context is named.
const DefaultHelper = "aiplex auth print-token"

// TelemetryAIPlex is the --with-telemetry sentinel targeting this deployment's OTLP receiver.
const TelemetryAIPlex = "aiplex"

// DefaultTokenProxyAddr is the unified default loopback listen address for
// `aiplex auth token-proxy` across CLI, harness onboarding hints, and MDM.
const DefaultTokenProxyAddr = "127.0.0.1:8787"

// Options controls what a plan writes.
type Options struct {
	Home        string // user home; required
	Cwd         string // project directory for --scope project
	Scope       string // "user" (default) or "project"
	Model       string // overrides the model chosen from the access point
	TokenHelper bool   // reference a credential helper command instead of $AIPLEX_TOKEN
	// HelperContext is the CLI context the helper must use. The helper runs
	// later, from the client, where it would otherwise resolve the default
	// context and return the wrong token.
	HelperContext string
	// HelperCommand is the aiplex program the helper runs; "" finds aiplex on
	// the PATH of the client, which an IDE may start with a shorter one.
	HelperCommand string
	// HelperArgv is the helper as a command and arguments, for a caller that
	// needs a different command than `aiplex auth print-token` (an absolute
	// path, for example). It replaces the default helper; naming it together
	// with HelperContext is refused.
	HelperArgv []string
	Telemetry  string // OTLP endpoint for the harness's own telemetry; "" = off
	// TelemetryProtocol overrides port-based OTLP protocol inference ("http" or "grpc").
	TelemetryProtocol string
	// TelemetryAIPlex means Telemetry is this deployment's own OTLP receiver
	// (--with-telemetry aiplex). The receiver authenticates the sender with the
	// AIPlex token, so the export header references the token and no file ever
	// holds it: see telemetryAuth.
	TelemetryAIPlex bool
	// File is the Branchyard configuration file to edit (--file). Without it
	// the target edits ./branchyard.toml (project scope, must exist) or
	// ~/.config/branchyard/config.toml (user scope, created when missing).
	File string
	// AuthMode selects Branchyard backend auth ("", "key", "token-proxy", or
	// "turn-token"). Empty defaults to "token-proxy" when TokenHelper is set,
	// otherwise "key".
	AuthMode string
	// Audience is the expected JWT audience when AuthMode is "turn-token".
	Audience string
	// WithSkills writes [skills] backend pointing at the primary AIPlex backend.
	WithSkills bool
}

// Plan is the result of planning: file changes plus what must still be done
// by hand, and anything worth saying about the choices made.
type Plan struct {
	Client    string
	Changes   []Change
	Remaining []string
	Notes     []string
	Preamble  []string
	// Conflicts are those of the Notes that keep the client from working.
	Conflicts []string
	// Print is text to show the person as it is (the Branchyard tables when no
	// file is written).
	Print string
}

func (o Options) scope() string {
	if o.Scope == "" {
		return "user"
	}
	return o.Scope
}

func (o Options) isTelemetryAIPlex() bool {
	return o.TelemetryAIPlex || strings.EqualFold(strings.TrimSpace(o.Telemetry), TelemetryAIPlex)
}

func (o Options) effectiveOTLPProtocol(endpoint string) string {
	if p := strings.ToLower(strings.TrimSpace(o.TelemetryProtocol)); p != "" {
		return p
	}
	return otlpProtocol(endpoint)
}

// helperArgv is the credential helper as a command and arguments.
func (o Options) helperArgv() []string {
	if len(o.HelperArgv) > 0 {
		return o.HelperArgv
	}
	return o.aiplexAuth("print-token")
}

// aiplexAuth is `aiplex auth <command>` in the context the helper must use.
func (o Options) aiplexAuth(command string) []string {
	argv := []string{"aiplex"}
	if o.HelperCommand != "" {
		argv[0] = o.HelperCommand
	}
	if o.HelperContext != "" {
		argv = append(argv, "--context", o.HelperContext)
	}
	return append(argv, "auth", command)
}

// headersHelper is the command line that prints the headers of an MCP request
// as a JSON object, or "" when the MCP server reads $AIPLEX_TOKEN instead: a
// helper of the caller's own prints only a token, and a project's MCP file is
// shared with people who have other contexts.
func (o Options) headersHelper() string {
	if !o.TokenHelper || len(o.HelperArgv) > 0 || o.scope() == "project" {
		return ""
	}
	return harnessfragment.ShellCommand(o.aiplexAuth("print-headers"))
}

// helper is the helper as one shell command line, quoted for a POSIX shell.
func (o Options) helper() string { return harnessfragment.ShellCommand(o.helperArgv()) }

func (o Options) validate() error {
	if o.Home == "" {
		return fmt.Errorf("cannot find your home directory")
	}
	switch o.scope() {
	case "user":
	case "project":
		if o.Cwd == "" {
			return fmt.Errorf("--scope project needs a working directory")
		}
	default:
		return fmt.Errorf("--scope must be user or project, not %q", o.Scope)
	}
	if len(o.HelperArgv) > 0 && o.HelperContext != "" {
		return fmt.Errorf("HelperArgv and HelperContext are alternatives; name one")
	}
	if p := strings.ToLower(strings.TrimSpace(o.TelemetryProtocol)); p != "" {
		if p != "http" && p != "grpc" {
			return fmt.Errorf("--telemetry-protocol must be http or grpc, not %q", o.TelemetryProtocol)
		}
		if o.Telemetry == "" {
			return fmt.Errorf("--telemetry-protocol requires --with-telemetry")
		}
		if o.isTelemetryAIPlex() && p == "grpc" {
			return fmt.Errorf("AIPlex's OTLP receiver speaks HTTP only (--telemetry-protocol http)")
		}
	}
	if o.Telemetry != "" {
		u, err := url.Parse(o.Telemetry)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("--with-telemetry needs an http(s) OTLP endpoint URL, for example http://localhost:4317")
		}
	}
	return nil
}

func serverName(c *aiplex.AccessPointConnect) string { return "aiplex-" + c.AccessPointID }

func firstModel(c *aiplex.AccessPointConnect, protocols ...string) string {
	for _, m := range c.Models {
		for _, p := range m.Protocols {
			for _, want := range protocols {
				if p == want {
					return m.Name
				}
			}
		}
	}
	return ""
}

// otlpProtocol picks the OTLP transport from the endpoint: port 4317 is the
// conventional gRPC port, everything else is treated as OTLP over HTTP.
func otlpProtocol(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err == nil && u.Port() == "4317" {
		return "grpc"
	}
	return "http"
}

func tokenStep(client, accessPointID string) string {
	ap := accessPointID
	if ap == "" {
		ap = "<access-point>"
	}
	return "export " + TokenEnv + "=<your access token>   # in the shell that starts " + client + "; see `aiplex connect " + ap + "` for how to get one"
}

// editJSON merges into a JSON file with fn and returns the Change.
func editJSON(path string, fn func(root *harnessfragment.Object) error) (Change, error) {
	data, existed, mode, err := readFile(path)
	if err != nil {
		return Change{}, err
	}
	root, err := harnessfragment.ParseObject(data)
	if err != nil {
		return Change{}, fmt.Errorf("%s is not valid JSON (%v); fix or move it, nothing was changed", path, err)
	}
	if err := fn(root); err != nil {
		return Change{}, fmt.Errorf("%s: %w", path, err)
	}
	return Change{Path: path, Before: data, Existed: existed, After: root.Marshal(), Mode: mode}, nil
}

func claudeMCPEntry(mcpURL, headersHelper string) *harnessfragment.Object {
	if headersHelper != "" {
		return harnessfragment.Obj("type", "http", "url", mcpURL, "headersHelper", headersHelper)
	}
	return harnessfragment.Obj("type", "http", "url", mcpURL, "headers", harnessfragment.Obj("Authorization", "Bearer ${"+TokenEnv+"}"))
}

func setClaudeTelemetryEnv(env *harnessfragment.Object, o Options, p *Plan) {
	proto := "http/protobuf"
	if o.effectiveOTLPProtocol(o.Telemetry) == "grpc" {
		proto = "grpc"
	}
	env.Set("CLAUDE_CODE_ENABLE_TELEMETRY", "1")
	env.Set("OTEL_METRICS_EXPORTER", "otlp")
	env.Set("OTEL_LOGS_EXPORTER", "otlp")
	env.Set("OTEL_EXPORTER_OTLP_PROTOCOL", proto)
	env.Set("OTEL_EXPORTER_OTLP_ENDPOINT", o.Telemetry)
	env.Set("OTEL_LOG_TOOL_DETAILS", "1")
	env.Set("CLAUDE_CODE_PROPAGATE_TRACEPARENT", "1")
	env.Set("CLAUDE_CODE_ENHANCED_TELEMETRY_BETA", "1")
	if v, ok := env.Get("OTEL_LOG_USER_PROMPTS"); ok && v == "1" {
		p.Notes = append(p.Notes, "your settings already set OTEL_LOG_USER_PROMPTS=1, which exports prompt text; AIPlex left it alone, consider removing it")
	}
}

func sep2640SkillsNote(c *aiplex.AccessPointConnect, missingModelLabel string) string {
	if missingModelLabel != "" {
		if c.SkillsURL != "" {
			return fmt.Sprintf("this access point has no %s endpoint; only its MCP server (exposing SEP-2640 skills at %s; REST catalog at %s) is configured", missingModelLabel, c.MCPURL, c.SkillsURL)
		}
		return fmt.Sprintf("this access point has no %s endpoint; only its MCP server is configured", missingModelLabel)
	}
	if c.SkillsURL != "" && c.MCPURL != "" {
		return fmt.Sprintf("SEP-2640 skills for access point %s are exposed through the configured MCP server (%s; REST catalog at %s)", c.AccessPointID, c.MCPURL, c.SkillsURL)
	}
	return ""
}

func claudeCodePaths(o Options, claudeConfigDir string) (settingsPath, mcpPath string) {
	if o.scope() == "project" {
		return filepath.Join(o.Cwd, ".claude", "settings.local.json"), filepath.Join(o.Cwd, ".mcp.json")
	}
	if claudeConfigDir != "" {
		return filepath.Join(claudeConfigDir, "settings.json"), filepath.Join(claudeConfigDir, ".claude.json")
	}
	return filepath.Join(o.Home, ".claude", "settings.json"), filepath.Join(o.Home, ".claude.json")
}

func appendClaudeCodeSummary(c *aiplex.AccessPointConnect, o Options, base string, p *Plan) {
	if base == "" {
		p.Notes = append(p.Notes, sep2640SkillsNote(c, "Anthropic Messages"))
	} else if note := sep2640SkillsNote(c, ""); note != "" {
		p.Notes = append(p.Notes, note)
	}
	if o.Telemetry != "" && o.TelemetryAIPlex {
		// Claude Code's settings env holds literal values, so the export header
		// (which carries the token) is set in the shell, never in the file.
		p.Remaining = append(p.Remaining, "export OTEL_EXPORTER_OTLP_HEADERS=\"Authorization=Bearer $"+TokenEnv+"\"   # authenticates the telemetry export to AIPlex; settings.json cannot reference an environment variable, so the token is not written there")
		p.Notes = append(p.Notes, "AIPlex's OTLP receiver records api_request, api_error, skill_activated, plugin_installed, and plugin_loaded events with W3C traceparent correlation (OTEL_LOG_TOOL_DETAILS=1, CLAUDE_CODE_PROPAGATE_TRACEPARENT=1, CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1); prompts and LLM token metrics remain unrecorded")
	}
	if base == "" {
		p.Remaining = append(p.Remaining, tokenStep("claude", c.AccessPointID))
		return
	}
	if o.TokenHelper {
		note := "Claude Code runs `" + o.helper() + "` for its token; an ANTHROPIC_AUTH_TOKEN in your shell would take precedence over it"
		if o.HelperCommand == "" && len(o.HelperArgv) == 0 {
			note += "; `aiplex` must be on PATH for Claude Code"
		}
		p.Notes = append(p.Notes, note)
		if c.MCPURL != "" && o.headersHelper() == "" {
			p.Remaining = append(p.Remaining, tokenStep("claude", c.AccessPointID)+"   # still needed for the MCP server header")
		}
		return
	}
	p.Remaining = append(p.Remaining,
		"Claude Code reads the model credential from ANTHROPIC_AUTH_TOKEN, and settings files cannot reference an environment variable, so set it in the shell instead of a file: "+harnessfragment.CopyLine(harnessfragment.ClaudeCodeTokenEnv, TokenEnv)+"  (or rerun with --token-helper)",
		tokenStep("claude", c.AccessPointID))
}

// PlanClaudeCode plans the Claude Code configuration.
//
//	user:    ~/.claude/settings.json (env, apiKeyHelper) and ~/.claude.json (mcpServers),
//	         or $CLAUDE_CONFIG_DIR/settings.json and $CLAUDE_CONFIG_DIR/.claude.json when CLAUDE_CONFIG_DIR is set
//	project: ./.claude/settings.local.json and ./.mcp.json
func PlanClaudeCode(c *aiplex.AccessPointConnect, o Options) (*Plan, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	claudeConfigDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if claudeConfigDir != "" && !filepath.IsAbs(claudeConfigDir) {
		return nil, fmt.Errorf("CLAUDE_CONFIG_DIR must be an absolute path, got %q", claudeConfigDir)
	}
	base := c.BaseURLs["anthropic"]
	if base == "" && c.MCPURL == "" {
		return nil, fmt.Errorf("access point %s has no Anthropic Messages endpoint, which Claude Code needs; see `aiplex connect %s` for what it offers", c.AccessPointID, c.AccessPointID)
	}
	if base == "" {
		if o.Model != "" {
			return nil, fmt.Errorf("--model does not apply: access point %s has no Anthropic Messages endpoint", c.AccessPointID)
		}
		if o.TokenHelper {
			return nil, fmt.Errorf("--token-helper configures Claude Code's model apiKeyHelper, but access point %s has no Anthropic Messages endpoint; export %s for its MCP server instead", c.AccessPointID, TokenEnv)
		}
	}
	if o.Telemetry != "" && o.scope() == "project" {
		return nil, fmt.Errorf("Claude Code ignores OpenTelemetry export variables in project settings (they only apply from user or managed settings); use --scope user with --with-telemetry")
	}
	model := o.Model
	if model == "" && base != "" {
		model = firstModel(c, "anthropic-messages")
	}
	p := &Plan{Client: "claude-code"}
	settingsPath, mcpPath := claudeCodePaths(o, claudeConfigDir)

	if base != "" || o.Telemetry != "" {
		ch, err := editJSON(settingsPath, func(root *harnessfragment.Object) error {
			env, err := root.Child("env")
			if err != nil {
				return err
			}
			if base != "" {
				if _, has := env.Get("ANTHROPIC_API_KEY"); has {
					// Observed with Claude Code 2.1.322: it sends this as x-api-key
					// next to the AIPlex token, and the access point refuses a request
					// whose credentials differ (401 "conflicting credentials").
					conflict := "this settings file sets ANTHROPIC_API_KEY, which Claude Code would send to the access point as x-api-key beside your AIPlex token: the access point refuses that (conflicting credentials) and your provider key would reach AIPlex. AIPlex does not remove keys; delete it from env in this file, or use a separate Claude Code settings scope for AIPlex"
					p.Notes, p.Conflicts = append(p.Notes, conflict), append(p.Conflicts, conflict)
				}
				harnessfragment.SetClaudeCodeEnv(env, base, model)
			}
			if o.Telemetry != "" {
				setClaudeTelemetryEnv(env, o, p)
			}
			if o.TokenHelper && base != "" {
				harnessfragment.SetClaudeCodeHelper(root, o.helper())
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		p.Changes = append(p.Changes, ch)
	}

	if c.MCPURL != "" {
		ch, err := editJSON(mcpPath, func(root *harnessfragment.Object) error {
			servers, err := root.Child("mcpServers")
			if err != nil {
				return err
			}
			servers.Set(serverName(c), claudeMCPEntry(c.MCPURL, o.headersHelper()))
			return nil
		})
		if err != nil {
			return nil, err
		}
		p.Changes = append(p.Changes, ch)
		if o.scope() == "project" {
			p.Notes = append(p.Notes, "Claude Code asks you to approve a project .mcp.json server the first time it starts in this directory")
		} else if claudeConfigDir != "" {
			p.Notes = append(p.Notes, mcpPath+" is also written by Claude Code itself; run this while no Claude Code session is open so a running session does not overwrite the change")
		} else {
			p.Notes = append(p.Notes, "~/.claude.json is also written by Claude Code itself; run this while no Claude Code session is open so a running session does not overwrite the change")
		}
	}
	appendClaudeCodeSummary(c, o, base, p)
	return p, nil
}

// PlanGeminiCLI plans the Gemini CLI configuration:
//
//	user:    ~/.gemini/settings.json
//	project: ./.gemini/settings.json
//
// Gemini CLI has no settings key for the API base URL; that part is an
// environment variable and is reported as a remaining step.
func PlanGeminiCLI(c *aiplex.AccessPointConnect, o Options) (*Plan, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	if o.TokenHelper {
		return nil, fmt.Errorf("Gemini CLI has no credential helper setting, so --token-helper is not available for gemini-cli; for short-lived WIF tokens, run `aiplex auth token-proxy %s --listen %s` and set %s=http://%s/ap/%s", c.AccessPointID, DefaultTokenProxyAddr, harnessfragment.GeminiBaseURLEnv, DefaultTokenProxyAddr, c.AccessPointID)
	}
	p := &Plan{Client: "gemini-cli"}
	genaiBase := c.BaseURLs["genai"]
	if genaiBase == "" {
		genaiBase = c.BaseURLs["businessaicode"]
	}
	if genaiBase != "" {
		p.Preamble = append(p.Preamble, "Gemini model routing remains pending until the printed environment is applied to the client process. This selects API-key authentication; it does not preserve normal Google OAuth / Code Assist sign-in.")
		p.Remaining = append(p.Remaining,
			harnessfragment.ExportLine(harnessfragment.GeminiBaseURLEnv, genaiBase)+"   # Gemini CLI has no settings-file key for the base URL",
			harnessfragment.CopyLine(harnessfragment.GeminiKeyEnv, TokenEnv)+"   # sent as the API key; "+TokenEnv+" must hold your access token")
		if note := sep2640SkillsNote(c, ""); note != "" {
			p.Notes = append(p.Notes, note)
		}
	} else if c.MCPURL != "" && c.SkillsURL != "" {
		p.Notes = append(p.Notes, fmt.Sprintf("this access point has no Google GenAI endpoint, so Gemini CLI cannot use its models; only the MCP server (exposing SEP-2640 skills at %s; REST catalog at %s) is configured", c.MCPURL, c.SkillsURL))
	} else {
		p.Notes = append(p.Notes, "this access point has no Google GenAI endpoint, so Gemini CLI cannot use its models; only the MCP server is configured")
	}
	model := o.Model
	if model == "" {
		model = firstModel(c, "google-genai", "google-businessaicode")
	}
	if c.MCPURL == "" && o.Telemetry == "" && genaiBase == "" {
		return p, nil
	}
	path := geminiPath(o)
	ch, err := editJSON(path, func(root *harnessfragment.Object) error {
		if genaiBase != "" {
			if err := harnessfragment.SetGeminiCLIModel(root, model); err != nil {
				return err
			}
		}
		if c.MCPURL != "" {
			servers, err := root.Child("mcpServers")
			if err != nil {
				return err
			}
			servers.Set(serverName(c), harnessfragment.Obj("httpUrl", c.MCPURL, "headers", harnessfragment.Obj("Authorization", "Bearer ${"+TokenEnv+"}")))
		}
		if o.Telemetry != "" {
			t, err := root.Child("telemetry")
			if err != nil {
				return err
			}
			t.Set("enabled", true)
			t.Set("otlpEndpoint", o.Telemetry)
			t.Set("otlpProtocol", o.effectiveOTLPProtocol(o.Telemetry))
			t.Set("logPrompts", false)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	p.Changes = append(p.Changes, ch)
	p.Remaining = append(p.Remaining, tokenStep("gemini", c.AccessPointID))
	if genaiBase != "" {
		p.Remaining = append(p.Remaining, "After applying the environment, restart Gemini CLI and match an authorized model request to a managed AIPlex usage record. MCP connectivity and reported telemetry do not verify model routing; enforce and test direct-provider egress restrictions separately.")
	}
	if o.Telemetry != "" && o.TelemetryAIPlex {
		p.Remaining = append(p.Remaining, "export GEMINI_TELEMETRY_OTLP_HEADERS=\"Authorization=Bearer $"+TokenEnv+"\"   # authenticates the telemetry export to AIPlex; not written to settings.json so the token never lands in a file")
		p.Notes = append(p.Notes, "AIPlex's OTLP receiver records gemini_cli.api_response and api_error log events as source=reported usage; whether Gemini CLI appends /v1/logs to the endpoint has not been validated")
	}
	return p, nil
}

// PlanAntigravity plans Antigravity's MCP configuration only:
//
//	user:    ~/.gemini/config/mcp_config.json
//	project: ./.agents/mcp_config.json
//
// Both paths are from https://antigravity.google/docs/mcp (read 2026-11-10) and
// the user path was observed: `agy mcp add` (Antigravity CLI 1.5.4, Linux)
// created ~/.gemini/config/mcp_config.json with serverUrl and headers.
// The same CLI sent "Bearer ${AIPLEX_TOKEN}" to the MCP server literally, so
// Antigravity does not expand environment variables in headers and the
// access point's own MCP endpoint cannot be written without putting a token in
// the file. The file gets the secret-free stdio server `aiplex mcp serve`
// instead, and the endpoint is left as a manual step. Model and gateway
// settings stay print-only.
func PlanAntigravity(c *aiplex.AccessPointConnect, o Options) (*Plan, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	if o.TokenHelper || o.Telemetry != "" {
		return nil, fmt.Errorf("--token-helper and --with-telemetry do not apply to antigravity: only its MCP server list is written; for short-lived WIF tokens on model traffic, run `aiplex auth token-proxy %s --listen %s`", c.AccessPointID, DefaultTokenProxyAddr)
	}
	path := antigravityPath(o)
	ch, err := editJSON(path, func(root *harnessfragment.Object) error {
		servers, err := root.Child("mcpServers")
		if err != nil {
			return err
		}
		servers.Set("aiplex", harnessfragment.Obj("command", "aiplex", "args", []any{"mcp", "serve"}))
		return nil
	})
	if err != nil {
		return nil, err
	}
	p := &Plan{Client: "antigravity", Changes: []Change{ch}, Preamble: []string{"MCP-only configuration: this write does not change Antigravity model routing, Google sign-in, or network enforcement."}}
	p.Notes = append(p.Notes, "plans the stdio server `aiplex mcp serve` (read-only tools, uses your aiplex login); `aiplex` must be on the PATH of Antigravity. Whether the IDE or App loads this file was not observed; the CLI listed it")
	if c.MCPURL != "" {
		p.Remaining = append(p.Remaining, "the access point's MCP endpoint needs a bearer token header and Antigravity does not expand environment variables in mcp_config.json, so AIPlex does not write it. To add it yourself (the token will then be stored in that file): agy mcp add --header \"Authorization: Bearer $"+TokenEnv+"\" "+serverName(c)+" "+c.MCPURL)
	}
	if note := sep2640SkillsNote(c, ""); note != "" {
		p.Notes = append(p.Notes, note)
	}
	u := c.BaseURLs["genai"]
	if u == "" {
		u = c.BaseURLs["businessaicode"]
	}
	if u != "" {
		p.Remaining = append(p.Remaining, "model traffic: Antigravity's gateway and model settings are not written (see `aiplex connect "+c.AccessPointID+" --client antigravity` for the print-only fragment; for short-lived WIF tokens, run `aiplex auth token-proxy "+c.AccessPointID+" --listen "+DefaultTokenProxyAddr+"` and set gateway.url to http://"+DefaultTokenProxyAddr+"/ap/"+c.AccessPointID+")")
		p.Remaining = append(p.Remaining, harnessfragment.AntigravityGatewayVoiceWarning)
		p.Remaining = append(p.Remaining, "Choose the authentication path explicitly: Enterprise Gateway replaces normal Google sign-in. To retain Google sign-in, use a separately qualified corporate proxy/trust and egress policy; no native BAIC endpoint override is configured here. A gateway key or token proxy also does not supply an IAP credential.")
	} else if c.SkillsURL != "" {
		p.Notes = append(p.Notes, "this access point exposes skills/MCP only and has no Google GenAI or Business AI Code model endpoint")
	}
	p.Remaining = append(p.Remaining, "Verify the actual model path after applying any separate gateway configuration: restart the client, make an authorized model request, and match managed AIPlex usage. `agy mcp list` proves only the MCP entry; it does not prove model interception, inspection, or bypass prevention.")
	return p, nil
}

func writeCodexTelemetry(t *strings.Builder, o Options, p *Plan) {
	endpoint := o.Telemetry
	switch {
	case o.TelemetryAIPlex:
		// Codex posts to the endpoint exactly as given, so name the logs
		// and metrics routes; headers refer to the token by environment variable.
		base := strings.TrimRight(endpoint, "/")
		endpoint = base + "/v1/logs"
		metricsEndpoint := base + "/v1/metrics"
		t.WriteString("\n[otel]\nlog_user_prompt = false\n")
		t.WriteString("exporter = { otlp-http = { endpoint = " + tomlString(endpoint) + ", protocol = \"binary\", headers = { \"Authorization\" = " + tomlString("Bearer ${"+TokenEnv+"}") + " } } }\n")
		t.WriteString("metrics_exporter = { otlp-http = { endpoint = " + tomlString(metricsEndpoint) + ", protocol = \"binary\", headers = { \"Authorization\" = " + tomlString("Bearer ${"+TokenEnv+"}") + " } } }\n")
		p.Notes = append(p.Notes, "AIPlex records Codex's response.completed event and Delta codex.skill.injected metric as source=reported usage (set OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE=delta in your shell if needed). The export header refers to ${"+TokenEnv+"}, Codex's documented placeholder form for header values; that has not been validated against a live Codex, and the token is not written to the file")
	case o.effectiveOTLPProtocol(endpoint) == "grpc":
		t.WriteString("\n[otel]\nlog_user_prompt = false\n")
		t.WriteString("exporter = { otlp-grpc = { endpoint = " + tomlString(endpoint) + " } }\n")
		t.WriteString("metrics_exporter = { otlp-grpc = { endpoint = " + tomlString(endpoint) + " } }\n")
	default:
		logsEndpoint := endpoint
		metricsEndpoint := ""
		if u, err := url.Parse(endpoint); err == nil {
			switch {
			case u.Path == "" || u.Path == "/":
				base := strings.TrimRight(endpoint, "/")
				logsEndpoint = base + "/v1/logs"
				metricsEndpoint = base + "/v1/metrics"
			case strings.HasSuffix(u.Path, "/v1/logs"):
				metricsEndpoint = strings.TrimSuffix(endpoint, "/v1/logs") + "/v1/metrics"
			}
		}
		t.WriteString("\n[otel]\nlog_user_prompt = false\n")
		t.WriteString("exporter = { otlp-http = { endpoint = " + tomlString(logsEndpoint) + ", protocol = \"binary\" } }\n")
		if metricsEndpoint != "" {
			t.WriteString("metrics_exporter = { otlp-http = { endpoint = " + tomlString(metricsEndpoint) + ", protocol = \"binary\" } }\n")
		}
	}
	p.Notes = append(p.Notes, "Codex exports log events and skill metrics through [otel]; prompts stay redacted (log_user_prompt = false)")
}

// PlanCodex plans ~/.codex/config.toml (or $CODEX_HOME/config.toml).
func PlanCodex(c *aiplex.AccessPointConnect, o Options) (*Plan, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	if o.scope() == "project" {
		return nil, fmt.Errorf("Codex ignores model providers and OpenTelemetry settings in a project .codex/config.toml; use --scope user")
	}
	base := c.BaseURLs["openai"]
	if base == "" && c.MCPURL == "" {
		return nil, fmt.Errorf("access point %s has no OpenAI-compatible endpoint, which Codex needs; see `aiplex connect %s`", c.AccessPointID, c.AccessPointID)
	}
	if base == "" {
		if o.Model != "" {
			return nil, fmt.Errorf("--model does not apply: access point %s has no OpenAI-compatible endpoint", c.AccessPointID)
		}
		if o.TokenHelper {
			return nil, fmt.Errorf("--token-helper configures Codex's model provider auth command, but access point %s has no OpenAI-compatible endpoint; export %s for its MCP server instead", c.AccessPointID, TokenEnv)
		}
	}

	p := &Plan{Client: "codex"}
	path := codexPath(o)

	var (
		top      string
		ownedTop []string
		owned    [][]string
		t        strings.Builder
	)
	if base != "" {
		model := o.Model
		if model == "" {
			model = firstModel(c, "openai-responses")
		}
		if model == "" {
			return nil, fmt.Errorf("access point %s offers no model on the OpenAI Responses API, which Codex requires; pass --model to choose one anyway", c.AccessPointID)
		}
		config := harnessfragment.CodexGateway{Model: model, Name: "AIPlex access point " + c.AccessPointID, BaseURL: base}
		if o.TokenHelper {
			fields := o.helperArgv()
			config.Helper = &harnessfragment.CodexTokenHelper{Command: fields[0], Args: fields[1:]}
		} else {
			config.CredentialEnv = TokenEnv
		}
		modelFragment, err := harnessfragment.RenderCodexGateway(config)
		if err != nil {
			return nil, err
		}
		top = modelFragment.Top
		ownedTop = modelFragment.OwnedTop
		owned = modelFragment.OwnedTables
		t.WriteString(modelFragment.Tables)
	}
	if c.MCPURL != "" {
		if t.Len() > 0 {
			t.WriteString("\n")
		}
		t.WriteString("[mcp_servers." + tomlKey(serverName(c)) + "]\n")
		t.WriteString("url = " + tomlString(c.MCPURL) + "\n")
		if helper := o.headersHelper(); helper != "" {
			t.WriteString("http_headers_helper = " + tomlString(helper) + "\n")
		} else {
			t.WriteString("bearer_token_env_var = " + tomlString(TokenEnv) + "\n")
		}
		owned = append(owned, []string{"mcp_servers", serverName(c)})
	}
	if o.Telemetry != "" {
		writeCodexTelemetry(&t, o, p)
		owned = append(owned, []string{"otel"})
	}

	data, existed, mode, err := readFile(path)
	if err != nil {
		return nil, err
	}
	after, err := MergeTOML(string(data), top, t.String(), ownedTop, owned)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	p.Changes = append(p.Changes, Change{Path: path, Before: data, Existed: existed, After: []byte(after), Mode: mode})
	if base == "" {
		p.Notes = append(p.Notes, sep2640SkillsNote(c, "OpenAI-compatible"))
		p.Notes = append(p.Notes, "Codex's TOML is edited as a delimited AIPlex table block so your existing model, provider, comments, and other keys are untouched")
	} else {
		p.Notes = append(p.Notes, "Codex's TOML is edited as two delimited AIPlex blocks so your comments and other keys are untouched; an existing top-level model or model_provider line is commented out, not deleted")
		if note := sep2640SkillsNote(c, ""); note != "" {
			p.Notes = append(p.Notes, note)
		}
	}
	if base != "" && o.TokenHelper {
		note := "Codex runs `" + o.helper() + "` for its token"
		if o.HelperCommand == "" && len(o.HelperArgv) == 0 {
			note += "; `aiplex` must be on PATH for Codex"
		}
		p.Notes = append(p.Notes, note)
		if c.MCPURL != "" && o.headersHelper() == "" {
			p.Remaining = append(p.Remaining, tokenStep("codex", c.AccessPointID)+"   # still needed for the MCP server")
		}
	} else {
		p.Remaining = append(p.Remaining, tokenStep("codex", c.AccessPointID))
	}
	return p, nil
}
