package modelapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/providerlimits"
)

type Owner struct{ TenantID, PrincipalID, SurfaceID string }
type Resource struct{ Kind, ID string }

// Ownership must bind provider resource IDs durably before they become usable.
// Unknown resources and principal/tenant mismatches must return errors.
type Ownership interface {
	Bind(context.Context, Owner, Resource) error
	Check(context.Context, Owner, Resource) error
}

// BatchFiles is the Ownership that a surface with batch files needs. It keeps
// the models that the lines of a file name: a batch made from the file needs the
// caller's rights for each of them.
type BatchFiles interface {
	BindFile(ctx context.Context, owner Owner, file Resource, models []string) error
	FileModels(ctx context.Context, owner Owner, file Resource) ([]string, error)
}
type TokenSource interface {
	Token(context.Context) (string, error)
}
type TokenSourceFunc func(context.Context) (string, error)

func (f TokenSourceFunc) Token(ctx context.Context) (string, error) { return f(ctx) }

type Metadata struct {
	References   []Resource
	DataURIs     []string
	Model, Agent string
	// Models are those of a batch that has no single Model, because its items
	// name several or its input file names them, and those of the file itself.
	Models      []string
	Resource    Resource
	Transport   Transport
	RequestBody []byte
}

// NamedModels returns every model that the request or its uploaded file names.
// The caller needs the rights for each of them.
func (m Metadata) NamedModels() []string {
	if m.Model != "" {
		return []string{m.Model}
	}
	return m.Models
}

type ContextResolver func(*http.Request) (contracts.RequestContext, error)
type Authorizer func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error
type SharedAuthorizer func(context.Context, contracts.RequestContext, Surface, Operation) bool

type UsageObservation struct {
	Source       string           `json:"source"`
	SurfaceID    string           `json:"surface_id"`
	OperationID  string           `json:"operation_id"`
	ResourceID   string           `json:"resource_id,omitempty"`
	Terminal     bool             `json:"terminal"`
	Counters     map[string]int64 `json:"counters"`
	Cumulative   bool             `json:"cumulative"`
	EventID      string           `json:"event_id,omitempty"`
	ModelVersion string           `json:"model_version,omitempty"`
	// Bound labels a session-ending observation without final usage
	// evidence (see execution.Observation.Bound).
	Bound string `json:"bound,omitempty"`
	// Dimensions carries provider-reported billing dimensions (see
	// execution.Observation.Dimensions).
	Dimensions map[string]string `json:"dimensions,omitempty"`
}
type Options struct {
	UpstreamHeaders http.Header
	HTTPClient      *http.Client
	TokenSource     TokenSource
	Context         ContextResolver
	Authorize       Authorizer
	AllowShared     SharedAuthorizer
	Ownership       Ownership
	Observe         func(context.Context, Owner, UsageObservation)
	Execution       ExecutionPreparer
	// BeforeDispatch rechecks host admission after request hooks, before
	// credentials and again at dispatch (including cache hits and session
	// exchanges). It runs without an Execution preparer as well. The callback
	// must be safe to repeat; a StatusError is returned to the caller.
	BeforeDispatch func(context.Context) error
	// LiveDialer is a separately configured transport adapter. Its network dialer
	// must enforce the same endpoint policy as HTTPClient.
	LiveDialer        LiveDialer
	AllowHTTPForTests bool
	MaxBodyBytes      int64
	MaxStreamDuration time.Duration
	// WebSocketLiveness pings both sockets of a session relay and closes
	// one whose peer stops answering (websocket_liveness.go). Zero fields
	// use DefaultWebSocketLiveness.
	WebSocketLiveness WebSocketLiveness
	// Credential presents the upstream credential on provider surfaces
	// (Surface.Provider != nil), which do not use TokenSource.
	Credential Credential
	// ObserveLimits receives each provider response's normalized rate-limit
	// metadata (provider surfaces only). It is advisory telemetry.
	ObserveLimits func(context.Context, Owner, providerlimits.Limits)
	// Batches durably tracks provider batches created through this gateway
	// and BatchSettler settles and records them (batch.go). Without a store,
	// batch operations are relayed and counted per exchange only.
	Batches      BatchStore
	BatchSettler BatchSettler
	// Clock stamps batch record created_at and settled_at; nil is time.Now.
	Clock func() time.Time
	// MaxUploadBytes bounds one spooled multipart upload (default
	// DefaultMaxUploadBytes, at most 1 GiB).
	MaxUploadBytes int64
	// Admit runs after authorization and before any quota lease, credential
	// acquisition or upstream I/O (HTTP requests and WebSocket session
	// admission alike). An *execution.StatusError becomes the response.
	Admit func(context.Context, contracts.RequestContext, Operation, Metadata) error
	// Hooks inspects request and response content (hooks.go). Nil leaves
	// every body untouched.
	Hooks ContentHooks
	// NoteError receives the error class of a failure the gateway attributes
	// itself (upstream_auth, upstream_quota_exhausted; upstream_errors.go).
	NoteError func(ctx context.Context, class string)
	// OperatorDetail reports whether the caller is an operator, who sees the
	// surface id in gateway-generated upstream errors. Nil means no one does.
	OperatorDetail func(ctx context.Context) bool
	// ObserveDispatch receives each upstream round trip's outcome (status
	// and headers, or the transport error and whether the request provably
	// never left). A routing layer uses it to classify an attempt.
	ObserveDispatch func(context.Context, DispatchOutcome)
	// OnSessionOpen runs when the provider has opened a WebSocket session, before
	// anything is relayed. ObserveDispatch receives only a session that it did not
	// open.
	OnSessionOpen func()
	// SentBefore says that a routing layer has already sent the same call to a
	// provider. The caller is then not told that the request was not sent.
	SentBefore bool
	// OnUpstreamFailure receives a call whose upstream gave no complete
	// answer, or one without usage: at most once per call, but not when the
	// caller has gone. A failure arrives before its lease is settled; missing
	// usage arrives after it. An HTTP error of the provider is an answer.
	OnUpstreamFailure func(context.Context, UpstreamFailure)
	// AbortResponse breaks the connection to the caller, whose response has
	// begun and cannot be finished. Nil panics with http.ErrAbortHandler under
	// an http.Server and does nothing elsewhere.
	AbortResponse func()
	// OnUpstreamAuthRejected runs when the upstream provider answers 401 for
	// the credential that the gateway presented, so that the next request can
	// obtain a new one. A 403 says that the credential is valid.
	OnUpstreamAuthRejected func(ctx context.Context)
	// Cache is the exact-match response cache seam (dispatch.go). Nil
	// disables caching.
	Cache ResponseCache
	// BillingAccessPoint returns the verified access point id of the call,
	// or "" when it did not come through one. It feeds the
	// aiplex_access_point billing label (billing_labels.go) and must never
	// read caller-controlled input.
	BillingAccessPoint func(context.Context) string
}
type compiledOperation struct {
	operation Operation
	pattern   *regexp.Regexp
	params    []string
}
type Gateway struct {
	surface    Surface
	options    Options
	client     *http.Client
	operations []compiledOperation
}

