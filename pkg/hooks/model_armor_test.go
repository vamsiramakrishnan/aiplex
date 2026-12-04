package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const modelArmorClean = `{"sanitizationResult":{"filterMatchState":"NO_MATCH_FOUND","invocationResult":"SUCCESS","filterResults":{"sdp":{"sdpFilterResult":{"inspectResult":{"executionState":"EXECUTION_SUCCESS","matchState":"NO_MATCH_FOUND"}}}}}}`

const modelArmorDetected = `{"sanitizationResult":{"filterMatchState":"MATCH_FOUND","invocationResult":"SUCCESS","filterResults":{"sdp":{"sdpFilterResult":{"inspectResult":{"executionState":"EXECUTION_SUCCESS","matchState":"MATCH_FOUND"}}}}}}`

const modelArmorTestOrigin = "https://modelarmor.us-central1.rep.googleapis.com"
const modelArmorTestTemplate = "projects/project-a/locations/us-central1/templates/pii"

type modelArmorRoundTrip func(*http.Request) (*http.Response, error)

func (f modelArmorRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func modelArmorTestPolicy() Policy {
	return Policy{ID: "pii", Scope: Scope{Kind: ScopeTenant}, NonText: "deny", Streaming: StreamingBuffer, Hooks: []Hook{{
		ID: "scanner", Type: TypeModelArmor, Phases: []string{PhaseRequest, PhaseResponse},
		ModelArmor: &ModelArmorConfig{Template: modelArmorTestTemplate, IdentityRef: "scanner", Action: ActionDeny},
	}}}
}

func modelArmorResponse(body string, status int) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func modelArmorTestRuntime(t *testing.T, transport modelArmorRoundTrip) Runtime {
	t.Helper()
	return Runtime{Client: &http.Client{Transport: transport}, GoogleToken: func(ctx context.Context, ref, origin string) (string, error) {
		if ref != "scanner" || origin != modelArmorTestOrigin {
			t.Errorf("incorrect credential binding: %s %s", ref, origin)
		}
		return "dedicated-scanner-token", nil
	}}
}

func TestModelArmorSingleCombinedRequestAndBothPhases(t *testing.T) {
	policy := modelArmorTestPolicy()
	if err := policy.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{PhaseRequest, PhaseResponse} {
		t.Run(phase, func(t *testing.T) {
			var calls atomic.Int32
			runtime := modelArmorTestRuntime(t, func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				if r.Header.Get("Authorization") != "Bearer dedicated-scanner-token" || r.Header.Get("Cookie") != "" {
					t.Error("scanner did not use its dedicated credential")
				}
				method, dataKey := "sanitizeUserPrompt", "userPromptData"
				if phase == PhaseResponse {
					method, dataKey = "sanitizeModelResponse", "modelResponseData"
				}
				if r.Method != "POST" || r.URL.Scheme+"://"+r.URL.Host != modelArmorTestOrigin || r.URL.Path != "/v1/"+modelArmorTestTemplate+":"+method {
					t.Errorf("unexpected SDK request: %s %s", r.Method, r.URL)
				}
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("invalid SDK request JSON: %v", err)
				}
				var data struct {
					Text string `json:"text"`
				}
				var name string
				if err := json.Unmarshal(body[dataKey], &data); err != nil || data.Text != "Reach alice@example.com now" {
					t.Errorf("split parts were not combined exactly (%v)", err)
				}
				if err := json.Unmarshal(body["name"], &name); err != nil || name != modelArmorTestTemplate || len(body) != 2 {
					t.Error("SDK request contains an unexpected template or payload field")
				}
				return modelArmorResponse(modelArmorDetected, 200), nil
			})
			out := Run(t.Context(), runtime, policy.Resolved(), Meta{Plane: PlaneModels}, phase, PlainText([]string{"Reach ali", "ce@exam", "ple.com now"}), nil)
			if !out.Refused() || out.Status != 403 || calls.Load() != 1 || len(out.Results) != 1 || out.Results[0].Rules[0].ID != "sdp_match" {
				t.Fatalf("combined match not blocked once: calls=%d outcome=%+v", calls.Load(), out)
			}
		})
	}
}

