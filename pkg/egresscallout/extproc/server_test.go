package extproc

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/structpb"
)

func headerOptMap(opts []*corev3.HeaderValueOption) map[string]string {
	out := make(map[string]string, len(opts))
	for _, opt := range opts {
		if opt == nil || opt.GetHeader() == nil {
			continue
		}
		out[strings.ToLower(opt.GetHeader().GetKey())] = headerValueString(opt.GetHeader())
	}
	return out
}

func makeHeaders(pairs ...string) *corev3.HeaderMap {
	hdrs := make([]*corev3.HeaderValue, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		hdrs = append(hdrs, &corev3.HeaderValue{
			Key:      pairs[i],
			RawValue: []byte(pairs[i+1]),
		})
	}
	return &corev3.HeaderMap{Headers: hdrs}
}

func makeExtAuthzMeta(fields map[string]any) *corev3.Metadata {
	st, err := structpb.NewStruct(fields)
	if err != nil {
		panic(err)
	}
	return &corev3.Metadata{
		FilterMetadata: map[string]*structpb.Struct{
			"envoy.filters.http.ext_authz": st,
		},
	}
}

func startTestGRPCServer(t *testing.T, client Client, cfg Config) extprocv3.ExternalProcessorClient {
	t.Helper()
	srv, err := NewServer(client, cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	grpcSrv := grpc.NewServer(grpc.MaxRecvMsgSize(cfg.MaxRequestBodyBytes + (256 << 10)))
	extprocv3.RegisterExternalProcessorServer(grpcSrv, srv)
	go func() {
		_ = grpcSrv.Serve(ln)
	}()
	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		grpcSrv.Stop()
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		grpcSrv.Stop()
		_ = ln.Close()
	})
	return extprocv3.NewExternalProcessorClient(conn)
}

type mockClient struct {
	mu           sync.Mutex
	evalFn       func(context.Context, CallerIdentity, egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error)
	settleFn     func(context.Context, CallerIdentity, egresscallout.SettleRequest) (egresscallout.SettleResponse, error)
	evalCalls    []egresscallout.EvaluateRequest
	evalCallers  []CallerIdentity
	settleCalls  []egresscallout.SettleRequest
	settleDoneCh chan egresscallout.SettleRequest
}

func (m *mockClient) Evaluate(ctx context.Context, caller CallerIdentity, req egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error) {
	m.mu.Lock()
	m.evalCalls = append(m.evalCalls, req)
	m.evalCallers = append(m.evalCallers, caller)
	fn := m.evalFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, caller, req)
	}
	return egresscallout.EvaluateResponse{Decision: egresscallout.DecisionAllow, ReservationID: "res-1"}, nil
}

func (m *mockClient) Settle(ctx context.Context, caller CallerIdentity, req egresscallout.SettleRequest) (egresscallout.SettleResponse, error) {
	m.mu.Lock()
	m.settleCalls = append(m.settleCalls, req)
	fn := m.settleFn
	ch := m.settleDoneCh
	m.mu.Unlock()
	var resp egresscallout.SettleResponse
	var err error
	if fn != nil {
		resp, err = fn(ctx, caller, req)
	} else {
		resp = egresscallout.SettleResponse{Settled: true, Decision: egresscallout.DecisionAllow}
	}
	if ch != nil {
		ch <- req
	}
	return resp, err
}

type mockClientWithAbort struct {
	*mockClient
	abortCalls []string
	abortCh    chan string
}

func (m *mockClientWithAbort) AbortPreDispatch(_ context.Context, _ CallerIdentity, reservationID string) error {
	m.mu.Lock()
	m.abortCalls = append(m.abortCalls, reservationID)
	ch := m.abortCh
	m.mu.Unlock()
	if ch != nil {
		ch <- reservationID
	}
	return nil
}

func TestConfigValidationAndResolveWireFormat(t *testing.T) {
	for _, bad := range []string{
		"authorization",
		"Authorization",
		"proxy-authorization",
		"x-api-key",
		"x-goog-api-key",
		"api-key",
		"cookie",
		"set-cookie",
		":authority",
		":path",
		"bad header",
		"bad\nheader",
	} {
		cfg := DefaultConfig()
		cfg.IdentityHeader = bad
		if err := cfg.Validate(); err == nil {
			t.Fatalf("expected Validate() error for forbidden IdentityHeader %q", bad)
		}
	}

	cfg := DefaultConfig()
	cfg.IdentityHeader = " X-Corp-JWT "
	cfg.HostWireOverrides = map[string]string{"Custom.Local:8443": egresscallout.WireOpenAI}
	norm, err := cfg.validateAndNormalize()
	if err != nil {
		t.Fatalf("expected valid config, got %v", err)
	}
	if norm.IdentityHeader != "x-corp-jwt" || norm.HostWireOverrides["custom.local"] != egresscallout.WireOpenAI {
		t.Fatalf("unexpected normalized config: %+v", norm)
	}

	// Empty non-nil ExemptAuthHosts stays empty while nil gets defaults.
	noExempt := DefaultConfig()
	noExempt.ExemptAuthHosts = []string{}
	normNoExempt, err := noExempt.validateAndNormalize()
	if err != nil || len(normNoExempt.ExemptAuthHosts) != 0 {
		t.Fatalf("expected empty ExemptAuthHosts preserved, got %+v err=%v", normNoExempt.ExemptAuthHosts, err)
	}
	if len((Config{}).normalized().ExemptAuthHosts) != len(DefaultExemptAuthHosts()) {
		t.Fatal("expected nil ExemptAuthHosts to populate DefaultExemptAuthHosts")
	}

	for _, badSize := range []int{1023, (64 << 20) + 1} {
		c := DefaultConfig()
		c.MaxRequestBodyBytes = badSize
		if err := c.Validate(); err == nil {
			t.Fatalf("expected Validate() error for MaxRequestBodyBytes=%d", badSize)
		}
	}

	// ResolveWireFormat across all 6 wires + overrides + IPv6 + errors.
	cases := []struct {
		host      string
		path      string
		overrides map[string]string
		wantWire  string
		wantOK    bool
	}{
		{"businessaicode.googleapis.com", "/v1beta/projects/p/locations/global:generateContent", nil, egresscallout.WireBusinessAICode, true},
		{"businessaicode.us.rep.googleapis.com:443", "/v1alpha/projects/p/locations/us:streamGenerateContent", nil, egresscallout.WireBusinessAICode, true},
		{"cloudcode-pa.googleapis.com", "/v1internal:generateContent", nil, egresscallout.WireCloudCodePA, true},
		{"staging-cloudcode-pa.googleapis.com", "/v1internal:generateContent", nil, egresscallout.WireCloudCodePA, true},
		{"generativelanguage.googleapis.com", "/v1beta/models/gemini-2.5-pro:generateContent", nil, egresscallout.WireGenAI, true},
		{"us-central1-aiplatform.googleapis.com", "/v1/projects/p/locations/us-central1/publishers/google/models/gemini-2.5-pro:generateContent", nil, egresscallout.WireGenAI, true},
		{"us-east5-aiplatform.googleapis.com", "/v1/projects/p/locations/us-east5/publishers/anthropic/models/claude-sonnet-4-6:streamRawPredict?alt=sse", nil, egresscallout.WireAnthropic, true},
		{"api.anthropic.com", "/v1/messages", nil, egresscallout.WireAnthropic, true},
		{"api.openai.com:443", "/v1/chat/completions", nil, egresscallout.WireOpenAI, true},
		{"my-resource.openai.azure.com", "/openai/deployments/gpt4/chat/completions", nil, egresscallout.WireOpenAI, true},
		{"antigravity.google", "/v1internal:generateContent", nil, egresscallout.WireAntigravityWeb, true},
		{"web.antigravity.google", "/v1beta/models/gemini-2.5-pro:generateContent", nil, egresscallout.WireAntigravityWeb, true},
		{"daily-cloudcode-pa.sandbox.googleapis.com", "/v1internal:generateContent", nil, egresscallout.WireAntigravityWeb, true},
		{"[2001:db8::1]:8443", "/v1/chat/completions", map[string]string{"2001:db8::1": egresscallout.WireOpenAI}, egresscallout.WireOpenAI, true},
		{"unknown.example.com", "/v1/chat/completions", nil, "", false},
		{"user@api.openai.com", "/v1/chat/completions", nil, "", false},
		{"api.openai.com", "/../bad", nil, "", false},
	}
	for _, tc := range cases {
		got, ok := ResolveWireFormat(tc.host, tc.path, tc.overrides)
		if got != tc.wantWire || ok != tc.wantOK {
			t.Errorf("ResolveWireFormat(%q, %q) = (%q, %v), want (%q, %v)", tc.host, tc.path, got, ok, tc.wantWire, tc.wantOK)
		}
	}
}

