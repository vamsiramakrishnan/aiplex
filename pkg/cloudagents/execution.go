package cloudagents

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

const (
	A2AOperationSend          = "send"
	A2AOperationSendSubscribe = "send-subscribe"
	A2AOperationGet           = "get"
	A2AOperationCancel        = "cancel"
	A2AOperationCard          = "card"
)

var a2aResourcePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,511}$`)

// ExecutionRequest is a private snapshot after native request validation and
// authorization, before credential acquisition. It describes the managed HTTP
// exchange, never the opaque agent's internal model/tool work.
type ExecutionRequest struct {
	Context                contracts.RequestContext
	Connection             Connection
	Invocation             Invocation
	Method, Path, RawQuery string
	Body                   []byte
	Headers                http.Header
	Streaming              bool
}

// IsStreamingOperation reports whether operation on provider expects a
// streaming response (such as A2A "send-subscribe").
func IsStreamingOperation(provider Provider, operation string) bool {
	switch provider {
	case ProviderA2A:
		return operation == A2AOperationSendSubscribe
	case GoogleRuntime:
		return operation == "stream-query"
	case GeminiEnterprise:
		return operation == "stream-assist"
	default:
		return strings.Contains(strings.ToLower(operation), "stream")
	}
}

// A2AOperations returns the ordered list of supported ProviderA2A operations.
func A2AOperations() []string {
	return []string{
		A2AOperationSend,
		A2AOperationSendSubscribe,
		A2AOperationGet,
		A2AOperationCancel,
		A2AOperationCard,
	}
}

// A2AExpectedRPCMethod returns the JSON-RPC 2.0 method required for an A2A
// invocation operation ("send", "send-subscribe", "get", or "cancel").
func A2AExpectedRPCMethod(operation string) (string, bool) {
	switch operation {
	case A2AOperationSend:
		return a2aprotocol.MethodTasksSend, true
	case A2AOperationSendSubscribe:
		return a2aprotocol.MethodTasksSendSubscribe, true
	case A2AOperationGet:
		return a2aprotocol.MethodTasksGet, true
	case A2AOperationCancel:
		return a2aprotocol.MethodTasksCancel, true
	default:
		return "", false
	}
}

// A2ATargetURL constructs the HTTP method, canonical target URL, and streaming
// classification for an A2A operation against endpoint. Loopback HTTP is
// accepted here for local callers; connection validation enforces allowLoopback.
func A2ATargetURL(endpoint, operation string) (method, targetURL string, streaming bool, err error) {
	return A2ATargetURLWith(endpoint, operation, true)
}

// A2ATargetURLWith is A2ATargetURL with explicit allowLoopback enforcement.
func A2ATargetURLWith(endpoint, operation string, allowLoopback bool) (method, targetURL string, streaming bool, err error) {
	if err := validateA2AEndpoint(endpoint, allowLoopback); err != nil {
		return "", "", false, err
	}
	u, _ := url.Parse(endpoint)
	base := strings.TrimSuffix(endpoint, "/")
	rpcTarget := base
	if u.Path == "" || u.Path == "/" {
		rpcTarget = u.Scheme + "://" + u.Host + "/"
	}
	switch operation {
	case A2AOperationSend:
		return http.MethodPost, rpcTarget, false, nil
	case A2AOperationSendSubscribe:
		return http.MethodPost, rpcTarget, true, nil
	case A2AOperationGet, A2AOperationCancel:
		return http.MethodPost, rpcTarget, false, nil
	case A2AOperationCard:
		return http.MethodGet, base + "/.well-known/agent.json", false, nil
	default:
		return "", "", false, fmt.Errorf("unsupported A2A agent operation %q", operation)
	}
}

func validateA2AEndpoint(raw string, allowLoopback bool) error {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "\\\x00\r\n?#") || strings.TrimSpace(raw) != raw {
		return fmt.Errorf("A2A endpoint must be a canonical HTTPS URL without query, fragment, or userinfo")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return fmt.Errorf("A2A endpoint must be a canonical HTTPS URL without query, fragment, or userinfo")
	}
	if !strings.HasPrefix(raw, "https://") && !(allowLoopback && strings.HasPrefix(raw, "http://")) {
		return fmt.Errorf("A2A endpoint must use canonical https (or loopback http when allow_loopback is enabled)")
	}
	if strings.Contains(u.Hostname(), "%") {
		return fmt.Errorf("A2A endpoint does not support scoped IPv6 hosts")
	}
	if ip, ipErr := netip.ParseAddr(u.Hostname()); ipErr == nil {
		ip = ip.Unmap()
		if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return fmt.Errorf("A2A endpoint IP literal is disallowed")
		}
		for _, blocked := range []string{"169.254.0.0/16", "100.100.100.200/32", "168.63.129.16/32", "fd00:ec2::254/128", "fd20:ce::254/128"} {
			if netip.MustParsePrefix(blocked).Contains(ip) {
				return fmt.Errorf("A2A endpoint metadata or reserved IP is disallowed")
			}
		}
	}
	origin := u.Scheme + "://" + u.Host
	if _, err := endpointpolicy.New(endpointpolicy.Config{AllowedOrigins: []string{origin}, AllowLoopback: allowLoopback}); err != nil {
		return err
	}
	if strings.Contains(u.EscapedPath(), "%") {
		return fmt.Errorf("A2A endpoint path must not contain percent-encoded escapes")
	}
	if u.Path != "" && u.Path != "/" {
		if strings.Contains(u.Path, "//") || path.Clean(u.Path) != u.Path {
			return fmt.Errorf("A2A endpoint path is not canonical")
		}
	}
	return nil
}

func validA2AResource(resourceID string) bool {
	if !a2aResourcePattern.MatchString(resourceID) {
		return false
	}
	if strings.Contains(resourceID, "..") || strings.Contains(resourceID, "//") || strings.Contains(resourceID, "://") || strings.HasSuffix(resourceID, "/") {
		return false
	}
	for _, seg := range strings.Split(resourceID, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// a2aRequest returns the JSON-RPC request of an A2A call. The card and the calls of
// other providers have none. The message methods are accepted only when messages is
// set (WithA2AMessageMethods).
func a2aRequest(provider Provider, in Invocation, messages bool) (a2aprotocol.Request, error) {
	method, ok := A2AExpectedRPCMethod(in.Operation)
	if provider != ProviderA2A || !ok {
		return a2aprotocol.Request{}, nil
	}
	parse := a2aprotocol.ParseRequest
	if messages {
		parse = a2aprotocol.ParseGatewayRequest
	}
	request, err := parse(in.Payload)
	if err == nil && request.Method != method && !(messages && a2aMessageMatches(in.Operation, request.Method)) {
		err = fmt.Errorf("A2A payload method %q does not match operation %q", request.Method, in.Operation)
	}
	if err != nil {
		return a2aprotocol.Request{}, &execution.StatusError{Status: http.StatusBadRequest, Code: "INVALID_INVOCATION", Message: err.Error()}
	}
	return request, nil
}

// a2aMessageMatches reports whether an A2A 0.3 message method belongs to
// operation. No message method belongs to get or cancel.
func a2aMessageMatches(operation, method string) bool {
	switch operation {
	case A2AOperationSend:
		return method == a2aprotocol.MethodMessageSend
	case A2AOperationSendSubscribe:
		return method == a2aprotocol.MethodMessageStream
	}
	return false
}

func buildA2AInvocation(c Connection, in Invocation, allowLoopback bool) (method, targetURL string, payload []byte, defaultAccept string, err error) {
	method, targetURL, streaming, err := A2ATargetURLWith(c.Endpoint, in.Operation, allowLoopback)
	if err != nil {
		return "", "", nil, "", err
	}
	if in.Operation == A2AOperationCard {
		if len(bytes.TrimSpace(in.Payload)) > 0 {
			return "", "", nil, "", fmt.Errorf("A2A card discovery does not accept a request payload")
		}
		return method, targetURL, nil, "application/json", nil
	}
	accept := "application/json"
	if streaming {
		accept = "text/event-stream"
	}
	return method, targetURL, in.Payload, accept, nil
}

type ExecutionPreparer interface {
	Prepare(context.Context, ExecutionRequest) (execution.Lease, error)
}
type ExecutionPreparerFunc func(context.Context, ExecutionRequest) (execution.Lease, error)

func (f ExecutionPreparerFunc) Prepare(ctx context.Context, in ExecutionRequest) (execution.Lease, error) {
	return f(ctx, in)
}
func WithExecutionPreparer(prepare ExecutionPreparer) Option {
	return func(v *Invoker) { v.execution = prepare }
}
func cloneExecutionContext(in contracts.RequestContext) contracts.RequestContext {
	if in.MembershipSnapshotRef != nil {
		ref := *in.MembershipSnapshotRef
		in.MembershipSnapshotRef = &ref
	}
	return in
}
func executionDurabilityContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

type agentExecution struct {
	ctx               context.Context
	lease             execution.Lease
	claimed, finished bool
	status            int
}

func (r *agentExecution) finish(complete bool, cause error) error {
	if r == nil || r.finished {
		return nil
	}
	r.finished = true
	ctx, cancel := executionDurabilityContext(r.ctx)
	defer cancel()
	if !r.claimed {
		return r.lease.Abort(ctx)
	}
	rejected := execution.RejectedBeforeProcessing(r.status)
	if rejected {
		// Upstream refused the request before processing (400/401/403/404/429):
		// settle with Rejected: true and zero consumption rather than billing
		// agent_calls or leaving the lease in unknown if the caller stops
		// reading a large error body early.
		return r.lease.Finish(ctx, execution.Result{
			StatusCode:       r.status,
			ResponseComplete: true,
			Rejected:         true,
			Err:              cause,
		})
	}
	if complete {
		if e := r.lease.Observe(ctx, execution.Observation{Source: "upstream", Counters: map[string]int64{"requests": 1}, Cumulative: true, Terminal: true}); e != nil {
			return errors.Join(e, r.lease.Finish(ctx, execution.Result{StatusCode: r.status, ResponseComplete: true, Err: e}))
		}
	}
	var failure *execution.UpstreamError
	notSent := errors.As(cause, &failure) && failure.NotSent
	return r.lease.Finish(ctx, execution.Result{
		StatusCode: r.status, NotSent: notSent, ResponseComplete: complete, Terminal: complete,
		CallerGone: execution.CallerGone(r.ctx), Err: cause,
	})
}

// abandon settles an invocation that failed. A settlement that fails too is for
// the lease to report: its error must not replace the reason the caller gets.
func (r *agentExecution) abandon(cause error) { _ = r.finish(false, cause) }
func (r *agentExecution) resource(id string) error {
	if r == nil {
		return nil
	}
	ctx, cancel := executionDurabilityContext(r.ctx)
	defer cancel()
	return r.lease.Resource(ctx, execution.Resource{Kind: "agent-session", ID: id})
}

// acknowledgedAgentBody retains one final byte until a clean HTTP EOF has been
// acknowledged. Earlier native bytes stream unchanged, including AWS event
// streams. EOF is HTTP-RPC finality only, not internal agent-job finality.
type acknowledgedAgentBody struct {
	mu               sync.Mutex
	source           io.ReadCloser
	run              *agentExecution
	pending          []byte
	buffer           [32 * 1024]byte
	complete, closed bool
	failed           error
	read, expected   int64
	closeOnce        sync.Once
	closeErr         error
}

func (b *acknowledgedAgentBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	if b.failed != nil {
		return 0, b.failed
	}
	if b.closed {
		return 0, io.ErrClosedPipe
	}
	for {
		available := len(b.pending)
		if !b.complete {
			available--
		}
		if available > 0 {
			if available > len(p) {
				available = len(p)
			}
			n := copy(p, b.pending[:available])
			b.pending = b.pending[n:]
			return n, nil
		}
		if b.complete {
			return 0, io.EOF
		}
		n, e := b.source.Read(b.buffer[:])
		if n > 0 {
			b.pending = append(b.pending, b.buffer[:n]...)
			b.read += int64(n)
		}
		if e == nil {
			if n == 0 {
				return 0, nil
			}
			continue
		}
		if e != io.EOF {
			return 0, b.fail(e)
		}
		if b.expected >= 0 && b.read != b.expected {
			return 0, b.fail(io.ErrUnexpectedEOF)
		}
		if e = b.run.ctx.Err(); e != nil {
			return 0, b.fail(e)
		}
		// A failed settlement withholds a result, not the agent's own error.
		if e = b.run.finish(true, nil); e != nil && b.run.status < http.StatusBadRequest {
			b.failed, b.pending = e, nil
			return 0, e
		}
		b.complete = true
	}
}

func (b *acknowledgedAgentBody) fail(err error) error {
	b.run.abandon(err)
	b.failed, b.pending = err, nil
	return err
}
func (b *acknowledgedAgentBody) Close() error {
	// Closing the native body must also unblock an outstanding read.
	b.closeOnce.Do(func() { b.closeErr = b.source.Close() })
	closeErr := b.closeErr
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return closeErr
	}
	b.closed = true
	if !b.complete && b.failed == nil {
		if execution.RejectedBeforeProcessing(b.run.status) {
			b.run.abandon(nil)
			return closeErr
		}
		_ = b.fail(io.ErrUnexpectedEOF)
	}
	return errors.Join(closeErr, b.failed)
}
