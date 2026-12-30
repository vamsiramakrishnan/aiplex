package toolexec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
)

type TokenSource interface {
	Token(context.Context) (string, error)
}
type TokenSourceFunc func(context.Context) (string, error)

func (f TokenSourceFunc) Token(ctx context.Context) (string, error) {
	if f == nil {
		return "", fmt.Errorf("operator token source unavailable")
	}
	return f(ctx)
}

type Invocation struct {
	Context    contracts.RequestContext
	Connection Connection
	Request    Request
	Headers    http.Header
}

// Credential applies one upstream credential to an outbound request. It must
// refuse requests that do not target the origin it is bound to.
type Credential interface {
	Apply(*http.Request) error
}

// CredentialSource yields the credential for one dispatch. It is an
// alternative to TokenSource for connections with an explicit auth block.
type CredentialSource func(context.Context) (Credential, error)

type bearerToken string

func (b bearerToken) Apply(r *http.Request) error {
	r.Header.Set("Authorization", "Bearer "+string(b))
	return nil
}

type Options struct {
	HTTPClient  *http.Client
	TokenSource TokenSource
	Credentials CredentialSource
	// Unauthorized is called when the upstream answers HTTP 401 for the
	// credential it was sent, so cached tokens can be invalidated.
	Unauthorized func(context.Context, Credential)
	// Sampling answers one sampling/createMessage request that the tool server
	// sends while a tools/call runs. It requires an isolated-session
	// connection, and only tools/call declares the capability. Nil refuses
	// server requests.
	Sampling func(context.Context, json.RawMessage) (json.RawMessage, *SamplingError)
	// List enables governed tools/list. Nil keeps tools/call only.
	List      *ListOptions
	Context   func(*http.Request) (contracts.RequestContext, error)
	Authorize func(context.Context, contracts.RequestContext, Connection, Request) error
	Prepare   func(context.Context, Invocation) (execution.Lease, error)
	// BeforeDispatch rechecks current host admission before credentials
	// and each dispatch, including transport retries. It must be safe to repeat
	// and also runs for tools/list and when Prepare is nil. Listing retains its
	// separate authorizer; this callback must not require a tools/call name for it.
	BeforeDispatch func(context.Context) error
	// InspectRequest runs once after authorization and before the quota
	// lease and dispatch. It returns the request body to send (the caller's
	// bytes unless a hook transformed them). A *Denial refuses the call.
	InspectRequest func(context.Context, Request) ([]byte, error)
	// InspectResponse runs once on a complete, valid successful response
	// before it is written. A *Denial refuses the call.
	InspectResponse func(ctx context.Context, request Request, mediaType string, body []byte) ([]byte, error)
	// Retry retries transport failures of tools/list and of tools/call on
	// tools the host marks repeatable (retry.go). Nil never retries.
	Retry *TransportRetry
	// ObserveUsage receives a call's usage (requests, tool_calls, response
	// bytes and duration; usage.go) when the call has no execution lease.
	// With a lease, the lease's terminal observation carries the same
	// counters instead, so usage is reported once.
	ObserveUsage func(context.Context, map[string]int64)
	// ObserveResult receives the outcome of the upstream request once per
	// call, listing or primitive that got as far as sending one, with or
	// without an execution lease. Err holds an *execution.UpstreamError when
	// the upstream gave no complete answer.
	ObserveResult func(context.Context, execution.Result)
	// SchemaPin verifies upstream tools/list responses against pinned schema
	// digests to detect rug-pull modifications and unpinned additions.
	SchemaPin *SchemaPinPolicy
	// OnSchemaDrift receives schema drift findings when VerifyToolList detects
	// modified or unpinned tools (in both "audit" and "enforce" modes).
	OnSchemaDrift func(context.Context, Connection, []SchemaDrift)
	// AuthorizePrimitive authorizes governed MCP primitive requests (tools/call,
	// tools/list, resources/list, resources/read, resources/templates/list,
	// prompts/list, prompts/get). Nil keeps tools/call (+ optional List) only.
	AuthorizePrimitive func(context.Context, contracts.RequestContext, Connection, PrimitiveRequest) error
	// Sessions enables ownership-bound MCP-Session-Id verification and binding.
	// Nil retains stateless-only refusal of MCP-Session-Id headers.
	Sessions SessionStore
	// AccessPointID optionally resolves the current access point ID for
	// session ownership binding.
	AccessPointID func(*http.Request) string
	// SessionTTL sets the TTL applied when creating sessions or extending them
	// on Touch. Zero defaults to DefaultSessionTTL on creation and preserves
	// existing expiration on Touch.
	SessionTTL time.Duration
	// Now optionally overrides the clock used when creating sessions.
	Now               func() time.Time
	AllowHTTPForTests bool
	MaxBodyBytes      int64
	MaxResponseBytes  int64
	MaxDuration       time.Duration
}

type Gateway struct {
	connection Connection
	options    Options
	client     *http.Client
}