func TestExtractVerifiedCallerAndSACollapse(t *testing.T) {
	cfg := DefaultConfig()
	cfg.IdentityHeader = "x-corp-jwt"
	cfg.ProxyServiceAccount = "envoy-proxy@acme.test"

	// 1. Spoofed HTTP headers without metadata -> 401 UNAUTHENTICATED.
	spoofHdrs := makeHeaders(
		"x-aiplex-principal", "admin@acme.test",
		"x-jwt-sub", "admin@acme.test",
		"x-aiplex-groups", "admins",
		"x-aiplex-tenant", "victim",
		"x-forwarded-user", "admin",
	).GetHeaders()
	if _, derr := ExtractVerifiedCaller(nil, spoofHdrs, cfg); derr == nil || derr.HTTPStatus != 401 || derr.Code != "UNAUTHENTICATED" {
		t.Fatalf("expected 401 UNAUTHENTICATED on missing metadata, got %+v", derr)
	}

	// 2. Nested jwt_authn provider-keyed payload + verified metadata overrides spoofed headers.
	meta := &corev3.Metadata{
		FilterMetadata: map[string]*structpb.Struct{
			"envoy.filters.http.jwt_authn": func() *structpb.Struct {
				s, _ := structpb.NewStruct(map[string]any{
					"google_iap": map[string]any{
						"sub":       "alice@acme.test",
						"email":     "alice@acme.test",
						"tenant_id": "t-verified",
						"groups":    []any{"eng", "platform"},
					},
				})
				return s
			}(),
		},
	}
	hdrs := append(spoofHdrs,
		&corev3.HeaderValue{Key: "x-corp-jwt", RawValue: []byte("Bearer corp-secret-jwt")},
		&corev3.HeaderValue{Key: "x-request-id", RawValue: []byte("req-123")},
		&corev3.HeaderValue{Key: "traceparent", RawValue: []byte("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")},
	)
	caller, derr := ExtractVerifiedCaller(meta, hdrs, cfg)
	if derr != nil {
		t.Fatalf("ExtractVerifiedCaller unexpected error: %+v", derr)
	}
	if caller.PrincipalID != "alice@acme.test" || caller.TenantID != "t-verified" ||
		!caller.GroupsKnown || len(caller.Groups) != 2 || caller.BearerToken != "corp-secret-jwt" ||
		caller.RequestID != "req-123" || caller.Traceparent == "" {
		t.Fatalf("unexpected caller identity: %+v", caller)
	}

	// 3. SA-collapse checks fail closed with 403 unless AllowNonHumanWorkloadMode=true.
	saCases := []map[string]any{
		{"principal_id": "proxy@proj.iam.gserviceaccount.com"},
		{"sub": "1122334455", "email": "proxy@proj.iam.gserviceaccount.com"},
		{"principal_id": "serviceAccount:bot@acme.test"},
		{"principal_id": "system:serviceaccount:default:envoy"},
		{"principal_id": "envoy-proxy@acme.test"},
		{"principal_id": "workload-1", "is_service_account": true},
		{"principal_id": "workload-2", "workload_kind": "service_account"},
	}
	for i, fields := range saCases {
		m := makeExtAuthzMeta(fields)
		if _, derr := ExtractVerifiedCaller(m, nil, cfg); derr == nil || derr.HTTPStatus != 403 || derr.Code != "SHARED_PROXY_SA_FORBIDDEN" {
			t.Fatalf("saCase[%d]: expected 403 SHARED_PROXY_SA_FORBIDDEN, got %+v", i, derr)
		}
		allowCfg := cfg
		allowCfg.AllowNonHumanWorkloadMode = true
		id, derr := ExtractVerifiedCaller(m, nil, allowCfg)
		if derr != nil || !id.IsServiceAccount {
			t.Fatalf("saCase[%d] with AllowNonHumanWorkloadMode=true: id=%+v derr=%+v", i, id, derr)
		}
	}
}

