package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"mime"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/providerlimits"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// usageCapture observes one managed exchange for the usage ledger. It only
// wraps existing hooks: it never changes what the native handler writes, how
// the quota lease is driven, or whether the exchange succeeds. All methods are
// safe on a nil capture (ledger disabled).
type usageCapture struct {
	h       *ConnectedHandler
	r       *http.Request
	writer  *usageWriter
	started time.Time

	mu           sync.Mutex
	record       usageledger.Record
	usage        usageledger.Accumulator
	leases       []*usageLease
	anthropicRaw bool
	attemptID    string
	attemptIDs   []string
	errorCode    string
	noCost       bool
	notSent      bool
	agentFailed  bool // the agent broke the call (noteAgentFailure)
	incomplete   bool // the usage is at best a lower bound
	aborted      bool // the caller got the answer only in part (abort.go)
	streaming    bool
	finished     bool
	// terminalSeen and bound come from the native adapter's observations. A
	// WebSocket session has no HTTP completion signal of its own, so its
	// usage is final only with a terminal observation.
	terminalSeen bool
	bound        string
	// span is the exchange's CLIENT span; its identifiers are the record's
	// trace_id and span_id. genAIProvider is gen_ai.provider.name.
	span          trace.Span
	genAIProvider string
	// hooks summarizes request-hook decisions (hooks.go); nil when none ran.
	hooks *usageledger.HookSummary
	// route is set for an attempt of a routed access-point model: the
	// finished record goes to the router, which submits one record per
	// exchange (access_point_routing.go).
	route *routeAttempt
	// cacheHit is the cached answer this exchange was served from.
	cacheHit *routing.CacheEntry
	// surface and apLabels carry verified operator configuration used to
	// derive FinOps dimensions without reading untrusted request headers.
	surface  *modelapi.Surface
	apLabels map[string]string
}

type parentRequestIDKey struct{}

// withParentRequestID attaches a parent AIPlex request ID to ctx so nested
// in-process skill bundle and model/agent calls link back to the parent exchange.
func withParentRequestID(ctx context.Context, parentReqID string) context.Context {
	if parentReqID == "" {
		return ctx
	}
	return context.WithValue(ctx, parentRequestIDKey{}, parentReqID)
}

func parentRequestIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(parentRequestIDKey{}).(string)
	return v
}

type errorClassKey struct{}

// withErrorClass returns where a nested call leaves the error class of its ledger
// record. What runs inside that call ends before it, so its own class comes last.
func withErrorClass(ctx context.Context) (context.Context, *string) {
	class := new(string)
	return context.WithValue(ctx, errorClassKey{}, class), class
}

// beginUsage starts capturing an exchange for a verified tenant. The returned
// writer and request must be used for the rest of the handler (the request
// carries the exchange's CLIENT span, whose context upstream requests
// propagate); finish must be deferred.
func (h *ConnectedHandler) beginUsage(w http.ResponseWriter, r *http.Request, tenant, plane, resourceID string) (http.ResponseWriter, *http.Request, *usageCapture) {
	w, r, rid := ensureDispatchResponseWriter(w, r)
	if h == nil || h.Ledger == nil || tenant == "" {
		return w, r, nil
	}
	// The span is named when the exchange finishes (operation and model are
	// known only then). Its identifiers exist whether or not export is on.
	ctx, span := telemetry.Tracer().Start(r.Context(), plane, trace.WithSpanKind(trace.SpanKindClient))
	r = r.WithContext(ctx)
	c := &usageCapture{h: h, r: r, started: time.Now().UTC(), span: span}
	c.writer = &usageWriter{ResponseWriter: w}
	c.record = usageledger.Record{TenantID: tenant, Plane: plane, ResourceID: resourceID, Source: usageledger.SourceManaged, Requests: 1, RequestID: rid, ParentRequestID: parentRequestIDFrom(r.Context()), TraceID: telemetry.TraceID(ctx), SpanID: telemetry.SpanID(ctx)}
	if grant := delegationFrom(r.Context()); grant != nil {
		c.record.RootRequestID = grant.run.rootRequest
		c.record.DelegationRunID = grant.run.id
	}
	if identity := GetWIFIdentity(r.Context()); identity != nil {
		c.record.PrincipalID = identity.PrincipalID
		c.record.PrincipalDisplay = principalDisplay(identity)
		c.record.ActorID = identity.ActorID
		c.record.ActorDisplay = boundedDisplay(identity.ActorSubject)
		c.record.ClientID = identity.AuthorizedParty
		if view, known := auth.VerifiedIdentityGroups(identity, time.Now()); known {
			groups := view.IDs
			if groups == nil {
				groups = []string{}
			}
			qualified := sharing.QualifyGroups(view.Source, groups)
			c.record.CallerGroups = usageledger.SanitizeCallerGroups(qualified)
		}
	}
	if call := accessPointCallFrom(r.Context()); call != nil {
		c.record.AccessPointID = call.ID
		c.record.CallerKind = call.CallerKind
		if len(call.labels) > 0 {
			c.apLabels = call.labels
		}
		if len(call.Tags) > 0 {
			c.record.Tags = call.Tags
		}
	} else if tags := h.Tags.requestTagsForIdentity(r, tenant, nil, GetWIFIdentity(r.Context())); len(tags) > 0 {
		c.record.Tags = tags
	}
	// Keys that let a harness's own telemetry be matched to this record:
	// the caller's span id from its traceparent and its per-request id.
	_, c.record.CallerSpanID = telemetry.RemoteParent(r.Header)
	c.record.ClientRequestID = clientRequestID(r.Header.Get("X-Client-Request-Id"))
	c.route = routeAttemptFrom(r.Context())
	return c.writer, r, c
}

func (c *usageCapture) set(fn func(*usageledger.Record)) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	fn(&c.record)
}

func (c *usageCapture) setApprovalID(id string) {
	if c == nil || id == "" {
		return
	}
	c.set(func(r *usageledger.Record) {
		r.ApprovalID = id
	})
}

// agent records the provider and logical operation of a native agent call.
func (c *usageCapture) agent(provider cloudagents.Provider, operation string) {
	c.set(func(r *usageledger.Record) {
		r.Provider = string(provider)
		c.genAIProvider = telemetry.AgentProviderName(string(provider))
		r.Operation = operation
		if strings.Contains(strings.ToLower(operation), "stream") {
			c.streaming = true
		}
	})
}

// noteError keeps a safe, server-defined error code (never provider text).
func (c *usageCapture) noteError(err error) {
	if c == nil || err == nil {
		return
	}
	var status *execution.StatusError
	if errors.As(err, &status) && status.Code != "" {
		c.mu.Lock()
		if c.errorCode == "" {
			c.errorCode = strings.ToLower(status.Code)
		}
		c.mu.Unlock()
	}
}

// uncosted marks an exchange that must never be priced: no provider was
// called, so no settlement or per-request price may apply.
func (c *usageCapture) uncosted() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.noCost = true
	c.mu.Unlock()
}

// noteClass keeps the error class of a failure the gateway attributes itself
// (upstream_auth, upstream_quota_exhausted). The first one wins.
func (c *usageCapture) noteClass(class string) {
	if c == nil || class == "" || len(class) > 64 {
		return
	}
	c.mu.Lock()
	if c.errorCode == "" {
		c.errorCode = class
	}
	c.mu.Unlock()
}

