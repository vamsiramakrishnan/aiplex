package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

func outboundTokenContext(reqCtx context.Context, r *http.Request) context.Context {
	return outboundTokenContextWithTenant(reqCtx, r, "")
}

func outboundTokenContextWithTenant(reqCtx context.Context, r *http.Request, verifiedTenant string) context.Context {
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	if r == nil {
		return reqCtx
	}
	id := GetWIFIdentity(r.Context())
	if id == nil || id.PrincipalID == "" {
		return reqCtx
	}
	if tok, exp, ok := auth.RawBearerFromContext(r.Context()); ok && tok != "" && connections.IsCompactSignedJWT(tok) {
		reqCtx = connections.WithSubjectToken(reqCtx, connections.SubjectToken{
			PrincipalID: id.PrincipalID,
			Token:       tok,
			ExpiresAt:   exp,
		})
	}
	tenant := ""
	if binding, err := TenantBindingFromContext(r.Context()); err == nil && binding.ID != "" {
		if verifiedTenant == "" || binding.ID == verifiedTenant {
			tenant = binding.ID
		}
	} else if errors.Is(err, auth.ErrTenantRequired) && verifiedTenant != "" {
		tenant = verifiedTenant
	}
	if tenant != "" {
		reqCtx = connections.WithDelegatedPrincipal(reqCtx, tenant, id.PrincipalID)
	}
	return reqCtx
}

type delegatedOAuthState struct {
	mu             sync.Mutex
	err            *connections.DelegatedOAuthRequiredError
	policyMismatch bool
	tenant         string
	identityRef    string
	profileRef     string
}

func (s *delegatedOAuthState) record(tenant, identityRef string, err error) {
	if s == nil || err == nil {
		return
	}
	var oauthErr *connections.DelegatedOAuthRequiredError
	if errors.As(err, &oauthErr) && oauthErr != nil {
		s.mu.Lock()
		s.err = oauthErr
		s.mu.Unlock()
		return
	}
	if errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
		s.mu.Lock()
		s.err = &connections.DelegatedOAuthRequiredError{
			TenantID:    tenant,
			IdentityRef: identityRef,
			Reason:      identityplex.DelegatedOAuthReason(err),
		}
		s.mu.Unlock()
		return
	}
	if errors.Is(err, identityplex.ErrSessionStoragePolicyMismatch) {
		profileRef := strings.TrimPrefix(identityRef, "delegated-oauth:")
		if profileRef == identityRef {
			profileRef = ""
		}
		s.mu.Lock()
		s.policyMismatch = true
		s.tenant = tenant
		s.identityRef = identityRef
		s.profileRef = profileRef
		s.mu.Unlock()
	}
}

func (s *delegatedOAuthState) get() *connections.DelegatedOAuthRequiredError {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *delegatedOAuthState) getPolicyMismatch() (string, string, bool) {
	if s == nil {
		return "", "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.identityRef, s.profileRef, s.policyMismatch
}

func (s *delegatedOAuthState) shouldIntercept() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err != nil || s.policyMismatch
}

func writeSessionStoragePolicyMismatch(w http.ResponseWriter, r *http.Request, identityRef, profileRef string) {
	details := map[string]any{
		"reason": "session_storage_policy_mismatch",
	}
	if identityRef != "" {
		details["identity_ref"] = identityRef
	}
	msg := "existing delegated OAuth session secret does not match the configured session location/KMS policy; delete the old session secret and re-authorize"
	if profileRef != "" {
		authorizePath := "/api/v1/identity/oauth-profiles/" + url.PathEscape(profileRef) + "/authorize"
		details["oauth_profile_ref"] = profileRef
		details["authorize_path"] = authorizePath
		msg = fmt.Sprintf("existing delegated OAuth session secret for profile %q does not match the configured session location/KMS policy; delete the old session secret, then run aiplex identity authorize %s or POST %s", profileRef, profileRef, authorizePath)
	}
	w.Header().Set("Cache-Control", "no-store")
	if r != nil && accessPointRequest(r) {
		errorcode.Set(w.Header(), "CREDENTIAL_UNAVAILABLE")
	}
	ErrorWithDetails(w, r, http.StatusServiceUnavailable, "CREDENTIAL_UNAVAILABLE", msg, details)
}

type delegatedOAuthResponseWriter struct {
	http.ResponseWriter
	state       *delegatedOAuthState
	wrote       bool
	intercepted bool
}