func TestHTTPClientAuthAndErrors(t *testing.T) {
	var seenAuth, seenIAP, seenReqID, seenTrace string
	var seenProcess, seenQueryDigest string
	var statusToSend atomic.Int32
	statusToSend.Store(http.StatusOK)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenIAP = r.Header.Get("X-Goog-Iap-Jwt-Assertion")
		seenReqID = r.Header.Get("X-Request-Id")
		seenTrace = r.Header.Get("Traceparent")
		seenProcess = r.Header.Get(egresscallout.ProcessAssertionHeader)
		seenQueryDigest = r.Header.Get(egresscallout.ProcessQueryDigestHeader)
		code := int(statusToSend.Load())
		if code != http.StatusOK {
			w.Header().Set("Retry-After", "19")
			w.Header().Set("X-Aiplex-Error-Code", "QUOTA_EXCEEDED")
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"code":"QUOTA_EXCEEDED","message":"budget empty"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"decision":"allow","reservation_id":"res-http-1"}`))
	}))
	defer srv.Close()

	// Refuses static token fallback when AllowNonHumanWorkloadMode=false.
	clientStrict, err := NewHTTPClient(HTTPClientConfig{
		BaseURL:                   srv.URL,
		StaticBearerToken:         "shared-static-secret",
		AllowNonHumanWorkloadMode: false,
	})
	if err != nil {
		t.Fatalf("NewHTTPClient: %v", err)
	}
	evalReq := egresscallout.EvaluateRequest{
		ProxyID:         "p1",
		DestinationHost: "api.openai.com",
		DestinationPath: "/v1/chat/completions",
		Method:          http.MethodPost,
		WireFormat:      egresscallout.WireOpenAI,
		Body:            json.RawMessage(`{"model":"gpt-4o"}`),
	}
	if _, err := clientStrict.Evaluate(context.Background(), CallerIdentity{PrincipalID: "alice"}, evalReq); err == nil {
		t.Fatal("expected error refusing static shared token fallback")
	} else if strings.Contains(err.Error(), "shared-static-secret") {
		t.Fatalf("secret leaked in error: %v", err)
	}

	// Uses caller IAP JWT and forwards correlation headers.
	resp, err := clientStrict.Evaluate(context.Background(), CallerIdentity{
		PrincipalID:        "alice",
		IAPJWT:             "iap-jwt-abc",
		RequestID:          "req-9",
		Traceparent:        "00-1111-2222-01",
		ProcessAssertion:   "process-token",
		ProcessQueryDigest: strings.Repeat("0", 64),
	}, evalReq)
	if err != nil || resp.ReservationID != "res-http-1" {
		t.Fatalf("Evaluate with IAPJWT failed: resp=%+v err=%v", resp, err)
	}
	if seenIAP != "iap-jwt-abc" || seenAuth != "" || seenReqID != "req-9" || seenTrace != "00-1111-2222-01" {
		t.Fatalf("unexpected headers sent: iap=%q auth=%q reqID=%q trace=%q", seenIAP, seenAuth, seenReqID, seenTrace)
	}
	if seenProcess != "process-token" || seenQueryDigest != strings.Repeat("0", 64) {
		t.Fatal("process assertion or query digest was not forwarded")
	}

	// Uses StaticBearerToken when AllowNonHumanWorkloadMode=true, and decodes *APIError cleanly.
	clientWorkload, err := NewHTTPClient(HTTPClientConfig{
		BaseURL:                   srv.URL,
		StaticBearerToken:         "workload-token",
		AllowNonHumanWorkloadMode: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	statusToSend.Store(http.StatusTooManyRequests)
	_, err = clientWorkload.Evaluate(context.Background(), CallerIdentity{PrincipalID: "svc"}, evalReq)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 429 || apiErr.Code != "QUOTA_EXCEEDED" || apiErr.RetryAfterSeconds != 19 {
		t.Fatalf("expected *APIError 429 RetryAfter=19, got %v", err)
	}
	if seenAuth != "Bearer workload-token" {
		t.Fatalf("expected static bearer when AllowNonHumanWorkloadMode=true, got %q", seenAuth)
	}
}

func TestServerAllSixWiresTransformAndSSEEndToEnd(t *testing.T) {
	store := egresscallout.NewReservationStore()
	var ledgerMu sync.Mutex
	var recorded []struct {
		wire    string
		usage   *egresscallout.ObservedUsage
		unknown bool
	}
	eng := egresscallout.NewEngine(store, egresscallout.EngineOptions{
		RequestHookEvaluator: func(_ context.Context, _ egresscallout.Identity, _ egresscallout.ExtractedTarget, req egresscallout.EvaluateRequest) (egresscallout.HookOutcome, error) {
			if bytes.Contains(req.Body, []byte("SECRET_INPUT")) {
				replaced := bytes.ReplaceAll(req.Body, []byte("SECRET_INPUT"), []byte("[REDACTED]"))
				return egresscallout.HookOutcome{Allowed: true, Decision: "transform", TransformedBody: replaced}, nil
			}
			return egresscallout.HookOutcome{Allowed: true, Decision: "allow"}, nil
		},
		LedgerRecorder: func(_ context.Context, res egresscallout.Reservation, _ egresscallout.SettleRequest, usage *egresscallout.ObservedUsage, unknownExposure bool) (string, error) {
			ledgerMu.Lock()
			recorded = append(recorded, struct {
				wire    string
				usage   *egresscallout.ObservedUsage
				unknown bool
			}{wire: res.Target.WireFormat, usage: usage.Clone(), unknown: unknownExposure})
			ledgerMu.Unlock()
			return "led-" + res.ReservationID, nil
		},
	})

	// Bridge client directly backed by egresscallout.Engine.
	var settleCount atomic.Int32
	settleCh := make(chan struct{}, 16)
	bridgeClient := &mockClient{
		evalFn: func(ctx context.Context, caller CallerIdentity, req egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error) {
			tenant := caller.TenantID
			if tenant == "" {
				tenant = "tenant-default"
			}
			return eng.Evaluate(ctx, egresscallout.Identity{
				TenantID:    tenant,
				PrincipalID: caller.PrincipalID,
				RequestID:   caller.RequestID,
			}, req)
		},
		settleFn: func(ctx context.Context, caller CallerIdentity, req egresscallout.SettleRequest) (egresscallout.SettleResponse, error) {
			tenant := caller.TenantID
			if tenant == "" {
				tenant = "tenant-default"
			}
			resp, err := eng.Settle(ctx, egresscallout.Identity{
				TenantID:    tenant,
				PrincipalID: caller.PrincipalID,
			}, req)
			settleCount.Add(1)
			settleCh <- struct{}{}
			return resp, err
		},
	}

	cfg := DefaultConfig()
	cfg.IdentityHeader = "x-corp-jwt"
	procClient := startTestGRPCServer(t, bridgeClient, cfg)

	tests := []struct {
		name     string
		host     string
		path     string
		authHdr  string
		reqBody  string
		sseLines []string
		wantWire string
		wantOut  int64
	}{
		{
			name:     "openai_responses",
			host:     "api.openai.com",
			path:     "/v1/responses",
			authHdr:  "authorization",
			reqBody:  `{"model":"gpt-4o","stream":true,"input":"SECRET_INPUT"}`,
			sseLines: []string{"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"usage\":null}}\n\n", "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":20,\"output_tokens\":10,\"total_tokens\":30}}}\n\n"},
			wantWire: egresscallout.WireOpenAI,
			wantOut:  10,
		},
		{
			name:     "anthropic",
			host:     "api.anthropic.com",
			path:     "/v1/messages",
			authHdr:  "x-api-key",
			reqBody:  `{"model":"claude-sonnet-4-6","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			sseLines: []string{"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":40,\"output_tokens\":1}}}\n\n", "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":18}}\n\n"},
			wantWire: egresscallout.WireAnthropic,
			wantOut:  18,
		},
		{
			name:     "genai",
			host:     "generativelanguage.googleapis.com",
			path:     "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
			authHdr:  "x-goog-api-key",
			reqBody:  `{"contents":[{"parts":[{"text":"hi"}]}]}`,
			sseLines: []string{"data: {\"usageMetadata\":{\"promptTokenCount\":15,\"candidatesTokenCount\":7,\"totalTokenCount\":22}}\n\n"},
			wantWire: egresscallout.WireGenAI,
			wantOut:  7,
		},
		{
			name:     "businessaicode",
			host:     "businessaicode.googleapis.com",
			path:     "/v1beta/projects/p/locations/global:streamGenerateContent?alt=sse",
			authHdr:  "authorization",
			reqBody:  `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"parts":[{"text":"hi"}]}]}`,
			sseLines: []string{"data: {\"response\":{\"usageMetadata\":{\"promptTokenCount\":25,\"candidatesTokenCount\":11,\"totalTokenCount\":36}}}\n\n"},
			wantWire: egresscallout.WireBusinessAICode,
			wantOut:  11,
		},
		{
			name:     "cloudcode_pa",
			host:     "cloudcode-pa.googleapis.com",
			path:     "/v1internal:streamGenerateContent?alt=sse",
			authHdr:  "authorization",
			reqBody:  `{"model":"gemini-2.5-pro","request":{"contents":[]}}`,
			sseLines: []string{"data: {\"response\":{\"usageMetadata\":{\"promptTokenCount\":33,\"candidatesTokenCount\":9,\"totalTokenCount\":42}}}\n\n"},
			wantWire: egresscallout.WireCloudCodePA,
			wantOut:  9,
		},
		{
			name:     "antigravity_web",
			host:     "daily-cloudcode-pa.sandbox.googleapis.com",
			path:     "/v1internal:streamGenerateContent?alt=sse",
			authHdr:  "authorization",
			reqBody:  `{"model":"gemini-2.5-flash","request":{"contents":[]}}`,
			sseLines: []string{"data: {\"response\":{\"usageMetadata\":{\"promptTokenCount\":12,\"candidatesTokenCount\":6,\"totalTokenCount\":18}}}\n\n"},
			wantWire: egresscallout.WireAntigravityWeb,
			wantOut:  6,
		},
	}

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			stream, err := procClient.Process(ctx)
			if err != nil {
				t.Fatal(err)
			}
			meta := makeExtAuthzMeta(map[string]any{
				"principal_id": "alice@acme.test",
				"tenant_id":    "tenant-1",
			})
			reqHdrs := makeHeaders(
				":authority", tc.host,
				":path", tc.path,
				":method", "POST",
				"x-corp-jwt", "corp-jwt-secret",
				tc.authHdr, "upstream-provider-key",
			)
			if err := stream.Send(&extprocv3.ProcessingRequest{
				MetadataContext: meta,
				Request: &extprocv3.ProcessingRequest_RequestHeaders{
					RequestHeaders: &extprocv3.HttpHeaders{Headers: reqHdrs, EndOfStream: false},
				},
			}); err != nil {
				t.Fatal(err)
			}
			rhResp, err := stream.Recv()
			if err != nil {
				t.Fatal(err)
			}
			rmHdrs := rhResp.GetRequestHeaders().GetResponse().GetHeaderMutation().GetRemoveHeaders()
			if len(rmHdrs) != 1 || rmHdrs[0] != "x-corp-jwt" {
				t.Fatalf("expected x-corp-jwt stripped in RequestHeaders and upstream %s untouched, got %v", tc.authHdr, rmHdrs)
			}

			if err := stream.Send(&extprocv3.ProcessingRequest{
				Request: &extprocv3.ProcessingRequest_RequestBody{
					RequestBody: &extprocv3.HttpBody{Body: []byte(tc.reqBody), EndOfStream: true},
				},
			}); err != nil {
				t.Fatal(err)
			}
			rbResp, err := stream.Recv()
			if err != nil {
				t.Fatal(err)
			}
			if rbResp.GetImmediateResponse() != nil {
				t.Fatalf("unexpected ImmediateResponse: %+v", rbResp.GetImmediateResponse())
			}
			bodyRm := rbResp.GetRequestBody().GetResponse().GetHeaderMutation().GetRemoveHeaders()
			if len(bodyRm) != 1 || bodyRm[0] != "x-corp-jwt" {
				t.Fatalf("expected x-corp-jwt stripped in RequestBody allow, got %v", bodyRm)
			}
			if tc.name == "openai_responses" {
				mut := string(rbResp.GetRequestBody().GetResponse().GetBodyMutation().GetBody())
				if !strings.Contains(mut, "[REDACTED]") || strings.Contains(mut, "SECRET_INPUT") {
					t.Fatalf("expected transformed body with [REDACTED], got %q", mut)
				}
			}

			if err := stream.Send(&extprocv3.ProcessingRequest{
				Request: &extprocv3.ProcessingRequest_ResponseHeaders{
					ResponseHeaders: &extprocv3.HttpHeaders{
						Headers: makeHeaders(":status", "200", "content-type", "text/event-stream", "x-envoy-upstream-service-time", "12"),
					},
				},
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := stream.Recv(); err != nil {
				t.Fatal(err)
			}

			for idx, line := range tc.sseLines {
				eos := idx == len(tc.sseLines)-1
				if err := stream.Send(&extprocv3.ProcessingRequest{
					Request: &extprocv3.ProcessingRequest_ResponseBody{
						ResponseBody: &extprocv3.HttpBody{Body: []byte(line), EndOfStream: eos},
					},
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := stream.Recv(); err != nil {
					t.Fatal(err)
				}
			}
			_ = stream.CloseSend()
			<-settleCh

			ledgerMu.Lock()
			rec := recorded[i]
			ledgerMu.Unlock()
			if rec.wire != tc.wantWire || rec.unknown || rec.usage == nil || rec.usage.OutputTokens == nil || *rec.usage.OutputTokens != tc.wantOut {
				t.Fatalf("unexpected ledger record: %+v", rec)
			}
		})
	}
}

