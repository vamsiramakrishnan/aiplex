package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/pkg/mcpdiscover"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const maxAnvilManifestBytes = 16 << 20

// Read only operation metadata. The manifest is not a trust root: it cannot
// choose an endpoint, credentials, tenant, approval or a caller grant.
func anvilReads(raw []byte) ([]string, error) {
	var manifest map[string]json.RawMessage
	var methods []map[string]json.RawMessage
	if len(raw) > maxAnvilManifestBytes || toolexec.ValidateStrictJSON(raw) != nil ||
		json.Unmarshal(raw, &manifest) != nil || string(manifest["schemaVersion"]) != "1" ||
		json.Unmarshal(manifest["methods"], &methods) != nil || len(methods) == 0 {
		return nil, usageError("expected an Anvil sdk/manifest.json (schemaVersion 1, up to 16 MiB)")
	}
	seen := make(map[string]bool)
	operations := make(map[string]bool)
	var names []string
	for _, method := range methods {
		var name, effect, operation string
		if json.Unmarshal(method["mcpTool"], &name) != nil || !anvilToolName.MatchString(name) ||
			json.Unmarshal(method["operationId"], &operation) != nil || strings.TrimSpace(operation) == "" ||
			json.Unmarshal(method["effect"], &effect) != nil || seen[name] || operations[operation] {
			return nil, usageError("each SDK method needs an operationId, effect and unique MCP tool name")
		}
		seen[name], operations[operation] = true, true
		if effect == "read" && string(method["confirmationRequired"]) == "false" &&
			string(method["humanApproval"]) == "false" && string(method["idempotencyKeyRequired"]) == "false" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, usageError("no read tools without confirmation, human approval or idempotency key requirements")
	}
	slices.Sort(names)
	return names, nil
}

var anvilAccessPoint = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var anvilToolName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

type anvilFlags struct {
	manifest, endpoint, identity, secret, check string
	tools                                       []string
	apply                                       bool
}

func mcpAnvilCmd() *cobra.Command {
	var f anvilFlags
	cmd := &cobra.Command{
		Use:   "anvil <connection> (--manifest <sdk/manifest.json> | --check <access-point>)",
		Short: "Preview or connect read tools from an Anvil SDK manifest",
		Long: `Read a generated Anvil SDK manifest locally. Without --tools, list eligible
MCP names. With --tools and --endpoint, preview the exact read-only connection.
--apply creates it once. It never updates an existing connection, grants
access, runs a bundle, or sends the manifest to a server.

Use a single-bundle MCP endpoint. AIPlex creates a fresh upstream session
for each operation. Run --check through the access point before calling a
generated Python or TypeScript SDK. This refreshes read-only annotations
and tests discovery as the current caller without invoking any tool.`,
		Example: `  aiplex mcp anvil payments --manifest payments/sdk/manifest.json
  aiplex mcp anvil payments --manifest payments/sdk/manifest.json --tools payments_get_payment --endpoint https://payments.example.com/mcp --apply
  aiplex mcp anvil payments --check finance --tools payments_get_payment`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return runAnvil(cmd, args[0], f) },
	}
	fl := cmd.Flags()
	fl.StringVar(&f.manifest, "manifest", "", "Local Anvil sdk/manifest.json")
	fl.StringVar(&f.endpoint, "endpoint", "", "Single-bundle MCP endpoint ending in /mcp")
	fl.StringVar(&f.identity, "identity-ref", "anvil", "Operator identity for Anvil, such as the chart's projected token")
	fl.StringVar(&f.secret, "secret-ref", "", "Use this tenant bearer secret reference instead of an operator identity")
	fl.StringSliceVar(&f.tools, "tools", nil, "Exact MCP names to include, comma separated")
	fl.BoolVar(&f.apply, "apply", false, "Create the selected connection in the current AIPlex context")
	fl.StringVar(&f.check, "check", "", "Verify selected read tools through this access point in the current context")
	cmd.MarkFlagsMutuallyExclusive("secret-ref", "identity-ref")
	for _, name := range []string{"apply", "endpoint", "identity-ref", "secret-ref", "manifest"} {
		cmd.MarkFlagsMutuallyExclusive("check", name)
	}
	return cmd
}

