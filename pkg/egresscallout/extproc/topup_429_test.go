package extproc

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
)

func TestTopUpExtProcQuota429HeadersAndWireBodies(t *testing.T) {
	topUpURL := "https://portal.example.com/me/budgets?request_topup=1&budget_id=seat-eng"

	cases := []struct {
		name      string
		host      string
		path      string
		reqBody   string
		checkBody func(t *testing.T, body map[string]any)
	}{
		{
			name:    "openai",
			host:    "api.openai.com",
			path:    "/v1/chat/completions",
			reqBody: `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`,
			checkBody: func(t *testing.T, body map[string]any) {
				t.Helper()
				errObj, _ := body["error"].(map[string]any)
				if errObj == nil || errObj["self_service_topup_url"] != topUpURL || errObj["code"] != "insufficient_quota" {
					t.Fatalf("unexpected openai 429 body: %#v", body)
				}
			},
		},
		{
			name:    "anthropic",
			host:    "api.anthropic.com",
			path:    "/v1/messages",
			reqBody: `{"model":"claude-sonnet-4-5","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`,
			checkBody: func(t *testing.T, body map[string]any) {
				t.Helper()
				errObj, _ := body["error"].(map[string]any)
				if errObj == nil || errObj["self_service_topup_url"] != topUpURL || errObj["type"] != "rate_limit_error" {
					t.Fatalf("unexpected anthropic 429 body: %#v", body)
				}
			},
		},
		{
			name:    "genai",
			host:    "generativelanguage.googleapis.com",
			path:    "/v1beta/models/gemini-2.5-pro:generateContent",
			reqBody: `{"contents":[{"parts":[{"text":"hi"}]}]}`,
			checkBody: func(t *testing.T, body map[string]any) {
				t.Helper()
				errObj, _ := body["error"].(map[string]any)
				details, _ := errObj["details"].([]any)
				if len(details) == 0 {
					t.Fatalf("genai 429 missing error details: %#v", body)
				}
				info, _ := details[0].(map[string]any)
				meta, _ := info["metadata"].(map[string]any)
				if meta == nil || meta["self_service_topup_url"] != topUpURL || meta["retryable"] != "false" {
					t.Fatalf("unexpected genai 429 metadata: %#v", body)
				}
			},
		},
		{
			name:    "businessaicode",
			host:    "businessaicode.googleapis.com",
			path:    "/v1beta/projects/p1/locations/global:generateContent",
			reqBody: `{"model":"gemini-2.5-pro","contents":[{"parts":[{"text":"hi"}]}]}`,
			checkBody: func(t *testing.T, body map[string]any) {
				t.Helper()
				errObj, _ := body["error"].(map[string]any)
				details, _ := errObj["details"].([]any)
				if len(details) == 0 {
					t.Fatalf("baic 429 missing error details: %#v", body)
				}
				info, _ := details[0].(map[string]any)
				meta, _ := info["metadata"].(map[string]any)
				if meta == nil || meta["self_service_topup_url"] != topUpURL || meta["retryable"] != "false" {
					t.Fatalf("unexpected baic 429 metadata: %#v", body)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mc := &mockClient{
				evalFn: func(context.Context, CallerIdentity, egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error) {
					return egresscallout.EvaluateResponse{
						Decision:            egresscallout.DecisionDeny,
						Code:                "QUOTA_BUDGET_EXHAUSTED",
						Message:             "budget exhausted; request a top-up at " + topUpURL,
						RetryAfterSeconds:   120,
						SelfServiceTopUpURL: topUpURL,
					}, nil
				},
			}
			cfg := Config{
				ProxyID:        "proxy-topup",
				IdentityHeader: "x-aiplex-caller-jwt",
			}
			client := startTestGRPCServer(t, mc, cfg)
			stream, err := client.Process(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			meta := makeExtAuthzMeta(map[string]any{
				"principal_id": "alice@acme.test",
				"tenant_id":    "tenant-1",
			})
			if err := stream.Send(&extprocv3.ProcessingRequest{
				MetadataContext: meta,
				Request: &extprocv3.ProcessingRequest_RequestHeaders{
					RequestHeaders: &extprocv3.HttpHeaders{
						Headers: makeHeaders(
							":authority", tc.host,
							":path", tc.path,
							":method", "POST",
							"x-aiplex-caller-jwt", "Bearer tok-user",
						),
						EndOfStream: false,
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
					RequestBody: &extprocv3.HttpBody{
						Body:        []byte(tc.reqBody),
						EndOfStream: true,
					},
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
				t.Fatalf("expected 429 ImmediateResponse, got %+v", resp)
			}
			hdrs := headerOptMap(imm.GetHeaders().GetSetHeaders())
			if hdrs["x-aiplex-top-up-url"] != topUpURL {
				t.Fatalf("x-aiplex-top-up-url = %q, want %q", hdrs["x-aiplex-top-up-url"], topUpURL)
			}
			wantLink := fmt.Sprintf(`<%s>; rel="quota-topup"`, topUpURL)
			if hdrs["link"] != wantLink {
				t.Fatalf("link = %q, want %q", hdrs["link"], wantLink)
			}
			if hdrs["x-should-retry"] != "false" || hdrs["retry-after"] != "120" {
				t.Fatalf("unexpected retry headers: %+v", hdrs)
			}
			var body map[string]any
			if err := json.Unmarshal(imm.GetBody(), &body); err != nil {
				t.Fatalf("decode body: %v (%s)", err, string(imm.GetBody()))
			}
			tc.checkBody(t, body)
		})
	}
}

func TestTopUpExtProcSuppressesUnsafeAndNon429URL(t *testing.T) {
	// 1. Unsafe javascript: URL on 429 must be suppressed from headers and body.
	mcUnsafe := &mockClient{
		evalFn: func(context.Context, CallerIdentity, egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error) {
			return egresscallout.EvaluateResponse{
				Decision:            egresscallout.DecisionDeny,
				Code:                "QUOTA_BUDGET_EXHAUSTED",
				Message:             "budget exhausted",
				RetryAfterSeconds:   30,
				SelfServiceTopUpURL: "javascript:alert(1)",
			}, nil
		},
	}
	cfg := Config{ProxyID: "proxy-topup-safe", IdentityHeader: "x-aiplex-caller-jwt"}
	client := startTestGRPCServer(t, mcUnsafe, cfg)
	stream, err := client.Process(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	meta := makeExtAuthzMeta(map[string]any{
		"principal_id": "alice@acme.test",
		"tenant_id":    "tenant-1",
	})
	if err := stream.Send(&extprocv3.ProcessingRequest{
		MetadataContext: meta,
		Request: &extprocv3.ProcessingRequest_RequestHeaders{
			RequestHeaders: &extprocv3.HttpHeaders{
				Headers: makeHeaders(
					":authority", "api.openai.com",
					":path", "/v1/chat/completions",
					":method", "POST",
					"x-aiplex-caller-jwt", "Bearer tok-user",
				),
				EndOfStream: false,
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
			RequestBody: &extprocv3.HttpBody{
				Body:        []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
				EndOfStream: true,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	resp, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	imm := resp.GetImmediateResponse()
	hdrs := headerOptMap(imm.GetHeaders().GetSetHeaders())
	if hdrs["x-aiplex-top-up-url"] != "" || hdrs["link"] != "" || strings.Contains(string(imm.GetBody()), "javascript:") {
		t.Fatalf("unsafe top-up URL leaked: hdrs=%+v body=%s", hdrs, string(imm.GetBody()))
	}

	// 2. Non-429 (403 policy deny) must NOT emit top-up URL headers or JSON fields.
	mcPolicy := &mockClient{
		evalFn: func(context.Context, CallerIdentity, egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error) {
			return egresscallout.EvaluateResponse{
				Decision:            egresscallout.DecisionDeny,
				Code:                "ACCESS_POLICY_DENIED",
				Message:             "denied",
				SelfServiceTopUpURL: "https://portal.example.com/me/budgets",
			}, nil
		},
	}
	client2 := startTestGRPCServer(t, mcPolicy, cfg)
	stream2, err := client2.Process(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream2.Send(&extprocv3.ProcessingRequest{
		MetadataContext: meta,
		Request: &extprocv3.ProcessingRequest_RequestHeaders{
			RequestHeaders: &extprocv3.HttpHeaders{
				Headers: makeHeaders(
					":authority", "api.openai.com",
					":path", "/v1/chat/completions",
					":method", "POST",
					"x-aiplex-caller-jwt", "Bearer tok-user",
				),
				EndOfStream: false,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream2.Recv(); err != nil {
		t.Fatal(err)
	}
	if err := stream2.Send(&extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_RequestBody{
			RequestBody: &extprocv3.HttpBody{
				Body:        []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
				EndOfStream: true,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	resp2, err := stream2.Recv()
	if err != nil {
		t.Fatal(err)
	}
	imm2 := resp2.GetImmediateResponse()
	hdrs2 := headerOptMap(imm2.GetHeaders().GetSetHeaders())
	if imm2.GetStatus().GetCode() != typev3.StatusCode_Forbidden || hdrs2["x-aiplex-top-up-url"] != "" || strings.Contains(string(imm2.GetBody()), "self_service_topup_url") {
		t.Fatalf("non-429 unexpectedly emitted top-up URL: status=%v hdrs=%+v body=%s", imm2.GetStatus(), hdrs2, string(imm2.GetBody()))
	}
}
