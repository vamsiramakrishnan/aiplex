package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

const modelArmorOrigin = "https://modelarmor.us-central1.rep.googleapis.com"
const modelArmorHookSpec = `{"id":"pii","scope":{"kind":"tenant"},"non_text":"deny","streaming":"buffer","hooks":[{"id":"scanner","type":"model_armor","phases":["request","response"],"model_armor":{"template":"projects/project-a/locations/us-central1/templates/pii","identity_ref":"scanner","action":"deny"}}]}`

func modelArmorResult(match, execution string) string {
	return `{"sanitizationResult":{"filterMatchState":"` + match + `","invocationResult":"SUCCESS","filterResults":{"sdp":{"sdpFilterResult":{"inspectResult":{"executionState":"` + execution + `","matchState":"` + match + `"}}}}}}`
}

// installModelArmorRuntime uses the real tenant credential runtime and IAM
// impersonation exchange against a loopback mock. Only Model Armor's transport
// is mocked; no cloud credentials or live provider calls are needed.
func installModelArmorRuntime(t *testing.T, f *quotaHostModelFixture, scan func(*http.Request) (int, string)) *atomic.Int32 {
	t.Helper()
	var tokenCalls atomic.Int32
	t.Setenv("AIPLEX_TEST_SCANNER_BASE_TOKEN", "scanner-base-"+hookMarker)
	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer scanner-base-"+hookMarker || !strings.HasSuffix(r.URL.Path, "/scanner@project-a.iam.gserviceaccount.com:generateAccessToken") {
			t.Error("IAM exchange did not use the dedicated server identity")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "scanner-access-" + hookMarker, "expireTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	t.Cleanup(iam.Close)
	cfg := f.handler.Runtime.Config
	cfg.Network.AllowedOrigins = append(cfg.Network.AllowedOrigins, iam.URL, modelArmorOrigin)
	cfg.Identities = append(cfg.Identities, connections.Identity{
		ID: "scanner", TenantID: "tenant", Type: "gcp-sa-impersonation", TokenEnv: "AIPLEX_TEST_SCANNER_BASE_TOKEN",
		ServiceAccountEmail: "scanner@project-a.iam.gserviceaccount.com", IAMCredentialsURL: iam.URL,
		AllowedOrigins: []string{modelArmorOrigin},
	})
	runtime, err := connections.New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := runtime.HTTP.Transport
	runtime.HTTP.Transport = accountRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme+"://"+r.URL.Host != modelArmorOrigin {
			return base.RoundTrip(r)
		}
		if r.Header.Get("Authorization") != "Bearer scanner-access-"+hookMarker || r.Header.Get("X-Goog-Iap-Jwt-Assertion") != "" || r.Header.Get("Cookie") != "" {
			t.Error("inspection credential was not isolated from the caller")
		}
		status, body := scan(r)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	f.handler.Runtime = runtime
	return &tokenCalls
}

