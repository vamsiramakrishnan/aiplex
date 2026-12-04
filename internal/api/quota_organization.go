package api

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// Deployment-scoped admin routes also require a current organization grant.
// The path identifies the recipient cell; it never selects execution authority.
func (h *ConnectedHandler) organizationAllocation(w http.ResponseWriter, r *http.Request) {
	identity := GetWIFIdentity(r.Context())
	if identity == nil {
		Error(w, r, 401, "IDENTITY_REQUIRED", "verified administrator required")
		return
	}
	action := "organization:read"
	if r.Method == http.MethodPut {
		action = "organization:allocate"
	}
	if identity.ActorID != "" || h.AuthorizeCurrent(r, "aiplex:quota:"+action) != nil {
		Error(w, r, 403, "QUOTA_ACTION_DENIED", "current organization administration grant required")
		return
	}
	engine := h.Quota.Engines()[chi.URLParam(r, "tenant")]
	if engine == nil {
		Error(w, r, 404, "NOT_FOUND", "configured quota tenant required")
		return
	}
	var start time.Time
	values := r.URL.Query()["window_start"]
	if len(values) > 0 || r.Method == http.MethodPut {
		if len(values) != 1 {
			Error(w, r, 400, "INVALID_WINDOW", "one RFC3339 window_start required")
			return
		}
		var err error
		start, err = time.Parse(time.RFC3339Nano, values[0])
		if err != nil || start.IsZero() {
			Error(w, r, 400, "INVALID_WINDOW", "RFC3339 window_start required")
			return
		}
	}
	if r.Method == http.MethodGet {
		status, err := engine.GetOrganizationAllocation(r.Context(), start)
		if err != nil {
			organizationAllocationError(w, r, err)
			return
		}
		JSON(w, 200, status)
		return
	}
	values = r.Header.Values("If-Match")
	if len(values) == 0 {
		Error(w, r, 428, "PRECONDITION_REQUIRED", "send the grant revision in If-Match")
		return
	}
	pre, err := resources.ParseIfMatch(values)
	if err != nil || pre.ExpectedRevision() >= math.MaxInt64 {
		Error(w, r, 400, "INVALID_PRECONDITION", "exact grant revision required")
		return
	}
	var input struct {
		Amount *int64 `json:"amount"`
	}
	if err := quotaAdminDecode(r, &input); err != nil || input.Amount == nil || *input.Amount < 0 {
		Error(w, r, 400, "INVALID_ALLOCATION", "one nonnegative integer amount required")
		return
	}
	grant, err := engine.SetOrganizationAllocation(r.Context(), start, int64(pre.ExpectedRevision()), *input.Amount, identity.PrincipalID)
	if grant.Revision > 0 {
		w.Header().Set("ETag", fmt.Sprintf(`"%d"`, grant.Revision))
	}
	if err != nil {
		organizationAllocationError(w, r, err)
		return
	}
	JSON(w, 200, grant)
}

func organizationAllocationError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, quotaplex.ErrOrganizationDisabled):
		Error(w, r, 404, "ORGANIZATION_UNCONFIGURED", "organization allocation is not configured for this tenant")
	case errors.Is(err, quotaplex.ErrConflict):
		Error(w, r, 412, "REVISION_CONFLICT", "reload the grant and its pending revision")
	case errors.Is(err, quotaplex.ErrOrganizationExposure):
		Error(w, r, 409, "ORGANIZATION_EXPOSURE_HELD", "existing spend and held exposure exceed the requested amount; the previous amount remains in effect")
	case errors.Is(err, quotaplex.ErrOrganizationCapacity):
		Error(w, r, 409, "ORGANIZATION_CAPACITY_EXCEEDED", "insufficient unallocated capacity in this window")
	case errors.Is(err, quotaplex.ErrOutsidePeriod):
		Error(w, r, 400, "INVALID_WINDOW", "use an exact active or future window start")
	default:
		Error(w, r, 503, "ORGANIZATION_UNAVAILABLE", "allocation state unavailable; read the grant and resume a pending amount with its original precondition")
	}
}