func NewGateway(s Surface, opts Options) (*Gateway, error) {
	if e := s.Validate(); e != nil {
		return nil, e
	}
	origin, _ := url.Parse(s.Origin)
	if origin.Scheme != "https" {
		ip := net.ParseIP(origin.Hostname())
		if !opts.AllowHTTPForTests || (origin.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback())) {
			return nil, fmt.Errorf("model surface requires HTTPS")
		}
	}
	if s.Provider != nil {
		if opts.Credential == nil || len(opts.UpstreamHeaders) > 0 {
			return nil, fmt.Errorf("provider surface requires an upstream credential and no Google trusted headers")
		}
		opts.TokenSource = TokenSourceFunc(func(context.Context) (string, error) { return "", fmt.Errorf("provider surfaces use Credential") })
	}
	if opts.HTTPClient == nil || opts.Context == nil || opts.Authorize == nil || opts.TokenSource == nil {
		return nil, fmt.Errorf("native gateway requires safe HTTP client, trusted context, authorizer, and token source")
	}
	if s.Limits != nil && s.Limits.MaxBodyBytes > 0 {
		opts.MaxBodyBytes = s.Limits.MaxBodyBytes
	}
	if opts.MaxBodyBytes == 0 {
		opts.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if opts.MaxBodyBytes < 1 || opts.MaxBodyBytes > MaxMaxBodyBytes {
		return nil, fmt.Errorf("invalid body bound")
	}
	opts.MaxStreamDuration = s.MaxStreamDuration(opts.MaxStreamDuration)
	if opts.MaxStreamDuration < time.Second || opts.MaxStreamDuration > 24*time.Hour {
		return nil, fmt.Errorf("stream duration must be between one second and 24 hours")
	}
	trustedHeaders := http.Header{}
	for key, values := range opts.UpstreamHeaders {
		canonical := http.CanonicalHeaderKey(key)
		if canonical != "X-Goog-User-Project" && canonical != "X-Goog-Request-Params" {
			return nil, fmt.Errorf("unapproved trusted upstream header %s", key)
		}
		if len(values) != 1 || values[0] == "" || len(values[0]) > 8192 || strings.ContainsAny(values[0], "\r\n") || trustedHeaders.Get(canonical) != "" {
			return nil, fmt.Errorf("invalid trusted upstream header")
		}
		trustedHeaders[canonical] = append([]string(nil), values...)
	}
	opts.UpstreamHeaders = trustedHeaders
	client := *opts.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	g := &Gateway{surface: cloneSurface(s), options: opts, client: &client}
	for _, o := range s.Operations {
		if o.Stateful && opts.Ownership == nil {
			return nil, fmt.Errorf("stateful surface requires ownership store")
		}
		if _, ok := opts.Ownership.(BatchFiles); !ok && (o.ID == "openai.v1.files-create" || o.ID == "openai.v1.batches-create") {
			return nil, fmt.Errorf("%s requires an ownership store that keeps the models of a file (BatchFiles)", o.ID)
		}
		if o.Transport == WebSocket && opts.LiveDialer == nil {
			return nil, fmt.Errorf("Live operation requires WebSocket transport")
		}
		c, e := compileOperation(s, o)
		if e != nil {
			return nil, e
		}
		g.operations = append(g.operations, c)
	}
	return g, nil
}
func (g *Gateway) maxSSEFrameBytes() int {
	if g.surface.Limits != nil && g.surface.Limits.MaxSSEFrameBytes > 0 {
		return int(g.surface.Limits.MaxSSEFrameBytes)
	}
	return int(DefaultMaxSSEFrameBytes)
}
func compileOperation(s Surface, o Operation) (compiledOperation, error) {
	fixed := map[string]string{"version": s.APIVersion, "project": s.Project, "location": s.Location, "publisher": s.Publisher, "endpoint": s.Endpoint}
	opPath := o.Path
	if s.Provider != nil {
		fixed = map[string]string{"base": s.Provider.BasePath}
		if fixed["base"] == "" {
			fixed["base"] = "/v1"
		}
		if s.Provider.ID == ProviderGeminiDeveloper {
			opPath = geminiOperationPathForVersion(opPath, s.Provider.APIVersion)
		}
	}
	pattern := "^"
	params := []string{}
	remaining := opPath
	for {
		match := placeholderPattern.FindStringIndex(remaining)
		if match == nil {
			pattern += regexp.QuoteMeta(remaining)
			break
		}
		pattern += regexp.QuoteMeta(remaining[:match[0]])
		name := remaining[match[0]+1 : match[1]-1]
		if name == "id" || name == "model" {
			params = append(params, name)
			if name == "model" && s.Provider != nil && s.Provider.ID == ProviderBedrock {
				pattern += `([^/]+(?:/[^/]+)?)`
			} else {
				pattern += "([^/]+)"
			}
		} else {
			pattern += regexp.QuoteMeta(fixed[name])
		}
		remaining = remaining[match[1]:]
	}
	pattern += "$"
	r, e := compilePattern(pattern)
	return compiledOperation{o, r, params}, e
}