func (c *usageCapture) markIncomplete() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.incomplete = true
	c.mu.Unlock()
}

// markNotSent notes that the gateway refused the call before anything was sent.
func (c *usageCapture) markNotSent() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.notSent = true
	c.mu.Unlock()
}

func (c *usageCapture) markAborted() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.aborted = true
	c.mu.Unlock()
}

// quotaAttempt is the durable attempt of the exchange, "" when it has none.
func (c *usageCapture) quotaAttempt() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.attemptID
}

func (c *usageCapture) observe(counters map[string]int64, cumulative bool, modelVersion string, terminal bool, bound string, dimensions ...map[string]string) {
	if c == nil {
		return
	}
	for _, d := range dimensions {
		c.dimensions(d)
	}
	c.mu.Lock()
	c.terminalSeen = c.terminalSeen || terminal
	if bound != "" {
		c.bound = bound
	}
	c.mu.Unlock()
	c.usage.Observe(counters, cumulative)
	if modelVersion != "" {
		c.set(func(r *usageledger.Record) { r.ModelVersion = modelVersion })
	}
}

// instrumentModel wraps the gateway's existing authorization, legacy usage
// observer and execution preparer. Without QuotaPlex, the gateway's legacy
// observer reports normalized usage; with it, the lease's observations do.
func (c *usageCapture) instrumentModel(opts *modelapi.Options, connection ModelConnection) {
	if c == nil || opts == nil {
		return
	}
	c.set(func(r *usageledger.Record) { r.Provider = usageLedgerProvider(connection.Surface) })
	// Messages-format usage (Anthropic provider, the anthropic publisher on
	// Vertex, and Anthropic-shaped Bedrock InvokeModel bodies) counts cache
	// reads and writes outside input_tokens; the ledger's input_tokens is total
	// input. This holds with and without a quota lease (a request-count lease
	// forwards the native counters unnormalized).
	c.mu.Lock()
	surfCopy := connection.Surface
	c.surface = &surfCopy
	c.anthropicRaw = connection.Surface.Publisher == "anthropic"
	c.genAIProvider = telemetry.ModelProviderName("", true)
	if connection.Surface.IsBusinessAICode() {
		c.genAIProvider = telemetry.ModelProviderName(modelapi.ProviderBusinessAICode, false)
	}
	if connection.Surface.IsCloudCodePA() {
		c.genAIProvider = telemetry.ModelProviderName(modelapi.ProviderCloudCodePA, false)
	}
	if connection.Surface.Provider != nil {
		c.anthropicRaw = connection.Surface.Provider.ID == modelapi.ProviderAnthropic || connection.Surface.Provider.ID == modelapi.ProviderBedrock
		c.genAIProvider = telemetry.ModelProviderName(connection.Surface.Provider.ID, false)
	}
	if len(connection.Surface.Operations) == 1 {
		c.anthropicRaw = connection.Surface.ExclusiveInputUsage(connection.Surface.Operations[0])
	}
	c.record.BillingTier = connection.Surface.ResolvedBillingTier()
	c.mu.Unlock()
	observeDispatch := opts.ObserveDispatch
	opts.ObserveDispatch = func(ctx context.Context, outcome modelapi.DispatchOutcome) {
		if outcome.Status > 0 {
			c.set(func(r *usageledger.Record) { r.ProviderStatus = outcome.Status })
		}
		if outcome.NotSent {
			c.mu.Lock()
			c.notSent = true
			c.mu.Unlock()
		}
		if observeDispatch != nil {
			observeDispatch(ctx, outcome)
		}
	}
	opts.NoteError = func(_ context.Context, class string) { c.noteClass(class) }
	if opts.OperatorDetail == nil {
		// Operators (admin or deployer) see the surface id in gateway-made
		// upstream errors; every other caller sees none.
		opts.OperatorDetail = func(ctx context.Context) bool {
			identity := GetWIFIdentity(ctx)
			access := GetWIFAccess(ctx)
			return identity != nil && identity.ActorID == "" &&
				(access == nil || access.Identity.ActorID == "") &&
				HasRole(access, models.RoleAdmin, models.RoleDeployer)
		}
	}
	authorize := opts.Authorize
	opts.Authorize = func(ctx context.Context, request contracts.RequestContext, s modelapi.Surface, op modelapi.Operation, m modelapi.Metadata) error {
		c.set(func(r *usageledger.Record) {
			r.Operation = op.ID
			c.anthropicRaw = s.ExclusiveInputUsage(op)
			if m.Model != "" {
				if model, err := s.ModelID(m.Model); err == nil {
					r.ModelID = model
				}
			}
			if op.Transport == modelapi.WebSocket {
				c.streaming = true
				r.Session = true
			}
		})
		return authorize(ctx, request, s, op, m)
	}
	if opts.Execution != nil {
		inner := opts.Execution
		opts.Execution = modelapi.ExecutionPreparerFunc(func(ctx context.Context, request modelapi.ExecutionRequest) (execution.Lease, error) {
			lease, err := inner.Prepare(ctx, request)
			if err != nil || lease == nil {
				c.noteError(err)
				return lease, err
			}
			return c.wrapLease(lease), nil
		})
		return
	}
	opts.Observe = func(_ context.Context, _ modelapi.Owner, value modelapi.UsageObservation) {
		if value.Source == "upstream" {
			c.observe(value.Counters, value.Cumulative, value.ModelVersion, value.Terminal, value.Bound, value.Dimensions)
		}
	}
}

// limits attaches the latest provider limit observation to the record.
func (c *usageCapture) limits(value providerlimits.Limits) {
	if c == nil || value.Empty() {
		return
	}
	copy := value.Clone()
	c.set(func(r *usageledger.Record) { r.ProviderLimits = &copy })
}

// instrumentTool wraps the tool gateway's authorization, dispatch recheck and
// execution preparer.
func (c *usageCapture) instrumentTool(opts *toolexec.Options) {
	if c == nil || opts == nil {
		return
	}
	c.set(func(r *usageledger.Record) { r.Provider = "mcp"; r.Operation = "tools/call" })
	// Without a quota lease the gateway reports a complete call's response
	// bytes and duration here; with one, the lease's terminal observation
	// carries them (wrapLease).
	opts.ObserveUsage = func(_ context.Context, counters map[string]int64) {
		c.observe(counters, true, "", true, "")
	}
	opts.ObserveResult = func(_ context.Context, result execution.Result) {
		c.mu.Lock()
		if result.NotSent {
			c.notSent = true
		}
		if result.StatusCode > 0 {
			c.record.ProviderStatus = result.StatusCode
		}
		c.mu.Unlock()
	}
	if opts.List != nil && opts.List.Authorize != nil {
		list := *opts.List
		listAuthorize := list.Authorize
		list.Authorize = func(ctx context.Context, request contracts.RequestContext, connection toolexec.Connection) error {
			c.set(func(r *usageledger.Record) { r.Operation = "tools/list" })
			return listAuthorize(ctx, request, connection)
		}
		opts.List = &list
	}
	authorize := opts.Authorize
	opts.Authorize = func(ctx context.Context, request contracts.RequestContext, connection toolexec.Connection, call toolexec.Request) error {
		c.set(func(r *usageledger.Record) { r.ToolName = call.Name })
		return authorize(ctx, request, connection, call)
	}
	if before := opts.BeforeDispatch; before != nil {
		opts.BeforeDispatch = func(ctx context.Context) error {
			err := before(ctx)
			c.noteError(err)
			return err
		}
	}
	if prepare := opts.Prepare; prepare != nil {
		opts.Prepare = func(ctx context.Context, in toolexec.Invocation) (execution.Lease, error) {
			lease, err := prepare(ctx, in)
			if err != nil || lease == nil {
				c.noteError(err)
				return lease, err
			}
			return c.wrapLease(lease), nil
		}
	}
}