func TestModelArmorRequestDenialPrecedesLeaseAndProvider(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		status       int
	}{
		{"sensitive", modelArmorResult("MATCH_FOUND", "EXECUTION_SUCCESS"), 403},
		{"skipped", modelArmorResult("NO_MATCH_FOUND", "EXECUTION_SKIPPED"), 503},
		{"missing SDP", `{"sanitizationResult":{"invocationResult":"SUCCESS","filterMatchState":"NO_MATCH_FOUND","filterResults":{}}}`, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := newLeakProbe(t)
			f := quotaHostModelNew(t, true, func(http.ResponseWriter, *http.Request) { t.Error("refused prompt reached provider") }, nil)
			records := attachLedger(t, f.handler)
			var scans atomic.Int32
			tokens := installModelArmorRuntime(t, f, func(r *http.Request) (int, string) {
				scans.Add(1)
				if !strings.HasSuffix(r.URL.Path, ":sanitizeUserPrompt") {
					t.Error("request used response inspection API")
				}
				var request struct {
					UserPromptData struct {
						Text string `json:"text"`
					} `json:"userPromptData"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !strings.Contains(request.UserPromptData.Text, "mail "+hookEmail) {
					t.Errorf("request content not inspected: %v", err)
				}
				return 200, tc.result
			})
			if err := f.handler.validateHookPolicy(t.Context(), "tenant", "pii", []byte(modelArmorHookSpec)); err != nil {
				t.Fatal(err)
			}
			putHookPolicy(t, f.resources, modelArmorHookSpec)
			body := strings.Replace(quotaHostModelBody, "hello", "mail "+hookEmail, 1)
			request := f.request("generateContent", "scanner-request", body, false)
			request.Header.Set("X-Goog-Iap-Jwt-Assertion", "incoming-user-assertion")
			request.Header.Set("Cookie", "incoming-cookie")
			w := httptest.NewRecorder()
			f.serve(w, request, false)
			if w.Code != tc.status || f.calls.Load() != 0 || scans.Load() != 1 || tokens.Load() != 1 || w.Header().Get(execution.AttemptHeader) != "" {
				t.Fatalf("inspection refusal was not before dispatch/lease: status=%d provider=%d scans=%d tokens=%d attempt=%q body=%s", w.Code, f.calls.Load(), scans.Load(), tokens.Load(), w.Header().Get(execution.AttemptHeader), w.Body.String())
			}
			probe.assertClean(t, records(), w.Body.String())
			if !strings.Contains(probe.metricText(t), "aiplex.hook.type=model_armor") {
				t.Error("Model Armor decisions must have their own bounded hook type in metrics")
			}
		})
	}
}

func TestModelArmorEmptyRequestsAndNativeControlsRefuseBeforeScanner(t *testing.T) {
	f := quotaHostModelNew(t, false, func(http.ResponseWriter, *http.Request) { t.Error("uninspectable request dispatched") }, nil)
	var scans atomic.Int32
	tokens := installModelArmorRuntime(t, f, func(*http.Request) (int, string) {
		scans.Add(1)
		return 200, modelArmorResult("NO_MATCH_FOUND", "EXECUTION_SUCCESS")
	})
	for _, tc := range []struct{ name, operation, body, spec string }{
		{"empty generation", "models.generateContent", "", modelArmorHookSpec},
		{"empty request-only generation", "models.generateContent", "", strings.Replace(modelArmorHookSpec, `["request","response"]`, `["request"]`, 1)},
		{"BAIC configuration", modelapi.BusinessAICodeQueryConfigOperation, `{}`, modelArmorHookSpec},
		{"BAIC licenses", modelapi.BusinessAICodeFetchLicensesOperation, `{}`, modelArmorHookSpec},
	} {
		t.Run(tc.name, func(t *testing.T) {
			putHookPolicy(t, f.resources, tc.spec)
			r := f.request("generateContent", "", tc.body, false)
			m := &modelHooks{hookExchange: f.handler.newHookExchange(r, "tenant", nil, hooks.PlaneModels), surfaceID: "surface"}
			_, _, err := m.Request(r.Context(), modelapi.HookExchange{Operation: modelapi.Operation{ID: tc.operation, Transport: modelapi.HTTP}}, []byte(tc.body))
			if err == nil || scans.Load() != 0 || tokens.Load() != 0 {
				t.Fatalf("uninspectable operation did not refuse before scanning: %v", err)
			}
		})
	}
}

func TestModelArmorWithholdsUninspectedProviderErrors(t *testing.T) {
	for _, quota := range []bool{false, true} {
		t.Run(map[bool]string{false: "without quota", true: "with quota"}[quota], func(t *testing.T) {
			probe := newLeakProbe(t)
			f := quotaHostModelNew(t, false, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "7")
				w.Header().Set("X-Goog-Request-Id", hookMarker)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":{"message":"`+hookEmail+`"}}`)
			}, nil)
			if !quota {
				f.handler.Quota = nil
			}
			records := attachLedger(t, f.handler)
			var scans atomic.Int32
			installModelArmorRuntime(t, f, func(*http.Request) (int, string) {
				scans.Add(1)
				return 200, modelArmorResult("NO_MATCH_FOUND", "EXECUTION_SUCCESS")
			})
			putHookPolicy(t, f.resources, modelArmorHookSpec)
			w := httptest.NewRecorder()
			f.serve(w, f.request("generateContent", "scanner-error", quotaHostModelBody, false), false)
			if w.Code != 429 || w.Header().Get("Retry-After") != "7" || w.Header().Get("X-Goog-Request-Id") != "" || !strings.Contains(w.Body.String(), "UPSTREAM_ERROR_WITHHELD") || scans.Load() != 1 {
				t.Fatalf("unsafe provider error delivery: status=%d headers=%v scans=%d body=%s", w.Code, w.Header(), scans.Load(), w.Body.String())
			}
			if quota {
				attempt := quotaHostModelAttempt(t, f, w.Header().Get(execution.AttemptHeader))
				// A request-count policy counts the admitted exchange even when
				// the provider rejects it; body withholding must not change that.
				if attempt.Decision.State != "settled" || attempt.Actual["requests"] != 1 {
					t.Fatalf("provider rejection accounting changed: %+v", attempt)
				}
			}
			got := records()
			if len(got) != 1 || got[0].Hooks == nil || len(got[0].Hooks.Results) != 2 || got[0].Hooks.Results[1].Decision != "skipped" || got[0].Hooks.Results[1].Rules[0].ID != "provider_error_withheld" {
				t.Fatalf("uninspected error was not explicitly recorded: %+v", got)
			}
			probe.assertClean(t, got, w.Body.String())
		})
	}
}

