// Package mcpclient talks only to the stateless AIPlex aggregate endpoint.
// The gateway owns upstream MCP sessions, permissions, metering and receipts.
package mcpclient

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const maxCatalog = 8 << 20

var (
	digest       = regexp.MustCompile(`^[a-f0-9]{64}$`)
	connectionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	toolName     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	errCatalog   = errors.New("incomplete MCPlex catalog: check the v2 gateway, caller grants and connector health")
	errReply     = errors.New("invalid or oversized MCPlex reply")
)

type snapshot struct {
	Version   int               `json:"version"`
	Scope     string            `json:"scope"`
	Revisions map[string]string `json:"revisions"`
}

// View binds calls to exactly the target and credential used for discovery.
// No access token, upstream URL or revision material is in the exported SDK.
type View struct {
	Catalog         mcpcode.Catalog
	Scope           string
	revisions       map[string]string
	endpoint, token string
}

func newView(base, ap, token string) *View {
	return &View{endpoint: strings.TrimRight(base, "/") + "/ap/" + ap + "/mcp", token: token}
}

// Discover performs a fresh, strict tools/list. The CLI validates the base
// URL and access point before resolving a credential.
func Discover(ctx context.Context, base, ap, token string) (*View, error) {
	v := newView(base, ap, token)
	raw, err := v.rpc(ctx, "tools/list", map[string]any{"codeMode": 1}, "", maxCatalog)
	if err != nil {
		return nil, fmt.Errorf("discover read tools: %w", err)
	}
	var listing struct {
		Tools  []json.RawMessage          `json:"tools"`
		Cursor json.RawMessage            `json:"nextCursor"`
		Meta   map[string]json.RawMessage `json:"_meta"`
	}
	var snap snapshot
	if json.Unmarshal(raw, &listing) != nil || listing.Tools == nil || len(listing.Tools) > 2000 || len(listing.Cursor) > 0 ||
		listing.Meta["io.aiplex/truncated"] != nil || json.Unmarshal(listing.Meta["io.aiplex/codeMode"], &snap) != nil ||
		snap.Version != 1 || !digest.MatchString(snap.Scope) || snap.Revisions == nil {
		return nil, errCatalog
	}
	v.Scope, v.revisions = snap.Scope, snap.Revisions
	v.Catalog = mcpcode.Catalog{Version: 1, AccessPoint: ap, Tools: make([]mcpcode.Tool, 0, len(listing.Tools))}
	seen := make(map[string]bool)
	for _, item := range listing.Tools {
		var entry struct {
			mcpcode.Tool
			Annotations struct {
				ReadOnly    bool `json:"readOnlyHint"`
				Destructive bool `json:"destructiveHint"`
			} `json:"annotations"`
		}
		if json.Unmarshal(item, &entry) != nil || !entry.Annotations.ReadOnly || entry.Annotations.Destructive || seen[entry.Name] {
			return nil, errCatalog
		}
		conn, name, ok := strings.Cut(entry.Name, "__")
		if !ok || !connectionID.MatchString(conn) || conn == "aiplex_memory" || !toolName.MatchString(name) || !digest.MatchString(snap.Revisions[conn]) {
			return nil, errCatalog
		}
		seen[entry.Name] = true
		entry.InputSchema = mcpcode.CanonicalSchema(entry.InputSchema)
		if entry.InputSchema == nil {
			return nil, errCatalog
		}
		if entry.OutputSchema != nil {
			entry.OutputSchema = mcpcode.CanonicalSchema(entry.OutputSchema)
			if entry.OutputSchema == nil {
				return nil, errCatalog
			}
		}
		v.Catalog.Tools = append(v.Catalog.Tools, entry.Tool)
	}
	slices.SortFunc(v.Catalog.Tools, func(a, b mcpcode.Tool) int { return cmp.Compare(a.Name, b.Name) })
	// Pin the authority as well as the visible schema. Credential rotation for
	// one principal keeps the same digest. A different tenant never shares it.
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, part := range []any{v.endpoint, snap, v.Catalog} {
		if err := enc.Encode(part); err != nil {
			return nil, errCatalog
		}
	}
	v.Catalog.Catalog = hex.EncodeToString(h.Sum(nil))
	return v, nil
}

