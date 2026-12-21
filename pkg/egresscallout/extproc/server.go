package extproc

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Server implements Envoy's ExternalProcessor v3 bidirectional streaming gRPC
// service on top of AIPlex egress callouts.
type Server struct {
	extprocv3.UnimplementedExternalProcessorServer
	client Client
	cfg    Config
}

// NewServer constructs an Envoy ext_proc Server after validating cfg.
func NewServer(client Client, cfg Config) (*Server, error) {
	if client == nil {
		return nil, fmt.Errorf("extproc client is required")
	}
	norm, err := cfg.validateAndNormalize()
	if err != nil {
		return nil, err
	}
	return &Server{
		client: client,
		cfg:    norm,
	}, nil
}

// Process handles a single Envoy HTTP request/response ext_proc stream.
func (s *Server) Process(stream extprocv3.ExternalProcessor_ProcessServer) error {
	ctx := stream.Context()
	state := &streamState{
		cfg:    s.cfg,
		client: s.client,
	}
	defer state.cleanup(ctx)

	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		resp, done, handleErr := state.handleMessage(ctx, req)
		if handleErr != nil {
			return handleErr
		}
		if resp != nil {
			if err := stream.Send(resp); err != nil {
				return err
			}
			if state.pendingAllowSent {
				state.allowSent = true
				state.pendingAllowSent = false
			}
		}
		if done {
			return nil
		}
	}
}

type streamState struct {
	cfg                    Config
	client                 Client
	exempt                 bool
	caller                 CallerIdentity
	host                   string
	path                   string
	method                 string
	wireFormat             string
	stripProcessAssertion  bool
	reqBody                []byte
	reqStart               time.Time
	evaluated              bool
	pendingAllowSent       bool
	allowSent              bool
	reservationID          string
	respStatus             int
	sawUpstreamServiceTime bool
	isSSE                  bool
	sseCompressed          bool
	sseAcc                 *egresscallout.SSEUsageAccumulator
	unaryBuf               []byte
	unaryOverflow          bool
	contentEncoding        string
	settled                bool
}

func (st *streamState) handleMessage(ctx context.Context, req *extprocv3.ProcessingRequest) (*extprocv3.ProcessingResponse, bool, error) {
	switch part := req.GetRequest().(type) {
	case *extprocv3.ProcessingRequest_RequestHeaders:
		return st.handleRequestHeaders(ctx, req.GetMetadataContext(), part.RequestHeaders)
	case *extprocv3.ProcessingRequest_RequestBody:
		return st.handleRequestBody(ctx, part.RequestBody)
	case *extprocv3.ProcessingRequest_ResponseHeaders:
		return st.handleResponseHeaders(ctx, part.ResponseHeaders)
	case *extprocv3.ProcessingRequest_ResponseBody:
		return st.handleResponseBody(ctx, part.ResponseBody)
	case *extprocv3.ProcessingRequest_RequestTrailers:
		if st.requiresBAICCheck() && !st.evaluated {
			return immediateProcessingResponse(st.buildImmediateError(http.StatusBadRequest, "INVALID_REQUEST", "Business AI Code request ended before evaluation")), true, nil
		}
		return &extprocv3.ProcessingResponse{
			Response: &extprocv3.ProcessingResponse_RequestTrailers{
				RequestTrailers: &extprocv3.TrailersResponse{},
			},
		}, false, nil
	case *extprocv3.ProcessingRequest_ResponseTrailers:
		return &extprocv3.ProcessingResponse{
			Response: &extprocv3.ProcessingResponse_ResponseTrailers{
				ResponseTrailers: &extprocv3.TrailersResponse{},
			},
		}, false, nil
	default:
		return nil, false, status.Errorf(codes.InvalidArgument, "unexpected ext_proc message %T", req.GetRequest())
	}
}

