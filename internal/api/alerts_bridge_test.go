package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestEmitUnknownExposureAlertDeliversThroughDispatcherAndDeduplicates(t *testing.T) {
	var mu sync.Mutex
	var delivered []alerts.Event
	deliveredCh := make(chan struct{}, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var ev alerts.Event
		if err := json.Unmarshal(body, &ev); err != nil {
			t.Errorf("unmarshal delivered event: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		delivered = append(delivered, ev)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		deliveredCh <- struct{}{}
	}))
	defer srv.Close()

	disp := alerts.NewDispatcher(func(_ context.Context, tenantID string) ([]alerts.WebhookSpec, error) {
		if tenantID != "acme" {
			return nil, nil
		}
		return []alerts.WebhookSpec{{
			ID:      "unknown-hook",
			Enabled: true,
			Format:  alerts.FormatGeneric,
			URL:     srv.URL,
			Events:  []string{alerts.EventUnknownExposure, alerts.EventPolicyDenial},
		}}, nil
	}, nil, true)
	defer disp.Close()

	sink := alerts.NewDeduplicatingSink(disp, time.Minute)
	asOf := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	oldest := asOf.Add(-2 * time.Hour)
	qty := int64(250)
	scan := quotaplex.UnknownExposure{
		AsOf:             asOf,
		Attempts:         2,
		UndatedAttempts:  0,
		Unreadable:       1,
		OldestDispatchAt: &oldest,
		Exposure: []quotaplex.HeldExposure{
			{MeterID: "tokens", Unit: "tokens", Quantity: &qty, KnownPart: 250, Attempts: 1},
			{MeterID: "usd", Unit: "money", Currency: "USD", Scale: 6, UncomputedAttempts: 1, Attempts: 1},
		},
	}

	sink.Enqueue(UnknownExposureCondition("acme", scan, time.Hour).Event)
	// Immediate duplicate within dedup window must be suppressed.
	sink.Enqueue(UnknownExposureCondition("acme", scan, time.Hour).Event)
	// Also verify policy denial alert flows through the same sink cleanly.
	emitPolicyDenialAlert(sink, "acme", "egress-target", "api.openai.com", "MODEL_DISALLOWED")

	for i := 0; i < 2; i++ {
		select {
		case <-deliveredCh:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for alert %d", i+1)
		}
	}
	disp.Close()

	mu.Lock()
	defer mu.Unlock()
	if len(delivered) != 2 {
		t.Fatalf("delivered count = %d, want 2: %+v", len(delivered), delivered)
	}

	var unknownEv, denialEv *alerts.Event
	for i := range delivered {
		switch delivered[i].Type {
		case alerts.EventUnknownExposure:
			unknownEv = &delivered[i]
		case alerts.EventPolicyDenial:
			denialEv = &delivered[i]
		}
	}
	if unknownEv == nil {
		t.Fatalf("missing %s event in %+v", alerts.EventUnknownExposure, delivered)
	}
	if err := unknownEv.ValidateContentFree(); err != nil {
		t.Fatalf("ValidateContentFree: %v", err)
	}
	if unknownEv.TenantID != "acme" || unknownEv.ResourceKind != "quota" || unknownEv.ResourceID != "unknown-exposure" {
		t.Fatalf("unexpected identity fields: %+v", unknownEv)
	}
	if unknownEv.Details["attempts"] != "2" || unknownEv.Details["oldest_age"] != "2h0m0s" || unknownEv.Details["threshold"] != "1h0m0s" ||
		unknownEv.Details["undated_attempts"] != "0" || unknownEv.Details["unreadable_attempts"] != "1" ||
		unknownEv.Details["exposure_complete"] != "false" || !strings.Contains(unknownEv.Details["exposure"], "usd: unknown") {
		t.Fatalf("unexpected unknown exposure details: %+v", unknownEv.Details)
	}
	if denialEv == nil || denialEv.ResourceKind != "egress-target" || denialEv.ResourceID != "api.openai.com" {
		t.Fatalf("unexpected policy denial event: %+v", denialEv)
	}
}