func TestServerO1MemoryLargeSSEStream(t *testing.T) {
	settleCh := make(chan egresscallout.SettleRequest, 1)
	mc := &mockClient{settleDoneCh: settleCh}
	procClient := startTestGRPCServer(t, mc, DefaultConfig())

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	stream, err := procClient.Process(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if err := stream.Send(&extprocv3.ProcessingRequest{
		MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test"}),
		Request: &extprocv3.ProcessingRequest_RequestHeaders{
			RequestHeaders: &extprocv3.HttpHeaders{
				Headers: makeHeaders(":authority", "api.openai.com", ":path", "/v1/chat/completions", ":method", "POST"),
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_RequestBody{
			RequestBody: &extprocv3.HttpBody{Body: []byte(`{"model":"gpt-4o","stream":true}`), EndOfStream: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_ResponseHeaders{
			ResponseHeaders: &extprocv3.HttpHeaders{
				Headers: makeHeaders(":status", "200", "content-type", "text/event-stream", "x-envoy-upstream-service-time", "5"),
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}

	chunk := bytes.Repeat([]byte("data: {\"choices\":[{\"delta\":{\"content\":\""+strings.Repeat("x", 4000)+"\"}}]}\n\n"), 8) // ~32 KiB
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	const targetBytes = 5<<20 + (256 << 10)
	for sent := 0; sent < targetBytes; sent += len(chunk) {
		if err := stream.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_ResponseBody{
				ResponseBody: &extprocv3.HttpBody{Body: chunk, EndOfStream: false},
			},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Recv(); err != nil {
			t.Fatal(err)
		}
	}
	if err := stream.Send(&extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_ResponseBody{
			ResponseBody: &extprocv3.HttpBody{
				Body:        []byte("data: {\"usage\":{\"prompt_tokens\":200,\"completion_tokens\":100,\"total_tokens\":300}}\n\ndata: [DONE]\n\n"),
				EndOfStream: true,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	_ = stream.CloseSend()

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	sr := <-settleCh
	if sr.ObservedUsage == nil || sr.ObservedUsage.UsageUnknown || *sr.ObservedUsage.TotalTokens != 300 {
		t.Fatalf("unexpected 5MiB settle usage: %+v", sr.ObservedUsage)
	}
	if after.HeapAlloc > before.HeapAlloc+(4<<20) {
		t.Fatalf("heap grew unexpectedly across >5MiB SSE stream: before=%d after=%d", before.HeapAlloc, after.HeapAlloc)
	}
}

func TestServerDenialsExemptAndFailures(t *testing.T) {
	t.Run("quota_429_native_error_bodies", func(t *testing.T) {
		for _, tc := range []struct {
			host       string
			path       string
			retryAfter int64
			wantRA     string
			wantSubstr string
		}{
			{"generativelanguage.googleapis.com", "/v1beta/models/gemini-2.5-pro:generateContent", 0, "", `"RESOURCE_EXHAUSTED"`},
			{"api.anthropic.com", "/v1/messages", 17, "17", `"rate_limit_error"`},
			{"api.openai.com", "/v1/chat/completions", 25, "25", `"insufficient_quota"`},
		} {
			mc := &mockClient{
				evalFn: func(context.Context, CallerIdentity, egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error) {
					return egresscallout.EvaluateResponse{
						Decision:          egresscallout.DecisionDeny,
						Code:              "QUOTA_BUDGET_EXHAUSTED",
						Message:           "quota exhausted",
						RetryAfterSeconds: tc.retryAfter,
					}, nil
				},
			}
			procClient := startTestGRPCServer(t, mc, DefaultConfig())
			stream, err := procClient.Process(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if err := stream.Send(&extprocv3.ProcessingRequest{
				MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test"}),
				Request: &extprocv3.ProcessingRequest_RequestHeaders{
					RequestHeaders: &extprocv3.HttpHeaders{
						Headers: makeHeaders(":authority", tc.host, ":path", tc.path, ":method", "POST"),
					},
				},
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := stream.Recv(); err != nil {
				t.Fatal(err)
			}
			if err := stream.Send(&extprocv3.ProcessingRequest{
				Request: &extprocv3.ProcessingRequest_RequestBody{
					RequestBody: &extprocv3.HttpBody{Body: []byte(`{"model":"m"}`), EndOfStream: true},
				},
			}); err != nil {
				t.Fatal(err)
			}
			resp, err := stream.Recv()
			if err != nil {
				t.Fatal(err)
			}
			imm := resp.GetImmediateResponse()
			if imm == nil || imm.GetStatus().GetCode() != typev3.StatusCode_TooManyRequests {
				t.Fatalf("%s: expected 429 ImmediateResponse, got %+v", tc.host, resp)
			}
			hdrs := headerOptMap(imm.GetHeaders().GetSetHeaders())
			if hdrs["retry-after"] != tc.wantRA || hdrs["x-should-retry"] != "false" || hdrs["x-aiplex-error-code"] != "QUOTA_BUDGET_EXHAUSTED" {
				t.Fatalf("%s: unexpected 429 headers: %+v", tc.host, hdrs)
			}
			if !strings.Contains(string(imm.GetBody()), tc.wantSubstr) {
				t.Fatalf("%s: expected %s in body %s", tc.host, tc.wantSubstr, string(imm.GetBody()))
			}
		}
	})

	t.Run("stepup_policy_upstream_unavailable_unmanaged_exempt_and_too_large", func(t *testing.T) {
		var mode atomic.Int32
		mc := &mockClient{
			evalFn: func(context.Context, CallerIdentity, egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error) {
				switch mode.Load() {
				case 0:
					return egresscallout.EvaluateResponse{
						Decision:        egresscallout.DecisionDeny,
						Code:            "APPROVAL_REQUIRED",
						Message:         "approval needed",
						ElevationID:     "elev-99",
						WWWAuthenticate: `Bearer realm="aiplex", elevation_id="elev-99"`,
					}, nil
				case 1:
					return egresscallout.EvaluateResponse{}, errors.New("connection refused")
				default:
					return egresscallout.EvaluateResponse{}, &APIError{Status: 403, Code: "TENANT_SUSPENDED", Message: "suspended"}
				}
			},
		}
		cfg := DefaultConfig()
		cfg.MaxRequestBodyBytes = 1024
		procClient := startTestGRPCServer(t, mc, cfg)

		// Step-up 403 preserves WWW-Authenticate and X-Aiplex-Elevation-Id.
		st1, err := procClient.Process(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_ = st1.Send(&extprocv3.ProcessingRequest{
			MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test"}),
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{
					Headers: makeHeaders(":authority", "api.openai.com", ":path", "/v1/chat/completions", ":method", "POST"),
				},
			},
		})
		_, _ = st1.Recv()
		_ = st1.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_RequestBody{
				RequestBody: &extprocv3.HttpBody{Body: []byte(`{"model":"gpt-4o"}`), EndOfStream: true},
			},
		})
		r1, err := st1.Recv()
		if err != nil {
			t.Fatal(err)
		}
		imm1 := r1.GetImmediateResponse()
		h1 := headerOptMap(imm1.GetHeaders().GetSetHeaders())
		if imm1.GetStatus().GetCode() != typev3.StatusCode_Forbidden || h1["x-aiplex-elevation-id"] != "elev-99" || !strings.Contains(h1["www-authenticate"], "elev-99") {
			t.Fatalf("unexpected step-up immediate response: status=%v hdrs=%+v", imm1.GetStatus(), h1)
		}

		// Upstream transport error -> 503 EGRESS_CALLOUT_UNAVAILABLE.
		mode.Store(1)
		st2, _ := procClient.Process(context.Background())
		_ = st2.Send(&extprocv3.ProcessingRequest{
			MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test"}),
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{
					Headers:     makeHeaders(":authority", "api.openai.com", ":path", "/v1/models", ":method", "GET"),
					EndOfStream: true,
				},
			},
		})
		r2, _ := st2.Recv()
		if r2.GetImmediateResponse().GetStatus().GetCode() != typev3.StatusCode_ServiceUnavailable ||
			headerOptMap(r2.GetImmediateResponse().GetHeaders().GetSetHeaders())["x-aiplex-error-code"] != "EGRESS_CALLOUT_UNAVAILABLE" {
			t.Fatalf("expected 503 EGRESS_CALLOUT_UNAVAILABLE, got %+v", r2)
		}

		// Unmanaged host -> 403 EGRESS_HOST_UNMANAGED.
		st3, _ := procClient.Process(context.Background())
		_ = st3.Send(&extprocv3.ProcessingRequest{
			MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test"}),
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{
					Headers: makeHeaders(":authority", "evil.example.com", ":path", "/v1/chat/completions", ":method", "POST"),
				},
			},
		})
		r3, _ := st3.Recv()
		if r3.GetImmediateResponse().GetStatus().GetCode() != typev3.StatusCode_Forbidden ||
			headerOptMap(r3.GetImmediateResponse().GetHeaders().GetSetHeaders())["x-aiplex-error-code"] != "EGRESS_HOST_UNMANAGED" {
			t.Fatalf("expected 403 EGRESS_HOST_UNMANAGED, got %+v", r3)
		}

		// Exempt host sts.googleapis.com -> untouched even without metadata and zero Evaluate calls.
		beforeEvalCount := len(mc.evalCalls)
		st4, _ := procClient.Process(context.Background())
		_ = st4.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{
					Headers: makeHeaders(":authority", "sts.googleapis.com", ":path", "/v1/token", ":method", "POST"),
				},
			},
		})
		r4, err := st4.Recv()
		if err != nil || r4.GetImmediateResponse() != nil || r4.GetRequestHeaders() == nil {
			t.Fatalf("expected clean pass for exempt auth host, got %+v err=%v", r4, err)
		}
		_ = st4.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_RequestBody{
				RequestBody: &extprocv3.HttpBody{Body: bytes.Repeat([]byte("a"), 2048), EndOfStream: true},
			},
		})
		r4b, err := st4.Recv()
		if err != nil || r4b.GetImmediateResponse() != nil || len(mc.evalCalls) != beforeEvalCount {
			t.Fatalf("expected exempt body untouched without Evaluate, got %+v err=%v evals=%d", r4b, err, len(mc.evalCalls))
		}

		// Body > MaxRequestBodyBytes -> 413 REQUEST_TOO_LARGE.
		st5, _ := procClient.Process(context.Background())
		_ = st5.Send(&extprocv3.ProcessingRequest{
			MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test"}),
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{
					Headers: makeHeaders(":authority", "api.openai.com", ":path", "/v1/chat/completions", ":method", "POST"),
				},
			},
		})
		_, _ = st5.Recv()
		_ = st5.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_RequestBody{
				RequestBody: &extprocv3.HttpBody{Body: bytes.Repeat([]byte("a"), 1025), EndOfStream: true},
			},
		})
		r5, _ := st5.Recv()
		if r5.GetImmediateResponse().GetStatus().GetCode() != typev3.StatusCode_PayloadTooLarge ||
			headerOptMap(r5.GetImmediateResponse().GetHeaders().GetSetHeaders())["x-aiplex-error-code"] != "REQUEST_TOO_LARGE" {
			t.Fatalf("expected 413 REQUEST_TOO_LARGE, got %+v", r5)
		}
	})
}

func TestServerAbortsTruncationsAndGzip(t *testing.T) {
	t.Run("midstream_disconnect_and_anthropic_truncation", func(t *testing.T) {
		settleCh := make(chan egresscallout.SettleRequest, 4)
		mc := &mockClient{settleDoneCh: settleCh}
		procClient := startTestGRPCServer(t, mc, DefaultConfig())

		// 1. Mid-stream cancel settles Aborted=true, UsageUnknown=true.
		ctx1, cancel1 := context.WithCancel(context.Background())
		st1, _ := procClient.Process(ctx1)
		_ = st1.Send(&extprocv3.ProcessingRequest{
			MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test"}),
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{
					Headers: makeHeaders(":authority", "api.anthropic.com", ":path", "/v1/messages", ":method", "POST"),
				},
			},
		})
		_, _ = st1.Recv()
		_ = st1.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_RequestBody{
				RequestBody: &extprocv3.HttpBody{Body: []byte(`{"model":"claude-sonnet-4-6","stream":true,"messages":[]}`), EndOfStream: true},
			},
		})
		_, _ = st1.Recv()
		_ = st1.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_ResponseHeaders{
				ResponseHeaders: &extprocv3.HttpHeaders{
					Headers: makeHeaders(":status", "200", "content-type", "text/event-stream", "x-envoy-upstream-service-time", "10"),
				},
			},
		})
		_, _ = st1.Recv()
		_ = st1.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_ResponseBody{
				ResponseBody: &extprocv3.HttpBody{Body: []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":50,\"output_tokens\":1}}}\n\n"), EndOfStream: false},
			},
		})
		_, _ = st1.Recv()
		cancel1()
		sr1 := <-settleCh
		if !sr1.Aborted || sr1.ObservedUsage == nil || !sr1.ObservedUsage.UsageUnknown || *sr1.ObservedUsage.InputTokens != 50 {
			t.Fatalf("expected Aborted=true UsageUnknown=true InputTokens=50 on cancel, got %+v", sr1)
		}

		// 2. Anthropic stream closing with EndOfStream=true after message_start only -> UsageUnknown=true.
		st2, _ := procClient.Process(context.Background())
		_ = st2.Send(&extprocv3.ProcessingRequest{
			MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test"}),
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{
					Headers: makeHeaders(":authority", "api.anthropic.com", ":path", "/v1/messages", ":method", "POST"),
				},
			},
		})
		_, _ = st2.Recv()
		_ = st2.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_RequestBody{
				RequestBody: &extprocv3.HttpBody{Body: []byte(`{"model":"claude-sonnet-4-6","stream":true,"messages":[]}`), EndOfStream: true},
			},
		})
		_, _ = st2.Recv()
		_ = st2.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_ResponseHeaders{
				ResponseHeaders: &extprocv3.HttpHeaders{
					Headers: makeHeaders(":status", "200", "content-type", "text/event-stream", "x-envoy-upstream-service-time", "10"),
				},
			},
		})
		_, _ = st2.Recv()
		_ = st2.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_ResponseBody{
				ResponseBody: &extprocv3.HttpBody{Body: []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":77,\"output_tokens\":1}}}\n\n"), EndOfStream: true},
			},
		})
		_, _ = st2.Recv()
		_ = st2.CloseSend()
		sr2 := <-settleCh
		if sr2.ObservedUsage == nil || !sr2.ObservedUsage.UsageUnknown || *sr2.ObservedUsage.InputTokens != 77 {
			t.Fatalf("expected UsageUnknown=true on truncated anthropic EndOfStream, got %+v", sr2)
		}
	})

	t.Run("pre_dispatch_abort_and_local_503_vs_upstream_503", func(t *testing.T) {
		abortCh := make(chan string, 2)
		settleCh := make(chan egresscallout.SettleRequest, 2)
		mc := &mockClientWithAbort{
			mockClient: &mockClient{settleDoneCh: settleCh},
			abortCh:    abortCh,
		}
		procClient := startTestGRPCServer(t, mc, DefaultConfig())

		// Local 503 (no x-envoy-upstream-service-time) -> calls PreDispatchAborter.
		stLocal, _ := procClient.Process(context.Background())
		_ = stLocal.Send(&extprocv3.ProcessingRequest{
			MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test"}),
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{
					Headers: makeHeaders(":authority", "api.openai.com", ":path", "/v1/chat/completions", ":method", "POST"),
				},
			},
		})
		_, _ = stLocal.Recv()
		_ = stLocal.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_RequestBody{
				RequestBody: &extprocv3.HttpBody{Body: []byte(`{"model":"gpt-4o"}`), EndOfStream: true},
			},
		})
		_, _ = stLocal.Recv()
		_ = stLocal.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_ResponseHeaders{
				ResponseHeaders: &extprocv3.HttpHeaders{
					Headers:     makeHeaders(":status", "503"),
					EndOfStream: true,
				},
			},
		})
		_, _ = stLocal.Recv()
		_ = stLocal.CloseSend()
		abortedID := <-abortCh
		if abortedID != "res-1" {
			t.Fatalf("expected AbortPreDispatch(res-1), got %q", abortedID)
		}

		// Upstream 503 (WITH x-envoy-upstream-service-time) -> calls Settle (not AbortPreDispatch).
		stUp, _ := procClient.Process(context.Background())
		_ = stUp.Send(&extprocv3.ProcessingRequest{
			MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test"}),
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{
					Headers: makeHeaders(":authority", "api.openai.com", ":path", "/v1/chat/completions", ":method", "POST"),
				},
			},
		})
		_, _ = stUp.Recv()
		_ = stUp.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_RequestBody{
				RequestBody: &extprocv3.HttpBody{Body: []byte(`{"model":"gpt-4o"}`), EndOfStream: true},
			},
		})
		_, _ = stUp.Recv()
		_ = stUp.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_ResponseHeaders{
				ResponseHeaders: &extprocv3.HttpHeaders{
					Headers:     makeHeaders(":status", "503", "x-envoy-upstream-service-time", "14"),
					EndOfStream: true,
				},
			},
		})
		_, _ = stUp.Recv()
		_ = stUp.CloseSend()
		srUp := <-settleCh
		if srUp.HTTPStatus != 503 || srUp.Aborted {
			t.Fatalf("expected upstream 503 settle (Aborted=false), got %+v", srUp)
		}

		// Direct streamState unit check for !allowSent path triggering AbortPreDispatch.
		directAbortCh := make(chan string, 1)
		srv, err := NewServer(&mockClientWithAbort{mockClient: &mockClient{}, abortCh: directAbortCh}, DefaultConfig())
		if err != nil {
			t.Fatal(err)
		}
		failingStream := &failingSendStream{
			ctx: context.Background(),
			msgs: []*extprocv3.ProcessingRequest{
				{
					MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test"}),
					Request: &extprocv3.ProcessingRequest_RequestHeaders{
						RequestHeaders: &extprocv3.HttpHeaders{
							Headers:     makeHeaders(":authority", "api.openai.com", ":path", "/v1/models", ":method", "GET"),
							EndOfStream: true,
						},
					},
				},
			},
		}
		if err := srv.Process(failingStream); err == nil {
			t.Fatal("expected stream.Send error")
		}
		if got := <-directAbortCh; got != "res-1" {
			t.Fatalf("expected AbortPreDispatch on !allowSent, got %q", got)
		}
	})

	t.Run("bounded_gzip_and_gzip_bomb_and_overflow", func(t *testing.T) {
		settleCh := make(chan egresscallout.SettleRequest, 4)
		mc := &mockClient{settleDoneCh: settleCh}
		cfg := DefaultConfig()
		cfg.MaxUnaryUsageBytes = 512
		procClient := startTestGRPCServer(t, mc, cfg)

		gzipBytes := func(raw []byte) []byte {
			var buf bytes.Buffer
			zw := gzip.NewWriter(&buf)
			_, _ = zw.Write(raw)
			_ = zw.Close()
			return buf.Bytes()
		}

		runUnary := func(encoding string, body []byte) egresscallout.SettleRequest {
			st, err := procClient.Process(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			_ = st.Send(&extprocv3.ProcessingRequest{
				MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test"}),
				Request: &extprocv3.ProcessingRequest_RequestHeaders{
					RequestHeaders: &extprocv3.HttpHeaders{
						Headers: makeHeaders(":authority", "api.openai.com", ":path", "/v1/chat/completions", ":method", "POST"),
					},
				},
			})
			_, _ = st.Recv()
			_ = st.Send(&extprocv3.ProcessingRequest{
				Request: &extprocv3.ProcessingRequest_RequestBody{
					RequestBody: &extprocv3.HttpBody{Body: []byte(`{"model":"gpt-4o"}`), EndOfStream: true},
				},
			})
			_, _ = st.Recv()
			_ = st.Send(&extprocv3.ProcessingRequest{
				Request: &extprocv3.ProcessingRequest_ResponseHeaders{
					ResponseHeaders: &extprocv3.HttpHeaders{
						Headers: makeHeaders(":status", "200", "content-type", "application/json", "content-encoding", encoding, "x-envoy-upstream-service-time", "5"),
					},
				},
			})
			_, _ = st.Recv()
			_ = st.Send(&extprocv3.ProcessingRequest{
				Request: &extprocv3.ProcessingRequest_ResponseBody{
					ResponseBody: &extprocv3.HttpBody{Body: body, EndOfStream: true},
				},
			})
			_, _ = st.Recv()
			_ = st.CloseSend()
			return <-settleCh
		}

		// 1. Valid gzip unary JSON -> exact usage extracted.
		srOK := runUnary("gzip", gzipBytes([]byte(`{"usage":{"prompt_tokens":21,"completion_tokens":9,"total_tokens":30}}`)))
		if srOK.ObservedUsage == nil || srOK.ObservedUsage.UsageUnknown || *srOK.ObservedUsage.TotalTokens != 30 {
			t.Fatalf("expected valid gzip usage TotalTokens=30, got %+v", srOK.ObservedUsage)
		}

		// 2. Gzip bomb (compressed < 512B, decompressed > 2*512B) -> UsageUnknown=true.
		bombPayload := []byte(`{"usage":{"prompt_tokens":1,"completion_tokens":1},"pad":"` + strings.Repeat("A", 4096) + `"}`)
		gzBomb := gzipBytes(bombPayload)
		if len(gzBomb) > cfg.MaxUnaryUsageBytes {
			t.Fatalf("expected compressed gzip bomb <= %d bytes, got %d", cfg.MaxUnaryUsageBytes, len(gzBomb))
		}
		srBomb := runUnary("gzip", gzBomb)
		if srBomb.ObservedUsage == nil || !srBomb.ObservedUsage.UsageUnknown {
			t.Fatalf("expected UsageUnknown=true for gzip bomb, got %+v", srBomb.ObservedUsage)
		}

		// 3. Unary overflow (> MaxUnaryUsageBytes) -> UsageUnknown=true.
		srOver := runUnary("", bytes.Repeat([]byte(" "), 600))
		if srOver.ObservedUsage == nil || !srOver.ObservedUsage.UsageUnknown {
			t.Fatalf("expected UsageUnknown=true for unary overflow, got %+v", srOver.ObservedUsage)
		}

		// 4. Unknown encoding (br) -> UsageUnknown=true.
		srBr := runUnary("br", []byte("compressed-bytes"))
		if srBr.ObservedUsage == nil || !srBr.ObservedUsage.UsageUnknown {
			t.Fatalf("expected UsageUnknown=true for unsupported content-encoding, got %+v", srBr.ObservedUsage)
		}
	})
}

