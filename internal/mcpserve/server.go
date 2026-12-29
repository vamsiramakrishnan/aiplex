// Package mcpserve exposes read-only AIPlex inspection tools over MCP.
// The official MCP SDK owns framing, negotiation, dispatch, and cancellation;
// AIPlex owns caller-scoped tools, result limits, and credential scrubbing.
package mcpserve

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// SupportedVersions narrows the SDK's versions to AIPlex's qualified revisions.
var SupportedVersions = []string{"2026-07-28", "2025-11-25", "2025-06-18"}

// MaxMessageBytes is an enforced inbound frame limit, not a reader buffer size.
const MaxMessageBytes = 1 << 20

// Server serves MCP using the caller's API client. Serve takes ownership of a
// closable input so cancellation can interrupt a blocked read. Output stays open.
type Server struct {
	Client  *aiplex.Client
	Version string
	Secrets []string
	Log     io.Writer
}

const instructions = "Read-only view of AIPlex for the signed-in caller: identity (principal, delegated actor, OAuth client, tenant), " +
	"visible access points, models, model surfaces, tool connections, shared skills/agents, marketplace catalog and analytics, " +
	"client config, access policies, policy denials, budgets, audit events, alert webhooks, execution runs, delegations, tenants, " +
	"and your own usage. Read-only snapshot resources are also available at aiplex://whoami, aiplex://access-points, and aiplex://marketplace. " +
	"Nothing here changes AIPlex. " +
	"Administrators also get setup_checks, quota_deployment_plan, billing_config, price_sync_plan and billing_reconcile: they compute and report only; " +
	"applying a price plan, writing the quota file or fixing a setup finding is done by an administrator in the CLI or the Console. " +
	"A missing token count, cost, cache_hit_ratio, uncached_input_tokens, success_rate, trust_score, or run outcome is unknown, never zero — report it as unknown. " +
	"Never ask for or print bearer tokens or secrets. " +
	"Diagnostic flow: call whoami to check identity/tenant/roles/scopes -> usage_records or get_usage_record to inspect failures, error_class, budget_ids, policy_id, policy_rule, tool_policy_rule, approval_id, and tags (e.g. by_dag, by_branch) -> list_access_policies / explain_access_policy, list_approvals, list_policy_denials, list_audit_events, get_audit_checkpoint, list_memory_namespaces, list_workspace_attestations, or budget_status to check governing controls and verification evidence."

func (s *Server) protocolServer(lifetime context.Context) *mcp.Server {
	logOutput := io.Writer(io.Discard)
	if s.Log != nil {
		logOutput = scrubbedLogWriter{s}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "aiplex", Title: "AIPlex", Version: s.Version}, &mcp.ServerOptions{
		Instructions:              instructions,
		SupportedProtocolVersions: SupportedVersions,
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{},
			Resources: &mcp.ResourceCapabilities{},
		},
		Logger: slog.New(slog.NewTextHandler(logOutput, nil)),
	})
	bindProtocol(server, lifetime)
	registerTools(server, s)
	registerResources(server, s)
	return server
}

func bindProtocol(server *mcp.Server, lifetime context.Context) {
	// The SDK negotiates legacy handshakes. For explicit per-request metadata,
	// retain AIPlex's narrower allowlist even for pre-sessionless version strings.
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if err := lifetime.Err(); err != nil {
				return nil, err
			}
			// The SDK's IO transport detaches request contexts from the
			// connection lifetime and Close drains active handlers. Link the
			// server lifetime explicitly so an interrupt cancels outstanding
			// API requests before the graceful drain waits for them. Keep the
			// SDK request context as parent for peer cancellation and EOF.
			ctx, cancel := context.WithCancelCause(ctx)
			stop := context.AfterFunc(lifetime, func() { cancel(context.Cause(lifetime)) })
			defer stop()
			defer cancel(nil)
			params := req.GetParams()
			value := reflect.ValueOf(params)
			if value.IsValid() && !(value.Kind() == reflect.Pointer && value.IsNil()) {
				if raw, present := params.GetMeta()["io.modelcontextprotocol/protocolVersion"]; present {
					version, valid := raw.(string)
					if !valid || !slices.Contains(SupportedVersions, version) {
						data, _ := json.Marshal(map[string]any{"supported": SupportedVersions, "requested": raw})
						return nil, &jsonrpc.Error{Code: mcp.CodeUnsupportedProtocolVersion, Message: "Unsupported protocol version", Data: data}
					}
				}
			}
			return next(ctx, method, req)
		}
	})
}

