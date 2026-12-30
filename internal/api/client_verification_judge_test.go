package api

import (
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestJudgeClientExchange(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	rec := func(edit func(*usageledger.Record)) usageledger.Record {
		r := usageledger.Record{
			TenantID:      "acme",
			RequestID:     "req-1",
			Source:        usageledger.SourceManaged,
			Plane:         usageledger.PlaneLLM,
			Status:        usageledger.StatusOK,
			AccessPointID: "models",
			ClientID:      "dev",
			FinishedAt:    now.Add(-time.Minute),
		}
		if edit != nil {
			edit(&r)
		}
		return r
	}
	one := func(edit func(*usageledger.Record)) []usageledger.Record {
		return []usageledger.Record{rec(edit)}
	}
	const (
		verified = clientplex.VerificationVerified
		failed   = clientplex.VerificationFailed
		notFound = "request_not_found"
	)
	tests := []struct {
		name     string
		clientID string
		records  []usageledger.Record
		status   string
		reason   string
		found    bool
	}{
		{"verified", "dev", one(nil), verified, "", true},
		{"no records", "dev", nil, "", notFound, false},
		{"reported source", "dev", one(func(r *usageledger.Record) { r.Source = usageledger.SourceReported }), "", notFound, false},
		{"egress callout source", "dev", one(func(r *usageledger.Record) { r.Source = usageledger.SourceEgressCallout }), "", notFound, false},
		{"empty source", "dev", one(func(r *usageledger.Record) { r.Source = "" }), "", notFound, false},
		{"other tenant", "dev", one(func(r *usageledger.Record) { r.TenantID = "other" }), "", notFound, false},
		{"other request id", "dev", one(func(r *usageledger.Record) { r.RequestID = "req-2" }), "", notFound, false},
		{"non-llm plane", "dev", one(func(r *usageledger.Record) { r.Plane = usageledger.PlaneMCP }), "", notFound, false},
		{"16 minutes old", "dev", one(func(r *usageledger.Record) { r.FinishedAt = now.Add(-16 * time.Minute) }), "", "request_too_old", false},
		{"finished 30 seconds in the future", "dev", one(func(r *usageledger.Record) { r.FinishedAt = now.Add(30 * time.Second) }), verified, "", true},
		{"finished 2 minutes in the future", "dev", one(func(r *usageledger.Record) { r.FinishedAt = now.Add(2 * time.Minute) }), "", "request_too_old", false},
		{"unknown finish time", "dev", one(func(r *usageledger.Record) { r.FinishedAt = time.Time{} }), "", "request_too_old", false},
		{"empty record client id", "dev", one(func(r *usageledger.Record) { r.ClientID = "" }), failed, "wrong_client", true},
		{"other client id", "dev", one(func(r *usageledger.Record) { r.ClientID = "other" }), failed, "wrong_client", true},
		{"other access point", "dev", one(func(r *usageledger.Record) { r.AccessPointID = "other" }), failed, "wrong_access_point", true},
		{"status error", "dev", one(func(r *usageledger.Record) { r.Status = usageledger.StatusError }), failed, "request_not_successful", true},
		{"status denied", "dev", one(func(r *usageledger.Record) { r.Status = usageledger.StatusDenied }), failed, "request_not_successful", true},
		{"status unknown", "dev", one(func(r *usageledger.Record) { r.Status = usageledger.StatusUnknown }), failed, "request_not_successful", true},
		{"split across two records", "dev", []usageledger.Record{
			rec(func(r *usageledger.Record) { r.AccessPointID = "other" }),
			rec(func(r *usageledger.Record) { r.ClientID = "other" }),
		}, failed, "wrong_access_point", true},
		{"one good record among others", "dev", []usageledger.Record{
			rec(func(r *usageledger.Record) { r.Status = usageledger.StatusError }),
			rec(nil),
		}, verified, "", true},
		{"empty client id argument", "", one(func(r *usageledger.Record) { r.ClientID = "" }), "", notFound, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, reason, found := judgeClientExchange("acme", tt.clientID, "models", "req-1", now, tt.records)
			if status != tt.status || reason != tt.reason || found != tt.found {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", status, reason, found, tt.status, tt.reason, tt.found)
			}
		})
	}
}