func (st *streamState) handleRequestHeaders(ctx context.Context, meta *corev3.Metadata, rh *extprocv3.HttpHeaders) (*extprocv3.ProcessingResponse, bool, error) {
	if st.evaluated {
		return nil, false, status.Error(codes.FailedPrecondition, "duplicate request headers after evaluation")
	}
	headers := rh.GetHeaders().GetHeaders()
	var assertions int
	var assertion string
	for _, hdr := range headers {
		if strings.EqualFold(hdr.GetKey(), egresscallout.ProcessAssertionHeader) {
			assertions++
			assertion = sanitizeHeaderValue(headerValueString(hdr), egresscallout.MaxProcessAssertionBytes)
		}
	}
	st.stripProcessAssertion = assertions != 0
	rawHost, rawPath, method := extractRequestMeta(headers)
	normHost, hostErr := NormalizeHost(rawHost)
	if hostErr == nil && st.cfg.isExemptAuthHost(normHost) {
		st.exempt = true
		if st.stripProcessAssertion {
			return emptyRequestHeadersResponse(st.requestStripResponse("")), false, nil
		}
		return emptyRequestHeadersResponse(nil), false, nil
	}

	caller, denyErr := ExtractVerifiedCaller(meta, headers, st.cfg)
	if denyErr != nil {
		wf, _ := ResolveWireFormat(rawHost, rawPath, st.cfg.HostWireOverrides)
		st.wireFormat = wf
		return immediateProcessingResponse(st.buildImmediateError(denyErr.HTTPStatus, denyErr.Code, denyErr.Message)), true, nil
	}
	if hostErr != nil {
		return immediateProcessingResponse(st.buildImmediateError(http.StatusBadRequest, "INVALID_REQUEST", "invalid or missing destination host")), true, nil
	}
	wf, ok := ResolveWireFormat(normHost, rawPath, st.cfg.HostWireOverrides)
	if !ok {
		return immediateProcessingResponse(st.buildImmediateError(http.StatusForbidden, "EGRESS_HOST_UNMANAGED", fmt.Sprintf("destination host %q is not managed", normHost))), true, nil
	}
	if !validPathPrefix(rawPath) || !egresscallout.ValidMethod(method) {
		return immediateProcessingResponse(st.buildImmediateError(http.StatusBadRequest, "INVALID_REQUEST", "invalid request path or method")), true, nil
	}

	st.caller = caller
	if assertions == 1 {
		st.caller.ProcessAssertion = assertion
	}
	st.host = normHost
	st.path = rawPath
	st.method = method
	st.wireFormat = wf
	st.reqStart = st.cfg.now()

	if rh.GetEndOfStream() {
		common, imm := st.evaluateAndDecide(ctx)
		if imm != nil {
			return immediateProcessingResponse(imm), true, nil
		}
		if common.GetBodyMutation() != nil {
			common.Status = extprocv3.CommonResponse_CONTINUE_AND_REPLACE
		}
		st.pendingAllowSent = true
		return emptyRequestHeadersResponse(common), false, nil
	}
	return emptyRequestHeadersResponse(st.requestStripResponse(st.cfg.IdentityHeader)), false, nil
}

func (st *streamState) requestStripResponse(identityHeader string) *extprocv3.CommonResponse {
	var headers []string
	if identityHeader != "" {
		headers = append(headers, identityHeader)
	}
	if st.stripProcessAssertion {
		headers = append(headers, strings.ToLower(egresscallout.ProcessAssertionHeader))
	}
	response := &extprocv3.CommonResponse{Status: extprocv3.CommonResponse_CONTINUE}
	if len(headers) != 0 {
		response.HeaderMutation = &extprocv3.HeaderMutation{RemoveHeaders: headers}
	}
	return response
}

func (st *streamState) requiresBAICCheck() bool {
	return st.cfg.RequireBAICTokenBudget && (st.wireFormat == egresscallout.WireBusinessAICode || st.wireFormat == egresscallout.WireAntigravityWeb)
}

func (st *streamState) handleRequestBody(ctx context.Context, rb *extprocv3.HttpBody) (*extprocv3.ProcessingResponse, bool, error) {
	if st.exempt || st.evaluated {
		return emptyRequestBodyResponse(nil), false, nil
	}
	// A CONTINUE before end of stream would release the request upstream
	// without admission: with request_body_mode BUFFERED, end_of_stream is
	// false only when request trailers follow, and request_trailer_mode SKIP
	// never delivers them, so evaluation would never run.
	if !rb.GetEndOfStream() {
		message := "request body must be buffered and end without trailers"
		if st.requiresBAICCheck() {
			message = "Business AI Code token budgets require a buffered request without trailers"
		}
		return immediateProcessingResponse(st.buildImmediateError(http.StatusBadRequest, "INVALID_REQUEST", message)), true, nil
	}
	chunk := rb.GetBody()
	if len(st.reqBody)+len(chunk) > st.cfg.MaxRequestBodyBytes {
		st.reqBody = nil
		imm := st.buildImmediateError(http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "request body exceeds maximum allowed size")
		return immediateProcessingResponse(imm), true, nil
	}
	if len(chunk) > 0 {
		st.reqBody = append(st.reqBody, chunk...)
	}
	common, imm := st.evaluateAndDecide(ctx)
	if imm != nil {
		return immediateProcessingResponse(imm), true, nil
	}
	st.pendingAllowSent = true
	return emptyRequestBodyResponse(common), false, nil
}

