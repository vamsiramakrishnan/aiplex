package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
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

type tenantRecheckMemoKey struct{}

type tenantRecheckMemo struct {
	handler *ConnectedHandler
	tenant  string
	done    bool
	err     error
}

func withTenantRecheckMemo(ctx context.Context, h *ConnectedHandler, tenant string) context.Context {
	if ctx == nil || h == nil {
		return ctx
	}
	return context.WithValue(ctx, tenantRecheckMemoKey{}, &tenantRecheckMemo{handler: h, tenant: tenant})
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
	if m, ok := r.Context().Value(tenantRecheckMemoKey{}).(*tenantRecheckMemo); ok && m != nil && m.handler == h && m.tenant == tenant {
		if m.done {
			return m.err
		}
		m.err = tenantExecutionError(h.TenantGate.Recheck(r.Context(), tenant, proof.admission))
		m.done = true
		return m.err
	}
	return tenantExecutionError(h.TenantGate.Recheck(r.Context(), tenant, proof.admission))
}

// executionAdmission is checked independently of quota and route selection.
// Each managed dispatch must retain its ingress tenant and current authority.
func (h *ConnectedHandler) executionAdmission(r *http.Request, tenant string) error {
	checkCtx := withCurrentAccessMemo(withTenantRecheckMemo(r.Context(), h, tenant), h)
	checked := r.WithContext(checkCtx)
	if err := h.recheckTenantExecution(checked, tenant); err != nil {
		return err
	}
	if err := h.recheckExecutionAccess(checkCtx, checked); err != nil {
		return err
	}
	if err := h.accessPointExecutionAdmission(checked, tenant); err != nil {
		return err
	}
	return delegationFrom(checkCtx).recheck(checkCtx)
}

func (h *ConnectedHandler) requireExecutionAdmission(w http.ResponseWriter, r *http.Request, tenant string) (*http.Request, func(), bool) {
	ctx, release, ok := h.Drain.Acquire(r.Context())
	if !ok {
		writeDrainError(w, r)
		return r, nil, false
	}
	r = withContext(r, ctx)
	admitted, err := h.prepareTenantExecution(r, tenant)
	if err == nil {
		// WIF middleware has just resolved ingress authority. The transport
		// refreshes it at dispatch; preserve quota recovery receipts if that
		// later check rejects a reservation after hooks or queueing.
		// Scope a local memo only to this synchronous check so accessPointExecutionAdmission
		// does not immediately repeat the TenantGate check we just performed.
		checkCtx := withTenantRecheckMemo(admitted.Context(), h, tenant)
		if m, ok := checkCtx.Value(tenantRecheckMemoKey{}).(*tenantRecheckMemo); ok {
			m.done = true
		}
		err = h.accessPointExecutionAdmission(admitted.WithContext(checkCtx), tenant)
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
			w.Header().Set("Retry-After", retry.FormatRetryAfter(failure.RetryAfter))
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
