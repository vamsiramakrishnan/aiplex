package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const maxMemPlexRequestBytes = 1 << 20

// DefaultMemPlexHook returns the baseline pre-write content screening and PII
// redaction hook backed by pkg/hooks built-in rules.
func DefaultMemPlexHook() memplex.HookFunc {
	redact, err := hooks.NewRedactor(hooks.DefaultMemoryRedactConfig())
	return func(ctx context.Context, text string) (string, bool, string, error) {
		if err := ctx.Err(); err != nil {
			return "", true, "context_canceled", err
		}
		if err != nil {
			return "", true, "hook_unavailable", err
		}
		redacted, deniedRule := redact(text)
		if deniedRule != "" {
			return "", true, "secret_detected:" + deniedRule, nil
		}
		return redacted, false, "", nil
	}
}

// MemPlexHandler serves MemPlex control-plane (/api/v1/memory/...) and
// access-point (/ap/{apid}/memory/...) endpoints.
type MemPlexHandler struct {
	Connected *ConnectedHandler
}

// NewMemPlexHandler constructs a MemPlexHandler backed by connected.
func NewMemPlexHandler(connected *ConnectedHandler) *MemPlexHandler {
	return &MemPlexHandler{Connected: connected}
}

// MountControlPlane registers tenant-scoped MemPlex routes under /api/v1.
func (h *MemPlexHandler) MountControlPlane(r chi.Router) {
	if h == nil || r == nil {
		return
	}
	r.Route("/memory", func(r chi.Router) {
		r.Post("/namespaces", h.CreateNamespace)
		r.Get("/namespaces", h.ListNamespaces)
		r.Get("/namespaces/{id}", h.GetNamespace)
		r.Put("/namespaces/{id}", h.UpdateNamespace)
		r.Put("/namespaces/{id}/shares", h.UpdateShares)
		r.Delete("/namespaces/{id}", h.DeleteNamespace)
		r.Get("/namespaces/{id}/entries", h.ListEntries)
		r.Get("/namespaces/{id}/entries/*", h.GetEntry)
		r.Put("/namespaces/{id}/entries/*", h.PutEntry)
		r.Delete("/namespaces/{id}/entries/*", h.DeleteEntry)
		r.Post("/namespaces/{id}/search", h.SearchEntries)
	})
}

// MountAccessPoint registers access-point-scoped MemPlex data-plane routes under /ap/{apid}.
func (h *MemPlexHandler) MountAccessPoint(r chi.Router) {
	if h == nil || r == nil {
		return
	}
	r.Route("/memory/{namespace}", func(r chi.Router) {
		r.Get("/entries", h.APListEntries)
		r.Get("/entries/*", h.APGetEntry)
		r.Put("/entries/*", h.APPutEntry)
		r.Delete("/entries/*", h.APDeleteEntry)
		r.Post("/search", h.APSearchEntries)
	})
}

func (h *MemPlexHandler) service() *memplex.Service {
	if h == nil || h.Connected == nil {
		return nil
	}
	return h.Connected.MemPlex
}

func (h *MemPlexHandler) resolveCaller(w http.ResponseWriter, r *http.Request) (string, sharing.Caller, bool) {
	if h == nil || h.Connected == nil || h.Connected.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "MEMPLEX_UNAVAILABLE", "memory service is unavailable")
		return "", sharing.Caller{}, false
	}
	tenant, ok := h.Connected.tenant(w, r)
	if !ok {
		return "", sharing.Caller{}, false
	}
	if h.service() == nil {
		Error(w, r, http.StatusServiceUnavailable, "MEMPLEX_UNAVAILABLE", "memory service is unavailable")
		return "", sharing.Caller{}, false
	}
	caller, err := h.Connected.sharingCaller(r, tenant)
	if err != nil {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return "", sharing.Caller{}, false
	}
	return tenant, caller, true
}