func TestModelArmorOnlyCompleteCleanSDPAllows(t *testing.T) {
	modify := func(fn func(map[string]any, map[string]any, map[string]any)) string {
		var response map[string]any
		if err := json.Unmarshal([]byte(modelArmorClean), &response); err != nil {
			t.Fatal(err)
		}
		result := response["sanitizationResult"].(map[string]any)
		filters := result["filterResults"].(map[string]any)
		inspect := filters["sdp"].(map[string]any)["sdpFilterResult"].(map[string]any)["inspectResult"].(map[string]any)
		fn(result, filters, inspect)
		body, _ := json.Marshal(response)
		return string(body)
	}
	tests := []struct {
		name, body string
		status     int
	}{
		{"clean", modelArmorClean, 0},
		{"detected", modelArmorDetected, 403},
		{"empty response", `{}`, 503},
		{"null result", `{"sanitizationResult":null}`, 503},
		{"no SDP", modify(func(_ map[string]any, f map[string]any, _ map[string]any) { delete(f, "sdp") }), 503},
		{"missing invocation", modify(func(r map[string]any, _ map[string]any, _ map[string]any) { delete(r, "invocationResult") }), 503},
		{"partial invocation", strings.Replace(modelArmorClean, `"SUCCESS"`, `"PARTIAL"`, 1), 503},
		{"failed invocation", strings.Replace(modelArmorClean, `"SUCCESS"`, `"FAILURE"`, 1), 503},
		{"unknown invocation", strings.Replace(modelArmorClean, `"SUCCESS"`, `99`, 1), 503},
		{"skipped with no match", strings.Replace(modelArmorClean, "EXECUTION_SUCCESS", "EXECUTION_SKIPPED", 1), 503},
		{"missing execution", modify(func(_ map[string]any, _ map[string]any, i map[string]any) { delete(i, "executionState") }), 503},
		{"unknown execution", modify(func(_ map[string]any, _ map[string]any, i map[string]any) { i["executionState"] = 99 }), 503},
		{"missing match", modify(func(_ map[string]any, _ map[string]any, i map[string]any) { delete(i, "matchState") }), 503},
		{"unknown match", modify(func(_ map[string]any, _ map[string]any, i map[string]any) { i["matchState"] = 99 }), 503},
		{"truncated findings", modify(func(_ map[string]any, _ map[string]any, i map[string]any) { i["findingsTruncated"] = true }), 503},
		{"findings contradict clean", modify(func(_ map[string]any, _ map[string]any, i map[string]any) {
			i["findings"] = []any{map[string]any{"infoType": "EMAIL_ADDRESS"}}
		}), 503},
		{"warning", modify(func(_ map[string]any, _ map[string]any, i map[string]any) {
			i["messageItems"] = []any{map[string]any{"messageType": "WARNING", "message": "untrusted-result-marker"}}
		}), 503},
		{"error", modify(func(_ map[string]any, _ map[string]any, i map[string]any) {
			i["messageItems"] = []any{map[string]any{"messageType": "ERROR", "message": "untrusted-result-marker"}}
		}), 503},
		{"unknown filter", modify(func(_ map[string]any, f map[string]any, _ map[string]any) { f["future_filter"] = map[string]any{} }), 503},
		{"null filter", modify(func(_ map[string]any, f map[string]any, _ map[string]any) { f["rai"] = nil }), 503},
		{"other filter skipped", modify(func(_ map[string]any, f map[string]any, _ map[string]any) {
			f["rai"] = map[string]any{"raiFilterResult": map[string]any{"executionState": "EXECUTION_SKIPPED", "matchState": "NO_MATCH_FOUND"}}
		}), 503},
		{"other filter detects", modify(func(r map[string]any, f map[string]any, _ map[string]any) {
			r["filterMatchState"] = "MATCH_FOUND"
			f["rai"] = map[string]any{"raiFilterResult": map[string]any{"executionState": "EXECUTION_SUCCESS", "matchState": "MATCH_FOUND"}}
		}), 403},
		{"aggregate contradiction", strings.Replace(modelArmorClean, `"filterMatchState":"NO_MATCH_FOUND"`, `"filterMatchState":"MATCH_FOUND"`, 1), 503},
		{"deidentify is not inspection", strings.Replace(modelArmorClean, "inspectResult", "deidentifyResult", 1), 503},
		{"unknown SDP mode", strings.Replace(modelArmorClean, "inspectResult", "redactResult", 1), 503},
		{"duplicate decision", strings.Replace(modelArmorClean, `"matchState":"NO_MATCH_FOUND"`, `"matchState":"MATCH_FOUND","matchState":"NO_MATCH_FOUND"`, 1), 503},
		{"malformed JSON", modelArmorClean[:len(modelArmorClean)-1], 503},
		{"top-level array", `[` + modelArmorClean + `]`, 503},
		{"numeric protobuf enums", strings.NewReplacer(`"NO_MATCH_FOUND"`, "1", `"EXECUTION_SUCCESS"`, "1", `"SUCCESS"`, "1").Replace(modelArmorClean), 0},
		{"optional new metadata", strings.Replace(modelArmorClean, `"filterResults":`, `"sanitizationMetadata":{"filterVersionConfig":{"filterVersion":"v2"}},"filterResults":`, 1), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runtime := modelArmorTestRuntime(t, func(*http.Request) (*http.Response, error) { return modelArmorResponse(tt.body, 200), nil })
			out := Run(t.Context(), runtime, modelArmorTestPolicy().Resolved(), Meta{}, PhaseRequest, PlainText([]string{"sample prompt"}), nil)
			if tt.status == 0 {
				if out.Action != Allow || len(out.Results) != 1 || len(out.Results[0].Rules) != 1 || out.Results[0].Rules[0].ID != "sdp_no_match" {
					t.Fatalf("clean result not explicitly recorded: %+v", out)
				}
			} else if !out.Refused() || out.Status != tt.status {
				t.Fatalf("status=%d want=%d outcome=%+v", out.Status, tt.status, out)
			}
			encoded, _ := json.Marshal(out)
			if strings.Contains(string(encoded), "untrusted-result-marker") {
				t.Fatal("Model Armor message content escaped into the outcome")
			}
		})
	}
}