func runAnvil(cmd *cobra.Command, id string, f anvilFlags) error {
	if cmd.Flags().Changed("secret-ref") && f.secret == "" {
		return usageError("--secret-ref must be a reference name")
	}
	if id == "aiplex_memory" {
		return usageError("aiplex_memory is reserved for built-in memory tools")
	}
	if !connectionIDRe.MatchString(id) || strings.Contains(id, "__") || strings.HasSuffix(id, "_") {
		return usageError("choose a connection ID with 1–63 letters, digits, dots, underscores or hyphens, starting with a letter or digit, without '__' or a trailing underscore")
	}
	if f.apply || cmd.Flags().Changed("check") {
		if _, err := validateProxyTargetURL(resolveTargetOpts(false).URL); err != nil {
			return usageError("the AIPlex context must use HTTPS or loopback HTTP and contain no credentials")
		}
	}
	if cmd.Flags().Changed("check") {
		return checkAnvil(cmd, id, f)
	}
	if f.manifest == "" {
		return usageError("--manifest must name a generated sdk/manifest.json")
	}
	file, err := os.Open(f.manifest)
	if err != nil {
		return fmt.Errorf("open Anvil SDK manifest: %w", err)
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, maxAnvilManifestBytes+1))
	if err != nil {
		return fmt.Errorf("read Anvil SDK manifest: %w", err)
	}
	names, err := anvilReads(raw)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if len(f.tools) == 0 {
		if f.apply {
			return usageError("--apply requires an explicit --tools selection")
		}
		if !spStructured(cmd, names) {
			_, err = fmt.Fprintf(out, "Eligible read tools\n  %s\n\nPreview with --tools NAME --endpoint https://HOST/mcp\n", strings.Join(names, "\n  "))
		}
		return err
	}
	spec, err := anvilConnection(id, f, names)
	if err != nil {
		return err
	}
	if !f.apply {
		if !spStructured(cmd, spec) {
			preview, err := json.MarshalIndent(spec, "", "  ")
			if err != nil {
				return fmt.Errorf("render Anvil connection: %w", err)
			}
			_, err = fmt.Fprintf(out, "%s\n\nPreview only. Add --apply to create this connection.\n", preview)
			return err
		}
		return nil
	}
	saved, err := newClient().PutResource(cmd.Context(), aiplex.ToolConnections, id, spec, 0)
	if err != nil {
		return fmt.Errorf("create Anvil connection %s (existing connections are never replaced): %w", id, err)
	}
	if !spStructured(cmd, saved) {
		_, err = fmt.Fprintf(out, "Created read-only connection %s (revision %d).\n"+
			"Grant a caller access with aiplex access-points create TEAM --tool %s --callers user --allow-users USER\n"+
			"Verify as that caller with aiplex mcp anvil %s --check TEAM --tools %s\n", id, saved.Revision, id, id, strings.Join(f.tools, ","))
		if err != nil {
			return fmt.Errorf("created Anvil connection %s but could not print setup instructions: %w", id, err)
		}
	}
	return nil
}

func anvilConnection(id string, f anvilFlags, eligible []string) (aiplex.ToolConnection, error) {
	var spec aiplex.ToolConnection
	u, err := url.Parse(f.endpoint)
	if err != nil || u.Hostname() == "" || u.EscapedPath() != "/mcp" || u.ForceQuery || strings.ContainsAny(f.endpoint, "?#") {
		return spec, usageError("--endpoint must name a single-bundle MCP endpoint such as https://payments.example.com/mcp")
	}
	for _, name := range f.tools {
		if _, ok := slices.BinarySearch(eligible, name); !ok {
			return spec, usageError("--tools must select exact eligible names from this SDK manifest", "Omit --tools to list eligible read tools")
		}
	}
	execution := &aiplex.ToolExecution{ID: id, Endpoint: f.endpoint, AllowedTools: f.tools, CredentialMode: toolexec.OperatorBearer,
		IdentityRef: f.identity, ProtocolVersion: "2025-06-18", Mode: toolexec.IsolatedSession}
	if f.secret != "" {
		if !aiplex.ValidToolSecretRef(f.secret) {
			return spec, usageError("--secret-ref must be a reference name")
		}
		execution.IdentityRef, execution.CredentialMode = "", aiplex.ToolCredentialConnectionAuth
		spec.Auth = &aiplex.ToolAuth{Type: aiplex.ToolAuthBearer, SecretRef: f.secret}
	} else if !connectionIDRe.MatchString(f.identity) {
		return spec, usageError("--identity-ref must name an operator identity")
	}
	if toolexec.Connection(*execution).Validate() != nil {
		return spec, usageError("use distinct tool names and an HTTPS endpoint without credentials, query or fragment (HTTP only on loopback)")
	}
	spec.ID, spec.ResourceURL, spec.Execution = id, f.endpoint, execution
	spec.Tools = &aiplex.ToolPolicy{ReadOnly: true}
	return spec, nil
}

// checkAnvil intentionally goes through the SDK-facing route. Contacting the
// upstream directly would miss caller grants and would not refresh hints.
func checkAnvil(cmd *cobra.Command, id string, f anvilFlags) error {
	if !anvilAccessPoint.MatchString(f.check) || len(f.tools) == 0 {
		return usageError("--check needs an access point ID and --tools with exact expected names")
	}
	for _, name := range f.tools {
		if !anvilToolName.MatchString(name) {
			return usageError("--tools must contain exact MCP names")
		}
	}
	target := resolveTarget()
	endpoint := strings.TrimRight(target.URL, "/") + "/ap/" + f.check + "/mcp"
	headers := make(http.Header)
	if target.Token != "" {
		headers.Set("Authorization", "Bearer "+target.Token)
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	tools, err := mcpdiscover.ListTools(ctx, aiplex.NewNoRedirectHTTPClient(30*time.Second), endpoint,
		mcpdiscover.Options{Headers: headers, ProtocolVersion: "2025-06-18"})
	if err != nil {
		return newCLIError(exitError, "could not list tools through the access point", "Check the AIPlex context, caller grants, routing and upstream session settings")
	}
	for _, name := range f.tools {
		if !slices.ContainsFunc(tools, func(t mcpdiscover.Tool) bool {
			return t.Name == id+"__"+name && t.Annotations != nil && t.Annotations.ReadOnlyHint
		}) {
			return newCLIError(exitError, fmt.Sprintf("expected read tool %s__%s was not advertised", id, name),
				"Check the bundle, connection allowlist, read-only hints and access-point grants")
		}
	}
	if !spStructured(cmd, map[string]any{"ANVIL_GATEWAY_URL": endpoint, "ANVIL_GATEWAY_CONNECTOR": id, "read_tools": f.tools}) {
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Verified read tools: %s\nANVIL_GATEWAY_URL=%s\nANVIL_GATEWAY_CONNECTOR=%s\nSet ANVIL_GATEWAY_TOKEN_FILE to a protected file containing this caller's AIPlex token.\n", strings.Join(f.tools, ", "), endpoint, id)
	}
	return err
}
