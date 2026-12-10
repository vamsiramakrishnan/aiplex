package usageledger

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPlaneMemoryAndApprovalID(t *testing.T) {
	if !slices.Contains(ValidPlanes, PlaneMemory) {
		t.Fatalf("ValidPlanes %v does not contain %q", ValidPlanes, PlaneMemory)
	}
	if PlaneMemory != "memplex" {
		t.Fatalf("PlaneMemory = %q, want %q", PlaneMemory, "memplex")
	}
	if !ValidPlane(PlaneMemory) {
		t.Fatalf("ValidPlane(%q) = false, want true", PlaneMemory)
	}
	if ValidPlane("unknown-plane") {
		t.Fatalf("ValidPlane(unknown-plane) = true, want false")
	}

	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	r := Record{
		ID:          "ul_mem_1",
		TenantID:    "t1",
		StartedAt:   now,
		FinishedAt:  now.Add(12 * time.Millisecond),
		LatencyMS:   12,
		Plane:       PlaneMemory,
		ResourceID:  "team-notes",
		Operation:   "memplex.put_entry",
		PrincipalID: "p-alice",
		CallerKind:  "agent",
		ActorID:     "agent-1",
		RequestID:   "req-mem-1",
		ApprovalID:  "appr_12345",
		Status:      StatusOK,
		Source:      SourceManaged,
		Requests:    1,
		Cost:        UnknownCost(),
	}
	if err := r.Validate(); err != nil {
		t.Fatalf("Validate() failed for PlaneMemory + ApprovalID: %v", err)
	}

	// Control characters / oversized ApprovalID must fail validation.
	badApproval := r
	badApproval.ApprovalID = "bad\nid"
	if err := badApproval.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for control char in ApprovalID, got %v", err)
	}
	tooLongApproval := r
	tooLongApproval.ApprovalID = strings.Repeat("a", MaxTextLength+1)
	if err := tooLongApproval.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for oversized ApprovalID, got %v", err)
	}

	// ExchangeFacts propagates ApprovalID into ExchangeEvidence.
	ev := ExchangeFacts(r)
	if ev.ApprovalID != "appr_12345" || ev.Plane != PlaneMemory {
		t.Fatalf("ExchangeFacts = %+v, want ApprovalID=%q Plane=%q", ev, "appr_12345", PlaneMemory)
	}
	rawEv, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawEv), `"approval_id":"appr_12345"`) {
		t.Fatalf("ExchangeEvidence JSON missing approval_id: %s", rawEv)
	}

	// Empty ApprovalID is omitted from wire JSON.
	rNoAppr := r
	rNoAppr.ApprovalID = ""
	rawRec, err := json.Marshal(rNoAppr)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawRec), "approval_id") {
		t.Fatalf("empty approval_id must be omitted: %s", rawRec)
	}

	// Store Append, Filter by PlaneMemory, and Summarize work end-to-end.
	ctx := context.Background()
	store := NewMemoryStore(WithClock(func() time.Time { return now.Add(time.Minute) }))
	if err := store.Append(ctx, r); err != nil {
		t.Fatalf("Append: %v", err)
	}
	page, err := store.List(ctx, "t1", Query{Filter: Filter{Plane: PlaneMemory}})
	if err != nil || len(page.Records) != 1 || page.Records[0].ApprovalID != "appr_12345" {
		t.Fatalf("List(PlaneMemory) = %+v, err=%v", page, err)
	}
	sum, err := Summarize(ctx, store, "t1", SummaryQuery{Filter: Filter{Plane: PlaneMemory}, GroupBy: []string{"plane"}})
	if err != nil || len(sum.Groups) != 1 || sum.Groups[0].Key["plane"] != PlaneMemory || sum.Groups[0].Requests != 1 {
		t.Fatalf("Summarize(PlaneMemory) = %+v, err=%v", sum, err)
	}
}
