package usageledger

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestIsServerRequestID(t *testing.T) {
	for id, want := range map[string]bool{
		"req-7": true, "req-0123456789abcdef-12": true,
		"req-abc-1": false, "req-0123456789ABCDEF-1": false, "req-0123456789abcdef-": false, "my-correlation-id": false, "": false,
	} {
		if IsServerRequestID(id) != want {
			t.Errorf("%q: want %v", id, want)
		}
	}
}

func TestCrossPlaneCorrelationPreservesSkillsAndManagedTraceEvidenceEnforcesCallerSpan(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	s := NewMemoryStore()
	propTrace := strings.Repeat("a", 32)
	serverTrace := strings.Repeat("b", 32)

	mLLM := Record{
		ID: "m_llm_1", TenantID: "t", StartedAt: now, FinishedAt: now.Add(10 * time.Millisecond),
		Plane: PlaneLLM, Source: SourceManaged, PrincipalID: "alice",
		ModelID: "claude-sonnet-4-5", RequestID: "req_srv_llm_1",
		TraceID: propTrace, SpanID: strings.Repeat("1", 16), CallerSpanID: strings.Repeat("9", 16),
		Status: StatusOK, Requests: 1, Cost: Cost{Basis: BasisSettled, Currency: "USD", Amount: "100", Scale: 6},
	}
	mServerOnly := Record{
		ID: "m_llm_own", TenantID: "t", StartedAt: now, FinishedAt: now.Add(10 * time.Millisecond),
		Plane: PlaneLLM, Source: SourceManaged, PrincipalID: "alice",
		ModelID: "claude-sonnet-4-5", RequestID: "req_srv_own",
		TraceID: serverTrace, SpanID: strings.Repeat("2", 16), CallerSpanID: "", // NOT caller-propagated
		Status: StatusOK, Requests: 1, Cost: UnknownCost(),
	}
	rLLM := Record{
		ID: "r_llm_1", TenantID: "t", StartedAt: now, FinishedAt: now,
		Plane: PlaneLLM, Source: SourceReported, PrincipalID: "alice",
		Harness: "claude-code", ModelID: "claude-sonnet-4-5",
		TraceID: propTrace, SpanID: strings.Repeat("8", 16),
		Status: StatusOK, Requests: 1, Cost: UnknownCost(),
	}
	rSkill := Record{
		ID: "r_skill_1", TenantID: "t", StartedAt: now, FinishedAt: now,
		Plane: PlaneSkills, Source: SourceReported, PrincipalID: "alice",
		Harness: "claude-code", Operation: "claude-code.skill_activated",
		ResourceID: "pstack", SkillName: "pstack",
		TraceID: propTrace, SpanID: strings.Repeat("7", 16),
		Status: StatusOK, Requests: 1, Cost: UnknownCost(),
	}
	rSkillServerTrace := Record{
		ID: "r_skill_spoof", TenantID: "t", StartedAt: now, FinishedAt: now,
		Plane: PlaneSkills, Source: SourceReported, PrincipalID: "alice",
		Harness: "claude-code", Operation: "claude-code.skill_activated",
		ResourceID: "pstack", SkillName: "pstack",
		TraceID: serverTrace, SpanID: strings.Repeat("6", 16),
		Status: StatusOK, Requests: 1, Cost: UnknownCost(),
	}
	rSkillOtherUser := Record{
		ID: "r_skill_bob", TenantID: "t", StartedAt: now, FinishedAt: now,
		Plane: PlaneSkills, Source: SourceReported, PrincipalID: "bob",
		Harness: "claude-code", Operation: "claude-code.skill_activated",
		ResourceID: "pstack", SkillName: "pstack",
		TraceID: propTrace, SpanID: strings.Repeat("5", 16),
		Status: StatusOK, Requests: 1, Cost: UnknownCost(),
	}

	for _, rec := range []Record{mLLM, mServerOnly, rLLM, rSkill, rSkillServerTrace, rSkillOtherUser} {
		if err := s.Append(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
	}

	// Summarize must exclude r_llm_1 (deduped against m_llm_1) and preserve all reported PlaneSkills records!
	sum, err := Summarize(context.Background(), s, "t", SummaryQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.ExcludedCorrelatedReported != 1 {
		t.Fatalf("expected exactly 1 excluded reported LLM record, got %d", sum.ExcludedCorrelatedReported)
	}

	ev := NewManagedTraceEvidence()
	ev.AddManaged(mLLM)
	ev.AddManaged(mServerOnly)

	matched, llmRecs := ev.Match(rSkill)
	if !matched || len(llmRecs) != 1 || llmRecs[0].ID != "m_llm_1" {
		t.Fatalf("propagated trace should corroborate and return m_llm_1, got matched=%v recs=%+v", matched, llmRecs)
	}
	if ok, _ := ev.Match(rSkillServerTrace); ok {
		t.Fatalf("AIPlex-invented trace without CallerSpanID must NOT corroborate reported skill event")
	}
	if ok, _ := ev.Match(rSkillOtherUser); ok {
		t.Fatalf("cross-principal trace must NOT corroborate reported skill event")
	}
}