func writeMemPlexError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, memplex.ErrNotFound):
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "memory resource not found")
	case errors.Is(err, memplex.ErrAlreadyExists):
		Error(w, r, http.StatusConflict, "ALREADY_EXISTS", "memory namespace already exists")
	case errors.Is(err, memplex.ErrConflict):
		Error(w, r, http.StatusConflict, "CONFLICT", "revision conflict")
	case errors.Is(err, memplex.ErrHookDenied):
		Error(w, r, http.StatusForbidden, "HOOK_DENIED", err.Error())
	case errors.Is(err, memplex.ErrCapacityExceeded):
		Error(w, r, http.StatusTooManyRequests, "MEMORY_CAPACITY_EXCEEDED", err.Error())
	case errors.Is(err, memplex.ErrForbidden), errors.Is(err, sharing.ErrForbidden):
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "caller lacks required memory permission")
	case errors.Is(err, memplex.ErrUnauthorized), errors.Is(err, sharing.ErrUnauthorized):
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
	case errors.Is(err, memplex.ErrInvalid), errors.Is(err, sharing.ErrInvalidOwner), errors.Is(err, sharing.ErrInvalidGrant), errors.Is(err, sharing.ErrInvalidVisibility):
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
	default:
		Error(w, r, http.StatusServiceUnavailable, "MEMPLEX_UNAVAILABLE", "memory operation failed")
	}
}

func parseTagsParam(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	out := map[string]string{}
	for _, pair := range strings.Split(raw, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			k, v, ok = strings.Cut(pair, ":")
		}
		if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return nil, errors.New("tags filter must use key=value pairs")
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}

func memEntryKeyParam(r *http.Request) (string, error) {
	raw := strings.TrimPrefix(chi.URLParam(r, "*"), "/")
	if raw == "" {
		return "", errors.New("entry key is required")
	}
	if decoded, err := url.PathUnescape(raw); err == nil {
		raw = decoded
	}
	return raw, nil
}

func parseOptionalRevisionHeader(r *http.Request) (*uint64, error) {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	if raw == "" {
		return nil, nil
	}
	raw = strings.Trim(raw, `"`)
	rev, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return nil, errors.New("If-Match must be an integer revision")
	}
	return &rev, nil
}

type createMemoryNamespaceRequest struct {
	ID                string             `json:"id"`
	DisplayName       string             `json:"display_name,omitempty"`
	Description       string             `json:"description,omitempty"`
	Visibility        sharing.Visibility `json:"visibility,omitempty"`
	Owner             sharing.Owner      `json:"owner,omitempty"`
	Grants            []sharing.Grant    `json:"grants,omitempty"`
	MaxEntries        int                `json:"max_entries,omitempty"`
	MaxValueBytes     int                `json:"max_value_bytes,omitempty"`
	DefaultTTLSeconds int                `json:"default_ttl_seconds,omitempty"`
	MaxTTLSeconds     int                `json:"max_ttl_seconds,omitempty"`
	Tags              map[string]string  `json:"tags,omitempty"`
	EnableHooks       *bool              `json:"enable_hooks,omitempty"`
}

// CreateNamespace handles POST /api/v1/memory/namespaces.
func (h *MemPlexHandler) CreateNamespace(w http.ResponseWriter, r *http.Request) {
	tenant, caller, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	var req createMemoryNamespaceRequest
	if err := decodeStrictControlJSON(r, maxMemPlexRequestBytes, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	ns, err := h.service().CreateNamespace(r.Context(), caller, memplex.NamespaceSpec{
		ID:                strings.TrimSpace(req.ID),
		TenantID:          tenant,
		DisplayName:       req.DisplayName,
		Description:       req.Description,
		Visibility:        req.Visibility,
		Owner:             req.Owner,
		Grants:            req.Grants,
		MaxEntries:        req.MaxEntries,
		MaxValueBytes:     req.MaxValueBytes,
		DefaultTTLSeconds: req.DefaultTTLSeconds,
		MaxTTLSeconds:     req.MaxTTLSeconds,
		Tags:              req.Tags,
		EnableHooks:       req.EnableHooks,
	})
	if err != nil {
		writeMemPlexError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusCreated, ns)
}

// ListNamespaces handles GET /api/v1/memory/namespaces.
func (h *MemPlexHandler) ListNamespaces(w http.ResponseWriter, r *http.Request) {
	_, caller, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	tags, err := parseTagsParam(q.Get("tags"))
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_QUERY", err.Error())
		return
	}
	list, err := h.service().ListNamespaces(r.Context(), caller, memplex.ListNamespacesFilter{
		OwnerPrincipalID: strings.TrimSpace(q.Get("owner_principal_id")),
		OwnerGroup:       strings.TrimSpace(q.Get("owner_group")),
		Visibility:       sharing.Visibility(strings.TrimSpace(q.Get("visibility"))),
		Tags:             tags,
		Query:            strings.TrimSpace(q.Get("q")),
	})
	if err != nil {
		writeMemPlexError(w, r, err)
		return
	}
	if list == nil {
		list = []*memplex.NamespaceSpec{}
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, map[string]any{"namespaces": list})
}

