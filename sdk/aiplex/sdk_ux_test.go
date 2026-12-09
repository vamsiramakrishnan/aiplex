package aiplex_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestSDKOptionsEnvAndConcurrentSetToken(t *testing.T) {
	var mu sync.Mutex
	var gotContentTypeGET string
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			mu.Lock()
			gotContentTypeGET = r.Header.Get("Content-Type")
			gotUA = r.Header.Get("User-Agent")
			mu.Unlock()
			_ = json.NewEncoder(w).Encode([]aiplex.AccessPointCallerView{{ID: "local", Endpoints: []aiplex.AccessPointCallerEndpoint{}}})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("AIPLEX_URL", "")
	if _, err := aiplex.NewClientFromEnv(); err == nil {
		t.Fatal("expected error when AIPLEX_URL is empty")
	} else {
		var in *aiplex.InputError
		if !errors.As(err, &in) {
			t.Fatalf("expected *InputError, got %T: %v", err, err)
		}
	}

	t.Setenv("AIPLEX_URL", srv.URL)
	t.Setenv("AIPLEX_TOKEN", "env-token")
	c, err := aiplex.NewClientFromEnv(
		aiplex.WithTimeout(3*time.Second),
		aiplex.WithUserAgent("swarm-worker/2.0"),
	)
	if err != nil {
		t.Fatalf("NewClientFromEnv: %v", err)
	}
	if c.HTTPClient.Timeout != 3*time.Second {
		t.Fatalf("timeout = %v, want 3s", c.HTTPClient.Timeout)
	}
	views, err := c.ListVisibleAccessPoints(context.Background())
	if err != nil || len(views) != 1 || views[0].ID != "local" {
		t.Fatalf("ListVisibleAccessPoints: %+v %v", views, err)
	}
	mu.Lock()
	ct, ua := gotContentTypeGET, gotUA
	mu.Unlock()
	if ct != "" {
		t.Fatalf("GET with nil body should not send Content-Type, got %q", ct)
	}
	if ua != "swarm-worker/2.0" {
		t.Fatalf("User-Agent = %q", ua)
	}

	// Verify SetToken is concurrency-safe under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			c.SetToken("rotated-token")
		}()
		go func() {
			defer wg.Done()
			_, _ = c.ListVisibleAccessPoints(context.Background())
		}()
	}
	wg.Wait()
}

func TestSDKErrorPredicatesAndHeaderMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/access-points/quotaplex-409":
			w.Header().Set("X-Aiplex-Request-Id", "req-409")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"QUOTAPLEX_REQUIRED","message":"quotaplex module is not enabled"}`))
		case "/api/v1/access-points/plain-429":
			w.Header().Set("X-Aiplex-Error-Code", "QUOTA_BUDGET_EXHAUSTED")
			w.Header().Set("X-Aiplex-Request-Id", "req-429")
			w.Header().Set("Retry-After", "45")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("budget exceeded"))
		case "/api/v1/access-points/cost-unknown":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"QUOTA_BUDGET_COST_UNKNOWN","message":"cost unknown"}`))
		case "/api/v1/access-points/membership-503":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"QUOTA_ACTOR_MEMBERSHIP_UNAVAILABLE","message":"actor membership unavailable"}`))
		case "/api/v1/access-points/precond-412":
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = w.Write([]byte("stale"))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"missing"}`))
		}
	}))
	defer srv.Close()
	c := aiplex.NewClient(srv.URL)
	ctx := context.Background()

	_, err := c.GetAccessPoint(ctx, "quotaplex-409")
	if aiplex.IsRevisionConflict(err) {
		t.Fatalf("QUOTAPLEX_REQUIRED 409 must NOT match IsRevisionConflict: %v", err)
	}
	var apiErr *aiplex.Error
	if !errors.As(err, &apiErr) || apiErr.RequestID != "req-409" {
		t.Fatalf("expected RequestID from header, got %+v", apiErr)
	}

	_, err = c.GetAccessPoint(ctx, "plain-429")
	if !aiplex.IsBudgetExhausted(err) {
		t.Fatalf("expected IsBudgetExhausted true, got %v", err)
	}
	if !errors.As(err, &apiErr) || apiErr.Code != "QUOTA_BUDGET_EXHAUSTED" || apiErr.RequestID != "req-429" || apiErr.RetryAfter != 45*time.Second {
		t.Fatalf("header metadata not decoded on plain error: %+v", apiErr)
	}

	_, err = c.GetAccessPoint(ctx, "cost-unknown")
	if !aiplex.IsForbidden(err) || !aiplex.IsBudgetCostUnknown(err) {
		t.Fatalf("expected IsForbidden && IsBudgetCostUnknown: %v", err)
	}

	_, err = c.GetAccessPoint(ctx, "membership-503")
	if !aiplex.IsMembershipUnavailable(err) {
		t.Fatalf("expected IsMembershipUnavailable: %v", err)
	}

	_, err = c.GetAccessPoint(ctx, "missing")
	if !aiplex.IsNotFound(err) {
		t.Fatalf("expected IsNotFound: %v", err)
	}

	// Bare 412 with empty Code matches IsRevisionConflict.
	if !aiplex.IsRevisionConflict(&aiplex.Error{StatusCode: http.StatusPreconditionFailed}) {
		t.Fatal("bare 412 should match IsRevisionConflict")
	}
	if !aiplex.IsUnauthorized(&aiplex.Error{StatusCode: http.StatusUnauthorized}) {
		t.Fatal("401 should match IsUnauthorized")
	}
}