func (w *delegatedOAuthResponseWriter) WriteHeader(status int) {
	if w.wrote || w.intercepted {
		return
	}
	if status == http.StatusServiceUnavailable && w.state.shouldIntercept() {
		w.intercepted = true
		return
	}
	w.wrote = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *delegatedOAuthResponseWriter) Write(p []byte) (int, error) {
	if !w.wrote && !w.intercepted {
		w.WriteHeader(http.StatusOK)
	}
	if w.intercepted {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func (w *delegatedOAuthResponseWriter) Flush() { _ = w.FlushError() }

func (w *delegatedOAuthResponseWriter) FlushError() error {
	if w.intercepted {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *delegatedOAuthResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if w.intercepted || w.wrote {
		return nil, nil, fmt.Errorf("response already written")
	}
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("hijack unsupported")
	}
	w.wrote = true
	return h.Hijack()
}

func (w *delegatedOAuthResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func sanitizeHeaderQuoted(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func delegatedOAuthDetails(oauthErr *connections.DelegatedOAuthRequiredError) (map[string]any, string) {
	details := map[string]any{}
	if oauthErr.IdentityRef != "" {
		details["identity_ref"] = oauthErr.IdentityRef
	}
	authorizePath := ""
	if oauthErr.OAuthProfileRef != "" {
		escapedRef := url.PathEscape(oauthErr.OAuthProfileRef)
		authorizePath = "/api/v1/identity/oauth-profiles/" + escapedRef + "/authorize"
		details["oauth_profile_ref"] = oauthErr.OAuthProfileRef
		details["authorize_path"] = authorizePath
		details["callback_path"] = "/api/v1/identity/oauth-profiles/" + escapedRef + "/callback"
		details["status_path"] = "/api/v1/identity/oauth-profiles/" + escapedRef + "/status"
	}
	if oauthErr.Preset != "" {
		details["preset"] = oauthErr.Preset
	}
	if oauthErr.DisplayName != "" {
		details["display_name"] = oauthErr.DisplayName
	}
	if oauthErr.Issuer != "" {
		details["issuer"] = oauthErr.Issuer
	}
	if oauthErr.AuthorizationEndpoint != "" {
		details["authorization_endpoint"] = oauthErr.AuthorizationEndpoint
	}
	if oauthErr.TokenEndpoint != "" {
		details["token_endpoint"] = oauthErr.TokenEndpoint
	}
	if oauthErr.ClientID != "" {
		details["client_id"] = oauthErr.ClientID
	}
	if len(oauthErr.Scopes) > 0 {
		details["scopes"] = append([]string(nil), oauthErr.Scopes...)
	}
	if len(oauthErr.RedirectURIs) > 0 {
		details["redirect_uris"] = append([]string(nil), oauthErr.RedirectURIs...)
	}
	if oauthErr.PKCERequired {
		details["pkce_required"] = true
	}
	if oauthErr.HostedDomain != "" {
		details["hosted_domain"] = oauthErr.HostedDomain
	}
	if oauthErr.LoginMethod != nil {
		details["login_method"] = oauthErr.LoginMethod
	}
	if oauthErr.Reason != "" {
		details["reason"] = oauthErr.Reason
	}
	return details, authorizePath
}

func writeDelegatedOAuthHeaders(w http.ResponseWriter, r *http.Request, oauthErr *connections.DelegatedOAuthRequiredError, authorizePath, description string) {
	wwwAuth := `Bearer realm="aiplex", error="delegated_oauth_required", error_description="` + sanitizeHeaderQuoted(description) + `"`
	if oauthErr.OAuthProfileRef != "" {
		wwwAuth += fmt.Sprintf(`, oauth_profile_ref="%s", authorize_path="%s"`,
			sanitizeHeaderQuoted(oauthErr.OAuthProfileRef),
			sanitizeHeaderQuoted(authorizePath))
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("WWW-Authenticate", wwwAuth)
	if r != nil && accessPointRequest(r) {
		errorcode.Set(w.Header(), "DELEGATED_OAUTH_REQUIRED")
	}
}

func writeDelegatedOAuthRequired(w http.ResponseWriter, r *http.Request, err error) bool {
	var oauthErr *connections.DelegatedOAuthRequiredError
	hasTyped := errors.As(err, &oauthErr) && oauthErr != nil
	if !hasTyped && !errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
		return false
	}
	if !hasTyped {
		oauthErr = &connections.DelegatedOAuthRequiredError{
			Reason: identityplex.DelegatedOAuthReason(err),
		}
	}

	details, authorizePath := delegatedOAuthDetails(oauthErr)
	// Access points render only the message in the client's native wire
	// format, so keep the recovery action in both the message and challenge.
	msg := "delegated OAuth authorization required"
	switch oauthErr.Reason {
	case identityplex.OAuthReasonSessionPolicy:
		msg = "Your organization's session policy requires you to sign in again (invalid_rapt)"
	case identityplex.OAuthReasonInvalidGrant:
		msg = "The provider rejected the delegated OAuth grant (invalid_grant). Sign in again"
	}
	writeDelegatedOAuthHeaders(w, r, oauthErr, authorizePath, msg)
	if oauthErr.OAuthProfileRef != "" {
		command := "aiplex identity authorize " + oauthErr.OAuthProfileRef
		if len(oauthErr.RedirectURIs) > 1 {
			command += " --redirect-uri <registered-uri>"
		}
		msg = fmt.Sprintf("%s for profile %q. Run %s or POST %s", msg, oauthErr.OAuthProfileRef, command, authorizePath)
	}
	var reqID, traceID string
	if r != nil {
		reqID = GetRequestID(r.Context())
		traceID = telemetry.TraceID(r.Context())
	}
	JSON(w, http.StatusUnauthorized, models.APIError{
		Code:      "DELEGATED_OAUTH_REQUIRED",
		Message:   msg,
		Details:   details,
		RequestID: reqID,
		TraceID:   traceID,
	})
	return true
}