// maxCompiledPatterns bounds compiledPatterns. The patterns are built from
// surface fields that tenants set (base path, project, location, endpoint),
// so the number of distinct patterns is not under the operator's control.
// Two bounds apply: at most maxCompiledPatterns (4096) entries, and at most
// maxCachedPatternBytes (512) bytes of pattern text each. The second is needed
// because the base path and segment fields have no length limit, so the entry
// count alone does not bound memory. A pattern past either bound is compiled
// and used without being stored: the cache never evicts, so bypassing it costs
// time, not memory.
const (
	maxCompiledPatterns   = 4096
	maxCachedPatternBytes = 512
)

// compiledPatterns maps an exact pattern string to its compiled regexp. A
// *regexp.Regexp is safe for concurrent use and is never modified after
// compilation, so entries are shared between gateways. Only successful
// compiles are stored.
var compiledPatterns = struct {
	sync.RWMutex
	m map[string]*regexp.Regexp
}{m: map[string]*regexp.Regexp{}}

func compilePattern(pattern string) (*regexp.Regexp, error) {
	if len(pattern) > maxCachedPatternBytes {
		return regexp.Compile(pattern)
	}
	compiledPatterns.RLock()
	r, ok := compiledPatterns.m[pattern]
	compiledPatterns.RUnlock()
	if ok {
		return r, nil
	}
	r, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	compiledPatterns.Lock()
	if _, ok := compiledPatterns.m[pattern]; !ok && len(compiledPatterns.m) < maxCompiledPatterns {
		compiledPatterns.m[pattern] = r
	}
	compiledPatterns.Unlock()
	return r, nil
}
func (g *Gateway) Surface() Surface { return cloneSurface(g.surface) }
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	limit := g.options.MaxStreamDuration
	if websocketUpgrade(r) {
		limit = g.surface.WebSocket.maxSession(limit)
	}
	bounded, cancel := context.WithTimeout(r.Context(), limit)
	defer cancel()
	r = r.WithContext(bounded)
	if g.surface.Provider != nil {
		g.serveProvider(w, r)
		return
	}
	op, params, ok := g.match(r.Method, r.URL.Path)
	if !ok {
		errorcode.Refuse(w, http.StatusNotFound, "UNSUPPORTED_OPERATION", "operation is not allowed by this surface")
		return
	}
	trusted, e := g.options.Context(r)
	if e != nil || trusted.Validate() != nil {
		errorcode.Refuse(w, http.StatusUnauthorized, "UNAUTHENTICATED", "verified request context required")
		return
	}
	if trusted.ResourceID != g.surface.ID {
		errorcode.Refuse(w, http.StatusForbidden, "FORBIDDEN", "request context surface mismatch")
		return
	}
	owner := Owner{trusted.TenantID, trusted.PrincipalID, g.surface.ID}
	metadata := Metadata{Model: params["model"], Resource: Resource{op.ResourceKind, params["id"]}, Transport: op.Transport}
	if metadata.Model != "" && !g.allowedModel(metadata.Model) {
		errorcode.Refuse(w, http.StatusForbidden, "MODEL_NOT_ALLOWED", "model is not allowed")
		return
	}
	if metadata.Resource.ID != "" && !validSegment(metadata.Resource.ID) {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid resource identifier")
		return
	}
	if op.Action == List && (g.options.AllowShared == nil || !g.options.AllowShared(r.Context(), trusted, g.Surface(), op)) {
		errorcode.Refuse(w, http.StatusForbidden, "ACTION_DENIED", "shared listing requires explicit authorization")
		return
	}
	if op.Stateful && metadata.Resource.ID != "" {
		if e = g.options.Ownership.Check(r.Context(), owner, metadata.Resource); e != nil {
			errorcode.Refuse(w, http.StatusForbidden, "RESOURCE_FORBIDDEN", "resource ownership denied")
			return
		}
	}
	if op.Transport == WebSocket {
		// Operation-level authorization before the upgrade; the model-level
		// decision and request-count admission follow the bounded setup.
		if e = g.options.Authorize(r.Context(), trusted, g.Surface(), op, metadata); e != nil {
			writeAuthorizeError(w, e)
			return
		}
		if !g.sessionHooks(w, r, op, metadata) {
			return
		}
		g.serveLive(w, r, trusted, owner, op)
		return
	}
	body, parsed, ok := g.requestBody(r)
	if !ok {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid or oversized request body")
		return
	}
	if g.surface.IsCloudCodePA() {
		body, e = g.validateCloudCodePABody(op, &metadata, body)
		if e != nil {
			writeProviderRequestError(w, e)
			return
		}
	} else if g.surface.IsBusinessAICode() {
		body, e = g.validateBusinessAICodeBody(op, &metadata, body)
		if e != nil {
			writeProviderRequestError(w, e)
			return
		}
	} else {
		opaque := rawPrediction(op) && !strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json")
		if !opaque {
			e = g.validateBody(r.Context(), owner, op, &metadata, body, parsed)
		}
		if e != nil {
			errorcode.Refuse(w, http.StatusForbidden, "FORBIDDEN", "request resource or model denied")
			return
		}
	}
	requestHeaders := forwardRequestHeaders(r.Header)
	if e = applyBusinessAICodeHeaders(g.surface, requestHeaders, r.Header); e != nil {
		writeProviderRequestError(w, e)
		return
	}
	if e = applyCloudCodePAHeaders(g.surface, requestHeaders, r.Header); e != nil {
		writeProviderRequestError(w, e)
		return
	}
	upstreamRawQuery, e := sanitizeGoogleQueryForSurface(g.surface, op, r.URL.RawQuery)
	if e != nil {
		errorcode.Refuse(w, http.StatusBadRequest, "INVALID_REQUEST", e.Error())
		return
	}
	metadata.RequestBody = body
	if e = g.options.Authorize(r.Context(), trusted, g.Surface(), op, metadata); e != nil {
		writeAuthorizeError(w, e)
		return
	}
	// Billing labels are stamped on the bytes that are dispatched, after
	// admission, hooks, the quota lease and the cache key have all seen the
	// caller's body. The merge is checked here so that a body it would refuse
	// is refused before any lease is taken.
	labelMode := g.billingLabelMode(op)
	var billingLabels map[string]string
	if labelMode != billingLabelsNone {
		billingLabels = g.billingLabels(r.Context(), trusted)
		if _, e = g.applyBillingLabels(labelMode, billingLabels, body, http.Header{}); e != nil {
			writeProviderRequestError(w, e)
			return
		}
	}
	body, inspect, lease, e := g.prepareDispatch(r, trusted, op, metadata, body)
	if e != nil {
		writeDispatchError(w, e)
		return
	}
	var run *executionRun
	if lease != nil {
		run = &executionRun{lease: lease, ctx: r.Context()}
		if embeddingOperation(op) {
			// Embedding responses may omit modelVersion.
			run.dispatchedModel = g.normalizeModel(metadata.Model)
		}
		defer run.close()
		if id := run.attemptID(); id != "" {
			w.Header().Set(execution.AttemptHeader, id)
		}
	}
	hit, store := g.cacheLookup(r, op, metadata, body)
	if hit != nil {
		g.serveCached(w, r, op, metadata, run, inspect, hit)
		return
	}
	token, e := g.options.TokenSource.Token(r.Context())
	if e != nil || strings.TrimSpace(token) == "" {
		errorcode.Refuse(w, http.StatusServiceUnavailable, "CREDENTIAL_UNAVAILABLE", "upstream identity unavailable")
		return
	}
	if body, e = g.applyBillingLabels(labelMode, billingLabels, body, requestHeaders); e != nil {
		writeProviderRequestError(w, e)
		return
	}
	upstream, e := url.Parse(strings.TrimSuffix(g.surface.Origin, "/") + r.URL.EscapedPath())
	if e != nil {
		errorcode.Refuse(w, 400, "INVALID_REQUEST", "invalid upstream request")
		return
	}
	upstream.RawQuery = upstreamRawQuery
	// #nosec G704 -- the host is the operator-configured surface origin; the caller supplies only the escaped path
	request, e := http.NewRequestWithContext(r.Context(), r.Method, upstream.String(), bytes.NewReader(body))
	if e != nil {
		errorcode.Refuse(w, 400, "INVALID_REQUEST", "invalid upstream request")
		return
	}
	request.Header = requestHeaders
	applyTrustedHeaders(request.Header, g.options.UpstreamHeaders)
	applyConsumptionHeader(g.surface, request.Header)
	request.Header.Set("Authorization", "Bearer "+token)
	if e = g.beforeDispatch(r.Context(), run); e != nil {
		writeExecutionError(w, e)
		return
	}
	x := &exchange{g: g, w: w, r: r, owner: owner, op: op, metadata: metadata, run: run}
	x.send(request, func() { x.answer(inspect, store) })
}
func (g *Gateway) match(method, path string) (Operation, map[string]string, bool) {
	if strings.ContainsAny(path, "%\\\r\n") || strings.Contains(path, "//") || strings.Contains(path, "/../") || strings.Contains(path, "/./") {
		return Operation{}, nil, false
	}
	for _, c := range g.operations {
		if c.operation.Method != method {
			continue
		}
		m := c.pattern.FindStringSubmatch(path)
		if m == nil {
			continue
		}
		p := map[string]string{}
		for i, name := range c.params {
			p[name] = m[i+1]
		}
		return c.operation, p, true
	}
	return Operation{}, nil, false
}
func (g *Gateway) allowedModel(model string) bool {
	if g.surface.Provider != nil || g.surface.IsBusinessAICode() || g.surface.IsCloudCodePA() {
		for _, allowed := range g.surface.Models {
			if model == allowed {
				return true
			}
		}
		return false
	}
	prefix := "projects/" + g.surface.Project + "/locations/" + g.surface.Location + "/publishers/" + g.surface.Publisher + "/models/"
	relative := "publishers/" + g.surface.Publisher + "/models/"
	if strings.HasPrefix(model, "projects/") && !strings.HasPrefix(model, prefix) {
		return false
	}
	if strings.HasPrefix(model, "publishers/") && !strings.HasPrefix(model, relative) {
		return false
	}
	normalized := g.normalizeModel(model)
	for _, allowed := range g.surface.Models {
		if strings.HasPrefix(allowed, "projects/") && !strings.HasPrefix(allowed, prefix) {
			continue
		}
		if strings.HasPrefix(allowed, "publishers/") && !strings.HasPrefix(allowed, relative) {
			continue
		}
		if normalized == g.normalizeModel(allowed) {
			return true
		}
	}
	return false
}

