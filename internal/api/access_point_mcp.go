package api

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

// MCP Streamable HTTP. The access point is an
// initialize-era ("legacy" in the 2026-07-28 terminology) server: it answers
// initialize, notifications, ping, tools/list and tools/call over POST with
// JSON responses. When a session store is configured, it issues and revokes
// its own caller-bound IDs independently of upstream tool sessions. A dual-era client that first tries a newer revision receives a 400
// whose body is not a modern MCP error, which is the documented signal to
// fall back to initialize.
var accessPointMCPVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

// accessPointMCPDefaultVersion is assumed when MCP-Protocol-Version is
// absent, as the 2025-06-18 and later transports allow.
const accessPointMCPDefaultVersion = "2025-03-26"

const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcInternalError  = -32603
	rpcQuotaExceeded  = -32003
)

const toolNamespaceSeparator = "__"

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func writeRPCResult(w http.ResponseWriter, status int, id json.RawMessage, result any) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// writeRPCError answers with a JSON-RPC error that AIPlex itself produced:
// rpcCode is the JSON-RPC code in the body, refusal AIPlex's own code for the
// response header X-Aiplex-Error-Code. The endpoint never relays an upstream
// error body, so every JSON-RPC error written here is AIPlex's decision.
func writeRPCError(w http.ResponseWriter, status int, id json.RawMessage, rpcCode int, refusal, message string, data map[string]any) {
	errorcode.Set(w.Header(), refusal)
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	e := map[string]any{"code": rpcCode, "message": message}
	if len(data) > 0 {
		e["data"] = data
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": e})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// writeRPCMember answers with one raw JSON-RPC result or error member. An
// error member is a governed denial produced by AIPlex: refusal is the code the
// managed path attached to it.
func writeRPCMember(w http.ResponseWriter, id json.RawMessage, member, refusal string, value json.RawMessage) {
	if member == "error" {
		errorcode.Set(w.Header(), refusal)
	}
	body, _ := json.Marshal(map[string]json.RawMessage{"jsonrpc": json.RawMessage(`"2.0"`), "id": id, member: value})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (h *ConnectedHandler) publicBase() string { return strings.TrimSuffix(h.PublicURL, "/") }

// accessPointResourcePath is the MCP resource path of an access point.
func accessPointResourcePath(apID, connection string) string {
	path := "/ap/" + apID + "/mcp"
	if connection != "" {
		path += "/" + connection
	}
	return path
}

// protectedResourceMetadataURL is the RFC 9728 well-known URL: the
// well-known segment is inserted between host and the resource path.
func (h *ConnectedHandler) protectedResourceMetadataURL(apID, connection string) string {
	if h.PublicURL == "" {
		return ""
	}
	return h.publicBase() + "/.well-known/oauth-protected-resource" + accessPointResourcePath(apID, connection)
}

func (h *ConnectedHandler) originAllowed(origin string) bool {
	if origin == "" {
		return true
	}
	for _, allowed := range h.AccessPoint.AllowedOrigins {
		if allowed == "*" || allowed == origin {
			return true
		}
	}
	if h.PublicURL != "" {
		if public, err := url.Parse(h.PublicURL); err == nil && public.Scheme+"://"+public.Host == origin {
			return true
		}
	}
	return false
}

func (h *ConnectedHandler) mcpGateErrorWriter(apID, connection string, id *json.RawMessage) accessPointErrorWriter {
	return func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		if status == http.StatusUnauthorized {
			challenge := `Bearer`
			if metadata := h.protectedResourceMetadataURL(apID, connection); metadata != "" {
				challenge += ` resource_metadata="` + metadata + `"`
			}
			w.Header().Set("WWW-Authenticate", challenge)
		}
		rpcCode := rpcInvalidRequest
		if status == http.StatusForbidden {
			rpcCode = toolexec.RPCForbidden
		}
		var rpcID json.RawMessage
		if id != nil {
			rpcID = *id
		}
		writeRPCError(w, status, rpcID, rpcCode, code, message, map[string]any{"reason": strings.ToLower(code)})
	}
}

// AccessPointMCP serves /ap/{id}/mcp (aggregate) and /ap/{id}/mcp/{connection}.
func (h *ConnectedHandler) AccessPointMCP(w http.ResponseWriter, r *http.Request) {
	apID, connection := chi.URLParam(r, "apid"), chi.URLParam(r, "connection")
	if !accessPointIDPattern.MatchString(apID) || (connection != "" && !accessPointConnectionPattern.MatchString(connection)) {
		errorcode.Set(w.Header(), "NOT_FOUND")
		http.NotFound(w, r)
		return
	}
	rawSessionID := r.Header.Get("MCP-Session-Id")
	if r.Method == http.MethodDelete {
		if h.MCPSessions == nil && rawSessionID == "" {
			w.Header().Set("Allow", http.MethodPost)
			errorcode.Refuse(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "this MCP endpoint accepts POST only")
			return
		}
		h.mcpDeleteSession(w, r, apID, connection, rawSessionID)
		return
	}
	if r.Method != http.MethodPost {
		if h.MCPSessions != nil {
			w.Header().Set("Allow", "POST, DELETE")
		} else {
			w.Header().Set("Allow", http.MethodPost)
		}
		errorcode.Refuse(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "this MCP endpoint accepts POST only")
		return
	}
	null := json.RawMessage("null")
	if !h.originAllowed(r.Header.Get("Origin")) {
		writeRPCError(w, http.StatusForbidden, null, rpcInvalidRequest, "ORIGIN_NOT_ALLOWED", "origin not allowed", nil)
		return
	}
	if GetWIFIdentity(r.Context()) == nil {
		h.mcpGateErrorWriter(apID, connection, &null)(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return
	}
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		writeRPCError(w, http.StatusUnsupportedMediaType, null, rpcInvalidRequest, "UNSUPPORTED_MEDIA_TYPE", "Content-Type must be application/json", nil)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		writeRPCError(w, http.StatusRequestEntityTooLarge, null, rpcInvalidRequest, "REQUEST_TOO_LARGE", "request exceeds 1 MiB", nil)
		return
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		writeRPCError(w, http.StatusBadRequest, null, rpcInvalidRequest, "INVALID_REQUEST", "JSON-RPC batches are not supported", nil)
		return
	}
	var message rpcEnvelope
	if json.Unmarshal(raw, &message) != nil {
		writeRPCError(w, http.StatusBadRequest, null, rpcParseError, "INVALID_REQUEST", "invalid JSON", nil)
		return
	}
	id := message.ID
	if len(id) > 0 && !validRPCID(id) {
		writeRPCError(w, http.StatusBadRequest, null, rpcInvalidRequest, "INVALID_REQUEST", "id must be a string or integer", nil)
		return
	}
	if message.JSONRPC != "2.0" || message.Method == "" {
		writeRPCError(w, http.StatusBadRequest, id, rpcInvalidRequest, "INVALID_REQUEST", "a JSON-RPC 2.0 request or notification is required", nil)
		return
	}
	version := r.Header.Get("MCP-Protocol-Version")
	if version == "" {
		version = accessPointMCPDefaultVersion
	}
	if !accessPointMCPSupported(version) {
		writeRPCError(w, http.StatusBadRequest, id, rpcInvalidRequest, "UNSUPPORTED_PROTOCOL_VERSION", "unsupported MCP-Protocol-Version "+strconv.Quote(version)+"; supported: "+strings.Join(accessPointMCPVersions, ", "), map[string]any{"supported": accessPointMCPVersions})
		return
	}
	tenant, ap, call, ok := h.accessPointGate(w, r, h.mcpGateErrorWriter(apID, connection, &id))
	if !ok {
		return
	}
	hasTools := h.moduleEnabled("mcplex")
	if !prepareCodeMode(r, tenant, call, connection, raw, &message) || (call.codeMode != nil && !hasTools) {
		writeRPCError(w, http.StatusBadRequest, id, rpcInvalidParams, "INVALID_PARAMS", "code mode requires the aggregate tools endpoint and matching v1 request parameters", nil)
		return
	}
	hasSkills := h.moduleEnabled("skillsplex")
	hasMemory := h.MemPlex != nil && len(ap.MemoryNamespaces) > 0
	if connection != "" {
		if !hasTools {
			writeRPCError(w, http.StatusNotFound, id, rpcInvalidRequest, "MODULE_DISABLED", "tool endpoints are disabled", nil)
			return
		}
		if ap.tool(connection) == nil {
			writeRPCError(w, http.StatusNotFound, id, rpcInvalidRequest, "NOT_FOUND", "connection is not exposed by this access point", nil)
			return
		}
	} else if !hasTools && !hasSkills && !hasMemory {
		writeRPCError(w, http.StatusNotFound, id, rpcInvalidRequest, "MODULE_DISABLED", "tool and skill endpoints are disabled", nil)
		return
	}
	if rawSessionID != "" {
		rpcID := id
		if len(rpcID) == 0 {
			rpcID = null
		}
		if h.MCPSessions == nil {
			writeRPCError(w, http.StatusForbidden, rpcID, toolexec.RPCForbidden, "SESSION_FORBIDDEN", "MCP session store is unavailable", nil)
			return
		}
		owner, ownerOK := mcpSessionOwner(tenant, r, ap.ID, connection)
		if !ownerOK {
			writeRPCError(w, http.StatusForbidden, rpcID, toolexec.RPCForbidden, "SESSION_FORBIDDEN", "verified session owner is required", nil)
			return
		}
		sess, sErr := h.MCPSessions.GetVerified(r.Context(), owner, rawSessionID)
		if sErr != nil {
			writeMCPSessionRPCError(w, rpcID, sErr)
			return
		}
		if explicitProto := r.Header.Get("MCP-Protocol-Version"); explicitProto != "" && sess.ProtocolVersion != "" && explicitProto != sess.ProtocolVersion {
			writeRPCError(w, http.StatusBadRequest, rpcID, rpcInvalidRequest, "INVALID_REQUEST", "MCP-Protocol-Version does not match the session", nil)
			return
		}
		if _, tErr := h.MCPSessions.Touch(r.Context(), owner, rawSessionID, 0); tErr != nil {
			writeMCPSessionRPCError(w, rpcID, tErr)
			return
		}
	}
	if len(id) == 0 {
		// Notifications (including notifications/initialized) are accepted.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch message.Method {
	case "initialize":
		h.mcpInitialize(w, r, tenant, id, message.Params, ap, connection, rawSessionID)
	case "ping":
		writeRPCResult(w, http.StatusOK, id, map[string]any{})
	case taskPlanMethod, taskRunMethod, taskGetMethod:
		if call.codeMode == nil || !hasTools {
			writeRPCError(w, http.StatusBadRequest, id, rpcInvalidParams, "INVALID_PARAMS", "tasks require aggregate code mode", nil)
			return
		}
		h.mcpTask(w, r, tenant, call, ap, message)
	case "tools/list":
		if !hasTools && (connection != "" || !hasMemory) {
			writeRPCError(w, http.StatusNotFound, id, rpcInvalidRequest, "MODULE_DISABLED", "tool endpoints are disabled", nil)
			return
		}
		h.mcpToolsList(w, r, tenant, call, ap, connection, id, message.Params)
	case "tools/call":
		if !hasTools && (connection != "" || !hasMemory) {
			writeRPCError(w, http.StatusNotFound, id, rpcInvalidRequest, "MODULE_DISABLED", "tool endpoints are disabled", nil)
			return
		}
		h.mcpToolsCall(w, r, tenant, call, ap, connection, id, message.Params)
	case "skills/list":
		if connection != "" {
			writeRPCError(w, http.StatusOK, id, rpcMethodNotFound, "METHOD_NOT_FOUND", "method not found: "+message.Method, nil)
			return
		}
		if !hasSkills {
			writeRPCError(w, http.StatusNotFound, id, rpcInvalidRequest, "MODULE_DISABLED", "skill endpoints are disabled", nil)
			return
		}
		h.mcpSkillsList(w, r, tenant, call, ap, id, message.Params)
	case "skills/get":
		if connection != "" {
			writeRPCError(w, http.StatusOK, id, rpcMethodNotFound, "METHOD_NOT_FOUND", "method not found: "+message.Method, nil)
			return
		}
		if !hasSkills {
			writeRPCError(w, http.StatusNotFound, id, rpcInvalidRequest, "MODULE_DISABLED", "skill endpoints are disabled", nil)
			return
		}
		h.mcpSkillsGet(w, r, tenant, call, ap, id, message.Params)
	case "resources/directory/read":
		if connection != "" {
			writeRPCError(w, http.StatusOK, id, rpcMethodNotFound, "METHOD_NOT_FOUND", "method not found: "+message.Method, nil)
			return
		}
		if !hasSkills {
			writeRPCError(w, http.StatusNotFound, id, rpcInvalidRequest, "MODULE_DISABLED", "skill endpoints are disabled", nil)
			return
		}
		h.mcpResourcesDirectoryRead(w, r, tenant, call, ap, id, message.Params)
	case toolexec.MethodResourcesRead:
		if connection == "" {
			if !hasSkills {
				writeRPCError(w, http.StatusOK, id, rpcMethodNotFound, "METHOD_NOT_FOUND", "method not found: "+message.Method, nil)
				return
			}
			h.mcpSkillsResourceRead(w, r, tenant, call, ap, id, message.Params)
			return
		}
		h.mcpPrimitive(w, r, call, ap, connection, id, message.Params, raw)
	case toolexec.MethodResourcesList, toolexec.MethodResourcesTemplatesList, toolexec.MethodPromptsList, toolexec.MethodPromptsGet:
		if connection == "" {
			writeRPCError(w, http.StatusOK, id, rpcMethodNotFound, "METHOD_NOT_FOUND", "method not found: "+message.Method, nil)
			return
		}
		h.mcpPrimitive(w, r, call, ap, connection, id, message.Params, raw)
	default:
		writeRPCError(w, http.StatusOK, id, rpcMethodNotFound, "METHOD_NOT_FOUND", "method not found: "+message.Method, nil)
	}
}

func mcpSessionOwner(tenant string, r *http.Request, apID, connection string) (toolexec.SessionOwner, bool) {
	id := GetWIFIdentity(r.Context())
	if id == nil || id.PrincipalID == "" || tenant == "" || apID == "" {
		return toolexec.SessionOwner{}, false
	}
	connID := connection
	if connID == "" {
		connID = "_aggregate"
	}
	return toolexec.SessionOwner{
		TenantID:      tenant,
		PrincipalID:   id.PrincipalID,
		ActorID:       id.ActorID,
		AccessPointID: apID,
		ConnectionID:  connID,
	}, true
}

func newMCPSessionID() string {
	var raw [24]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

func mcpSessionHTTPStatus(err error) (int, string, string) {
	switch {
	case errors.Is(err, toolexec.ErrSessionForbidden):
		return http.StatusForbidden, "SESSION_FORBIDDEN", "session ownership mismatch"
	case errors.Is(err, toolexec.ErrSessionExpired):
		return http.StatusUnauthorized, "SESSION_EXPIRED", "session expired"
	case errors.Is(err, toolexec.ErrSessionNotFound):
		return http.StatusNotFound, "SESSION_NOT_FOUND", "session not found"
	case errors.Is(err, toolexec.ErrInvalidSession):
		return http.StatusBadRequest, "INVALID_REQUEST", "invalid session"
	default:
		return http.StatusServiceUnavailable, "SESSION_UNAVAILABLE", "session store unavailable"
	}
}

func writeMCPSessionHTTPError(w http.ResponseWriter, err error) {
	status, code, msg := mcpSessionHTTPStatus(err)
	errorcode.Refuse(w, status, code, msg)
}

func writeMCPSessionRPCError(w http.ResponseWriter, id json.RawMessage, err error) {
	status, code, msg := mcpSessionHTTPStatus(err)
	rpcCode := rpcInternalError
	switch status {
	case http.StatusForbidden:
		rpcCode = toolexec.RPCForbidden
	case http.StatusBadRequest:
		rpcCode = rpcInvalidRequest
	}
	writeRPCError(w, status, id, rpcCode, code, msg, nil)
}

func (h *ConnectedHandler) mcpDeleteSession(w http.ResponseWriter, r *http.Request, apID, connection, rawSessionID string) {
	if !h.originAllowed(r.Header.Get("Origin")) {
		errorcode.Refuse(w, http.StatusForbidden, "ORIGIN_NOT_ALLOWED", "origin not allowed")
		return
	}
	if GetWIFIdentity(r.Context()) == nil {
		challenge := `Bearer`
		if metadata := h.protectedResourceMetadataURL(apID, connection); metadata != "" {
			challenge += ` resource_metadata="` + metadata + `"`
		}
		w.Header().Set("WWW-Authenticate", challenge)
		errorcode.Refuse(w, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return
	}
	tenant, ap, _, ok := h.accessPointGate(w, r, func(w http.ResponseWriter, _ *http.Request, status int, code, message string) {
		errorcode.Refuse(w, status, code, message)
	})
	if !ok {
		return
	}
	hasTools := h.moduleEnabled("mcplex")
	hasSkills := h.moduleEnabled("skillsplex")
	hasMemory := h.MemPlex != nil && len(ap.MemoryNamespaces) > 0
	if connection != "" {
		if !hasTools {
			errorcode.Refuse(w, http.StatusNotFound, "MODULE_DISABLED", "tool endpoints are disabled")
			return
		}
		if ap.tool(connection) == nil {
			errorcode.Refuse(w, http.StatusNotFound, "NOT_FOUND", "connection is not exposed by this access point")
			return
		}
	} else if !hasTools && !hasSkills && !hasMemory {
		errorcode.Refuse(w, http.StatusNotFound, "MODULE_DISABLED", "tool and skill endpoints are disabled")
		return
	}
	if h.MCPSessions == nil {
		errorcode.Refuse(w, http.StatusForbidden, "SESSION_FORBIDDEN", "MCP session store is unavailable")
		return
	}
	if rawSessionID == "" {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "MCP-Session-Id header is required")
		return
	}
	owner, ownerOK := mcpSessionOwner(tenant, r, ap.ID, connection)
	if !ownerOK {
		errorcode.Refuse(w, http.StatusForbidden, "SESSION_FORBIDDEN", "verified session owner is required")
		return
	}
	if _, err := h.MCPSessions.GetVerified(r.Context(), owner, rawSessionID); err != nil {
		writeMCPSessionHTTPError(w, err)
		return
	}
	if err := h.MCPSessions.Delete(r.Context(), owner, rawSessionID); err != nil {
		writeMCPSessionHTTPError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func validRPCID(id json.RawMessage) bool {
	decoder := json.NewDecoder(bytes.NewReader(id))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return false
	}
	switch v := value.(type) {
	case string:
		return len(v) <= 1024
	case json.Number:
		_, err := strconv.ParseInt(string(v), 10, 64)
		return err == nil
	}
	return false
}

func accessPointMCPSupported(version string) bool {
	for _, v := range accessPointMCPVersions {
		if v == version {
			return true
		}
	}
	return false
}

func (ap AccessPoint) tool(connection string) *AccessPointTool {
	for i := range ap.Tools {
		if ap.Tools[i].ConnectionRef == connection {
			return &ap.Tools[i]
		}
	}
	return nil
}

func (t AccessPointTool) exposes(name string) bool {
	if t.Expose == nil {
		return true
	}
	return toolexec.ToolPolicy{Allow: t.Expose}.Permits(name)
}

func (h *ConnectedHandler) mcpInitialize(w http.ResponseWriter, r *http.Request, tenant string, id, params json.RawMessage, ap AccessPoint, connection, reqSessionID string) {
	var input struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &input)
	version := accessPointMCPVersions[0]
	if accessPointMCPSupported(input.ProtocolVersion) {
		version = input.ProtocolVersion
	}
	if h.MCPSessions != nil && reqSessionID == "" {
		owner, ownerOK := mcpSessionOwner(tenant, r, ap.ID, connection)
		if !ownerOK {
			writeRPCError(w, http.StatusForbidden, id, toolexec.RPCForbidden, "SESSION_FORBIDDEN", "verified session owner is required", nil)
			return
		}
		now := h.now()
		sid := newMCPSessionID()
		sess := toolexec.Session{
			ID:              sid,
			Owner:           owner,
			ProtocolVersion: version,
			CreatedAt:       now,
			LastSeenAt:      now,
			ExpiresAt:       now.Add(toolexec.DefaultSessionTTL),
		}
		if err := h.MCPSessions.Put(r.Context(), sess); err != nil {
			writeMCPSessionRPCError(w, id, err)
			return
		}
		w.Header().Set("MCP-Session-Id", sid)
	}
	name := "aiplex-access-point/" + ap.ID
	if connection != "" {
		name += "/" + connection
	}
	info := map[string]any{"name": name, "version": "1.0.0"}
	if ap.DisplayName != "" {
		info["title"] = ap.DisplayName
	}
	capabilities := map[string]any{}
	if connection != "" || h.moduleEnabled("mcplex") || (h.MemPlex != nil && len(ap.MemoryNamespaces) > 0) {
		capabilities["tools"] = map[string]any{"listChanged": false}
	}
	if connection == "" && h.moduleEnabled("skillsplex") && h.skillsPlexService() != nil {
		capabilities["resources"] = map[string]any{}
		capabilities["extensions"] = map[string]any{
			sep2640ExtensionKey: map[string]any{
				"directoryRead": true,
			},
		}
	}
	writeRPCResult(w, http.StatusOK, id, map[string]any{"protocolVersion": version, "capabilities": capabilities, "serverInfo": info})
}

// bufferedResponse captures a managed handler's bounded response.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header { return b.header }
func (b *bufferedResponse) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}
func (b *bufferedResponse) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}
func (b *bufferedResponse) Flush() {}

// invokeManagedTool runs one canonical JSON-RPC message through the existing
// managed tool path (connection policy, caller scope, quota, upstream
// credential, ledger) for one connection. The status stays 0 if the caller has gone,
// which gets no answer.
func (h *ConnectedHandler) invokeManagedTool(r *http.Request, call *accessPointCall, connection string, body []byte) *bufferedResponse {
	inner := delegateRequest(r, call, "/api/v1/mcp/connections/"+connection+"/invoke", connection, body)
	for _, name := range []string{"MCP-Protocol-Version", "Mcp-Session-Id", "Last-Event-ID", "Accept"} {
		inner.Header.Del(name)
	}
	inner.Header.Set("Content-Type", "application/json")
	inner.Method = http.MethodPost
	out := &bufferedResponse{header: http.Header{}}
	h.NativeTool(out, inner)
	return out
}

type listedEntries struct {
	Tools      []json.RawMessage `json:"tools"`
	NextCursor string            `json:"nextCursor,omitempty"`
	Meta       json.RawMessage   `json:"_meta,omitempty"`
}

// validMCPMeta validates an optional MCP params._meta (or result._meta) value.
// Absent and null return (nil, true); a JSON object returns its trimmed bytes;
// any non-object value is rejected.
func validMCPMeta(raw json.RawMessage) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, true
	}
	if trimmed[0] != '{' {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, false
	}
	return trimmed, true
}

