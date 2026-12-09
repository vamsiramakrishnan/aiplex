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

	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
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

	EmitUnknownExposureAlert(sink, "acme", scan, time.Hour)
	// Immediate duplicate within dedup window must be suppressed.
	EmitUnknownExposureAlert(sink, "acme", scan, time.Hour)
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

func TestEmitUnknownExposureAlertHandlesNilAndInvalidTenant(t *testing.T) {
	EmitUnknownExposureAlert(nil, "acme", quotaplex.UnknownExposure{Attempts: 1}, time.Hour)
	rec := &bridgeRecordingAlertSink{}
	EmitUnknownExposureAlert(rec, "", quotaplex.UnknownExposure{Attempts: 1}, time.Hour)
	EmitUnknownExposureAlert(rec, "sk-1234567890abcdef1234", quotaplex.UnknownExposure{Attempts: 1}, time.Hour)
	if len(rec.events) != 0 {
		t.Fatalf("expected empty/sensitive tenant alerts to be dropped, got %+v", rec.events)
	}
	EmitUnknownExposureAlert(rec, "acme", quotaplex.UnknownExposure{Attempts: 1, UndatedAttempts: 1}, 0)
	if len(rec.events) != 1 || rec.events[0].Details["oldest_age"] != "unknown" || rec.events[0].Details["exposure"] != "none" || rec.events[0].Details["undated_attempts"] != "1" {
		t.Fatalf("unexpected undated fallback event: %+v", rec.events)
	}
}

type bridgeRecordingAlertSink struct {
	events []alerts.Event
}

func (r *bridgeRecordingAlertSink) Enqueue(ev alerts.Event) bool {
	r.events = append(r.events, ev)
	return true
}