// runsNamedModel reports the operations whose model or agent only the body names.
func runsNamedModel(op Operation) bool {
	switch op.ID {
	case "interaction.create", "response.create", "openai.chat-completions", "batch.create":
		return true
	}
	return false
}

// validateBody checks a native body and reads from it what the call needs.
// parsed is the document of body if it was parsed before, or nil.
func (g *Gateway) validateBody(ctx context.Context, owner Owner, op Operation, metadata *Metadata, body []byte, parsed *JSONDocument) error {
	if len(bytes.TrimSpace(body)) == 0 {
		if runsNamedModel(op) {
			return errors.New("model or agent is required")
		}
		return nil
	}
	parsed, doc, e := requestObject(body, parsed)
	if e != nil {
		return e
	}
	if doc == nil && !parsed.isNull() {
		return errors.New("a native JSON object is required")
	}
	if _, ambiguous := HasCaseVariantKey(doc, "model", "agent", "baseModel", "base_model", "previous_interaction_id", "previous_response_id", "cachedContent", "cached_content", "name"); ambiguous {
		return errors.New("ambiguous security field spelling")
	}
	if raw := doc["stream"]; raw != nil {
		var streaming bool
		if json.Unmarshal(raw, &streaming) != nil {
			return errors.New("invalid stream flag")
		}
		if streaming {
			metadata.Transport = SSE
		}
	}
	if e := g.validateDataURIs(parsed, metadata); e != nil {
		return e
	}
	if e := g.checkBodySelection(op, metadata, doc); e != nil {
		return e
	}
	return g.checkBodyReferences(ctx, owner, op, metadata, doc)
}