// refusalCode is the code the managed path attached to a refusal it produced.
// Every non-2xx answer of the managed tool path is AIPlex's own (it never
// relays an upstream error body), so a refusal that lacks a code is marked
// TOOL_CALL_FAILED rather than left looking like a provider's error.
func (b *bufferedResponse) refusalCode() string {
	if code := b.header.Get(errorcode.Header); code != "" {
		return code
	}
	return "TOOL_CALL_FAILED"
}

// authorityFailure distinguishes a request-wide refusal from an optional
// connection's failure. The managed path produces this header itself and never
// relays upstream errors. Do not depend on its JSON/plain-text representation or
// expose a backend diagnostic while reconstructing the typed public error.
func (b *bufferedResponse) authorityFailure() error {
	code := b.header.Get(errorcode.Header)
	var message string
	switch code {
	case tenants.CodeRequired:
		message = "a valid verified tenant is required"
	case tenants.CodeNotRegistered:
		message = "tenant is not registered"
	case tenants.CodeSuspended:
		message = "tenant is suspended"
	case tenants.CodeChanged:
		message = "tenant directory changed; start a new request"
	case tenants.CodeUnavailable:
		message = "tenant directory is unavailable"
	case "AUTHORIZATION_CHANGED":
		message = "execution authority changed after admission; submit a new request"
	case "AUTHORIZATION_UNAVAILABLE":
		message = "current execution authority is unavailable"
	case "ACCESS_POINT_REQUIRED":
		message = "access point admission is required"
	case "ACCESS_POINT_CHANGED":
		message = "access point changed after admission; start a new request"
	case "ACCESS_POINT_UNAVAILABLE":
		message = "access point configuration is unavailable"
	case "CALLER_NOT_ALLOWED":
		message = "caller is no longer admitted by this access point"
	case "CALLER_UNAVAILABLE":
		message = "caller resolution is unavailable"
	case CodeServerDraining:
		message = drainRefusalMessage
	case toolexec.SchemaPinErrorCode:
		message = "tool schema drift detected"
	default:
		// A newer request-wide authority refusal must not become an empty or
		// partial successful catalogue when this wrapper has an older vocabulary.
		if !strings.HasPrefix(code, "TENANT_") && !strings.HasPrefix(code, "AUTHORIZATION_") {
			return nil
		}
		message = "execution authority is unavailable"
	}
	status := b.status
	if status < 400 || status > 599 {
		status = http.StatusServiceUnavailable
	}
	return &execution.StatusError{Status: status, Code: code, Message: message}
}

