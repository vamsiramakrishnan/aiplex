package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const memoryMCPNamespace = "aiplex_memory"

type mcpMemoryToolDef struct {
	op          string
	name        string
	description string
	annotations map[string]any
	inputSchema map[string]any
}

var builtInMemoryMCPTools = []mcpMemoryToolDef{
	{
		op:          "memory.get",
		name:        memoryMCPNamespace + toolNamespaceSeparator + "get",
		description: "Read a governed memory entry by namespace and key from AIPlex MemPlex.",
		annotations: map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"namespace": map[string]any{"type": "string", "description": "Memory namespace ID exposed on this access point."},
				"key":       map[string]any{"type": "string", "description": "Memory entry key."},
			},
			"required":             []string{"namespace", "key"},
			"additionalProperties": false,
		},
	},
	{
		op:          "memory.put",
		name:        memoryMCPNamespace + toolNamespaceSeparator + "put",
		description: "Store or update a governed memory entry in AIPlex MemPlex (screened by hooks and access policies).",
		annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"namespace":         map[string]any{"type": "string"},
				"key":               map[string]any{"type": "string"},
				"value":             map[string]any{"description": "Structured JSON payload (optional if text is provided)."},
				"text":              map[string]any{"type": "string", "description": "Text payload (optional if value is provided)."},
				"tags":              map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
				"ttl_seconds":       map[string]any{"type": "integer", "minimum": 1},
				"expected_revision": map[string]any{"type": "integer", "minimum": 0},
			},
			"required":             []string{"namespace", "key"},
			"additionalProperties": false,
		},
	},
	{
		op:          "memory.delete",
		name:        memoryMCPNamespace + toolNamespaceSeparator + "delete",
		description: "Delete a governed memory entry from AIPlex MemPlex.",
		annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": false},
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"namespace":         map[string]any{"type": "string"},
				"key":               map[string]any{"type": "string"},
				"expected_revision": map[string]any{"type": "integer", "minimum": 1},
			},
			"required":             []string{"namespace", "key"},
			"additionalProperties": false,
		},
	},
	{
		op:          "memory.list",
		name:        memoryMCPNamespace + toolNamespaceSeparator + "list",
		description: "List live entries in a governed AIPlex MemPlex namespace.",
		annotations: map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"namespace": map[string]any{"type": "string"},
				"prefix":    map[string]any{"type": "string"},
				"tag":       map[string]any{"type": "string"},
				"limit":     map[string]any{"type": "integer", "minimum": 1, "maximum": 500},
				"cursor":    map[string]any{"type": "string"},
			},
			"required":             []string{"namespace"},
			"additionalProperties": false,
		},
	},
	{
		op:          "memory.search",
		name:        memoryMCPNamespace + toolNamespaceSeparator + "search",
		description: "Search live entries in a governed AIPlex MemPlex namespace by lexical query and/or vector embedding.",
		annotations: map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"namespace":       map[string]any{"type": "string"},
				"query":           map[string]any{"type": "string"},
				"query_embedding": map[string]any{"type": "array", "items": map[string]any{"type": "number"}},
				"prefix":          map[string]any{"type": "string"},
				"tag":             map[string]any{"type": "string"},
				"limit":           map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
			},
			"required":             []string{"namespace"},
			"additionalProperties": false,
		},
	},
}