// checkBodySelection checks the model or agent that a body names and records it.
func (g *Gateway) checkBodySelection(op Operation, metadata *Metadata, doc map[string]json.RawMessage) error {
	modelPresent := false
	checkModel := func(raw json.RawMessage) error {
		if raw == nil {
			return nil
		}
		var model string
		if e := json.Unmarshal(raw, &model); e != nil || !g.allowedModel(model) {
			return errors.New("body model is not allowed")
		}
		if metadata.Model != "" && g.normalizeModel(metadata.Model) != g.normalizeModel(model) {
			return errors.New("body model differs from path model")
		}
		metadata.Model = model
		modelPresent = true
		return nil
	}
	for _, key := range []string{"model", "baseModel", "base_model"} {
		if e := checkModel(doc[key]); e != nil {
			return e
		}
	}
	if raw := doc["agent"]; raw != nil {
		var agent string
		if e := json.Unmarshal(raw, &agent); e != nil {
			return e
		}
		allowed := false
		for _, a := range g.surface.Agents {
			if a == agent {
				allowed = true
			}
		}
		if !allowed {
			return errors.New("agent is not allowed")
		}
		metadata.Agent = agent
		modelPresent = true
	}
	if op.ID == "interaction.create" && metadata.Model != "" && metadata.Agent != "" {
		return errors.New("choose a model or an agent")
	}
	// A Vertex AI batch job runs on model. Neither baseModel nor agent stands for it.
	if runsNamedModel(op) && !modelPresent || op.ID == "batch.create" && doc["model"] == nil {
		return errors.New("model or agent is required")
	}
	return nil
}