// A quota state that gets worse is an alert of its own, although the webhook has
// just accepted one about the same binding.
func TestAWorseQuotaStateIsAnotherAlert(t *testing.T) {
	var received sync.Map // type and severity
	receiver := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var ev alerts.Event
		_ = json.NewDecoder(r.Body).Decode(&ev)
		received.Store(ev.Type+" "+ev.Severity, true)
	}))
	defer receiver.Close()
	types := []string{alerts.EventQuotaBindingExposure, alerts.EventProviderLimitExpiry}
	dispatcher := alerts.NewDispatcher(func(context.Context, string) ([]alerts.WebhookSpec, error) {
		return []alerts.WebhookSpec{{ID: "ops", Enabled: true, Format: alerts.FormatGeneric, URL: receiver.URL, Events: types}}, nil
	}, nil, true)
	defer dispatcher.Close()

	at := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	states := func(exposure, expiry string) []alerts.Condition {
		return []alerts.Condition{
			BindingExposureCondition("acme", ActiveBindingQuarantine{BindingID: "b", State: exposure, Reason: "input_limit", At: at}),
			ProviderLimitExpiryCondition("acme", "b", expiry, at),
		}
	}
	store := resources.NewMemoryStore()
	for _, now := range [][]alerts.Condition{states("using_full_provider_limits", "expiring"), states("quarantined", "expired")} {
		conditions := alerts.StartConditions(alerts.ConditionConfig{
			Dispatcher: dispatcher, Store: store, Tenants: []string{"acme"}, Types: types,
			Read: func(context.Context, string) ([]alerts.Condition, error) { return now, nil },
		})
		for _, c := range now {
			want := c.Event.Type + " " + c.Event.Severity
			wait.Until(t, 10*time.Second, want, func() bool { _, ok := received.Load(want); return ok })
		}
		conditions.Close()
	}
}

func TestUnknownExposureConditionSaysUnknown(t *testing.T) {
	ev := UnknownExposureCondition("acme", quotaplex.UnknownExposure{Attempts: 1, UndatedAttempts: 1}, 0).Event
	if ev.Details["oldest_age"] != "unknown" || ev.Details["exposure"] != "none" || ev.Details["undated_attempts"] != "1" || ev.Details["threshold"] != "unknown" {
		t.Fatalf("unexpected undated event: %+v", ev)
	}
}

// Two callers who reach their own limits at the same moment, and one budget
// that passes two thresholds at once, are different alerts.
func TestBudgetThresholdAlertsAreToldApart(t *testing.T) {
	sink := &meTestAlertSink{}
	h := &QuotaHost{alertSink: alerts.NewDeduplicatingSink(sink, 30*time.Second)}
	for range 2 {
		for _, scope := range []string{"principal:u1", "principal:u2"} {
			for _, percent := range []int{50, 80, 90} {
				h.budgetThresholdCrossed(quotaplex.ThresholdCrossing{TenantID: "acme",
					Draw:  quotaplex.BudgetDraw{ID: "team", WindowID: "day", ScopeKey: scope, Unit: quotaplex.DrawCost, Currency: "USD", Scale: 6, Limit: 1_000_000},
					Cross: quotaplex.ThresholdCross{Percent: percent, Consumed: 900_000}})
			}
		}
	}
	evs := sink.Events()
	if len(evs) != 6 {
		t.Fatalf("%d alerts, want 6: %+v", len(evs), evs)
	}
	if ev := evs[0]; ev.Spent != "0.900000" || ev.Limit != "1.000000" || ev.Currency != "USD" || ev.Details["scope_key"] != "principal:u1" || ev.Details["window_id"] != "day" {
		t.Fatalf("%+v", ev)
	}
}

func TestApprovalAlertsWithALongURIAreSent(t *testing.T) {
	sink := &meTestAlertSink{}
	req := elevation.Request{ID: "elv_1", PrincipalID: "u1", CanonicalURI: "aiplex://tool/" + strings.Repeat("x", 400), ResourceID: "tool", RuleID: "r", Status: elevation.StatusApproved}
	emitApprovalRequiredAlert(sink, "acme", req)
	emitApprovalDecidedAlert(sink, "acme", req)
	for _, ev := range sink.Events() {
		if err := ev.ValidateContentFree(); err != nil {
			t.Errorf("%s: %v", ev.Type, err)
		}
	}
	if n := len(sink.Events()); n != 2 {
		t.Fatalf("%d alerts, want 2", n)
	}
}