// memoryMCPTools returns projected MemPlex MCP tools for APs with attached namespaces
// when the caller is allowed access to at least one readable namespace.
func (h *ConnectedHandler) memoryMCPTools(ctx context.Context, r *http.Request, tenant string, ap AccessPoint) []json.RawMessage {
	if h == nil || h.MemPlex == nil || len(ap.MemoryNamespaces) == 0 || tenant == "" {
		return nil
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		return nil
	}
	var readableNS []*memplex.NamespaceSpec
	for _, nsID := range ap.MemoryNamespaces {
		ns, nErr := h.MemPlex.GetNamespace(ctx, caller, nsID)
		if nErr == nil && ns != nil {
			readableNS = append(readableNS, ns)
		}
	}
	if len(readableNS) == 0 {
		return nil
	}
	compiled, cErr := h.compiledAccessPolicies(ctx, tenant)
	if cErr != nil {
		// Fail closed: omit memory tools if policy cannot be loaded.
		return nil
	}
	apCaller := h.accessPolicyCaller(r)
	apFacts := accesspolicy.AccessPoint{ID: ap.ID, Labels: ap.Labels}
	now := h.now()

	out := make([]json.RawMessage, 0, len(builtInMemoryMCPTools))
	for _, def := range builtInMemoryMCPTools {
		anyVisible := false
		for _, ns := range readableNS {
			if len(compiled) == 0 || accesspolicy.VisibleCompiled(ctx, compiled, accesspolicy.EvalInput{
				Plane:       accesspolicy.PlaneMemory,
				Now:         now,
				Caller:      apCaller,
				AccessPoint: apFacts,
				Request: accesspolicy.RequestFacts{
					TenantID:  tenant,
					Method:    http.MethodPost,
					Path:      r.URL.Path,
					Operation: def.op,
					TraceID:   GetRequestID(r.Context()),
				},
				Memory: accesspolicy.MemoryFacts{
					Namespace:  ns.ID,
					Operation:  def.op,
					Visibility: string(ns.Visibility),
					Tags:       accessPolicyMapTags(ns.Tags),
				},
			}) {
				anyVisible = true
				break
			}
		}
		if !anyVisible {
			continue
		}
		entry := map[string]any{
			"name":        def.name,
			"description": def.description,
			"inputSchema": def.inputSchema,
			"annotations": def.annotations,
		}
		raw, mErr := json.Marshal(entry)
		if mErr == nil {
			out = append(out, raw)
		}
	}
	return out
}

func (h *ConnectedHandler) mcpMemoryToolCall(w http.ResponseWriter, r *http.Request, tenant string, call *accessPointCall, ap AccessPoint, id json.RawMessage, toolShortName string, rawArgs json.RawMessage) {
	if h == nil || h.MemPlex == nil || len(ap.MemoryNamespaces) == 0 {
		writeRPCError(w, http.StatusNotFound, id, rpcInvalidRequest, "MODULE_DISABLED", "memory tools are disabled", nil)
		return
	}
	if len(bytes.TrimSpace(rawArgs)) == 0 {
		rawArgs = json.RawMessage(`{}`)
	}
	var base struct {
		Namespace string `json:"namespace"`
	}
	if json.Unmarshal(rawArgs, &base) != nil || strings.TrimSpace(base.Namespace) == "" {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "arguments.namespace is required", nil)
		return
	}
	nsID := strings.TrimSpace(base.Namespace)
	if !ap.exposesMemory(nsID) {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "NOT_FOUND", "memory namespace is not exposed by this access point", nil)
		return
	}
	caller, cErr := h.sharingCaller(r, tenant)
	if cErr != nil {
		writeRPCError(w, http.StatusUnauthorized, id, toolexec.RPCForbidden, "UNAUTHENTICATED", "verified identity required", nil)
		return
	}

	op := "memory." + toolShortName
	recWriter := &bufferedResponse{header: http.Header{}}
	usageW, r, usage := h.beginUsage(recWriter, r, tenant, usageledger.PlaneMemory, nsID)
	defer func() {
		if usage != nil {
			usage.finish()
		}
	}()
	if usage != nil {
		usage.set(func(rec *usageledger.Record) {
			rec.Operation = op
			rec.ToolName = memoryMCPNamespace + toolNamespaceSeparator + toolShortName
		})
	}

	ns, err := h.MemPlex.GetNamespace(r.Context(), caller, nsID)
	if err != nil {
		errorcode.Set(usageW.Header(), memPlexRefusalCode(err))
		usageW.WriteHeader(memPlexHTTPStatus(err))
		writeMemPlexMCPError(w, id, err)
		return
	}

	var payload any
	var handled bool
	switch toolShortName {
	case "get":
		payload, err, handled = h.mcpMemoryGet(w, r, tenant, caller, ns, op, rawArgs, usage, id, usageW)
	case "put":
		payload, err, handled = h.mcpMemoryPut(w, r, tenant, caller, ns, op, rawArgs, usage, id, usageW)
	case "delete":
		payload, err, handled = h.mcpMemoryDelete(w, r, tenant, caller, ns, op, rawArgs, usage, id, usageW)
	case "list":
		payload, err, handled = h.mcpMemoryList(w, r, tenant, caller, ns, op, rawArgs, usage, id, usageW)
	case "search":
		payload, err, handled = h.mcpMemorySearch(w, r, tenant, caller, ns, op, rawArgs, usage, id, usageW)
	default:
		writeMemoryMCPInvalidParams(w, usageW, id, "unknown memory tool: "+toolShortName)
		return
	}
	if handled {
		return
	}

	if err != nil {
		errorcode.Set(usageW.Header(), memPlexRefusalCode(err))
		usageW.WriteHeader(memPlexHTTPStatus(err))
		writeMemPlexMCPError(w, id, err)
		return
	}
	usageW.WriteHeader(http.StatusOK)
	encoded, mErr := json.Marshal(payload)
	if mErr != nil {
		writeRPCError(w, http.StatusInternalServerError, id, rpcInternalError, "INTERNAL", "failed to encode memory result", nil)
		return
	}
	writeRPCResult(w, http.StatusOK, id, map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(encoded)}},
	})
}