// checkBodyReferences checks that the caller owns what a body refers to.
func (g *Gateway) checkBodyReferences(ctx context.Context, owner Owner, op Operation, metadata *Metadata, doc map[string]json.RawMessage) error {
	if raw := doc["previous_interaction_id"]; raw != nil {
		var id string
		if e := json.Unmarshal(raw, &id); e != nil || !validSegment(id) {
			return errors.New("invalid previous interaction")
		}
		if g.options.Ownership == nil {
			return errors.New("ownership required")
		}
		metadata.References = append(metadata.References, Resource{"interaction", id})
		if e := g.options.Ownership.Check(ctx, owner, Resource{"interaction", id}); e != nil {
			return e
		}
	}
	if op.ID == "models.fetchPredictOperation" {
		var name string
		raw := doc["operationName"]
		if raw == nil {
			raw = doc["operation_name"]
		}
		if raw == nil || json.Unmarshal(raw, &name) != nil || g.options.Ownership == nil {
			return errors.New("operation ownership required")
		}
		id, e := g.resourceID("prediction-operation", name)
		if e != nil {
			return e
		}
		metadata.Resource = Resource{"prediction-operation", id}
		metadata.References = append(metadata.References, metadata.Resource)
		if e = g.options.Ownership.Check(ctx, owner, metadata.Resource); e != nil {
			return e
		}
	}
	if raw := doc["previous_response_id"]; raw != nil {
		var id string
		if e := json.Unmarshal(raw, &id); e != nil || !validSegment(id) {
			return errors.New("invalid previous response")
		}
		if g.options.Ownership == nil {
			return errors.New("ownership required")
		}
		metadata.References = append(metadata.References, Resource{"response", id})
		if e := g.options.Ownership.Check(ctx, owner, Resource{"response", id}); e != nil {
			return e
		}
	}
	for _, key := range []string{"cachedContent", "cached_content"} {
		if raw := doc[key]; raw != nil {
			var name string
			if e := json.Unmarshal(raw, &name); e != nil {
				return e
			}
			id, e := g.resourceID("cache", name)
			if e != nil || g.options.Ownership == nil {
				return errors.New("cache ownership required")
			}
			metadata.References = append(metadata.References, Resource{"cache", id})
			if e = g.options.Ownership.Check(ctx, owner, Resource{"cache", id}); e != nil {
				return e
			}
		}
	}
	if raw := doc["name"]; raw != nil && op.Stateful {
		var name string
		if e := json.Unmarshal(raw, &name); e != nil {
			return e
		}
		id, e := g.resourceID(op.ResourceKind, name)
		if e != nil || metadata.Resource.ID == "" || id != metadata.Resource.ID {
			return errors.New("body resource differs from path")
		}
	}
	return nil
}
func (g *Gateway) resourceID(kind, name string) (string, error) {
	if validSegment(name) {
		return name, nil
	}
	if g.surface.Provider != nil {
		return g.providerResourceID(kind, name)
	}
	if kind == "prediction-operation" {
		prefix := "projects/" + g.surface.Project + "/locations/" + g.surface.Location + "/"
		if !strings.HasPrefix(name, prefix) {
			return "", errors.New("prediction operation outside configured scope")
		}
		relative := strings.TrimPrefix(name, prefix)
		parts := strings.Split(relative, "/")
		if len(parts) == 2 && parts[0] == "operations" && validSegment(parts[1]) {
			return name, nil
		}
		if len(parts) == 6 && parts[0] == "publishers" && parts[1] == g.surface.Publisher && parts[2] == "models" && g.allowedModel(parts[3]) && parts[4] == "operations" && validSegment(parts[5]) {
			return name, nil
		}
		return "", errors.New("invalid prediction operation resource")
	}
	if kind == "response" {
		prefix := "projects/" + g.surface.Project + "/locations/" + g.surface.Location + "/endpoints/" + g.surface.Endpoint + "/responses/"
		if !strings.HasPrefix(name, prefix) {
			return "", errors.New("response outside configured scope")
		}
		id := strings.TrimPrefix(name, prefix)
		if !validSegment(id) {
			return "", errors.New("invalid response ID")
		}
		return id, nil
	}
	collection := map[string]string{"interaction": "interactions", "cache": "cachedContents", "batch": "batchPredictionJobs", "tuning": "tuningJobs", "operation": "operations"}[kind]
	prefix := "projects/" + g.surface.Project + "/locations/" + g.surface.Location + "/" + collection + "/"
	if collection == "" || !strings.HasPrefix(name, prefix) {
		return "", errors.New("upstream resource outside configured scope")
	}
	id := strings.TrimPrefix(name, prefix)
	if !validSegment(id) {
		return "", errors.New("invalid upstream resource ID")
	}
	return id, nil
}
func forwardRequestHeaders(in http.Header) http.Header {
	out := http.Header{}
	// Only protocol data/attribution headers cross this boundary. Caller identity,
	// quota and billing claims are not copied as authoritative upstream facts.
	for _, key := range []string{"Content-Type", "Accept", "User-Agent", "X-Goog-Api-Client", "Anthropic-Version", "Anthropic-Beta", "Last-Event-ID"} {
		if values := in.Values(key); len(values) > 0 {
			out[key] = append([]string(nil), values...)
		}
	}
	return out
}
func copyResponseHeaders(out, in http.Header) {
	for _, key := range []string{"Content-Type", "Cache-Control", "Retry-After", "X-Request-Id", "X-Goog-Request-Id", "X-Should-Retry"} {
		if values := in.Values(key); len(values) > 0 {
			out[key] = append([]string(nil), values...)
		}
	}
}