func (st *streamState) evaluateAndDecide(ctx context.Context) (*extprocv3.CommonResponse, *extprocv3.ImmediateResponse) {
	st.evaluated = true
	trimmed := bytes.TrimSpace(st.reqBody)
	st.reqBody = nil

	destPath, query, hasQuery := strings.Cut(st.path, "?")
	if st.caller.ProcessAssertion != "" && hasQuery {
		digest := sha256.Sum256([]byte(query))
		st.caller.ProcessQueryDigest = hex.EncodeToString(digest[:])
	}
	evalReq := egresscallout.EvaluateRequest{
		ProxyID:         st.cfg.ProxyID,
		DestinationHost: st.host,
		DestinationPath: destPath,
		Method:          st.method,
		WireFormat:      st.wireFormat,
		AccessPointID:   st.cfg.AccessPointID,
		Body:            trimmed,
	}
	if st.requiresBAICCheck() {
		// Use the same parser as the API. Only recognized control operations
		// (including fetchConfig) may proceed without a token reservation.
		target, err := egresscallout.ExtractTarget(evalReq)
		if err != nil {
			return nil, st.buildImmediateError(http.StatusBadRequest, "INVALID_REQUEST", "invalid Business AI Code request")
		}
		evalReq.RequireBAICTokenBudget = target.IsBAICGeneration()
	} else if len(trimmed) > 0 && !json.Valid(trimmed) {
		return nil, st.buildImmediateError(http.StatusBadRequest, "INVALID_REQUEST", "request body must be valid JSON")
	}
	evalCtx, cancel := context.WithTimeout(ctx, st.cfg.EvaluateTimeout)
	defer cancel()

	caller := st.caller
	st.caller.ProcessAssertion = ""
	st.caller.ProcessQueryDigest = ""
	resp, err := st.client.Evaluate(evalCtx, caller, evalReq)
	if err != nil || resp.Decision != egresscallout.DecisionAllow {
		return nil, st.buildEvaluateDenyResponse(resp, err)
	}
	if resp.ReservationID == "" {
		return nil, st.buildImmediateError(http.StatusServiceUnavailable, "EGRESS_CALLOUT_UNAVAILABLE", "egress evaluation returned no reservation")
	}
	st.reservationID = resp.ReservationID
	if evalReq.RequireBAICTokenBudget && !resp.BAICTokenBudget {
		// An older peer may have ignored the requirement. Leave the allow
		// unsent so cleanup aborts this reservation before dispatch.
		return nil, st.buildImmediateError(http.StatusForbidden, "BAIC_TOKEN_BUDGET_REQUIRED", "AIPlex did not confirm a per-principal Business AI Code USD token budget")
	}

	common := st.requestStripResponse(st.cfg.IdentityHeader)
	if st.cfg.AllowRequestTransform && len(bytes.TrimSpace(resp.TransformedBody)) > 0 {
		common.BodyMutation = &extprocv3.BodyMutation{
			Mutation: &extprocv3.BodyMutation_Body{
				Body: bytes.TrimSpace(resp.TransformedBody),
			},
		}
	}
	return common, nil
}

func (st *streamState) handleResponseHeaders(ctx context.Context, rh *extprocv3.HttpHeaders) (*extprocv3.ProcessingResponse, bool, error) {
	if st.exempt || !st.evaluated {
		return emptyResponseHeadersResponse(), false, nil
	}
	statusCode, contentType, contentEncoding, sawUpstream := extractResponseMeta(rh.GetHeaders().GetHeaders())
	st.respStatus = statusCode
	st.contentEncoding = contentEncoding
	st.sawUpstreamServiceTime = sawUpstream
	if isSSEResponseHeader(contentType) {
		st.isSSE = true
		st.sseAcc = egresscallout.NewSSEUsageAccumulator(st.wireFormat)
		st.sseCompressed = contentEncoding != "" && contentEncoding != "identity"
	}
	if rh.GetEndOfStream() {
		st.settleEndOfStream(ctx)
	}
	return emptyResponseHeadersResponse(), false, nil
}