func (h *ConnectedHandler) mcpMemoryGet(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, ns *memplex.NamespaceSpec, op string, rawArgs json.RawMessage, usage *usageCapture, id json.RawMessage, usageW http.ResponseWriter) (any, error, bool) {
	var args struct {
		Namespace string `json:"namespace"`
		Key       string `json:"key"`
	}
	if err := decodeJSONStrictBytes(rawArgs, &args); err != nil || strings.TrimSpace(args.Key) == "" {
		writeMemoryMCPInvalidParams(w, usageW, id, "memory get requires valid namespace and key")
		return nil, nil, true
	}
	if !h.enforceMemoryPolicyMCP(w, r, tenant, ns, args.Key, op, rawArgs, usage, id, usageW) {
		return nil, nil, true
	}
	entry, err := h.MemPlex.GetEntry(r.Context(), caller, ns.ID, args.Key)
	return entry, err, false
}

func (h *ConnectedHandler) mcpMemoryPut(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, ns *memplex.NamespaceSpec, op string, rawArgs json.RawMessage, usage *usageCapture, id json.RawMessage, usageW http.ResponseWriter) (any, error, bool) {
	var args struct {
		Namespace        string            `json:"namespace"`
		Key              string            `json:"key"`
		Value            json.RawMessage   `json:"value,omitempty"`
		Text             string            `json:"text,omitempty"`
		Tags             map[string]string `json:"tags,omitempty"`
		Embedding        []float32         `json:"embedding,omitempty"`
		TTLSeconds       int               `json:"ttl_seconds,omitempty"`
		ExpiresAt        *time.Time        `json:"expires_at,omitempty"`
		ExpectedRevision *uint64           `json:"expected_revision,omitempty"`
	}
	if err := decodeJSONStrictBytes(rawArgs, &args); err != nil || strings.TrimSpace(args.Key) == "" {
		writeMemoryMCPInvalidParams(w, usageW, id, "memory put requires valid namespace, key, and optional value/text")
		return nil, nil, true
	}
	if !h.enforceMemoryPolicyMCP(w, r, tenant, ns, args.Key, op, rawArgs, usage, id, usageW) {
		return nil, nil, true
	}
	entry, err := h.MemPlex.PutEntry(r.Context(), caller, memplex.PutEntryInput{
		Namespace:        ns.ID,
		Key:              args.Key,
		Value:            args.Value,
		Text:             args.Text,
		Tags:             args.Tags,
		Embedding:        args.Embedding,
		TTLSeconds:       args.TTLSeconds,
		ExpiresAt:        args.ExpiresAt,
		SourceRequestID:  GetRequestID(r.Context()),
		ExpectedRevision: args.ExpectedRevision,
	})
	return entry, err, false
}