func TestModelArmorTransportFailureNeverAllowsOrRetries(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int32
			runtime := modelArmorTestRuntime(t, func(*http.Request) (*http.Response, error) {
				calls.Add(1)
				response := modelArmorResponse(`{"error":{"message":"untrusted-result-marker"}}`, status)
				response.Header.Set("Location", "https://attacker.invalid/")
				return response, nil
			})
			out := Run(t.Context(), runtime, modelArmorTestPolicy().Resolved(), Meta{}, PhaseRequest, PlainText([]string{"text"}), nil)
			if !out.Refused() || out.Status != 503 || calls.Load() != 1 {
				t.Fatalf("failed inspection admitted or retried: calls=%d outcome=%+v", calls.Load(), out)
			}
		})
	}
	for _, failure := range []string{"token", "transport", "oversized reply", "wrong media"} {
		t.Run(failure, func(t *testing.T) {
			var calls atomic.Int32
			runtime := modelArmorTestRuntime(t, func(*http.Request) (*http.Response, error) {
				calls.Add(1)
				switch failure {
				case "transport":
					return nil, errors.New("untrusted-result-marker")
				case "oversized reply":
					return modelArmorResponse(strings.Repeat(" ", maxSidecarResponse+1), 200), nil
				case "wrong media":
					response := modelArmorResponse(modelArmorClean, 200)
					response.Header.Set("Content-Type", "text/plain")
					return response, nil
				}
				return nil, errors.New("unexpected call")
			})
			if failure == "token" {
				runtime.GoogleToken = func(context.Context, string, string) (string, error) {
					return "", errors.New("untrusted-result-marker")
				}
			}
			out := Run(t.Context(), runtime, modelArmorTestPolicy().Resolved(), Meta{}, PhaseRequest, PlainText([]string{"text"}), nil)
			if !out.Refused() || out.Status != 503 || failure == "token" && calls.Load() != 0 {
				t.Fatalf("failed inspection admitted or dispatched: %+v", out)
			}
		})
	}
}

