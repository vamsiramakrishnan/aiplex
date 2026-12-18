package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

const (
	codeModeHeader     = "X-Aiplex-Code-Mode"
	codeRevisionHeader = "X-Aiplex-Code-Revision"
	codeModeMeta       = "io.aiplex/codeMode"
)

// mcpCodeMode belongs to one admitted aggregate request. Only the managed
// handler sees the actual connection revision used for each page.
type mcpCodeMode struct {
	scope     string            // caller, tenant and access point, without revisions
	revisions map[string]string // list, populated sequentially by aggregateTools
	expected  string            // call
	seen      map[string]bool   // observed names on the current connection, across pages
	ambiguous bool
}

// Require both the HTTP opt-in and an extension parameter. Older gateways
// reject unknown parameters even if a proxy strips both headers. Remove the
// extension before constructing the upstream request.
func prepareCodeMode(r *http.Request, tenant string, call *accessPointCall, connection string, raw []byte, msg *rpcEnvelope) bool {
	mode, revision := r.Header.Values(codeModeHeader), r.Header.Values(codeRevisionHeader)
	if len(mode) == 0 && len(revision) == 0 {
		return true // normal MCP decoders reject codeMode and codeRevision
	}
	if connection != "" || len(mode) != 1 || mode[0] != "v1" || toolexec.ValidateStrictJSON(raw) != nil {
		return false
	}
	switch msg.Method {
	case "initialize", "ping", "notifications/initialized":
		return len(revision) == 0
	case "tools/list", "tools/call", taskPlanMethod, taskRunMethod, taskGetMethod:
	default:
		return false
	}
	owner, ok := mcpSessionOwner(tenant, r, call.ID, connection)
	if !ok || call.admission == nil || call.Revision == 0 {
		return false
	}
	// Scope survives an empty catalog or a configuration refresh. A client
	// can refuse to replace one account's SDK with another account's tools.
	data, err := json.Marshal([]any{codeModeMeta, 1, owner, call.CallerKind, call.ClientID, GetWIFIdentity(r.Context()).AuthorizedParty})
	if err != nil {
		return false
	}
	sum := sha256.Sum256(data)
	code := &mcpCodeMode{scope: hex.EncodeToString(sum[:])}
	if msg.Method != "tools/list" && msg.Method != "tools/call" {
		if len(revision) != 0 || len(r.Header.Values("MCP-Session-Id")) != 0 {
			return false
		}
		code.revisions = make(map[string]string)
		call.codeMode = code
		return true
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(msg.Params, &params) != nil {
		return false
	}
	if msg.Method == "tools/list" {
		if len(revision) != 0 || string(params["codeMode"]) != "1" {
			return false
		}
		delete(params, "codeMode")
		code.revisions = make(map[string]string)
	} else {
		var expected string
		if len(revision) != 1 || json.Unmarshal(params["codeRevision"], &expected) != nil ||
			len(expected) != sha256.Size*2 || revision[0] != expected {
			return false
		}
		delete(params, "codeRevision")
		code.expected = expected
	}
	call.codeMode = code
	msg.Params, _ = json.Marshal(params)
	return true
}

// This is a consistency check, never a grant. Pin the verified owner and the
// same configuration used by quota reauthorization, including the revision
// and any delegated OAuth grant. Never return the inputs to the caller.
func (m *mcpCodeMode) bind(apRevision uint64, cfg quotaToolConfiguration) bool {
	id := cfg.Connection.ID
	if m.scope == "" || apRevision == 0 || cfg.Revision == 0 {
		return false
	}
	data, err := json.Marshal([]any{m.scope, apRevision, cfg})
	if err != nil {
		return false
	}
	sum := sha256.Sum256(data)
	revision := hex.EncodeToString(sum[:])
	if m.revisions == nil {
		return m.expected == revision
	}
	if prior, exists := m.revisions[id]; exists {
		return prior == revision // reject a change between pages or while waiting
	}
	m.revisions[id] = revision
	m.seen = make(map[string]bool)
	return true
}

// Test for ambiguity before visibility filtering can hide a conflicting
// annotation. Revoke the duplicate's hint instead of letting page order win.
func (m *mcpCodeMode) observe(tools []toolexec.ListedTool, allowed map[string]bool) {
	for i, tool := range tools {
		if !allowed[tool.Name] {
			continue
		}
		if m.seen[tool.Name] {
			m.ambiguous = true
			tools[i] = toolexec.ListedTool{Name: tool.Name}
		}
		m.seen[tool.Name] = true
	}
}

func codeReadable(readOnly, destructive *bool) bool {
	return readOnly != nil && *readOnly && (destructive == nil || !*destructive)
}

func (h *ConnectedHandler) checkCodeTool(ctx context.Context, tenant string, record resources.Record, name string) error {
	a := h.policyAnnotationsFor(ctx, tenant, record, name)
	if !codeReadable(a.ReadOnly, a.Destructive) {
		return denial("code_mode_read_only", "code mode requires a fresh, non-destructive read-only tool listing")
	}
	return nil
}

// Revalidate after queueing or hooks even when no quota host is installed.
func (h *ConnectedHandler) recheckCodeTool(ctx context.Context, tenant string, call *accessPointCall, record resources.Record, name string) error {
	changed := &execution.StatusError{Status: http.StatusConflict, Code: "TOOL_CONFIGURATION_CHANGED", Message: "tool configuration changed; refresh the catalog"}
	current, err := h.Store.Get(ctx, tenant, record.Kind, record.ID)
	var connection ToolConnection
	if err != nil || current.ID != record.ID || current.Revision != record.Revision || json.Unmarshal(current.Spec, &connection) != nil {
		return changed
	}
	cfg, err := h.toolConfiguration(ctx, tenant, current, connection)
	if err != nil || !call.codeMode.bind(call.Revision, cfg) {
		return changed
	}
	if name != "" {
		return h.checkCodeTool(ctx, tenant, record, name)
	}
	return nil
}
