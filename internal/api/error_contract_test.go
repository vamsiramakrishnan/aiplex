package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

type errorContractFixture struct {
	Cases []struct {
		Name    string            `json:"name"`
		Source  string            `json:"source"`
		Native  bool              `json:"native"`
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    json.RawMessage   `json:"body"`
		Text    *string           `json:"text"`
		Expect  struct {
			Code              string   `json:"code"`
			RevisionConflict  bool     `json:"revision_conflict"`
			RevisionRequired  bool     `json:"revision_required"`
			RetryAfterSeconds *float64 `json:"retry_after_seconds"`
			RequestID         *string  `json:"request_id"`
			AttemptID         string   `json:"attempt_id"`
			ETag              string   `json:"etag"`
		} `json:"expect"`
	} `json:"cases"`
}

func TestErrorContractMatchesControlPlaneFixture(t *testing.T) {
	path := filepath.Join("..", "..", "schemas", "control-plane", "testdata", "errors.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read error contract fixture: %v", err)
	}
	var fixture errorContractFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode error contract fixture: %v", err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("fixture has no cases")
	}

	// Fix only the decision inputs. The quota host derives the amounts,
	// recovery URL and message, then the access point renders each wire.
	budgetRefusal := func(protocol string) func(*testing.T) *httptest.ResponseRecorder {
		return func(t *testing.T) *httptest.ResponseRecorder {
			host := &QuotaHost{}
			host.SetSelfServiceTopUpURL(nil, "https://example.org/topup")
			budget := budgets.Budget{ID: "demo", DisplayName: "Demo"}
			denied := &quotaplex.AdmissionDenied{Decision: quotaplex.Decision{
				Reason: quotaplex.ReasonBudgetExhausted, BudgetID: budget.ID, RetryAfter: 45 * time.Second,
				Shortfall: quotaplex.BudgetShortfall{Available: 2, Reservation: 5},
			}}
			err := host.budgetAdmissionError(t.Context(), "tenant", denied, budgetDraws{
				Matches: []budgets.Match{{ID: budget.ID, Budget: budget, Direct: true}},
				Draws:   []quotaplex.BudgetDraw{{ID: budget.ID, Unit: quotaplex.DrawTokens}},
			})
			status := quotaHostTestStatus(t, err, http.StatusTooManyRequests)
			rec := httptest.NewRecorder()
			for key, value := range status.Headers {
				rec.Header().Set(key, value)
			}
			rec.Header().Set("Retry-After", strconv.Itoa(int(status.RetryAfter/time.Second)))
			refuseNative(rec, protocol, status.Status, status.Code, status.Message)
			return rec
		}
	}

	producers := map[string]func(t *testing.T) *httptest.ResponseRecorder{
		"OpenAI quota refusal":    budgetRefusal(WireOpenAIChat),
		"Anthropic quota refusal": budgetRefusal(WireAnthropic),
		"Bedrock quota refusal":   budgetRefusal(WireBedrockConverse),
		"Google quota refusal":    budgetRefusal(WireGenAI),
		"upstream OpenAI quota refusal": func(t *testing.T) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			wire := &nativeErrorWriter{ResponseWriter: rec, protocol: WireOpenAIChat}
			wire.Header().Set("Content-Type", "application/json")
			wire.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(wire, `{"error":{"code":"insufficient_quota","type":"insufficient_quota","param":null,"message":"provider quota exceeded"}}`)
			wire.finish()
			return rec
		},
		"stale revision on a budget": func(t *testing.T) *httptest.ResponseRecorder {
			b := budgetAPINew(t, true)
			spec := `{"id":"team","display_name":"Team","limit":{"amount":"100","unit":"requests"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"}}`
			w1 := contractReq(b.api, http.MethodPut, "/api/v1/budgets/team", spec, map[string]string{"If-Match": `"0"`})
			if w1.Code != http.StatusOK {
				t.Fatalf("seed budget: %d %s", w1.Code, w1.Body.String())
			}
			return contractReq(b.api, http.MethodPut, "/api/v1/budgets/team", spec, map[string]string{"If-Match": `"99"`})
		},
		"stale revision on a configuration object": func(t *testing.T) *httptest.ResponseRecorder {
			r, store := newContractLLMRouter(t)
			_ = store.PutProviderConfig(context.Background(), &models.ProviderConfig{Provider: "openai", BaseURL: "https://api.openai.com", Enabled: true})
			cfgBody := `{"model_id":"gpt-4","backends":[{"provider":"openai","model_id":"gpt-4","weight":100,"enabled":true}]}`
			return contractReq(r, http.MethodPut, "/api/v1/llm/routes/gpt-4", cfgBody, map[string]string{"If-Match": `"5"`})
		},
		"412 from an intermediary, with no AIPlex code": func(t *testing.T) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "text/plain")
			rec.WriteHeader(http.StatusPreconditionFailed)
			_, _ = rec.WriteString("Precondition Failed")
			return rec
		},
		"QuotaPlex is not enabled": func(t *testing.T) *httptest.ResponseRecorder {
			b := budgetAPINew(t, false)
			spec := `{"id":"team","display_name":"Team","limit":{"amount":"100","unit":"requests"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"}}`
			return contractReq(b.api, http.MethodPut, "/api/v1/budgets/team", spec, map[string]string{"If-Match": `"0"`})
		},
		"budget still has children": func(t *testing.T) *httptest.ResponseRecorder {
			b := budgetAPINew(t, true)
			_, err := b.h.Store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: budgets.Kind, ID: "team", Spec: []byte(`{"id":"team","display_name":"Team","limit":{"amount":"100","unit":"requests"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"}}`)}, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = b.h.Store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: budgets.Kind, ID: "child", Spec: []byte(`{"id":"child","parent":"team","display_name":"Child","limit":{"amount":"50","unit":"requests"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"}}`)}, 0)
			if err != nil {
				t.Fatal(err)
			}
			return contractReq(b.api, http.MethodDelete, "/api/v1/budgets/team", "", map[string]string{"If-Match": `"1"`})
		},
		"record already exists": func(t *testing.T) *httptest.ResponseRecorder {
			store := registry.NewMemoryStore()
			h := NewA2AHandler(store)
			r := chi.NewRouter()
			r.Use(RequestID)
			r.Post("/api/v1/a2a/delegations", h.RecordDelegation)
			body := `{"id":"del-1","caller_agent_id":"a","callee_agent_id":"b","task_type":"chat","status":"pending"}`
			if w1 := contractReq(r, http.MethodPost, "/api/v1/a2a/delegations", body, nil); w1.Code != http.StatusCreated {
				t.Fatalf("seed delegation: %d %s", w1.Code, w1.Body.String())
			}
			return contractReq(r, http.MethodPost, "/api/v1/a2a/delegations", body, nil)
		},
		"budget write without If-Match": func(t *testing.T) *httptest.ResponseRecorder {
			b := budgetAPINew(t, true)
			spec := `{"id":"team","display_name":"Team","limit":{"amount":"100","unit":"requests"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"}}`
			if w1 := contractReq(b.api, http.MethodPut, "/api/v1/budgets/team", spec, map[string]string{"If-Match": `"0"`}); w1.Code != http.StatusOK {
				t.Fatalf("seed budget: %d %s", w1.Code, w1.Body.String())
			}
			return contractReq(b.api, http.MethodDelete, "/api/v1/budgets/team", "", nil)
		},
		"configuration write without If-Match": func(t *testing.T) *httptest.ResponseRecorder {
			r, store := newContractLLMRouter(t)
			_ = store.PutProviderConfig(context.Background(), &models.ProviderConfig{Provider: "openai", BaseURL: "https://api.openai.com", Enabled: true})
			cfgBody := `{"model_id":"gpt-4","backends":[{"provider":"openai","model_id":"gpt-4","weight":100,"enabled":true}]}`
			if w1 := contractReq(r, http.MethodPut, "/api/v1/llm/routes/gpt-4", cfgBody, map[string]string{"If-Match": `"0"`}); w1.Code != http.StatusOK {
				t.Fatalf("seed route: %d %s", w1.Code, w1.Body.String())
			}
			return contractReq(r, http.MethodPut, "/api/v1/llm/routes/gpt-4", cfgBody, nil)
		},
		"rate limited": func(t *testing.T) *httptest.ResponseRecorder {
			handler := RequestID(RateLimit(1)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})))
			_ = contractReq(handler, http.MethodGet, "/test", "", map[string]string{"X-Request-Id": "req-ok"})
			return contractReq(handler, http.MethodGet, "/test", "", map[string]string{"X-Request-Id": "req-limit"})
		},
		"plain-text refusal on an access point, code in the header": func(t *testing.T) *httptest.ResponseRecorder {
			f := newAPFixture(t)
			return contractReq(RequestID(f.router), http.MethodGet, "/ap/ide/mcp", "", map[string]string{"X-Request-Id": "req-ap"})
		},
		"MCP tenant suspension retains the symbolic authority code": func(t *testing.T) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			rec.Header().Set(AccessPointRequestIDHeader, "req-tenant-suspended")
			writeMCPAuthorityFailure(rec, json.RawMessage(`"discovery"`), &execution.StatusError{
				Status:  http.StatusForbidden,
				Code:    tenants.CodeSuspended,
				Message: "tenant is suspended",
			})
			return rec
		},
		"MCP authority outage retains the symbolic authority code": func(t *testing.T) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			rec.Header().Set(AccessPointRequestIDHeader, "req-authority-unavailable")
			writeMCPAuthorityFailure(rec, json.RawMessage(`"discovery"`), &execution.StatusError{
				Status:  http.StatusServiceUnavailable,
				Code:    "AUTHORIZATION_UNAVAILABLE",
				Message: "current execution authority is unavailable",
			})
			return rec
		},
		"MCP tenant generation conflict is not a resource revision conflict": func(t *testing.T) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			rec.Header().Set(AccessPointRequestIDHeader, "req-tenant-changed")
			writeMCPAuthorityFailure(rec, json.RawMessage(`"discovery"`), &execution.StatusError{
				Status:  http.StatusConflict,
				Code:    tenants.CodeChanged,
				Message: "tenant directory changed; start a new request",
			})
			return rec
		},
		"current tenant identity required": func(t *testing.T) *httptest.ResponseRecorder {
			h := &TenantsHandler{
				Store:  resources.NewMemoryStore(),
				Tenant: func(*http.Request) (string, error) { return "", errors.New("verified tenant binding required") },
			}
			r := chi.NewRouter()
			r.Use(RequestID)
			r.Get("/api/v1/tenant", h.GetCurrentTenant)
			return contractReq(r, http.MethodGet, "/api/v1/tenant", "", nil)
		},
		"tenant has no directory entry": func(t *testing.T) *httptest.ResponseRecorder {
			gate, err := tenants.NewGate(resources.NewMemoryStore(), tenants.Config{RequireRegistered: true})
			if err != nil {
				t.Fatal(err)
			}
			_, err = gate.Admit(context.Background(), "unregistered")
			rec := httptest.NewRecorder()
			var failure *tenants.Error
			if errors.As(err, &failure) {
				req := httptest.NewRequest(http.MethodPost, "/ap/ide/v1/chat/completions", nil)
				Error(rec, req, http.StatusForbidden, failure.Code, failure.Error())
			}
			return rec
		},
		"current authority changed after admission": func(t *testing.T) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			errorcode.Refuse(rec, http.StatusForbidden, "AUTHORIZATION_CHANGED", "current execution authority changed")
			return rec
		},
		"durable tenant state unavailable": func(t *testing.T) *httptest.ResponseRecorder {
			f := newAPFixture(t)
			failing := &tenantReadStore{Store: f.h.Store, get: func(ctx context.Context, ns, kind, id string) (resources.Record, error) {
				if ns == tenants.PlatformNamespace && kind == tenants.Kind {
					return resources.Record{}, errors.New("db down")
				}
				return f.h.Store.Get(ctx, ns, kind, id)
			}}
			gate, err := tenants.NewGate(failing, tenants.Config{})
			if err != nil {
				t.Fatal(err)
			}
			f.h.Store = failing
			f.h.TenantGate = gate
			return f.do(http.MethodGet, "/ap/ide/v0.1/servers", "")
		},
		"committed tenant update with unavailable projection": func(t *testing.T) *httptest.ResponseRecorder {
			store := resources.NewMemoryStore()
			putExecutionTenant(t, store, "home", tenants.StatusSuspended)
			failing := &tenantReadStore{Store: store, list: func(context.Context, string, string) ([]resources.Record, error) {
				return nil, errors.New("private-store-diagnostic")
			}}
			_, router := tenantReadRouter(failing)
			return tenantReadRequest(router, http.MethodPut, "/tenants/home", `{"id":"home","status":"active","display_name":"Home"}`, `"1"`)
		},
		"attempt key conflict": func(t *testing.T) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			errorcode.Refuse(rec, http.StatusConflict, "QUOTA_ATTEMPT_CONFLICT", "quota attempt cannot be repeated with these facts")
			return rec
		},
		"terminal tool response with unacknowledged accounting": func(t *testing.T) *httptest.ResponseRecorder {
			gw, err := toolexec.NewGateway(toolexec.Connection{
				ID:              "gh",
				Endpoint:        "https://example.invalid/mcp",
				IdentityRef:     "host",
				AllowedTools:    []string{"search"},
				ProtocolVersion: "2025-11-25",
				Mode:            toolexec.StatelessJSON,
			}, toolexec.Options{
				AllowHTTPForTests: true,
				Context: func(*http.Request) (contracts.RequestContext, error) {
					return contracts.RequestContext{
						Version:     contracts.Version,
						TenantID:    "tenant",
						RequestID:   "req-wire",
						PrincipalID: "p-wire",
						ResourceID:  "gh",
					}, nil
				},
				Authorize: func(context.Context, contracts.RequestContext, toolexec.Connection, toolexec.Request) error {
					return nil
				},
				TokenSource: toolexec.TokenSourceFunc(func(context.Context) (string, error) { return "tok", nil }),
				Prepare: func(context.Context, toolexec.Invocation) (execution.Lease, error) {
					return contractFailFinishLease{attemptID: "att-wire"}, nil
				},
				HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					body := `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(body)),
					}, nil
				})},
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/ap/ide/mcp/gh", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search"}}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Request-Id", "req-wire")
			req.Header.Set("X-Aiplex-Request-Id", "req-wire")
			rec := httptest.NewRecorder()
			RequestID(gw).ServeHTTP(rec, req)
			return rec
		},
	}

	if len(producers) != len(fixture.Cases) {
		t.Fatalf("test producer count %d != fixture case count %d", len(producers), len(fixture.Cases))
	}

	for _, tc := range fixture.Cases {
		produce, ok := producers[tc.Name]
		if !ok {
			t.Fatalf("missing contract test producer for fixture case %q", tc.Name)
		}
		t.Run(tc.Name, func(t *testing.T) {
			rec := produce(t)
			if rec.Code != tc.Status {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.Status, rec.Body.String())
			}
			if tc.Native {
				// Native errors can nest the provider code, use a numeric
				// status or put the reason in google.rpc.ErrorInfo. Pin the
				// entire envelope and headers including absent local markers.
				var got, want map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(tc.Body, &want); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("native body = %s, want %s", rec.Body.Bytes(), tc.Body)
				}
				headers := make(http.Header)
				for key, value := range tc.Headers {
					headers.Set(key, value)
				}
				if !reflect.DeepEqual(rec.Result().Header, headers) {
					t.Errorf("native headers = %v, want %v", rec.Result().Header, headers)
				}
				return
			}
			if tc.Text != nil {
				assertTextContractCase(t, rec, tc.Expect.Code, tc.Expect.AttemptID, tc.Headers[AccessPointRequestIDHeader] != "", tc.Headers[errorcode.Header])
				return
			}
			assertJSONContractCase(t, rec, tc.Expect.Code, tc.Body, tc.Expect.RetryAfterSeconds, tc.Expect.ETag, tc.Headers[errorcode.Header] != "")
		})
	}
}

func assertTextContractCase(t *testing.T, rec *httptest.ResponseRecorder, wantCode, wantAttempt string, expectAPReqID bool, wantErrHeader string) {
	t.Helper()
	if wantErrHeader != "" && rec.Header().Get(errorcode.Header) != wantErrHeader {
		t.Fatalf("header %s = %q, want %q", errorcode.Header, rec.Header().Get(errorcode.Header), wantErrHeader)
	}
	if expectAPReqID && rec.Header().Get(AccessPointRequestIDHeader) == "" {
		t.Fatalf("missing %s header", AccessPointRequestIDHeader)
	}
	if wantAttempt != "" && rec.Header().Get("X-Aiplex-Attempt-ID") == "" {
		t.Fatalf("missing X-Aiplex-Attempt-ID header (code=%d body=%s)", rec.Code, rec.Body.String())
	}
	if wantCode == "unknown" && rec.Header().Get(errorcode.Header) != "" {
		t.Fatalf("unexpected %s on proxy error: %q", errorcode.Header, rec.Header().Get(errorcode.Header))
	}
}

func assertJSONContractCase(t *testing.T, rec *httptest.ResponseRecorder, wantCode string, fixtureBody json.RawMessage, retryAfter *float64, wantETag string, wantErrHeader bool) {
	t.Helper()
	var bodyMap map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &bodyMap); err != nil {
		t.Fatalf("expected JSON body, got err=%v body=%q", err, rec.Body.String())
	}
	var fxMap map[string]any
	if err := json.Unmarshal(fixtureBody, &fxMap); err != nil {
		t.Fatalf("decode fixture body: %v", err)
	}
	if _, isRPC := fxMap["jsonrpc"]; isRPC {
		if bodyMap["jsonrpc"] != "2.0" {
			t.Fatalf("expected jsonrpc=2.0, got %v", bodyMap)
		}
		errObj, _ := bodyMap["error"].(map[string]any)
		if errObj == nil {
			t.Fatalf("expected jsonrpc error object, got %v", bodyMap)
		}
		if rec.Header().Get(errorcode.Header) != wantCode {
			t.Fatalf("header %s = %q, want %q", errorcode.Header, rec.Header().Get(errorcode.Header), wantCode)
		}
		return
	}
	if got, _ := bodyMap["code"].(string); got != wantCode {
		t.Fatalf("body code = %q, want %q (body=%s)", got, wantCode, rec.Body.String())
	}
	if msg, _ := bodyMap["message"].(string); msg == "" {
		t.Fatalf("expected non-empty error message in %s", rec.Body.String())
	}
	if wantErrHeader && rec.Header().Get(errorcode.Header) != wantCode {
		t.Fatalf("header %s = %q, want %q", errorcode.Header, rec.Header().Get(errorcode.Header), wantCode)
	}
	if retryAfter != nil {
		ra := rec.Header().Get("Retry-After")
		if n, err := strconv.Atoi(ra); err != nil || n <= 0 {
			t.Fatalf("expected positive integer Retry-After, got %q", ra)
		}
	}
	if wantETag != "" && rec.Header().Get("ETag") == "" {
		t.Fatalf("expected non-empty ETag header")
	}
}

func contractReq(h http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	var rd *bytes.Reader
	if body == "" {
		rd = bytes.NewReader(nil)
	} else {
		rd = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(method, path, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func newContractLLMRouter(t *testing.T) (http.Handler, *registry.MemoryStore) {
	t.Helper()
	store := registry.NewMemoryStore()
	h := NewLLMHandler(store, deploy.NewNoOpK8sClient(), "gw", nil)
	r := chi.NewRouter()
	r.Use(RequestID)
	r.Put("/api/v1/llm/routes/{modelId}", func(w http.ResponseWriter, r *http.Request) {
		r.SetPathValue("modelId", chi.URLParam(r, "modelId"))
		h.PutRouteConfig(w, r)
	})
	return r, store
}

type contractFailFinishLease struct{ attemptID string }

func (l contractFailFinishLease) AttemptID() string                                  { return l.attemptID }
func (contractFailFinishLease) BeforeDispatch(context.Context) error                 { return nil }
func (contractFailFinishLease) Observe(context.Context, execution.Observation) error { return nil }
func (contractFailFinishLease) Resource(context.Context, execution.Resource) error   { return nil }
func (contractFailFinishLease) OnHeaders(context.Context, int)                       {}
func (contractFailFinishLease) Finish(context.Context, execution.Result) error {
	return errors.New("storage down")
}
func (contractFailFinishLease) Abort(context.Context) error { return nil }
