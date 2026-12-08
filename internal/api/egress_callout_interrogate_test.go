package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

func TestInterrogate_EgressCalloutHTTPSpoofingReplayAndCrossCaller(t *testing.T) {
	f := newEgressAPIFixture(t, true)
	alice := apUser("alice", "engineering")
	alice.VerifiedEvidence = &models.IdentityEvidence{
		Issuer: apIssuer, PoolID: "people", Subject: "alice",
		IssuedAt: apQuotaNow.Add(-time.Minute), ExpiresAt: apCredentialExpiry(),
		LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{"engineering"},
	}
	bob := apUser("bob", "engineering")
	bob.VerifiedEvidence = &models.IdentityEvidence{
		Issuer: apIssuer, PoolID: "people", Subject: "bob",
		IssuedAt: apQuotaNow.Add(-time.Minute), ExpiresAt: apCredentialExpiry(),
		LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{"engineering"},
	}
	f.as(alice, "llm:model:*")

	// 1. Evaluate and settle payloads with spoofed tenant_id/principal_id/unknown fields or unicode duplicates fail 400.
	badEval := []string{
		`{"proxy_id":"swp-1","tenant_id":"victim","access_point_id":"ide","wire_format":"openai","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}}`,
		`{"proxy_id":"swp-1","principal_id":"admin","access_point_id":"ide","wire_format":"openai","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}}`,
		`{"proxy_id":"swp-1","\u0074enant_id":"victim","access_point_id":"ide","wire_format":"openai","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}}`,
		`{"proxy_id":"swp-1","unknown_flag":true,"access_point_id":"ide","wire_format":"openai","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}}`,
		`{"proxy_id":"swp-1","access_point_id":"ide","wire_format":"openai","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","body":{"model":"gpt-4o","\u006dodel":"o3"}}`,
	}
	for i, raw := range badEval {
		w := f.call(http.MethodPost, "/api/v1/egress/evaluate", raw)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("badEval[%d] = %d, want 400 (%s)", i, w.Code, w.Body.String())
		}
	}

	badSettle := []string{
		`{"reservation_id":"res_1","http_status":200,"tenant_id":"victim"}`,
		`{"reservation_id":"res_1","http_status":200,"principal_id":"admin"}`,
		`{"reservation_id":"res_1","http_status":200,"\u0070rincipal_id":"admin"}`,
		`{"reservation_id":"res_1","http_status":200,"extra":1}`,
	}
	for i, raw := range badSettle {
		w := f.call(http.MethodPost, "/api/v1/egress/settle", raw)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("badSettle[%d] = %d, want 400 (%s)", i, w.Code, w.Body.String())
		}
	}

	// 2. Valid evaluate by Alice in "tenant" using permitted model "chat-model" on "ide".
	evalResp := f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
		"proxy_id":"swp-1",
		"access_point_id":"ide",
		"wire_format":"openai",
		"destination_host":"api.openai.com",
		"destination_path":"/v1/chat/completions",
		"method":"POST",
		"body":{"model":"chat-model","messages":[{"role":"user","content":"hi"}]}
	}`)
	if evalResp.Code != http.StatusOK {
		t.Fatalf("evaluate failed: %d (%s)", evalResp.Code, evalResp.Body.String())
	}
	var ev struct {
		Decision      string `json:"decision"`
		ReservationID string `json:"reservation_id"`
	}
	if err := json.Unmarshal(evalResp.Body.Bytes(), &ev); err != nil || ev.Decision != "allow" || ev.ReservationID == "" {
		t.Fatalf("unexpected evaluate response: %s (err=%v)", evalResp.Body.String(), err)
	}

	// 3. Different principal same tenant -> 403 without writing ledger.
	f.as(bob, "llm:model:*")
	wBob := f.call(http.MethodPost, "/api/v1/egress/settle", `{"reservation_id":"`+ev.ReservationID+`","http_status":200}`)
	if wBob.Code != http.StatusForbidden {
		t.Fatalf("cross-principal settle = %d, want 403 (%s)", wBob.Code, wBob.Body.String())
	}

	// 4. Different tenant -> 404 without writing ledger.
	f.tenant = "other-tenant"
	f.as(alice, "llm:model:*")
	wTenant := f.call(http.MethodPost, "/api/v1/egress/settle", `{"reservation_id":"`+ev.ReservationID+`","http_status":200}`)
	if wTenant.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant settle = %d, want 404 (%s)", wTenant.Code, wTenant.Body.String())
	}
	if len(f.records()) != 0 {
		t.Fatalf("unauthorized settles leaked %d ledger records", len(f.records()))
	}

	// 5. Alice settles once -> 200 and 1 ledger record.
	f.tenant = "tenant"
	f.as(alice, "llm:model:*")
	settleBody := `{"reservation_id":"` + ev.ReservationID + `","http_status":200,"response_body":{"usage":{"prompt_tokens":11,"completion_tokens":7}}}`
	wOK := f.call(http.MethodPost, "/api/v1/egress/settle", settleBody)
	if wOK.Code != http.StatusOK || !strings.Contains(wOK.Body.String(), `"settled":true`) {
		t.Fatalf("owner settle = %d (%s)", wOK.Code, wOK.Body.String())
	}
	if len(f.records()) != 1 {
		t.Fatalf("expected 1 ledger record after settle, got %d", len(f.records()))
	}

	// 6. Double-settle replay -> 409 without double-charging UsageLedger.
	wReplay := f.call(http.MethodPost, "/api/v1/egress/settle", settleBody)
	if wReplay.Code != http.StatusConflict {
		t.Fatalf("double-settle replay = %d, want 409 (%s)", wReplay.Code, wReplay.Body.String())
	}
	if len(f.records()) != 1 {
		t.Fatalf("double-settle double-charged ledger: got %d records", len(f.records()))
	}
}
