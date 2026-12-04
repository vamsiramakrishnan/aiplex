package api

import (
	"errors"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// accessPointAdmission is an in-process proof, never a wire credential. It is
// kept in the private call context across delegated HTTP/SSE/WebSocket calls.
type accessPointAdmission struct {
	handler                  *ConnectedHandler
	tenant, principal, actor string
	id                       string
	revision                 uint64
}

func (h *ConnectedHandler) accessPointExecutionAdmission(r *http.Request, tenant string) error {
	call := accessPointCallFrom(r.Context())
	// Optional routing permits a direct request; it does not let a request
	// already admitted by an access point discard that admission's revision.
	// Attribution-only internal calls are not access-point authority.
	if !h.RequireAccessPoint && (call == nil || call.admission == nil) {
		return nil
	}
	identity := GetWIFIdentity(r.Context())
	if call == nil || call.admission == nil || identity == nil || identity.PrincipalID == "" || call.recheck == nil {
		return &execution.StatusError{Status: http.StatusForbidden, Code: "ACCESS_POINT_REQUIRED", Message: "managed execution requires an admitted access-point route"}
	}
	proof := call.admission
	if proof.handler != h || proof.tenant != tenant || proof.principal != identity.PrincipalID || proof.actor != identity.ActorID || proof.id != call.ID || proof.revision != call.Revision {
		return &execution.StatusError{Status: http.StatusForbidden, Code: "ACCESS_POINT_REQUIRED", Message: "access-point admission does not match this execution"}
	}
	if err := call.recheckCall(r.Context()); err != nil {
		var failure *execution.StatusError
		if errors.As(err, &failure) {
			return err
		}
		return &execution.StatusError{Status: http.StatusServiceUnavailable, Code: "ACCESS_POINT_UNAVAILABLE", Message: "access point admission is unavailable"}
	}
	return nil
}
