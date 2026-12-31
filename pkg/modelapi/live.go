package modelapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// LiveDialer is the functional WebSocket transport. Hosts should use
// NewLiveDialer with their endpoint-policy HTTP client, preserving dial-time DNS
// validation and TLS verification rather than constructing an ambient dialer.
type LiveDialer interface {
	DialContext(context.Context, string, http.Header) (*websocket.Conn, *http.Response, error)
}

type SafeNetworkDialer interface {
	DialContext(context.Context, string, string) (net.Conn, error)
}

func NewLiveDialer(policy SafeNetworkDialer, tlsConfig *tls.Config) (*websocket.Dialer, error) {
	if policy == nil {
		return nil, fmt.Errorf("endpoint-policy dialer required")
	}
	if tlsConfig != nil && tlsConfig.InsecureSkipVerify {
		return nil, fmt.Errorf("TLS verification cannot be disabled")
	}
	var safeTLS *tls.Config
	if tlsConfig != nil {
		safeTLS = tlsConfig.Clone()
	}
	return &websocket.Dialer{NetDialContext: policy.DialContext, TLSClientConfig: safeTLS, HandshakeTimeout: 10 * time.Second, ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10}, nil
}

func websocketEndpoint(origin, path, rawQuery string) string {
	u, err := url.Parse(strings.TrimSuffix(origin, "/"))
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	var scheme string
	switch {
	case strings.EqualFold(u.Scheme, "https"):
		scheme = "wss"
	case strings.EqualFold(u.Scheme, "http"):
		scheme = "ws"
	default:
		return ""
	}
	basePath := strings.TrimSuffix(u.EscapedPath(), "/")
	endpoint := scheme + "://" + u.Host + basePath + path
	if rawQuery != "" {
		endpoint += "?" + rawQuery
	}
	return endpoint
}

// serveLive relays a Gemini Live (BidiGenerateContent) session: Vertex Live
// (live.connect) or Live on the Gemini Developer API (gemini.live.connect),
// which differ only in the upstream credential (liveUpstreamHeaders) and the
// spelling of the setup model. Client authentication has already succeeded.
// Only the bounded initial setup is read before quota admission, server
// credentials or the upstream socket. A quota lease must use the request-count profile: one session is one admitted
// exchange, observed usage is advisory, and token-metered leases are refused
// before credentials are acquired.
func (g *Gateway) serveLive(w http.ResponseWriter, r *http.Request, trusted contracts.RequestContext, owner Owner, op Operation) {
	connection, e := (&websocket.Upgrader{HandshakeTimeout: 10 * time.Second, Error: handshakeRefusal}).Upgrade(w, r, upgradeResponseHeader(w))
	if e != nil {
		return
	}
	defer connection.Close()
	connection.SetReadLimit(g.options.MaxBodyBytes)
	_ = connection.SetReadDeadline(time.Now().Add(10 * time.Second))
	kind, setup, e := connection.ReadMessage()
	if e != nil || kind != websocket.TextMessage {
		return
	}
	metadata, resumed, e := g.validateLiveSetupResumption(r.Context(), owner, setup)
	if pinned := r.URL.Query()["model"]; e == nil && len(pinned) > 0 {
		// A routing selector (e.g. an access point's ?model=) pins the
		// session: the setup must name the same model.
		if len(pinned) != 1 || g.liveModelName(pinned[0]) != g.liveModelName(metadata.Model) {
			e = fmt.Errorf("setup model differs from the selected model")
		}
	}
	if e != nil {
		closeWebSocket(connection, websocket.ClosePolicyViolation, "setup denied")
		return
	}
	metadata.RequestBody = setup
	if e = g.options.Authorize(r.Context(), trusted, g.Surface(), op, metadata); e != nil {
		code, reason := authorizeWSClose(e, "operation denied")
		closeWebSocket(connection, code, reason)
		return
	}
	var gate *liveWindowGate
	var run *executionRun
	if g.surface.WebSocket.tokenMetering() && op.ID == geminiLiveOperation {
		// Developer API Live usage is advisory (snapshots not documented as
		// cumulative): no allowance window may settle from it. Validate
		// refuses this at save time; the relay refuses it again here,
		// before admission, credentials or the dial.
		closeWebSocket(connection, websocket.ClosePolicyViolation, "token-metered sessions are not supported for this operation")
		return
	}
	gate, run, e = g.prepareLiveExecution(r, trusted, op, metadata, setup, resumed)
	if e != nil {
		closeWebSocketForExecution(connection, e)
		return
	}
	if gate != nil {
		defer func() {
			if gate.current != nil {
				gate.current.close()
			}
		}()
	} else if run != nil {
		defer run.close()
	}
	var sessionGate wsGate
	activeRun := run
	if gate != nil {
		sessionGate = gate
		activeRun = gate.current
	}
	g.dialAndPumpLive(r, connection, owner, op, gate, run, sessionGate, activeRun, kind, metadata, resumed)
}