// BoundedContext is useful for adapters finishing provider observations after a
// downstream disconnect. It never gives settlement an unbounded lifetime.
func BoundedContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

func (g *Gateway) normalizeModel(model string) string {
	if g.surface.Provider != nil || g.surface.IsBusinessAICode() || g.surface.IsCloudCodePA() {
		return model
	}
	prefix := "projects/" + g.surface.Project + "/locations/" + g.surface.Location + "/publishers/" + g.surface.Publisher + "/models/"
	model = strings.TrimPrefix(model, prefix)
	model = strings.TrimPrefix(model, "publishers/"+g.surface.Publisher+"/models/")
	model = strings.TrimPrefix(model, "models/")
	return strings.TrimPrefix(model, g.surface.Publisher+"/")
}

func normalizeDataURI(raw string) (string, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "gs" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "\\\r\n") {
		return "", errors.New("invalid Cloud Storage URI")
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == "." || part == ".." {
			return "", errors.New("ambiguous Cloud Storage path")
		}
	}
	return "gs://" + u.Host + u.Path, nil
}

// validateDataURIs refuses a Cloud Storage URI outside the surface's data
// prefixes, wherever a string value of the document holds one. It also refuses a
// number that does not fit a float64, which JSON allows and decoders do not.
func (g *Gateway) validateDataURIs(doc *JSONDocument, metadata *Metadata) error {
	var refused error
	if err := doc.eachStringOrNumber(func(raw []byte) error {
		if raw[0] != '"' {
			if !decodableNumber(raw) {
				return errors.New("invalid native JSON")
			}
			return nil
		}
		if refused != nil || !mayBeDataURI(raw[1:len(raw)-1]) {
			return nil
		}
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return errors.New("invalid native JSON")
		}
		refused = g.checkDataURI(v, metadata)
		return nil
	}); err != nil {
		return err
	}
	return refused
}