func (h *ConnectedHandler) mcpMemoryDelete(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, ns *memplex.NamespaceSpec, op string, rawArgs json.RawMessage, usage *usageCapture, id json.RawMessage, usageW http.ResponseWriter) (any, error, bool) {
	var args struct {
		Namespace        string  `json:"namespace"`
		Key              string  `json:"key"`
		ExpectedRevision *uint64 `json:"expected_revision,omitempty"`
	}
	if err := decodeJSONStrictBytes(rawArgs, &args); err != nil || strings.TrimSpace(args.Key) == "" {
		writeMemoryMCPInvalidParams(w, usageW, id, "memory delete requires valid namespace and key")
		return nil, nil, true
	}
	if !h.enforceMemoryPolicyMCP(w, r, tenant, ns, args.Key, op, rawArgs, usage, id, usageW) {
		return nil, nil, true
	}
	var err error
	if args.ExpectedRevision != nil {
		err = h.MemPlex.DeleteEntry(r.Context(), caller, ns.ID, args.Key, *args.ExpectedRevision)
	} else {
		err = h.MemPlex.DeleteEntry(r.Context(), caller, ns.ID, args.Key)
	}
	if err != nil {
		return nil, err, false
	}
	return map[string]any{"deleted": true, "namespace": ns.ID, "key": args.Key}, nil, false
}

func (h *ConnectedHandler) mcpMemoryList(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, ns *memplex.NamespaceSpec, op string, rawArgs json.RawMessage, usage *usageCapture, id json.RawMessage, usageW http.ResponseWriter) (any, error, bool) {
	var args struct {
		Namespace string            `json:"namespace"`
		Prefix    string            `json:"prefix,omitempty"`
		Tag       string            `json:"tag,omitempty"`
		Tags      map[string]string `json:"tags,omitempty"`
		Limit     int               `json:"limit,omitempty"`
		Cursor    string            `json:"cursor,omitempty"`
	}
	if err := decodeJSONStrictBytes(rawArgs, &args); err != nil {
		writeMemoryMCPInvalidParams(w, usageW, id, "invalid memory list arguments")
		return nil, nil, true
	}
	if !h.enforceMemoryPolicyMCP(w, r, tenant, ns, "", op, rawArgs, usage, id, usageW) {
		return nil, nil, true
	}
	page, err := h.MemPlex.ListEntries(r.Context(), caller, memplex.ListEntriesQuery{
		Namespace: ns.ID,
		Prefix:    args.Prefix,
		Tag:       args.Tag,
		Tags:      args.Tags,
		Limit:     args.Limit,
		Cursor:    args.Cursor,
	})
	return page, err, false
}

func (h *ConnectedHandler) mcpMemorySearch(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, ns *memplex.NamespaceSpec, op string, rawArgs json.RawMessage, usage *usageCapture, id json.RawMessage, usageW http.ResponseWriter) (any, error, bool) {
	var args struct {
		Namespace      string            `json:"namespace"`
		Query          string            `json:"query,omitempty"`
		QueryEmbedding []float32         `json:"query_embedding,omitempty"`
		Prefix         string            `json:"prefix,omitempty"`
		Tag            string            `json:"tag,omitempty"`
		Tags           map[string]string `json:"tags,omitempty"`
		Limit          int               `json:"limit,omitempty"`
	}
	if err := decodeJSONStrictBytes(rawArgs, &args); err != nil {
		writeMemoryMCPInvalidParams(w, usageW, id, "invalid memory search arguments")
		return nil, nil, true
	}
	if !h.enforceMemoryPolicyMCP(w, r, tenant, ns, "", op, rawArgs, usage, id, usageW) {
		return nil, nil, true
	}
	res, err := h.MemPlex.SearchEntries(r.Context(), caller, memplex.SearchQuery{
		Namespace:      ns.ID,
		Query:          args.Query,
		QueryEmbedding: args.QueryEmbedding,
		Prefix:         args.Prefix,
		Tag:            args.Tag,
		Tags:           args.Tags,
		Limit:          args.Limit,
	})
	if err != nil {
		return nil, err, false
	}
	if res == nil {
		res = []memplex.SearchResult{}
	}
	return map[string]any{"results": res}, nil, false
}