func (g *Gateway) dialAndPumpLive(r *http.Request, connection *websocket.Conn, owner Owner, op Operation, gate *liveWindowGate, run *executionRun, sessionGate wsGate, activeRun *executionRun, kind int, setup Metadata, resumed bool) {
	headers, e := g.liveUpstreamHeaders(r)
	if e != nil {
		if gate != nil {
			finishLiveLease(gate, nil, execution.Result{NotSent: true, Err: e})
		}
		var refused *execution.StatusError
		if errors.As(e, &refused) {
			closeWebSocketForExecution(connection, refused)
			return
		}
		closeWebSocket(connection, websocket.CloseTryAgainLater, "upstream identity unavailable")
		return
	}
	if e = g.beforeDispatch(r.Context(), activeRun); e != nil {
		if activeRun != nil {
			if aErr := activeRun.lifecycle().Abort(); aErr != nil {
				slog.Warn("live execution lease abort failed", "error", aErr)
			}
			if gate != nil {
				gate.current = nil
			}
		}
		closeWebSocketForExecution(connection, e)
		return
	}
	// The upstream URL is the surface origin and the operation path, with no
	// query: caller parameters (key=, access_token=, the ?model= selector)
	// never cross, and no credential is ever placed in it.
	dialContext, trace := execution.TraceDispatch(r.Context())
	upstream, response, e := g.options.LiveDialer.DialContext(dialContext, websocketEndpoint(g.upstreamOrigin(), r.URL.EscapedPath(), ""), headers)
	if e != nil && response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if e != nil {
		if response != nil && response.StatusCode == http.StatusUnauthorized && g.options.OnUpstreamAuthRejected != nil {
			g.options.OnUpstreamAuthRejected(r.Context())
		}
		finishLiveLease(gate, run, g.sessionDialFailed(r.Context(), op, setup.Model, activeRun, trace, response, e))
		closeWebSocket(connection, websocket.CloseTryAgainLater, "upstream unavailable")
		return
	}
	defer upstream.Close()
	if opened := g.options.OnSessionOpen; opened != nil {
		opened()
	}
	upstream.SetReadLimit(g.options.MaxBodyBytes)
	if e = upstream.WriteMessage(kind, setup.RequestBody); e != nil {
		finishLiveLease(gate, run, execution.Result{Err: e})
		return
	}
	if e = connection.SetReadDeadline(time.Time{}); e != nil {
		return
	}
	g.pumpWebSocket(r.Context(), connection, upstream, owner, op, &liveAdapter{gateway: g, owner: owner, resumed: resumed}, run, sessionGate)
}

func finishLiveLease(gate *liveWindowGate, run *executionRun, result execution.Result) {
	target := run
	if gate != nil {
		target = gate.current
		gate.current = nil
	}
	if target == nil {
		return
	}
	if err := target.finish(result); err != nil {
		slog.Warn("live execution lease finish failed", "error", err)
	}
}

