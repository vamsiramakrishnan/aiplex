package aiplex_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestRunActionsIdempotencyAndRunsPageH4H13(t *testing.T) {
	type seenAction struct {
		path string
		key  string
	}
	var actions []seenAction
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/runs" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"runs": []map[string]any{{
					"run_id":             "run-1",
					"tenant_id":          "acme",
					"agent_id":           "ag1",
					"plane":              "a2aplex",
					"actor":              "a",
					"subject":            "s",
					"status":             "completed",
					"started_at":         "2026-12-09T10:00:00Z",
					"budget_usd_charged": 0.25,
					"budget_charged":     map[string]any{"currency": "USD", "amount": "0.250000", "scale": 6, "exact": "0.25"},
				}},
				"scanned":     6,
				"truncated":   false,
				"next_cursor": "cur-2",
			})
			return
		}
		actions = append(actions, seenAction{path: r.URL.Path, key: r.Header.Get("Idempotency-Key")})
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	c := aiplex.NewClient(srv.URL)
	ctx := context.Background()

	page, err := c.ListRunsPage(ctx, aiplex.ListRunsOpts{Limit: 10, Cursor: "cur-1", HasUnknownEffects: true})
	if err != nil {
		t.Fatal(err)
	}
	if page.Scanned != 6 || page.Truncated || page.NextCursor != "cur-2" || len(page.Runs) != 1 || page.Runs[0].BudgetCharged == nil || page.Runs[0].BudgetCharged.Exact != "0.25" {
		t.Fatalf("unexpected RunsPage: %+v", page)
	}

	opts := aiplex.RunActionOptions{IdempotencyKey: "idem-key-1"}
	if err := c.RedriveRun(ctx, "r1", opts); err != nil {
		t.Fatal(err)
	}
	if err := c.ReconcileRun(ctx, "r1", opts); err != nil {
		t.Fatal(err)
	}
	if err := c.CancelRun(ctx, "r1", "done", opts); err != nil {
		t.Fatal(err)
	}
	if err := c.SignalRun(ctx, "r1", "gate", `{"ok":true}`, opts); err != nil {
		t.Fatal(err)
	}
	if err := c.CompensateRun(ctx, "r1", opts); err != nil {
		t.Fatal(err)
	}
	if err := c.CompactRun(ctx, "r1", opts); err != nil {
		t.Fatal(err)
	}
	if len(actions) != 6 {
		t.Fatalf("expected 6 actions, got %+v", actions)
	}
	for _, a := range actions {
		if a.key != "idem-key-1" {
			t.Errorf("action %s missing Idempotency-Key: %q", a.path, a.key)
		}
	}
	if err := c.CompactRun(ctx, "r1", opts, opts); err == nil {
		t.Fatal("multiple RunActionOptions must be refused")
	}
}