// GetNamespace handles GET /api/v1/memory/namespaces/{id}.
func (h *MemPlexHandler) GetNamespace(w http.ResponseWriter, r *http.Request) {
	_, caller, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	ns, err := h.service().GetNamespace(r.Context(), caller, idParam(r))
	if err != nil {
		writeMemPlexError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, ns)
}

// UpdateNamespace handles PUT /api/v1/memory/namespaces/{id}.
func (h *MemPlexHandler) UpdateNamespace(w http.ResponseWriter, r *http.Request) {
	_, caller, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	var in memplex.UpdateNamespaceInput
	if err := decodeStrictControlJSON(r, maxMemPlexRequestBytes, &in); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	if revPtr, err := parseOptionalRevisionHeader(r); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	} else if revPtr != nil && in.ExpectedRevision == 0 {
		in.ExpectedRevision = *revPtr
	}
	ns, err := h.service().UpdateNamespace(r.Context(), caller, idParam(r), in)
	if err != nil {
		writeMemPlexError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, ns)
}

type updateMemorySharesRequest struct {
	ExpectedRevision uint64             `json:"expected_revision,omitempty"`
	Visibility       sharing.Visibility `json:"visibility"`
	Grants           []sharing.Grant    `json:"grants,omitempty"`
	Owner            *sharing.Owner     `json:"owner,omitempty"`
}

// UpdateShares handles PUT /api/v1/memory/namespaces/{id}/shares.
func (h *MemPlexHandler) UpdateShares(w http.ResponseWriter, r *http.Request) {
	_, caller, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	var req updateMemorySharesRequest
	if err := decodeStrictControlJSON(r, maxMemPlexRequestBytes, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	expRev := req.ExpectedRevision
	if revPtr, err := parseOptionalRevisionHeader(r); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	} else if revPtr != nil && expRev == 0 {
		expRev = *revPtr
	}
	ns, err := h.service().ShareNamespace(r.Context(), caller, idParam(r), expRev, req.Visibility, req.Grants, req.Owner)
	if err != nil {
		writeMemPlexError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, ns)
}

// DeleteNamespace handles DELETE /api/v1/memory/namespaces/{id}.
func (h *MemPlexHandler) DeleteNamespace(w http.ResponseWriter, r *http.Request) {
	_, caller, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	var expRev uint64
	if revPtr, err := parseOptionalRevisionHeader(r); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	} else if revPtr != nil {
		expRev = *revPtr
	}
	if err := h.service().DeleteNamespace(r.Context(), caller, idParam(r), expRev); err != nil {
		writeMemPlexError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type putMemoryEntryRequest struct {
	Value            json.RawMessage   `json:"value,omitempty"`
	Text             string            `json:"text,omitempty"`
	Tags             map[string]string `json:"tags,omitempty"`
	Embedding        []float32         `json:"embedding,omitempty"`
	TTLSeconds       int               `json:"ttl_seconds,omitempty"`
	ExpiresAt        *time.Time        `json:"expires_at,omitempty"`
	ExpectedRevision *uint64           `json:"expected_revision,omitempty"`
}

func (h *MemPlexHandler) handleListEntries(w http.ResponseWriter, r *http.Request, caller sharing.Caller, ns string, usage *usageCapture) {
	q := r.URL.Query()
	tags, err := parseTagsParam(q.Get("tags"))
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_QUERY", err.Error())
		return
	}
	lim := 0
	if rawLim := strings.TrimSpace(q.Get("limit")); rawLim != "" {
		parsed, pErr := strconv.Atoi(rawLim)
		if pErr != nil || parsed < 1 {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "limit must be a positive integer")
			return
		}
		lim = parsed
	}
	if usage != nil {
		usage.set(func(rec *usageledger.Record) { rec.Operation = "memory.list" })
	}
	page, err := h.service().ListEntries(r.Context(), caller, memplex.ListEntriesQuery{
		Namespace: ns,
		Prefix:    q.Get("prefix"),
		Tag:       q.Get("tag"),
		Tags:      tags,
		Limit:     lim,
		Cursor:    q.Get("cursor"),
	})
	if err != nil {
		writeMemPlexError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, page)
}

