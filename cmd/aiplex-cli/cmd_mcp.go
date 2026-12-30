package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/mcpdiscover"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// mcpCmd is the guided path for MCP tool connections: add one with flags,
// list, inspect, test it through the gateway and delete it.
func mcpCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Connect MCP tool servers and test them through the gateway",
		Long: `An MCP tool connection pins one MCP server URL, the credential the gateway
uses to call it (a secret reference, never a value) and which of its tools
callers may use. Expose it to callers by adding it to an access point:

  aiplex mcp connections add search --url https://mcp.example.com/mcp --auth bearer --secret-ref search-token
  aiplex mcp connections test search
  aiplex access-points create team --tool search --allow-groups eng`,
		Example: `  aiplex mcp connections list
  aiplex mcp connections add docs --url http://127.0.0.1:3000/mcp`,
	}
	cmd.AddCommand(mcpConnectionsCmd(), mcpRegistryCmd(), mcpAnvilCmd(), mcpServeCmd(), mcpCodeCmd(), mcpSDKCmd(), mcpTaskCmd())
	return cmd
}

func mcpConnectionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "connections",
		Aliases:     []string{"connection", "conn"},
		Short:       "Add, list, inspect, test and delete MCP tool connections",
		Annotations: map[string]string{"kind": "tool connection"},
		Example: `  aiplex mcp connections list
  aiplex mcp connections test local-tools`,
	}
	cmd.AddCommand(mcpConnListCmd(), mcpConnGetCmd(), mcpConnAddCmd(), mcpConnDeleteCmd(), mcpConnTestCmd(), mcpConnCallCmd(), mcpConnRulesCmd(), mcpConnSchemaCmd(), mcpConnAcceptSchemaCmd())
	registerLister("mcp connections", func(ctx context.Context, c *aiplex.Client) ([]string, error) {
		return resourceIDs(ctx, c, aiplex.ToolConnections)
	})
	return cmd
}

func resourceIDs(ctx context.Context, c *aiplex.Client, kind aiplex.ResourceKind) ([]string, error) {
	list, err := c.ListResources(ctx, kind)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(list))
	for _, r := range list {
		ids = append(ids, r.ID)
	}
	return ids, nil
}

// toolConnView is the part of a tool-connection spec the guided commands show.
type toolConnView struct {
	ID          string `json:"id"`
	ResourceURL string `json:"resource_url"`
	Execution   struct {
		Endpoint       string   `json:"endpoint"`
		CredentialMode string   `json:"credential_mode"`
		AllowedTools   []string `json:"allowed_tools"`
		Mode           string   `json:"mode"`
	} `json:"execution"`
	Auth  *aiplex.ToolAuth   `json:"auth"`
	Tools *aiplex.ToolPolicy `json:"tools"`
}

func decodeToolConnView(r resources.Record) toolConnView {
	var v toolConnView
	_ = json.Unmarshal(r.Spec, &v)
	if v.ID == "" {
		v.ID = r.ID
	}
	return v
}

func (v toolConnView) url() string {
	if v.Execution.Endpoint != "" {
		return v.Execution.Endpoint
	}
	return v.ResourceURL
}

func (v toolConnView) authLabel() string {
	if v.Auth == nil || v.Auth.Type == "" {
		if v.Execution.CredentialMode == aiplex.ToolCredentialDelegatedOAuth {
			return "oauth_user"
		}
		return "none"
	}
	if v.Auth.SecretRef != "" {
		return v.Auth.Type + " (" + v.Auth.SecretRef + ")"
	}
	if v.Auth.ClientSecretRef != "" {
		return v.Auth.Type + " (" + v.Auth.ClientSecretRef + ")"
	}
	return v.Auth.Type
}

func mcpConnListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List MCP tool connections",
		Example: "  aiplex mcp connections list\n  aiplex mcp connections list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			list, err := newClient().ListResources(cmd.Context(), aiplex.ToolConnections)
			if err != nil {
				return fmt.Errorf("list tool connections: %w", err)
			}
			if list == nil {
				list = []resources.Record{}
			}
			if spStructured(cmd, list) {
				return nil
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No tool connections. Add one with: aiplex mcp connections add <id> --url <mcp-url>")
				return nil
			}
			t := newTable(keyCol("ID"), idCol("URL"), col("AUTH"), col("TOOLS"), wideCol("MODE"), wideCol("REVISION"))
			for _, r := range list {
				v := decodeToolConnView(r)
				t.add(r.ID, v.url(), v.authLabel(), toolCountCell(v), v.Execution.Mode, fmt.Sprint(r.Revision))
			}
			t.render(cmd.OutOrStdout())
			return nil
		},
	}
}

func toolCountCell(v toolConnView) string {
	n := len(v.Execution.AllowedTools)
	s := fmt.Sprintf("%d", n)
	if v.Tools != nil && (len(v.Tools.Deny) > 0 || len(v.Tools.Allow) > 0 || v.Tools.ReadOnly || len(v.Tools.Rules) > 0) {
		s += " (policy)"
	}
	return s
}

func mcpConnGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show one MCP tool connection",
		Example: "  aiplex mcp connections get local-tools\n  aiplex mcp connections get local-tools -o yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := newClient().GetResource(cmd.Context(), aiplex.ToolConnections, args[0])
			if err != nil {
				return fmt.Errorf("get tool connection: %w", err)
			}
			if spStructured(cmd, r) {
				return nil
			}
			v := decodeToolConnView(*r)
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Tool connection %s (revision %d)\n", r.ID, r.Revision)
			fmt.Fprintf(out, "  URL:      %s\n", v.url())
			fmt.Fprintf(out, "  Auth:     %s\n", v.authLabel())
			fmt.Fprintf(out, "  Tools:    %s\n", spJoin(v.Execution.AllowedTools))
			if v.Tools != nil {
				if len(v.Tools.Allow) > 0 {
					fmt.Fprintf(out, "  Allow:    %s\n", strings.Join(v.Tools.Allow, ","))
				}
				if len(v.Tools.Deny) > 0 {
					fmt.Fprintf(out, "  Deny:     %s\n", strings.Join(v.Tools.Deny, ","))
				}
				if v.Tools.ReadOnly {
					fmt.Fprintln(out, "  Read-only tools only")
				}
				if len(v.Tools.Rules) > 0 {
					fmt.Fprintf(out, "  Rules:    %d, evaluated in order (aiplex mcp connections rules list %s)\n", len(v.Tools.Rules), r.ID)
					for _, rule := range v.Tools.Rules {
						fmt.Fprintf(out, "    %-5s %s: %s\n", rule.Effect, rule.ID, truncateRule(rule.When, 80))
					}
				}
			}
			fmt.Fprintf(out, "Next: aiplex mcp connections test %s\n", r.ID)
			return nil
		},
	}
}

type mcpAddFlags struct {
	file, url, auth, secretRef, headerName, authIn, prefix, username string
	tokenEndpoint, clientID, clientSecretRef, clientAuthMethod       string
	scopes, tools, allow, deny                                       []string
	readOnly, noTest, update                                         bool
	mode, protocolVersion                                            string
}

