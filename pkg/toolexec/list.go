package toolexec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// ListedTool is the authorization-relevant view of one upstream tools/list
// entry. ReadOnlyHint is nil when the server did not declare the annotation.
type ListedTool struct {
	Name         string
	ReadOnlyHint *bool
	// The other MCP annotation hints; nil when the server did not declare them.
	DestructiveHint, IdempotentHint, OpenWorldHint *bool
}

// ListOptions governs tools/list. Listing is discovery: it is authorized and
// filtered but not quota-metered. Isolated sessions never persist across pages.
type ListOptions struct {
	// Authorize runs before any credential is acquired.
	Authorize func(context.Context, contracts.RequestContext, Connection) error
	// Observe receives every well-formed upstream entry before filtering, so
	// the host can record gateway-observed annotations.
	Observe func(context.Context, contracts.RequestContext, []ListedTool)
	// Visible decides whether the caller may see (and so call) a tool.
	Visible func(context.Context, contracts.RequestContext, ListedTool) bool
}

func isListRequest(body []byte) bool {
	if validateJSON(body) != nil {
		return false
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil || top == nil {
		return false
	}
	if _, bad := hasCaseVariantKey(top, "jsonrpc", "id", "method", "params"); bad {
		return false
	}
	var method string
	return json.Unmarshal(top["method"], &method) == nil && method == "tools/list"
}

func parseListRequest(body []byte) (json.RawMessage, error) {
	top, rawID, method, err := decodeStrictRPCEnvelope(body)
	if err != nil || method != "tools/list" {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("a single JSON-RPC 2.0 tools/list request is required")
	}
	params, present, err := decodeStrictObjectKeys(top["params"], true, "cursor", "_meta")
	if err != nil {
		return nil, fmt.Errorf("a single JSON-RPC 2.0 tools/list request is required")
	}
	if present {
		if rawCursor, ok := params["cursor"]; ok {
			var cursor *string
			if json.Unmarshal(rawCursor, &cursor) != nil {
				return nil, fmt.Errorf("a single JSON-RPC 2.0 tools/list request is required")
			}
			if cursor != nil && len(*cursor) > 4096 {
				return nil, fmt.Errorf("tools/list cursor is too long")
			}
		}
		if err := validateOptionalMeta(params["_meta"]); err != nil {
			return nil, err
		}
	}
	return append(json.RawMessage(nil), rawID...), nil
}

func (g *Gateway) credential(ctx context.Context) (Credential, error) {
	if g.options.Credentials != nil {
		credential, err := g.options.Credentials(ctx)
		if err != nil || credential == nil {
			return nil, errors.New("tool credential unavailable")
		}
		return credential, nil
	}
	token, err := g.options.TokenSource.Token(ctx)
	if err != nil || !validBearer(token) {
		return nil, errors.New("operator tool credential unavailable")
	}
	return bearerToken(token), nil
}

func (g *Gateway) upstreamRequestWithSession(ctx context.Context, method string, body []byte, sessionID string) (Credential, *http.Request, error) {
	credential, err := g.credential(ctx)
	if err != nil {
		return nil, nil, err
	}
	upstream, err := http.NewRequestWithContext(ctx, method, g.connection.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	if method == http.MethodPost {
		upstream.Header.Set("Content-Type", "application/json")
	}
	upstream.Header.Set("Accept", "application/json")
	if g.connection.streamable() {
		upstream.Header.Set("Accept", "application/json, text/event-stream")
	}
	upstream.Header.Set("MCP-Protocol-Version", g.connection.ProtocolVersion)
	if sessionID != "" {
		upstream.Header.Set("MCP-Session-Id", sessionID)
	}
	if err = credential.Apply(upstream); err != nil {
		return nil, nil, err
	}
	return credential, upstream, nil
}

func (g *Gateway) unauthorized(ctx context.Context, response *http.Response, credential Credential) {
	if response.StatusCode == http.StatusUnauthorized && g.options.Unauthorized != nil {
		g.options.Unauthorized(ctx, credential)
	}
}

// rpcDenied reports an authorization denial as a JSON-RPC error that keeps the
// caller's request ID. Upstream challenges and bodies never reach it.
func rpcDenied(w http.ResponseWriter, id json.RawMessage, err error) {
	code, reason, message, rule := RPCForbidden, "denied", "tool invocation denied", ""
	status := http.StatusForbidden
	var denial *Denial
	var details map[string]string
	var headers map[string]string
	if errors.As(err, &denial) {
		if denial.Status >= 400 && denial.Status <= 599 {
			status = denial.Status
		}
		if denial.Code != 0 {
			code = denial.Code
		}
		if denial.Reason != "" {
			reason = denial.Reason
		}
		if denial.Message != "" {
			message = denial.Message
		}
		rule = denial.Rule
		details = denial.Details
		headers = denial.Headers
	}
	type rpcError struct {
		Code    int               `json:"code"`
		Message string            `json:"message"`
		Data    map[string]string `json:"data"`
	}
	data := map[string]string{"reason": reason}
	if rule != "" {
		data["rule"] = rule
	}
	for k, v := range details {
		if k != "" && v != "" {
			data[k] = v
		}
	}
	body, _ := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   rpcError        `json:"error"`
	}{"2.0", id, rpcError{code, message, data}})
	for k, v := range headers {
		if k != "" && v != "" && !strings.ContainsAny(k, "\r\n") && !strings.ContainsAny(v, "\r\n") {
			w.Header().Set(k, v)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	// The denial's reason is the producer's own token (hook_denied, scope,
	// tool_policy_denied...); its upper-case form is the refusal's code.
	errorcode.Set(w.Header(), strings.ToUpper(reason))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (g *Gateway) verifyListSchemaPins(ctx context.Context, w http.ResponseWriter, id json.RawMessage, entries []json.RawMessage) bool {
	if g.options.SchemaPin == nil || g.options.SchemaPin.Mode == SchemaPinModeOff {
		return true
	}
	drifts, err := VerifyToolList(entries, *g.options.SchemaPin)
	if len(drifts) > 0 && g.options.OnSchemaDrift != nil {
		g.options.OnSchemaDrift(ctx, g.Connection(), append([]SchemaDrift(nil), drifts...))
	}
	if err != nil {
		var driftErr *SchemaDriftError
		if errors.As(err, &driftErr) {
			rpcDenied(w, id, &Denial{
				Status:  http.StatusBadGateway,
				Code:    RPCForbidden,
				Reason:  "tool_schema_drift",
				Message: "upstream tool schema failed pin verification",
			})
			return false
		}
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return false
	}
	return true
}

func (g *Gateway) serveList(w http.ResponseWriter, r *http.Request, trusted contracts.RequestContext, body []byte, reqSessionID string, owner SessionOwner) {
	id, err := parseListRequest(body)
	if err != nil {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	if g.options.AuthorizePrimitive != nil {
		primReq, primErr := parsePrimitiveRequest(body, g.options.MaxBodyBytes)
		if primErr != nil {
			errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", primErr.Error())
			return
		}
		if err = g.options.AuthorizePrimitive(r.Context(), copyContext(trusted), g.Connection(), copyPrimitiveRequest(primReq)); err != nil {
			var failure *execution.StatusError
			if errors.As(err, &failure) {
				executionError(w, err, "tool authorization unavailable")
				return
			}
			rpcDenied(w, id, err)
			return
		}
	}
	list := g.options.List
	if list.Authorize == nil || list.Visible == nil {
		errorcode.Refuse(w, http.StatusServiceUnavailable, "TOOL_LISTING_UNAVAILABLE", "tool listing is unavailable")
		return
	}
	if err = list.Authorize(r.Context(), copyContext(trusted), g.Connection()); err != nil {
		var failure *execution.StatusError
		if errors.As(err, &failure) {
			executionError(w, err, "tool authorization unavailable")
			return
		}
		rpcDenied(w, id, err)
		return
	}
	upstreamBody, err := withTraceMeta(r.Context(), body)
	if err != nil {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	reqSessionID, closeSession, ok := g.operationSession(r.Context(), w, reqSessionID)
	if !ok {
		return
	}
	defer closeSession()
	// Listing only reads: a transport failure may be retried (retry.go).
	credential, response, err := g.sendWithSession(r.Context(), http.MethodPost, upstreamBody, true, reqSessionID)
	if err != nil {
		if _, ok := err.(errCredential); ok {
			errorcode.Refuse(w, http.StatusServiceUnavailable, "CREDENTIAL_UNAVAILABLE", "operator tool credential unavailable")
			return
		}
		var failure *execution.StatusError
		if errors.As(err, &failure) {
			executionError(w, err, "tool authorization changed")
			return
		}
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_UNAVAILABLE", "tool upstream unavailable")
		return
	}
	defer response.Body.Close()
	g.unauthorized(r.Context(), response, credential)
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, g.options.MaxResponseBytes+1))
	media, _, mediaErr := mime.ParseMediaType(response.Header.Get("Content-Type"))
	respSessionID := response.Header.Get("MCP-Session-Id")
	sessionHeaderValid := g.upstreamSessionAllowed(reqSessionID, response.Header)
	var message []byte
	switch {
	case readErr != nil || int64(len(raw)) > g.options.MaxResponseBytes || mediaErr != nil || response.StatusCode < 200 || response.StatusCode > 299 || !sessionHeaderValid:
	case media == "application/json" && ValidateResponse(raw, id) == nil:
		message = raw
	case media == "text/event-stream" && g.connection.streamable():
		message, _ = streamTerminal(raw, id)
	}
	if message == nil {
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return
	}
	g.writeFilteredListResponse(r.Context(), w, trusted, list, id, message, owner, reqSessionID, respSessionID)
}

func (g *Gateway) writeFilteredListResponse(ctx context.Context, w http.ResponseWriter, trusted contracts.RequestContext, list *ListOptions, id json.RawMessage, message []byte, owner SessionOwner, reqSessionID, respSessionID string) {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(message, &envelope) != nil || envelope == nil {
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return
	}
	if _, bad := hasCaseVariantKey(envelope, "result", "error"); bad {
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return
	}
	if rawErr, hasErr := envelope["error"]; hasErr {
		if !g.finishResponseSession(ctx, w, owner, reqSessionID, respSessionID) {
			return
		}
		writeRPC(w, id, "error", rawErr)
		return
	}
	var result map[string]json.RawMessage
	var entries []json.RawMessage
	if json.Unmarshal(envelope["result"], &result) != nil || result == nil {
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return
	}
	if _, bad := hasCaseVariantKey(result, "tools"); bad || json.Unmarshal(result["tools"], &entries) != nil || len(entries) > 4096 {
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return
	}
	if !g.verifyListSchemaPins(ctx, w, id, entries) {
		return
	}
	observed, visible, err := filterListedTools(ctx, trusted, list, entries)
	if err != nil {
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return
	}
	if list.Observe != nil {
		list.Observe(ctx, copyContext(trusted), observed)
	}
	visibleJSON, err := json.Marshal(visible)
	if err != nil {
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return
	}
	result["tools"] = visibleJSON
	encoded, err := json.Marshal(result)
	if err != nil {
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return
	}
	if !g.finishResponseSession(ctx, w, owner, reqSessionID, respSessionID) {
		return
	}
	writeRPC(w, id, "result", encoded)
}

func filterListedTools(ctx context.Context, trusted contracts.RequestContext, list *ListOptions, entries []json.RawMessage) ([]ListedTool, []json.RawMessage, error) {
	observed := make([]ListedTool, 0, len(entries))
	visible := make([]json.RawMessage, 0, len(entries))
	for _, entry := range entries {
		listed, ok, err := parseListedTool(entry)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue // An entry that cannot be authorized is never forwarded.
		}
		observed = append(observed, listed)
		if list.Visible(ctx, copyContext(trusted), listed) {
			visible = append(visible, entry)
		}
	}
	return observed, visible, nil
}

func parseListedTool(entry json.RawMessage) (ListedTool, bool, error) {
	var toolMap map[string]json.RawMessage
	if json.Unmarshal(entry, &toolMap) != nil || toolMap == nil {
		return ListedTool{}, false, nil
	}
	if _, bad := hasCaseVariantKey(toolMap, "name", "annotations"); bad {
		return ListedTool{}, false, fmt.Errorf("ambiguous tool entry field")
	}
	var name string
	if json.Unmarshal(toolMap["name"], &name) != nil || !toolName.MatchString(name) {
		return ListedTool{}, false, nil
	}
	listed := ListedTool{Name: name}
	rawAnn, hasAnn := toolMap["annotations"]
	if !hasAnn || bytes.Equal(bytes.TrimSpace(rawAnn), []byte("null")) {
		return listed, true, nil
	}
	var annMap map[string]json.RawMessage
	if json.Unmarshal(rawAnn, &annMap) != nil || annMap == nil {
		return ListedTool{}, false, nil
	}
	if _, bad := hasCaseVariantKey(annMap, "readOnlyHint", "destructiveHint", "idempotentHint", "openWorldHint"); bad {
		return ListedTool{}, false, fmt.Errorf("ambiguous tool annotation field")
	}
	var ok bool
	if listed.ReadOnlyHint, ok = decodeOptionalBool(annMap, "readOnlyHint"); !ok {
		return ListedTool{}, false, nil
	}
	if listed.DestructiveHint, ok = decodeOptionalBool(annMap, "destructiveHint"); !ok {
		return ListedTool{}, false, nil
	}
	if listed.IdempotentHint, ok = decodeOptionalBool(annMap, "idempotentHint"); !ok {
		return ListedTool{}, false, nil
	}
	if listed.OpenWorldHint, ok = decodeOptionalBool(annMap, "openWorldHint"); !ok {
		return ListedTool{}, false, nil
	}
	return listed, true, nil
}

func decodeOptionalBool(obj map[string]json.RawMessage, key string) (*bool, bool) {
	raw, ok := obj[key]
	if !ok {
		return nil, true
	}
	var val *bool
	if json.Unmarshal(raw, &val) != nil {
		return nil, false
	}
	return val, true
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, member string, value json.RawMessage) {
	body, _ := json.Marshal(map[string]json.RawMessage{"jsonrpc": json.RawMessage(`"2.0"`), "id": id, member: value})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