func (st *streamState) handleResponseBody(ctx context.Context, rb *extprocv3.HttpBody) (*extprocv3.ProcessingResponse, bool, error) {
	if st.exempt || !st.evaluated {
		return emptyResponseBodyResponse(), false, nil
	}
	chunk := rb.GetBody()
	if st.isSSE {
		if !st.sseCompressed && st.sseAcc != nil && len(chunk) > 0 {
			st.sseAcc.Feed(chunk)
		}
	} else if !st.unaryOverflow && len(chunk) > 0 {
		if len(st.unaryBuf)+len(chunk) <= st.cfg.MaxUnaryUsageBytes {
			st.unaryBuf = append(st.unaryBuf, chunk...)
		} else {
			st.unaryOverflow = true
			st.unaryBuf = nil
		}
	}
	if rb.GetEndOfStream() {
		st.settleEndOfStream(ctx)
	}
	return emptyResponseBodyResponse(), false, nil
}

func (st *streamState) settleEndOfStream(ctx context.Context) {
	if st.reservationID == "" || st.settled {
		return
	}
	if !st.sawUpstreamServiceTime && st.respStatus == http.StatusServiceUnavailable {
		st.abortPreDispatch(ctx)
		return
	}

	var usage *egresscallout.ObservedUsage
	if st.isSSE {
		if st.sseCompressed || st.sseAcc == nil {
			usage = &egresscallout.ObservedUsage{UsageUnknown: true}
		} else {
			usage, _ = st.sseAcc.Finish(true)
		}
	} else {
		usage = st.extractUnaryUsage()
	}
	st.unaryBuf = nil
	st.sseAcc = nil

	aborted := false
	httpStatus := st.respStatus
	if httpStatus < 100 || httpStatus > 599 {
		aborted = true
		httpStatus = 0
		if usage == nil {
			usage = &egresscallout.ObservedUsage{UsageUnknown: true}
		} else {
			usage.UsageUnknown = true
		}
	}

	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), st.cfg.SettleTimeout)
	defer cancel()
	_, err := st.client.Settle(settleCtx, st.caller, egresscallout.SettleRequest{
		ReservationID: st.reservationID,
		HTTPStatus:    httpStatus,
		Aborted:       aborted,
		LatencyMS:     st.latencyMS(),
		ObservedUsage: usage,
	})
	if err != nil {
		st.cfg.Logger.Warn("egress settle failed", "reservation_id", st.reservationID, "error", err)
	}
	st.settled = true
}

func (st *streamState) extractUnaryUsage() *egresscallout.ObservedUsage {
	if st.unaryOverflow {
		return &egresscallout.ObservedUsage{UsageUnknown: true}
	}
	raw := st.unaryBuf
	switch st.contentEncoding {
	case "", "identity":
	case "gzip", "x-gzip":
		decompressed, ok := decompressBoundedGzip(raw, 2*st.cfg.MaxUnaryUsageBytes)
		if !ok {
			return &egresscallout.ObservedUsage{UsageUnknown: true}
		}
		raw = decompressed
	default:
		return &egresscallout.ObservedUsage{UsageUnknown: true}
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return &egresscallout.ObservedUsage{UsageUnknown: true}
	}
	u, ok := egresscallout.ExtractUsageFromResponse(st.wireFormat, raw)
	if !ok || u == nil {
		return &egresscallout.ObservedUsage{UsageUnknown: true}
	}
	return u
}

func (st *streamState) abortPreDispatch(ctx context.Context) {
	if st.reservationID == "" || st.settled {
		return
	}
	st.unaryBuf = nil
	st.sseAcc = nil
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), st.cfg.SettleTimeout)
	defer cancel()

	if aborter, ok := st.client.(PreDispatchAborter); ok {
		if err := aborter.AbortPreDispatch(settleCtx, st.caller, st.reservationID); err != nil {
			st.cfg.Logger.Warn("egress pre-dispatch abort failed", "reservation_id", st.reservationID, "error", err)
		}
		st.settled = true
		return
	}
	httpStatus := st.respStatus
	if httpStatus < 100 || httpStatus > 599 {
		httpStatus = 0
	}
	_, err := st.client.Settle(settleCtx, st.caller, egresscallout.SettleRequest{
		ReservationID: st.reservationID,
		HTTPStatus:    httpStatus,
		Aborted:       true,
		LatencyMS:     st.latencyMS(),
		ObservedUsage: &egresscallout.ObservedUsage{UsageUnknown: true},
	})
	if err != nil {
		st.cfg.Logger.Warn("egress pre-dispatch abort settle failed", "reservation_id", st.reservationID, "error", err)
	}
	st.settled = true
}