func TestModelArmorBoundsAndCancellation(t *testing.T) {
	for name, parts := range map[string][]string{
		"empty":             {""},
		"sum exceeds bound": {strings.Repeat("a", MaxModelArmorTextBytes/2), strings.Repeat("b", MaxModelArmorTextBytes/2+1)},
		"too many parts":    make([]string, maxModelArmorParts+1),
	} {
		t.Run(name, func(t *testing.T) {
			runtime := Runtime{Client: &http.Client{}, GoogleToken: func(context.Context, string, string) (string, error) {
				t.Error("out-of-bound text acquired a credential")
				return "", nil
			}}
			out := Run(t.Context(), runtime, modelArmorTestPolicy().Resolved(), Meta{}, PhaseRequest, PlainText(parts), nil)
			if !out.Refused() || out.Status != 503 {
				t.Fatalf("unscanned input did not fail closed: %+v", out)
			}
		})
	}
	t.Run("deadline propagates to transport", func(t *testing.T) {
		cancelled := make(chan struct{})
		runtime := modelArmorTestRuntime(t, func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			close(cancelled)
			return nil, r.Context().Err()
		})
		policy := modelArmorTestPolicy()
		policy.Hooks[0].TimeoutMS = 20
		out := Run(t.Context(), runtime, policy.Resolved(), Meta{}, PhaseRequest, PlainText([]string{"text"}), nil)
		if !out.Refused() || out.Status != 503 {
			t.Fatalf("timeout did not refuse: %+v", out)
		}
		select {
		case <-cancelled:
		case <-time.After(time.Second):
			t.Fatal("HTTP operation did not receive cancellation")
		}
	})
}

func TestModelArmorPolicyRejectsUnsafeCombinations(t *testing.T) {
	for name, mutate := range map[string]func(*Policy){
		"implicit non-text allow": func(p *Policy) { p.NonText = "" },
		"uninspected stream":      func(p *Policy) { p.Streaming = StreamingPassthrough },
		"uninspectable allow":     func(p *Policy) { p.Hooks[0].OnUninspectable = "allow" },
		"implicit action":         func(p *Policy) { p.Hooks[0].ModelArmor.Action = "" },
		"unsupported transform":   func(p *Policy) { p.Hooks[0].ModelArmor.Action = ActionMask },
		"missing identity":        func(p *Policy) { p.Hooks[0].ModelArmor.IdentityRef = "" },
		"URL identity":            func(p *Policy) { p.Hooks[0].ModelArmor.IdentityRef = "https://attacker.invalid" },
		"global endpoint": func(p *Policy) {
			p.Hooks[0].ModelArmor.Template = strings.Replace(modelArmorTestTemplate, "us-central1", "global", 1)
		},
		"template URL": func(p *Policy) { p.Hooks[0].ModelArmor.Template = "https://attacker.invalid/" + modelArmorTestTemplate },
		"escaped location": func(p *Policy) {
			p.Hooks[0].ModelArmor.Template = strings.Replace(modelArmorTestTemplate, "us-central1", "us-central1%2F..", 1)
		},
		"extra path":       func(p *Policy) { p.Hooks[0].ModelArmor.Template += "/extra" },
		"query":            func(p *Policy) { p.Hooks[0].ModelArmor.Template += "?key=value" },
		"fragment":         func(p *Policy) { p.Hooks[0].ModelArmor.Template += "#ignored" },
		"multiple configs": func(p *Policy) { p.Hooks[0].HTTP = &HTTPConfig{Endpoint: "https://attacker.invalid", FailOpen: true} },
	} {
		t.Run(name, func(t *testing.T) {
			policy := modelArmorTestPolicy()
			mutate(&policy)
			if err := policy.Validate(); err == nil {
				t.Fatal("unsafe configuration was accepted")
			}
		})
	}
	for _, location := range []string{"us-central1", "europe-west4", "us", "eu"} {
		policy := modelArmorTestPolicy()
		policy.Hooks[0].ModelArmor.Template = strings.Replace(modelArmorTestTemplate, "us-central1", location, 1)
		if err := policy.Validate(); err != nil {
			t.Errorf("valid resource rejected: %v", err)
		}
	}
}

