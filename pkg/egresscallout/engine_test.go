package egresscallout

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func int64Ptr(v int64) *int64 { return &v }

func TestDecodeEvaluateRequestStrictFailClosed(t *testing.T) {
	valid := []byte(`{
		"proxy_id": "swp-us-central1",
		"destination_host": "API.OpenAI.COM",
		"destination_path": "/v1/chat/completions",
		"method": "POST",
		"wire_format": "openai",
		"access_point_id": "eng-ap",
		"model": "gpt-4o",
		"body": {"model": "gpt-4o", "messages": [{"role": "user", "content": "hi"}]}
	}`)
	req, err := DecodeEvaluateRequest(valid)
	if err != nil {
		t.Fatalf("DecodeEvaluateRequest valid failed: %v", err)
	}
	if req.ProxyID != "swp-us-central1" || req.Model != "gpt-4o" {
		t.Fatalf("unexpected decoded request: %+v", req)
	}

	spoofingAndBad := map[string]string{
		"tenant_id_spoof":    `{"proxy_id":"p1","tenant_id":"evil","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`,
		"principal_id_spoof": `{"proxy_id":"p1","principal_id":"evil","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`,
		"camel_tenant_spoof": `{"proxy_id":"p1","tenantId":"evil","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`,
		"unknown_field":      `{"proxy_id":"p1","extra":true,"destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`,
		"duplicate_outer":    `{"proxy_id":"p1","proxy_id":"p2","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`,
		"duplicate_in_body":  `{"proxy_id":"p1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","model":"gpt-4.1"}}`,
		"trailing_json":      `{"proxy_id":"p1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}{}`,
		"json_array":         `[]`,
		"empty":              `   `,
	}
	for name, payload := range spoofingAndBad {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeEvaluateRequest([]byte(payload)); err == nil {
				t.Fatalf("expected error for %s, got nil", name)
			}
		})
	}

	oversized := fmt.Sprintf(`{"proxy_id":"p1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","pad":%q}}`, strings.Repeat("a", MaxBodyBytes))
	if _, err := DecodeEvaluateRequest([]byte(oversized)); err == nil {
		t.Fatal("expected error for oversized body > MaxBodyBytes")
	}
}

func TestExtractTargetHostPathMethodValidation(t *testing.T) {
	base := func() EvaluateRequest {
		return EvaluateRequest{
			ProxyID:         "swp-1",
			DestinationHost: "API.OpenAI.COM",
			DestinationPath: "/v1/chat/completions",
			Method:          http.MethodPost,
			WireFormat:      WireOpenAI,
			Body:            json.RawMessage(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
		}
	}

	// Host normalization & IP literals.
	for _, host := range []string{"API.OpenAI.COM", "192.0.2.10", "::1", "[2001:DB8::1]"} {
		r := base()
		r.DestinationHost = host
		norm, err := ValidateEvaluateRequest(r)
		if err != nil {
			t.Fatalf("expected valid host %q, got error: %v", host, err)
		}
		if norm.DestinationHost != strings.ToLower(strings.Trim(host, "[]")) {
			t.Fatalf("unexpected normalized host %q for %q", norm.DestinationHost, host)
		}
	}

	// Invalid hosts.
	for _, badHost := range []string{
		"",
		"https://api.openai.com",
		"user:pass@api.openai.com",
		"user@api.openai.com",
		"api.openai.com/v1",
		"api.openai.com:443",
		"api.openai.com.",
		".api.openai.com",
		"api..openai.com",
		"*.openai.com",
		"api.openai.com\n",
		"api.openai.com\x00",
		"999.999.999.999",
		"[127.0.0.1]",
		"[::1",
		"fe80::1%eth0",
	} {
		r := base()
		r.DestinationHost = badHost
		if _, err := ExtractTarget(r); err == nil {
			t.Fatalf("expected error for bad host %q", badHost)
		}
	}

	// Invalid paths.
	for _, badPath := range []string{
		"",
		"v1/chat/completions",
		"/v1/../v1/chat/completions",
		"/v1/./chat/completions",
		"/v1//chat/completions",
		"/v1/chat%2fcompletions",
		"/v1/chat%2Fcompletions",
		"/v1/chat%5ccompletions",
		"/v1/%2e%2e/chat/completions",
		"/v1/chat/completions%00",
		"/v1/chat/completions%252f",
		"/v1/chat/completions#frag",
		"/v1/chat/completions\\bad",
		"/v1/chat/completions\n",
		"/v1/chat completions",
	} {
		r := base()
		r.DestinationPath = badPath
		if _, err := ExtractTarget(r); err == nil {
			t.Fatalf("expected error for bad path %q", badPath)
		}
	}

	// Invalid methods.
	for _, badMethod := range []string{"", "OPTIONS", "HEAD", "CONNECT", "TRACE", "post", "POST "} {
		r := base()
		r.Method = badMethod
		if _, err := ExtractTarget(r); err == nil {
			t.Fatalf("expected error for bad method %q", badMethod)
		}
	}

	// Allowed valid methods when matching control ops.
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if !ValidMethod(m) {
			t.Fatalf("expected ValidMethod(%q) = true", m)
		}
	}
}