func (g *Gateway) prepareLiveExecution(r *http.Request, trusted contracts.RequestContext, op Operation, metadata Metadata, setup []byte, resumed bool) (*liveWindowGate, *executionRun, error) {
	if g.surface.WebSocket.tokenMetering() && g.options.Execution != nil {
		// Renewable allowance: the first window is prepared before credentials
		// and claimed only after upstream credentials are ready (see session_metering.go).
		if resumed {
			return nil, nil, &execution.StatusError{Status: http.StatusForbidden, Code: "TOKEN_SESSION_RESUMPTION_DENIED", Message: "token-metered sessions cannot resume"}
		}
		first, err := g.prepareSessionExchange(r, trusted, op, metadata.Model, setup, 0, g.normalizeModel(metadata.Model))
		if err == nil && first != nil && requestCountRun(first) {
			if abortErr := first.lifecycle().Abort(); abortErr != nil {
				return nil, nil, abortErr
			}
			return nil, nil, &execution.StatusError{Status: http.StatusNotImplemented, Code: "UNSUPPORTED_EXECUTION_TRANSPORT", Message: "token-metered sessions require a token profile binding"}
		}
		if err != nil {
			return nil, nil, err
		}
		admit := func(n int) (*executionRun, error) {
			window, err := g.prepareSessionExchange(r, trusted, op, metadata.Model, setup, n, g.normalizeModel(metadata.Model))
			if err == nil && window != nil && requestCountRun(window) {
				if abortErr := window.lifecycle().Abort(); abortErr != nil {
					return nil, abortErr
				}
				return nil, &execution.StatusError{Status: http.StatusNotImplemented, Code: "UNSUPPORTED_EXECUTION_TRANSPORT", Message: "token-metered sessions require a token profile binding"}
			}
			if err != nil || window == nil {
				return nil, err
			}
			if err = g.beforeDispatch(r.Context(), window); err != nil {
				window.close()
				return nil, err
			}
			return window, nil
		}
		return &liveWindowGate{gateway: g, operation: op.ID, admit: admit, allowance: g.surface.SessionAllowance(), current: first}, nil, nil
	}
	run, err := g.prepareSession(r, trusted, op, metadata, setup)
	return nil, run, err
}

// liveUpstreamHeaders returns the handshake headers of the upstream dial.
//
// Google Cloud (Vertex Live): the protocol headers, the operator's trusted
// headers and the Google OAuth token. Gemini Developer API: the provider
// protocol headers (no caller credential or billing claim) and the surface
// credential, a secret-reference API key applied in the x-goog-api-key
// header. The credential is applied to a request for the HTTPS form of the
// upstream URL and only its headers are kept; a credential that changed the
// URL (a key in the query) is refused, so the key reaches the provider in a
// header or not at all. Errors never carry the credential. A StatusError of the
// token source keeps its code, which becomes the close reason.
func (g *Gateway) liveUpstreamHeaders(r *http.Request) (http.Header, error) {
	if g.surface.Provider == nil {
		token, err := g.options.TokenSource.Token(r.Context())
		var refused *execution.StatusError
		if errors.As(err, &refused) {
			return nil, refused
		}
		if err != nil || token == "" {
			return nil, fmt.Errorf("upstream identity unavailable")
		}
		headers := forwardRequestHeaders(r.Header)
		applyTrustedHeaders(headers, g.options.UpstreamHeaders)
		applyConsumptionHeader(g.surface, headers)
		headers.Set("Authorization", "Bearer "+token)
		return headers, nil
	}
	headers, err := g.providerRequestHeaders(r.Header)
	if err != nil {
		return nil, err
	}
	headers.Del("Content-Type")
	target := g.upstreamOrigin() + r.URL.EscapedPath()
	// #nosec G704 -- the host is the operator-configured surface origin; the caller supplies only the escaped path
	signing, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("invalid upstream request")
	}
	signing.Header = headers
	if g.options.Credential.Authenticate(r.Context(), signing) != nil {
		return nil, fmt.Errorf("upstream identity unavailable")
	}
	if signing.URL.String() != target {
		return nil, fmt.Errorf("the upstream credential must be a request header")
	}
	return signing.Header, nil
}

// liveModelName is the comparable model name of a Live setup or selector.
// The Developer API names the model models/{model}.
func (g *Gateway) liveModelName(model string) string {
	if g.surface.Provider != nil {
		return geminiModelName(model)
	}
	return g.normalizeModel(model)
}