// agentPreparer wraps the native agent execution preparer.
func (c *usageCapture) agentPreparer(inner cloudagents.ExecutionPreparer) cloudagents.ExecutionPreparer {
	if c == nil || inner == nil {
		return inner
	}
	return cloudagents.ExecutionPreparerFunc(func(ctx context.Context, in cloudagents.ExecutionRequest) (execution.Lease, error) {
		lease, err := inner.Prepare(ctx, in)
		if err != nil || lease == nil {
			c.noteError(err)
			return lease, err
		}
		return c.wrapLease(lease), nil
	})
}

// agentBody notes whether a native agent body reached a clean EOF.
func (c *usageCapture) agentBody(body io.Reader) io.Reader {
	if c == nil {
		return body
	}
	return &usageBody{Reader: body, capture: c}
}

type usageBody struct {
	io.Reader
	capture *usageCapture
	ended   bool
}

func (b *usageBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err != nil && !b.ended {
		b.ended = true
		if !errors.Is(err, io.EOF) {
			b.capture.markIncomplete()
		}
	}
	return n, err
}

// usageLease forwards every call to the quota lease unchanged and records
// what it sees. It forwards the optional Receipt and metering-profile
// contracts so gateways behave exactly as with the unwrapped lease.
type usageLease struct {
	inner   execution.Lease
	capture *usageCapture
	mu      sync.Mutex
	raw     map[string]int64
}

func (c *usageCapture) wrapLease(inner execution.Lease) execution.Lease {
	wrapped := &usageLease{inner: inner, capture: c}
	c.mu.Lock()
	c.leases = append(c.leases, wrapped)
	if receipt, ok := inner.(execution.Receipt); ok {
		id := receipt.AttemptID()
		c.attemptID = id
		if id != "" {
			seen := false
			for _, existing := range c.attemptIDs {
				if existing == id {
					seen = true
					break
				}
			}
			if !seen {
				c.attemptIDs = append(c.attemptIDs, id)
			}
		}
	}
	c.mu.Unlock()
	return wrapped
}

func (l *usageLease) BeforeDispatch(ctx context.Context) error {
	err := l.inner.BeforeDispatch(ctx)
	l.capture.noteError(err)
	return err
}

func (l *usageLease) Observe(ctx context.Context, observation execution.Observation) error {
	err := l.inner.Observe(ctx, observation)
	if observation.Source == "upstream" {
		l.mu.Lock()
		if len(observation.Counters) > 0 {
			if l.raw == nil {
				l.raw = make(map[string]int64, len(observation.Counters))
			}
			for k, v := range observation.Counters {
				if observation.Cumulative {
					if cur, exists := l.raw[k]; !exists || v > cur {
						l.raw[k] = v
					}
				} else {
					l.raw[k] += v
				}
			}
		}
		l.mu.Unlock()
		for _, d := range []map[string]string{observation.Dimensions} {
			l.capture.dimensions(d)
		}
		l.capture.mu.Lock()
		l.capture.terminalSeen = l.capture.terminalSeen || observation.Terminal
		if observation.Bound != "" {
			l.capture.bound = observation.Bound
		}
		l.capture.mu.Unlock()
		if observation.ModelVersion != "" {
			l.capture.set(func(r *usageledger.Record) { r.ModelVersion = observation.ModelVersion })
		}
	}
	l.capture.noteError(err)
	return err
}

func (l *usageLease) Resource(ctx context.Context, resource execution.Resource) error {
	err := l.inner.Resource(ctx, resource)
	l.capture.noteError(err)
	return err
}

func (l *usageLease) Finish(ctx context.Context, result execution.Result) error {
	err := l.inner.Finish(ctx, result)
	l.capture.mu.Lock()
	plane := l.capture.record.Plane
	if result.NotSent {
		l.capture.notSent = true
	}
	if result.StatusCode > 0 {
		l.capture.record.ProviderStatus = result.StatusCode
	}
	if result.Err != nil && !result.NotSent && !result.Rejected {
		l.capture.incomplete = true
	}
	l.capture.mu.Unlock()
	reportLeaseFinish(ctx, plane, l.AttemptID(), err)
	// An exchange that failed keeps the class of that failure. Only a complete
	// answer is refused because of its settlement.
	if result.Err == nil && result.StatusCode < http.StatusBadRequest {
		l.capture.noteError(err)
	}
	return err
}

func (l *usageLease) Abort(ctx context.Context) error { return l.inner.Abort(ctx) }

func (l *usageLease) AttemptID() string {
	if receipt, ok := l.inner.(interface{ AttemptID() string }); ok {
		return receipt.AttemptID()
	}
	return ""
}

func (l *usageLease) MeteringProfile() string {
	if profile, ok := l.inner.(interface{ MeteringProfile() string }); ok {
		return profile.MeteringProfile()
	}
	return ""
}

// errorClass derives a stable class from the status code.
func errorClass(status int) string {
	switch {
	case status == 401:
		return "unauthenticated"
	case status == 403:
		return "forbidden"
	case status == 404:
		return "not_found"
	case status == 409:
		return "conflict"
	case status == 429:
		return "rate_limited"
	case status == 400 || status == 413 || status == 415 || status == 422:
		return "invalid_request"
	case status >= 400 && status < 500:
		return "client_error"
	case status == 501:
		return "unsupported"
	case status == 502:
		return "upstream_error"
	case status == 503:
		return "unavailable"
	case status == 504:
		return "timeout"
	case status >= 500:
		return "server_error"
	}
	return ""
}