func (st *streamState) cleanup(ctx context.Context) {
	if st.reservationID == "" || st.settled {
		return
	}
	if !st.allowSent || (!st.sawUpstreamServiceTime && st.respStatus == http.StatusServiceUnavailable) {
		st.abortPreDispatch(ctx)
		return
	}
	var usage *egresscallout.ObservedUsage
	if st.sseAcc != nil {
		usage, _ = st.sseAcc.Finish(false)
	} else {
		usage = &egresscallout.ObservedUsage{UsageUnknown: true}
	}
	st.unaryBuf = nil
	st.sseAcc = nil

	httpStatus := st.respStatus
	if httpStatus < 100 || httpStatus > 599 {
		httpStatus = 0
	}
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), st.cfg.SettleTimeout)
	defer cancel()
	_, err := st.client.Settle(settleCtx, st.caller, egresscallout.SettleRequest{
		ReservationID: st.reservationID,
		HTTPStatus:    httpStatus,
		Aborted:       true,
		LatencyMS:     st.latencyMS(),
		ObservedUsage: usage,
	})
	if err != nil {
		st.cfg.Logger.Warn("egress disconnect abort settle failed", "reservation_id", st.reservationID, "error", err)
	}
	st.settled = true
}

func (st *streamState) latencyMS() int64 {
	if st.reqStart.IsZero() {
		return 0
	}
	d := st.cfg.now().Sub(st.reqStart).Milliseconds()
	if d < 0 {
		return 0
	}
	return d
}