func (g *Gateway) validateLiveSetup(ctx context.Context, owner Owner, payload []byte) (Metadata, error) {
	metadata, _, err := g.validateLiveSetupResumption(ctx, owner, payload)
	return metadata, err
}

func (g *Gateway) validateLiveSetupResumption(ctx context.Context, owner Owner, payload []byte) (Metadata, bool, error) {
	if e := validateJSON(payload); e != nil {
		return Metadata{}, false, e
	}
	var top map[string]json.RawMessage
	if e := json.Unmarshal(payload, &top); e != nil || top == nil {
		return Metadata{}, false, fmt.Errorf("Live setup model denied")
	}
	if _, ambiguous := HasCaseVariantKey(top, "setup"); ambiguous {
		return Metadata{}, false, fmt.Errorf("Live setup model denied")
	}
	rawSetup, ok := top["setup"]
	if !ok || bytes.Equal(bytes.TrimSpace(rawSetup), []byte("null")) {
		return Metadata{}, false, fmt.Errorf("Live setup model denied")
	}
	var setup map[string]json.RawMessage
	if e := json.Unmarshal(rawSetup, &setup); e != nil || setup == nil {
		return Metadata{}, false, fmt.Errorf("Live setup model denied")
	}
	if _, ambiguous := HasCaseVariantKey(setup, "model", "sessionResumption", "session_resumption"); ambiguous {
		return Metadata{}, false, fmt.Errorf("Live setup model denied")
	}
	var model string
	if rawModel, ok := setup["model"]; !ok || json.Unmarshal(rawModel, &model) != nil || model == "" {
		return Metadata{}, false, fmt.Errorf("Live setup model denied")
	}
	if g.surface.Provider != nil {
		// Developer API: models/{model}; the allowlist holds bare names.
		model = geminiModelName(model)
	}
	if model == "" || !g.allowedModel(model) {
		return Metadata{}, false, fmt.Errorf("Live setup model denied")
	}
	handle, err := g.validateLiveResumptionHandle(ctx, owner, setup)
	if err != nil {
		return Metadata{}, false, err
	}
	return Metadata{Model: model, Transport: WebSocket}, handle != "", nil
}

func (g *Gateway) validateLiveResumptionHandle(ctx context.Context, owner Owner, setup map[string]json.RawMessage) (string, error) {
	rawCamel, hasCamel := setup["sessionResumption"]
	rawSnake, hasSnake := setup["session_resumption"]
	if hasCamel && hasSnake {
		return "", fmt.Errorf("ambiguous session resumption")
	}
	rawResump := rawCamel
	if hasSnake {
		rawResump = rawSnake
	}
	if len(rawResump) == 0 || bytes.Equal(bytes.TrimSpace(rawResump), []byte("null")) {
		return "", nil
	}
	var resump map[string]json.RawMessage
	if e := json.Unmarshal(rawResump, &resump); e != nil || resump == nil {
		return "", fmt.Errorf("invalid session resumption")
	}
	if _, ambiguous := HasCaseVariantKey(resump, "handle"); ambiguous {
		return "", fmt.Errorf("invalid session resumption")
	}
	rawHandle, ok := resump["handle"]
	if !ok || bytes.Equal(bytes.TrimSpace(rawHandle), []byte("null")) {
		return "", nil
	}
	var handle string
	if e := json.Unmarshal(rawHandle, &handle); e != nil {
		return "", fmt.Errorf("invalid session resumption")
	}
	if handle != "" {
		if len(handle) > 8192 || g.options.Ownership == nil {
			return "", fmt.Errorf("session ownership required")
		}
		if e := g.options.Ownership.Check(ctx, owner, Resource{"live-session", handle}); e != nil {
			return "", e
		}
	}
	return handle, nil
}