// finish classifies the exchange and submits its record. It runs after the
// native handler has written its response and never writes to it.
func (c *usageCapture) finish() {
	if c == nil {
		return
	}
	finishedAt := time.Now().UTC()
	if finishedAt.Before(c.started) {
		finishedAt = c.started
	}
	clientGone := c.r.Context().Err() != nil
	status, writeFailed, hijacked, contentType := c.writer.state()
	c.mu.Lock()
	if c.finished {
		c.mu.Unlock()
		return
	}
	c.finished = true
	record := c.record.Clone()
	leases := append([]*usageLease(nil), c.leases...)
	anthropicRaw, attemptID, code, incomplete, notSent := c.anthropicRaw, c.attemptID, c.errorCode, c.incomplete, c.notSent
	aborted, agentFailed := c.aborted, c.agentFailed
	var attemptIDs []string
	if len(c.attemptIDs) > 1 {
		attemptIDs = append([]string(nil), c.attemptIDs...)
	} else if attemptID != "" {
		attemptIDs = []string{attemptID}
	}
	noCost := c.noCost
	streaming := c.streaming || hijacked
	bound, terminalSeen := c.bound, c.terminalSeen
	surface, apLabels := c.surface, c.apLabels
	if c.hooks != nil {
		summary := *c.hooks
		summary.Results = append([]usageledger.HookResult(nil), c.hooks.Results...)
		record.Hooks = &summary
	}
	c.mu.Unlock()
	for _, l := range leases {
		l.mu.Lock()
		if len(l.raw) > 0 {
			c.usage.Observe(l.raw, false)
		}
		l.mu.Unlock()
	}
	counters := c.usage.Snapshot()
	if media, _, err := mime.ParseMediaType(contentType); err == nil {
		switch media {
		case "text/event-stream", "application/x-ndjson", "application/vnd.amazon.eventstream":
			streaming = true
		}
	}
	unanswered := status == 0 && !hijacked && clientGone
	if status == 0 {
		status = http.StatusOK
		if hijacked {
			status = http.StatusSwitchingProtocols
		}
	}
	c.mu.Lock()
	cachedHit := c.cacheHit != nil
	c.mu.Unlock()
	if hijacked && (!terminalSeen || incomplete) {
		// A relayed session without final usage across every dispatched turn:
		// whatever was observed is a lower bound (or labelled more specifically).
		incomplete = true
		if bound == "" {
			bound = usageledger.UsageLowerBound
		}
		if code == "" {
			code = "session_usage_" + bound
		}
	} else if model := record.Plane == usageledger.PlaneLLM; status >= 200 && status < 300 && !cachedHit && (incomplete && (streaming || model) || streaming && model && !terminalSeen) {
		// A model answer without a final usage report is incomplete, and so is a
		// streamed response that ended with a read/finish error; any observed
		// partial counters are a lower bound only and must never be priced as
		// complete.
		incomplete = true
		if bound == "" && len(counters) > 0 {
			bound = usageledger.UsageLowerBound
		}
	}
	record.ID = usageledger.NewID()
	record.StartedAt, record.FinishedAt = c.started, finishedAt
	record.LatencyMS = finishedAt.Sub(c.started).Milliseconds()
	record.LatencyKnown = true
	if !unanswered {
		record.HTTPStatus = status
	}
	record.Streaming = streaming
	record.NotSent = notSent
	record.QuotaAttemptID = attemptID
	switch {
	case status == 401 || status == 403 || status == 407 || status == 429:
		record.Status = usageledger.StatusDenied
		record.ErrorClass = errorClass(status)
	case status >= 400:
		record.Status = usageledger.StatusError
		record.ErrorClass = errorClass(status)
		if record.Plane == usageledger.PlaneA2A && !agentFailed && trust.ResourceFailure(record.ErrorClass) {
			// No agent failed here. AIPlex had no credential for it, for example.
			record.ErrorClass = "invocation_failed"
		}
	case writeFailed || clientGone || incomplete || aborted:
		// The response began successfully but did not complete.
		record.Status = usageledger.StatusUnknown
		record.ErrorClass = "stream_aborted"
		if clientGone || writeFailed {
			record.ErrorClass = "client_disconnected"
		}
	default:
		record.Status = usageledger.StatusOK
	}
	if code != "" && record.Status != usageledger.StatusOK {
		record.ErrorClass = code
	}
	if record.ErrorClass == "task_forbidden" || record.ErrorClass == "context_forbidden" {
		// Version 2.2.0 does not know this class. A replica of it would count the refusal
		// against the agent that the digest names, and lock it after five callers.
		record.ResourceDigest = ""
	}
	if anthropicRaw {
		normalizeExclusiveInput(counters)
	}
	record.Usage = usageledger.FromCounters(counters)
	record.ServerTools = usageledger.ServerToolsFromCounters(counters)
	if bound != "" {
		record.UsageBound = bound
	} else if nonTokenUsage(counters) {
		// Audio seconds and similar units were observed but have no ledger
		// field: the token counters do not describe the whole exchange.
		record.UsageBound = usageledger.UsagePartial
	}
	record.Cost = usageledger.UnknownCost()
	c.mu.Lock()
	hit := c.cacheHit
	c.mu.Unlock()
	if hit != nil {
		// Served from the response cache: the provider produced nothing for
		// this exchange (zero usage, a "cached" cost of 0); the original
		// usage is kept apart so summaries never count it as provider usage.
		zero := func() *int64 { n := int64(0); return &n }
		record.Usage = &usageledger.Usage{InputTokens: zero(), OutputTokens: zero(), CacheReadTokens: zero(), CacheWriteTokens: zero(), ReasoningTokens: zero(), TotalTokens: zero()}
		counters := map[string]int64{}
		for k, v := range hit.Counters {
			counters[k] = v
		}
		record.CachedResponseUsage = usageledger.FromCounters(counters)
		record.UsageBound = ""
		record.Cost = usageledger.CachedCost()
		if hit.ModelVersion != "" {
			record.ModelVersion = hit.ModelVersion
		}
	}
	if record.BillingTier == "" {
		record.BillingTier = deriveBillingTier(surface, record.Provider, record.ModelID)
	}
	if record.WorkflowLoop == "" {
		record.WorkflowLoop = deriveWorkflowLoop(apLabels, record)
	}
	if record.ActorOrigin == "" {
		record.ActorOrigin = deriveActorOrigin(record.CallerKind, record.ActorID, record.DelegationRunID)
	}
	h := c.h
	span, genAIProvider := c.span, c.genAIProvider
	firstWrite := c.writer.firstWriteAt()
	submit := func(record usageledger.Record) {
		h.submitExchange(c.r.Context(), span, record, genAIProvider, firstWrite, attemptIDs, hijacked, noCost)
	}
	if c.route != nil {
		if span != nil {
			span.SetAttributes(c.route.spanAttributes()...)
		}
		c.route.deliver(&deliveredRecord{record: record, span: span, genAIProvider: genAIProvider, firstWrite: firstWrite, submit: submit})
		return
	}
	submit(record)
}

// submitExchange resolves the record's cost (quota settlement, else an
// operator price) and submits it; the span ends once the cost is resolved,
// at the exchange's own finish time.
func (h *ConnectedHandler) submitExchange(parent context.Context, span trace.Span, record usageledger.Record, genAIProvider string, firstWrite time.Time, attemptIDs []string, hijacked, noCost bool) {
	if class, ok := parent.Value(errorClassKey{}).(*string); ok {
		*class = record.ErrorClass
	}
	// Handler fields are read here, on the request's goroutine, not in the
	// background write.
	quota := h.Quota
	h.Ledger.Submit(parent, func(ctx context.Context) (out usageledger.Record, err error) {
		defer func() { endExchangeSpan(ctx, span, record, genAIProvider, firstWrite) }()
		if noCost {
			return record, nil
		}
		if record.Cost.Basis == usageledger.BasisCached {
			// A cache hit drew request-count budgets only; record them.
			if len(attemptIDs) > 0 && quota != nil {
				record.BudgetIDs = quota.budgetsDrawnAll(ctx, record.TenantID, attemptIDs)
			}
			return record, nil
		}
		if len(attemptIDs) > 0 && quota != nil {
			loaded := quota.loadAttempts(ctx, record.TenantID, attemptIDs)
			record.BudgetIDs = budgetsDrawnFromAttempts(attemptIDs, loaded)
			cost, settledTurns, ok, unsettled := settledCostFromAttempts(attemptIDs, loaded)
			if hijacked && settledTurns > 1 {
				record.Requests = int64(settledTurns)
			}
			if unsettled {
				return record, nil
			}
			if ok {
				applySettledFinOpsCostFromAttempts(&record, attemptIDs, loaded, cost)
				return record, nil
			}
		}
		if record.UsageBound == usageledger.UsageLowerBound || record.UsageBound == usageledger.UsageAmbiguous {
			return record, nil
		}
		if record.Plane == usageledger.PlaneLLM && record.ModelID != "" {
			h.applyEstimatedFinOpsCost(ctx, quota, &record)
		}
		return record, nil
	})
}