func TestModelArmorToolErrorContentInspectedAfterAccounting(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			probe := newLeakProbe(t)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Request-Id", hookMarker)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"rpc","error":{"code":-32000,"message":"mail `+hookEmail+`","data":{"person":"`+hookMarker+`"}}}`)
			}))
			t.Cleanup(upstream.Close)
			t.Setenv("COHESION_HOST_CREDENTIAL", "operator-tool-token")
			h, quota, request := protectedToolFixture(t, upstream.URL+"/mcp")
			records := attachLedger(t, h)
			var scans atomic.Int32
			installModelArmorRuntime(t, &quotaHostModelFixture{handler: h}, func(r *http.Request) (int, string) {
				scans.Add(1)
				if !strings.HasSuffix(r.URL.Path, ":sanitizeUserPrompt") {
					t.Error("tool response did not use input inspection")
				}
				var body struct {
					UserPromptData struct {
						Text string `json:"text"`
					} `json:"userPromptData"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				match := "NO_MATCH_FOUND"
				if strings.Contains(body.UserPromptData.Text, hookEmail) {
					match = "MATCH_FOUND"
				}
				return 200, modelArmorResult(match, "EXECUTION_SUCCESS")
			})
			putHookPolicy(t, h.Store, modelArmorHookSpec)
			w := httptest.NewRecorder()
			h.NativeTool(w, request("scanner-tool-error"))
			if status == http.StatusOK {
				if w.Code != 403 || scans.Load() != 2 {
					t.Fatalf("JSON-RPC error not inspected and blocked: status=%d scans=%d body=%s", w.Code, scans.Load(), w.Body.String())
				}
				attempt, err := quota.Engines()["tenant"].GetAttempt(t.Context(), "tenant", w.Header().Get(execution.AttemptHeader))
				if err != nil || attempt.Decision.State != "settled" || attempt.Actual["calls"] != 1 || attempt.Actual["requests"] != 1 {
					t.Fatalf("tool result denial changed completed accounting: state=%s actual=%v err=%v", attempt.Decision.State, attempt.Actual, err)
				}
			} else if w.Code != 502 || scans.Load() != 1 || w.Header().Get("X-Aiplex-Error-Code") != "UPSTREAM_RESPONSE_INVALID" {
				t.Fatalf("invalid tool response not safely replaced: status=%d scans=%d body=%s", w.Code, scans.Load(), w.Body.String())
			}
			if w.Header().Get("X-Request-Id") == hookMarker {
				t.Fatal("uninspected upstream error header leaked")
			}
			probe.assertClean(t, records(), w.Body.String())
		})
	}
}

func TestModelArmorResponseDenialPreservesProviderAccounting(t *testing.T) {
	for _, tc := range []struct {
		name, match string
		status      int
	}{{"clean", "NO_MATCH_FOUND", 200}, {"detected", "MATCH_FOUND", 403}} {
		t.Run(tc.name, func(t *testing.T) {
			probe := newLeakProbe(t)
			response := quotaHostModelTerminal
			if tc.status != 200 {
				response = strings.Replace(response, "native answer", "mail "+hookEmail, 1)
			}
			f := quotaHostModelNew(t, true, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, response)
			}, nil)
			records := attachLedger(t, f.handler)
			var scans atomic.Int32
			installModelArmorRuntime(t, f, func(r *http.Request) (int, string) {
				scans.Add(1)
				if strings.HasSuffix(r.URL.Path, ":sanitizeModelResponse") {
					return 200, modelArmorResult(tc.match, "EXECUTION_SUCCESS")
				}
				return 200, modelArmorResult("NO_MATCH_FOUND", "EXECUTION_SUCCESS")
			})
			putHookPolicy(t, f.resources, modelArmorHookSpec)
			w := httptest.NewRecorder()
			f.serve(w, f.request("generateContent", "scanner-response", quotaHostModelBody, false), false)
			if w.Code != tc.status || f.calls.Load() != 1 || scans.Load() != 2 {
				t.Fatalf("response inspection: status=%d provider=%d scans=%d body=%s", w.Code, f.calls.Load(), scans.Load(), w.Body.String())
			}
			quotaHostModelAssertSettled(t, f, w.Header().Get(execution.AttemptHeader))
			if tc.status == 200 && w.Body.String() != quotaHostModelTerminal {
				t.Fatal("clean inspection altered native response or metering bytes")
			}
			probe.assertClean(t, records(), w.Body.String())
		})
	}
}

func TestModelArmorIdentityAndDestinationCheckedOnSaveAndRun(t *testing.T) {
	for name, mutate := range map[string]func(*connections.Runtime){
		"different tenant": func(r *connections.Runtime) { r.Config.Identities[1].TenantID = "another-tenant" },
		"unbound identity": func(r *connections.Runtime) {
			r.Config.Identities[1].AllowedOrigins = []string{"https://modelarmor.europe-west4.rep.googleapis.com"}
		},
		"unapproved network": func(r *connections.Runtime) { r.Config.Network.AllowedOrigins = []string{"https://other.example"} },
		"plain bearer":       func(r *connections.Runtime) { r.Config.Identities[1].Type = "bearer-env" },
		"incoming user WIF": func(r *connections.Runtime) {
			r.Config.Identities[1].Type = "gcp-wif-sts"
			r.Config.Identities[1].SubjectTokenSource = "inbound_jwt"
		},
		"other cloud": func(r *connections.Runtime) { r.Config.Identities[1].Type = "azure-default" },
		"wrong scopes": func(r *connections.Runtime) {
			r.Config.Identities[1].Scopes = []string{"https://www.googleapis.com/auth/drive"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := quotaHostModelNew(t, false, func(http.ResponseWriter, *http.Request) { t.Error("invalid scanner binding dispatched") }, nil)
			var scans atomic.Int32
			tokens := installModelArmorRuntime(t, f, func(*http.Request) (int, string) {
				scans.Add(1)
				return 200, modelArmorResult("NO_MATCH_FOUND", "EXECUTION_SUCCESS")
			})
			mutate(f.handler.Runtime)
			if err := f.handler.validateHookPolicy(context.Background(), "tenant", "pii", []byte(modelArmorHookSpec)); err == nil {
				t.Fatal("unsafe scanner identity accepted on save")
			}
			policy, err := hooks.DecodePolicy("pii", []byte(modelArmorHookSpec))
			if err != nil {
				t.Fatal(err)
			}
			out := hooks.Run(t.Context(), f.handler.hookRuntime("tenant"), policy.Resolved(), hooks.Meta{}, hooks.PhaseRequest, hooks.PlainText([]string{"text"}), nil)
			if !out.Refused() || out.Status != 503 || tokens.Load() != 0 || scans.Load() != 0 {
				t.Fatalf("runtime binding was not rechecked: tokens=%d scans=%d outcome=%+v", tokens.Load(), scans.Load(), out)
			}
		})
	}
}