type failingSendStream struct {
	grpc.ServerStream
	ctx  context.Context
	msgs []*extprocv3.ProcessingRequest
	idx  int
}

func (f *failingSendStream) Context() context.Context { return f.ctx }

func (f *failingSendStream) Recv() (*extprocv3.ProcessingRequest, error) {
	if f.idx >= len(f.msgs) {
		return nil, io.EOF
	}
	m := f.msgs[f.idx]
	f.idx++
	return m, nil
}

func (f *failingSendStream) Send(*extprocv3.ProcessingResponse) error {
	return errors.New("broken stream")
}

func TestHTTPClientDoesNotFollowRedirectsOrLeakCookies(t *testing.T) {
	var targetHits atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	var redirectorCookies []string
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ck := r.Header.Get("Cookie"); ck != "" {
			redirectorCookies = append(redirectorCookies, ck)
		}
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "secret-cookie", Path: "/"})
		http.Redirect(w, r, redirectTarget.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	callerHTTP := &http.Client{Timeout: 3 * time.Second, Jar: jar}
	client, err := NewHTTPClient(HTTPClientConfig{
		BaseURL:                   redirector.URL,
		HTTPClient:                callerHTTP,
		StaticBearerToken:         "corp-static-secret",
		AllowNonHumanWorkloadMode: true,
	})
	if err != nil {
		t.Fatalf("NewHTTPClient: %v", err)
	}
	caller := CallerIdentity{PrincipalID: "alice", IAPJWT: "iap-secret-token"}
	req := egresscallout.EvaluateRequest{ProxyID: "p1", DestinationHost: "api.openai.com", DestinationPath: "/v1/chat/completions", Method: "POST", WireFormat: egresscallout.WireOpenAI}

	if _, evalErr := client.Evaluate(context.Background(), caller, req); evalErr == nil {
		t.Fatal("expected 307 redirect not to succeed")
	}
	if _, evalErr := client.Evaluate(context.Background(), caller, req); evalErr == nil {
		t.Fatal("expected second request after 307 also to fail closed")
	}
	if targetHits.Load() != 0 {
		t.Fatalf("HTTPClient followed 307 redirect to external target (%d hits), leaking IAP/Bearer headers", targetHits.Load())
	}
	if len(redirectorCookies) != 0 {
		t.Fatalf("HTTPClient replayed cookies across requests: %v", redirectorCookies)
	}
}

