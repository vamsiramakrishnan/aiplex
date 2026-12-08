package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestUsageAPIEgressCalloutSourceFilterBudgetSummaryAndResolve(t *testing.T) {
	store := usageledger.NewMemoryStore()
	now := time.Now().UTC().Truncate(time.Second)
	for _, r := range []usageledger.Record{
		{
			ID:        "ul_m1",
			TenantID:  "tenant",
			StartedAt: now.Add(-3 * time.Minute), FinishedAt: now.Add(-3*time.Minute + time.Second),
			Plane:       usageledger.PlaneLLM,
			ModelID:     "gemini-2.5-flash",
			PrincipalID: "alice",
			RequestID:   "req-m-1",
			Status:      usageledger.StatusOK,
			Source:      usageledger.SourceManaged,
			BudgetIDs:   []string{"eng"},
			Requests:    1,
			Cost:        usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "100", Scale: 6},
		},
		{
			ID:        "ul_ec1",
			TenantID:  "tenant",
			StartedAt: now.Add(-2 * time.Minute), FinishedAt: now.Add(-2*time.Minute + time.Second),
			Plane:       usageledger.PlaneLLM,
			ModelID:     "gemini-2.5-flash",
			PrincipalID: "alice",
			RequestID:   "req-ec-1",
			Status:      usageledger.StatusOK,
			Source:      usageledger.SourceEgressCallout,
			BudgetIDs:   []string{"eng"},
			Requests:    1,
			Cost:        usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "200", Scale: 6},
		},
		{
			ID:        "ul_rep1",
			TenantID:  "tenant",
			StartedAt: now.Add(-time.Minute), FinishedAt: now.Add(-time.Minute),
			Plane:       usageledger.PlaneLLM,
			ModelID:     "gemini-2.5-flash",
			PrincipalID: "alice",
			RequestID:   "req-ec-1",
			Status:      usageledger.StatusOK,
			Source:      usageledger.SourceReported,
			Requests:    1,
			Cost:        usageledger.UnknownCost(),
		},
	} {
		if err := store.Append(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}

	h := NewUsageHandler(store, func(*http.Request) (string, error) { return "tenant", nil }, false)
	admin := adminAccess("root")

	// source=egress_callout returns only egress_callout records on list and summary.
	ids := recordIDs(t, usageGet(t, h.ListRecords, "/api/v1/usage/records?source=egress_callout", admin, 200))
	if strings.Join(ids, ",") != "ul_ec1" {
		t.Fatalf("source=egress_callout list = %v, want [ul_ec1]", ids)
	}
	var ecSum usageledger.Summary
	_ = json.Unmarshal(usageGet(t, h.Summary, "/api/v1/usage/summary?source=egress_callout&group_by=model_id", admin, 200), &ecSum)
	if ecSum.SourceSplit || len(ecSum.Groups) != 1 || ecSum.Groups[0].Requests != 1 || ecSum.Groups[0].Cost[0].Amount != "200" {
		t.Fatalf("source=egress_callout summary = %+v", ecSum)
	}

	// by=budget aggregates managed + egress_callout and excludes reported.
	var budgetSum usageledger.Summary
	_ = json.Unmarshal(usageGet(t, h.Summary, "/api/v1/usage/summary?by=budget", admin, 200), &budgetSum)
	if budgetSum.SourceSplit || len(budgetSum.Groups) != 1 || budgetSum.Groups[0].Key["budget"] != "eng" || budgetSum.Groups[0].Requests != 2 || budgetSum.Groups[0].Cost[0].Amount != "300" {
		t.Fatalf("by=budget summary = %+v", budgetSum)
	}

	// Resolving by request_id prefers egress_callout over reported.
	var detail usageRecordDetail
	_ = json.Unmarshal(usageGet(t, h.GetRecord, "/api/v1/usage/records/req-ec-1", admin, 200), &detail)
	if detail.ID != "ul_ec1" || detail.Source != usageledger.SourceEgressCallout {
		t.Fatalf("resolveRecord preferred %+v, want ul_ec1", detail.Record)
	}

	// Invalid source returns 400 and advertises all supported sources.
	errBody := string(usageGet(t, h.ListRecords, "/api/v1/usage/records?source=invalid", admin, 400))
	if !strings.Contains(errBody, "egress_callout") {
		t.Fatalf("expected invalid source message to list egress_callout, got %s", errBody)
	}
}