func applySettledFinOpsCostFromAttempts(record *usageledger.Record, attemptIDs []string, loaded map[string]quotaplex.AttemptInfo, cost usageledger.Cost) {
	record.Cost = cost
	if cost.Currency != "USD" {
		return
	}
	netUSD, ok := usageledger.DecimalString(cost.Amount, cost.Scale)
	if !ok {
		return
	}
	record.NetCostUSD = netUSD
	grossUSD, discountID, discountPct, hasGross := settledFinOpsDetailsFromAttempts(attemptIDs, loaded, cost.Currency, cost.Scale)
	if hasGross {
		record.GrossCostUSD = grossUSD
	}
	if discountID != "" {
		record.DiscountID = discountID
		record.DiscountPct = discountPct
	}
}

func (h *ConnectedHandler) applyEstimatedFinOpsCost(ctx context.Context, quota *QuotaHost, record *usageledger.Record) {
	prices, err := h.ModelPrices(ctx, record.TenantID)
	if err != nil {
		return
	}
	disc, err := h.resolveRecordDiscount(ctx, quota, *record)
	if err != nil {
		return
	}
	var adj *usageledger.DiscountAdjustment
	if disc != nil {
		num, den, merr := pricecatalog.DiscountMultiplier(*disc)
		if merr != nil {
			return
		}
		adj = &usageledger.DiscountAdjustment{
			ID:          disc.ID,
			DiscountPct: disc.DiscountPct,
			Num:         num,
			Den:         den,
		}
	}
	cost, grossUSD, netUSD := usageledger.EstimateWithDiscount(prices, *record, adj)
	record.Cost = cost
	if cost.Basis != usageledger.BasisEstimated {
		return
	}
	record.GrossCostUSD = grossUSD
	record.NetCostUSD = netUSD
	if adj != nil {
		record.DiscountID = adj.ID
		record.DiscountPct = adj.DiscountPct
	}
}

func (h *ConnectedHandler) resolveRecordDiscount(ctx context.Context, quota *QuotaHost, record usageledger.Record) (*pricecatalog.ContractDiscount, error) {
	at := record.StartedAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if quota != nil && quota.hasContractDiscountStore() {
		return quota.ResolveContractDiscount(ctx, record.TenantID, record.Provider, record.ResourceID, record.ModelID, at)
	}
	if h == nil || h.Store == nil {
		return nil, nil
	}
	discounts, err := cachedKind(ctx, h, &h.discountCache, record.TenantID, pricecatalog.KindContractDiscount, h.loadContractDiscounts)
	if err != nil || len(discounts) == 0 {
		return nil, err
	}
	return pricecatalog.ResolveContractDiscount(discounts, record.Provider, record.ResourceID, record.ModelID, at)
}

// loadContractDiscounts is the discountCache loader. The slice it returns is
// shared by every caller of resolveRecordDiscount, so it is read-only:
// ResolveContractDiscount reads its input and returns a copy of the winner.
//
// discountCache is used only when the store gives a state token for the kind,
// which today is the in-memory store (resources.VersionedStore). The SQLite and
// Postgres stores do not fingerprint contract-discount and Firestore has
// neither capability, so on those stores every call still lists the records.
// With a contract-discount store on the QuotaHost, resolveRecordDiscount uses
// the QuotaHost's own TTL cache instead and never reaches discountCache.
func (h *ConnectedHandler) loadContractDiscounts(ctx context.Context, tenant string) ([]pricecatalog.ContractDiscount, error) {
	return loadTenantContractDiscounts(ctx, h.Store, tenant)
}

func (h *QuotaHost) hasContractDiscountStore() bool {
	ex := h.existingExtras()
	if ex == nil {
		return false
	}
	ex.mu.RLock()
	has := ex.discountCache != nil
	ex.mu.RUnlock()
	return has
}

