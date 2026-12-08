package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

func TestGovernanceEventsAndContentFreeValidation(t *testing.T) {
	all := AllEventTypes()
	if !slices.Contains(all, EventTrustQuarantined) || !slices.Contains(all, EventToolSchemaDrift) {
		t.Fatalf("AllEventTypes missing governance events: %v", all)
	}
	wh := WebhookSpec{
		ID:     "sec-ops",
		URL:    "https://hooks.example.com/gov",
		Events: []string{EventTrustQuarantined, EventToolSchemaDrift},
	}
	if err := wh.Validate(false); err != nil {
		t.Fatalf("expected governance webhook spec valid: %v", err)
	}

	ev := Event{
		ID:           "alrt_gov_1",
		Type:         EventTrustQuarantined,
		Timestamp:    time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		TenantID:     "acme",
		Severity:     "critical",
		Title:        "Skill quarantined",
		Summary:      "Shared skill failed trust threshold",
		ResourceKind: "skill",
		ResourceID:   "acme/deploy-helper",
		Reason:       "wilson_below_floor",
	}

	genRaw, err := FormatPayload(FormatGeneric, ev)
	if err != nil {
		t.Fatalf("FormatPayload generic: %v", err)
	}
	var genParsed map[string]any
	if err := json.Unmarshal(genRaw, &genParsed); err != nil {
		t.Fatalf("unmarshal generic: %v", err)
	}
	if genParsed["resource_kind"] != "skill" || genParsed["resource_id"] != "acme/deploy-helper" || genParsed["reason"] != "wilson_below_floor" {
		t.Fatalf("generic payload missing resource/reason fields: %s", string(genRaw))
	}

	slackRaw, err := FormatPayload(FormatSlack, ev)
	if err != nil {
		t.Fatalf("FormatPayload slack: %v", err)
	}
	if !strings.Contains(string(slackRaw), "skill/acme/deploy-helper") || !strings.Contains(string(slackRaw), "wilson_below_floor") {
		t.Fatalf("slack payload missing resource/reason context: %s", string(slackRaw))
	}

	pdRaw, err := FormatPayload(FormatPagerDuty, ev)
	if err != nil {
		t.Fatalf("FormatPayload pagerduty: %v", err)
	}
	var pdParsed map[string]any
	if err := json.Unmarshal(pdRaw, &pdParsed); err != nil {
		t.Fatalf("unmarshal pagerduty: %v", err)
	}
	if pdParsed["dedup_key"] != "aiplex:acme:trust.quarantined::skill:acme/deploy-helper" {
		t.Fatalf("unexpected pagerduty dedup_key: %v", pdParsed["dedup_key"])
	}

	// Reject secret/prompt/control content in Event fields.
	badEvents := []Event{
		func() Event { e := ev; e.Summary = "Authorization: Bearer super-secret"; return e }(),
		func() Event { e := ev; e.Reason = "line1\nline2"; return e }(),
		func() Event { e := ev; e.ResourceKind = "bad kind"; return e }(),
		func() Event { e := ev; e.ResourceID = "sk-live-secret"; return e }(),
		func() Event { e := ev; e.Details = map[string]string{"prompt": "hello"}; return e }(),
		func() Event { e := ev; e.Details = map[string]string{"note": "AIzaSySecretKeyValue"}; return e }(),
	}
	for i, bad := range badEvents {
		if _, err := FormatPayload(FormatGeneric, bad); err == nil {
			t.Fatalf("case %d: expected FormatPayload to reject non-content-free event", i)
		}
	}
}

type recordingEventSink struct {
	mu     sync.Mutex
	allow  bool
	events []Event
	notify chan Event
}

func (s *recordingEventSink) Enqueue(ev Event) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.allow {
		return false
	}
	s.events = append(s.events, ev)
	if s.notify != nil {
		select {
		case s.notify <- ev:
		default:
		}
	}
	return true
}

func (s *recordingEventSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.events)
}

