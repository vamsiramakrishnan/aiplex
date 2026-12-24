package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestToolDispatchOutcomeAcrossSurfacesSDKAndLedger(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closedOrigin := closed.URL
	closedEndpoint := closedOrigin + "/mcp"
	closed.Close()

	resetUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			if tcp, ok := conn.(*net.TCPConn); ok {
				_ = tcp.SetLinger(0)
			}
			_ = conn.Close()
		}
	}))
	defer resetUpstream.Close()

	invalidUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"boom"}`, http.StatusInternalServerError)
	}))
	defer invalidUpstream.Close()

	silentUpstream := httptest.NewServer(http.HandlerFunc(hang))
	defer silentUpstream.Close()

	answeringUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call struct{ ID json.RawMessage }
		_ = json.NewDecoder(r.Body).Decode(&call)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[]}}`, call.ID)
	}))
	defer answeringUpstream.Close()

	allowedOrigins := []string{closedOrigin, resetUpstream.URL, invalidUpstream.URL, silentUpstream.URL, answeringUpstream.URL}

	type scenario struct {
		name              string
		endpoint          string
		withQuota         bool
		headerLimit       time.Duration
		wantStatus        int
		wantCode          string
		wantDispatch      string
		wantMayRun        *bool
		wantAutoRetry     *bool
		wantLedgerNotSent bool
	}
	boolPtr := func(v bool) *bool { return &v }
	scenarios := []scenario{
		{
			name:              "never connected without quota",
			endpoint:          closedEndpoint,
			withQuota:         false,
			wantStatus:        http.StatusBadGateway,
			wantCode:          "UPSTREAM_UNAVAILABLE",
			wantDispatch:      "not_sent",
			wantLedgerNotSent: true,
		},
		{
			name:              "never connected with quota lease",
			endpoint:          closedEndpoint,
			withQuota:         true,
			wantStatus:        http.StatusBadGateway,
			wantCode:          "UPSTREAM_UNAVAILABLE",
			wantDispatch:      "not_sent",
			wantLedgerNotSent: true,
		},
		{
			name:          "connected then reset before headers",
			endpoint:      resetUpstream.URL + "/mcp",
			wantStatus:    http.StatusBadGateway,
			wantCode:      "UPSTREAM_UNAVAILABLE",
			wantDispatch:  "unknown",
			wantMayRun:    boolPtr(true),
			wantAutoRetry: boolPtr(false),
		},
		{
			name:          "no response headers in time",
			endpoint:      silentUpstream.URL + "/mcp",
			headerLimit:   patience,
			wantStatus:    http.StatusGatewayTimeout,
			wantCode:      "UPSTREAM_TIMEOUT",
			wantDispatch:  "unknown",
			wantMayRun:    boolPtr(true),
			wantAutoRetry: boolPtr(false),
		},
		{
			name:          "response started then invalid",
			endpoint:      invalidUpstream.URL + "/mcp",
			wantStatus:    http.StatusBadGateway,
			wantCode:      "UPSTREAM_RESPONSE_INVALID",
			wantDispatch:  "responded",
			wantAutoRetry: boolPtr(false),
		},
		{
			name:          "answered but not recorded",
			endpoint:      answeringUpstream.URL + "/mcp",
			withQuota:     true,
			wantStatus:    http.StatusServiceUnavailable,
			wantCode:      "QUOTA_USAGE_UNACKNOWLEDGED",
			wantDispatch:  "responded",
			wantAutoRetry: boolPtr(false),
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			f := newAPFixture(t)
			f.router.(chi.Router).Post("/api/v1/mcp/connections/{id}/invoke", f.h.NativeTool)
			t.Setenv("COHESION_HOST_CREDENTIAL", "operator-tool-token")
			rt, err := connections.New(connections.Config{
				Network: endpointpolicy.Config{AllowedOrigins: allowedOrigins, AllowLoopback: true},
				Identities: []connections.Identity{{
					ID:             "host",
					TenantID:       "tenant",
					Type:           "bearer-env",
					TokenEnv:       "COHESION_HOST_CREDENTIAL",
					AllowedOrigins: allowedOrigins,
				}},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			rt.HTTP = &http.Client{}
			rt.Streaming = &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: sc.headerLimit}}
			f.h.Runtime = rt
			records := attachLedger(t, f.h)
			if sc.withQuota {
				policy := quotaplex.Policy{
					Version:     quotaplex.Version,
					TenantID:    "tenant",
					ID:          "tool-usage-policy",
					Revision:    1,
					EffectiveAt: apQuotaNow.Add(-time.Hour),
					Meters: map[string]quotaplex.Meter{
						"requests":   {ID: "requests", Unit: "requests"},
						"calls":      {ID: "calls", Unit: "calls"},
						"tool_bytes": {ID: "tool_bytes", Unit: "bytes"},
					},
					Accounts: []quotaplex.Account{{ID: "team", TenantWide: true}},
					Budgets:  []quotaplex.BudgetRule{{ID: "team-calls", Scope: quotaplex.Scope{Kind: "account", ID: "team"}, MeterID: "calls", Limit: 100, Period: quotaplex.Period{Kind: "fixed", Start: apQuotaNow.Add(-time.Hour), End: apQuotaNow.Add(time.Hour)}}},
				}
				qCfg := QuotaHostConfig{
					Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}},
					Bindings: []QuotaBinding{{
						ID:               "broken-search",
						TenantID:         "tenant",
						Plane:            "mcplex",
						ResourceID:       "broken",
						OperationID:      "tools/call:search",
						Profile:          quotaProfileToolUsage,
						FundingAccountID: "team",
						Provider:         "mcp",
						Meters: map[string]string{
							"requests":                        "requests",
							"tool_calls":                      "calls",
							toolexec.CounterToolResponseBytes: "tool_bytes",
						},
					}},
				}
				store := &fewReports{Store: quotaplex.NewMemoryStore()} // takes no report of what a call has used
				quota, err := NewQuotaHost(context.Background(), qCfg, store, func() time.Time { return apQuotaNow }, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				f.h.Quota = quota
				identity := apUser("alice")
				identity.VerifiedEvidence = &models.IdentityEvidence{Issuer: apIssuer, PoolID: "people", Subject: "alice", IssuedAt: apQuotaNow.Add(-time.Minute), ExpiresAt: apCredentialExpiry(), LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{}}
				f.as(identity, apAllScopes...)
				access := f.access
				f.h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) { return access, nil }
			}
			spec, err := json.Marshal(ToolConnection{
				ID:          "broken",
				ResourceURL: sc.endpoint,
				Execution: &toolexec.Connection{
					ID:               "broken",
					Endpoint:         sc.endpoint,
					IdentityRef:      "host",
					AllowedTools:     []string{"search"},
					ProtocolVersion:  "2025-06-18",
					Mode:             toolexec.StatelessJSON,
					MaxResponseBytes: 4096,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			existing, err := f.store.Get(context.Background(), f.tenant, "tool-connection", "broken")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.Put(context.Background(), resources.Record{TenantID: f.tenant, Kind: "tool-connection", ID: "broken", Spec: spec}, existing.Revision); err != nil {
				t.Fatal(err)
			}

			callBody := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"broken__search","arguments":{}}}`
			wAP := f.serve(http.MethodPost, "/ap/ide/mcp", callBody, "Accept", "application/json, text/event-stream", "MCP-Protocol-Version", "2025-06-18")
			if wAP.Code != http.StatusOK || wAP.Header().Get(errorcode.Header) != sc.wantCode {
				t.Fatalf("AP MCP: status=%d code=%q body=%s", wAP.Code, wAP.Header().Get(errorcode.Header), wAP.Body.String())
			}
			if wAP.Header().Get("Retry-After") != "" {
				t.Fatalf("AP MCP unexpected Retry-After=%q", wAP.Header().Get("Retry-After"))
			}
			var rpcEnv struct {
				Error *struct {
					Data struct {
						HTTPStatus        int    `json:"http_status"`
						Reason            string `json:"reason"`
						Dispatch          string `json:"dispatch"`
						MayStillBeRunning *bool  `json:"may_still_be_running"`
						AutomaticRetry    *bool  `json:"automatic_retry"`
					} `json:"data"`
				} `json:"error"`
			}
			if err := json.Unmarshal(wAP.Body.Bytes(), &rpcEnv); err != nil || rpcEnv.Error == nil {
				t.Fatalf("AP MCP JSON-RPC decode: %v body=%s", err, wAP.Body.String())
			}
			if rpcEnv.Error.Data.HTTPStatus != sc.wantStatus || rpcEnv.Error.Data.Dispatch != sc.wantDispatch {
				t.Fatalf("AP MCP http_status=%d dispatch=%q, want %d %q (body=%s)", rpcEnv.Error.Data.HTTPStatus, rpcEnv.Error.Data.Dispatch, sc.wantStatus, sc.wantDispatch, wAP.Body.String())
			}
			if (sc.wantMayRun == nil) != (rpcEnv.Error.Data.MayStillBeRunning == nil) || (sc.wantMayRun != nil && *rpcEnv.Error.Data.MayStillBeRunning != *sc.wantMayRun) {
				t.Fatalf("AP MCP may_still_be_running=%v, want %v", rpcEnv.Error.Data.MayStillBeRunning, sc.wantMayRun)
			}
			if (sc.wantAutoRetry == nil) != (rpcEnv.Error.Data.AutomaticRetry == nil) || (sc.wantAutoRetry != nil && *rpcEnv.Error.Data.AutomaticRetry != *sc.wantAutoRetry) {
				t.Fatalf("AP MCP automatic_retry=%v, want %v", rpcEnv.Error.Data.AutomaticRetry, sc.wantAutoRetry)
			}

			// Verify native route + SDK parsing directly.
			wNative := f.serve(http.MethodPost, "/api/v1/mcp/connections/broken/invoke", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search","arguments":{}}}`)
			if wNative.Code != sc.wantStatus || wNative.Header().Get(errorcode.Header) != sc.wantCode {
				t.Fatalf("Native: status=%d code=%q body=%s", wNative.Code, wNative.Header().Get(errorcode.Header), wNative.Body.String())
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for k, vs := range wNative.Header() {
					w.Header()[k] = append([]string(nil), vs...)
				}
				w.WriteHeader(wNative.Code)
				_, _ = w.Write(wNative.Body.Bytes())
			}))
			defer srv.Close()
			client := aiplex.NewClient(srv.URL)
			_, sdkErr := client.CallConnectionTool(context.Background(), "broken", "search", nil)
			var apiErr *aiplex.Error
			if !errors.As(sdkErr, &apiErr) {
				t.Fatalf("expected *aiplex.Error, got %T (%v)", sdkErr, sdkErr)
			}
			if apiErr.Dispatch != sc.wantDispatch {
				t.Fatalf("SDK Dispatch=%q, want %q", apiErr.Dispatch, sc.wantDispatch)
			}
			if (sc.wantMayRun == nil) != (apiErr.MayStillBeRunning == nil) || (sc.wantMayRun != nil && *apiErr.MayStillBeRunning != *sc.wantMayRun) {
				t.Fatalf("SDK MayStillBeRunning=%v, want %v", apiErr.MayStillBeRunning, sc.wantMayRun)
			}
			if (sc.wantAutoRetry == nil) != (apiErr.AutomaticRetry == nil) || (sc.wantAutoRetry != nil && *apiErr.AutomaticRetry != *sc.wantAutoRetry) {
				t.Fatalf("SDK AutomaticRetry=%v, want %v", apiErr.AutomaticRetry, sc.wantAutoRetry)
			}

			got := records()
			if len(got) < 2 {
				t.Fatalf("expected ledger records for both AP and native calls, got %d", len(got))
			}
			for _, rec := range got {
				if rec.NotSent != sc.wantLedgerNotSent {
					t.Fatalf("record.NotSent=%v, want %v (%+v)", rec.NotSent, sc.wantLedgerNotSent, rec)
				}
				facts := usageledger.ExchangeFacts(rec)
				if facts.Dispatch != sc.wantDispatch {
					t.Fatalf("ExchangeFacts.Dispatch=%q, want %q (rec=%+v)", facts.Dispatch, sc.wantDispatch, rec)
				}
			}
		})
	}
}