func TestExtractTargetAllWireFormats(t *testing.T) {
	tests := []struct {
		name      string
		req       EvaluateRequest
		want      ExtractedTarget
		wantError bool
	}{
		// BusinessAICode
		{
			name: "baic_generate_global",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "businessaicode.googleapis.com",
				DestinationPath: "/v1beta/projects/my-proj/locations/global:generateContent",
				Method:          http.MethodPost,
				WireFormat:      WireBusinessAICode,
				Body:            json.RawMessage(`{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"parts":[{"text":"hi"}]}]}`),
			},
			want: ExtractedTarget{
				Provider:   "google-businessaicode",
				Model:      "gemini-2.5-pro",
				Operation:  "businessaicode.generateContent",
				Streaming:  false,
				ControlOp:  false,
				WireFormat: WireBusinessAICode,
			},
		},
		{
			name: "baic_stream_regional",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "businessaicode.us.rep.googleapis.com",
				DestinationPath: "/v1alpha/projects/my-proj/locations/us:streamGenerateContent?alt=sse",
				Method:          http.MethodPost,
				WireFormat:      WireBusinessAICode,
				Model:           "claude-sonnet-5-5",
				Body:            json.RawMessage(`{"aicode":{"experience":"claude-sonnet-5-5"},"contents":[{"parts":[{"text":"hi"}]}]}`),
			},
			want: ExtractedTarget{
				Provider:   "google-businessaicode",
				Model:      "claude-sonnet-5-5",
				Operation:  "businessaicode.streamGenerateContent",
				Streaming:  true,
				ControlOp:  false,
				WireFormat: WireBusinessAICode,
			},
		},
		{
			name: "baic_missing_experience_fails",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "businessaicode.googleapis.com",
				DestinationPath: "/v1beta/projects/p/locations/global:generateContent",
				Method:          http.MethodPost,
				WireFormat:      WireBusinessAICode,
				Model:           "gemini-2.5-pro",
				Body:            json.RawMessage(`{"contents":[{"parts":[{"text":"hi"}]}]}`),
			},
			wantError: true,
		},
		{
			name: "baic_hint_mismatch_fails",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "businessaicode.googleapis.com",
				DestinationPath: "/v1beta/projects/p/locations/global:generateContent",
				Method:          http.MethodPost,
				WireFormat:      WireBusinessAICode,
				Model:           "gemini-2.5-flash",
				Body:            json.RawMessage(`{"aicode":{"experience":"gemini-2.5-pro"},"contents":[]}`),
			},
			wantError: true,
		},
		{
			name: "baic_control_fetch_licenses",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "businessaicode.googleapis.com",
				DestinationPath: "/v1beta:fetchLicenses",
				Method:          http.MethodGet,
				WireFormat:      WireBusinessAICode,
			},
			want: ExtractedTarget{
				Provider:   "google-businessaicode",
				Operation:  "businessaicode.fetchLicenses",
				ControlOp:  true,
				WireFormat: WireBusinessAICode,
			},
		},
		{
			name: "baic_control_query_config",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "businessaicode.googleapis.com",
				DestinationPath: "/v1alpha/projects/p/locations/global:queryConfig",
				Method:          http.MethodPost,
				WireFormat:      WireBusinessAICode,
				Body:            json.RawMessage(`{}`),
			},
			want: ExtractedTarget{
				Provider:   "google-businessaicode",
				Operation:  "businessaicode.queryConfig",
				ControlOp:  true,
				WireFormat: WireBusinessAICode,
			},
		},
		{
			name: "baic_control_fetch_quota_status",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "businessaicode.googleapis.com",
				DestinationPath: "/v1alpha/projects/p/locations/global:fetchQuotaStatus",
				Method:          http.MethodGet,
				WireFormat:      WireBusinessAICode,
			},
			want: ExtractedTarget{
				Provider:   "google-businessaicode",
				Operation:  "businessaicode.getQuotaStatus",
				ControlOp:  true,
				WireFormat: WireBusinessAICode,
			},
		},
		{
			name: "baic_control_self_assign_license",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "businessaicode.googleapis.com",
				DestinationPath: "/v1beta/projects/p/locations/global:selfAssignLicense",
				Method:          http.MethodPost,
				WireFormat:      WireBusinessAICode,
				Body:            json.RawMessage(`{"userTier":"gcp-ge-plus-tier"}`),
			},
			want: ExtractedTarget{
				Provider:   "google-businessaicode",
				Operation:  "businessaicode.selfAssignLicense",
				ControlOp:  true,
				WireFormat: WireBusinessAICode,
			},
		},
		{
			name: "baic_control_send_telemetry",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "businessaicode.googleapis.com",
				DestinationPath: "/v1alpha/projects/p/locations/global:sendTelemetry",
				Method:          http.MethodPost,
				WireFormat:      WireBusinessAICode,
				Body:            json.RawMessage(`{"events":[]}`),
			},
			want: ExtractedTarget{
				Provider:   "google-businessaicode",
				Operation:  "businessaicode.sendTelemetry",
				ControlOp:  true,
				WireFormat: WireBusinessAICode,
			},
		},
		// Antigravity Web across all 4 Google targets
		{
			name: "antigravity_web_businessaicode",
			req: EvaluateRequest{
				ProxyID:         "ext-chrome-1",
				DestinationHost: "businessaicode.googleapis.com",
				DestinationPath: "/v1main/projects/p/locations/global:streamGenerateContent?alt=sse",
				Method:          http.MethodPost,
				WireFormat:      WireAntigravityWeb,
				Body:            json.RawMessage(`{"aicode":{"experience":"gemini-2.5-pro"},"contents":[]}`),
			},
			want: ExtractedTarget{
				Provider:   "google-businessaicode",
				Model:      "gemini-2.5-pro",
				Operation:  "businessaicode.streamGenerateContent",
				Streaming:  true,
				ControlOp:  false,
				WireFormat: WireAntigravityWeb,
			},
		},
		{
			name: "antigravity_web_businessaicode_fetch_config",
			req: EvaluateRequest{
				ProxyID:         "ext-chrome-1",
				DestinationHost: "businessaicode.googleapis.com",
				DestinationPath: "/v1beta/projects/p/locations/us:fetchConfig",
				Method:          http.MethodGet,
				WireFormat:      WireAntigravityWeb,
			},
			want: ExtractedTarget{
				Provider:   "google-businessaicode",
				Operation:  "businessaicode.fetchConfig",
				ControlOp:  true,
				WireFormat: WireAntigravityWeb,
			},
		},
		{
			name: "antigravity_web_cloudcodepa",
			req: EvaluateRequest{
				ProxyID:         "ext-chrome-1",
				DestinationHost: "cloudcode-pa.googleapis.com",
				DestinationPath: "/v1internal:generateContent",
				Method:          http.MethodPost,
				WireFormat:      WireAntigravityWeb,
				Body:            json.RawMessage(`{"model":"gemini-2.5-flash","request":{"contents":[]}}`),
			},
			want: ExtractedTarget{
				Provider:   "google-cloudcode-pa",
				Model:      "gemini-2.5-flash",
				Operation:  "cloudcodepa.generateContent",
				Streaming:  false,
				ControlOp:  false,
				WireFormat: WireAntigravityWeb,
			},
		},
		{
			name: "antigravity_web_generativelanguage",
			req: EvaluateRequest{
				ProxyID:         "ext-chrome-1",
				DestinationHost: "generativelanguage.googleapis.com",
				DestinationPath: "/v1beta/models/gemini-2.5-pro:generateContent",
				Method:          http.MethodPost,
				WireFormat:      WireAntigravityWeb,
				Body:            json.RawMessage(`{"contents":[{"parts":[{"text":"hi"}]}]}`),
			},
			want: ExtractedTarget{
				Provider:   "gemini-developer",
				Model:      "gemini-2.5-pro",
				Operation:  "gemini.models.generateContent",
				Streaming:  false,
				ControlOp:  false,
				WireFormat: WireAntigravityWeb,
			},
		},
		{
			name: "antigravity_web_vertex_aiplatform",
			req: EvaluateRequest{
				ProxyID:         "ext-chrome-1",
				DestinationHost: "us-central1-aiplatform.googleapis.com",
				DestinationPath: "/v1/projects/p/locations/us-central1/publishers/google/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
				Method:          http.MethodPost,
				WireFormat:      WireAntigravityWeb,
				Body:            json.RawMessage(`{"contents":[{"parts":[{"text":"hi"}]}]}`),
			},
			want: ExtractedTarget{
				Provider:   "google",
				Model:      "gemini-2.5-pro",
				Operation:  "models.streamGenerateContent",
				Streaming:  true,
				ControlOp:  false,
				WireFormat: WireAntigravityWeb,
			},
		},
		{
			name: "antigravity_web_unknown_target_fails",
			req: EvaluateRequest{
				ProxyID:         "ext-chrome-1",
				DestinationHost: "evil.example.com",
				DestinationPath: "/exfiltrate",
				Method:          http.MethodPost,
				WireFormat:      WireAntigravityWeb,
				Body:            json.RawMessage(`{"secret":"no"}`),
			},
			wantError: true,
		},
		// CloudCodePA
		{
			name: "ccpa_stream_generate",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "cloudcode-pa.googleapis.com",
				DestinationPath: "/v1internal:streamGenerateContent?alt=sse",
				Method:          http.MethodPost,
				WireFormat:      WireCloudCodePA,
				Body:            json.RawMessage(`{"model":"gemini-2.5-pro","project":"p","request":{"contents":[]}}`),
			},
			want: ExtractedTarget{
				Provider:   "google-cloudcode-pa",
				Model:      "gemini-2.5-pro",
				Operation:  "cloudcodepa.streamGenerateContent",
				Streaming:  true,
				ControlOp:  false,
				WireFormat: WireCloudCodePA,
			},
		},
		{
			name: "ccpa_missing_model_on_generate_fails",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "cloudcode-pa.googleapis.com",
				DestinationPath: "/v1internal:generateContent",
				Method:          http.MethodPost,
				WireFormat:      WireCloudCodePA,
				Body:            json.RawMessage(`{"request":{"contents":[]}}`),
			},
			wantError: true,
		},
		{
			name: "ccpa_complete_code_without_model_defaults_cleanly",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "cloudcode-pa.googleapis.com",
				DestinationPath: "/v1internal:completeCode",
				Method:          http.MethodPost,
				WireFormat:      WireCloudCodePA,
				Body:            json.RawMessage(`{"prefix":"func main() {"}`),
			},
			want: ExtractedTarget{
				Provider:   "google-cloudcode-pa",
				Operation:  "cloudcodepa.completeCode",
				ControlOp:  true,
				WireFormat: WireCloudCodePA,
			},
		},
		{
			name: "ccpa_complete_code_with_model",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "cloudcode-pa.googleapis.com",
				DestinationPath: "/v1internal:completeCode",
				Method:          http.MethodPost,
				WireFormat:      WireCloudCodePA,
				Body:            json.RawMessage(`{"model":"gemini-2.5-flash","prefix":"func main() {"}`),
			},
			want: ExtractedTarget{
				Provider:   "google-cloudcode-pa",
				Model:      "gemini-2.5-flash",
				Operation:  "cloudcodepa.completeCode",
				ControlOp:  false,
				WireFormat: WireCloudCodePA,
			},
		},
		{
			name: "ccpa_control_load_code_assist",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "cloudcode-pa.googleapis.com",
				DestinationPath: "/v1internal:loadCodeAssist",
				Method:          http.MethodPost,
				WireFormat:      WireCloudCodePA,
				Body:            json.RawMessage(`{"metadata":{"ideType":"ANTIGRAVITY"}}`),
			},
			want: ExtractedTarget{
				Provider:   "google-cloudcode-pa",
				Operation:  "cloudcodepa.loadCodeAssist",
				ControlOp:  true,
				WireFormat: WireCloudCodePA,
			},
		},
		{
			name: "ccpa_control_onboard_user",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "cloudcode-pa.googleapis.com",
				DestinationPath: "/v1internal:onboardUser",
				Method:          http.MethodPost,
				WireFormat:      WireCloudCodePA,
				Body:            json.RawMessage(`{}`),
			},
			want: ExtractedTarget{
				Provider:   "google-cloudcode-pa",
				Operation:  "cloudcodepa.onboardUser",
				ControlOp:  true,
				WireFormat: WireCloudCodePA,
			},
		},
		{
			name: "ccpa_control_retrieve_user_quota",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "cloudcode-pa.googleapis.com",
				DestinationPath: "/v1internal:retrieveUserQuota",
				Method:          http.MethodPost,
				WireFormat:      WireCloudCodePA,
			},
			want: ExtractedTarget{
				Provider:   "google-cloudcode-pa",
				Operation:  "cloudcodepa.retrieveUserQuota",
				ControlOp:  true,
				WireFormat: WireCloudCodePA,
			},
		},
		{
			name: "ccpa_control_record_metrics",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "cloudcode-pa.googleapis.com",
				DestinationPath: "/v1internal:recordCodeAssistMetrics",
				Method:          http.MethodPost,
				WireFormat:      WireCloudCodePA,
				Body:            json.RawMessage(`{}`),
			},
			want: ExtractedTarget{
				Provider:   "google-cloudcode-pa",
				Operation:  "cloudcodepa.recordCodeAssistMetrics",
				ControlOp:  true,
				WireFormat: WireCloudCodePA,
			},
		},
		// GenAI
		{
			name: "genai_short_inline_model_matches",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "generativelanguage.googleapis.com",
				DestinationPath: "/v1beta/models/gemini-2.5-pro:generateContent",
				Method:          http.MethodPost,
				WireFormat:      WireGenAI,
				Model:           "gemini-2.5-pro",
				Body:            json.RawMessage(`{"model":"models/gemini-2.5-pro","contents":[]}`),
			},
			want: ExtractedTarget{
				Provider:   "gemini-developer",
				Model:      "gemini-2.5-pro",
				Operation:  "gemini.models.generateContent",
				Streaming:  false,
				ControlOp:  false,
				WireFormat: WireGenAI,
			},
		},
		{
			name: "genai_inline_model_mismatch_fails",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "generativelanguage.googleapis.com",
				DestinationPath: "/v1beta/models/gemini-2.5-flash:generateContent",
				Method:          http.MethodPost,
				WireFormat:      WireGenAI,
				Body:            json.RawMessage(`{"model":"models/gemini-2.5-pro","contents":[]}`),
			},
			wantError: true,
		},
		{
			name: "genai_vertex_missing_body_fails",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "us-central1-aiplatform.googleapis.com",
				DestinationPath: "/v1/projects/p/locations/us-central1/publishers/google/models/gemini-2.5-pro:generateContent",
				Method:          http.MethodPost,
				WireFormat:      WireGenAI,
			},
			wantError: true,
		},
		// Anthropic
		{
			name: "anthropic_messages",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "api.anthropic.com",
				DestinationPath: "/v1/messages",
				Method:          http.MethodPost,
				WireFormat:      WireAnthropic,
				Body:            json.RawMessage(`{"model":"claude-sonnet-4-6","stream":true,"messages":[]}`),
			},
			want: ExtractedTarget{
				Provider:   "anthropic",
				Model:      "claude-sonnet-4-6",
				Operation:  "anthropic.messages",
				Streaming:  true,
				ControlOp:  false,
				WireFormat: WireAnthropic,
			},
		},
		{
			name: "anthropic_vertex_raw_predict",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "us-east5-aiplatform.googleapis.com",
				DestinationPath: "/v1/projects/p/locations/us-east5/publishers/anthropic/models/claude-sonnet-4-6:rawPredict",
				Method:          http.MethodPost,
				WireFormat:      WireAnthropic,
				Body:            json.RawMessage(`{"anthropic_version":"vertex-2023-10-16","max_tokens":16,"messages":[]}`),
			},
			want: ExtractedTarget{
				Provider:   "anthropic",
				Model:      "claude-sonnet-4-6",
				Operation:  "models.rawPredict",
				Streaming:  false,
				ControlOp:  false,
				WireFormat: WireAnthropic,
			},
		},
		{
			name: "anthropic_vertex_raw_predict_body_mismatch_fails",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "us-east5-aiplatform.googleapis.com",
				DestinationPath: "/v1/projects/p/locations/us-east5/publishers/anthropic/models/claude-sonnet-4-6:rawPredict",
				Method:          http.MethodPost,
				WireFormat:      WireAnthropic,
				Body:            json.RawMessage(`{"model":"claude-opus-4-6","messages":[]}`),
			},
			wantError: true,
		},
		{
			name: "anthropic_missing_model_fails",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "api.anthropic.com",
				DestinationPath: "/v1/messages",
				Method:          http.MethodPost,
				WireFormat:      WireAnthropic,
				Model:           "claude-sonnet-4-6",
				Body:            json.RawMessage(`{"messages":[]}`),
			},
			wantError: true,
		},
		// OpenAI
		{
			name: "openai_chat_completions",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "api.openai.com",
				DestinationPath: "/v1/chat/completions",
				Method:          http.MethodPost,
				WireFormat:      WireOpenAI,
				Body:            json.RawMessage(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
			},
			want: ExtractedTarget{
				Provider:   "openai",
				Model:      "gpt-4o",
				Operation:  "openai.v1.chat-completions",
				Streaming:  false,
				ControlOp:  false,
				WireFormat: WireOpenAI,
			},
		},
		{
			name: "openai_responses_stream",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "api.openai.com",
				DestinationPath: "/v1/responses",
				Method:          http.MethodPost,
				WireFormat:      WireOpenAI,
				Body:            json.RawMessage(`{"model":"o3","stream":true,"input":"hi"}`),
			},
			want: ExtractedTarget{
				Provider:   "openai",
				Model:      "o3",
				Operation:  "openai.v1.responses",
				Streaming:  true,
				ControlOp:  false,
				WireFormat: WireOpenAI,
			},
		},
		{
			name: "openai_completions",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "api.openai.com",
				DestinationPath: "/v1/completions",
				Method:          http.MethodPost,
				WireFormat:      WireOpenAI,
				Body:            json.RawMessage(`{"model":"gpt-3.5-turbo-instruct","prompt":"hi"}`),
			},
			want: ExtractedTarget{
				Provider:   "openai",
				Model:      "gpt-3.5-turbo-instruct",
				Operation:  "openai.v1.completions",
				Streaming:  false,
				ControlOp:  false,
				WireFormat: WireOpenAI,
			},
		},
		{
			name: "openai_embeddings",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "api.openai.com",
				DestinationPath: "/v1/embeddings",
				Method:          http.MethodPost,
				WireFormat:      WireOpenAI,
				Body:            json.RawMessage(`{"model":"text-embedding-3-large","input":"hi"}`),
			},
			want: ExtractedTarget{
				Provider:   "openai",
				Model:      "text-embedding-3-large",
				Operation:  "openai.v1.embeddings",
				Streaming:  false,
				ControlOp:  false,
				WireFormat: WireOpenAI,
			},
		},
		{
			name: "openai_malformed_json_fails",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "api.openai.com",
				DestinationPath: "/v1/chat/completions",
				Method:          http.MethodPost,
				WireFormat:      WireOpenAI,
				Body:            json.RawMessage(`{"model":`),
			},
			wantError: true,
		},
		{
			name: "openai_hint_mismatch_fails",
			req: EvaluateRequest{
				ProxyID:         "swp-1",
				DestinationHost: "api.openai.com",
				DestinationPath: "/v1/chat/completions",
				Method:          http.MethodPost,
				WireFormat:      WireOpenAI,
				Model:           "gpt-4o-mini",
				Body:            json.RawMessage(`{"model":"gpt-4o"}`),
			},
			wantError: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExtractTarget(tc.req)
			if tc.wantError {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestExtractUsageFromResponseUnknownVsZero(t *testing.T) {
	// Gemini explicit 0 output vs omitted cached/thought fields (must stay nil!).
	u, ok := ExtractUsageFromResponse(WireGenAI, json.RawMessage(`{"usageMetadata":{"promptTokenCount":120,"candidatesTokenCount":0,"totalTokenCount":120}}`))
	if !ok || u == nil {
		t.Fatalf("expected usage, got %+v, ok=%v", u, ok)
	}
	if u.InputTokens == nil || *u.InputTokens != 120 {
		t.Fatalf("unexpected input tokens: %v", u.InputTokens)
	}
	if u.OutputTokens == nil || *u.OutputTokens != 0 {
		t.Fatalf("explicit zero output tokens must not be nil: %v", u.OutputTokens)
	}
	if u.CachedTokens != nil || u.CacheWriteTokens != nil || u.ThoughtTokens != nil {
		t.Fatalf("absent fields must stay nil (unknown), not zero: %+v", u)
	}
	if u.TotalTokens == nil || *u.TotalTokens != 120 || u.UsageUnknown {
		t.Fatalf("unexpected total/unknown: %+v", u)
	}

	// BusinessAICode envelope & array chunks.
	baicResp := json.RawMessage(`{"response":{"candidates":[{"content":{"parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":10,"cachedContentTokenCount":15,"thoughtsTokenCount":5,"totalTokenCount":55}}}`)
	u, ok = ExtractUsageFromResponse(WireBusinessAICode, baicResp)
	if !ok || *u.InputTokens != 40 || *u.OutputTokens != 10 || *u.CachedTokens != 15 || *u.ThoughtTokens != 5 || *u.TotalTokens != 55 {
		t.Fatalf("unexpected baic usage: %+v ok=%v", u, ok)
	}

	arrayResp := json.RawMessage(`[{"response":{"candidates":[{"index":0}]}},{"response":{"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":3,"totalTokenCount":15}}}]`)
	u, ok = ExtractUsageFromResponse(WireAntigravityWeb, arrayResp)
	if !ok || *u.InputTokens != 12 || *u.OutputTokens != 3 || *u.TotalTokens != 15 {
		t.Fatalf("unexpected array usage: %+v ok=%v", u, ok)
	}

	// Anthropic exclusive input + cache normalization without guessing total.
	anthResp := json.RawMessage(`{"type":"message","usage":{"input_tokens":50,"cache_read_input_tokens":200,"cache_creation_input_tokens":100,"output_tokens":25}}`)
	u, ok = ExtractUsageFromResponse(WireAnthropic, anthResp)
	if !ok || *u.InputTokens != 350 || *u.CachedTokens != 200 || *u.CacheWriteTokens != 100 || *u.OutputTokens != 25 || u.TotalTokens != nil {
		t.Fatalf("unexpected anthropic usage: %+v ok=%v", u, ok)
	}

	// Anthropic message_start placeholder output_tokens must be ignored.
	msgStart := json.RawMessage(`{"type":"message_start","message":{"usage":{"input_tokens":42,"output_tokens":1}}}`)
	u, ok = ExtractUsageFromResponse(WireAnthropic, msgStart)
	if !ok || *u.InputTokens != 42 || u.OutputTokens != nil {
		t.Fatalf("expected output_tokens ignored on message_start, got %+v ok=%v", u, ok)
	}

	// OpenAI details.
	oaiResp := json.RawMessage(`{"usage":{"prompt_tokens":80,"completion_tokens":40,"total_tokens":120,"prompt_tokens_details":{"cached_tokens":30},"completion_tokens_details":{"reasoning_tokens":10}}}`)
	u, ok = ExtractUsageFromResponse(WireOpenAI, oaiResp)
	if !ok || *u.InputTokens != 80 || *u.OutputTokens != 40 || *u.CachedTokens != 30 || *u.ThoughtTokens != 10 || *u.TotalTokens != 120 {
		t.Fatalf("unexpected openai usage: %+v ok=%v", u, ok)
	}

	// Ledger conversion preserves nil vs explicit 0.
	lu := u.ToLedgerUsage()
	if lu == nil || *lu.InputTokens != 80 || lu.CacheWriteTokens != nil {
		t.Fatalf("unexpected ledger usage conversion: %+v", lu)
	}

	// Malformed / absent / hostile cases must fail closed as (nil, false).
	for _, bad := range []string{
		``,
		`null`,
		`{}`,
		`{"usage":{}}`,
		`{"usage":{"prompt_tokens":null}}`,
		`{"usage":{"prompt_tokens":-1}}`,
		`{"usage":{"prompt_tokens":12.5}}`,
		`{"usage":{"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":20}}}`,
		`{"usage":{"prompt_tokens":10,"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":9}}}`,
		`{"usage":{"prompt_tokens":10,"prompt_tokens":99}}`,
		`{not-json`,
	} {
		if u, ok := ExtractUsageFromResponse(WireOpenAI, json.RawMessage(bad)); ok || u != nil {
			t.Fatalf("expected (nil, false) for %s, got (%+v, %v)", bad, u, ok)
		}
	}
}

func TestReservationStoreOwnershipTTLBoundsAndRace(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	store := NewReservationStore(WithMaxEntries(2), WithTTL(15*time.Minute), WithClock(clock))
	res1, err := store.Put(Reservation{
		TenantID:    "tenant-a",
		PrincipalID: "user-1",
		ProxyID:     "swp-1",
		Target:      ExtractedTarget{Provider: "openai", Model: "gpt-4o", Operation: "openai.v1.chat-completions", WireFormat: WireOpenAI},
	})
	if err != nil {
		t.Fatalf("Put res1: %v", err)
	}

	// Same tenant, different principal -> ErrReservationForbidden, reservation stays unclaimed.
	if _, err := store.Claim("tenant-a", "user-2", res1.ReservationID); !errors.Is(err, ErrReservationForbidden) {
		t.Fatalf("expected ErrReservationForbidden for wrong principal, got %v", err)
	}
	// Different tenant, same principal -> ErrReservationNotFound, reservation stays unclaimed.
	if _, err := store.Claim("tenant-b", "user-1", res1.ReservationID); !errors.Is(err, ErrReservationNotFound) {
		t.Fatalf("expected ErrReservationNotFound for cross-tenant claim, got %v", err)
	}
	// True owner succeeds once, second claim fails with ErrAlreadySettled.
	claimed, err := store.Claim("tenant-a", "user-1", res1.ReservationID)
	if err != nil || !claimed.Settled {
		t.Fatalf("expected valid Claim to succeed and mark Settled, got %+v, err=%v", claimed, err)
	}
	if _, err := store.Claim("tenant-a", "user-1", res1.ReservationID); !errors.Is(err, ErrAlreadySettled) {
		t.Fatalf("expected ErrAlreadySettled on double-claim, got %v", err)
	}

	// Bounded capacity check: second active reservation fits, third active fails with ErrStoreFull.
	res2, err := store.Put(Reservation{TenantID: "tenant-a", PrincipalID: "user-1", ProxyID: "swp-1"})
	if err != nil {
		t.Fatalf("Put res2: %v", err)
	}
	if _, err := store.Put(Reservation{TenantID: "tenant-a", PrincipalID: "user-1", ProxyID: "swp-1"}); !errors.Is(err, ErrStoreFull) {
		t.Fatalf("expected ErrStoreFull at maxEntries=2, got %v", err)
	}

	// Advance clock by 15m -> res2 expires, Claim returns ErrReservationExpired, and Put purges expired entries.
	advance(15 * time.Minute)
	if _, err := store.Claim("tenant-a", "user-1", res2.ReservationID); !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("expected ErrReservationExpired after TTL, got %v", err)
	}
	res3, err := store.Put(Reservation{TenantID: "tenant-a", PrincipalID: "user-1", ProxyID: "swp-1"})
	if err != nil {
		t.Fatalf("expected Put after expiry purge to succeed, got %v", err)
	}

	// Concurrent single-use race test: 16 goroutines race to claim res3.
	var winners atomic.Int64
	var alreadySettled atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.Claim("tenant-a", "user-1", res3.ReservationID)
			if err == nil {
				winners.Add(1)
			} else if errors.Is(err, ErrAlreadySettled) {
				alreadySettled.Add(1)
			} else {
				t.Errorf("unexpected Claim error under contention: %v", err)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 || alreadySettled.Load() != 15 {
		t.Fatalf("expected 1 winner and 15 ErrAlreadySettled, got winners=%d settled=%d", winners.Load(), alreadySettled.Load())
	}
}

func TestDecodeSettleRequestAndEngineFlow(t *testing.T) {
	badSettles := []string{
		`{"reservation_id":"r1","http_status":200,"extra":1}`,
		`{"reservation_id":"r1","http_status":0}`,
		`{"reservation_id":"r1","http_status":200,"latency_ms":-5}`,
		`{"reservation_id":"r1","http_status":200,"observed_usage":{"input_tokens":-1}}`,
		`{"reservation_id":"r1","http_status":200,"observed_usage":{"input_tokens":5,"cached_tokens":10}}`,
		`{"reservation_id":"r1","http_status":200,"response_body":{"usage":{"input_tokens":1,"input_tokens":2}}}`,
	}
	for _, raw := range badSettles {
		if _, err := DecodeSettleRequest([]byte(raw)); err == nil {
			t.Fatalf("expected DecodeSettleRequest error for %s", raw)
		}
	}

	var abortedAttempts []string
	var ledgerWritten int
	eng := NewEngine(NewReservationStore(), EngineOptions{
		PolicyEvaluator: func(_ context.Context, id Identity, target ExtractedTarget, _ EvaluateRequest) (PolicyOutcome, error) {
			if id.TenantID != "t-verified" {
				t.Fatalf("unexpected tenant %q", id.TenantID)
			}
			return PolicyOutcome{Allowed: true, PolicyID: "pol-1", PolicyRule: "allow-models", AuditPolicyRules: []string{"audit-1"}}, nil
		},
		RequestHookEvaluator: func(_ context.Context, _ Identity, _ ExtractedTarget, _ EvaluateRequest) (HookOutcome, error) {
			return HookOutcome{Allowed: true, Decision: "allow"}, nil
		},
		QuotaReserver: func(_ context.Context, _ Identity, _ ExtractedTarget, _ EvaluateRequest) (QuotaReservation, error) {
			return QuotaReservation{Allowed: true, QuotaAttemptID: "att-1", BudgetIDs: []string{"b-1"}}, nil
		},
		QuotaAborter: func(_ context.Context, res Reservation) error {
			abortedAttempts = append(abortedAttempts, res.QuotaAttemptID)
			return nil
		},
		LedgerRecorder: func(_ context.Context, res Reservation, _ SettleRequest, usage *ObservedUsage, unknown bool) (string, error) {
			ledgerWritten++
			if res.TenantID != "t-verified" || res.PrincipalID != "p-verified" {
				t.Fatalf("unexpected ownership in ledger callback: %+v", res)
			}
			if unknown || usage == nil || *usage.InputTokens != 15 {
				t.Fatalf("unexpected usage=%+v unknown=%v", usage, unknown)
			}
			return "ul_rec_1", nil
		},
	})

	id := Identity{TenantID: "t-verified", PrincipalID: "p-verified", AccessPointID: "eng"}
	evalReq, err := DecodeEvaluateRequest([]byte(`{
		"proxy_id": "swp-prod",
		"destination_host": "businessaicode.googleapis.com",
		"destination_path": "/v1beta/projects/p/locations/global:generateContent",
		"method": "POST",
		"wire_format": "antigravity-web",
		"access_point_id": "eng",
		"body": {"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"parts":[{"text":"hi"}]}]}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	evalResp, err := eng.Evaluate(context.Background(), id, evalReq)
	if err != nil || evalResp.Decision != DecisionAllow || evalResp.ReservationID == "" {
		t.Fatalf("Evaluate failed: resp=%+v err=%v", evalResp, err)
	}
	if evalResp.ObservedModel != "gemini-2.5-pro" || evalResp.ObservedProvider != "google-businessaicode" {
		t.Fatalf("unexpected observed target in EvaluateResponse: %+v", evalResp)
	}

	// Cross-principal settle must fail closed and leave reservation intact for true owner.
	if _, err := eng.Settle(context.Background(), Identity{TenantID: "t-verified", PrincipalID: "attacker"}, SettleRequest{
		ReservationID: evalResp.ReservationID,
		HTTPStatus:    200,
	}); !errors.Is(err, ErrReservationForbidden) {
		t.Fatalf("expected ErrReservationForbidden, got %v", err)
	}

	settleReq, err := DecodeSettleRequest([]byte(fmt.Sprintf(`{
		"reservation_id": %q,
		"http_status": 200,
		"latency_ms": 42,
		"response_body": {"response":{"usageMetadata":{"promptTokenCount":15,"candidatesTokenCount":5,"totalTokenCount":20}}}
	}`, evalResp.ReservationID)))
	if err != nil {
		t.Fatal(err)
	}
	settleResp, err := eng.Settle(context.Background(), id, settleReq)
	if err != nil || !settleResp.Settled || settleResp.UnknownExposure || settleResp.LedgerRecordID != "ul_rec_1" {
		t.Fatalf("Settle failed: resp=%+v err=%v", settleResp, err)
	}
	if ledgerWritten != 1 || len(abortedAttempts) != 0 {
		t.Fatalf("unexpected ledgerWritten=%d aborted=%v", ledgerWritten, abortedAttempts)
	}

	// Conflicting observed_usage vs response_body fails closed.
	evalResp2, err := eng.Evaluate(context.Background(), id, evalReq)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Settle(context.Background(), id, SettleRequest{
		ReservationID: evalResp2.ReservationID,
		HTTPStatus:    200,
		ObservedUsage: &ObservedUsage{InputTokens: int64Ptr(1), OutputTokens: int64Ptr(1)},
		ResponseBody:  json.RawMessage(`{"usageMetadata":{"promptTokenCount":500,"candidatesTokenCount":50}}`),
	}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest on usage conflict, got %v", err)
	}

	// Missing usage on 200 inference marks UnknownExposure=true.
	engUnknown := NewEngine(NewReservationStore(), EngineOptions{})
	evalResp3, err := engUnknown.Evaluate(context.Background(), id, evalReq)
	if err != nil {
		t.Fatal(err)
	}
	settleResp3, err := engUnknown.Settle(context.Background(), id, SettleRequest{
		ReservationID: evalResp3.ReservationID,
		HTTPStatus:    200,
	})
	if err != nil || !settleResp3.Settled || !settleResp3.UnknownExposure {
		t.Fatalf("expected UnknownExposure=true when 200 inference omits usage, got %+v err=%v", settleResp3, err)
	}

	// Control op 200 without usage does NOT mark UnknownExposure=true.
	ctrlReq := EvaluateRequest{
		ProxyID:         "swp-prod",
		DestinationHost: "cloudcode-pa.googleapis.com",
		DestinationPath: "/v1internal:loadCodeAssist",
		Method:          http.MethodPost,
		WireFormat:      WireCloudCodePA,
		Body:            bytes.TrimSpace([]byte(`{}`)),
	}
	evalCtrl, err := engUnknown.Evaluate(context.Background(), id, ctrlReq)
	if err != nil {
		t.Fatal(err)
	}
	settleCtrl, err := engUnknown.Settle(context.Background(), id, SettleRequest{
		ReservationID: evalCtrl.ReservationID,
		HTTPStatus:    200,
	})
	if err != nil || !settleCtrl.Settled || settleCtrl.UnknownExposure {
		t.Fatalf("expected UnknownExposure=false on 200 control op, got %+v err=%v", settleCtrl, err)
	}
}

type failingPutBackend struct {
	ReservationBackend
	err error
}

func (f failingPutBackend) Put(context.Context, Reservation) (Reservation, error) {
	return Reservation{}, f.err
}

func TestEvaluatePutFailureAbortsQuotaWithDetachedContext(t *testing.T) {
	putErr := errors.New("backend put failed")
	abortErr := errors.New("quota abort failed")
	var (
		abortCalled bool
		ctxLive     bool
		hasDeadline bool
	)
	eng := NewEngineWithBackend(failingPutBackend{
		ReservationBackend: NewReservationStore().Backend(),
		err:                putErr,
	}, EngineOptions{
		QuotaReserver: func(context.Context, Identity, ExtractedTarget, EvaluateRequest) (QuotaReservation, error) {
			return QuotaReservation{Allowed: true, QuotaAttemptID: "att-cancelled-1"}, nil
		},
		QuotaAborter: func(ctx context.Context, res Reservation) error {
			abortCalled = true
			ctxLive = ctx.Err() == nil
			_, hasDeadline = ctx.Deadline()
			if res.QuotaAttemptID != "att-cancelled-1" {
				t.Fatalf("unexpected attempt id %q", res.QuotaAttemptID)
			}
			return abortErr
		},
	})

	req, err := DecodeEvaluateRequest([]byte(`{
		"proxy_id": "swp-prod",
		"destination_host": "businessaicode.googleapis.com",
		"destination_path": "/v1beta/projects/p/locations/global:generateContent",
		"method": "POST",
		"wire_format": "antigravity-web",
		"body": {"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"parts":[{"text":"hi"}]}]}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	resp, evalErr := eng.Evaluate(ctx, Identity{TenantID: "t-1", PrincipalID: "p-1"}, req)
	if !errors.Is(evalErr, putErr) || resp.Decision != DecisionDeny || resp.Code != "RESERVATION_UNAVAILABLE" {
		t.Fatalf("unexpected Evaluate result on Put failure: resp=%+v err=%v", resp, evalErr)
	}
	if !abortCalled || !ctxLive || !hasDeadline {
		t.Fatalf("expected QuotaAborter with live detached context + deadline; called=%v live=%v hasDeadline=%v", abortCalled, ctxLive, hasDeadline)
	}
}

func TestSettlePartialUsageMergeTransientRetryAndUsageConflict(t *testing.T) {
	ctx := context.Background()
	id := Identity{TenantID: "t-merge", PrincipalID: "p-merge"}
	evalReq := EvaluateRequest{
		ProxyID:         "swp-prod",
		DestinationHost: "api.openai.com",
		DestinationPath: "/v1/chat/completions",
		Method:          http.MethodPost,
		WireFormat:      WireOpenAI,
		Body:            json.RawMessage(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
	}

	// 1. Partial ObservedUsage merges with ResponseBody counters before settling.
	var gotUsage *ObservedUsage
	engMerge := NewEngine(NewReservationStore(), EngineOptions{
		LedgerRecorder: func(_ context.Context, _ Reservation, _ SettleRequest, usage *ObservedUsage, unknown bool) (string, error) {
			if unknown {
				t.Fatalf("unexpected unknown=true for merged usage")
			}
			gotUsage = usage.Clone()
			return "led-merge-1", nil
		},
	})
	ev1, err := engMerge.Evaluate(ctx, id, evalReq)
	if err != nil {
		t.Fatal(err)
	}
	sr1, err := engMerge.Settle(ctx, id, SettleRequest{
		ReservationID: ev1.ReservationID,
		HTTPStatus:    http.StatusOK,
		ObservedUsage: &ObservedUsage{OutputTokens: int64Ptr(25)},
		ResponseBody:  json.RawMessage(`{"usage":{"prompt_tokens":100,"completion_tokens":25,"total_tokens":125}}`),
	})
	if err != nil || !sr1.Settled {
		t.Fatalf("merged Settle failed: resp=%+v err=%v", sr1, err)
	}
	if gotUsage == nil || gotUsage.InputTokens == nil || *gotUsage.InputTokens != 100 || gotUsage.OutputTokens == nil || *gotUsage.OutputTokens != 25 || gotUsage.TotalTokens == nil || *gotUsage.TotalTokens != 125 {
		t.Fatalf("partial usage merge lost response_body counters: %+v", gotUsage)
	}

	// 2. Transient QuotaSettler failure -> LedgerRecorder failure -> safe retry completes without duplicate QuotaSettler.
	var quotaCalls, ledgerCalls atomic.Int64
	engRetry := NewEngine(NewReservationStore(), EngineOptions{
		QuotaSettler: func(_ context.Context, _ Reservation, _ SettleRequest, _ *ObservedUsage, _ bool) error {
			if quotaCalls.Add(1) == 1 {
				return errors.New("transient quota timeout")
			}
			return nil
		},
		LedgerRecorder: func(_ context.Context, _ Reservation, _ SettleRequest, _ *ObservedUsage, _ bool) (string, error) {
			if ledgerCalls.Add(1) == 1 {
				return "", errors.New("transient ledger timeout")
			}
			return "led-retry-ok", nil
		},
	})
	ev2, err := engRetry.Evaluate(ctx, id, evalReq)
	if err != nil {
		t.Fatal(err)
	}
	settleReq2 := SettleRequest{
		ReservationID: ev2.ReservationID,
		HTTPStatus:    http.StatusOK,
		ObservedUsage: &ObservedUsage{InputTokens: int64Ptr(10), OutputTokens: int64Ptr(5)},
	}
	if sr, err := engRetry.Settle(ctx, id, settleReq2); err == nil || sr.Code != "QUOTA_SETTLE_FAILED" || errors.Is(err, ErrAlreadySettled) {
		t.Fatalf("expected transient QUOTA_SETTLE_FAILED without ErrAlreadySettled, got resp=%+v err=%v", sr, err)
	}
	if sr, err := engRetry.Settle(ctx, id, settleReq2); err == nil || sr.Code != "LEDGER_WRITE_FAILED" || errors.Is(err, ErrAlreadySettled) {
		t.Fatalf("expected transient LEDGER_WRITE_FAILED without ErrAlreadySettled, got resp=%+v err=%v", sr, err)
	}
	sr2, err := engRetry.Settle(ctx, id, settleReq2)
	if err != nil || !sr2.Settled || sr2.LedgerRecordID != "led-retry-ok" {
		t.Fatalf("retry Settle failed: resp=%+v err=%v", sr2, err)
	}
	if quotaCalls.Load() != 2 || ledgerCalls.Load() != 2 {
		t.Fatalf("expected quotaCalls=2 (1 fail + 1 win), ledgerCalls=2 (1 fail + 1 win), got quota=%d ledger=%d", quotaCalls.Load(), ledgerCalls.Load())
	}
	if _, err := engRetry.Settle(ctx, id, settleReq2); !errors.Is(err, ErrAlreadySettled) {
		t.Fatalf("expected replay after completed retry to return ErrAlreadySettled, got %v", err)
	}

	// 3. USAGE_CONFLICT settles quota with unknownExposure=true before releasing lease without marking Settled.
	var conflictQuotaCalls int
	var conflictUnknown bool
	var conflictUsage *ObservedUsage
	engConflict := NewEngine(NewReservationStore(), EngineOptions{
		QuotaSettler: func(_ context.Context, _ Reservation, _ SettleRequest, u *ObservedUsage, unk bool) error {
			conflictQuotaCalls++
			conflictUnknown = unk
			conflictUsage = u
			return nil
		},
	})
	ev3, err := engConflict.Evaluate(ctx, id, evalReq)
	if err != nil {
		t.Fatal(err)
	}
	sr3, err := engConflict.Settle(ctx, id, SettleRequest{
		ReservationID: ev3.ReservationID,
		HTTPStatus:    http.StatusOK,
		ObservedUsage: &ObservedUsage{InputTokens: int64Ptr(1), OutputTokens: int64Ptr(1)},
		ResponseBody:  json.RawMessage(`{"usage":{"prompt_tokens":50,"completion_tokens":10}}`),
	})
	if !errors.Is(err, ErrInvalidRequest) || sr3.Code != "USAGE_CONFLICT" || !sr3.UnknownExposure || sr3.Settled {
		t.Fatalf("unexpected USAGE_CONFLICT response: resp=%+v err=%v", sr3, err)
	}
	if conflictQuotaCalls != 1 || !conflictUnknown || conflictUsage != nil {
		t.Fatalf("USAGE_CONFLICT did not settle quota as unknownExposure=true: calls=%d unknown=%v usage=%+v", conflictQuotaCalls, conflictUnknown, conflictUsage)
	}
	// Caller is not stranded with RESERVATION_ALREADY_SETTLED; corrected settle succeeds without double-charging quota.
	sr3Retry, err := engConflict.Settle(ctx, id, SettleRequest{
		ReservationID: ev3.ReservationID,
		HTTPStatus:    http.StatusOK,
		ResponseBody:  json.RawMessage(`{"usage":{"prompt_tokens":50,"completion_tokens":10}}`),
	})
	if err != nil || !sr3Retry.Settled || conflictQuotaCalls != 1 {
		t.Fatalf("follow-up settle after USAGE_CONFLICT failed: resp=%+v err=%v quotaCalls=%d", sr3Retry, err, conflictQuotaCalls)
	}
}

func TestBAICTransformCannotSubstituteExperience(t *testing.T) {
	for _, wire := range []string{WireBusinessAICode, WireAntigravityWeb} {
		e := NewEngine(NewReservationStore(), EngineOptions{
			RequestHookEvaluator: func(context.Context, Identity, ExtractedTarget, EvaluateRequest) (HookOutcome, error) {
				return HookOutcome{Allowed: true, Decision: "transform", TransformedBody: json.RawMessage(`{"aicode":{"experience":"other"}}`)}, nil
			},
			QuotaReserver: func(context.Context, Identity, ExtractedTarget, EvaluateRequest) (QuotaReservation, error) {
				t.Fatal("reserved against a substituted model")
				return QuotaReservation{}, nil
			},
		})
		req := EvaluateRequest{ProxyID: "edge", DestinationHost: "businessaicode.googleapis.com", DestinationPath: "/v1beta/projects/p/locations/global:generateContent", Method: "POST", WireFormat: wire, Body: json.RawMessage(`{"aicode":{"experience":"gemini-2.5-pro"}}`)}
		got, err := e.Evaluate(t.Context(), Identity{TenantID: "tenant", PrincipalID: "user"}, req)
		if err != nil || got.Code != "HOOK_TRANSFORM_INVALID" || got.Decision != DecisionDeny {
			t.Fatalf("wire %s: %+v %v", wire, got, err)
		}
	}
}