func writeMCPAuthorityFailure(w http.ResponseWriter, id json.RawMessage, err error) bool {
	var failure *execution.StatusError
	if !errors.As(err, &failure) {
		return false
	}
	rpcCode := rpcInternalError
	if failure.Status == http.StatusForbidden {
		rpcCode = toolexec.RPCForbidden
	}
	writeRPCError(w, failure.Status, id, rpcCode, failure.Code, failure.Message, map[string]any{
		"http_status": failure.Status, "reason": strings.ToLower(failure.Code),
	})
	return true
}

// credentialRefusal is a listing that the connection's credential stopped. Its
// answer says how to recover, so the caller gets it as from tools/call.
type credentialRefusal struct{ answer *bufferedResponse }

func (*credentialRefusal) Error() string { return "tool credential unavailable" }

func writeCredentialRefusal(w http.ResponseWriter, id json.RawMessage, err error) bool {
	var refused *credentialRefusal
	if !errors.As(err, &refused) {
		return false
	}
	writeManagedToolResponse(w, id, refused.answer)
	return true
}

// managedList returns a connection's governed tool entries, or an error that
// is safe to show; upstream error details are not returned.
func (h *ConnectedHandler) managedList(r *http.Request, call *accessPointCall, connection string, id json.RawMessage, cursor *string, meta json.RawMessage) (listedEntries, json.RawMessage, string, error) {
	params := map[string]any{}
	if cursor != nil {
		params["cursor"] = *cursor
	}
	if len(meta) > 0 {
		params["_meta"] = meta
	}
	request := map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/list"}
	if len(params) > 0 {
		request["params"] = params
	}
	body, _ := json.Marshal(request)
	out := h.invokeManagedTool(r, call, connection, body)
	if err := out.authorityFailure(); err != nil {
		return listedEntries{}, nil, out.refusalCode(), err
	}
	switch code := out.refusalCode(); code {
	case "DELEGATED_OAUTH_REQUIRED", "CREDENTIAL_UNAVAILABLE":
		return listedEntries{}, nil, code, &credentialRefusal{out}
	}
	var envelope struct {
		Result *listedEntries  `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	media, _, _ := mime.ParseMediaType(out.header.Get("Content-Type"))
	if media != "application/json" || json.Unmarshal(out.body.Bytes(), &envelope) != nil {
		return listedEntries{}, nil, "", fmt.Errorf("tool listing unavailable")
	}
	if len(envelope.Error) > 0 {
		return listedEntries{}, envelope.Error, out.refusalCode(), fmt.Errorf("tool listing denied")
	}
	if out.status != http.StatusOK || envelope.Result == nil {
		return listedEntries{}, nil, "", fmt.Errorf("tool listing unavailable")
	}
	return *envelope.Result, nil, "", nil
}

func renameTool(entry json.RawMessage, connection string, tool AccessPointTool) (json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	var name string
	if json.Unmarshal(entry, &fields) != nil || json.Unmarshal(fields["name"], &name) != nil || !tool.exposes(name) {
		return nil, false
	}
	if connection == "" {
		return entry, true
	}
	fields["name"], _ = json.Marshal(connection + toolNamespaceSeparator + name)
	renamed, err := json.Marshal(fields)
	return renamed, err == nil
}

func (h *ConnectedHandler) mcpToolsList(w http.ResponseWriter, r *http.Request, tenant string, call *accessPointCall, ap AccessPoint, connection string, id, rawParams json.RawMessage) {
	var params struct {
		Cursor *string         `json:"cursor"`
		Meta   json.RawMessage `json:"_meta"`
	}
	if len(rawParams) > 0 && string(rawParams) != "null" {
		decoder := json.NewDecoder(bytes.NewReader(rawParams))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&params) != nil {
			writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "tools/list accepts only cursor and optional object _meta", nil)
			return
		}
	}
	meta, metaOK := validMCPMeta(params.Meta)
	if !metaOK {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "params._meta must be an object", nil)
		return
	}
	if connection != "" {
		listed, rpcErr, refusal, err := h.managedList(r, call, connection, id, params.Cursor, meta)
		if writeMCPAuthorityFailure(w, id, err) || writeCredentialRefusal(w, id, err) {
			return
		}
		if len(rpcErr) > 0 {
			writeRPCMember(w, id, "error", refusal, rpcErr)
			return
		}
		if err != nil {
			writeRPCError(w, http.StatusOK, id, rpcInternalError, "TOOL_LISTING_UNAVAILABLE", err.Error(), nil)
			return
		}
		tool := ap.tool(connection)
		out := listedEntries{Tools: []json.RawMessage{}, NextCursor: listed.NextCursor}
		if upstreamMeta, ok := validMCPMeta(listed.Meta); ok && len(upstreamMeta) > 0 {
			var metaFields map[string]json.RawMessage
			if json.Unmarshal(upstreamMeta, &metaFields) == nil {
				delete(metaFields, codeModeMeta)
				if len(metaFields) > 0 {
					out.Meta, _ = json.Marshal(metaFields)
				}
			}
		}
		for _, entry := range listed.Tools {
			if kept, ok := renameTool(entry, "", *tool); ok {
				out.Tools = append(out.Tools, kept)
			}
		}
		writeRPCResult(w, http.StatusOK, id, out)
		return
	}
	if params.Cursor != nil {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "the aggregate endpoint returns a single page; cursors are not supported", nil)
		return
	}
	// Optional connection failures are omitted. A request-wide authority
	// failure terminates the aggregate, including already gathered entries.
	tools := []json.RawMessage{}
	var truncated []aggregateTruncation
	var upstreamMeta map[string]json.RawMessage
	if h.moduleEnabled("mcplex") {
		var err error
		tools, truncated, upstreamMeta, err = h.aggregateTools(r, call, ap, meta)
		if err != nil {
			if !writeMCPAuthorityFailure(w, id, err) && !writeCredentialRefusal(w, id, err) {
				writeRPCError(w, http.StatusServiceUnavailable, id, rpcInternalError, "TOOL_LISTING_UNAVAILABLE", "tool listing unavailable", nil)
			}
			return
		}
	}
	if code := call.codeMode; code != nil {
		if len(truncated) != 0 || len(tools) > aggregateMaxTools {
			writeRPCError(w, http.StatusServiceUnavailable, id, rpcInternalError, "TOOL_LISTING_UNAVAILABLE", "code mode requires a complete catalog", nil)
			return
		}
		writeRPCResult(w, http.StatusOK, id, map[string]any{
			"tools": tools,
			"_meta": map[string]any{codeModeMeta: map[string]any{"version": 1, "scope": code.scope, "revisions": code.revisions}},
		})
		return
	}
	if memTools := h.memoryMCPTools(r.Context(), r, tenant, ap); len(memTools) > 0 {
		tools = append(tools, memTools...)
	}
	result := map[string]any{"tools": tools}
	if len(upstreamMeta) > 0 || len(truncated) > 0 {
		merged := map[string]any{}
		for k, v := range upstreamMeta {
			if k == aggregateTruncationMeta {
				continue
			}
			merged[k] = v
		}
		if len(truncated) > 0 {
			merged[aggregateTruncationMeta] = truncated
		}
		if len(merged) > 0 {
			result["_meta"] = merged
		}
	}
	writeRPCResult(w, http.StatusOK, id, result)
}

func (h *ConnectedHandler) mcpToolsCall(w http.ResponseWriter, r *http.Request, tenant string, call *accessPointCall, ap AccessPoint, connection string, id, rawParams json.RawMessage) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      json.RawMessage `json:"_meta"`
		// Task augmentation is accepted and dropped: AIPlex declares no tasks
		// capability, so MCP 2025-11-25 says to run the request normally.
		Task json.RawMessage `json:"task"`
	}
	decoder := json.NewDecoder(bytes.NewReader(rawParams))
	decoder.DisallowUnknownFields()
	if len(rawParams) == 0 || decoder.Decode(&params) != nil || params.Name == "" {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "tools/call requires params.name and optional object arguments", nil)
		return
	}
	meta, metaOK := validMCPMeta(params.Meta)
	if !metaOK {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "params._meta must be an object", nil)
		return
	}
	if _, ok := validMCPMeta(params.Task); !ok {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "params.task must be an object", nil)
		return
	}
	target, name := connection, params.Name
	if connection == "" {
		before, after, found := strings.Cut(params.Name, toolNamespaceSeparator)
		if !found || before == "" || after == "" {
			writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "unknown tool: aggregate tool names are {connection}__{tool}", nil)
			return
		}
		if before == memoryMCPNamespace && call.codeMode != nil {
			writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "code mode supports connected tools only", nil)
			return
		}
		if before == memoryMCPNamespace {
			h.mcpMemoryToolCall(w, r, tenant, call, ap, id, after, params.Arguments)
			return
		}
		target, name = before, after
	}
	tool := ap.tool(target)
	if tool == nil || !tool.exposes(name) {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "unknown tool: "+params.Name, nil)
		return
	}
	if ap.QoS != nil && h.Quota == nil {
		writeRPCError(w, http.StatusOK, id, rpcInternalError, "QUOTA_UNAVAILABLE", "access point QoS requires quota enforcement, which is not configured", map[string]any{"reason": "quota_unavailable"})
		return
	}
	arguments := params.Arguments
	if len(bytes.TrimSpace(arguments)) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	callParams := map[string]any{"name": name, "arguments": arguments}
	if len(meta) > 0 {
		callParams["_meta"] = meta
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": callParams})
	if err != nil {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "tool arguments must be a JSON object", nil)
		return
	}
	out := h.invokeManagedTool(r, call, target, body)
	writeManagedToolResponse(w, id, out)
}

func (h *ConnectedHandler) mcpPrimitive(w http.ResponseWriter, r *http.Request, call *accessPointCall, ap AccessPoint, connection string, id, rawParams json.RawMessage, raw []byte) {
	if len(rawParams) > 0 && string(bytes.TrimSpace(rawParams)) != "null" {
		var envelope struct {
			Meta json.RawMessage `json:"_meta"`
		}
		if json.Unmarshal(rawParams, &envelope) == nil {
			if _, ok := validMCPMeta(envelope.Meta); !ok {
				writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "params._meta must be an object", nil)
				return
			}
		}
	}
	if _, err := toolexec.ParsePrimitiveRequest(raw); err != nil {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", err.Error(), nil)
		return
	}
	if ap.QoS != nil && h.Quota == nil {
		writeRPCError(w, http.StatusOK, id, rpcInternalError, "QUOTA_UNAVAILABLE", "access point QoS requires quota enforcement, which is not configured", map[string]any{"reason": "quota_unavailable"})
		return
	}
	out := h.invokeManagedTool(r, call, connection, raw)
	writeManagedToolResponse(w, id, out)
}

func writeManagedToolResponse(w http.ResponseWriter, id json.RawMessage, out *bufferedResponse) {
	if out.status == 0 {
		return
	}
	if retry := out.header.Get("Retry-After"); retry != "" {
		w.Header().Set("Retry-After", retry)
	}
	if attempt := out.header.Get("X-Aiplex-Attempt-ID"); attempt != "" {
		w.Header().Set("X-Aiplex-Attempt-ID", attempt)
	}
	if authChal := out.header.Get("WWW-Authenticate"); authChal != "" {
		w.Header().Set("WWW-Authenticate", authChal)
	}
	if elevID := out.header.Get(elevationHeaderID); elevID != "" {
		w.Header().Set(elevationHeaderID, elevID)
	}
	budgetDenied := nonRetryableQuotaExhaustion(out.status, out.refusalCode())
	if budgetDenied {
		w.Header().Set("X-Should-Retry", "false")
		for _, name := range []string{"X-Aiplex-Budget-ID", "X-Aiplex-Remaining", "X-Aiplex-Reservation"} {
			if value := out.header.Get(name); value != "" {
				w.Header().Set(name, value)
			}
		}
	}
	if topUp := sanitizeSelfServiceTopUpURL(out.header.Get("X-Aiplex-Top-Up-URL")); topUp != "" {
		w.Header().Set("X-Aiplex-Top-Up-URL", topUp)
	}
	if link := out.header.Get("Link"); link != "" {
		w.Header().Set("Link", link)
	}
	if writeMCPAuthorityFailure(w, id, out.authorityFailure()) {
		return
	}
	media, _, _ := mime.ParseMediaType(out.header.Get("Content-Type"))
	if out.status >= 200 && out.status < 300 {
		// The managed path validated that the response answers this id.
		w.Header().Set("Content-Type", out.header.Get("Content-Type"))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(out.status)
		_, _ = w.Write(out.body.Bytes())
		return
	}
	if media == "application/json" {
		var envelope struct {
			ID    json.RawMessage `json:"id"`
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(out.body.Bytes(), &envelope) == nil && len(envelope.Error) > 0 && bytes.Equal(envelope.ID, id) {
			// Governed denials keep their JSON-RPC error and request id.
			writeRPCMember(w, id, "error", out.refusalCode(), envelope.Error)
			return
		}
	}
	code := rpcInternalError
	switch {
	case out.status == http.StatusTooManyRequests:
		code = rpcQuotaExceeded
	case out.status == http.StatusForbidden:
		code = toolexec.RPCForbidden
	case out.status == http.StatusBadRequest || out.status == http.StatusNotFound:
		code = rpcInvalidParams
	}
	// Bodies here are server-defined refusals (the managed path never relays
	// an upstream error body); provider details are not exposed.
	refusal := out.refusalCode()
	reason, message, rawDetails, _ := aiplexErrorWithDetails(out.header.Get("Content-Type"), out.body.Bytes())
	if reason == "" {
		reason = refusal
	}
	data := map[string]any{"http_status": out.status, "reason": strings.ToLower(reason)}
	for k, v := range extractSafeNativeDetails(rawDetails) {
		if k == "reason" {
			data["detail_reason"] = v
		} else {
			data[k] = v
		}
	}
	if budgetDenied {
		data["automatic_retry"] = false
		for key, name := range map[string]string{
			"budget_id": "X-Aiplex-Budget-ID", "remaining": "X-Aiplex-Remaining", "reservation": "X-Aiplex-Reservation",
		} {
			if value := out.header.Get(name); value != "" {
				data[key] = value
			}
		}
	}
	if out.status == http.StatusTooManyRequests {
		if topUp := sanitizeSelfServiceTopUpURL(out.header.Get("X-Aiplex-Top-Up-URL")); topUp != "" {
			data["self_service_topup_url"] = topUp
		}
	}
	if dispatch, mayStillBeRunning, automaticRetry := aiplexToolDispatchMeta(out.header.Get("Content-Type"), out.body.Bytes()); dispatch != "" || mayStillBeRunning != nil || automaticRetry != nil {
		if dispatch != "" {
			data["dispatch"] = dispatch
			if dispatch == "unknown" {
				w.Header().Del("Retry-After")
			}
		}
		if mayStillBeRunning != nil {
			data["may_still_be_running"] = *mayStillBeRunning
		}
		if automaticRetry != nil {
			data["automatic_retry"] = *automaticRetry
		}
	}
	if message == "" {
		message = http.StatusText(out.status)
	}
	writeRPCError(w, http.StatusOK, id, code, refusal, message, data)
}