func (v *View) Run(ctx context.Context, program mcpcode.Program, maxCalls int) (mcpcode.Result, error) {
	result := mcpcode.Result{Catalog: v.Catalog.Catalog}
	if program.Catalog != "" && program.Catalog != result.Catalog {
		return result, errors.New("catalog changed: search again or refresh and reload the generated SDK")
	}
	names := make([]string, len(v.Catalog.Tools))
	for i, t := range v.Catalog.Tools {
		names[i] = t.Name
	}
	value, err := mcpcode.Execute(ctx, program.Source, program.Input, names, maxCalls, func(ctx context.Context, name string, args map[string]any) (any, error) {
		conn, _, _ := strings.Cut(name, "__")
		rev := v.revisions[conn]
		if rev == "" {
			return nil, errCatalog
		}
		result.Calls++
		raw, err := v.rpc(ctx, "tools/call", map[string]any{"name": name, "arguments": args, "codeRevision": rev}, rev, 256<<10)
		if err != nil {
			return nil, err
		}
		var reply struct {
			IsError bool              `json:"isError"`
			Content []json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &reply) != nil || reply.Content == nil {
			return nil, errReply
		}
		if reply.IsError {
			return nil, errors.New("MCP tool reported a failure")
		}
		return raw, nil
	})
	if err != nil {
		if result.Calls > 0 {
			return result, fmt.Errorf("stopped after %d tool request(s), no automatic retry: %w", result.Calls, err)
		}
		return result, err
	}
	result.Value = value
	return result, nil
}

// budgetRefusal passes on the message of the refusal, which can hold a text that
// an operator wrote for the caller.
func budgetRefusal(body io.Reader) error {
	var reply struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	message := "check aiplex me budgets"
	if err := json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&reply); err == nil && reply.Error.Message != "" {
		message = reply.Error.Message + ". See aiplex me budgets"
	}
	return errors.New("QUOTA_BUDGET_EXHAUSTED: " + message)
}

// The extra RPC parameter is intentional. Even when a proxy removes custom
// headers, a pre-v2 gateway rejects this request before dispatch.
func (v *View) rpc(ctx context.Context, method string, params any, revision string, limit int64) (json.RawMessage, error) {
	id := rand.Text()
	payload, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil || toolexec.ValidateStrictJSON(payload) != nil {
		return nil, errors.New("invalid or ambiguous MCP request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("invalid access point address")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	req.Header.Set("X-Aiplex-Code-Mode", "v1")
	if revision != "" {
		req.Header.Set("X-Aiplex-Code-Revision", revision)
	}
	if v.token != "" {
		req.Header.Set("Authorization", "Bearer "+v.token)
	}
	timeout := 30 * time.Second
	if method == "aiplex/tasks/run" {
		// One discovery and two independently bounded CEL evaluations.
		timeout = 100 * time.Second
	}
	resp, err := aiplex.NewNoRedirectHTTPClient(timeout).Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("MCPlex request failed: check the gateway connection")
	}
	defer func() { _ = resp.Body.Close() }()
	if code := resp.Header.Get(errorcode.Header); errorcode.Valid(code) {
		if strings.HasPrefix(method, "aiplex/tasks/") {
			return nil, taskRefusal(resp.StatusCode, code)
		}
		switch code {
		case "QUOTA_BUDGET_EXHAUSTED":
			return nil, budgetRefusal(resp.Body)
		case "DELEGATED_OAUTH_REQUIRED":
			return nil, errors.New("DELEGATED_OAUTH_REQUIRED: a tool connection needs your sign-in; use aiplex identity authorize")
		case "TOOL_LISTING_UNAVAILABLE", "INVALID_PARAMS", "METHOD_NOT_FOUND":
			if method == "tools/list" {
				return nil, errCatalog
			}
		}
		return nil, fmt.Errorf("MCPlex refused %s (%s)", method, code)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MCPlex refused %s (HTTP %d)", method, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errReply
	}
	wanted, _ := json.Marshal(id)
	switch media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); media {
	case "text/event-stream":
		data, err = toolexec.StreamResponse(data, wanted)
		if err != nil {
			return nil, errReply
		}
	case "application/json":
	default:
		return nil, errReply
	}
	if toolexec.ValidateResponse(data, wanted) != nil {
		return nil, errReply
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(data, &envelope) != nil || len(envelope.Result) == 0 {
		return nil, errors.New("MCPlex returned an RPC error")
	}
	return envelope.Result, nil
}