func (c Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

type headerPair struct {
	key   string
	value string
}

type quotaErrorMeta struct {
	TopUpURL    string
	BudgetID    string
	Remaining   string
	Reservation string
}

func (st *streamState) buildEvaluateDenyResponse(resp egresscallout.EvaluateResponse, err error) *extprocv3.ImmediateResponse {
	if err != nil {
		return st.buildEvaluateErrorResponse(err)
	}
	upperCode := strings.ToUpper(strings.TrimSpace(resp.Code))
	if strings.HasPrefix(upperCode, "QUOTA_") || resp.RetryAfterSeconds > 0 {
		return st.buildQuotaImmediateError(
			fallbackString(upperCode, "QUOTA_EXCEEDED"),
			fallbackString(resp.Message, "egress request denied by quota control"),
			resp.RetryAfterSeconds,
			quotaErrorMeta{
				TopUpURL:    resp.SelfServiceTopUpURL,
				BudgetID:    resp.BudgetID,
				Remaining:   resp.Remaining,
				Reservation: resp.Reservation,
			},
		)
	}
	if upperCode == "APPROVAL_REQUIRED" || resp.WWWAuthenticate != "" {
		var extra []headerPair
		if resp.WWWAuthenticate != "" {
			extra = append(extra, headerPair{key: "www-authenticate", value: resp.WWWAuthenticate})
		}
		if resp.ElevationID != "" {
			extra = append(extra, headerPair{key: "x-aiplex-elevation-id", value: resp.ElevationID})
		}
		return st.buildImmediateError(
			http.StatusForbidden,
			fallbackString(upperCode, "APPROVAL_REQUIRED"),
			fallbackString(resp.Message, "step-up approval required"),
			extra...,
		)
	}
	return st.buildImmediateError(
		http.StatusForbidden,
		fallbackString(upperCode, "POLICY_DENIED"),
		fallbackString(resp.Message, "egress request denied by policy"),
	)
}

func (st *streamState) buildEvaluateErrorResponse(err error) *extprocv3.ImmediateResponse {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr == nil {
		return st.buildImmediateError(http.StatusServiceUnavailable, "EGRESS_CALLOUT_UNAVAILABLE", "egress callout service unavailable")
	}
	switch apiErr.Status {
	case http.StatusUnauthorized:
		return st.buildImmediateError(http.StatusUnauthorized, fallbackString(apiErr.Code, "UNAUTHENTICATED"), fallbackString(apiErr.Message, "egress authentication required"))
	case http.StatusForbidden:
		return st.buildImmediateError(http.StatusForbidden, fallbackString(apiErr.Code, "FORBIDDEN"), fallbackString(apiErr.Message, "egress request forbidden"))
	case http.StatusBadRequest:
		return st.buildImmediateError(http.StatusBadRequest, fallbackString(apiErr.Code, "INVALID_REQUEST"), fallbackString(apiErr.Message, "invalid egress request"))
	case http.StatusRequestEntityTooLarge:
		return st.buildImmediateError(http.StatusRequestEntityTooLarge, fallbackString(apiErr.Code, "REQUEST_TOO_LARGE"), fallbackString(apiErr.Message, "egress request too large"))
	case http.StatusTooManyRequests:
		return st.buildQuotaImmediateError(fallbackString(apiErr.Code, "QUOTA_EXCEEDED"), fallbackString(apiErr.Message, "egress quota exceeded"), apiErr.RetryAfterSeconds, quotaErrorMeta{})
	default:
		return st.buildImmediateError(http.StatusServiceUnavailable, "EGRESS_CALLOUT_UNAVAILABLE", "egress callout service unavailable")
	}
}

func (st *streamState) buildQuotaImmediateError(code, message string, retryAfterSeconds int64, qmeta quotaErrorMeta) *extprocv3.ImmediateResponse {
	// A legacy quota cap is final on the wire, but does not identify a
	// budget. Only an explicit budget refusal can offer a credit.
	reason := normalizeAiplexErrorCode(code)
	budgetDenied := reason == "QUOTA_BUDGET_EXHAUSTED"
	final := budgetDenied || reason == "QUOTA_EXCEEDED"
	var safeMeta quotaErrorMeta
	var extra []headerPair
	if retryAfterSeconds > 0 {
		extra = append(extra, headerPair{key: "retry-after", value: strconv.FormatInt(retryAfterSeconds, 10)})
	}
	if budgetDenied {
		safeMeta.TopUpURL = sanitizeExtProcTopUpURL(qmeta.TopUpURL)
		safeMeta.BudgetID = strings.TrimSpace(qmeta.BudgetID)
		safeMeta.Remaining = strings.TrimSpace(qmeta.Remaining)
		safeMeta.Reservation = strings.TrimSpace(qmeta.Reservation)
	}
	if final {
		extra = append(extra, headerPair{key: "x-should-retry", value: "false"})
	}
	if safeMeta.BudgetID != "" {
		extra = append(extra, headerPair{key: "x-aiplex-budget-id", value: safeMeta.BudgetID})
	}
	if safeMeta.Remaining != "" {
		extra = append(extra, headerPair{key: "x-aiplex-remaining", value: safeMeta.Remaining})
	}
	if safeMeta.Reservation != "" {
		extra = append(extra, headerPair{key: "x-aiplex-reservation", value: safeMeta.Reservation})
	}
	if safeMeta.TopUpURL != "" {
		extra = append(extra,
			headerPair{key: "x-aiplex-top-up-url", value: safeMeta.TopUpURL},
			headerPair{key: "link", value: fmt.Sprintf(`<%s>; rel="quota-topup"`, safeMeta.TopUpURL)},
		)
	}
	return st.buildImmediateErrorWithQuotaMeta(
		http.StatusTooManyRequests,
		code,
		message,
		final,
		safeMeta,
		extra...,
	)
}

func sanitizeExtProcTopUpURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 2048 {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' || r == '<' || r == '>' || r == '"' || r == '\\' || r == '`' {
			return ""
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil {
		return ""
	}
	if u.Scheme != "" {
		if !strings.EqualFold(u.Scheme, "https") && !strings.EqualFold(u.Scheme, "http") {
			return ""
		}
		if u.Host == "" {
			return ""
		}
		return s
	}
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || u.Host != "" {
		return ""
	}
	return s
}

func (st *streamState) buildImmediateError(statusCode int, code, message string, extra ...headerPair) *extprocv3.ImmediateResponse {
	if statusCode == http.StatusUnauthorized && len(extra) == 0 {
		extra = append(extra, headerPair{key: "www-authenticate", value: "Bearer"})
	}
	return st.buildImmediateErrorWithQuotaMeta(statusCode, code, message, false, quotaErrorMeta{}, extra...)
}

func (st *streamState) buildImmediateErrorWithQuotaMeta(statusCode int, code, message string, quota bool, qmeta quotaErrorMeta, extra ...headerPair) *extprocv3.ImmediateResponse {
	normCode := normalizeAiplexErrorCode(code)
	body := nativeErrorBodyWithMeta(st.wireFormat, statusCode, normCode, message, quota, qmeta)
	hdrs := []*corev3.HeaderValueOption{
		headerOption("content-type", "application/json"),
		headerOption("cache-control", "no-store"),
		headerOption(strings.ToLower(errorcode.Header), normCode),
	}
	for _, pair := range extra {
		if pair.key != "" && pair.value != "" {
			hdrs = append(hdrs, headerOption(pair.key, pair.value))
		}
	}
	return &extprocv3.ImmediateResponse{
		Status:  &typev3.HttpStatus{Code: toEnvoyStatusCode(statusCode)},
		Headers: &extprocv3.HeaderMutation{SetHeaders: hdrs},
		Body:    body,
		Details: normCode,
	}
}

func headerOption(key, value string) *corev3.HeaderValueOption {
	return &corev3.HeaderValueOption{
		Header: &corev3.HeaderValue{
			Key:      key,
			RawValue: []byte(value),
		},
	}
}

func normalizeAiplexErrorCode(code string) string {
	upper := strings.ToUpper(strings.TrimSpace(code))
	if errorcode.Valid(upper) {
		return upper
	}
	return errorcode.Unspecified
}

func toEnvoyStatusCode(statusCode int) typev3.StatusCode {
	switch statusCode {
	case http.StatusBadRequest:
		return typev3.StatusCode_BadRequest
	case http.StatusUnauthorized:
		return typev3.StatusCode_Unauthorized
	case http.StatusForbidden:
		return typev3.StatusCode_Forbidden
	case http.StatusRequestEntityTooLarge:
		return typev3.StatusCode_PayloadTooLarge
	case http.StatusTooManyRequests:
		return typev3.StatusCode_TooManyRequests
	case http.StatusServiceUnavailable:
		return typev3.StatusCode_ServiceUnavailable
	default:
		return typev3.StatusCode_Forbidden
	}
}

func nativeErrorBody(wireFormat string, statusCode int, code, message string, quotaExhausted bool, topUpURL string) []byte {
	return nativeErrorBodyWithMeta(wireFormat, statusCode, code, message, quotaExhausted, quotaErrorMeta{TopUpURL: topUpURL})
}

func nativeErrorBodyWithMeta(wireFormat string, statusCode int, code, message string, quotaExhausted bool, qmeta quotaErrorMeta) []byte {
	safeTopUp := ""
	if statusCode == http.StatusTooManyRequests {
		safeTopUp = sanitizeExtProcTopUpURL(qmeta.TopUpURL)
	}
	var payload any
	switch wireFormat {
	case egresscallout.WireAnthropic:
		errObj := map[string]any{
			"type":    anthropicErrType(statusCode),
			"code":    strings.ToLower(code),
			"message": message,
		}
		if safeTopUp != "" {
			errObj["self_service_topup_url"] = safeTopUp
		}
		payload = map[string]any{
			"type":  "error",
			"error": errObj,
		}
	case egresscallout.WireGenAI, egresscallout.WireBusinessAICode, egresscallout.WireCloudCodePA, egresscallout.WireAntigravityWeb:
		info := map[string]any{
			"@type":  "type.googleapis.com/google.rpc.ErrorInfo",
			"reason": code,
			"domain": "aiplex",
		}
		meta := map[string]any{}
		if quotaExhausted {
			meta["retryable"] = "false"
			if qmeta.BudgetID != "" {
				meta["budget_id"] = qmeta.BudgetID
			}
			if qmeta.Remaining != "" {
				meta["remaining"] = qmeta.Remaining
			}
			if qmeta.Reservation != "" {
				meta["reservation"] = qmeta.Reservation
			}
		}
		if safeTopUp != "" {
			meta["self_service_topup_url"] = safeTopUp
		}
		if len(meta) > 0 {
			info["metadata"] = meta
		}
		payload = map[string]any{
			"error": map[string]any{
				"code":    statusCode,
				"message": message,
				"status":  googleErrStatus(statusCode),
				"details": []any{info},
			},
		}
	default:
		errType := openAIErrType(statusCode)
		errCode := strings.ToLower(code)
		if quotaExhausted {
			errType = "insufficient_quota"
			errCode = "insufficient_quota"
		}
		errObj := map[string]any{
			"message": message,
			"type":    errType,
			"param":   nil,
			"code":    errCode,
		}
		if safeTopUp != "" {
			errObj["self_service_topup_url"] = safeTopUp
		}
		payload = map[string]any{
			"error": errObj,
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return []byte(`{"error":{"message":"request denied"}}`)
	}
	return raw
}

func anthropicErrType(statusCode int) string {
	switch {
	case statusCode == http.StatusUnauthorized:
		return "authentication_error"
	case statusCode == http.StatusForbidden:
		return "permission_error"
	case statusCode == http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case statusCode == http.StatusTooManyRequests:
		return "rate_limit_error"
	case statusCode >= http.StatusInternalServerError:
		return "api_error"
	default:
		return "invalid_request_error"
	}
}

func openAIErrType(statusCode int) string {
	switch {
	case statusCode == http.StatusUnauthorized:
		return "authentication_error"
	case statusCode == http.StatusForbidden:
		return "permission_error"
	case statusCode == http.StatusTooManyRequests:
		return "rate_limit_error"
	case statusCode >= http.StatusInternalServerError:
		return "server_error"
	default:
		return "invalid_request_error"
	}
}

func googleErrStatus(statusCode int) string {
	switch statusCode {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	default:
		if statusCode >= http.StatusInternalServerError {
			return "INTERNAL"
		}
		return "FAILED_PRECONDITION"
	}
}

func extractRequestMeta(headers []*corev3.HeaderValue) (authority, path, method string) {
	var hostFallback string
	for _, hv := range headers {
		if hv == nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(hv.GetKey()))
		val := strings.TrimSpace(headerValueString(hv))
		switch key {
		case ":authority":
			authority = val
		case "host":
			if hostFallback == "" {
				hostFallback = val
			}
		case ":path":
			path = val
		case ":method":
			method = strings.ToUpper(val)
		}
	}
	if authority == "" {
		authority = hostFallback
	}
	return authority, path, method
}

func extractResponseMeta(headers []*corev3.HeaderValue) (statusCode int, contentType, contentEncoding string, sawUpstreamTime bool) {
	for _, hv := range headers {
		if hv == nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(hv.GetKey()))
		val := strings.TrimSpace(headerValueString(hv))
		switch key {
		case ":status":
			if n, err := strconv.Atoi(val); err == nil {
				statusCode = n
			}
		case "content-type":
			contentType = val
		case "content-encoding":
			contentEncoding = strings.ToLower(val)
		case "x-envoy-upstream-service-time":
			if val != "" {
				sawUpstreamTime = true
			}
		}
	}
	return statusCode, contentType, contentEncoding, sawUpstreamTime
}

