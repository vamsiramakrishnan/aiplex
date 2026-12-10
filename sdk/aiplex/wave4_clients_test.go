package aiplex_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestAuditClientListAndTrailerVerifiedExport(t *testing.T) {
	mode := "complete"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/audit":
			_, _ = w.Write([]byte(`{"events":[{"id":"aud_1","action":"create","resource_kind":"budget","status_code":201,"timestamp":"2026-12-09T10:00:00Z"}],"next_cursor":"cur-2","total":1}`))
		case "/api/v1/audit/export":
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = io.WriteString(w, `{"id":"aud_1","action":"create","resource_kind":"budget","status_code":201,"timestamp":"2026-12-09T10:00:00Z"}`+"\n")
			switch mode {
			case "complete":
				_, _ = io.WriteString(w, `{"export_status":"complete","events":1}`+"\n")
			case "truncated":
				_, _ = io.WriteString(w, `{"export_status":"truncated","events":1,"next_cursor":"cur-next"}`+"\n")
			case "error":
				_, _ = io.WriteString(w, `{"export_status":"error","events":1,"error":"store timeout"}`+"\n")
			case "missing-trailer":
			}
		}
	}))
	defer srv.Close()

	c := aiplex.NewClient(srv.URL)
	ctx := context.Background()

	page, err := c.ListAuditEvents(ctx, &aiplex.AuditListOptions{ResourceKind: "budget", Limit: 10})
	if err != nil || len(page.Events) != 1 || page.NextCursor != "cur-2" {
		t.Fatalf("ListAuditEvents: %+v %v", page, err)
	}
	res, err := c.ExportAuditEvents(ctx, nil)
	if err != nil || len(res.Events) != 1 || res.Truncated || res.Trailer.ExportStatus != "complete" {
		t.Fatalf("ExportAuditEvents complete: %+v %v", res, err)
	}
	mode = "truncated"
	res, err = c.ExportAuditEvents(ctx, nil)
	if err != nil || !res.Truncated || res.NextCursor != "cur-next" {
		t.Fatalf("ExportAuditEvents truncated: %+v %v", res, err)
	}
	mode = "error"
	if res, err = c.ExportAuditEvents(ctx, nil); err == nil || !strings.Contains(err.Error(), "store timeout") || res == nil || len(res.Events) != 1 {
		t.Fatalf("ExportAuditEvents error trailer must fail loudly: res=%+v err=%v", res, err)
	}
	mode = "missing-trailer"
	if _, err = c.ExportAuditEvents(ctx, nil); err == nil {
		t.Fatal("missing export trailer must fail")
	}
}