func NewGateway(connection Connection, options Options) (*Gateway, error) {
	if err := connection.Validate(); err != nil {
		return nil, err
	}
	u, _ := url.Parse(connection.Endpoint)
	if u.Scheme != "https" && !options.AllowHTTPForTests {
		return nil, fmt.Errorf("tool endpoint requires HTTPS")
	}
	if options.HTTPClient == nil || (!tokenSourcePresent(options.TokenSource) && options.Credentials == nil) || options.Context == nil || (options.Authorize == nil && options.AuthorizePrimitive == nil) {
		return nil, fmt.Errorf("safe HTTP, operator token, verified context and authorizer are required")
	}
	if options.SchemaPin != nil {
		if err := options.SchemaPin.Validate(); err != nil {
			return nil, err
		}
		options.SchemaPin = options.SchemaPin.Clone()
	}
	if connection.Mode == IsolatedSession {
		// Upstream session IDs are private to one operation. Never persist a
		// server-selected ID or replay an operation after a transport failure.
		options.Sessions = nil
		options.Retry = nil
	}
	if options.Sampling != nil && connection.Mode != IsolatedSession {
		return nil, fmt.Errorf("sampling requires an %s connection", IsolatedSession)
	}
	if options.SessionTTL < 0 {
		return nil, fmt.Errorf("session TTL must be non-negative")
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.MaxBodyBytes == 0 {
		options.MaxBodyBytes = 1 << 20
	}
	if options.MaxResponseBytes == 0 {
		options.MaxResponseBytes = 8 << 20
	}
	if options.MaxDuration == 0 {
		options.MaxDuration = DefaultMaxDuration
	}
	// A connection's own bounds apply to its calls (usage.go); a quota
	// binding that meters bytes or duration reserves exactly these.
	options.MaxResponseBytes = connection.EffectiveMaxResponseBytes(options.MaxResponseBytes)
	options.MaxDuration = connection.EffectiveMaxDuration(options.MaxDuration)
	if options.MaxBodyBytes < 1 || options.MaxBodyBytes > 8<<20 || options.MaxResponseBytes < 1 || options.MaxResponseBytes > 64<<20 || options.MaxDuration < time.Second || options.MaxDuration > 30*time.Minute {
		return nil, fmt.Errorf("tool execution bounds are invalid")
	}
	client := *options.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Jar = nil
	connection.AllowedTools = append([]string(nil), connection.AllowedTools...)
	return &Gateway{connection: connection, options: options, client: &client}, nil
}

func tokenSourcePresent(source TokenSource) bool {
	if source == nil {
		return false
	}
	value := reflect.ValueOf(source)
	switch value.Kind() {
	case reflect.Pointer, reflect.Func, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan:
		return !value.IsNil()
	}
	return true
}

func (g *Gateway) Connection() Connection {
	c := g.connection
	c.AllowedTools = append([]string(nil), c.AllowedTools...)
	return c
}

func (g *Gateway) now() time.Time {
	if g.options.Now != nil {
		return g.options.Now().UTC()
	}
	return time.Now().UTC()
}

func (g *Gateway) sessionOwner(r *http.Request, trusted contracts.RequestContext) SessionOwner {
	apID := ""
	if g.options.AccessPointID != nil {
		apID = g.options.AccessPointID(r)
	}
	return SessionOwner{
		TenantID:      trusted.TenantID,
		PrincipalID:   trusted.PrincipalID,
		ActorID:       trusted.ActorID,
		AccessPointID: apID,
		ConnectionID:  g.connection.ID,
	}
}

func (g *Gateway) writeSessionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrSessionForbidden):
		errorcode.Refuse(w, http.StatusForbidden, "SESSION_FORBIDDEN", "session ownership mismatch")
	case errors.Is(err, ErrSessionExpired):
		errorcode.Refuse(w, http.StatusUnauthorized, "SESSION_EXPIRED", "session expired")
	case errors.Is(err, ErrSessionNotFound):
		errorcode.Refuse(w, http.StatusNotFound, "SESSION_NOT_FOUND", "session not found")
	case errors.Is(err, ErrInvalidSession):
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid session")
	default:
		errorcode.Refuse(w, http.StatusServiceUnavailable, "SESSION_UNAVAILABLE", "session store unavailable")
	}
}

func (g *Gateway) upstreamSessionAllowed(reqSessionID string, header http.Header) bool {
	if g.connection.Mode == IsolatedSession {
		return sameIsolatedSession(header, reqSessionID)
	}
	respSessionID := header.Get("MCP-Session-Id")
	if g.options.Sessions == nil {
		return respSessionID == ""
	}
	if respSessionID == "" {
		return true
	}
	if !validSessionID(respSessionID) {
		return false
	}
	if reqSessionID != "" && respSessionID != reqSessionID {
		return false
	}
	return true
}

