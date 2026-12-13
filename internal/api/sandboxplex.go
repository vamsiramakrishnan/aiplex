package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/sandboxplex"
)

// SandboxLeaseList holds outstanding reservations including uncertain outcomes.
// Settled allocations remain individually addressable for reconciliation.
type SandboxLeaseList struct {
	Leases []sandboxplex.Lease `json:"leases"`
}

// MountSandboxes registers the tenant's compute admission and receipt API.
// Only a trusted scheduler may report runtime state. The server never launches
// a workload or accepts a tenant or scheduler identity from the request body.
func (h *ConnectedHandler) MountSandboxes(r chi.Router) {
	s := sandboxplex.New(h.Store)
	r.Route("/sandboxes", func(r chi.Router) {
		r.Get("/policy", h.sandboxOperation(s, "getPolicy"))
		r.Put("/policy", h.sandboxOperation(s, "putPolicy"))
		r.Get("/leases", h.sandboxOperation(s, "list"))
		r.Get("/leases/{id}", h.sandboxOperation(s, "get"))
		for _, action := range []string{"admit", "reserve", "activate", "renew", "cancel", "settle", "reconcile"} {
			r.Post("/"+action, h.sandboxOperation(s, action))
		}
	})
}

func (h *ConnectedHandler) sandboxOperation(s *sandboxplex.Service, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.isOperator(r) || ((action == "putPolicy" || action == "reconcile") && !h.isAdmin(r)) {
			Error(w, r, http.StatusForbidden, "ROLE_REQUIRED", "insufficient role for sandbox operation")
			return
		}
		tenant, ok := h.tenant(w, r)
		if !ok {
			return
		}
		actor := ""
		if id := GetWIFIdentity(r.Context()); id != nil {
			actor = id.PrincipalID
		} else if h.Development {
			actor = "development"
		}
		if actor == "" {
			Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified principal required")
			return
		}
		// Admins can inspect all allocations and resolve uncertain outcomes,
		// but cannot impersonate another scheduler for runtime transitions.
		if h.isAdmin(r) && (action == "list" || action == "get" || action == "reconcile") {
			actor = ""
		}
		ctx := r.Context()
		var result any
		var err error
		switch action {
		case "getPolicy", "putPolicy":
			var policy sandboxplex.Policy
			if action == "putPolicy" {
				if !h.readSandboxJSON(w, r, &policy) {
					return
				}
				expected, e := revision(r)
				if e != nil || (policy.Revision != 0 && policy.Revision != expected) {
					Error(w, r, http.StatusBadRequest, "SANDBOX_INVALID", "send a valid policy and its current revision in If-Match")
					return
				}
				policy.Revision = 0
				policy, err = s.SetPolicy(ctx, tenant, policy, expected)
				if errors.Is(err, sandboxplex.ErrConflict) {
					Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "read the current sandbox policy and retry with its revision")
					return
				}
			} else {
				policy, err = s.GetPolicy(ctx, tenant)
			}
			if err == nil {
				setRevision(w, policy.Revision)
			}
			result = policy
		case "get":
			result, err = s.Get(ctx, tenant, actor, idParam(r))
		case "list":
			leases, e := s.List(ctx, tenant, actor)
			if leases == nil {
				leases = []sandboxplex.Lease{}
			}
			result, err = SandboxLeaseList{Leases: leases}, e
		default:
			var request sandboxplex.Request
			if !h.readSandboxJSON(w, r, &request) {
				return
			}
			result, err = s.Apply(ctx, tenant, actor, action, request)
		}
		if err != nil {
			sandboxError(w, r, err)
			return
		}
		JSON(w, http.StatusOK, result)
	}
}

func (h *ConnectedHandler) readSandboxJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	limit := min(h.maxControlBodyBytes(), 64<<10)
	body, err := readBoundedBody(r.Body, limit)
	var tooLarge *http.MaxBytesError
	if errors.Is(err, errBodyTooLarge) || errors.As(err, &tooLarge) {
		Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", formatBodyLimitMessage(limit))
		return false
	}
	if err != nil || !decodeSandboxJSON(body, dst) {
		Error(w, r, http.StatusBadRequest, "SANDBOX_INVALID", "send one valid sandbox request object")
		return false
	}
	return true
}

// Reject duplicate keys and case aliases before decoding. Go otherwise
// accepts two generations or receipt outcomes and silently keeps the last.
func decodeSandboxJSON(body []byte, dst any) bool {
	fields, err := quotaJSONObject(body)
	if err != nil {
		return false
	}
	for key, raw := range fields {
		for _, c := range key {
			if c != '_' && (c < 'a' || c > 'z') {
				return false
			}
		}
		if isJSONNull(raw) {
			return false
		}
		if key == "receipt" {
			receipt, e := quotaJSONObject(raw)
			if e != nil || !quotaOnlyFields(receipt, "id", "runtime_id", "outcome", "cpu_millis_seconds", "storage_bytes_seconds") {
				return false
			}
		}
	}
	if decodeJSONStrictBytes(body, dst) != nil {
		return false
	}
	// Omission permits legacy delegation. An explicit zero must never
	// silently downgrade a caller's generation check.
	if req, ok := dst.(*sandboxplex.Request); ok {
		_, pinned := fields["parent_generation"]
		return !pinned || req.ParentGeneration > 0
	}
	return true
}

func sandboxError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, sandboxplex.ErrInvalid):
		Error(w, r, http.StatusBadRequest, "SANDBOX_INVALID", "check sandbox fields, generation and resource limits")
	case errors.Is(err, sandboxplex.ErrDenied):
		Error(w, r, http.StatusForbidden, "SANDBOX_DENIED", "no matching sandbox policy or delegation")
	case errors.Is(err, sandboxplex.ErrExhausted):
		Error(w, r, http.StatusTooManyRequests, "SANDBOX_EXHAUSTED", "sandbox capacity exhausted, check outstanding leases")
	case errors.Is(err, sandboxplex.ErrConflict):
		Error(w, r, http.StatusConflict, "SANDBOX_CONFLICT", "sandbox attempt, generation or state conflicts with an existing allocation")
	case errors.Is(err, sandboxplex.ErrNotFound):
		Error(w, r, http.StatusNotFound, "SANDBOX_NOT_FOUND", "sandbox policy or lease not found")
	default:
		Error(w, r, http.StatusServiceUnavailable, "SANDBOX_UNAVAILABLE", "sandbox reservation store unavailable")
	}
}