func TestExtractVerifiedCallerDeepNestingAndSecondarySAMasking(t *testing.T) {
	t.Run("secondary_google_iap_sa_masks_nothing", func(t *testing.T) {
		extSt, _ := structpb.NewStruct(map[string]any{
			"principal_id":  "11223344",
			"email":         "alias@acme.test",
			"workload_kind": "user",
		})
		iapSt, _ := structpb.NewStruct(map[string]any{
			"google_iap": map[string]any{
				"sub":   "11223344",
				"email": "shared-proxy@proj.iam.gserviceaccount.com",
			},
		})
		meta := &corev3.Metadata{FilterMetadata: map[string]*structpb.Struct{
			"envoy.filters.http.ext_authz": extSt,
			"envoy.filters.http.jwt_authn": iapSt,
		}}
		_, deny := ExtractVerifiedCaller(meta, nil, Config{AllowNonHumanWorkloadMode: false})
		if deny == nil || deny.Code != "SHARED_PROXY_SA_FORBIDDEN" {
			t.Fatalf("secondary google_iap SA signal was masked: deny=%+v", deny)
		}
	})

	t.Run("same_namespace_alphabetical_sibling_cannot_mask_sa", func(t *testing.T) {
		st, _ := structpb.NewStruct(map[string]any{
			"a_provider": map[string]any{
				"principal_id": "user-1",
				"email":        "alias@acme.test",
			},
			"google_iap": map[string]any{
				"sub":   "11223344",
				"email": "proxy-runner@corp.internal",
			},
		})
		meta := &corev3.Metadata{FilterMetadata: map[string]*structpb.Struct{
			"envoy.filters.http.jwt_authn": st,
		}}
		_, deny := ExtractVerifiedCaller(meta, nil, Config{
			ProxyServiceAccount:       "proxy-runner@corp.internal",
			AllowNonHumanWorkloadMode: false,
		})
		if deny == nil || deny.Code != "SHARED_PROXY_SA_FORBIDDEN" {
			t.Fatalf("sibling map masked ProxyServiceAccount signal: deny=%+v", deny)
		}
	})

	t.Run("depth2_nested_verified_jwt_claims_extracted_and_sa_checked", func(t *testing.T) {
		st, _ := structpb.NewStruct(map[string]any{
			"verified_jwt": map[string]any{
				"claims": map[string]any{
					"sub":   "deep-alice",
					"email": "deep-alice@acme.test",
				},
			},
		})
		meta := &corev3.Metadata{FilterMetadata: map[string]*structpb.Struct{
			"envoy.filters.http.jwt_authn": st,
		}}
		id, deny := ExtractVerifiedCaller(meta, nil, Config{})
		if deny != nil || id.PrincipalID != "deep-alice" {
			t.Fatalf("depth-2 verified_jwt.claims failed: id=%+v deny=%+v", id, deny)
		}

		stSA, _ := structpb.NewStruct(map[string]any{
			"verified_jwt": map[string]any{
				"claims": map[string]any{
					"sub":   "deep-sa",
					"email": "runner@proj.iam.gserviceaccount.com",
				},
			},
		})
		_, denySA := ExtractVerifiedCaller(&corev3.Metadata{
			FilterMetadata: map[string]*structpb.Struct{"envoy.filters.http.jwt_authn": stSA},
		}, nil, Config{AllowNonHumanWorkloadMode: false})
		if denySA == nil || denySA.Code != "SHARED_PROXY_SA_FORBIDDEN" {
			t.Fatalf("depth-2 SA signal missed: deny=%+v", denySA)
		}
	})
}