func TestModelArmorInspectsStructuredFieldsAndNestedEncodedArguments(t *testing.T) {
	for _, tc := range []struct{ name, format, body, marker string }{
		{"tool description", FormatGemini, `{"contents":[{"parts":[{"text":"hello"}]}],"tools":[{"functionDeclarations":[{"name":"send","description":"mail alice@example.com"}]}]}`, "alice@example.com"},
		{"schema property key", FormatGemini, `{"contents":[{"parts":[{"text":"hello"}]}],"tools":[{"functionDeclarations":[{"name":"send","parameters":{"type":"OBJECT","properties":{"alice@example.com":{"type":"STRING"}}}}]}]}`, "alice@example.com"},
		{"numeric argument", FormatGemini, `{"contents":[{"parts":[{"functionCall":{"name":"lookup","args":{"ssn":123456789}}}]}]}`, "123456789"},
		{"metadata value", FormatGemini, `{"contents":[{"parts":[{"text":"hello"}]}],"labels":{"owner":"alice@example.com"}}`, "alice@example.com"},
		{"decoded key", FormatGemini, `{"contents":[{"parts":[{"text":"hello"}]}],"labels":{"alice\u0040example.com":"owner"}}`, "alice@example.com"},
		{"nested JSON tool arguments", FormatOpenAIChat, `{"messages":[{"role":"assistant","tool_calls":[{"type":"function","function":{"name":"send","arguments":"{\"email\":\"alice\\u0040example.com\"}"}}]}]}`, "alice@example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content, err := ExtractRequest(tc.format, []byte(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			runtime := modelArmorTestRuntime(t, func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				var body struct {
					UserPromptData struct {
						Text string `json:"text"`
					} `json:"userPromptData"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !strings.Contains(body.UserPromptData.Text, tc.marker) {
					t.Errorf("structured field escaped inspection: %v", err)
				}
				return modelArmorResponse(modelArmorDetected, 200), nil
			})
			out := Run(t.Context(), runtime, modelArmorTestPolicy().Resolved(), Meta{Plane: PlaneModels}, PhaseRequest, content, nil)
			if !out.Refused() || out.Status != 403 || calls.Load() != 1 || out.Body != nil {
				t.Fatalf("structured inspection must block once without rewriting: calls=%d outcome=%+v", calls.Load(), out)
			}
		})
	}
}

func TestModelArmorStructuredViewsRespectPriorTransformsAndTotalBound(t *testing.T) {
	content, err := ExtractRequest(FormatGemini, []byte(`{"contents":[{"parts":[{"text":"alice@example.com"}]}],"tools":[{"description":"public schema"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	policy := modelArmorTestPolicy()
	policy.Hooks = append([]Hook{redactHook("mask", mask("email", "email"))}, policy.Hooks...)
	runtime := modelArmorTestRuntime(t, func(r *http.Request) (*http.Response, error) {
		var body struct {
			UserPromptData struct {
				Text string `json:"text"`
			} `json:"userPromptData"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.Contains(body.UserPromptData.Text, "alice@example.com") || !strings.Contains(body.UserPromptData.Text, "public schema") {
			t.Errorf("structured view ignored prior transforms or metadata: %v", err)
		}
		return modelArmorResponse(modelArmorClean, 200), nil
	})
	out := Run(t.Context(), runtime, policy.Resolved(), Meta{}, PhaseRequest, content, nil)
	if out.Action != Transform || strings.Contains(string(out.Body), "alice@example.com") {
		t.Fatalf("prior redaction lost: %+v", out)
	}
	large, err := ExtractRequest(FormatGemini, []byte(`{"contents":[{"parts":[{"text":"`+strings.Repeat("x", MaxModelArmorTextBytes/2)+`"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	runtime.GoogleToken = func(context.Context, string, string) (string, error) {
		t.Error("oversized combined views acquired credentials")
		return "", nil
	}
	out = Run(t.Context(), runtime, modelArmorTestPolicy().Resolved(), Meta{}, PhaseRequest, large, nil)
	if !out.Refused() || out.Status != 503 {
		t.Fatalf("combined view bound ignored: %+v", out)
	}
}

func TestModelArmorRefusesAmbiguousNestedJSONWithoutRejectingPlainCode(t *testing.T) {
	for _, tc := range []struct {
		name, arguments string
		refuse          bool
	}{
		{"duplicate keys with escaped content", `{"email":"alice\u0040example.com","email":"public"}`, true},
		{"nested structure beyond bound", strings.Repeat("[", maxJSONDepth+1) + "0" + strings.Repeat("]", maxJSONDepth+1), true},
		{"nested object beyond bound", strings.Repeat(`{"v":`, maxJSONDepth+1) + "0" + strings.Repeat("}", maxJSONDepth+1), true},
		{"nested structure beyond standard decoder bound", strings.Repeat("[", 10_001) + "0" + strings.Repeat("]", 10_001), true},
		{"ordinary code string", `{ return user.email; }`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arguments, _ := json.Marshal(tc.arguments)
			body := []byte(`{"messages":[{"role":"assistant","tool_calls":[{"type":"function","function":{"name":"example","arguments":` + string(arguments) + `}}]}]}`)
			content, err := ExtractRequest(FormatOpenAIChat, body)
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			runtime := modelArmorTestRuntime(t, func(*http.Request) (*http.Response, error) {
				calls.Add(1)
				return modelArmorResponse(modelArmorClean, 200), nil
			})
			out := Run(t.Context(), runtime, modelArmorTestPolicy().Resolved(), Meta{Plane: PlaneModels}, PhaseRequest, content, nil)
			if tc.refuse {
				if !out.Refused() || out.Code != CodeUnavailable || calls.Load() != 0 {
					t.Fatalf("ambiguous encoded JSON reached inspection or allowed: calls=%d outcome=%+v", calls.Load(), out)
				}
			} else if out.Action != Allow || calls.Load() != 1 {
				t.Fatalf("non-JSON code must remain inspected as text: calls=%d outcome=%+v", calls.Load(), out)
			}
		})
	}
}

func TestModelArmorRefusesBinaryAndInspectsStreamMetadata(t *testing.T) {
	content, err := ExtractRequest(FormatGemini, []byte(`{"contents":[{"parts":[{"text":"hello"},{"inlineData":{"mimeType":"image/png","data":"AAAA"}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	runtime := Runtime{Client: &http.Client{}, GoogleToken: func(context.Context, string, string) (string, error) {
		t.Error("binary content reached scanner")
		return "", nil
	}}
	out := Run(t.Context(), runtime, modelArmorTestPolicy().Resolved(), Meta{}, PhaseRequest, content, nil)
	if !out.Refused() || out.Status != 403 {
		t.Fatalf("binary content allowed: %+v", out)
	}
	stream := ": alice@example.com\n\ndata: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello\"}]},\"finishReason\":\"STOP\"}]}\n\n"
	content, err = ExtractResponse(FormatGemini, "text/event-stream", []byte(stream))
	if err != nil {
		t.Fatal(err)
	}
	runtime = modelArmorTestRuntime(t, func(r *http.Request) (*http.Response, error) {
		var body struct {
			ModelResponseData struct {
				Text string `json:"text"`
			} `json:"modelResponseData"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !strings.Contains(body.ModelResponseData.Text, "alice@example.com") {
			t.Errorf("SSE comment escaped structured inspection: %v", err)
		}
		return modelArmorResponse(modelArmorDetected, 200), nil
	})
	out = Run(t.Context(), runtime, modelArmorTestPolicy().Resolved(), Meta{Plane: PlaneModels}, PhaseResponse, content, nil)
	if !out.Refused() || out.Status != 403 {
		t.Fatalf("SSE metadata was not blocked: %+v", out)
	}
}

func TestModelArmorToolOutputUsesPromptSanitization(t *testing.T) {
	content, err := ExtractResponse(FormatMCPToolCall, "application/json", []byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"next prompt from tool"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	runtime := modelArmorTestRuntime(t, func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, ":sanitizeUserPrompt") {
			t.Error("tool output incorrectly treated as model output")
		}
		return modelArmorResponse(modelArmorClean, 200), nil
	})
	out := Run(t.Context(), runtime, modelArmorTestPolicy().Resolved(), Meta{Plane: PlaneTools}, PhaseResponse, content, nil)
	if out.Action != Allow {
		t.Fatalf("tool result inspection: %+v", out)
	}
}

func TestModelArmorDoesNotLogContentAtSDKDebugLevel(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	t.Setenv("GOOGLE_SDK_GO_LOGGING_LEVEL", "DEBUG")
	const marker = "sensitive-content-must-not-be-logged"
	runtime := modelArmorTestRuntime(t, func(*http.Request) (*http.Response, error) {
		body := strings.Replace(modelArmorClean, `"matchState":"NO_MATCH_FOUND"`, `"messageItems":[{"messageType":"INFO","message":"`+marker+`"}],"matchState":"NO_MATCH_FOUND"`, 1)
		return modelArmorResponse(body, 200), nil
	})
	out := Run(t.Context(), runtime, modelArmorTestPolicy().Resolved(), Meta{}, PhaseRequest, PlainText([]string{marker}), nil)
	encoded, _ := json.Marshal(out)
	if out.Action != Allow || strings.Contains(logs.String(), marker) || strings.Contains(string(encoded), marker) || strings.Contains(logs.String(), "dedicated-scanner-token") {
		t.Fatal("inspection content or credentials entered logs/results")
	}
}