func mcpConnAddCmd() *cobra.Command {
	var f mcpAddFlags
	cmd := &cobra.Command{
		Use:     "create <id> --url <mcp-url> [--auth none|api-key|bearer|basic|oauth-client-credentials]",
		Aliases: []string{"add"},
		Short:   "Add an MCP tool connection from flags (or -f for a full spec)",
		Long: `Adds a tool connection that the gateway uses to call one MCP server.

Credentials are secret REFERENCES (--secret-ref, --client-secret-ref): names in
the tenant secret namespace, never secret values. With aiplex dev, a reference
NAME resolves from the environment variable AIPLEX_TOOL_SECRET_<NAME> of the
local API process.

--tools lists the tools callers may use. Without it, the tools are discovered
by calling tools/list on the server from this machine (only for --auth none;
pass --tools for a server that needs a credential).

After the connection is written, a tools/list is sent through the gateway to
check it works (skip with --no-test). With --update an existing connection is
replaced (the revision is read for you); without it the id must be new.`,
		Example: `  aiplex mcp connections add docs --url http://127.0.0.1:3000/mcp
  aiplex mcp connections add search --url https://mcp.example.com/mcp --auth bearer --secret-ref search-token --tools search,fetch
  aiplex mcp connections add crm --url https://crm.example.com/mcp --auth api-key --header-name X-Api-Key --secret-ref crm-key --tools lookup
  aiplex mcp connections add files --url https://files.example.com/mcp --auth oauth-client-credentials --token-endpoint https://idp.example.com/oauth2/token --client-id svc-files --client-secret-ref files-secret --scope files.read --tools list_files
  aiplex mcp connections add search -f search.yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runMCPAdd(cmd, args[0], f)
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&f.file, "file", "f", "", "Full tool-connection specification (JSON or YAML; '-' for stdin) instead of flags")
	fl.StringVar(&f.url, "url", "", "MCP server URL (streamable HTTP endpoint, e.g. https://host/mcp)")
	fl.StringVar(&f.auth, "auth", "none", "How the gateway authenticates to the server: none, api-key, bearer, basic or oauth-client-credentials")
	fl.StringVar(&f.secretRef, "secret-ref", "", "Secret REFERENCE name holding the API key, bearer token or password (never the value)")
	fl.StringVar(&f.headerName, "header-name", "X-Api-Key", "api-key: header (or query parameter) that carries the key")
	fl.StringVar(&f.authIn, "auth-in", "header", "api-key: header or query")
	fl.StringVar(&f.prefix, "auth-prefix", "", "api-key: scheme written before the key, e.g. Token")
	fl.StringVar(&f.username, "username", "", "basic: username")
	fl.StringVar(&f.tokenEndpoint, "token-endpoint", "", "oauth-client-credentials: token endpoint URL")
	fl.StringVar(&f.clientID, "client-id", "", "oauth-client-credentials: client ID")
	fl.StringVar(&f.clientSecretRef, "client-secret-ref", "", "oauth-client-credentials: client secret REFERENCE name")
	fl.StringVar(&f.clientAuthMethod, "client-auth-method", "client_secret_basic", "oauth-client-credentials: client_secret_basic or client_secret_post")
	fl.StringSliceVar(&f.scopes, "scope", nil, "oauth-client-credentials: scope to request (repeatable)")
	fl.StringSliceVar(&f.tools, "tools", nil, "Tools callers may use (comma separated); default: discovered from the server")
	fl.StringSliceVar(&f.allow, "allow", nil, "Tools policy: only these tools or prefixes ending in '*'")
	fl.StringSliceVar(&f.deny, "deny", nil, "Tools policy: never these tools or prefixes ending in '*'")
	fl.BoolVar(&f.readOnly, "read-only", false, "Tools policy: only tools annotated readOnlyHint=true")
	fl.StringVar(&f.mode, "mode", "streamable-http", "Server transport: streamable-http, json or isolated-session (one MCP handshake per operation)")
	fl.StringVar(&f.protocolVersion, "protocol-version", "2025-06-18", "MCP protocol version to send")
	fl.BoolVar(&f.noTest, "no-test", false, "Do not run tools/list through the gateway after writing")
	fl.BoolVar(&f.update, "update", false, "Replace the whole connection at its current revision if it exists; fields you omit are removed")
	return cmd
}

func normalizeAuthType(v string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(v)), "-", "_")
}

func runMCPAdd(cmd *cobra.Command, id string, f mcpAddFlags) error {
	out := cmd.OutOrStdout()
	var spec json.RawMessage
	if f.file != "" {
		for _, name := range []string{"url", "auth", "secret-ref", "tools", "token-endpoint", "client-id", "client-secret-ref"} {
			if cmd.Flags().Changed(name) {
				return usageError("--" + name + " cannot be combined with -f; put it in the file")
			}
		}
		raw, err := spReadSpec(f.file, cmd.InOrStdin())
		if err != nil {
			return err
		}
		rf, err := spSplitRecord(raw)
		if err != nil {
			return usageError("invalid tool connection file: " + err.Error())
		}
		if rf.record && rf.id != "" && rf.id != id {
			return usageError(fmt.Sprintf("record id %q in file does not match argument %q", rf.id, id))
		}
		spec = rf.spec
	} else {
		built, err := buildToolConnectionSpec(cmd.Context(), id, f, out)
		if err != nil {
			return err
		}
		spec = built
	}
	c := newClient()
	var expected uint64
	existing, err := c.GetResource(cmd.Context(), aiplex.ToolConnections, id)
	switch {
	case err == nil:
		if !f.update {
			return newCLIError(exitConflict, fmt.Sprintf("tool connection %q already exists (revision %d)", id, existing.Revision),
				"Replace the whole connection with: aiplex mcp connections add "+id+" ... --update (fields you omit are removed)",
				"Or change only its credential or tools policy with: aiplex tools set-auth "+id)
		}
		expected = existing.Revision
	case spIsNotFound(err):
	default:
		return fmt.Errorf("read tool connection: %w", err)
	}
	saved, err := c.PutResource(cmd.Context(), aiplex.ToolConnections, id, spec, expected)
	if err != nil {
		return fmt.Errorf("write tool connection %s: %w", id, err)
	}
	if spStructured(cmd, saved) {
		return nil
	}
	verb := "Added"
	if expected > 0 {
		verb = "Replaced"
	}
	fmt.Fprintf(out, "%s tool connection %s (revision %d).\n", verb, id, saved.Revision)
	if !f.noTest {
		fmt.Fprintln(out)
		if err := printConnectionTools(cmd.Context(), out, c, id); err != nil {
			fmt.Fprintln(out, "  The connection was saved, but the check through the gateway failed.")
			return err
		}
	}
	fmt.Fprintf(out, "\nNext: expose it to callers on an access point:\n  aiplex access-points create <id> --tool %s --allow-users <email>\n", id)
	return nil
}

func buildToolConnectionSpec(ctx context.Context, id string, f mcpAddFlags, out io.Writer) (json.RawMessage, error) {
	if f.url == "" {
		return nil, usageError("--url is required (the MCP server's streamable HTTP endpoint)", "Example: aiplex mcp connections add "+id+" --url https://mcp.example.com/mcp")
	}
	u, err := url.Parse(f.url)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, usageError(fmt.Sprintf("--url %q is not an http(s) URL", f.url))
	}
	mode := map[string]string{"streamable-http": "stateless-streamable-http", "json": "stateless-json", "isolated-session": "isolated-session"}[f.mode]
	if mode == "" {
		return nil, usageError(fmt.Sprintf("--mode %q is not a transport", f.mode), "Use streamable-http (default), json or isolated-session")
	}
	if f.mode == "isolated-session" && (f.protocolVersion != "2025-06-18" || len(nonEmpty(f.tools)) == 0) {
		return nil, usageError("isolated-session requires --tools with exact names and --protocol-version 2025-06-18")
	}
	auth := map[string]any{}
	switch normalizeAuthType(f.auth) {
	case "none", "":
		auth["type"] = aiplex.ToolAuthNone
	case "api_key", "apikey":
		if f.secretRef == "" {
			return nil, usageError("--auth api-key needs --secret-ref NAME (the secret reference holding the key)")
		}
		auth = map[string]any{"type": aiplex.ToolAuthAPIKey, "in": f.authIn, "name": f.headerName, "secret_ref": f.secretRef}
		if f.prefix != "" {
			auth["prefix"] = f.prefix
		}
	case "bearer":
		if f.secretRef == "" {
			return nil, usageError("--auth bearer needs --secret-ref NAME (the secret reference holding the token)")
		}
		auth = map[string]any{"type": aiplex.ToolAuthBearer, "secret_ref": f.secretRef}
	case "basic":
		if f.secretRef == "" || f.username == "" {
			return nil, usageError("--auth basic needs --username and --secret-ref NAME (the secret reference holding the password)")
		}
		auth = map[string]any{"type": aiplex.ToolAuthBasic, "username": f.username, "secret_ref": f.secretRef}
	case "oauth_client_credentials", "client_credentials":
		if f.tokenEndpoint == "" || f.clientID == "" || f.clientSecretRef == "" {
			return nil, usageError("--auth oauth-client-credentials needs --token-endpoint, --client-id and --client-secret-ref")
		}
		auth = map[string]any{"type": aiplex.ToolAuthOAuthClientCredentials, "token_endpoint": f.tokenEndpoint, "client_id": f.clientID, "client_secret_ref": f.clientSecretRef, "client_auth_method": f.clientAuthMethod}
		if len(f.scopes) > 0 {
			auth["scopes"] = f.scopes
		}
	default:
		return nil, usageError(fmt.Sprintf("--auth %q is not supported here", f.auth),
			"Use none, api-key, bearer, basic or oauth-client-credentials",
			"For other types (oauth_user, token_exchange, google_id_token) write the spec and use -f; see: aiplex tools auth-types")
	}
	for _, ref := range []string{f.secretRef, f.clientSecretRef} {
		if ref != "" && !aiplex.ValidToolSecretRef(ref) {
			return nil, usageError("--secret-ref and --client-secret-ref take a secret reference NAME (letters, digits, '-' or '_'), never a secret value")
		}
	}
	tools := nonEmpty(f.tools)
	if len(tools) == 0 {
		if auth["type"] != aiplex.ToolAuthNone {
			return nil, usageError("--tools is required for a server that needs a credential (the CLI does not hold the secret, so it cannot list the tools itself)",
				"Example: --tools search,fetch")
		}
		dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		discovered, err := discoverMCPTools(dctx, f.url, f.protocolVersion)
		cancel()
		if err != nil {
			return nil, newCLIError(exitError, "could not list the tools of "+f.url+": "+err.Error(),
				"Check the URL answers MCP (POST initialize, then tools/list), or pass --tools explicitly.")
		}
		if len(discovered) == 0 {
			return nil, newCLIError(exitError, f.url+" lists no tools", "Pass --tools explicitly if the server registers tools later.")
		}
		tools = discovered
		fmt.Fprintf(out, "Discovered %d tools at %s: %s\n", len(tools), f.url, strings.Join(tools, ", "))
	}
	spec := map[string]any{
		"id": id, "resource_url": f.url,
		"execution": map[string]any{"id": id, "endpoint": f.url, "credential_mode": aiplex.ToolCredentialConnectionAuth, "allowed_tools": tools, "protocol_version": f.protocolVersion, "mode": mode},
		"auth":      auth,
	}
	if len(f.allow) > 0 || len(f.deny) > 0 || f.readOnly {
		policy := map[string]any{}
		if a := nonEmpty(f.allow); len(a) > 0 {
			policy["allow"] = a
		}
		if d := nonEmpty(f.deny); len(d) > 0 {
			policy["deny"] = d
		}
		if f.readOnly {
			policy["read_only"] = true
		}
		spec["tools"] = policy
	}
	raw, err := json.Marshal(spec)
	return raw, err
}

// discoverMCPTools lists the tools of an MCP server directly (no credential)
// through the shared SDK-based client.
func discoverMCPTools(ctx context.Context, endpoint, version string) ([]string, error) {
	return discoverMCPToolsWith(ctx, endpoint, version, false)
}

// discoverMCPToolsWith is discoverMCPTools; noRedirect refuses to follow a
// redirect, for URLs that came from untrusted content.
func discoverMCPToolsWith(ctx context.Context, endpoint, version string, noRedirect bool) ([]string, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	if noRedirect {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	tools, err := mcpdiscover.ListTools(ctx, client, endpoint, mcpdiscover.Options{ProtocolVersion: version})
	if err != nil {
		if errors.Is(err, mcpdiscover.ErrCredentialRequired) {
			return nil, fmt.Errorf("the server requires a credential; pass --tools and --auth")
		}
		return nil, err
	}
	return mcpdiscover.Names(tools), nil
}

func withOptionalTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc, error) {
	if timeout < 0 {
		return nil, nil, usageError("--timeout cannot be negative")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout > 0 {
		c, cancel := context.WithTimeout(ctx, timeout)
		return c, cancel, nil
	}
	return ctx, func() {}, nil
}

func parseToolCallArgs(argsJSON, argsFile string, stdin io.Reader) (json.RawMessage, error) {
	if argsJSON != "" && argsFile != "" {
		return nil, usageError("--args and --args-file cannot be combined")
	}
	if argsFile != "" {
		raw, err := spReadSpec(argsFile, stdin)
		if err != nil {
			return nil, usageError(err.Error())
		}
		argsJSON = string(raw)
	}
	if argsJSON == "" {
		return nil, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(argsJSON), &object); err != nil || object == nil {
		return nil, usageError("the tool arguments must be a JSON object", `Example: --args '{"text":"hi"}'`)
	}
	return json.RawMessage(argsJSON), nil
}

func mcpConnTestCmd() *cobra.Command {
	var timeout time.Duration
	var clientRequestID string
	cmd := &cobra.Command{
		Use:   "test <id>",
		Short: "Send a real tools/list through the gateway and print the tools",
		Long: `Calls tools/list on the connection's server through the gateway, with the
connection's credential and tools policy applied, and prints the tools callers
can see. A failure here is what a client would hit.`,
		Example: "  aiplex mcp connections test local-tools\n  aiplex mcp connections test local-tools --timeout 30s -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, err := withOptionalTimeout(cmd.Context(), timeout)
			if err != nil {
				return err
			}
			defer cancel()
			opts := &aiplex.ToolCallOptions{ClientRequestID: clientRequestID}
			c := newClient()
			if machineOutput() {
				tools, err := c.ListConnectionToolsWithOptions(ctx, args[0], opts)
				if err != nil {
					return explainToolTest(args[0], err)
				}
				spStructured(cmd, tools)
				return nil
			}
			return printConnectionToolsWithOptions(ctx, cmd.OutOrStdout(), c, args[0], opts)
		},
	}
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "Cancel the tools/list request after this duration (0 waits until the server answers or the context ends)")
	cmd.Flags().StringVar(&clientRequestID, "client-request-id", "", "Client correlation ID sent in X-Client-Request-Id and X-Request-Id (generated when omitted)")
	return cmd
}

func mcpConnCallCmd() *cobra.Command {
	var argsJSON, argsFile, clientRequestID string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "call <id> <tool> [--args JSON | --args-file <file>|-]",
		Short: "Call one tool through the gateway and print the result",
		Long: `Sends one tools/call through the gateway with the connection's credential and
policy rules applied, and the caller's mcp:tools:<tool> grant checked, exactly
as a client's call would be. Text content prints as text; other content prints
as its type. -o json prints the raw result.

Arguments are a JSON (or YAML) object from --args, or from --args-file (use -
for stdin). A policy denial exits 3 and names the rule. A tool that ran and
reported a failure prints its text and exits 1, as does a tool server error.

Calls are real: a tool with side effects runs. Bound long-running calls with
--timeout; the client imposes no hidden 30-second timeout of its own.`,
		Example: `  aiplex mcp connections call local-tools echo --args '{"text":"hi"}'
  aiplex mcp connections call search query --args-file query.json --timeout 2m -o json
  echo '{"a":1,"b":2}' | aiplex mcp connections call local-tools add --args-file -`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, tool := args[0], args[1]
			if err := aiplex.ValidateToolConnectionID(id); err != nil {
				return usageError(fmt.Sprintf("%q is not a valid connection ID", id))
			}
			ctx, cancel, err := withOptionalTimeout(cmd.Context(), timeout)
			if err != nil {
				return err
			}
			defer cancel()
			arguments, err := parseToolCallArgs(argsJSON, argsFile, cmd.InOrStdin())
			if err != nil {
				return err
			}
			opts := &aiplex.ToolCallOptions{ClientRequestID: clientRequestID}
			result, err := newClient().CallConnectionToolWithOptions(ctx, id, tool, arguments, opts)
			if err != nil {
				return explainToolCall(id, tool, err)
			}
			if machineOutput() {
				var raw any
				if json.Unmarshal(result.Raw, &raw) != nil {
					return fmt.Errorf("call tool %s: the result cannot be read", tool)
				}
				spStructured(cmd, raw)
			} else {
				renderToolCallContent(cmd.OutOrStdout(), result)
			}
			if result.IsError {
				return newCLIError(exitError, "the tool ran and reported an error ("+tool+" on "+id+")")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&argsJSON, "args", "", "Tool arguments as a JSON object")
	cmd.Flags().StringVar(&argsFile, "args-file", "", "Read the tool arguments from a JSON or YAML file ('-' for stdin)")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "Cancel the tools/call request after this duration (0 waits until the server answers or the context ends)")
	cmd.Flags().StringVar(&clientRequestID, "client-request-id", "", "Client correlation ID sent in X-Client-Request-Id and X-Request-Id (generated when omitted)")
	return cmd
}

func renderToolCallContent(out io.Writer, result *aiplex.ToolCallResult) {
	if len(result.Content) == 0 {
		_, _ = fmt.Fprintln(out, "(the tool returned no content)")
	}
	for _, item := range result.Content {
		if item.Type == "text" {
			_, _ = fmt.Fprintln(out, item.Text)
			continue
		}
		_, _ = fmt.Fprintf(out, "[%s content%s not shown; use -o json]\n", spDash(item.Type), mimeSuffix(item.MimeType))
	}
}

func mimeSuffix(mime string) string {
	if mime == "" {
		return ""
	}
	return " " + mime
}

// explainToolCall phrases a failed tools/call. A policy denial (HTTP 403 with
// a JSON-RPC error) is shown as a denial and exits 3; the tool server's own
// error and an unreachable upstream exit 1.
func explainToolCall(id, tool string, err error) error {
	var apiErr *aiplex.Error
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusServiceUnavailable {
		return explainGateway503("tools/call "+tool, id, apiErr)
	}
	if errors.As(err, &apiErr) && (strings.HasPrefix(apiErr.Code, "TENANT_") || strings.HasPrefix(apiErr.Code, "AUTHORIZATION_") || apiErr.Code == "QUOTA_ATTEMPT_CONFLICT") {
		return fmt.Errorf("call tool %s on %s: %w", tool, id, apiErr)
	}
	var rpc *aiplex.ToolCallError
	if errors.As(err, &rpc) {
		var out *cliError
		var gateway *aiplex.Error
		if errors.As(rpc, &gateway) {
			out = explainToolRPCError(id, tool, rpc)
			if hint := toolDispatchHint(rpc.Dispatch); hint != "" {
				out.hints = append([]string{hint}, out.hints...)
			}
		} else {
			// The gateway relayed the tool server's own JSON-RPC error: AIPlex
			// dispatched the call and did not refuse it, whatever code or
			// reason the tool server chose (-32003 and quota_* included).
			out = toolServerAnswered(id, tool, rpc)
			out.hints = append([]string{"The answer is not marked as an AIPlex refusal, so the call reached the tool server, which answered with this error. Check what the tool did before calling it again."}, out.hints...)
		}
		out.err = err
		return out
	}
	if errors.As(err, &apiErr) && failedAtToolServer(apiErr.StatusCode) {
		var hints []string
		if hint := toolDispatchHint(apiErr.Dispatch); hint != "" {
			hints = append(hints, hint)
		}
		hints = append(hints, checkEarlierWork(apiErr.RequestID))
		return &cliError{code: exitError, msg: "the gateway could not get a valid answer from the tool server: " + apiErr.Message, hints: hints, err: err}
	}
	return fmt.Errorf("call tool %s on %s: %w", tool, id, err)
}

// failedAtToolServer reports whether the gateway answered for a tool server
// that failed (502) or was too slow (504).
func failedAtToolServer(status int) bool {
	return status == http.StatusBadGateway || status == http.StatusGatewayTimeout
}

func toolDispatchHint(dispatch string) string {
	switch dispatch {
	case "not_sent":
		return "No upstream connection was opened and the call was not sent to the tool server (dispatch: not_sent)."
	case "unknown":
		return "A connection to the tool server opened before the error, so the call may still be running or have executed (dispatch: unknown); do not automatically retry."
	case "responded":
		return "The tool server began to answer, so the tool may already have completed. Its answer was cut, took too long, failed validation or could not be recorded (dispatch: responded); do not automatically retry."
	default:
		return ""
	}
}

func classifyQuotaRPCReason(rpc *aiplex.ToolCallError) (quotaplex.ReasonCategory, bool) {
	if info, ok := quotaplex.LookupRPCReason(rpc.Reason); ok {
		return info.Category, true
	}
	switch rpc.Reason {
	case "quota_membership_unavailable", "quota_actor_membership_unavailable",
		"quota_membership_stale", "quota_actor_membership_stale",
		"quota_membership_changed":
		return quotaplex.CategoryMembership, true
	case "quota_budgets_unavailable", "quota_budget_ambiguous",
		"quota_budget_actor_required", "quota_budget_unusable",
		"quota_budget_too_many", "quota_budget_unsupported_operation":
		return quotaplex.CategoryBudget, true
	case "quota_funding_denied":
		return quotaplex.CategoryFunding, true
	case "quota_unavailable", "quota_attempt_conflict",
		"quota_tenant_unavailable", "quota_identity_required",
		"quota_coverage_unavailable", "quota_stream_shape_unsupported",
		"quota_configuration_inactive", "quota_execution_revoked",
		"quota_access_point_changed":
		return quotaplex.CategoryPolicy, true
	}
	if rpc.Code == -32003 && rpc.Reason == "" {
		return quotaplex.CategoryBudget, true
	}
	return "", false
}

func explainToolRPCError(id, tool string, rpc *aiplex.ToolCallError) *cliError {
	category, isQuota := classifyQuotaRPCReason(rpc)
	if isQuota || rpc.Code == -32003 {
		switch {
		case rpc.Reason == "quota_"+quotaplex.ReasonBudgetCostUnknown || category == quotaplex.CategoryUnknownCost:
			return newCLIError(exitAuth, fmt.Sprintf("call to %s on %s was refused because tool cost is unknown: %s", tool, id, rpc.Message),
				"The cost budget requires a price for this tool (on_unknown_cost is deny).",
				"Start local dev with `aiplex dev --quota-tariff`, configure a tariff in the quota policy, or set `--on-unknown-cost allow_and_flag` on the budget.")
		case rpc.Reason == "quota_"+quotaplex.ReasonBudgetExhausted || (rpc.Code == -32003 && rpc.Reason == ""):
			return newCLIError(exitError, fmt.Sprintf("call to %s on %s was refused by budget: %s", tool, id, rpc.Message),
				"Inspect budget spend, remaining balance, and window reset with: aiplex budgets status <id>",
				"See spend by budget with: aiplex usage summary --by budget")
		}
		hints := []string{}
		if rpc.Reason != "" {
			hints = append(hints, "Reason: "+rpc.Reason)
		}
		switch category {
		case quotaplex.CategoryMembership:
			hints = append(hints, "Inspect your verified identity and groups with: aiplex whoami --server")
		case quotaplex.CategoryRate, quotaplex.CategoryConcurrency:
			hints = append(hints, "Wait a moment and try again.")
		default:
			hints = append(hints, "Check quota configuration and budgets with: aiplex budgets list")
		}
		code := exitError
		if rpc.StatusCode == http.StatusUnauthorized || rpc.StatusCode == http.StatusForbidden {
			code = exitAuth
		}
		return newCLIError(code, fmt.Sprintf("call to %s on %s was refused by quota: %s", tool, id, rpc.Message), hints...)
	}
	switch rpc.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		hints := []string{}
		if rpc.Rule != "" {
			hints = append(hints, "Rule: "+rpc.Rule)
		}
		if rpc.Reason != "" {
			hints = append(hints, "Reason: "+rpc.Reason)
		}
		hints = append(hints, "See the connection's rules with: aiplex mcp connections rules list "+id)
		return newCLIError(exitAuth, fmt.Sprintf("call to %s on %s was denied: %s", tool, id, rpc.Message), hints...)
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return newCLIError(exitUsage, fmt.Sprintf("call to %s on %s was refused: %s", tool, id, rpc.Message))
	}
	return toolServerAnswered(id, tool, rpc)
}

func toolServerAnswered(id, tool string, rpc *aiplex.ToolCallError) *cliError {
	return newCLIError(exitError, fmt.Sprintf("the tool server answered %s on %s with an error (%d): %s", tool, id, rpc.Code, rpc.Message),
		"List the tools the caller can see with: aiplex mcp connections test "+id)
}

func printConnectionTools(ctx context.Context, out io.Writer, c *aiplex.Client, id string) error {
	return printConnectionToolsWithOptions(ctx, out, c, id, nil)
}

func printConnectionToolsWithOptions(ctx context.Context, out io.Writer, c *aiplex.Client, id string, opts *aiplex.ToolCallOptions) error {
	start := time.Now()
	tools, err := c.ListConnectionToolsWithOptions(ctx, id, opts)
	if err != nil {
		return explainToolTest(id, err)
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	fmt.Fprintf(out, "tools/list through the gateway: %d tools in %s\n", len(tools), humanDuration(time.Since(start).Milliseconds()))
	if len(tools) == 0 {
		fmt.Fprintln(out, "  The server answered, but the connection's tools policy hides every tool.")
		return nil
	}
	t := newTable(keyCol("TOOL"), col("DESCRIPTION"), wideCol("READ-ONLY"))
	for _, tool := range tools {
		ro := "unknown"
		if tool.Annotations != nil && tool.Annotations.ReadOnlyHint != nil {
			ro = fmt.Sprint(*tool.Annotations.ReadOnlyHint)
		}
		desc := tool.Description
		if desc == "" {
			desc = tool.Title
		}
		t.add(tool.Name, spDash(desc), ro)
	}
	t.render(out)
	return nil
}

// explainGateway503 reports a 503 from the connection's invoke route with the
// server's own code and message first. The gateway answers a plain-text
// "... credential unavailable" (which the SDK reports with code "unknown" and
// the text as the message) when it cannot get the credential the connection
// names, a secret reference or an identity; only then is the credential
// explained. Other 503s (TOOL_CONFIGURATION_UNAVAILABLE, QUOTA_UNAVAILABLE,
// TOOL_EXECUTION_UNAVAILABLE, ...) are shown as the server said them. For a
// tools/call, a code sent only before dispatch (refusedBeforeToolDispatch) or
// an explicit dispatch:"not_sent" field says the refusal authorizes no
// dispatch; any other code or dispatch:"unknown" says the tool may already
// have completed. Tenant lifecycle and current-access outages (TENANT_*,
// AUTHORIZATION_*) are left to explain, which says what they establish about
// earlier work. Every answer keeps the API error, so its request and trace IDs
// are printed.
func explainGateway503(what, id string, apiErr *aiplex.Error) error {
	if strings.HasPrefix(apiErr.Code, "TENANT_") || strings.HasPrefix(apiErr.Code, "AUTHORIZATION_") {
		return fmt.Errorf("%s through the gateway: %w", what, apiErr)
	}
	detail := apiErr.Message
	if apiErr.Code != "" && apiErr.Code != "unknown" {
		detail = apiErr.Code + ": " + detail
	}
	msg := fmt.Sprintf("%s through the gateway failed (503): %s", what, detail)
	if apiErr.Code != "CREDENTIAL_UNAVAILABLE" && (apiErr.Code != "unknown" || !strings.Contains(apiErr.Message, "credential unavailable")) {
		var hints []string
		switch {
		case what == "tools/list":
			hints = []string{"Try listing tools again when the gateway is available; check the API log if it persists."}
		case apiErr.Dispatch == "not_sent":
			hints = []string{toolDispatchHint("not_sent") + " " + checkEarlierWork(apiErr.RequestID)}
		case apiErr.Dispatch == "unknown" || apiErr.Dispatch == "responded":
			hints = []string{toolDispatchHint(apiErr.Dispatch) + " " + checkEarlierWork(apiErr.RequestID)}
		case refusedBeforeToolDispatch(apiErr.Code):
			next := "Retry when the gateway is available; check the API log if it persists."
			if apiErr.Code == "TOOL_CONFIGURATION_UNAVAILABLE" {
				// Also the answer for a delegated OAuth connection with no
				// active grant for the caller; retrying does not help.
				next = "Check the connection's execution settings with: aiplex mcp connections get " + id + "; for a delegated OAuth connection, check your grant with: aiplex tool-auth status " + id
			}
			hints = []string{
				"This refusal authorizes no dispatch to the tool server, but it does not show whether an earlier attempt ran. " + checkEarlierWork(apiErr.RequestID),
				next,
			}
		default:
			hints = []string{"The tool may already have completed. " + checkEarlierWork(apiErr.RequestID)}
		}
		return &cliError{msg: msg, hints: hints, code: exitError, err: apiErr}
	}
	var hints []string
	if reason, _ := apiErr.Details["reason"].(string); reason == "" {
		hints = append(hints, "The gateway could not get the connection's credential: its secret reference has no readable value, or its identity profile could not produce a token. Check the connection's auth with: aiplex mcp connections get "+id)
		if isLoopbackURL(resolveAPIURL()) {
			hints = append(hints, "With aiplex dev, a secret reference NAME is read from the variable AIPLEX_TOOL_SECRET_<NAME> (upper case, - as _) in the environment aiplex dev started with.")
		}
	}
	if what != "tools/list" {
		if hint := toolDispatchHint(apiErr.Dispatch); hint != "" {
			hints = append(hints, hint+" "+checkEarlierWork(apiErr.RequestID))
		} else {
			// Without an explicit dispatch field, the gateway fetches the
			// credential again for each try and retries repeatable tools, so
			// a credential failure can follow a first try that reached the tool.
			hints = append(hints, "If the gateway retried this call, its first try may already have reached the tool. "+checkEarlierWork(apiErr.RequestID))
		}
	}
	return &cliError{msg: msg, hints: hints, code: exitError, err: apiErr}
}

// refusedBeforeToolDispatch reports whether a 503 code is one the invoke route
// sends only before the gateway dispatches the call to the tool server: the
// saved connection or its execution prerequisites (internal/api/quota_tool.go),
// the tool hook policy load in the request inspector (internal/api/hooks.go),
// and quota admission (pkg/accounting AdmissionError). Every other 503, a code
// this CLI does not know included, may follow a dispatch.
func refusedBeforeToolDispatch(code string) bool {
	switch code {
	case "TOOL_CONFIGURATION_UNAVAILABLE", "TOOL_EXECUTION_UNAVAILABLE", "HOOK_POLICY_UNAVAILABLE", "QUOTA_UNAVAILABLE", "QUOTA_BUSY":
		return true
	}
	return false
}

func explainToolTest(id string, err error) error {
	var rpc *aiplex.ToolListError
	if errors.As(err, &rpc) {
		return newCLIError(exitError, "the tool server refused tools/list through the gateway: "+rpc.Message,
			"Check the connection's credential with: aiplex mcp connections get "+id,
			"Change it with: aiplex tools set-auth "+id+" --auth-type ...")
	}
	var apiErr *aiplex.Error
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusServiceUnavailable {
		return explainGateway503("tools/list", id, apiErr)
	}
	if errors.As(err, &apiErr) && failedAtToolServer(apiErr.StatusCode) {
		hints := []string{"The gateway could not get a valid answer from the server at the connection's URL."}
		if isLoopbackURL(resolveAPIURL()) {
			hints = append(hints, "With aiplex dev, the local API only calls loopback URLs and origins given with: aiplex dev --allow-origin https://host")
		}
		return newCLIError(exitError, "tools/list through the gateway failed: "+apiErr.Message, hints...)
	}
	if errors.Is(err, aiplex.ErrToolListIncomplete) {
		return newCLIError(exitError, "tools/list through the gateway did not finish, so the tool list is not complete: "+err.Error(),
			"The tool server keeps returning pages. Check the server at the connection's URL.")
	}
	return fmt.Errorf("test tool connection %s: %w", id, err)
}

func mcpConnDeleteCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete an MCP tool connection",
		Example: "  aiplex mcp connections delete docs --yes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			current, err := c.GetResource(cmd.Context(), aiplex.ToolConnections, args[0])
			if err != nil {
				return fmt.Errorf("read tool connection: %w", err)
			}
			if err := confirm(cmd, yes, fmt.Sprintf("Delete tool connection %s? Access points that use it stop offering its tools.", args[0])); err != nil {
				return err
			}
			if err := c.DeleteResource(cmd.Context(), aiplex.ToolConnections, args[0], current.Revision); err != nil {
				return fmt.Errorf("delete tool connection: %w", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted tool connection %s.\n", args[0])
			return nil
		},
	}
	addYesFlag(cmd, &yes)
	return cmd
}

// confirmDestructive gives every delete/undeploy command without its own
// confirmation a --yes flag and a prompt on a terminal.
func confirmDestructive(c *cobra.Command) {
	for _, sub := range c.Commands() {
		confirmDestructive(sub)
	}
	if (c.Name() != "delete" && c.Name() != "undeploy" && c.Name() != "delete-context") || c.RunE == nil || c.Flags().Lookup("yes") != nil {
		return
	}
	var yes bool
	addYesFlag(c, &yes)
	run := c.RunE
	c.RunE = func(cmd *cobra.Command, args []string) error {
		what := strings.TrimPrefix(strings.TrimPrefix(cmd.Parent().CommandPath(), "aiplex"), " ")
		if err := confirm(cmd, yes, strings.Join(strings.Fields(cmd.Name()+" "+what+" "+strings.Join(args, " ")), " ")+"?"); err != nil {
			return err
		}
		return run(cmd, args)
	}
}
