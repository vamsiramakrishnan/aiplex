package alerts

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWebhookValidationAndDelivery(t *testing.T) {
	wh := WebhookSpec{
		ID:               "slack-finops",
		DisplayName:      "FinOps Slack",
		Enabled:          true,
		Format:           FormatSlack,
		URL:              "https://hooks.example.com/services/test",
		SigningSecretRef: "projects/demo/secrets/slack-hmac/versions/latest",
		Events:           []string{EventBudgetThreshold80, EventBudgetExhausted},
		BudgetIDs:        []string{"team-eng"},
	}
	if err := wh.Validate(false); err != nil {
		t.Fatalf("expected valid webhook: %v", err)
	}
	if !wh.Subscribes(EventBudgetThreshold80, "team-eng") {
		t.Fatalf("expected subscription match")
	}
	if wh.Subscribes(EventBudgetThreshold80, "other-budget") {
		t.Fatalf("unexpected match for other budget")
	}

	var gotSig, gotEvent string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get("X-Aiplex-Signature-256")
		gotEvent = r.Header.Get("X-Aiplex-Event")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	wh.URL = srv.URL + "/hook"
	if err := wh.Validate(false); err == nil {
		t.Fatalf("expected http webhook rejected when allowDevLoopback=false")
	}
	if err := wh.Validate(true); err != nil {
		t.Fatalf("expected loopback webhook accepted in dev: %v", err)
	}

	d := NewDispatcher(nil, func(_ context.Context, _, ref string) (string, error) {
		if ref != wh.SigningSecretRef {
			t.Errorf("unexpected secret ref %q", ref)
		}
		return "super-secret-signing-key", nil
	}, true)
	defer d.Close()

	ev := Event{
		ID:        "alrt_1",
		Type:      EventBudgetThreshold80,
		Timestamp: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
		TenantID:  "acme",
		Severity:  "warning",
		Title:     "Budget reached 80%",
		Summary:   "Budget team-eng crossed 80% ($800 / $1000)",
		BudgetID:  "team-eng",
		Percent:   80,
		Currency:  "USD",
		Spent:     "800.00",
		Limit:     "1000.00",
	}
	res, err := d.Deliver(context.Background(), wh, ev)
	if err != nil || !res.Delivered || res.StatusCode != 200 {
		t.Fatalf("delivery failed: res=%+v err=%v", res, err)
	}
	if gotEvent != EventBudgetThreshold80 {
		t.Fatalf("header event=%q", gotEvent)
	}
	if wantSig := SignPayload("super-secret-signing-key", gotBody); gotSig != wantSig {
		t.Fatalf("hmac mismatch: got %q want %q", gotSig, wantSig)
	}
	var parsed map[string]any
	if err := json.Unmarshal(gotBody, &parsed); err != nil || parsed["blocks"] == nil {
		t.Fatalf("expected slack blocks payload, got: %s", string(gotBody))
	}
}