func (h *MemPlexHandler) handleGetEntry(w http.ResponseWriter, r *http.Request, caller sharing.Caller, ns, key string, usage *usageCapture) {
	if usage != nil {
		usage.set(func(rec *usageledger.Record) { rec.Operation = "memory.get" })
	}
	entry, err := h.service().GetEntry(r.Context(), caller, ns, key)
	if err != nil {
		writeMemPlexError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, entry)
}

func (h *MemPlexHandler) handlePutEntry(w http.ResponseWriter, r *http.Request, caller sharing.Caller, ns, key string, req putMemoryEntryRequest, usage *usageCapture) {
	if revPtr, err := parseOptionalRevisionHeader(r); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	} else if revPtr != nil && req.ExpectedRevision == nil {
		req.ExpectedRevision = revPtr
	}
	if usage != nil {
		usage.set(func(rec *usageledger.Record) { rec.Operation = "memory.put" })
	}
	entry, err := h.service().PutEntry(r.Context(), caller, memplex.PutEntryInput{
		Namespace:        ns,
		Key:              key,
		Value:            req.Value,
		Text:             req.Text,
		Tags:             req.Tags,
		Embedding:        req.Embedding,
		TTLSeconds:       req.TTLSeconds,
		ExpiresAt:        req.ExpiresAt,
		SourceRequestID:  GetRequestID(r.Context()),
		ExpectedRevision: req.ExpectedRevision,
	})
	if err != nil {
		writeMemPlexError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, entry)
}

