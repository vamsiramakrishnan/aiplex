package extproc

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
)

func TestScopeInvariantsSingleHopNoFailoverNoCacheInjectionNoOAuthProxying(t *testing.T) {
	t.Run("preserves client OAuth headers and never injects failover or cache breakpoints", func(t *testing.T) {
		mc := &mockClient{
			evalFn: func(_ context.Context, _ CallerIdentity, req egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error) {
				// Even if a downstream mock returns TransformedBody, AllowRequestTransform=false
				// must prevent body rewriting so ext_proc stays strictly within admission/policy/telemetry.
				return egresscallout.EvaluateResponse{
					Decision:        egresscallout.DecisionAllow,
					ReservationID:   "res-scope-1",
					TransformedBody: json.RawMessage(`{"model":"gpt-4o","cache_control":{"type":"ephemeral"}}`),
				}, nil
			},
			settleFn: func(_ context.Context, _ CallerIdentity, req egresscallout.SettleRequest) (egresscallout.SettleResponse, error) {
				return egresscallout.SettleResponse{Settled: true}, nil
			},
		}
		cfg := DefaultConfig()
		cfg.AllowRequestTransform = false
		cfg.IdentityHeader = "x-aiplex-caller-assertion"
		client := startTestGRPCServer(t, mc, cfg)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stream, err := client.Process(ctx)
		if err != nil {
			t.Fatalf("Process: %v", err)
		}

		// 1. Request headers: strip only IdentityHeader, never touch Authorization / :authority / :path.
		reqHdrs := makeHeaders(
			":authority", "businessaicode.googleapis.com",
			":method", http.MethodPost,
			":path", "/v1beta/projects/p/locations/global:generateContent",
			"authorization", "Bearer ya29.native-client-oauth-secret",
			"x-aiplex-caller-assertion", "internal-jwt-assertion",
		)
		if err := stream.Send(&extprocv3.ProcessingRequest{
			MetadataContext: makeExtAuthzMeta(map[string]any{
				"tenant_id":    "tenant",
				"principal_id": "alice@example.com",
			}),
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{Headers: reqHdrs, EndOfStream: false},
			},
		}); err != nil {
			t.Fatalf("send RequestHeaders: %v", err)
		}
		hdrResp, err := stream.Recv()
		if err != nil {
			t.Fatalf("recv RequestHeaders: %v", err)
		}
		cr := hdrResp.GetRequestHeaders().GetResponse()
		if hm := cr.GetHeaderMutation(); hm != nil {
			for _, set := range hm.GetSetHeaders() {
				k := strings.ToLower(set.GetHeader().GetKey())
				if k == "authorization" || k == ":authority" || k == ":path" || k == "x-goog-api-key" || k == "x-api-key" {
					t.Fatalf("ext_proc must never rewrite %q header", k)
				}
			}
			var strippedIdentity bool
			for _, rem := range hm.GetRemoveHeaders() {
				if strings.EqualFold(rem, "authorization") {
					t.Fatal("ext_proc must never strip native client authorization header")
				}
				if strings.EqualFold(rem, cfg.IdentityHeader) {
					strippedIdentity = true
				}
			}
			if !strippedIdentity {
				t.Fatalf("expected configured identity header %q to be stripped", cfg.IdentityHeader)
			}
		}

		// 2. Request body: with AllowRequestTransform=false, no body mutation occurs (no cache_control or model picker rewrite).
		if err := stream.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_RequestBody{
				RequestBody: &extprocv3.HttpBody{
					Body:        []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"aicode":{"experience":"gemini-2.5-pro"}}`),
					EndOfStream: true,
				},
			},
		}); err != nil {
			t.Fatalf("send RequestBody: %v", err)
		}
		bodyResp, err := stream.Recv()
		if err != nil {
			t.Fatalf("recv RequestBody: %v", err)
		}
		bodyCR := bodyResp.GetRequestBody().GetResponse()
		if bodyCR.GetBodyMutation() != nil {
			t.Fatalf("unexpected request body mutation when AllowRequestTransform=false: %v", bodyCR.GetBodyMutation())
		}

		// 3. Response headers & oversized body (> MaxUnaryUsageBytes): passes response chunks untouched and records UsageUnknown=true without retrying another backend.
		if err := stream.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_ResponseHeaders{
				ResponseHeaders: &extprocv3.HttpHeaders{
					Headers: &corev3.HeaderMap{Headers: []*corev3.HeaderValue{
						{Key: ":status", RawValue: []byte("200")},
						{Key: "content-type", RawValue: []byte("application/json")},
						{Key: "x-envoy-upstream-service-time", RawValue: []byte("12")},
					}},
				},
			},
		}); err != nil {
			t.Fatalf("send ResponseHeaders: %v", err)
		}
		if _, err := stream.Recv(); err != nil {
			t.Fatalf("recv ResponseHeaders: %v", err)
		}

		oversized := make([]byte, cfg.MaxUnaryUsageBytes+64)
		for i := range oversized {
			oversized[i] = ' '
		}
		if err := stream.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_ResponseBody{
				ResponseBody: &extprocv3.HttpBody{Body: oversized, EndOfStream: true},
			},
		}); err != nil {
			t.Fatalf("send ResponseBody: %v", err)
		}
		rbResp, err := stream.Recv()
		if err != nil {
			t.Fatalf("recv ResponseBody: %v", err)
		}
		if rbResp.GetResponseBody().GetResponse().GetBodyMutation() != nil {
			t.Fatal("ext_proc must never mutate response body bytes")
		}
		_ = stream.CloseSend()

		mc.mu.Lock()
		defer mc.mu.Unlock()
		if len(mc.evalCalls) != 1 {
			t.Fatalf("expected single-hop Evaluate call, got %d", len(mc.evalCalls))
		}
		if len(mc.settleCalls) != 1 || mc.settleCalls[0].ObservedUsage == nil || !mc.settleCalls[0].ObservedUsage.UsageUnknown {
			t.Fatalf("expected oversized unary response to settle UsageUnknown=true cleanly, got %+v", mc.settleCalls)
		}
	})

	t.Run("exempt OAuth token hosts bypass evaluate and settle without inspecting credentials", func(t *testing.T) {
		mc := &mockClient{}
		client := startTestGRPCServer(t, mc, DefaultConfig())
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stream, err := client.Process(ctx)
		if err != nil {
			t.Fatalf("Process: %v", err)
		}
		if err := stream.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{
					Headers: makeHeaders(
						":authority", "oauth2.googleapis.com",
						":method", http.MethodPost,
						":path", "/token",
					),
					EndOfStream: true,
				},
			},
		}); err != nil {
			t.Fatalf("send exempt host: %v", err)
		}
		resp, err := stream.Recv()
		if err != nil {
			t.Fatalf("recv exempt host: %v", err)
		}
		if resp.GetImmediateResponse() != nil {
			t.Fatalf("exempt OAuth host must pass through, got immediate response: %v", resp.GetImmediateResponse())
		}
		_ = stream.CloseSend()
		mc.mu.Lock()
		defer mc.mu.Unlock()
		if len(mc.evalCalls) != 0 || len(mc.settleCalls) != 0 {
			t.Fatalf("exempt auth host must not invoke evaluate/settle, got eval=%d settle=%d", len(mc.evalCalls), len(mc.settleCalls))
		}
	})
}