func TestAlertsBudgetAdjustmentsAndPriceCatalog(t *testing.T) {
	digest := strings.Repeat("a", 64)
	adjID := "budget:team/" + digest
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI()+"|"+r.Header.Get("If-Match"))
		switch {
		case r.URL.Path == "/api/v1/alerts/event-types":
			_, _ = w.Write([]byte(`{"events":["budget.exhausted"],"formats":["generic","slack"]}`))
		case r.URL.Path == "/api/v1/alerts/webhooks":
			_, _ = w.Write([]byte(`{"webhooks":[{"id":"wh-1","revision":1,"spec":{"id":"wh-1","enabled":true,"format":"generic","url":"https://hooks.example/a","events":["budget.exhausted"]}}]}`))
		case r.URL.Path == "/api/v1/alerts/webhooks/wh-1" && r.Method != http.MethodDelete:
			_, _ = w.Write([]byte(`{"id":"wh-1","revision":2,"spec":{"id":"wh-1","enabled":true,"format":"generic","url":"https://hooks.example/a","events":["budget.exhausted"]}}`))
		case r.URL.Path == "/api/v1/alerts/webhooks/wh-1/test":
			_, _ = w.Write([]byte(`{"webhook_id":"wh-1","event_id":"ev-1","status_code":200,"delivered":true,"duration_ms":12}`))
		case r.URL.Path == "/api/v1/budgets/team/adjustments" && r.Method == http.MethodGet:
			spec, _ := json.Marshal(budgets.Adjustment{
				ID: adjID, TargetKind: budgets.AdjustmentTargetBudget, TargetID: "team", ScopeKey: "principal:alice",
				Entries: []budgets.AdjustmentEntry{
					{ID: "e1", Mode: budgets.AdjustmentModeTopUp, Unit: "cost", Currency: "USD", Amount: "5"},
					{ID: "e2", Mode: budgets.AdjustmentModeTopUp, Unit: "cost", Currency: "USD", Amount: "1"},
				},
			})
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": adjID, "revision": 4, "spec": json.RawMessage(spec)}})
		case r.URL.Path == "/api/v1/budgets/team/adjustments" && r.Method == http.MethodPut:
			spec, _ := json.Marshal(budgets.Adjustment{
				ID: adjID, TargetKind: budgets.AdjustmentTargetBudget, TargetID: "team", ScopeKey: "principal:alice",
				Entries: []budgets.AdjustmentEntry{{ID: "e2", Mode: budgets.AdjustmentModeTopUp, Unit: "cost", Currency: "USD", Amount: "1"}},
			})
			_ = json.NewEncoder(w).Encode(map[string]any{"id": adjID, "revision": 5, "spec": json.RawMessage(spec)})
		case r.URL.Path == "/api/v1/budgets/team/top-ups":
			spec, _ := json.Marshal(budgets.Adjustment{ID: adjID, TargetKind: budgets.AdjustmentTargetBudget, TargetID: "team", ScopeKey: "principal:alice"})
			_ = json.NewEncoder(w).Encode(map[string]any{"id": adjID, "revision": 6, "spec": json.RawMessage(spec)})
		case r.URL.Path == "/api/v1/budgets/team/adjustments/budget:team/"+digest && r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/v1/usage/price-catalog":
			_, _ = w.Write([]byte(`{"source":"litellm","sources":["litellm"],"providers":["openai"],"total":1,"entries":[{"provider":"openai","model":"gpt-x","mode":"chat","upstream":"gpt-x","per_mtok":{"input":"2.5","output":""}}]}`))
		case r.URL.Path == "/api/v1/usage/price-catalog/import":
			_, _ = w.Write([]byte(`{"source":"litellm","dry_run":true,"imported":1,"results":[{"catalog_id":"openai/gpt-x","price_id":"openai-gpt-x","action":"would_create"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := aiplex.NewClient(srv.URL)
	ctx := context.Background()

	if cat, err := c.ListAlertEventTypes(ctx); err != nil || len(cat.Events) != 1 || len(cat.Formats) != 2 {
		t.Fatalf("ListAlertEventTypes: %+v %v", cat, err)
	}
	if hooks, err := c.ListAlertWebhooks(ctx); err != nil || len(hooks) != 1 {
		t.Fatalf("ListAlertWebhooks: %+v %v", hooks, err)
	}
	if wh, err := c.PutAlertWebhook(ctx, alerts.WebhookSpec{ID: "wh-1"}, 1); err != nil || wh.Revision != 2 {
		t.Fatalf("PutAlertWebhook: %+v %v", wh, err)
	}
	if deliv, err := c.TestAlertWebhook(ctx, "wh-1"); err != nil || !deliv.Delivered {
		t.Fatalf("TestAlertWebhook: %+v %v", deliv, err)
	}
	if err := c.DeleteAlertWebhook(ctx, "wh-1", 0); err == nil {
		t.Fatal("DeleteAlertWebhook rev=0 must fail")
	}
	if err := c.DeleteAlertWebhook(ctx, "wh-1", 2); err != nil {
		t.Fatal(err)
	}

	if vr, err := c.VoidBudgetAdjustmentEntry(ctx, "team", "principal:alice", "e1"); err != nil || vr.Deleted || vr.Record.Revision != 5 || len(vr.Record.Adjustment.Entries) != 1 {
		t.Fatalf("VoidBudgetAdjustmentEntry: %+v %v", vr, err)
	}
	if top, err := c.CreateBudgetTopUp(ctx, "team", aiplex.BudgetTopUpRequest{ScopeKey: "principal:alice", Amount: "10"}, 5); err != nil || top.Revision != 6 {
		t.Fatalf("CreateBudgetTopUp: %+v %v", top, err)
	}
	if err := c.DeleteBudgetAdjustment(ctx, "team", adjID, 6); err != nil {
		t.Fatal(err)
	}

	entry, err := c.GetPriceCatalogEntry(ctx, "openai", "gpt-x", "litellm")
	if err != nil || entry.Rates.Input != "2.5" || entry.Rates.Output != "" {
		t.Fatalf("GetPriceCatalogEntry unknown rate must stay empty string: %+v %v", entry, err)
	}
	if imp, err := c.ImportPriceCatalog(ctx, aiplex.PriceCatalogImportRequest{IDs: []string{"openai/gpt-x"}, DryRun: true}); err != nil || !imp.DryRun || imp.Imported != 1 {
		t.Fatalf("ImportPriceCatalog: %+v %v", imp, err)
	}
}

func TestIdentityOAuthEgressIntegrationsAndA2AGateway(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/.well-known/aiplex-auth":
			_, _ = w.Write([]byte(`{"tenant":"acme","hydra_enabled":false,"providers":[{"provider_id":"google-ws","preset":"google-workspace","shape":"delegated_oauth_session","issuer":"https://accounts.google.com","authorization_endpoint":"https://accounts.google.com/o/oauth2/v2/auth","token_endpoint":"https://oauth2.googleapis.com/token","client_id":"cid","token_use":"delegated_oauth","pkce_required":true}]}`))
		case r.URL.Path == "/api/v1/identity/discover":
			_, _ = w.Write([]byte(`{"discovery":{"issuer":"https://idp.example","jwks_uri":"https://idp.example/jwks","suggested_preset":"oidc","suggested_kind":"user"},"iac":[{"path":"main.tf","format":"hcl","content":"tf"}]}`))
		case r.URL.Path == "/api/v1/identity/oauth-profiles" && r.Method == http.MethodGet:
			spec, _ := json.Marshal(identityplex.OAuthProfile{ID: "google-ws", ClientID: "cid", Issuer: "https://accounts.google.com", AuthorizationEndpoint: "https://accounts.google.com/o/oauth2/v2/auth", TokenEndpoint: "https://oauth2.googleapis.com/token", RedirectURIs: []string{"https://cb.example/cb"}, PKCERequired: true})
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "google-ws", "revision": 1, "spec": json.RawMessage(spec)}})
		case r.URL.Path == "/api/v1/identity/oauth-profiles/google-ws" && r.Method != http.MethodDelete:
			spec, _ := json.Marshal(identityplex.OAuthProfile{ID: "google-ws", ClientID: "cid", Issuer: "https://accounts.google.com", AuthorizationEndpoint: "https://accounts.google.com/o/oauth2/v2/auth", TokenEndpoint: "https://oauth2.googleapis.com/token", RedirectURIs: []string{"https://cb.example/cb"}, PKCERequired: true})
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "google-ws", "revision": 2, "spec": json.RawMessage(spec)})
		case r.URL.Path == "/api/v1/identity/oauth-profiles/google-ws/authorize":
			_, _ = w.Write([]byte(`{"authorization_url":"https://accounts.google.com/o/oauth2/v2/auth?state=s1","state":"s1","redirect_uri":"https://cb.example/cb","expires_at":"2026-12-09T11:00:00Z"}`))
		case r.URL.Path == "/api/v1/identity/oauth-profiles/google-ws/callback" || r.URL.Path == "/api/v1/identity/oauth-profiles/google-ws/status":
			_, _ = w.Write([]byte(`{"profile_id":"google-ws","connected":true,"has_refresh_token":true}`))
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/v1/egress/evaluate":
			_, _ = w.Write([]byte(`{"decision":"allow","reservation_id":"res-1","observed_model":"gpt-4o"}`))
		case r.URL.Path == "/api/v1/egress/settle":
			_, _ = w.Write([]byte(`{"settled":true,"ledger_record_id":"led-1"}`))
		case r.URL.Path == "/api/v1/platform/posture":
			_, _ = w.Write([]byte(`{"posture":{"storage_backend":"sqlite"},"tenancy_mode":"multi","probes":[{"name":"storage","healthy":true,"status":"healthy"},{"name":"otel","healthy":false,"status":"not_checked"}]}`))
		case r.URL.Path == "/readyz":
			_, _ = w.Write([]byte(`{"status":"ok","probes":[{"name":"storage","healthy":true,"status":"healthy"}]}`))
		case r.URL.Path == "/ap/ide/.well-known/agent.json":
			_, _ = w.Write([]byte(`{"name":"ide","url":"https://aiplex.invalid/ap/ide/a2a","version":"1.0.0","capabilities":{"streaming":true},"skills":[{"id":"rev","name":"Reviewer"}]}`))
		case r.URL.Path == "/ap/ide/a2a/rev":
			var req struct {
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Method == "tasks/sendSubscribe" {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"status\":\"working\"}\n\n")
				return
			}
			if req.Method == "tasks/cancel" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32004,"message":"already completed"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"id":"task-1","status":{"state":"completed"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := aiplex.NewClient(srv.URL)
	ctx := context.Background()

	if disc, err := c.DiscoverLogin(ctx, "acme"); err != nil || disc.Tenant != "acme" || len(disc.Providers) != 1 {
		t.Fatalf("DiscoverLogin: %+v %v", disc, err)
	}
	if oidc, err := c.DiscoverOIDC(ctx, aiplex.OIDCDiscoveryRequest{Issuer: "https://idp.example"}); err != nil || oidc.Discovery.JWKSURI == "" || len(oidc.IaC) != 1 {
		t.Fatalf("DiscoverOIDC: %+v %v", oidc, err)
	}
	if list, err := c.ListOAuthProfiles(ctx); err != nil || len(list) != 1 {
		t.Fatalf("ListOAuthProfiles: %+v %v", list, err)
	}
	if start, err := c.StartOAuthAuthorization(ctx, "google-ws", ""); err != nil || start.State != "s1" {
		t.Fatalf("StartOAuthAuthorization: %+v %v", start, err)
	}
	if st, err := c.CompleteOAuthAuthorization(ctx, "google-ws", "code-1", "s1"); err != nil || !st.Connected {
		t.Fatalf("CompleteOAuthAuthorization: %+v %v", st, err)
	}
	if err := c.RevokeOAuthSession(ctx, "google-ws"); err != nil {
		t.Fatal(err)
	}
	if ev, err := c.EvaluateEgress(ctx, aiplex.EgressEvaluateRequest{
		ProxyID: "px1", DestinationHost: "api.openai.com", DestinationPath: "/v1/chat/completions", Method: "POST", WireFormat: aiplex.EgressWireOpenAI,
	}); err != nil || ev.Decision != aiplex.EgressDecisionAllow || ev.ReservationID != "res-1" {
		t.Fatalf("EvaluateEgress: %+v %v", ev, err)
	}
	if stl, err := c.SettleEgress(ctx, aiplex.EgressSettleRequest{ReservationID: "res-1", HTTPStatus: 200}); err != nil || !stl.Settled {
		t.Fatalf("SettleEgress: %+v %v", stl, err)
	}
	if pos, err := c.GetPlatformPosture(ctx); err != nil || len(pos.Probes) != 2 || pos.Probes[1].Status != aiplex.ProbeNotChecked {
		t.Fatalf("GetPlatformPosture: %+v %v", pos, err)
	}
	if rdy, err := c.GetReadiness(ctx, true); err != nil || rdy.Status != "ok" || len(rdy.Probes) != 1 {
		t.Fatalf("GetReadiness: %+v %v", rdy, err)
	}
	if card, err := c.GetAccessPointAgentCard(ctx, "ide"); err != nil || card.Name != "ide" || !card.Capabilities.Streaming {
		t.Fatalf("GetAccessPointAgentCard: %+v %v", card, err)
	}
	if rpcRes, err := c.SendA2ATask(ctx, "ide", "rev", 1, map[string]any{"id": "task-1"}); err != nil || !strings.Contains(string(rpcRes.Result), "task-1") {
		t.Fatalf("SendA2ATask: %+v %v", rpcRes, err)
	}
	_, err := c.CancelA2ATask(ctx, "ide", "rev", 1, map[string]any{"id": "task-1"})
	var rpcErr *aiplex.A2AGatewayRPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32004 {
		t.Fatalf("CancelA2ATask expected *A2AGatewayRPCError: %v", err)
	}
	stream, err := c.StreamA2ATask(ctx, "ide", "rev", 1, map[string]any{"id": "task-1"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(stream.Body)
	_ = stream.Body.Close()
	if !strings.Contains(string(b), "working") {
		t.Fatalf("StreamA2ATask body: %q", b)
	}
}

func TestEgressClient_TransformStepUpAndSSEParity(t *testing.T) {
	var seenSettleReq aiplex.EgressSettleRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/egress/evaluate":
			_, _ = w.Write([]byte(`{"decision":"require_approval","code":"APPROVAL_REQUIRED","message":"step-up required","elevation_id":"elv-1","www_authenticate":"Bearer error=\"insufficient_user_authentication\", elevation_id=\"elv-1\"","transformed_body":{"messages":[{"role":"user","content":"[REDACTED]"}]}}`))
		case "/api/v1/egress/settle":
			if err := json.NewDecoder(r.Body).Decode(&seenSettleReq); err != nil {
				t.Fatalf("decode settle request: %v", err)
			}
			_, _ = w.Write([]byte(`{"settled":true,"decision":"deny","hook_decision":"deny","code":"RESPONSE_BLOCKED","transformed_body":{"output":"redacted"},"transformed_text":"data: {\"delta\":\"[REDACTED]\"}\n\n"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := aiplex.NewClient(srv.URL)
	ctx := context.Background()

	ev, err := c.EvaluateEgress(ctx, aiplex.EgressEvaluateRequest{
		ProxyID:         "swp-1",
		DestinationHost: "api.openai.com",
		DestinationPath: "/v1/chat/completions",
		Method:          http.MethodPost,
		WireFormat:      aiplex.EgressWireOpenAI,
		Body:            json.RawMessage(`{"model":"gpt-4o"}`),
	})
	if err != nil {
		t.Fatalf("EvaluateEgress: %v", err)
	}
	if ev.Decision != "require_approval" || ev.ElevationID != "elv-1" || !strings.Contains(ev.WWWAuthenticate, "elv-1") || !strings.Contains(string(ev.TransformedBody), "[REDACTED]") {
		t.Fatalf("unexpected EvaluateEgress Unit 3 parity fields: %+v", ev)
	}

	stl, err := c.SettleEgress(ctx, aiplex.EgressSettleRequest{
		ReservationID:       "res-sse-1",
		HTTPStatus:          http.StatusOK,
		ResponseContentType: "text/event-stream",
		ResponseText:        "data: {\"delta\":\"sk-secret\"}\n\n",
	})
	if err != nil {
		t.Fatalf("SettleEgress: %v", err)
	}
	if seenSettleReq.ResponseText != "data: {\"delta\":\"sk-secret\"}\n\n" {
		t.Fatalf("expected ResponseText forwarded, got %q", seenSettleReq.ResponseText)
	}
	if stl.Decision != "deny" || !strings.Contains(stl.TransformedText, "[REDACTED]") || !strings.Contains(string(stl.TransformedBody), "redacted") {
		t.Fatalf("unexpected SettleEgress Unit 3 parity fields: %+v", stl)
	}
}