func (g *Gateway) bindResponseSession(ctx context.Context, w http.ResponseWriter, owner SessionOwner, reqSessionID, respSessionID string) bool {
	if g.options.Sessions == nil || respSessionID == "" || reqSessionID != "" {
		return true
	}
	now := g.now()
	ttl := g.options.SessionTTL
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	sess := Session{
		ID:              respSessionID,
		Owner:           owner,
		ProtocolVersion: g.connection.ProtocolVersion,
		CreatedAt:       now,
		LastSeenAt:      now,
		ExpiresAt:       now.Add(ttl),
	}
	if err := g.options.Sessions.Put(ctx, sess); err != nil {
		g.writeSessionError(w, err)
		return false
	}
	return true
}

func (g *Gateway) finishResponseSession(ctx context.Context, w http.ResponseWriter, owner SessionOwner, reqSessionID, respSessionID string) bool {
	if !g.bindResponseSession(ctx, w, owner, reqSessionID, respSessionID) {
		return false
	}
	if g.options.Sessions != nil && respSessionID != "" {
		w.Header().Set("MCP-Session-Id", respSessionID)
	}
	return true
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.serveHTTP(w, r)
}

// ServePrimitiveHTTP serves governed MCP primitive requests (tools/list,
// tools/call, resources/list, resources/read, resources/templates/list,
// prompts/list, prompts/get) failing closed if AuthorizePrimitive is nil.
func (g *Gateway) ServePrimitiveHTTP(w http.ResponseWriter, r *http.Request) {
	if g.options.AuthorizePrimitive == nil {
		errorcode.Refuse(w, http.StatusForbidden, "FORBIDDEN", "primitive authorization is not configured")
		return
	}
	g.serveHTTP(w, r)
}

func (g *Gateway) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete && g.options.Sessions != nil {
		g.serveSessionDelete(w, r)
		return
	}
	if r.Method != http.MethodPost {
		if g.options.Sessions != nil {
			w.Header().Set("Allow", "POST, DELETE")
		} else {
			w.Header().Set("Allow", http.MethodPost)
		}
		errorcode.Refuse(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "POST required")
		return
	}
	if g.connection.Mode == IsolatedSession && (len(r.Header.Values("MCP-Session-Id")) > 0 || len(r.Header.Values("Last-Event-ID")) > 0) {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "isolated-session does not accept client session or replay headers")
		return
	}
	if r.Header.Get("Last-Event-ID") != "" {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "session and replay transports are unsupported by this connection")
		return
	}
	reqSessionID := r.Header.Get("MCP-Session-Id")
	if g.options.Sessions == nil && reqSessionID != "" {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "session and replay transports are unsupported by this connection")
		return
	}
	if g.options.Sessions != nil && reqSessionID != "" && !validSessionID(reqSessionID) {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid MCP-Session-Id header")
		return
	}
	if v := r.Header.Get("MCP-Protocol-Version"); v != "" && v != g.connection.ProtocolVersion {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "MCP protocol version does not match the connection")
		return
	}
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		errorcode.Refuse(w, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE", "JSON content type required")
		return
	}
	bounded, cancel := context.WithTimeout(r.Context(), g.options.MaxDuration)
	defer cancel()
	r = r.WithContext(bounded)
	trusted, err := g.options.Context(r)
	if err != nil || trusted.Validate() != nil {
		errorcode.Refuse(w, http.StatusUnauthorized, "UNAUTHENTICATED", "verified request context required")
		return
	}
	if trusted.ResourceID != g.connection.ID {
		errorcode.Refuse(w, http.StatusForbidden, "FORBIDDEN", "request context connection mismatch")
		return
	}
	var owner SessionOwner
	if g.options.Sessions != nil {
		owner = g.sessionOwner(r, trusted)
		if reqSessionID != "" {
			sess, err := g.options.Sessions.GetVerified(r.Context(), owner, reqSessionID)
			if err != nil {
				g.writeSessionError(w, err)
				return
			}
			if sess.ProtocolVersion != "" {
				if v := r.Header.Get("MCP-Protocol-Version"); v != "" && v != sess.ProtocolVersion {
					errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "MCP protocol version does not match the session")
					return
				}
			}
			if _, err = g.options.Sessions.Touch(r.Context(), owner, reqSessionID, g.options.SessionTTL); err != nil {
				g.writeSessionError(w, err)
				return
			}
		}
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, g.options.MaxBodyBytes+1))
	if err != nil || int64(len(body)) > g.options.MaxBodyBytes {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid or oversized tool request")
		return
	}
	if g.options.List != nil && isListRequest(body) {
		g.serveList(w, r, trusted, body, reqSessionID, owner)
		return
	}
	if g.options.AuthorizePrimitive != nil {
		primReq, err := parsePrimitiveRequest(body, g.options.MaxBodyBytes)
		if err != nil {
			errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
			return
		}
		if primReq.Method != MethodToolsCall {
			if g.connection.Mode == IsolatedSession {
				errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "isolated-session supports governed tools/list and tools/call only")
				return
			}
			g.servePrimitive(w, r, trusted, primReq, reqSessionID, owner)
			return
		}
		g.serveToolCall(w, r, trusted, body, &primReq, reqSessionID, owner)
		return
	}
	g.serveToolCall(w, r, trusted, body, nil, reqSessionID, owner)
}