func TestExtProcStripsQueryCredentialsFromDestinationPath(t *testing.T) {
	mc := &mockClient{}
	proc := startTestGRPCServer(t, mc, Config{ProxyID: "p-q"})
	st, err := proc.Process(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	meta := makeExtAuthzMeta(map[string]any{"principal_id": "alice"})
	if err := st.Send(&extprocv3.ProcessingRequest{
		MetadataContext: meta,
		Request: &extprocv3.ProcessingRequest_RequestHeaders{
			RequestHeaders: &extprocv3.HttpHeaders{Headers: makeHeaders(
				":authority", "generativelanguage.googleapis.com",
				":method", "POST",
				":path", "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse&key=AIzaSecretQueryCred",
				strings.ToLower(egresscallout.ProcessAssertionHeader), "mock-process-token",
			)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	recv, err := st.Recv()
	if err != nil {
		t.Fatal(err)
	}
	headers := recv.GetRequestHeaders().GetResponse().GetHeaderMutation().GetRemoveHeaders()
	if len(headers) != 1 || headers[0] != strings.ToLower(egresscallout.ProcessAssertionHeader) {
		t.Fatalf("process assertion was not stripped: %v", headers)
	}
	if err := st.Send(&extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_RequestBody{
			RequestBody: &extprocv3.HttpBody{Body: []byte(`{"contents":[]}`), EndOfStream: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Recv(); err != nil {
		t.Fatal(err)
	}
	_ = st.CloseSend()
	mc.mu.Lock()
	defer mc.mu.Unlock()
	if len(mc.evalCalls) != 1 {
		t.Fatalf("expected 1 Evaluate call, got %d", len(mc.evalCalls))
	}
	if strings.Contains(mc.evalCalls[0].DestinationPath, "?") || strings.Contains(mc.evalCalls[0].DestinationPath, "AIzaSecretQueryCred") {
		t.Fatalf("DestinationPath leaked query string/credentials: %q", mc.evalCalls[0].DestinationPath)
	}
	queryHash := sha256.Sum256([]byte("alt=sse&key=AIzaSecretQueryCred"))
	if caller := mc.evalCallers[0]; caller.ProcessAssertion != "mock-process-token" || caller.ProcessQueryDigest != hex.EncodeToString(queryHash[:]) {
		t.Fatal("expected process assertion and exact query digest")
	}
}

func TestRequireBAICTokenBudgetHostValidation(t *testing.T) {
	for _, cfg := range []Config{
		{ExemptAuthHosts: []string{"BusinessAICode.googleapis.com:443"}},
		{ExemptAuthHosts: []string{"antigravity.google"}},
		{HostWireOverrides: map[string]string{"businessaicode.us.rep.googleapis.com:443": egresscallout.WireOpenAI}},
		{HostWireOverrides: map[string]string{"bridge.test": egresscallout.WireBusinessAICode}, ExemptAuthHosts: []string{"bridge.test"}},
	} {
		cfg.RequireBAICTokenBudget = true
		if _, err := NewServer(&mockClient{}, cfg); err == nil || !strings.Contains(err.Error(), "require_baic_token_budget") {
			t.Fatalf("expected BAIC config error, got %v", err)
		}
	}
}

func TestRequireBAICTokenBudget(t *testing.T) {
	const (
		host = "businessaicode.googleapis.com"
		path = "/v1beta/projects/p/locations/global:"
		body = `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[]}`
	)
	legacy := egresscallout.EvaluateResponse{Decision: egresscallout.DecisionAllow, ReservationID: "r", BudgetIDs: []string{"request-count"}}
	protected := legacy
	protected.BAICTokenBudget = true
	denied := egresscallout.EvaluateResponse{Decision: egresscallout.DecisionDeny, Code: "QUOTA_EXCEEDED"}
	for _, tc := range []struct {
		name, host, path, body     string
		response                   egresscallout.EvaluateResponse
		disabled, partial, require bool
		wantCode                   string
	}{
		{name: "opt-in", host: host, path: path + "generateContent", body: body, response: legacy, disabled: true},
		{name: "regional stream", host: "BusinessAICode.us.rep.googleapis.com:443", path: path + "streamGenerateContent?alt=sse", body: body, response: protected, require: true},
		{name: "request budget only", host: host, path: path + "generateContent?op=fetchConfig", body: body, response: legacy, require: true, wantCode: "BAIC_TOKEN_BUDGET_REQUIRED"},
		{name: "BAIC via Web", host: "antigravity.google", path: path + "generateContent", body: body, response: legacy, require: true, wantCode: "BAIC_TOKEN_BUDGET_REQUIRED"},
		{name: "custom BAIC host", host: "bridge.test", path: path + "generateContent", body: body, response: legacy, require: true, wantCode: "BAIC_TOKEN_BUDGET_REQUIRED"},
		{name: "exhausted", host: host, path: path + "generateContent", body: body, response: denied, require: true, wantCode: "QUOTA_EXCEEDED"},
		{name: "admin controls", host: host, path: path + "fetchConfig", response: legacy},
		{name: "other wire", host: "api.openai.com", path: "/v1/responses", body: `{"model":"test"}`, response: legacy},
		{name: "invalid route", host: host, path: path + "unknown", body: body, response: legacy, wantCode: "INVALID_REQUEST"},
		{name: "streamed request", host: host, path: path + "generateContent", body: body, response: protected, partial: true, wantCode: "INVALID_REQUEST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &mockClientWithAbort{mockClient: &mockClient{evalFn: func(context.Context, CallerIdentity, egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error) {
				return tc.response, nil
			}}}
			cfg := DefaultConfig()
			cfg.RequireBAICTokenBudget = !tc.disabled
			cfg.HostWireOverrides = map[string]string{"bridge.test": egresscallout.WireBusinessAICode}
			srv, err := NewServer(client, cfg)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			st := &streamState{cfg: srv.cfg, client: client}
			method := "POST"
			if tc.body == "" {
				method = "GET"
			}
			meta := makeExtAuthzMeta(map[string]any{"principal_id": "alice"})
			resp, done, err := st.handleRequestHeaders(ctx, meta, &extprocv3.HttpHeaders{
				Headers:     makeHeaders(":authority", tc.host, ":path", tc.path, ":method", method),
				EndOfStream: tc.body == "",
			})
			if !done && err == nil && tc.body != "" {
				resp, done, err = st.handleRequestBody(ctx, &extprocv3.HttpBody{Body: []byte(tc.body), EndOfStream: !tc.partial})
			}
			if err != nil || done != (tc.wantCode != "") || resp.GetImmediateResponse().GetDetails() != tc.wantCode || st.pendingAllowSent != !done {
				t.Fatalf("unexpected decision: %+v done=%t err=%v", resp, done, err)
			}
			if tc.wantCode == "INVALID_REQUEST" {
				if len(client.evalCalls) != 0 {
					t.Fatal("evaluated invalid request")
				}
				return
			}
			if len(client.evalCalls) != 1 || client.evalCalls[0].RequireBAICTokenBudget != tc.require {
				t.Fatalf("unexpected evaluation: %+v", client.evalCalls)
			}
			if done {
				st.cleanup(ctx)
				if tc.wantCode == "BAIC_TOKEN_BUDGET_REQUIRED" {
					if len(client.abortCalls) != 1 || client.abortCalls[0] != "r" || resp.GetImmediateResponse().GetStatus().GetCode() != typev3.StatusCode_Forbidden {
						t.Fatalf("unconfirmed hold was not refused and aborted: %+v, %v", resp, client.abortCalls)
					}
				} else if len(client.abortCalls) != 0 {
					t.Fatal("unexpected abort on denial")
				}
			}
		})
	}
}

func TestRateLimitIsNotBudgetExhaustion(t *testing.T) {
	st := streamState{wireFormat: egresscallout.WireOpenAI}
	resp := st.buildEvaluateDenyResponse(egresscallout.EvaluateResponse{
		Code: "QUOTA_RATE_EXHAUSTED", RetryAfterSeconds: 7,
	}, nil)
	hdrs := headerOptMap(resp.GetHeaders().GetSetHeaders())
	if hdrs["retry-after"] != "7" || hdrs["x-should-retry"] != "" ||
		strings.Contains(string(resp.GetBody()), "insufficient_quota") || !strings.Contains(string(resp.GetBody()), "quota_rate_exhausted") {
		t.Fatalf("temporary rate limit misclassified: %v %s", hdrs, resp.GetBody())
	}
}

func TestLegacyQuotaCapRemainsFinalWithoutOfferingCredit(t *testing.T) {
	st := streamState{wireFormat: egresscallout.WireOpenAI}
	resp := st.buildEvaluateDenyResponse(egresscallout.EvaluateResponse{
		Decision: egresscallout.DecisionDeny, Code: "QUOTA_EXCEEDED",
		Message: "egress quota exceeded", RetryAfterSeconds: 60,
		SelfServiceTopUpURL: "https://example.org/topup",
	}, nil)
	headers := headerOptMap(resp.GetHeaders().GetSetHeaders())
	body := string(resp.GetBody())
	if headers["x-aiplex-error-code"] != "QUOTA_EXCEEDED" || headers["retry-after"] != "60" ||
		headers["x-should-retry"] != "false" || !strings.Contains(body, "insufficient_quota") {
		t.Fatalf("legacy quota cap lost its final refusal: %v %s", headers, body)
	}
	if headers["x-aiplex-top-up-url"] != "" || headers["link"] != "" || strings.Contains(body, "topup") {
		t.Fatalf("generic quota cap offered a budget top-up: %v %s", headers, body)
	}
}