// checkDataURI checks and records a string value if it is a Cloud Storage URI.
func (g *Gateway) checkDataURI(v string, metadata *Metadata) error {
	trimmed := strings.TrimSpace(v)
	if len(trimmed) < 5 || !strings.EqualFold(trimmed[:5], "gs://") {
		return nil
	}
	if trimmed != v {
		return errors.New("invalid Cloud Storage URI")
	}
	candidate, e := normalizeDataURI("gs://" + trimmed[5:])
	if e != nil {
		return e
	}
	for _, raw := range g.surface.DataPrefixes {
		prefix, _ := normalizeDataURI(raw)
		if prefix = strings.TrimSuffix(prefix, "/"); candidate == prefix || strings.HasPrefix(candidate, prefix+"/") {
			metadata.DataURIs = append(metadata.DataURIs, candidate)
			return nil
		}
	}
	return errors.New("Cloud Storage URI outside surface data prefixes")
}

// decodableNumber reports whether a JSON number fits a float64. Without an
// exponent, only one with more than 308 digits may not.
func decodableNumber(raw []byte) bool {
	if len(raw) <= 308 && bytes.IndexByte(raw, 'e') < 0 && bytes.IndexByte(raw, 'E') < 0 {
		return true
	}
	_, err := strconv.ParseFloat(string(raw), 64)
	return err == nil
}

// mayBeDataURI is false for the text of a JSON string, as it stands between its
// quotes, that does not begin with gs:// once it is decoded and trimmed. It
// spares a long prompt from being decoded.
func mayBeDataURI(text []byte) bool {
	for len(text) > 0 {
		if r, size := utf8.DecodeRune(text); unicode.IsSpace(r) {
			text = text[size:]
			continue
		}
		if text[0] != '\\' {
			return (text[0] == 'g' || text[0] == 'G') && len(text) > 1 && (text[1] == 's' || text[1] == 'S' || text[1] == '\\')
		}
		switch text[1] { // a valid string has a character behind the backslash
		case 't', 'n', 'f', 'r':
			text = text[2:]
		default:
			return text[1] == 'u'
		}
	}
	return false
}

func applyTrustedHeaders(out, trusted http.Header) {
	for key, values := range trusted {
		out[key] = append([]string(nil), values...)
	}
}