func isSSEResponseHeader(contentType string) bool {
	if contentType == "" {
		return false
	}
	if mediaType, _, err := mime.ParseMediaType(contentType); err == nil && mediaType != "" {
		return mediaType == "text/event-stream"
	}
	return strings.EqualFold(strings.TrimSpace(contentType), "text/event-stream")
}

func decompressBoundedGzip(src []byte, maxBytes int) ([]byte, bool) {
	if len(src) == 0 || maxBytes <= 0 {
		return nil, false
	}
	zr, err := gzip.NewReader(bytes.NewReader(src))
	if err != nil {
		return nil, false
	}
	defer func() { _ = zr.Close() }()
	out, err := io.ReadAll(io.LimitReader(zr, int64(maxBytes)+1))
	if err != nil || len(out) > maxBytes {
		return nil, false
	}
	return out, true
}

func emptyRequestHeadersResponse(common *extprocv3.CommonResponse) *extprocv3.ProcessingResponse {
	if common == nil {
		common = &extprocv3.CommonResponse{Status: extprocv3.CommonResponse_CONTINUE}
	}
	return &extprocv3.ProcessingResponse{
		Response: &extprocv3.ProcessingResponse_RequestHeaders{
			RequestHeaders: &extprocv3.HeadersResponse{Response: common},
		},
	}
}