func (h *ConnectedHandler) enforceMemoryPolicyMCP(w http.ResponseWriter, r *http.Request, tenant string, ns *memplex.NamespaceSpec, key, op string, rawArgs []byte, usage *usageCapture, id json.RawMessage, usageW http.ResponseWriter) bool {
	_, ch, stepErr := h.evaluateMemoryAccessPolicy(r.Context(), r, tenant, ns, key, op, rawArgs, usage)
	if stepErr == nil {
		return true
	}
	usageW.WriteHeader(stepErr.Status)
	for k, v := range stepErr.Headers {
		if k != "" && v != "" {
			w.Header().Set(k, v)
		}
	}
	data := map[string]any{
		"http_status": stepErr.Status,
		"reason":      strings.ToLower(stepErr.Code),
	}
	if ch != nil {
		data["elevation_id"] = ch.ElevationID
		data["policy_id"] = ch.PolicyID
		data["expires_at"] = ch.ExpiresAt
	}
	writeRPCError(w, http.StatusOK, id, toolexec.RPCForbidden, stepErr.Code, stepErr.Message, data)
	return false
}

func decodeJSONStrictBytes(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		return errors.New("trailing JSON")
	}
	return nil
}

func memPlexHTTPStatus(err error) int {
	switch {
	case errors.Is(err, memplex.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, memplex.ErrAlreadyExists), errors.Is(err, memplex.ErrConflict):
		return http.StatusConflict
	case errors.Is(err, memplex.ErrHookDenied), errors.Is(err, memplex.ErrForbidden), errors.Is(err, sharing.ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, memplex.ErrUnauthorized), errors.Is(err, sharing.ErrUnauthorized):
		return http.StatusUnauthorized
	case errors.Is(err, memplex.ErrCapacityExceeded):
		return http.StatusTooManyRequests
	case errors.Is(err, memplex.ErrInvalid):
		return http.StatusBadRequest
	default:
		return http.StatusServiceUnavailable
	}
}

func writeMemoryMCPInvalidParams(w, usageW http.ResponseWriter, id json.RawMessage, message string) {
	errorcode.Set(usageW.Header(), "INVALID_PARAMS")
	usageW.WriteHeader(http.StatusBadRequest)
	writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", message, nil)
}

func memPlexRefusalCode(err error) string {
	switch {
	case errors.Is(err, memplex.ErrNotFound):
		return "NOT_FOUND"
	case errors.Is(err, memplex.ErrHookDenied):
		return "HOOK_DENIED"
	case errors.Is(err, memplex.ErrForbidden), errors.Is(err, sharing.ErrForbidden):
		return "FORBIDDEN"
	case errors.Is(err, memplex.ErrUnauthorized), errors.Is(err, sharing.ErrUnauthorized):
		return "UNAUTHENTICATED"
	case errors.Is(err, memplex.ErrCapacityExceeded):
		return "MEMORY_CAPACITY_EXCEEDED"
	case errors.Is(err, memplex.ErrAlreadyExists), errors.Is(err, memplex.ErrConflict):
		return "CONFLICT"
	case errors.Is(err, memplex.ErrInvalid):
		return "INVALID_PARAMS"
	default:
		return "MEMPLEX_UNAVAILABLE"
	}
}

func writeMemPlexMCPError(w http.ResponseWriter, id json.RawMessage, err error) {
	status := memPlexHTTPStatus(err)
	rpcCode := rpcInternalError
	code := memPlexRefusalCode(err)
	switch {
	case errors.Is(err, memplex.ErrNotFound):
		rpcCode = rpcInvalidParams
	case errors.Is(err, memplex.ErrHookDenied):
		rpcCode = toolexec.RPCForbidden
	case errors.Is(err, memplex.ErrForbidden), errors.Is(err, sharing.ErrForbidden), errors.Is(err, memplex.ErrUnauthorized), errors.Is(err, sharing.ErrUnauthorized):
		rpcCode = toolexec.RPCForbidden
	case errors.Is(err, memplex.ErrCapacityExceeded):
		rpcCode = rpcQuotaExceeded
	case errors.Is(err, memplex.ErrAlreadyExists), errors.Is(err, memplex.ErrConflict), errors.Is(err, memplex.ErrInvalid):
		rpcCode = rpcInvalidParams
	}
	writeRPCError(w, http.StatusOK, id, rpcCode, code, err.Error(), map[string]any{"http_status": status, "reason": strings.ToLower(code)})
}