func TestLongRunningToolAndSharedAgentCallsUseNilSafeNoTimeoutClientAndRequestID(t *testing.T) {
	var seenReqIDs []string
	var seenClientReqIDs []string
	readySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenReqIDs = append(seenReqIDs, r.Header.Get("X-Request-Id"))
		seenClientReqIDs = append(seenClientReqIDs, r.Header.Get(aiplex.HeaderClientRequestID))
		switch r.URL.Path {
		case "/api/v1/mcp/connections/tools/invoke":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["method"] == "tools/list" {
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"echo"}]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`))
		case "/api/v1/a2a/shared/reviewer/invoke":
			_, _ = w.Write([]byte(`{"agent_id":"reviewer","output":"LGTM","request_id":"req-1"}`))
		}
	}))
	defer readySrv.Close()

	c := &aiplex.Client{BaseURL: readySrv.URL, HTTPClient: nil}
	ctx := context.Background()
	if tools, err := c.ListConnectionTools(ctx, "tools"); err != nil || len(tools) != 1 {
		t.Fatalf("nil HTTPClient ListConnectionTools: %v %+v", err, tools)
	}
	if res, err := c.CallConnectionTool(ctx, "tools", "echo", nil); err != nil || len(res.Content) != 1 {
		t.Fatalf("nil HTTPClient CallConnectionTool: %v %+v", err, res)
	}
	if res, err := c.InvokeSharedAgent(ctx, "reviewer", aiplex.SharedAgentInvokeInput{Input: "hi"}); err != nil || res.Output != "LGTM" {
		t.Fatalf("nil HTTPClient InvokeSharedAgent: %v %+v", err, res)
	}
	if len(seenReqIDs) != 3 || len(seenClientReqIDs) != 3 {
		t.Fatalf("expected 3 request IDs recorded, got %v / %v", seenReqIDs, seenClientReqIDs)
	}
	for i := range seenReqIDs {
		if seenReqIDs[i] == "" || seenClientReqIDs[i] == "" || seenReqIDs[i] != seenClientReqIDs[i] {
			t.Errorf("call %d missing or mismatched auto UUID headers: req=%q client=%q", i, seenReqIDs[i], seenClientReqIDs[i])
		}
	}

	// Verify caller-specified Timeout on HTTPClient (1ms) does NOT cancel streaming/long calls
	// when server responds only after request reaches handler, whereas ctx bounds it.
	entered := make(chan struct{})
	gate := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-gate:
			_, _ = w.Write([]byte(`{"agent_id":"reviewer","output":"done"}`))
		case <-r.Context().Done():
		}
	}))
	defer slowSrv.Close()
	c2 := aiplex.NewClient(slowSrv.URL)
	c2.HTTPClient.Timeout = 1 * time.Nanosecond
	done := make(chan error, 1)
	go func() {
		_, err := c2.InvokeSharedAgent(ctx, "reviewer", aiplex.SharedAgentInvokeInput{Input: "hi", ClientRequestID: "custom-1"})
		done <- err
	}()
	<-entered
	close(gate)
	if err := <-done; err != nil {
		t.Fatalf("InvokeSharedAgent must override HTTPClient.Timeout=0 instead of hitting 1ns client timeout: %v", err)
	}
}

func TestGetAccessPointGuardAndBudgetModelAndPaginationAndOverview(t *testing.T) {
	var seenQueries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQueries = append(seenQueries, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Path {
		case "/api/v1/access-points/ap-caller":
			_, _ = w.Write([]byte(`{"id":"ap-caller","display_name":"AP","endpoints":[{"kind":"models","url":"/ap/ap-caller/v1/models"}]}`))
		case "/api/v1/budgets/team/status":
			_, _ = w.Write([]byte(`{"id":"team","unit":"cost","currency":"USD","limit":"10","spent":"1","reserved":"0","remaining":"9"}`))
		case "/api/v1/policies/":
			_, _ = w.Write([]byte(`{"records":[{"id":"p1","revision":2,"spec":{"id":"p1","scope":{"kind":"tenant"},"mode":"enforce"}}],"next_cursor":"p-cur","scanned":4}`))
		case "/api/v1/fleet/rings":
			_, _ = w.Write([]byte(`{"records":[{"id":"canary","revision":1,"spec":{"id":"canary"}}],"next_cursor":"ring-2","scanned":1}`))
		case "/api/v1/fleet/rollouts":
			_, _ = w.Write([]byte(`{"records":[{"id":"ro-1","revision":2,"spec":{"id":"ro-1"}}],"next_cursor":"ro-2","scanned":2}`))
		case "/api/v1/fleet/devices":
			_, _ = w.Write([]byte(`{"records":[{"id":"dev-1","revision":3,"spec":{"id":"dev-1"}}],"next_cursor":"dev-2","scanned":3}`))
		case "/api/v1/tenants/acme/summary":
			_, _ = w.Write([]byte(`{"tenant":{"id":"acme","registered":true,"spec":{"id":"acme","display_name":"Acme","status":"active"}},"access_points":["ide"],"budgets":["team"],"recent_audit":[{"id":"aud_1","action":"create","resource_kind":"budget","status_code":201}]}`))
		case "/api/v1/a2a/delegations":
			_, _ = w.Write([]byte(`{"delegations":[{"id":"del-1","updated_by":"principal-admin","updated_at":"2026-12-09T11:00:00Z","reported_at":"2026-12-09T10:00:00Z","started_at":"2026-12-09T10:00:00Z","caller_agent_id":"a","callee_agent_id":"b","caller_instance_id":"i1","callee_instance_id":"i2","task_type":"t","status":"completed","user_id":"u"}],"next_cursor":"del-2"}`))
		case "/api/v1/dashboard/denials":
			_, _ = w.Write([]byte(`{"denials":[{"id":"den-1","plane":"model","agent_id":"a","user_id":"u","action":"invoke","scope":"m","reason":"deny","request_id":"req-1","timestamp":"2026-12-09T10:00:00Z"}],"next_cursor":"den-2"}`))
		case "/api/v1/dashboard/stats":
			_, _ = w.Write([]byte(`{"usage_source":"ledger","daily_cost":[{"currency":"USD","amount":"1.25"}],"daily_usage_truncated":true,"delegations_recorded_total":42,"a2a_delegations_24h":5,"policy_denials_24h":1}`))
		case "/api/v1/iam/whoami":
			_, _ = w.Write([]byte(`{"identity":{"principal_id":"p1","subject":"s1","groups_known":false},"roles":[],"scopes":[],"tenant_unresolved_reason":"ambiguous","token_expires_at":"2026-12-09T12:00:00Z"}`))
		case "/api/v1/overview/subjects":
			_, _ = w.Write([]byte(`{"kind":"agent","since":"2026-12-08T10:00:00Z","subjects":[{"kind":"agent","id":"ag1","identity":{},"access_points":[],"last_seen":null,"last_seen_state":"never_seen","usage":null,"known_from":["access_point"]}],"derived_from":[],"limitations":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := aiplex.NewClient(srv.URL)
	ctx := context.Background()

	if _, err := c.GetAccessPoint(ctx, "ap-caller"); err == nil {
		t.Fatal("GetAccessPoint must refuse caller-view payload")
	} else {
		var in *aiplex.InputError
		if !errors.As(err, &in) {
			t.Fatalf("want *InputError, got %T", err)
		}
	}
	if view, err := c.GetVisibleAccessPoint(ctx, "ap-caller"); err != nil || view.ID != "ap-caller" || len(view.Endpoints) != 1 {
		t.Fatalf("GetVisibleAccessPoint failed: %+v %v", view, err)
	}
	if _, err := c.GetBudgetStatusWithOptions(ctx, "team", aiplex.BudgetStatusOptions{ScopeKey: "principal:alice", Model: "claude-sonnet-4-5"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seenQueries[len(seenQueries)-1], "model=claude-sonnet-4-5") || !strings.Contains(seenQueries[len(seenQueries)-1], "scope_key=principal%3Aalice") {
		t.Fatalf("missing scope_key/model query params: %s", seenQueries[len(seenQueries)-1])
	}
	if strings.Contains(seenQueries[len(seenQueries)-1], "include_top_spenders") {
		t.Fatalf("top spenders requested without being asked for: %s", seenQueries[len(seenQueries)-1])
	}
	if _, err := c.GetBudgetStatusWithOptions(ctx, "team", aiplex.BudgetStatusOptions{IncludeTopSpenders: true}); err != nil || !strings.HasSuffix(seenQueries[len(seenQueries)-1], "include_top_spenders=true") {
		t.Fatalf("top spenders: %v, %s", err, seenQueries[len(seenQueries)-1])
	}
	if pPage, err := c.ListPoliciesPage(ctx, aiplex.ResourcePageOptions{Limit: 10, Cursor: "c0"}); err != nil || pPage.NextCursor != "p-cur" || len(pPage.Records) != 1 {
		t.Fatalf("ListPoliciesPage: %+v %v", pPage, err)
	}
	if rPage, err := c.ListFleetRingsPage(ctx, aiplex.ResourcePageOptions{Limit: 5}); err != nil || rPage.NextCursor != "ring-2" || len(rPage.Records) != 1 {
		t.Fatalf("ListFleetRingsPage: %+v %v", rPage, err)
	}
	if roPage, err := c.ListFleetRolloutsPage(ctx, aiplex.ResourcePageOptions{Limit: 5}); err != nil || roPage.NextCursor != "ro-2" || len(roPage.Records) != 1 {
		t.Fatalf("ListFleetRolloutsPage: %+v %v", roPage, err)
	}
	if dPage, err := c.ListFleetDevicesPage(ctx, aiplex.ResourcePageOptions{Limit: 5}); err != nil || dPage.NextCursor != "dev-2" || len(dPage.Records) != 1 {
		t.Fatalf("ListFleetDevicesPage: %+v %v", dPage, err)
	}
	if sum, err := c.GetTenantSummary(ctx, "acme"); err != nil || sum.Tenant.ID != "acme" || len(sum.AccessPoints) != 1 || len(sum.Budgets) != 1 || len(sum.RecentAudit) != 1 {
		t.Fatalf("GetTenantSummary: %+v %v", sum, err)
	}
	if delPage, err := c.ListDelegationsPage(ctx, aiplex.ListDelegationsOptions{Limit: 1}); err != nil || delPage.NextCursor != "del-2" || delPage.Delegations[0].UpdatedBy != "principal-admin" || delPage.Delegations[0].UpdatedAt == nil {
		t.Fatalf("ListDelegationsPage: %+v %v", delPage, err)
	}
	if denPage, err := c.ListPolicyDenialsPage(ctx, aiplex.ListPolicyDenialsOptions{Limit: 1}); err != nil || denPage.NextCursor != "den-2" || len(denPage.Denials) != 1 {
		t.Fatalf("ListPolicyDenialsPage: %+v %v", denPage, err)
	}
	if st, err := c.GetDashboardStats(ctx); err != nil || !st.DailyUsageTruncated || st.DelegationsRecordedTotal != 42 || len(st.DailyCost) != 1 {
		t.Fatalf("DashboardStats: %+v %v", st, err)
	}
	if who, err := c.GetIdentity(ctx); err != nil || who.Identity.GroupsKnown == nil || *who.Identity.GroupsKnown || who.TenantUnresolvedReason != "ambiguous" || who.TokenExpiresAt == nil {
		t.Fatalf("WhoAmI: %+v %v", who, err)
	}
	if sub, err := c.ListOverviewSubjects(ctx, aiplex.OverviewSubjectsQuery{Kind: "agent"}); err != nil || sub.Subjects[0].LastSeenState != "never_seen" {
		t.Fatalf("OverviewSubjects: %+v %v", sub, err)
	}
	if aiplex.MarketplacePlaneModel != "model" || aiplex.ProviderBusinessAICode != "google-businessaicode" || aiplex.ProviderCloudCodePA != "google-cloudcode-pa" {
		t.Errorf("unexpected constants: plane=%q bac=%q ccpa=%q", aiplex.MarketplacePlaneModel, aiplex.ProviderBusinessAICode, aiplex.ProviderCloudCodePA)
	}
}

func TestToolConnectionSchemaPinRoundTripAndUpdate(t *testing.T) {
	var putSpec map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"id":"conn-1","revision":4,"spec":{"id":"conn-1","resource_url":"https://mcp.example/mcp","issuer":"https://issuer.example","client_registration_ref":"reg-1","network_profile_ref":"egress","client":{"id":"c1","name":"MCP","redirect_uris":["https://aiplex.invalid/cb"],"application_type":"web"},"execution":{"id":"conn-1","endpoint":"https://mcp.example/mcp","identity_ref":"","credential_mode":"connection-auth","protocol_version":"2025-06-18","mode":"stateless-json","max_response_bytes":1024,"max_duration_seconds":30},"schema_pin":{"mode":"audit","pins":{"echo":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}}}}`))
		case http.MethodPut:
			_ = json.NewDecoder(r.Body).Decode(&putSpec)
			_, _ = w.Write([]byte(`{"id":"conn-1","revision":5,"spec":{"id":"conn-1","schema_pin":{"mode":"enforce","pins":{"echo":"sha256:1111111111111111111111111111111111111111111111111111111111111111"}}}}`))
		}
	}))
	defer srv.Close()

	c := aiplex.NewClient(srv.URL)
	ctx := context.Background()

	rec, err := c.GetToolConnection(ctx, "conn-1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.SchemaPin == nil || rec.SchemaPin.Mode != aiplex.ToolSchemaPinModeAudit || rec.ClientRegistrationRef != "reg-1" || rec.Client == nil || rec.Issuer != "https://issuer.example" || rec.Execution == nil || rec.Execution.MaxDurationSeconds != 30 {
		t.Fatalf("missing ToolConnection decoded fields: %+v", rec)
	}

	upd, err := c.UpdateToolConnection(ctx, "conn-1", aiplex.ToolConnectionChange{
		SchemaPin: &aiplex.ToolSchemaPinPolicy{
			Mode: aiplex.ToolSchemaPinModeEnforce,
			Pins: map[string]string{"echo": "sha256:" + strings.Repeat("1", 64)},
		},
	})
	if err != nil || upd.Revision != 5 || upd.SchemaPin == nil || upd.SchemaPin.Mode != "enforce" {
		t.Fatalf("UpdateToolConnection SchemaPin failed: %+v %v", upd, err)
	}
	if putSpec["schema_pin"] == nil {
		t.Fatalf("schema_pin missing from PUT spec: %+v", putSpec)
	}
}