func TestSDKAccessPointLabelsAndToolAndA2ACorrelationOptions(t *testing.T) {
	var gotLabels map[string]string
	var gotToolHeaders http.Header
	var gotToolReq map[string]any
	var gotListHeaders http.Header
	var gotListReq map[string]any
	var gotA2AHeaders http.Header

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/access-points/team":
			var spec aiplex.AccessPoint
			_ = json.NewDecoder(r.Body).Decode(&spec)
			gotLabels = spec.Labels
			_ = json.NewEncoder(w).Encode(aiplex.AccessPointRecord{ID: "team", Revision: 1, Spec: spec})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/mcp/connections/tools/invoke":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["method"] == "tools/list" {
				gotListHeaders = r.Header.Clone()
				gotListReq = body
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"echo"}]}}`))
				return
			}
			gotToolHeaders = r.Header.Clone()
			gotToolReq = body
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/a2a/connections/agent/invoke":
			gotA2AHeaders = r.Header.Clone()
			_, _ = w.Write([]byte(`{"output":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := aiplex.NewClient(srv.URL)
	ctx := context.Background()

	rec, err := c.PutAccessPoint(ctx, aiplex.AccessPoint{
		ID:          "team",
		CallerKinds: []string{aiplex.CallerKindUser},
		Labels:      map[string]string{"env": "prod", "team": "platform"},
	}, 0)
	if err != nil {
		t.Fatalf("PutAccessPoint: %v", err)
	}
	if gotLabels["env"] != "prod" || rec.Spec.Labels["team"] != "platform" {
		t.Fatalf("Labels lost on round-trip: sent=%+v rec=%+v", gotLabels, rec.Spec.Labels)
	}

	opts := &aiplex.ToolCallOptions{
		Tags:            map[string]string{aiplex.TagByDAG: "dag-1", aiplex.TagByBranch: "repo/main"},
		ClientRequestID: "call-123",
		Meta:            map[string]any{"progressToken": "p-9", "sj_run": "run-1"},
	}
	if _, err := c.ListConnectionToolsWithOptions(ctx, "tools", opts); err != nil {
		t.Fatalf("ListConnectionToolsWithOptions: %v", err)
	}
	if gotListHeaders.Get(aiplex.HeaderTags) != "by_branch=repo/main,by_dag=dag-1" || gotListHeaders.Get(aiplex.HeaderClientRequestID) != "call-123" {
		t.Fatalf("list headers mismatch: %+v", gotListHeaders)
	}
	listParams := gotListReq["params"].(map[string]any)
	listMeta := listParams["_meta"].(map[string]any)
	if listMeta["progressToken"] != "p-9" {
		t.Fatalf("list _meta mismatch: %+v", listMeta)
	}

	if _, err := c.CallConnectionToolWithOptions(ctx, "tools", "echo", json.RawMessage(`{"text":"hi"}`), opts); err != nil {
		t.Fatalf("CallConnectionToolWithOptions: %v", err)
	}
	if gotToolHeaders.Get(aiplex.HeaderTags) != "by_branch=repo/main,by_dag=dag-1" || gotToolHeaders.Get(aiplex.HeaderClientRequestID) != "call-123" {
		t.Fatalf("tool headers mismatch: %+v", gotToolHeaders)
	}
	callParams := gotToolReq["params"].(map[string]any)
	callMeta := callParams["_meta"].(map[string]any)
	if callMeta["sj_run"] != "run-1" {
		t.Fatalf("call _meta mismatch: %+v", callMeta)
	}

	resp, err := c.InvokeAgent(ctx, "agent", aiplex.InvokeAgentRequest{
		Operation:       "query",
		Tags:            "by_dag=dag-1",
		ClientRequestID: "a2a-call-9",
	})
	if err != nil {
		t.Fatalf("InvokeAgent: %v", err)
	}
	_ = resp.Body.Close()
	if gotA2AHeaders.Get(aiplex.HeaderClientRequestID) != "a2a-call-9" || gotA2AHeaders.Get(aiplex.HeaderTags) != "by_dag=dag-1" {
		t.Fatalf("a2a headers mismatch: %+v", gotA2AHeaders)
	}

	// Verify InputError on invalid tags / client request ID / legacy usage limit.
	for name, err := range map[string]error{
		"bad tag key": func() error { _, e := aiplex.FormatTags(map[string]string{"BAD": "ok"}); return e }(),
		"overflow":    func() error { _, e := aiplex.FormatTags(map[string]string{"by_dag": "(other)"}); return e }(),
		"bad a2a id": func() error {
			_, e := c.InvokeAgent(ctx, "agent", aiplex.InvokeAgentRequest{Operation: "q", ClientRequestID: "bad id!"})
			return e
		}(),
		"bad limit": func() error { _, e := c.ListUsageRecords(ctx, &aiplex.ListUsageRecordsOpts{Limit: 1001}); return e }(),
	} {
		var in *aiplex.InputError
		if !errors.As(err, &in) {
			t.Errorf("%s: want *InputError, got %T (%v)", name, err, err)
		}
		if name == "bad limit" && !strings.Contains(err.Error(), "between 1 and 1000") {
			t.Errorf("typo not fixed in ListUsageRecords error: %v", err)
		}
	}
}