// liveAdapter observes Gemini Live server messages, read through
// LiveServerMessage (live_message.go), the decoder aiplex voice also uses.
//
// usageMetadata is its own top-level server message. The Developer API names
// the output counter responseTokenCount; the Vertex v1 UsageMetadata names it
// candidatesTokenCount (no page shows the Vertex Live JSON), so both are
// accepted and a conflict is refused. Vertex documents the message as "tokens
// used by the session so far", so snapshots are cumulative: the last one
// replaces earlier ones and successive snapshots are never added. A snapshot
// that regresses disproves that reading for the session, which then stays
// ambiguous rather than being summed or replaced.
//
// The final snapshot is used as the session's usage only when the session
// closed cleanly and no model output, turn signal or client input followed
// it. Otherwise the last snapshot is a lower bound. Whether counters restart
// after session resumption is unconfirmed, so a resumed session's usage is
// labelled ambiguous instead of being presented as additive to the session it
// resumed (no double counting is claimed either way).
type liveAdapter struct {
	gateway    *Gateway
	owner      Owner
	resumed    bool
	cumulative execution.CumulativeUsage
	last       map[string]int64
	stale      bool // activity after the last usage snapshot
	ambiguous  bool
}

func (a *liveAdapter) clientMessage(context.Context, []byte, int) error {
	if a.last != nil {
		a.stale = true
	}
	return nil
}

func (a *liveAdapter) serverMessage(ctx context.Context, payload []byte) (wsEffects, error) {
	message, err := ParseLiveServerMessage(payload)
	if err != nil {
		return wsEffects{}, nil
	}
	effects := wsEffects{}
	handle, err := message.ResumptionHandle()
	if err != nil {
		return effects, fmt.Errorf("invalid session resumption update")
	}
	if handle != "" {
		if len(handle) > 8192 || a.gateway.options.Ownership == nil {
			return effects, fmt.Errorf("session ownership required")
		}
		if e := a.gateway.options.Ownership.Bind(ctx, a.owner, Resource{"live-session", handle}); e != nil {
			return effects, e
		}
	}
	if message.HasModelActivity() && a.last != nil {
		a.stale = true
	}
	counters, present, err := message.Usage()
	if !present || err != nil || len(counters) == 0 {
		// Advisory telemetry: an unreadable snapshot is unknown, not fatal.
		return effects, nil
	}
	if a.cumulative.Observe(counters) != nil {
		a.ambiguous = true
		return effects, nil
	}
	a.last, a.stale = counters, false
	effects.observations = append(effects.observations, UsageObservation{Source: "upstream", SurfaceID: a.gateway.surface.ID, Counters: cloneCounters(counters), Cumulative: true})
	return effects, nil
}

func (a *liveAdapter) end(clean bool) (*UsageObservation, string) {
	switch {
	case a.resumed || a.ambiguous:
		return nil, execution.BoundAmbiguous
	case a.last == nil || !clean || a.stale:
		return nil, execution.BoundLowerBound
	}
	return &UsageObservation{Source: "upstream", SurfaceID: a.gateway.surface.ID, Counters: cloneCounters(a.last), Cumulative: true}, ""
}

// liveUsageCounters maps a Live usageMetadata message.
func liveUsageCounters(raw json.RawMessage) (map[string]int64, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil, fmt.Errorf("invalid Live usage")
	}
	counters := map[string]int64{}
	for native, target := range map[string]string{"promptTokenCount": "input_tokens", "cachedContentTokenCount": "cached_tokens", "responseTokenCount": "output_tokens", "candidatesTokenCount": "output_tokens", "thoughtsTokenCount": "thought_tokens", "toolUsePromptTokenCount": "tool_use_tokens", "totalTokenCount": "total_tokens"} {
		value := fields[native]
		if value == nil || string(bytes.TrimSpace(value)) == "null" {
			continue
		}
		var n int64
		if json.Unmarshal(value, &n) != nil || n < 0 || n > 1<<53 {
			return nil, fmt.Errorf("invalid Live usage counter")
		}
		if prior, ok := counters[target]; ok && prior != n {
			return nil, fmt.Errorf("conflicting Live usage counters")
		}
		counters[target] = n
	}
	// Per-modality splits (promptTokensDetails / responseTokensDetails /
	// candidatesTokensDetails, units.go): observed when reported, dropped
	// (unknown) when unreadable. Admission and finality are unchanged.
	if modality := map[string]int64{}; modalityCounters(fields, modality) == nil {
		for key, n := range modality {
			counters[key] = n
		}
	}
	return counters, nil
}

func cloneCounters(in map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
