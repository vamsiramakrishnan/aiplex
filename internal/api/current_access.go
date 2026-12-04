package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// resolveCurrentAccess refreshes one authority snapshot without allowing a
// request admitted in one tenant to continue after its identity is rebound.
func (h *ConnectedHandler) resolveCurrentAccess(ctx context.Context, r *http.Request) (*models.ResolvedAccess, error) {
	identity := GetWIFIdentity(r.Context())
	if h.ResolveAccess == nil || identity == nil || identity.PrincipalID == "" {
		return nil, currentAuthorizationChanged()
	}
	if err := h.currentExecutionCredential(identity); err != nil {
		return nil, err
	}
	access, err := h.ResolveAccess(ctx, identity)
	if err != nil {
		return nil, currentAuthorizationUnavailable()
	}
	if access == nil || access.Identity.PrincipalID != identity.PrincipalID || access.Identity.ActorID != identity.ActorID {
		return nil, currentAuthorizationChanged()
	}
	if h.Tenant != nil {
		admitted, err := h.Tenant(r)
		if err != nil {
			return nil, currentTenantAuthorizationError(err)
		}
		if admitted == "" {
			return nil, currentAuthorizationChanged()
		}
		// Preserve the operator-pinned tenant policy and other trusted request
		// context while replacing only the freshly resolved identity/access.
		currentCtx := context.WithValue(r.Context(), keyWIFAccess, access)
		currentCtx = context.WithValue(currentCtx, keyWIFIdentity, &access.Identity)
		current, err := h.Tenant(r.WithContext(currentCtx))
		if err != nil {
			return nil, currentTenantAuthorizationError(err)
		}
		if current == "" || current != admitted {
			return nil, currentAuthorizationChanged()
		}
	}
	return access, nil
}

// recheckExecutionAccess conservatively fences the authority captured at ingress.
// Added grants do not invalidate a request; removing a role or narrowing any
// scope requires a new admission, even when a particular operation might still
// fit the new permissions. Per-operation checks remain independently required.
func (h *ConnectedHandler) recheckExecutionAccess(ctx context.Context, r *http.Request) error {
	if err := h.currentExecutionCredential(GetWIFIdentity(r.Context())); err != nil {
		return err
	}
	if h.ResolveAccess == nil {
		return nil // Compatibility for embedded handlers; main wires the resolver.
	}
	initial := GetWIFAccess(r.Context())
	if initial == nil {
		if development, _ := r.Context().Value(keyDevelopment).(bool); h.Development && development && GetWIFIdentity(r.Context()) == nil {
			return nil // Explicit loopback development has no caller grants to refresh.
		}
		return currentAuthorizationChanged()
	}
	current, err := h.resolveCurrentAccess(ctx, r)
	if err != nil {
		return err
	}
	for _, scope := range initial.Scopes {
		if !scopeAllowed(current.Scopes, scope) {
			return currentAuthorizationChanged()
		}
	}
	roles := make(map[models.IAMRole]bool, len(current.Roles))
	for _, role := range current.Roles {
		roles[role] = true
	}
	for _, role := range initial.Roles {
		if !roles[role] {
			return currentAuthorizationChanged()
		}
	}
	return nil
}

// A freshly loaded manual grant cannot extend the credential admitted at
// ingress. This uses wall time independently of a quota accounting clock.
// Evidence-free trusted embeddings retain their compatibility contract.
func (h *ConnectedHandler) currentExecutionCredential(identity *models.WIFIdentity) error {
	if identity == nil || identity.VerifiedEvidence == nil {
		return nil
	}
	evidence, now := identity.VerifiedEvidence, time.Now()
	if h.authorizationClock != nil {
		now = h.authorizationClock()
	}
	if now.IsZero() || evidence.ExpiresAt.IsZero() || !evidence.ExpiresAt.After(now) ||
		(!evidence.CredentialExpiresAt.IsZero() && !evidence.CredentialExpiresAt.After(now)) {
		return currentAuthorizationChanged()
	}
	return nil
}

func currentAuthorizationChanged() error {
	return &execution.StatusError{Status: http.StatusForbidden, Code: "AUTHORIZATION_CHANGED", Message: "execution authority changed after admission; submit a new request"}
}

func currentAuthorizationUnavailable() error {
	return &execution.StatusError{Status: http.StatusServiceUnavailable, Code: "AUTHORIZATION_UNAVAILABLE", Message: "current execution authority is unavailable"}
}

func currentTenantAuthorizationError(err error) error {
	if errors.Is(err, auth.ErrTenantRequired) || errors.Is(err, auth.ErrInvalidTenant) || errors.Is(err, auth.ErrAmbiguousTenant) || errors.Is(err, ErrAmbiguousTenant) {
		return currentAuthorizationChanged()
	}
	var status *execution.StatusError
	if errors.As(err, &status) {
		return err
	}
	return currentAuthorizationUnavailable()
}