func registerTools(server *mcp.Server, s *Server) {
	for _, definition := range allTools() {
		def := definition
		readOnly := false
		server.AddTool(&mcp.Tool{
			Name: def.name, Title: def.title, Description: def.description,
			InputSchema: def.schema,
			Annotations: &mcp.ToolAnnotations{Title: def.title, ReadOnlyHint: true,
				DestructiveHint: &readOnly, IdempotentHint: true, OpenWorldHint: &readOnly},
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			value, err := def.run(ctx, s, req.Params.Arguments)
			if err != nil {
				return &mcp.CallToolResult{IsError: true,
					Content: []mcp.Content{&mcp.TextContent{Text: s.scrub(formatToolError(err))}}}, nil
			}
			structured, text, err := s.encodeScrubbedResult(value)
			if err != nil {
				return &mcp.CallToolResult{IsError: true,
					Content: []mcp.Content{&mcp.TextContent{Text: "could not encode the result"}}}, nil
			}
			return &mcp.CallToolResult{StructuredContent: structured,
				Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
		})
	}
}

// Serve uses the SDK's bounded IO transport. A blocking input must implement
// io.ReadCloser so closing the session can unblock it (stdin and pipes do).
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	return serveIO(ctx, s.protocolServer(ctx), in, out)
}

func serveIO(ctx context.Context, server *mcp.Server, in io.Reader, out io.Writer) error {
	reader, ok := in.(io.ReadCloser)
	if !ok {
		reader = io.NopCloser(in)
	}
	return server.Run(ctx, &mcp.IOTransport{
		Reader: &frameLimitReader{ReadCloser: reader, limit: MaxMessageBytes},
		Writer: unclosedWriter{out}, MaxLineLength: MaxMessageBytes,
	})
}

type unclosedWriter struct{ io.Writer }

func (unclosedWriter) Close() error { return nil }

type scrubbedLogWriter struct{ server *Server }

func (w scrubbedLogWriter) Write(p []byte) (int, error) {
	_, err := io.WriteString(w.server.Log, w.server.scrub(string(p)))
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

// formatToolError attaches concise, actionable recovery hints to API and
// transport errors without ever including secrets.
func formatToolError(err error) string {
	msg := err.Error()
	hint := ""
	switch {
	case aiplex.IsUnauthorized(err):
		hint = "Sign in with `aiplex login` (or for a local stack, `eval \"$(aiplex dev env)\"`)."
	case aiplex.IsBudgetCostUnknown(err):
		hint = "Cost could not be determined for this budget; start local dev with `aiplex dev --quota-tariff` or ask an operator to configure prices."
	case aiplex.IsForbidden(err):
		hint = "Call `whoami` to inspect your roles and scopes; this action may require an operator role or additional grant."
	case aiplex.IsBudgetExhausted(err):
		hint = "Call `budget_status` (or `usage_summary` grouped by `budget`) to inspect spend, remaining balance, and window reset."
	case aiplex.IsMembershipUnavailable(err):
		hint = "QuotaPlex failed closed because authoritative group or actor membership could not be verified; call `whoami` to inspect your identity."
	case strings.Contains(msg, "connection refused") || strings.Contains(msg, "no such host"):
		hint = "Verify AIPLEX_URL is reachable, or start a local stack with `aiplex dev --detach`."
	}
	if hint != "" && !strings.Contains(msg, hint) {
		return msg + "\nHint: " + hint
	}
	return msg
}

func (s *Server) encodeScrubbedResult(value any) (any, string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, "", err
	}
	var generic any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&generic); err != nil {
		return nil, "", err
	}
	scrubbed := s.scrubValue(generic)
	pretty, err := json.MarshalIndent(scrubbed, "", "  ")
	if err != nil {
		return nil, "", err
	}
	return scrubbed, string(pretty), nil
}

func (s *Server) scrubValue(v any) any {
	if len(s.Secrets) == 0 {
		return v
	}
	switch x := v.(type) {
	case string:
		return s.scrub(x)
	case []any:
		for i := range x {
			x[i] = s.scrubValue(x[i])
		}
		return x
	case map[string]any:
		for k, val := range x {
			x[k] = s.scrubValue(val)
		}
		return x
	default:
		return v
	}
}

// scrub removes secret values from text bound for the client.
func (s *Server) scrub(text string) string {
	for _, secret := range s.Secrets {
		if len(secret) >= 8 {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return text
}