func TestDeduplicatingSinkWindowBoundsAndConcurrency(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	rec := &recordingEventSink{allow: true}
	sink := NewDeduplicatingSink(rec, 5*time.Minute, clock)

	base := Event{
		TenantID:     "acme",
		Type:         EventToolSchemaDrift,
		BudgetID:     "b-1",
		ResourceKind: "mcp-tool",
		ResourceID:   "github/create_issue",
		Reason:       "schema_hash_changed",
		Severity:     "warning",
		Title:        "Tool schema drift",
		Summary:      "Schema hash changed for tool",
	}

	// First occurrence allowed, duplicate within window suppressed.
	if !sink.Enqueue(base) {
		t.Fatal("expected first event allowed")
	}
	if sink.Enqueue(base) {
		t.Fatal("expected duplicate event within window suppressed")
	}
	advance(4*time.Minute + 59*time.Second)
	if sink.Enqueue(base) {
		t.Fatal("expected duplicate just before window end suppressed")
	}

	// Distinct key dimensions are not suppressed.
	diffRes := base
	diffRes.ResourceID = "github/list_issues"
	if !sink.Enqueue(diffRes) {
		t.Fatal("expected different resource_id allowed")
	}
	diffTenant := base
	diffTenant.TenantID = "beta"
	if !sink.Enqueue(diffTenant) {
		t.Fatal("expected different tenant allowed")
	}

	// Once window elapses, same key is allowed again.
	advance(1 * time.Second)
	if !sink.Enqueue(base) {
		t.Fatal("expected event allowed again after window elapsed")
	}
	if got := rec.count(); got != 4 {
		t.Fatalf("recorded count = %d, want 4", got)
	}

	// Downstream rejection (false) must not record key as suppressed.
	rec.mu.Lock()
	rec.allow = false
	rec.mu.Unlock()
	dropped := base
	dropped.ResourceID = "tool-drop"
	if sink.Enqueue(dropped) {
		t.Fatal("expected Enqueue false when downstream rejects")
	}
	rec.mu.Lock()
	rec.allow = true
	rec.mu.Unlock()
	if !sink.Enqueue(dropped) {
		t.Fatal("expected retry allowed after downstream recovered")
	}

	// Bounded cache (MaxDedupeKeys = 4096): evicts expired first, then oldest.
	boundedRec := &recordingEventSink{allow: true}
	bounded := NewDeduplicatingSink(boundedRec, 5*time.Minute, clock)
	for i := 0; i < MaxDedupeKeys; i++ {
		ev := base
		ev.ResourceID = fmt.Sprintf("res-%d", i)
		if !bounded.Enqueue(ev) {
			t.Fatalf("key %d rejected unexpectedly", i)
		}
	}
	if bounded.Len() != MaxDedupeKeys {
		t.Fatalf("Len = %d, want %d", bounded.Len(), MaxDedupeKeys)
	}
	// Inserting key #4096 while all are active evicts oldest (res-0).
	extra := base
	extra.ResourceID = "res-overflow"
	if !bounded.Enqueue(extra) {
		t.Fatal("overflow key rejected")
	}
	if bounded.Len() != MaxDedupeKeys {
		t.Fatalf("Len after overflow = %d, want %d", bounded.Len(), MaxDedupeKeys)
	}
	res0 := base
	res0.ResourceID = "res-0"
	if !bounded.Enqueue(res0) {
		t.Fatal("expected evicted oldest res-0 to be re-admitted")
	}

	// Expired eviction precedes unexpired eviction.
	bounded2 := NewDeduplicatingSink(&recordingEventSink{allow: true}, 5*time.Minute, clock)
	for i := 0; i < 100; i++ {
		ev := base
		ev.ResourceID = fmt.Sprintf("exp-%d", i)
		if !bounded2.Enqueue(ev) {
			t.Fatalf("exp-%d failed", i)
		}
	}
	advance(4 * time.Minute)
	for i := 100; i < MaxDedupeKeys; i++ {
		ev := base
		ev.ResourceID = fmt.Sprintf("fresh-%d", i)
		if !bounded2.Enqueue(ev) {
			t.Fatalf("fresh-%d failed", i)
		}
	}
	advance(1 * time.Minute) // exp-0..99 are now expired, fresh-100..4095 have 4m left
	freshTrigger := base
	freshTrigger.ResourceID = "fresh-trigger"
	if !bounded2.Enqueue(freshTrigger) {
		t.Fatal("fresh-trigger failed")
	}
	// fresh-100 must NOT have been evicted because expired entries were purged first.
	fresh100 := base
	fresh100.ResourceID = "fresh-100"
	if bounded2.Enqueue(fresh100) {
		t.Fatal("expected fresh-100 to remain deduplicated after expired entries purged")
	}

	// 16-goroutine concurrency race on identical key: exactly 1 forwarded.
	raceRec := &recordingEventSink{allow: true}
	raceSink := NewDeduplicatingSink(raceRec, 5*time.Minute, clock)
	const workers = 16
	var ready sync.WaitGroup
	ready.Add(workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var admitted atomic.Int64
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ready.Done()
			<-start
			if raceSink.Enqueue(base) {
				admitted.Add(1)
			}
		}()
	}
	ready.Wait()
	close(start)
	wg.Wait()
	if admitted.Load() != 1 || raceRec.count() != 1 {
		t.Fatalf("concurrent dedup race: admitted=%d recorded=%d, want 1 and 1", admitted.Load(), raceRec.count())
	}

	// Verify Dispatcher satisfies EventSink and works behind DeduplicatingSink without sleep.
	delivered := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		delivered <- r.Header.Get("X-Aiplex-Event")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	disp := NewDispatcher(func(context.Context, string) ([]WebhookSpec, error) {
		return []WebhookSpec{{
			ID:      "gov-hook",
			Enabled: true,
			Format:  FormatGeneric,
			URL:     srv.URL,
			Events:  []string{EventToolSchemaDrift},
		}}, nil
	}, nil, true)
	defer disp.Close()

	var asSink EventSink = NewDeduplicatingSink(disp, 5*time.Minute, clock)
	if !asSink.Enqueue(base) {
		t.Fatal("expected DeduplicatingSink -> Dispatcher enqueue true")
	}
	if asSink.Enqueue(base) {
		t.Fatal("expected duplicate DeduplicatingSink -> Dispatcher enqueue false")
	}
	select {
	case gotEv := <-delivered:
		if gotEv != EventToolSchemaDrift {
			t.Fatalf("delivered event = %q, want %q", gotEv, EventToolSchemaDrift)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for async dispatcher delivery")
	}
}