func TestListConnectionToolsIncompletePagination(t *testing.T) {
	ctx := context.Background()
	t.Run("repeated cursor", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"a"}],"nextCursor":"same"}}`))
		}))
		defer srv.Close()
		tools, err := aiplex.NewClient(srv.URL).ListConnectionTools(ctx, "c")
		if !errors.Is(err, aiplex.ErrToolListIncomplete) || tools != nil {
			t.Fatalf("tools=%v err=%v", tools, err)
		}
	})
	t.Run("never ends", func(t *testing.T) {
		var n int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n++
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"a"}],"nextCursor":"c` + strings.Repeat("x", n) + `"}}`))
		}))
		defer srv.Close()
		tools, err := aiplex.NewClient(srv.URL).ListConnectionTools(ctx, "c")
		if !errors.Is(err, aiplex.ErrToolListIncomplete) || tools != nil || n != 20 {
			t.Fatalf("tools=%v err=%v pages=%d", tools, err, n)
		}
	})
	t.Run("finishes", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Params struct{ Cursor string } `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Params.Cursor == "" {
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"a"}],"nextCursor":"p2"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"b"}]}}`))
		}))
		defer srv.Close()
		tools, err := aiplex.NewClient(srv.URL).ListConnectionTools(ctx, "c")
		if err != nil || len(tools) != 2 {
			t.Fatalf("tools=%v err=%v", tools, err)
		}
	})
}
