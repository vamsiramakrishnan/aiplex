package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

type tenantExecutionKey struct{}

// tenantExecutionAdmission is private request authority, not a wire credential.
// Delegation retains the original directory revision and verified identity.
type tenantExecutionAdmission struct {
	handler                  *ConnectedHandler
	tenant, principal, actor string
	admission                tenants.Admission
}

type tenantExecutionFence struct {
	TenantID   string `json:"tenant_id"`
	Revision   uint64 `json:"revision"`
	Registered bool   `json:"registered"`
}

func tenantExecutionAdmissionFrom(ctx context.Context) *tenantExecutionAdmission {
	proof, _ := ctx.Value(tenantExecutionKey{}).(*tenantExecutionAdmission)
	return proof
}

// tenantExecutionFenceFrom binds durable quota attempts to the lifecycle
// generation admitted by the API. It never accepts a caller-supplied revision.
func tenantExecutionFenceFrom(ctx context.Context) (tenantExecutionFence, bool) {
	proof := tenantExecutionAdmissionFrom(ctx)
	if proof == nil || proof.handler == nil || proof.tenant == "" || proof.admission.TenantID() != proof.tenant {
		return tenantExecutionFence{}, false
	}
	return tenantExecutionFence{TenantID: proof.tenant, Revision: proof.admission.Revision(), Registered: proof.admission.Registered()}, true
}

func (h *ConnectedHandler) prepareTenantExecution(r *http.Request, tenant string) (*http.Request, error) {
	if h.TenantGate == nil {
		return r, nil // Embedded handlers may provide their own admission authority.
	}
	if proof := tenantExecutionAdmissionFrom(r.Context()); proof != nil {
		return r, h.recheckTenantExecution(r, tenant)
	}
	identity := GetWIFIdentity(r.Context())
	development, _ := r.Context().Value(keyDevelopment).(bool)
	if identity == nil && (!h.Development || !development) || identity != nil && identity.PrincipalID == "" {
		return r, tenantExecutionError(&tenants.Error{Code: tenants.CodeRequired})
	}
	admission, err := h.TenantGate.Admit(r.Context(), tenant)
	if err != nil {
		return r, tenantExecutionError(err)
	}
	proof := &tenantExecutionAdmission{handler: h, tenant: tenant, admission: admission}
	if identity != nil {
		proof.principal, proof.actor = identity.PrincipalID, identity.ActorID
	}
	return r.WithContext(context.WithValue(r.Context(), tenantExecutionKey{}, proof)), nil
}

func (h *ConnectedHandler) recheckTenantExecution(r *http.Request, tenant string) error {
	if h.TenantGate == nil {
		return nil
	}
	proof := tenantExecutionAdmissionFrom(r.Context())
	if proof == nil || proof.handler != h || proof.tenant != tenant {
		return tenantExecutionError(&tenants.Error{Code: tenants.CodeRequired})
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil {
		development, _ := r.Context().Value(keyDevelopment).(bool)
		if !h.Development || !development || proof.principal != "" || proof.actor != "" {
			return tenantExecutionError(&tenants.Error{Code: tenants.CodeRequired})
		}
	} else if identity.PrincipalID == "" || identity.PrincipalID != proof.principal || identity.ActorID != proof.actor {
		return tenantExecutionError(&tenants.Error{Code: tenants.CodeRequired})
	}
	return tenantExecutionError(h.TenantGate.Recheck(r.Context(), tenant, proof.admission))
}

// executionAdmission is checked independently of quota and route selection.
// Each managed dispatch must retain its ingress tenant and current authority.
func (h *ConnectedHandler) executionAdmission(r *http.Request, tenant string) error {
	if err := h.recheckTenantExecution(r, tenant); err != nil {
		return err
	}
	if err := h.recheckExecutionAccess(r.Context(), r); err != nil {
		return err
	}
	if err := h.accessPointExecutionAdmission(r, tenant); err != nil {
		return err
	}
	return delegationFrom(r.Context()).recheck(r.Context())
}

func (h *ConnectedHandler) requireExecutionAdmission(w http.ResponseWriter, r *http.Request, tenant string) (*http.Request, func(), bool) {
	ctx, release, ok := h.Drain.Acquire(r.Context())
	if !ok {
		writeDrainError(w, r)
		return r, nil, false
	}
	r = r.WithContext(ctx)
	admitted, err := h.prepareTenantExecution(r, tenant)
	if err == nil {
		// WIF middleware has just resolved ingress authority. The transport
		// refreshes it at dispatch; preserve quota recovery receipts if that
		// later check rejects a reservation after hooks or queueing.
		err = h.accessPointExecutionAdmission(admitted, tenant)
	}
	if err == nil {
		return admitted, release, true
	}
	release()
	writeExecutionAdmissionError(w, r, err)
	return r, nil, false
}

func writeExecutionAdmissionError(w http.ResponseWriter, r *http.Request, err error) {
	var failure *execution.StatusError
	if errors.As(err, &failure) {
		for k, v := range failure.Headers {
			if strings.TrimSpace(k) != "" && v != "" {
				w.Header().Set(k, v)
			}
		}
		if failure.RetryAfter > 0 {
			seconds := failure.RetryAfter / time.Second
			if failure.RetryAfter%time.Second != 0 {
				seconds++
			}
			w.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
		}
		Error(w, r, failure.Status, failure.Code, failure.Message)
		return
	}
	Error(w, r, http.StatusServiceUnavailable, tenants.CodeUnavailable, "tenant directory is unavailable")
}

// Host authority failures must not be recast as missing resource grants or
// quota exhaustion. Both callers and operators need to distinguish an outage
// from a revocation. Only trusted typed host errors reach this helper.
func isExecutionAuthorityError(err error) bool {
	var failure *execution.StatusError
	return errors.As(err, &failure) && (strings.HasPrefix(failure.Code, "TENANT_") || strings.HasPrefix(failure.Code, "AUTHORIZATION_"))
}

func isPolicyOrApprovalStatusError(err error) bool {
	var failure *execution.StatusError
	if !errors.As(err, &failure) {
		return false
	}
	switch failure.Code {
	case "APPROVAL_REQUIRED",
		"APPROVAL_INVALID",
		"APPROVAL_UNAVAILABLE",
		"ACCESS_POLICY_DENIED",
		"ACCESS_POLICY_UNAVAILABLE":
		return true
	default:
		return false
	}
}

func tenantExecutionError(err error) error {
	if err == nil {
		return nil
	}
	var failure *tenants.Error
	if !errors.As(err, &failure) {
		return &execution.StatusError{Status: http.StatusServiceUnavailable, Code: tenants.CodeUnavailable, Message: "tenant directory is unavailable"}
	}
	status := http.StatusForbidden
	switch failure.Code {
	case tenants.CodeChanged:
		status = http.StatusConflict
	case tenants.CodeUnavailable:
		status = http.StatusServiceUnavailable
	}
	return &execution.StatusError{Status: status, Code: failure.Code, Message: failure.Error()}
}
