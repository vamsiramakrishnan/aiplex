package usageledger

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// Repro 1: Sub-millisecond managed skill bundle fetches (LatencyMS == 0) are treated
// as unknown by Summarize (`if r.LatencyMS > 0`), leaving p50_latency_ms and p95_latency_ms
// nil ("unknown") even after measured calls, whereas unmeasured OTLP events serialize
// LatencyMS: 0 instead of nil!
func TestAdversary_SubMillisecondMeasuredLatencyDroppedAsUnknown(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	if err := store.Append(ctx, Record{
		ID:             "ul_fast_skill_1",
		TenantID:       "t1",
		StartedAt:      now,
		FinishedAt:     now.Add(400 * time.Microsecond),
		LatencyMS:      0,
		Plane:          PlaneSkills,
		Provider:       "aiplex-skills",
		ResourceID:     "fast-skill",
		Operation:      "skills/bundle",
		PrincipalID:    "p-alice",
		Status:         StatusOK,
		Source:         SourceManaged,
		Requests:       1,
		Cost:           UnknownCost(),
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	sum, err := Summarize(ctx, store, "t1", SummaryQuery{
		Filter: Filter{Plane: PlaneSkills, Source: SourceManaged},
	})
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if len(sum.Groups) != 1 || sum.Groups[0].P50LatencyMS == nil || sum.Groups[0].P95LatencyMS == nil {
		t.Fatalf("EXPECTED measured 0ms sub-millisecond exchange to report P50LatencyMS=0, P95LatencyMS=0; OBSERVED P50=%v P95=%v", sum.Groups[0].P50LatencyMS, sum.Groups[0].P95LatencyMS)
	}
}

// Repro 2: Record.CallerGroups has `json:"caller_groups,omitempty"`, so a known-empty
// group slice ([]string{}, meaning caller is verified to belong to 0 groups -> DistinctGroups=0)
// turns into nil (unknown groups -> DistinctGroups=nil) after JSON round-trip (e.g. Firestore
// persistence, HTTP API, SDK, MCP)!
func TestAdversary_CallerGroupsOmitemptyErasesKnownZeroGroupsToUnknownNil(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	rec := Record{
		ID:           "ul_empty_groups",
		TenantID:     "t1",
		StartedAt:    now,
		FinishedAt:   now,
		Plane:        PlaneSkills,
		ResourceID:   "sk-1",
		PrincipalID:  "p-workload",
		CallerGroups: []string{}, // Verified empty groups (0 groups), NOT unknown (nil)
		Status:       StatusOK,
		Source:       SourceManaged,
		Requests:     1,
		Cost:         UnknownCost(),
	}

	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var roundTripped Record
	if err := json.Unmarshal(raw, &roundTripped); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if roundTripped.CallerGroups == nil {
		t.Fatalf("EXPECTED known-empty CallerGroups ([]string{}) to survive JSON round-trip (Firestore/API) as non-nil; OBSERVED CallerGroups=nil (unknown)")
	}
}
