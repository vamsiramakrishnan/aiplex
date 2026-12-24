package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestSameDecimalAmountCanonicalTopUpIdempotency(t *testing.T) {
	t.Parallel()
	cases := []struct {
		a, b string
		want bool
	}{
		{"1.0", "1.00", true},
		{"1", "1.000000", true},
		{"0.50", "0.5", true},
		{"0", "0.00", true},
		{"10.05", "10.050", true},
		{"1.0", "1.01", false},
		{"10", "1", false},
		{"1/2", "0.5", false},
		{"1e2", "100", false},
	}
	for _, tc := range cases {
		if got := sameDecimalAmount(tc.a, tc.b); got != tc.want {
			t.Errorf("sameDecimalAmount(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
	exp := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	created := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	a := budgets.AdjustmentEntry{
		ID:        "grant-1",
		Mode:      budgets.AdjustmentModeTopUp,
		Unit:      budgets.UnitCost,
		Currency:  "USD",
		Amount:    "1.0",
		ExpiresAt: &exp,
		CreatedAt: created,
	}
	b := a
	b.Amount = "1.00"
	if !sameEntryTerms(a, b, true) {
		t.Fatal("sameEntryTerms rejected equivalent decimal amounts 1.0 and 1.00")
	}
	b.Amount = "1.01"
	if sameEntryTerms(a, b, true) {
		t.Fatal("sameEntryTerms accepted conflicting amounts 1.0 and 1.01")
	}
}

func TestNativeErrorWriterPreservesDelegatedOAuthDetailsAcrossProtocols(t *testing.T) {
	t.Parallel()
	oauthErr := &connections.DelegatedOAuthRequiredError{
		IdentityRef:     "delegated-oauth:google-baic",
		OAuthProfileRef: "google-baic",
		Reason:          identityplex.OAuthReasonSessionPolicy,
	}
	src := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/ap/team/v1internal:streamGenerateContent", nil)
	if !writeDelegatedOAuthRequired(src, req, oauthErr) {
		t.Fatal("writeDelegatedOAuthRequired returned false")
	}

	// Google wire preserves google.rpc.ErrorInfo with invalid_rapt and authorize_path.
	for _, proto := range []string{WireBusinessAICode, WireGenAI} {
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", src.Header().Get("Content-Type"))
		rec.Header().Set("WWW-Authenticate", src.Header().Get("WWW-Authenticate"))
		rec.Header().Set("X-Aiplex-Error-Code", src.Header().Get("X-Aiplex-Error-Code"))
		w := &nativeErrorWriter{ResponseWriter: rec, protocol: proto}
		w.WriteHeader(src.Code)
		_, _ = w.Write(src.Body.Bytes())
		w.finish()
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s status = %d, want 401", proto, rec.Code)
		}
		var out struct {
			Error struct {
				Details []struct {
					Type     string            `json:"@type"`
					Reason   string            `json:"reason"`
					Domain   string            `json:"domain"`
					Metadata map[string]string `json:"metadata"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s decode: %v", proto, err)
		}
		if len(out.Error.Details) != 1 {
			t.Fatalf("%s details = %+v, want 1 ErrorInfo", proto, out.Error.Details)
		}
		meta := out.Error.Details[0].Metadata
		if out.Error.Details[0].Reason != "DELEGATED_OAUTH_REQUIRED" ||
			meta["reason"] != "invalid_rapt" ||
			meta["reauth_cause"] != "session_policy" ||
			meta["oauth_profile_ref"] != "google-baic" ||
			meta["authorize_path"] != "/api/v1/identity/oauth-profiles/google-baic/authorize" ||
			meta["retryable"] != "false" {
			t.Fatalf("%s ErrorInfo = %+v", proto, out.Error.Details[0])
		}
	}

	// OpenAI, Anthropic, and Bedrock wires preserve reason and authorize_path.
	for _, proto := range []string{WireOpenAIChat, WireAnthropic, WireBedrockConverse} {
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", src.Header().Get("Content-Type"))
		rec.Header().Set("WWW-Authenticate", src.Header().Get("WWW-Authenticate"))
		rec.Header().Set("X-Aiplex-Error-Code", src.Header().Get("X-Aiplex-Error-Code"))
		w := &nativeErrorWriter{ResponseWriter: rec, protocol: proto}
		w.WriteHeader(src.Code)
		_, _ = w.Write(src.Body.Bytes())
		w.finish()
		body := rec.Body.String()
		for _, want := range []string{"invalid_rapt", "delegated_oauth_required", "/api/v1/identity/oauth-profiles/google-baic/authorize"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s body missing %q: %s", proto, want, body)
			}
		}
	}
}

func TestBudgetSelfServiceTopUpSuppressionAndCustomRefusalMessage(t *testing.T) {
	t.Parallel()
	disabled := false
	switchBudget := budgets.Budget{
		ID:               "agy-3p-switch",
		DisplayName:      "3P Emergency Switch",
		Limit:            budgets.Limit{Unit: budgets.UnitRequests, Amount: "0"},
		Window:           budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
		SelfServiceTopUp: &disabled,
		RefusalMessage:   "3P models are temporarily paused by your administrator",
	}
	if err := switchBudget.Validate(); err != nil {
		t.Fatalf("switch budget validation failed: %v", err)
	}
	if switchBudget.AllowsSelfServiceTopUp() {
		t.Fatal("AllowsSelfServiceTopUp() = true, want false")
	}

	qh := &QuotaHost{}
	qh.SetSelfServiceTopUpURL(nil, "https://portal.example.com/me")
	bd := budgetDraws{
		Matches: []budgets.Match{{ID: switchBudget.ID, Direct: true, Budget: switchBudget}},
		Draws: []quotaplex.BudgetDraw{{
			ID:    switchBudget.ID,
			Unit:  quotaplex.DrawRequests,
			Scale: 0,
		}},
	}
	denied := &quotaplex.AdmissionDenied{
		Decision: quotaplex.Decision{
			BudgetID: switchBudget.ID,
			Reason:   quotaplex.ReasonBudgetExhausted,
			Shortfall: quotaplex.BudgetShortfall{
				Available:   0,
				Reservation: 1,
			},
		},
	}
	err := qh.budgetAdmissionError(context.Background(), "t1", denied, bd)
	se, ok := err.(*execution.StatusError)
	if !ok {
		t.Fatalf("expected *execution.StatusError, got %T", err)
	}
	if se.Headers["X-Aiplex-Top-Up-URL"] != "" || se.Headers["Link"] != "" {
		t.Fatalf("switch budget advertised top-up headers: %+v", se.Headers)
	}
	if se.Headers["X-Aiplex-Budget-ID"] != "agy-3p-switch" {
		t.Fatalf("X-Aiplex-Budget-ID = %q, want agy-3p-switch", se.Headers["X-Aiplex-Budget-ID"])
	}
	if strings.Contains(se.Message, "request a top-up") {
		t.Fatalf("switch budget refusal still suggests top-up: %q", se.Message)
	}
	if !strings.Contains(se.Message, switchBudget.RefusalMessage) {
		t.Fatalf("switch budget refusal missing custom message: %q", se.Message)
	}

	// Indirect ancestor must NEVER disclose its refusal_message or budget_id.
	child := budgets.Budget{ID: "child-team", DisplayName: "Team Child"}
	bdIndirect := budgetDraws{
		Matches: []budgets.Match{
			{ID: child.ID, Direct: true, Budget: child},
			{ID: switchBudget.ID, Direct: false, ViaChild: child.ID, Budget: switchBudget},
		},
	}
	indirectErr := qh.budgetAdmissionError(context.Background(), "t1", denied, bdIndirect).(*execution.StatusError)
	if strings.Contains(indirectErr.Message, switchBudget.RefusalMessage) || strings.Contains(indirectErr.Message, switchBudget.ID) {
		t.Fatalf("indirect ancestor refusal leaked hidden budget details: %q", indirectErr.Message)
	}
	if indirectErr.Headers["X-Aiplex-Budget-ID"] != "" || indirectErr.Headers["X-Aiplex-Remaining"] != "" {
		t.Fatalf("indirect ancestor leaked shortfall headers: %+v", indirectErr.Headers)
	}
}