func emptyRequestBodyResponse(common *extprocv3.CommonResponse) *extprocv3.ProcessingResponse {
	if common == nil {
		common = &extprocv3.CommonResponse{Status: extprocv3.CommonResponse_CONTINUE}
	}
	return &extprocv3.ProcessingResponse{
		Response: &extprocv3.ProcessingResponse_RequestBody{
			RequestBody: &extprocv3.BodyResponse{Response: common},
		},
	}
}

func emptyResponseHeadersResponse() *extprocv3.ProcessingResponse {
	return &extprocv3.ProcessingResponse{
		Response: &extprocv3.ProcessingResponse_ResponseHeaders{
			ResponseHeaders: &extprocv3.HeadersResponse{
				Response: &extprocv3.CommonResponse{Status: extprocv3.CommonResponse_CONTINUE},
			},
		},
	}
}

func emptyResponseBodyResponse() *extprocv3.ProcessingResponse {
	return &extprocv3.ProcessingResponse{
		Response: &extprocv3.ProcessingResponse_ResponseBody{
			ResponseBody: &extprocv3.BodyResponse{
				Response: &extprocv3.CommonResponse{Status: extprocv3.CommonResponse_CONTINUE},
			},
		},
	}
}

func immediateProcessingResponse(imm *extprocv3.ImmediateResponse) *extprocv3.ProcessingResponse {
	return &extprocv3.ProcessingResponse{
		Response: &extprocv3.ProcessingResponse_ImmediateResponse{
			ImmediateResponse: imm,
		},
	}
}

func fallbackString(val, fallback string) string {
	if strings.TrimSpace(val) != "" {
		return val
	}
	return fallback
}