func (g *Gateway) serveSessionDelete(w http.ResponseWriter, r *http.Request) {
	bounded, cancel := context.WithTimeout(r.Context(), g.options.MaxDuration)
	defer cancel()
	r = r.WithContext(bounded)
	trusted, err := g.options.Context(r)
	if err != nil || trusted.Validate() != nil {
		errorcode.Refuse(w, http.StatusUnauthorized, "UNAUTHENTICATED", "verified request context required")
		return
	}
	if trusted.ResourceID != g.connection.ID {
		errorcode.Refuse(w, http.StatusForbidden, "FORBIDDEN", "request context connection mismatch")
		return
	}
	sessionID := r.Header.Get("MCP-Session-Id")
	if !validSessionID(sessionID) {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "valid MCP-Session-Id header is required")
		return
	}
	owner := g.sessionOwner(r, trusted)
	if err := g.options.Sessions.Delete(r.Context(), owner, sessionID); err != nil {
		g.writeSessionError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) servePrimitive(w http.ResponseWriter, r *http.Request, trusted contracts.RequestContext, req PrimitiveRequest, reqSessionID string, owner SessionOwner) {
	if err := g.options.AuthorizePrimitive(r.Context(), copyContext(trusted), g.Connection(), copyPrimitiveRequest(req)); err != nil {
		var failure *execution.StatusError
		if errors.As(err, &failure) {
			executionError(w, err, "primitive authorization unavailable")
			return
		}
		rpcDenied(w, req.ID, err)
		return
	}
	upstreamBody, err := withTraceMeta(r.Context(), req.Body)
	if err != nil {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	response, raw, message := g.readExchange(r.Context(), w, upstreamBody, reqSessionID, req.ID, "primitive response was invalid")
	if message == nil {
		return
	}
	if req.Method == MethodToolsList && g.options.SchemaPin != nil && g.options.SchemaPin.Mode != SchemaPinModeOff {
		if !g.verifyPrimitiveListSchemaPins(r.Context(), w, req.ID, message) {
			return
		}
	}
	if !g.finishResponseSession(r.Context(), w, owner, reqSessionID, response.Header.Get("MCP-Session-Id")) {
		return
	}
	for _, name := range []string{"Content-Type", "Cache-Control", "X-Request-ID"} {
		if value := response.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(raw)
}

// readExchange sends a listing or a primitive, which only read: a transport
// failure may be retried (retry.go). It returns the upstream's answer, the bytes
// of its body and the JSON-RPC response in them. When there is none it has
// refused the request, and the response is nil.
func (g *Gateway) readExchange(ctx context.Context, w http.ResponseWriter, body []byte, sessionID string, id json.RawMessage, invalid string) (*http.Response, []byte, []byte) {
	credential, response, failure := g.sendWithSession(ctx, http.MethodPost, body, true, sessionID)
	if failure != nil {
		g.observeResult(ctx, execution.Result{NotSent: failure.notSent, Err: failure.err})
		if execution.CallerGone(ctx) {
			return nil, nil, nil
		}
		if _, ok := failure.err.(errCredential); ok {
			errorcode.Refuse(w, http.StatusServiceUnavailable, "CREDENTIAL_UNAVAILABLE", "operator tool credential unavailable")
			return nil, nil, nil
		}
		err := failure.err
		var upstream *execution.UpstreamError
		if errors.As(err, &upstream) {
			err = upstream.Refusal()
		}
		executionError(w, err, "tool authorization changed")
		return nil, nil, nil
	}
	defer func() { _ = response.Body.Close() }()
	g.unauthorized(ctx, response, credential)
	raw, err := io.ReadAll(io.LimitReader(response.Body, g.options.MaxResponseBytes+1))
	complete := err == nil && int64(len(raw)) <= g.options.MaxResponseBytes
	media, _, mediaErr := mime.ParseMediaType(response.Header.Get("Content-Type"))
	var message []byte
	switch {
	case !complete || mediaErr != nil || response.StatusCode < 200 || response.StatusCode > 299 || !g.upstreamSessionAllowed(sessionID, response.Header):
	case media == "application/json" && ValidateResponse(raw, id) == nil:
		message = raw
	case media == "text/event-stream" && g.connection.streamable():
		message, _ = streamTerminal(raw, id)
	}
	if message != nil {
		g.observeResult(ctx, execution.Result{StatusCode: response.StatusCode, ResponseComplete: true, Terminal: true})
		return response, raw, message
	}
	if err == nil {
		err = errors.New(invalid)
	}
	g.observeResult(ctx, execution.Result{StatusCode: response.StatusCode, ResponseComplete: complete, Rejected: complete && execution.RejectedBeforeProcessing(response.StatusCode), Err: err})
	if execution.CallerGone(ctx) {
		return nil, nil, nil
	}
	if failure := timedOut(err); failure != nil {
		executionError(w, failure.Refusal(), "")
		return nil, nil, nil
	}
	errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", invalid)
	return nil, nil, nil
}

// timedOut is the failure of an answer that did not end within the call's limit.
// Any other answer that cannot be read is an invalid one.
func timedOut(err error) *execution.UpstreamError {
	var failure *execution.UpstreamError
	if errors.As(err, &failure) && failure.TimedOut {
		return failure
	}
	return nil
}

func (g *Gateway) observeResult(ctx context.Context, result execution.Result) {
	if g.options.ObserveResult != nil {
		g.options.ObserveResult(ctx, result)
	}
}

func (g *Gateway) serveToolCall(w http.ResponseWriter, r *http.Request, trusted contracts.RequestContext, body []byte, primReq *PrimitiveRequest, reqSessionID string, owner SessionOwner) {
	request, ok := g.authorizeAndInspectToolCall(w, r, trusted, body, primReq)
	if !ok {
		return
	}
	run, lease, ok := g.prepareToolExecutionRun(w, r, trusted, request)
	if !ok {
		return
	}
	uncertain := execution.Result{Err: errors.New("tool execution did not establish terminal usage")}
	defer func() { _ = run.Close(uncertain) }()
	// The upstream sees the exchange's span context in params._meta as well as
	// in the HTTP headers; the rest of the caller's request is relayed
	// byte for byte. A transport retry (retry.go) re-sends exactly this
	// patched body: policy rules and hooks have already run and do not run
	// again.
	upstreamBody, err := withTraceMeta(r.Context(), request.Body)
	if err != nil {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid or oversized tool request")
		return
	}
	reqSessionID, closeSession, ok := g.operationSession(r.Context(), w, reqSessionID, g.options.Sampling != nil)
	if !ok {
		return
	}
	defer closeSession()
	// The credential is checked before the dispatch claim; send acquires it
	// again for each try.
	if g.options.BeforeDispatch != nil {
		if err = g.options.BeforeDispatch(r.Context()); err != nil {
			executionError(w, err, "tool authorization changed")
			return
		}
	}
	if _, _, err = g.upstreamRequestWithSession(r.Context(), http.MethodPost, upstreamBody, reqSessionID); err != nil {
		errorcode.Refuse(w, http.StatusServiceUnavailable, "CREDENTIAL_UNAVAILABLE", "operator tool credential unavailable")
		return
	}
	if g.options.BeforeDispatch != nil {
		if err = g.options.BeforeDispatch(r.Context()); err != nil {
			executionError(w, err, "tool authorization changed")
			return
		}
	}
	if err = run.BeforeDispatch(r.Context()); err != nil {
		executionError(w, err, "tool dispatch denied")
		return
	}
	// Only a usage-metering lease receives never-started results (the rule
	// shared with model exchanges, pkg/execution dispatch.go); a
	// request-count lease keeps its contract unchanged.
	metered := lease != nil && usageProfile(lease)
	finishEarly := func(result execution.Result) {
		if fErr := run.Finish(result); fErr != nil {
			slog.Warn("tool execution lease finish failed", "error", fErr)
		}
	}
	repeatable := g.options.Retry != nil && g.options.Retry.Call != nil && g.options.Retry.Call(r.Context(), copyRequest(request))
	// The duration runs on the gateway clock (monotonic when using time.Now)
	// from the first dispatch to the end of the response body.
	dispatchedAt := g.options.Now()
	credential, response, failure := g.sendWithSession(r.Context(), http.MethodPost, upstreamBody, repeatable, reqSessionID)
	if failure != nil {
		uncertain.Err = failure.err
		g.handleToolSendFailure(w, r.Context(), failure, metered, finishEarly)
		return
	}
	defer response.Body.Close()
	uncertain.StatusCode = response.StatusCode
	g.unauthorized(r.Context(), response, credential)
	responseBody, readErr := g.readToolResponse(r.Context(), response, reqSessionID)
	elapsed := g.options.Now().Sub(dispatchedAt)
	complete := readErr == nil && int64(len(responseBody)) <= g.options.MaxResponseBytes
	if readErr != nil {
		uncertain.Err = readErr
	} else if complete {
		uncertain.Err = execution.ErrEndedByUpstream
	}
	media, _, mediaErr := mime.ParseMediaType(response.Header.Get("Content-Type"))
	invalid := g.validateToolResponse(media, responseBody, request.ID)
	respSessionID := response.Header.Get("MCP-Session-Id")
	sessionHeaderValid := g.upstreamSessionAllowed(reqSessionID, response.Header)
	terminal := complete && response.StatusCode >= 200 && response.StatusCode < 300 && mediaErr == nil && sessionHeaderValid && invalid == nil
	if !terminal {
		asked := sessionHeaderValid && response.StatusCode >= 200 && response.StatusCode < 300 && errors.Is(invalid, errServerRequest)
		g.handleNonTerminalToolResponse(w, r.Context(), response.StatusCode, complete, readErr, asked, metered, finishEarly)
		return
	}
	g.completeToolCall(w, r, request, lease, run, response.StatusCode, media, response.Header, responseBody, elapsed, owner, reqSessionID, respSessionID)
}

// validateToolResponse reports why a body is no valid answer to the call id.
func (g *Gateway) validateToolResponse(media string, body []byte, id json.RawMessage) error {
	if media == "text/event-stream" && g.connection.streamable() {
		return validateStreamResponse(body, id)
	}
	if media != "application/json" {
		return errors.New("unsupported tool response media type")
	}
	return ValidateResponse(body, id)
}

func (g *Gateway) handleToolSendFailure(w http.ResponseWriter, ctx context.Context, failure *sendFailure, metered bool, finishEarly func(execution.Result)) {
	// notSent: a dial refused, an endpoint policy refusal, or a credential
	// that could not be resolved for the try.
	result := execution.Result{NotSent: failure.notSent, Err: failure.err}
	g.observeResult(ctx, result)
	if failure.notSent && metered {
		finishEarly(result)
	}
	if execution.CallerGone(ctx) {
		return
	}
	var upstream *execution.UpstreamError
	if errors.As(failure.err, &upstream) {
		writeToolUpstreamError(w, upstream)
		return
	}
	if _, ok := failure.err.(errCredential); ok {
		writeToolDispatchOutcomeError(w, http.StatusServiceUnavailable, "CREDENTIAL_UNAVAILABLE", "operator tool credential unavailable", failure.dispatch())
		return
	}
	executionDispatchError(w, failure.err, "tool authorization changed", failure.dispatch())
}

func (g *Gateway) handleNonTerminalToolResponse(w http.ResponseWriter, ctx context.Context, statusCode int, complete bool, readErr error, asked, metered bool, finishEarly func(execution.Result)) {
	rejected := complete && execution.RejectedBeforeProcessing(statusCode)
	err := readErr
	if err == nil {
		err = errors.New("tool response did not establish terminal usage")
	}
	g.observeResult(ctx, execution.Result{StatusCode: statusCode, ResponseComplete: complete, Rejected: rejected, Err: err})
	if metered && rejected {
		finishEarly(execution.Result{StatusCode: statusCode, ResponseComplete: true, Rejected: true, Err: errors.New("tool request refused before processing")})
	}
	if execution.CallerGone(ctx) {
		return
	}
	if failure := timedOut(readErr); failure != nil {
		writeToolUpstreamError(w, failure)
		return
	}
	if asked {
		writeToolDispatchOutcomeError(w, http.StatusBadGateway, "UPSTREAM_SERVER_REQUEST_UNSUPPORTED", "the tool server sent a request that this connection does not answer", "responded")
		return
	}
	writeToolDispatchOutcomeError(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool response did not establish terminal usage", "responded")
}

func (g *Gateway) authorizeAndInspectToolCall(w http.ResponseWriter, r *http.Request, trusted contracts.RequestContext, body []byte, primReq *PrimitiveRequest) (Request, bool) {
	request, err := ParseRequest(body, g.connection.AllowedTools)
	if err != nil {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return Request{}, false
	}
	if g.options.Authorize != nil {
		if err = g.options.Authorize(r.Context(), copyContext(trusted), g.Connection(), copyRequest(request)); err != nil {
			var failure *execution.StatusError
			if errors.As(err, &failure) {
				executionError(w, err, "tool authorization unavailable")
				return Request{}, false
			}
			rpcDenied(w, request.ID, err)
			return Request{}, false
		}
	}
	if g.options.AuthorizePrimitive != nil {
		var reqPrimitive PrimitiveRequest
		if primReq != nil {
			reqPrimitive = copyPrimitiveRequest(*primReq)
		} else {
			parsed, pErr := parsePrimitiveRequest(body, g.options.MaxBodyBytes)
			if pErr != nil {
				errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", pErr.Error())
				return Request{}, false
			}
			reqPrimitive = parsed
		}
		if err = g.options.AuthorizePrimitive(r.Context(), copyContext(trusted), g.Connection(), reqPrimitive); err != nil {
			var failure *execution.StatusError
			if errors.As(err, &failure) {
				executionError(w, err, "tool authorization unavailable")
				return Request{}, false
			}
			rpcDenied(w, request.ID, err)
			return Request{}, false
		}
	}
	if g.options.Authorize == nil && g.options.AuthorizePrimitive == nil {
		rpcDenied(w, request.ID, errors.New("tool authorizer unavailable"))
		return Request{}, false
	}
	if g.options.InspectRequest != nil {
		inspected, err := g.options.InspectRequest(r.Context(), copyRequest(request))
		if err != nil {
			rpcDenied(w, request.ID, err)
			return Request{}, false
		}
		if !bytes.Equal(inspected, request.Body) {
			// The transformed body is parsed again so the quota lease, the
			// digests and the dispatch all describe the bytes sent.
			id := request.ID
			if request, err = ParseRequest(inspected, g.connection.AllowedTools); err != nil {
				rpcDenied(w, id, &Denial{Status: http.StatusServiceUnavailable, Code: RPCForbidden, Reason: "hook_unavailable", Message: "a content policy check returned an invalid request"})
				return Request{}, false
			}
		}
	}
	return request, true
}

func (g *Gateway) prepareToolExecutionRun(w http.ResponseWriter, r *http.Request, trusted contracts.RequestContext, request Request) (*execution.Run, execution.Lease, bool) {
	var lease execution.Lease
	if g.options.Prepare != nil {
		headers := http.Header{}
		for _, key := range []string{"Idempotency-Key", "X-Aiplex-Funding-Account", "X-Aiplex-Operation-Id"} {
			if values := r.Header.Values(key); len(values) > 0 {
				headers[key] = append([]string(nil), values...)
			}
		}
		var err error
		lease, err = g.options.Prepare(r.Context(), Invocation{Context: copyContext(trusted), Connection: g.Connection(), Request: copyRequest(request), Headers: headers})
		if err != nil {
			executionError(w, err, "tool admission unavailable")
			return nil, nil, false
		}
		if lease == nil {
			executionError(w, errors.New("nil execution lease"), "tool admission unavailable")
			return nil, nil, false
		}
		if receipt, ok := lease.(execution.AttemptReceipt); ok {
			if attempt := receipt.AttemptID(); validIdentifier(attempt) {
				w.Header().Set("X-Aiplex-Attempt-ID", attempt)
			}
		}
	}
	return execution.NewRun(r.Context(), lease), lease, true
}

func (g *Gateway) verifyPrimitiveListSchemaPins(ctx context.Context, w http.ResponseWriter, id json.RawMessage, message []byte) bool {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(message, &envelope) != nil || envelope == nil {
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return false
	}
	if _, bad := hasCaseVariantKey(envelope, "result", "error"); bad {
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return false
	}
	if _, hasErr := envelope["error"]; hasErr {
		return true
	}
	var result map[string]json.RawMessage
	var entries []json.RawMessage
	if json.Unmarshal(envelope["result"], &result) != nil || result == nil {
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return false
	}
	if _, bad := hasCaseVariantKey(result, "tools"); bad || json.Unmarshal(result["tools"], &entries) != nil || len(entries) > 4096 {
		errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_INVALID", "tool list response was invalid")
		return false
	}
	return g.verifyListSchemaPins(ctx, w, id, entries)
}

func (g *Gateway) completeToolCall(w http.ResponseWriter, r *http.Request, request Request, lease execution.Lease, run *execution.Run, statusCode int, media string, respHeaders http.Header, responseBody []byte, elapsed time.Duration, owner SessionOwner, reqSessionID, respSessionID string) {
	if isTaskHandle(media, responseBody, request.ID) {
		g.refuseTaskHandle(w, r, run, statusCode)
		return
	}
	g.observeResult(r.Context(), execution.Result{StatusCode: statusCode, ResponseComplete: true, Terminal: true})
	usage := map[string]int64{"requests": 1, "tool_calls": 1, CounterToolResponseBytes: int64(len(responseBody)), CounterToolDurationMilliseconds: durationMilliseconds(elapsed, g.options.MaxDuration)}
	if lease == nil && g.options.ObserveUsage != nil {
		g.options.ObserveUsage(r.Context(), usage)
	}
	if lease != nil {
		err := run.Observe(execution.Observation{Source: "upstream", Counters: usage, Cumulative: true, Terminal: true})
		if err == nil {
			// A failed acknowledgement is retried through durable host evidence;
			// do not replace a terminal Finish with a contradictory unknown one.
			err = run.Finish(execution.Result{StatusCode: statusCode, ResponseComplete: true, Terminal: true})
		}
		if err != nil {
			executionDispatchError(w, err, "tool accounting acknowledgement unavailable", "responded")
			return
		}
	}
	if !g.bindResponseSession(r.Context(), w, owner, reqSessionID, respSessionID) {
		return
	}
	if g.options.InspectResponse != nil {
		inspected, err := g.options.InspectResponse(r.Context(), copyRequest(request), media, responseBody)
		if err != nil {
			rpcDenied(w, request.ID, err)
			return
		}
		responseBody = inspected
	}
	if g.options.Sessions != nil && respSessionID != "" {
		w.Header().Set("MCP-Session-Id", respSessionID)
	}
	for _, name := range []string{"Content-Type", "Cache-Control", "X-Request-ID"} {
		if value := respHeaders.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(statusCode)
	if _, err := w.Write(responseBody); err != nil {
		slog.Warn("tool response write failed", "error", err)
	}
}

func copyContext(value contracts.RequestContext) contracts.RequestContext {
	if value.MembershipSnapshotRef != nil {
		ref := *value.MembershipSnapshotRef
		value.MembershipSnapshotRef = &ref
	}
	return value
}

func validBearer(token string) bool {
	if token == "" {
		return false
	}
	for _, character := range token {
		if character < 0x21 || character > 0x7e {
			return false
		}
	}
	return true
}

type toolErrorBody struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	Dispatch          string `json:"dispatch,omitempty"`
	MayStillBeRunning *bool  `json:"may_still_be_running,omitempty"`
	AutomaticRetry    *bool  `json:"automatic_retry,omitempty"`
}

// writeToolDispatchOutcomeError refuses a tools/call and says what became of it:
// not_sent, unknown or responded. Unless it was not sent, the tool may have run, and a
// repeat would run it again.
func writeToolDispatchOutcomeError(w http.ResponseWriter, status int, code, message, dispatch string) {
	body := toolErrorBody{Code: code, Message: message, Dispatch: dispatch}
	if dispatch != "not_sent" {
		w.Header().Del("Retry-After")
		body.AutomaticRetry = new(false)
	}
	if dispatch == "unknown" {
		body.MayStillBeRunning = new(true)
	}
	writeToolJSONError(w, status, body)
}

// writeToolUpstreamError answers a tools/call that broke in transport or did not
// end in time. Unless it was never sent, the tool may still run.
func writeToolUpstreamError(w http.ResponseWriter, failure *execution.UpstreamError) {
	refusal := failure.Refusal()
	copySafeStatusHeaders(w.Header(), refusal.Headers)
	body := toolErrorBody{Code: refusal.Code, Message: refusal.Message, Dispatch: failure.Dispatch()}
	if !failure.NotSent {
		mayStillBeRunning, autoRetry := true, false
		body.MayStillBeRunning, body.AutomaticRetry = &mayStillBeRunning, &autoRetry
	}
	writeToolJSONError(w, refusal.Status, body)
}

func writeToolJSONError(w http.ResponseWriter, status int, body toolErrorBody) {
	if !errorcode.Valid(strings.ToUpper(body.Code)) {
		body.Code = errorcode.Unspecified
	}
	errorcode.Set(w.Header(), body.Code)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func executionDispatchError(w http.ResponseWriter, err error, fallback, dispatch string) {
	var status *execution.StatusError
	if errors.As(err, &status) && status.Status >= 400 && status.Status <= 599 {
		copySafeStatusHeaders(w.Header(), status.Headers)
		if status.RetryAfter > 0 && (status.Status == 429 || status.Status == 503) {
			w.Header().Set("Retry-After", retry.FormatRetryAfter(status.RetryAfter))
		}
		writeToolDispatchOutcomeError(w, status.Status, status.Code, status.Message, dispatch)
		return
	}
	writeToolDispatchOutcomeError(w, http.StatusServiceUnavailable, "EXECUTION_UNAVAILABLE", fallback, dispatch)
}

func executionError(w http.ResponseWriter, err error, fallback string) {
	var status *execution.StatusError
	if errors.As(err, &status) && status.Status >= 400 && status.Status <= 599 {
		copySafeStatusHeaders(w.Header(), status.Headers)
		if status.RetryAfter > 0 && (status.Status == 429 || status.Status == 503) {
			w.Header().Set("Retry-After", retry.FormatRetryAfter(status.RetryAfter))
		}
		errorcode.Set(w.Header(), status.Code)
		http.Error(w, status.Message, status.Status)
		return
	}
	errorcode.Refuse(w, http.StatusServiceUnavailable, "EXECUTION_UNAVAILABLE", fallback)
}

func copySafeStatusHeaders(dst http.Header, src map[string]string) {
	if len(src) == 0 {
		return
	}
	keys := make([]string, 0, len(src))
	for k := range src {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := src[k]
		if v == "" || len(v) > 8192 || strings.ContainsAny(v, "\r\n\x00") || !validHTTPHeaderToken(k) {
			continue
		}
		canon := http.CanonicalHeaderKey(k)
		if blockedStatusHeader(canon) {
			continue
		}
		dst.Set(canon, v)
	}
}

func validHTTPHeaderToken(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		default:
			return false
		}
	}
	return true
}

func blockedStatusHeader(canon string) bool {
	switch canon {
	case "Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
		"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
		"Content-Type", "Content-Length", "Content-Encoding", "Content-Location",
		"Location", "Host", "Authorization", "Cookie", "Set-Cookie",
		"X-Content-Type-Options", "X-Frame-Options", "Strict-Transport-Security",
		"Content-Security-Policy", "Referrer-Policy", "Permissions-Policy",
		"Cross-Origin-Opener-Policy", "Cross-Origin-Embedder-Policy",
		"Cross-Origin-Resource-Policy", "Access-Control-Allow-Origin",
		"Access-Control-Allow-Credentials", "Access-Control-Allow-Headers",
		"Access-Control-Allow-Methods", "Access-Control-Expose-Headers",
		"X-Aiplex-Error-Code", "X-Aiplex-Attempt-Id":
		return true
	}
	return false
}
