package api

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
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

// delegatedOAuthState keeps why a delegated session gave no token during one
// dispatch. The gateway that asked for the token reports only that no
// credential was available.
type delegatedOAuthState struct {
	mu  sync.Mutex
	err error
}

// record returns err with the code that a WebSocket session is closed with,
// because its HTTP answer has been sent by then.
func (s *delegatedOAuthState) record(err error) error {
	var unavailable *identityplex.SessionUnavailableError
	status := &execution.StatusError{Status: http.StatusUnauthorized, Code: "DELEGATED_OAUTH_REQUIRED", Message: "delegated OAuth authorization required"}
	switch {
	case errors.Is(err, identityplex.ErrDelegatedOAuthRequired):
	case errors.As(err, &unavailable):
		status = &execution.StatusError{Status: http.StatusServiceUnavailable, Code: "CREDENTIAL_UNAVAILABLE", Message: sessionUnavailableMessage(unavailable.Reason)}
	default:
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
	return status
}

func (s *delegatedOAuthState) get() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// delegatedOAuthResponseWriter replaces the gateway's 503 with the recorded
// reason. The caller must call finish after the gateway returns.
type delegatedOAuthResponseWriter struct {
	http.ResponseWriter
	state       *delegatedOAuthState
	wrote       bool
	intercepted bool
	hijacked    bool
}

func (w *delegatedOAuthResponseWriter) finish(r *http.Request, usage *usageCapture) {
	err := w.state.get()
	if w.hijacked && err != nil {
		usage.uncosted()
		usage.noteClass(delegatedOAuthClass(err))
		return
	}
	if err == nil || w.wrote {
		return
	}
	for _, name := range []string{"Content-Length", "X-Content-Type-Options", "Content-Type", errorcode.Header} {
		w.Header().Del(name)
	}
	usage.uncosted()
	usage.noteClass(writeDelegatedOAuthError(w.ResponseWriter, r, err))
}

// delegatedOAuthClass is the error class of the usage record, or "" when err
// does not come from a delegated session.
func delegatedOAuthClass(err error) string {
	var unavailable *identityplex.SessionUnavailableError
	switch {
	case errors.Is(err, identityplex.ErrDelegatedOAuthRequired):
		return "delegated_oauth_required"
	case errors.As(err, &unavailable):
		return "delegated_oauth_unavailable"
	}
	return ""
}

func (w *delegatedOAuthResponseWriter) WriteHeader(status int) {
	if w.wrote || w.intercepted {
		return
	}
	if status == http.StatusServiceUnavailable && w.state.get() != nil {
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
	w.wrote, w.hijacked = true, true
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
	case identityplex.OAuthReasonSignedOut:
		msg = "You signed out of this delegated OAuth session. Sign in again"
	case identityplex.OAuthReasonStoragePolicy:
		msg = "Your delegated OAuth session is stored outside the location or key that this deployment requires. Sign in again to replace it"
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

// writeDelegatedOAuthError answers a call whose delegated session gave no
// token and returns the class for the usage ledger, or "" when err has another
// cause.
func writeDelegatedOAuthError(w http.ResponseWriter, r *http.Request, err error) string {
	var unavailable *identityplex.SessionUnavailableError
	if !writeDelegatedOAuthRequired(w, r, err) && errors.As(err, &unavailable) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", retry.FormatRetryAfter(cmp.Or(unavailable.RetryAfter, 10*time.Second)))
		ErrorWithDetails(w, r, http.StatusServiceUnavailable, "CREDENTIAL_UNAVAILABLE", sessionUnavailableMessage(unavailable.Reason), map[string]any{"reason": unavailable.Reason})
	}
	return delegatedOAuthClass(err)
}

func sessionUnavailableMessage(reason string) string {
	cause := "The stored delegated OAuth session cannot be read"
	switch reason {
	case identityplex.OAuthReasonStorageRateLimited:
		cause = "Secret Manager is throttling requests for delegated OAuth sessions"
	case identityplex.OAuthReasonCleanupPending:
		cause = "A replaced delegated OAuth session cannot be destroyed, so its token is not refreshed"
	case identityplex.OAuthReasonRefreshFailed:
		cause = "The delegated OAuth token could not be refreshed"
	}
	return cause + " (" + reason + "). You are still signed in; try again later"
}