func (h *MemPlexHandler) handleDeleteEntry(w http.ResponseWriter, r *http.Request, caller sharing.Caller, ns, key string, usage *usageCapture) {
	if usage != nil {
		usage.set(func(rec *usageledger.Record) { rec.Operation = "memory.delete" })
	}
	revPtr, err := parseOptionalRevisionHeader(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	if revPtr != nil {
		err = h.service().DeleteEntry(r.Context(), caller, ns, key, *revPtr)
	} else {
		err = h.service().DeleteEntry(r.Context(), caller, ns, key)
	}
	if err != nil {
		writeMemPlexError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type searchMemoryRequest struct {
	Query          string            `json:"query,omitempty"`
	QueryEmbedding []float32         `json:"query_embedding,omitempty"`
	Prefix         string            `json:"prefix,omitempty"`
	Tag            string            `json:"tag,omitempty"`
	Tags           map[string]string `json:"tags,omitempty"`
	Limit          int               `json:"limit,omitempty"`
}

func (h *MemPlexHandler) handleSearchEntries(w http.ResponseWriter, r *http.Request, caller sharing.Caller, ns string, req searchMemoryRequest, usage *usageCapture) {
	if usage != nil {
		usage.set(func(rec *usageledger.Record) { rec.Operation = "memory.search" })
	}
	results, err := h.service().SearchEntries(r.Context(), caller, memplex.SearchQuery{
		Namespace:      ns,
		Query:          req.Query,
		QueryEmbedding: req.QueryEmbedding,
		Prefix:         req.Prefix,
		Tag:            req.Tag,
		Tags:           req.Tags,
		Limit:          req.Limit,
	})
	if err != nil {
		writeMemPlexError(w, r, err)
		return
	}
	if results == nil {
		results = []memplex.SearchResult{}
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, map[string]any{"results": results})
}

// Control-plane entry handlers:

func (h *MemPlexHandler) ListEntries(w http.ResponseWriter, r *http.Request) {
	tenant, caller, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	nsID := idParam(r)
	if !h.checkMemoryPolicy(w, r, tenant, caller, nsID, "", "memory.list", nil, nil) {
		return
	}
	h.handleListEntries(w, r, caller, nsID, nil)
}

func (h *MemPlexHandler) GetEntry(w http.ResponseWriter, r *http.Request) {
	tenant, caller, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	key, err := memEntryKeyParam(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	nsID := idParam(r)
	if !h.checkMemoryPolicy(w, r, tenant, caller, nsID, key, "memory.get", nil, nil) {
		return
	}
	h.handleGetEntry(w, r, caller, nsID, key, nil)
}

func (h *MemPlexHandler) PutEntry(w http.ResponseWriter, r *http.Request) {
	tenant, caller, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	key, err := memEntryKeyParam(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	var req putMemoryEntryRequest
	if err := decodeStrictControlJSON(r, maxMemPlexRequestBytes, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	nsID := idParam(r)
	argsBytes := marshalMemoryPutArgs(nsID, key, req)
	if !h.checkMemoryPolicy(w, r, tenant, caller, nsID, key, "memory.put", argsBytes, nil) {
		return
	}
	h.handlePutEntry(w, r, caller, nsID, key, req, nil)
}

func (h *MemPlexHandler) DeleteEntry(w http.ResponseWriter, r *http.Request) {
	tenant, caller, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	key, err := memEntryKeyParam(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	nsID := idParam(r)
	argsBytes, _ := json.Marshal(map[string]string{"namespace": nsID, "key": key})
	if !h.checkMemoryPolicy(w, r, tenant, caller, nsID, key, "memory.delete", argsBytes, nil) {
		return
	}
	h.handleDeleteEntry(w, r, caller, nsID, key, nil)
}

func (h *MemPlexHandler) SearchEntries(w http.ResponseWriter, r *http.Request) {
	tenant, caller, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	var req searchMemoryRequest
	if err := decodeStrictControlJSON(r, maxMemPlexRequestBytes, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	nsID := idParam(r)
	argsBytes, _ := json.Marshal(req)
	if !h.checkMemoryPolicy(w, r, tenant, caller, nsID, "", "memory.search", argsBytes, nil) {
		return
	}
	h.handleSearchEntries(w, r, caller, nsID, req, nil)
}

// Access-point memory gate & handlers (/ap/{apid}/memory/{namespace}/...):

func (h *MemPlexHandler) apGate(w http.ResponseWriter, r *http.Request) (string, AccessPoint, sharing.Caller, string, *http.Request, bool) {
	if h == nil || h.Connected == nil {
		Error(w, r, http.StatusServiceUnavailable, "MEMPLEX_UNAVAILABLE", "memory service is unavailable")
		return "", AccessPoint{}, sharing.Caller{}, "", r, false
	}
	tenant, ap, call, ok := h.Connected.accessPointGate(w, r, func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		Error(w, r, status, code, message)
	})
	if !ok {
		return "", AccessPoint{}, sharing.Caller{}, "", r, false
	}
	if call != nil {
		r = r.WithContext(withAccessPointCall(r.Context(), call))
	}
	if h.service() == nil {
		Error(w, r, http.StatusServiceUnavailable, "MEMPLEX_UNAVAILABLE", "memory service is unavailable")
		return "", AccessPoint{}, sharing.Caller{}, "", r, false
	}
	nsID := strings.TrimSpace(chi.URLParam(r, "namespace"))
	if !ap.exposesMemory(nsID) {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "memory namespace is not exposed by this access point")
		return "", AccessPoint{}, sharing.Caller{}, "", r, false
	}
	caller, err := h.Connected.sharingCaller(r, tenant)
	if err != nil {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return "", AccessPoint{}, sharing.Caller{}, "", r, false
	}
	return tenant, ap, caller, nsID, r, true
}

func writeStepUpStatusError(w http.ResponseWriter, r *http.Request, stepErr *execution.StatusError) {
	if stepErr == nil {
		return
	}
	for k, v := range stepErr.Headers {
		if k != "" && v != "" {
			w.Header().Set(k, v)
		}
	}
	status := stepErr.Status
	if status == 0 {
		status = http.StatusForbidden
	}
	code := stepErr.Code
	if code == "" {
		code = "ACCESS_POLICY_DENIED"
	}
	Error(w, r, status, code, stepErr.Message)
}

func marshalMemoryPutArgs(nsID, key string, req putMemoryEntryRequest) []byte {
	raw, _ := json.Marshal(map[string]any{
		"namespace": nsID,
		"key":       key,
		"text":      req.Text,
		"value":     req.Value,
		"tags":      req.Tags,
	})
	return raw
}

func (h *MemPlexHandler) checkMemoryPolicy(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, nsID, key, op string, rawArgs []byte, usage *usageCapture) bool {
	ns, err := h.service().GetNamespace(r.Context(), caller, nsID)
	if err != nil {
		writeMemPlexError(w, r, err)
		return false
	}
	if _, _, stepErr := h.Connected.evaluateMemoryAccessPolicy(r.Context(), r, tenant, ns, key, op, rawArgs, usage); stepErr != nil {
		writeStepUpStatusError(w, r, stepErr)
		return false
	}
	return true
}

func (h *MemPlexHandler) APListEntries(w http.ResponseWriter, r *http.Request) {
	tenant, _, caller, nsID, r, ok := h.apGate(w, r)
	if !ok {
		return
	}
	w, r, usage := h.Connected.beginUsage(w, r, tenant, usageledger.PlaneMemory, nsID)
	defer func() {
		if usage != nil {
			usage.finish()
		}
	}()
	if !h.checkMemoryPolicy(w, r, tenant, caller, nsID, "", "memory.list", nil, usage) {
		return
	}
	h.handleListEntries(w, r, caller, nsID, usage)
}

func (h *MemPlexHandler) APGetEntry(w http.ResponseWriter, r *http.Request) {
	tenant, _, caller, nsID, r, ok := h.apGate(w, r)
	if !ok {
		return
	}
	key, err := memEntryKeyParam(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	w, r, usage := h.Connected.beginUsage(w, r, tenant, usageledger.PlaneMemory, nsID)
	defer func() {
		if usage != nil {
			usage.finish()
		}
	}()
	if !h.checkMemoryPolicy(w, r, tenant, caller, nsID, key, "memory.get", nil, usage) {
		return
	}
	h.handleGetEntry(w, r, caller, nsID, key, usage)
}

func (h *MemPlexHandler) APPutEntry(w http.ResponseWriter, r *http.Request) {
	tenant, _, caller, nsID, r, ok := h.apGate(w, r)
	if !ok {
		return
	}
	key, err := memEntryKeyParam(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	var req putMemoryEntryRequest
	if err := decodeStrictControlJSON(r, maxMemPlexRequestBytes, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	argsBytes := marshalMemoryPutArgs(nsID, key, req)
	w, r, usage := h.Connected.beginUsage(w, r, tenant, usageledger.PlaneMemory, nsID)
	defer func() {
		if usage != nil {
			usage.finish()
		}
	}()
	if !h.checkMemoryPolicy(w, r, tenant, caller, nsID, key, "memory.put", argsBytes, usage) {
		return
	}
	h.handlePutEntry(w, r, caller, nsID, key, req, usage)
}

func (h *MemPlexHandler) APDeleteEntry(w http.ResponseWriter, r *http.Request) {
	tenant, _, caller, nsID, r, ok := h.apGate(w, r)
	if !ok {
		return
	}
	key, err := memEntryKeyParam(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	argsBytes, _ := json.Marshal(map[string]string{"namespace": nsID, "key": key})
	w, r, usage := h.Connected.beginUsage(w, r, tenant, usageledger.PlaneMemory, nsID)
	defer func() {
		if usage != nil {
			usage.finish()
		}
	}()
	if !h.checkMemoryPolicy(w, r, tenant, caller, nsID, key, "memory.delete", argsBytes, usage) {
		return
	}
	h.handleDeleteEntry(w, r, caller, nsID, key, usage)
}

func (h *MemPlexHandler) APSearchEntries(w http.ResponseWriter, r *http.Request) {
	tenant, _, caller, nsID, r, ok := h.apGate(w, r)
	if !ok {
		return
	}
	var req searchMemoryRequest
	if err := decodeStrictControlJSON(r, maxMemPlexRequestBytes, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	argsBytes, _ := json.Marshal(req)
	w, r, usage := h.Connected.beginUsage(w, r, tenant, usageledger.PlaneMemory, nsID)
	defer func() {
		if usage != nil {
			usage.finish()
		}
	}()
	if !h.checkMemoryPolicy(w, r, tenant, caller, nsID, "", "memory.search", argsBytes, usage) {
		return
	}
	h.handleSearchEntries(w, r, caller, nsID, req, usage)
}