func loadTenantContractDiscounts(ctx context.Context, store resources.Store, tenant string) ([]pricecatalog.ContractDiscount, error) {
	if store == nil || strings.TrimSpace(tenant) == "" {
		return nil, nil
	}
	recs, err := store.List(ctx, tenant, pricecatalog.KindContractDiscount)
	if err != nil {
		return nil, err
	}
	out := make([]pricecatalog.ContractDiscount, 0, len(recs))
	for _, rec := range recs {
		if rec.TenantID != tenant || rec.Kind != pricecatalog.KindContractDiscount {
			continue
		}
		d, err := pricecatalog.DecodeContractDiscount(rec.ID, rec.Spec)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

func mergeAttemptDiscount(first, consistent bool, curID, curPct string, plan quotaplex.Plan) (bool, string, string) {
	if !consistent {
		return false, "", ""
	}
	pct := ""
	if plan.DiscountID != "" && plan.DiscountDen > 0 {
		pct = formatDiscountPct(plan.DiscountNum, plan.DiscountDen)
	}
	if first {
		return true, plan.DiscountID, pct
	}
	if curID != plan.DiscountID || curPct != pct {
		return false, "", ""
	}
	return true, curID, curPct
}

func settledAttemptGrossAmount(info quotaplex.AttemptInfo, currency string, scale uint8) (*big.Int, bool) {
	if info.Plan.DiscountDen == 0 {
		return singleMoneyMeterAmount(info.Actual, info.Plan.Meters, currency, scale)
	}
	if len(info.Plan.Prices) == 0 {
		return nil, false
	}
	rawUsage := make(quotaplex.Vector, len(info.Actual))
	for meterID, qty := range info.Actual {
		if m, ok := info.Plan.Meters[meterID]; ok && m.Unit != "money" {
			rawUsage[meterID] = qty
		}
	}
	grossVec, err := quotaplex.PriceUsage(rawUsage, info.Plan.Prices, info.Plan.Meters)
	if err != nil {
		return nil, false
	}
	return singleMoneyMeterAmount(grossVec, info.Plan.Meters, currency, scale)
}

func singleMoneyMeterAmount(vec quotaplex.Vector, meters map[string]quotaplex.Meter, currency string, scale uint8) (*big.Int, bool) {
	var found *big.Int
	for meterID, qty := range vec {
		m, ok := meters[meterID]
		if !ok || m.Unit != "money" || qty < 0 {
			continue
		}
		if m.Currency != currency || m.Scale != scale {
			return nil, false
		}
		if found != nil {
			return nil, false
		}
		found = big.NewInt(qty)
	}
	return found, found != nil
}

func formatDiscountPct(num, den int64) string {
	if den <= 0 || num < 0 || num > den {
		return ""
	}
	pct := new(big.Rat).SetFrac(big.NewInt(100*(den-num)), big.NewInt(den))
	s := pct.FloatString(6)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	return s
}

// deriveBillingTier classifies a managed exchange's billing tier strictly from
// operator-configured surface metadata, provider, and model identity.
func deriveBillingTier(surface *modelapi.Surface, provider, modelID string) string {
	if tier := surfaceBillingTierLabel(surface, modelID); tier != "" {
		return tier
	}
	p := strings.ToLower(strings.TrimSpace(provider))
	if surface != nil {
		if surface.IsBusinessAICode() || surface.IsCloudCodePA() {
			return usageledger.BillingTierIncludedPool
		}
		if surface.Provider != nil && surface.Provider.ID != "" {
			p = strings.ToLower(strings.TrimSpace(surface.Provider.ID))
		}
	}
	if p == modelapi.ProviderBusinessAICode || p == modelapi.ProviderCloudCodePA {
		return usageledger.BillingTierIncludedPool
	}
	if is3PProvider(p) || isNonGoogleSurfacePublisher(surface) || is3PModelID(modelID) {
		return usageledger.BillingTier3PPAYG
	}
	if isGoogle1PSource(surface, p) && isGoogle1PModelID(modelID) {
		return usageledger.BillingTier1PPAYG
	}
	return usageledger.BillingTierUnknown
}

func surfaceBillingTierLabel(surface *modelapi.Surface, modelID string) string {
	if surface == nil || len(surface.ModelLabels) == 0 {
		return ""
	}
	var raw string
	if labels := surface.LabelsForModel(modelID); len(labels) > 0 {
		raw = labels["billing_tier"]
	}
	if raw == "" && surface.ModelLabels["*"] != nil {
		raw = surface.ModelLabels["*"]["billing_tier"]
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case usageledger.BillingTierIncludedPool:
		return usageledger.BillingTierIncludedPool
	case usageledger.BillingTier1PPAYG:
		return usageledger.BillingTier1PPAYG
	case usageledger.BillingTier3PPAYG:
		return usageledger.BillingTier3PPAYG
	default:
		return ""
	}
}

func is3PProvider(provider string) bool {
	switch provider {
	case modelapi.ProviderAnthropic,
		modelapi.ProviderOpenAI,
		modelapi.ProviderBedrock,
		modelapi.ProviderAzureOpenAI,
		modelapi.ProviderOpenAICompatible,
		"azure":
		return true
	}
	return strings.HasPrefix(provider, "azure-") || strings.HasPrefix(provider, "azure_")
}

func isNonGoogleSurfacePublisher(surface *modelapi.Surface) bool {
	if surface == nil {
		return false
	}
	if surface.Protocol == modelapi.ProtocolVertexAnthropic || surface.Protocol == clientplex.Messages {
		return true
	}
	pub := strings.ToLower(strings.TrimSpace(surface.Publisher))
	return pub != "" && pub != "google"
}

func normalizedModelName(modelID string) string {
	m := strings.ToLower(strings.TrimSpace(modelID))
	if idx := strings.LastIndex(m, "/models/"); idx >= 0 {
		return m[idx+len("/models/"):]
	}
	return strings.TrimPrefix(m, "models/")
}

func is3PModelID(modelID string) bool {
	m := normalizedModelName(modelID)
	for _, prefix := range []string{"claude-", "gpt-", "anthropic.", "openai/", "anthropic/"} {
		if strings.HasPrefix(m, prefix) {
			return true
		}
	}
	return false
}

func isGoogle1PSource(surface *modelapi.Surface, provider string) bool {
	if provider == "google" || provider == "vertex" || provider == "vertex-ai" || provider == "google-genai" {
		return true
	}
	if surface == nil || surface.Provider != nil || surface.IsBusinessAICode() || surface.IsCloudCodePA() {
		return false
	}
	pub := strings.ToLower(strings.TrimSpace(surface.Publisher))
	return pub == "" || pub == "google"
}

func isGoogle1PModelID(modelID string) bool {
	m := normalizedModelName(modelID)
	for _, prefix := range []string{"gemini", "imagen", "veo", "text-embedding", "embedding-", "multimodalembedding"} {
		if strings.HasPrefix(m, prefix) {
			return true
		}
	}
	return false
}

// deriveWorkflowLoop classifies inner_loop vs outer_loop strictly from verified
// access-point labels, allowlisted/trusted tags, batch flag, or harness metadata.
func deriveWorkflowLoop(apLabels map[string]string, rec usageledger.Record) string {
	if v := normalizeWorkflowLoop(apLabels["workflow_loop"]); v != "" {
		return v
	}
	if v := normalizeWorkflowLoop(rec.Tags["workflow_loop"]); v != "" {
		return v
	}
	if strings.TrimSpace(rec.Tags["by_dag"]) != "" || rec.Batch {
		return usageledger.WorkflowLoopOuter
	}
	if v := classifyHarnessWorkflowLoop(rec.Harness); v != "" {
		return v
	}
	if v := classifyHarnessWorkflowLoop(rec.ClientID); v != "" {
		return v
	}
	return usageledger.WorkflowLoopUnknown
}

func normalizeWorkflowLoop(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case usageledger.WorkflowLoopInner:
		return usageledger.WorkflowLoopInner
	case usageledger.WorkflowLoopOuter:
		return usageledger.WorkflowLoopOuter
	default:
		return ""
	}
}

func classifyHarnessWorkflowLoop(name string) string {
	h := strings.ToLower(strings.TrimSpace(name))
	if h == "" {
		return ""
	}
	for _, outer := range []string{"ci", "github-actions", "github_actions", "gitlab-ci", "gitlab_ci", "jenkins", "buildkite", "circleci", "cloudbuild", "cloud-build", "batch", "cron", "branchyard", "pipeline", "runner"} {
		if h == outer || strings.HasPrefix(h, outer+"-") || strings.HasPrefix(h, outer+"_") {
			return usageledger.WorkflowLoopOuter
		}
	}
	for _, inner := range []string{"claude-code", "claude_code", "codex", "gemini-cli", "gemini_cli", "antigravity", "cursor", "vscode", "vs-code", "intellij", "jetbrains", "zed", "windsurf", "neovim", "vim", "ide", "cli", "code-assist", "cloud-code"} {
		if h == inner || strings.HasPrefix(h, inner+"-") || strings.HasPrefix(h, inner+"_") {
			return usageledger.WorkflowLoopInner
		}
	}
	return ""
}

// deriveActorOrigin classifies human vs agent origin strictly from verified
// CallerKind, ActorID, and DelegationRunID — never from untrusted caller headers.
func deriveActorOrigin(callerKind, actorID, delegationRunID string) string {
	if callerKind == CallerAgent || actorID != "" || delegationRunID != "" {
		return usageledger.ActorOriginAgent
	}
	if callerKind == CallerUser || callerKind == CallerClient {
		return usageledger.ActorOriginHuman
	}
	return usageledger.ActorOriginUnknown
}

// endExchangeSpan names and ends the exchange's CLIENT span and records its
// metrics. Attributes come from the finished ledger record only: identifiers,
// counts and classifications, never payloads or credentials.
func endExchangeSpan(ctx context.Context, span trace.Span, record usageledger.Record, genAIProvider string, firstWrite time.Time) {
	e := telemetry.Exchange{
		Plane: record.Plane, Operation: record.Operation, Provider: record.Provider, ProviderName: genAIProvider,
		RequestModel: record.ModelID, ResponseModel: record.ModelVersion, ToolName: record.ToolName, SkillName: record.SkillName,
		ResourceID: record.ResourceID, ResourceVersion: record.ResourceVersion, ResourceDigest: record.ResourceDigest,
		AccessPointID: record.AccessPointID, CallerKind: record.CallerKind,
		PrincipalID: record.PrincipalID, ActorID: record.ActorID, ClientID: record.ClientID, RequestID: record.RequestID, RecordID: record.ID,
		Status: record.Status, HTTPStatus: record.HTTPStatus, Streaming: record.Streaming, Session: record.Session,
		Duration: record.FinishedAt.Sub(record.StartedAt), Usage: record.Usage, UsageBound: record.UsageBound, Cost: record.Cost,
		QuotaAttemptID: record.QuotaAttemptID, QuotaDenied: telemetry.IsQuotaDenial(record.Status, record.ErrorClass),
	}
	if record.Status != usageledger.StatusOK {
		e.ErrorType = record.ErrorClass
		if e.ErrorType == "" {
			e.ErrorType = record.Status
		}
	}
	switch record.Plane {
	case usageledger.PlaneLLM:
		e.OperationName = telemetry.ModelOperationName(record.Operation)
	case usageledger.PlaneMCP:
		e.MCPMethod = record.Operation
		if record.Operation == "tools/call" {
			e.OperationName = telemetry.OpExecuteTool
		}
		e.Provider = ""
	case usageledger.PlaneA2A:
		e.OperationName = telemetry.OpInvokeAgent
	case usageledger.PlaneSkills:
		e.OperationName = telemetry.OpInvokeSkill
	}
	if !firstWrite.IsZero() && firstWrite.After(record.StartedAt) {
		e.TimeToFirstChunk = firstWrite.Sub(record.StartedAt)
	}
	telemetry.Metrics().RecordExchange(ctx, e)
	if span == nil {
		return
	}
	// A span that is not recording (no sampled export) discards its name and
	// attributes, so they are built only for a recording span.
	if span.IsRecording() {
		span.SetName(e.SpanName())
		span.SetAttributes(e.Attributes()...)
		span.SetAttributes(hookSpanAttributes(record)...)
		span.SetAttributes(toolPolicySpanAttributes(record)...)
		span.SetAttributes(accessPolicySpanAttributes(record)...)
		if record.Status != usageledger.StatusOK {
			span.SetStatus(codes.Error, "")
		}
	}
	span.End(trace.WithTimestamp(record.FinishedAt))
}

// nonTokenUsage reports observed meters the record cannot represent: units
// without a ledger field and separately attributed meters such as Realtime
// input transcription (billed to the transcription model, while a record
// carries one model). Units the ledger holds (usageledger.HeldUnit: audio,
// voice-session and video milliseconds, generated images, modality splits)
// are representable and do not make a record partial.
func nonTokenUsage(counters map[string]int64) bool {
	for key := range counters {
		if strings.HasPrefix(key, "transcription_") {
			return true
		}
		if (strings.HasSuffix(key, "_milliseconds") || strings.HasSuffix(key, "_images")) && !usageledger.HeldUnit(key) {
			return true
		}
	}
	return false
}

// normalizeExclusiveInput converts native Messages-format counters, whose
// input_tokens excludes cache reads and cache writes, to the ledger
// vocabulary: input_tokens is total input (fresh + cache read + cache write)
// and uncached_input_tokens the fresh part. Counters an adapter already
// normalized (uncached_input_tokens present) are left alone. A missing cache
// counter adds nothing; it is never reported as zero.
func normalizeExclusiveInput(counters map[string]int64) {
	if _, normalized := counters["uncached_input_tokens"]; normalized {
		return
	}
	input, ok := counters["input_tokens"]
	if !ok {
		return
	}
	total := input
	for _, key := range []string{"cached_tokens", "cache_write_tokens"} {
		if n, known := counters[key]; known {
			if n < 0 || total > math.MaxInt64-n {
				delete(counters, "input_tokens")
				return
			}
			total += n
		}
	}
	counters["uncached_input_tokens"] = input
	counters["input_tokens"] = total
}

// ModelPrices returns the tenant's valid model-price resources. Invalid stored
// specs are skipped: an unreadable price never becomes a guessed price.
func (h *ConnectedHandler) ModelPrices(ctx context.Context, tenant string) ([]usageledger.Price, error) {
	return cachedKind(ctx, h, &h.priceCache, tenant, usageledger.PriceKind, h.loadModelPrices)
}

func (h *ConnectedHandler) loadModelPrices(ctx context.Context, tenant string) ([]usageledger.Price, error) {
	if h.Store == nil {
		return nil, fmt.Errorf("price store unavailable")
	}
	records, err := h.Store.List(ctx, tenant, usageledger.PriceKind)
	if err != nil {
		return nil, err
	}
	prices := make([]usageledger.Price, 0, len(records))
	for _, record := range records {
		if price, err := usageledger.DecodePrice(record.ID, record.Spec); err == nil {
			prices = append(prices, price)
		}
	}
	return prices, nil
}

// settledCost reads the money a quota settlement charged for the attempt. It
// is a read of durable state: it never settles, retries or changes the quota
// outcome. More than one distinct monetary meter is ambiguous and ignored.
// budgetsDrawn lists the tenant budgets a dispatched attempt drew from. An
// attempt that was denied or released before dispatch (hook denial, grant
// denial) drew nothing and reports none. A cache hit claims and settles its
// lease (one request, money at zero), so it lists the budgets it counted in.
func (h *QuotaHost) loadAttempts(ctx context.Context, tenant string, attempts []string) map[string]quotaplex.AttemptInfo {
	if h == nil || len(attempts) == 0 {
		return nil
	}
	value, ok := h.tenants[tenant]
	if !ok || value.engine == nil {
		return nil
	}
	loaded, err := value.engine.GetAttempts(ctx, tenant, attempts)
	if err != nil {
		return nil
	}
	return loaded
}

func budgetsDrawnFromInfo(info quotaplex.AttemptInfo) []string {
	switch info.Decision.State {
	case "settled", "dispatching", "unknown":
	default:
		return nil
	}
	seen := map[string]bool{}
	var ids []string
	for _, b := range info.Plan.Budgets {
		if b.BudgetID != "" && b.BudgetID != quotaplex.OrganizationBudgetID && !strings.HasPrefix(b.BudgetID, "delegation/") && !seen[b.BudgetID] {
			seen[b.BudgetID] = true
			ids = append(ids, b.BudgetID)
		}
	}
	sort.Strings(ids)
	return ids
}

func budgetsDrawnFromAttempts(attempts []string, loaded map[string]quotaplex.AttemptInfo) []string {
	if len(loaded) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var ids []string
	for _, attempt := range attempts {
		info, ok := loaded[attempt]
		if !ok {
			continue
		}
		for _, id := range budgetsDrawnFromInfo(info) {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	sort.Strings(ids)
	return ids
}

func (h *QuotaHost) budgetsDrawn(ctx context.Context, tenant, attempt string) []string {
	loaded := h.loadAttempts(ctx, tenant, []string{attempt})
	return budgetsDrawnFromAttempts([]string{attempt}, loaded)
}

func (h *QuotaHost) budgetsDrawnAll(ctx context.Context, tenant string, attempts []string) []string {
	loaded := h.loadAttempts(ctx, tenant, attempts)
	return budgetsDrawnFromAttempts(attempts, loaded)
}

func settledCostFromInfo(info quotaplex.AttemptInfo) (usageledger.Cost, bool) {
	if info.Decision.State != "settled" || info.Unpriced || len(info.Plan.Prices) == 0 {
		return usageledger.Cost{}, false
	}
	var found *usageledger.Cost
	for meterID, quantity := range info.Actual {
		meter, known := info.Plan.Meters[meterID]
		if !known || meter.Unit != "money" || quantity < 0 {
			continue
		}
		cost := usageledger.Cost{Basis: usageledger.BasisSettled, Currency: meter.Currency, Amount: strconv.FormatInt(quantity, 10), Scale: meter.Scale}
		if info.Plan.Discount != nil {
			if grossQty, gok := info.GrossActual[meterID]; gok && grossQty >= quantity {
				cost.GrossAmount = strconv.FormatInt(grossQty, 10)
				cost.DiscountBasisPoints = info.Plan.Discount.PercentBasisPoints
				cost.DiscountID = info.Plan.Discount.ID
			}
		}
		if found != nil && *found != cost {
			return usageledger.Cost{}, false
		}
		found = &cost
	}
	if found == nil || found.Validate() != nil {
		return usageledger.Cost{}, false
	}
	return *found, true
}

func settledCostFromAttempts(attempts []string, loaded map[string]quotaplex.AttemptInfo) (cost usageledger.Cost, settledTurns int, ok bool, unsettled bool) {
	if len(attempts) == 0 {
		return usageledger.Cost{}, 0, false, false
	}
	if len(loaded) == 0 {
		return usageledger.Cost{}, 0, false, true
	}
	var currency string
	var scale uint8
	total := new(big.Int)
	grossTotal := new(big.Int)
	haveCost := false
	hasDiscount := false
	missingMoney := false
	var commonDiscountID string
	var commonDiscountBPS int64
	discountConsistent := true
	sawDiscountCheck := false
	for _, attempt := range attempts {
		info, found := loaded[attempt]
		if !found {
			unsettled = true
			continue
		}
		switch info.Decision.State {
		case "denied", "admitted", "aborted":
			continue
		case "settled":
			settledTurns++
			c, hasMoney := settledCostFromInfo(info)
			if !hasMoney {
				missingMoney = true
				continue
			}
			amt, valid := new(big.Int).SetString(c.Amount, 10)
			if !valid {
				unsettled = true
				continue
			}
			grossAmt := amt
			if c.GrossAmount != "" {
				parsedGross, gok := new(big.Int).SetString(c.GrossAmount, 10)
				if !gok {
					unsettled = true
					continue
				}
				grossAmt = parsedGross
				hasDiscount = true
			}
			if !sawDiscountCheck {
				commonDiscountID, commonDiscountBPS = c.DiscountID, c.DiscountBasisPoints
				sawDiscountCheck = true
			} else if c.DiscountID != commonDiscountID || c.DiscountBasisPoints != commonDiscountBPS {
				discountConsistent = false
			}
			if !haveCost {
				currency, scale, haveCost = c.Currency, c.Scale, true
			} else if c.Currency != currency || c.Scale != scale {
				unsettled = true
				continue
			}
			total.Add(total, amt)
			grossTotal.Add(grossTotal, grossAmt)
		default:
			unsettled = true
		}
	}
	if unsettled || (missingMoney && haveCost) {
		return usageledger.Cost{}, settledTurns, false, true
	}
	if !haveCost || missingMoney {
		return usageledger.Cost{}, settledTurns, false, false
	}
	out := usageledger.Cost{Basis: usageledger.BasisSettled, Currency: currency, Amount: total.String(), Scale: scale}
	if hasDiscount {
		out.GrossAmount = grossTotal.String()
		if discountConsistent && commonDiscountID != "" {
			out.DiscountID = commonDiscountID
			out.DiscountBasisPoints = commonDiscountBPS
		}
	}
	if out.Validate() != nil {
		return usageledger.Cost{}, settledTurns, false, true
	}
	return out, settledTurns, true, false
}

func settledFinOpsDetailsFromAttempts(attempts []string, loaded map[string]quotaplex.AttemptInfo, currency string, scale uint8) (grossUSD, discountID, discountPct string, hasGross bool) {
	if len(loaded) == 0 {
		return "", "", "", false
	}
	grossTotal := new(big.Int)
	haveGross := false
	discConsistent := true
	seenSettled := 0
	for _, attempt := range attempts {
		info, found := loaded[attempt]
		if !found || info.Decision.State != "settled" {
			continue
		}
		seenSettled++
		amt, ok := settledAttemptGrossAmount(info, currency, scale)
		if !ok {
			return "", "", "", false
		}
		grossTotal.Add(grossTotal, amt)
		haveGross = true
		discConsistent, discountID, discountPct = mergeAttemptDiscount(seenSettled == 1, discConsistent, discountID, discountPct, info.Plan)
	}
	if !haveGross {
		return "", "", "", false
	}
	grossStr, ok := usageledger.DecimalString(grossTotal.String(), scale)
	if !ok {
		return "", "", "", false
	}
	if !discConsistent {
		discountID, discountPct = "", ""
	}
	return grossStr, discountID, discountPct, true
}

func (h *QuotaHost) settledCostAll(ctx context.Context, tenant string, attempts []string) (cost usageledger.Cost, settledTurns int, ok bool, unsettled bool) {
	if len(attempts) == 0 {
		return usageledger.Cost{}, 0, false, false
	}
	value, exists := h.tenants[tenant]
	if !exists || value.engine == nil {
		return usageledger.Cost{}, 0, false, true
	}
	loaded := h.loadAttempts(ctx, tenant, attempts)
	return settledCostFromAttempts(attempts, loaded)
}

// usageWriter records the status and completion of the native response
// without altering it. It forwards flushing, hijacking and unwrapping.
type usageWriter struct {
	http.ResponseWriter
	mu          sync.Mutex
	status      int
	wrote       bool
	writeFailed bool
	hijacked    bool
	// firstWrite is when the first response bytes were written (time to
	// first chunk for a streamed exchange).
	firstWrite time.Time
}

func (w *usageWriter) firstWriteAt() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.firstWrite
}

func (w *usageWriter) WriteHeader(status int) {
	w.mu.Lock()
	if w.status == 0 && status >= 200 {
		w.status = status
	}
	w.mu.Unlock()
	w.ResponseWriter.WriteHeader(status)
}

func (w *usageWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.wrote = true
	if w.firstWrite.IsZero() && len(p) > 0 {
		w.firstWrite = time.Now().UTC()
	}
	w.mu.Unlock()
	n, err := w.ResponseWriter.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		w.mu.Lock()
		w.writeFailed = true
		w.mu.Unlock()
	}
	return n, err
}

func (w *usageWriter) Flush() { _ = w.FlushError() }

func (w *usageWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		w.mu.Lock()
		w.writeFailed = true
		w.mu.Unlock()
	}
	return err
}

func (w *usageWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("response does not support hijacking")
	}
	conn, rw, err := hijacker.Hijack()
	if err == nil {
		w.mu.Lock()
		w.hijacked = true
		w.mu.Unlock()
	}
	return conn, rw, err
}

func (w *usageWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *usageWriter) state() (status int, writeFailed, hijacked bool, contentType string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status, w.writeFailed, w.hijacked, w.ResponseWriter.Header().Get("Content-Type")
}

// principalDisplay is the human label stored beside the canonical principal
// ID: the verified email, else the display name, else the subject.
func principalDisplay(identity *models.WIFIdentity) string {
	for _, v := range []string{identity.Email, identity.DisplayName, identity.Subject} {
		if d := boundedDisplay(v); d != "" {
			return d
		}
	}
	return ""
}

// boundedDisplay keeps a display value only when it is short printable text.
func boundedDisplay(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 256 || !utf8.ValidString(v) {
		return ""
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return v
}
