package usageledger

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSkillsPlaneRecordValidationFilterAndSummaryMetrics(t *testing.T) {
	if !slices.Contains(ValidPlanes, PlaneSkills) {
		t.Fatalf("ValidPlanes %v does not contain %q", ValidPlanes, PlaneSkills)
	}

	ctx := context.Background()
	store := NewMemoryStore()
	now := base

	// Record 1: workforce user with known groups, ok, latency 10ms
	r1 := Record{
		ID:              "ul_s1",
		TenantID:        "tenant-1",
		StartedAt:       now,
		FinishedAt:      now.Add(10 * time.Millisecond),
		LatencyMS:       10,
		Plane:           PlaneSkills,
		ResourceID:      "code-review",
		ResourceVersion: "v1",
		ResourceDigest:  "sha256:" + strings.Repeat("a", 64),
		Operation:       "skills.get_bundle",
		SkillName:       "code-review",
		PrincipalID:     "p-alice",
		CallerKind:      "user",
		CallerGroups:    []string{"eng", "platform", "eng"}, // duplicate should be deduplicated
		ParentRequestID: "req-parent-1",
		Status:          StatusOK,
		Source:          SourceManaged,
		Requests:        1,
		Cost:            UnknownCost(),
	}
	// Record 2: agent caller (non-workforce) with known empty groups, error, latency 100ms
	r2 := Record{
		ID:              "ul_s2",
		TenantID:        "tenant-1",
		StartedAt:       now.Add(time.Second),
		FinishedAt:      now.Add(1100 * time.Millisecond),
		LatencyMS:       100,
		Plane:           PlaneSkills,
		ResourceID:      "code-review",
		ResourceVersion: "v1",
		ResourceDigest:  "sha256:" + strings.Repeat("a", 64),
		Operation:       "skills.get_bundle",
		SkillName:       "code-review",
		PrincipalID:     "p-bot-1",
		ActorID:         "actor-bot-1",
		CallerKind:      "agent",
		CallerGroups:    []string{}, // known empty
		ParentRequestID: "req-parent-2",
		Status:          StatusError,
		ErrorClass:      "upstream_error",
		Source:          SourceManaged,
		Requests:        1,
		Cost:            UnknownCost(),
	}
	// Record 3: workforce user via client, nil groups (unknown), denied, latency 50ms
	r3 := Record{
		ID:              "ul_s3",
		TenantID:        "tenant-1",
		StartedAt:       now.Add(2 * time.Second),
		FinishedAt:      now.Add(2050 * time.Millisecond),
		LatencyMS:       50,
		Plane:           PlaneSkills,
		ResourceID:      "code-review",
		ResourceVersion: "v1",
		ResourceDigest:  "sha256:" + strings.Repeat("a", 64),
		Operation:       "skills.get_bundle",
		SkillName:       "code-review",
		PrincipalID:     "p-bob",
		CallerKind:      "client",
		CallerGroups:    nil,
		Status:          StatusDenied,
		Source:          SourceManaged,
		Requests:        1,
		Cost:            UnknownCost(),
	}
	// Record 4: another skill with unknown status and 0 latency, nil groups
	r4 := Record{
		ID:         "ul_s4",
		TenantID:   "tenant-1",
		StartedAt:  now.Add(3 * time.Second),
		FinishedAt: now.Add(3 * time.Second),
		LatencyMS:  0,
		Plane:      PlaneSkills,
		ResourceID: "mystery-skill",
		Operation:  "skills.invoke",
		SkillName:  "mystery-skill",
		Status:     StatusUnknown,
		Source:     SourceManaged,
		Requests:   1,
		Cost:       UnknownCost(),
	}

	for _, r := range []Record{r1, r2, r3, r4} {
		if err := store.Append(ctx, r); err != nil {
			t.Fatalf("Append(%s): %v", r.ID, err)
		}
	}

	// Verify CallerGroups deduplication and non-nil empty preservation.
	got1, err := store.Get(ctx, "tenant-1", "ul_s1")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got1.CallerGroups, []string{"eng", "platform"}) {
		t.Fatalf("CallerGroups deduplication failed: got %v", got1.CallerGroups)
	}
	got2, err := store.Get(ctx, "tenant-1", "ul_s2")
	if err != nil {
		t.Fatal(err)
	}
	if got2.CallerGroups == nil || len(got2.CallerGroups) != 0 {
		t.Fatalf("expected non-nil empty CallerGroups, got %#v", got2.CallerGroups)
	}
	got3, err := store.Get(ctx, "tenant-1", "ul_s3")
	if err != nil {
		t.Fatal(err)
	}
	if got3.CallerGroups != nil {
		t.Fatalf("expected nil CallerGroups for unknown groups, got %#v", got3.CallerGroups)
	}

	// Filter checks for all new Filter fields.
	for name, tc := range map[string]struct {
		filter Filter
		want   []string
	}{
		"by_resource_id":       {Filter{ResourceID: "code-review"}, []string{"ul_s3", "ul_s2", "ul_s1"}},
		"by_operation":         {Filter{Operation: "skills.invoke"}, []string{"ul_s4"}},
		"by_skill_name":        {Filter{SkillName: "code-review"}, []string{"ul_s3", "ul_s2", "ul_s1"}},
		"by_resource_digest":   {Filter{ResourceDigest: "sha256:" + strings.Repeat("a", 64)}, []string{"ul_s3", "ul_s2", "ul_s1"}},
		"by_parent_request_id": {Filter{ParentRequestID: "req-parent-1"}, []string{"ul_s1"}},
	} {
		page, err := store.List(ctx, "tenant-1", Query{Filter: tc.filter, Limit: 10})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got []string
		for _, rec := range page.Records {
			got = append(got, rec.ID)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}

	// GroupBy and SummaryGroup unknown-is-never-zero checks.
	groupBy, err := ParseGroupBy("resource_id,operation,skill,resource_digest")
	if err != nil {
		t.Fatalf("ParseGroupBy: %v", err)
	}
	sum, err := Summarize(ctx, store, "tenant-1", SummaryQuery{
		Filter:  Filter{Source: SourceManaged},
		GroupBy: groupBy,
	})
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if len(sum.Groups) != 2 {
		t.Fatalf("expected 2 groups, got %d", len(sum.Groups))
	}

	// First group sorted lexicographically by resource_id: "code-review"
	cr := sum.Groups[0]
	if cr.Key["skill"] != "code-review" || cr.Key["resource_id"] != "code-review" {
		t.Fatalf("unexpected group key: %+v", cr.Key)
	}
	if cr.DistinctPrincipals != 3 {
		t.Errorf("DistinctPrincipals = %d, want 3", cr.DistinctPrincipals)
	}
	if cr.DistinctWorkforceUsers != 2 {
		t.Errorf("DistinctWorkforceUsers = %d, want 2 (alice + bob, excluding agent bot-1)", cr.DistinctWorkforceUsers)
	}
	if cr.DistinctActors != 1 {
		t.Errorf("DistinctActors = %d, want 1", cr.DistinctActors)
	}
	if cr.DistinctGroups == nil || *cr.DistinctGroups != 2 {
		t.Errorf("DistinctGroups = %v, want 2", cr.DistinctGroups)
	}
	if cr.SuccessRate == nil || math.Abs(*cr.SuccessRate-(1.0/3.0)) > 1e-9 {
		t.Errorf("SuccessRate = %v, want 1/3", cr.SuccessRate)
	}
	if cr.P50LatencyMS == nil || *cr.P50LatencyMS != 50 {
		t.Errorf("P50LatencyMS = %v, want 50", cr.P50LatencyMS)
	}
	if cr.P95LatencyMS == nil || *cr.P95LatencyMS != 100 {
		t.Errorf("P95LatencyMS = %v, want 100", cr.P95LatencyMS)
	}

	// Second group: "mystery-skill" — unknown status, nil groups, 0 latency => nil pointers, NEVER zero!
	ms := sum.Groups[1]
	if ms.DistinctGroups != nil {
		t.Errorf("mystery-skill DistinctGroups must be nil when all records have nil CallerGroups, got %d", *ms.DistinctGroups)
	}
	if ms.SuccessRate != nil {
		t.Errorf("mystery-skill SuccessRate must be nil when ok+errors+denied == 0, got %f", *ms.SuccessRate)
	}
	if ms.P50LatencyMS != nil || ms.P95LatencyMS != nil {
		t.Errorf("mystery-skill latency percentiles must be nil when no positive latency samples, got p50=%v p95=%v", ms.P50LatencyMS, ms.P95LatencyMS)
	}
	rawJSON, err := json.Marshal(ms)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"distinct_groups"`, `"success_rate"`, `"p50_latency_ms"`, `"p95_latency_ms"`} {
		if strings.Contains(string(rawJSON), forbidden) {
			t.Errorf("unknown field %s was serialized instead of omitted: %s", forbidden, rawJSON)
		}
	}

	// Validation bounds on new fields.
	badGroup := r1
	badGroup.ID = "bad-1"
	badGroup.CallerGroups = []string{""}
	if !errors.Is(badGroup.Validate(), ErrInvalid) {
		t.Errorf("expected empty caller_groups entry to fail validation")
	}
	tooManyGroups := r1
	tooManyGroups.ID = "bad-2"
	tooManyGroups.CallerGroups = make([]string, MaxCallerGroups+1)
	for i := range tooManyGroups.CallerGroups {
		tooManyGroups.CallerGroups[i] = "g"
	}
	if !errors.Is(tooManyGroups.Validate(), ErrInvalid) {
		t.Errorf("expected >MaxCallerGroups to fail validation")
	}
}
