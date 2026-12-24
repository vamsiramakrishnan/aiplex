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

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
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

func TestAlertValidationDetailsDedupAndDispatcherBehavior(t *testing.T) {
	// 1. Validate(devMode=true) rejects non-loopback http URLs and accepts literal loopback.
	for _, badURL := range []string{
		"http://evil.example.com/hook",
		"http://10.0.0.5/hook",
		"http://127.0.0.1.evil.com/hook",
		"http://[fe80::1%eth0]/hook",
	} {
		wh := WebhookSpec{ID: "wh", URL: badURL, Events: []string{EventPolicyDenial}}
		if err := wh.Validate(true); err == nil {
			t.Errorf("Validate(true) accepted non-loopback http URL %q", badURL)
		}
	}
	for _, goodURL := range []string{
		"http://127.0.0.1:8080/hook",
		"http://localhost:8080/hook",
		"http://[::1]:8080/hook",
		"https://hooks.example.com/hook",
	} {
		wh := WebhookSpec{ID: "wh", URL: goodURL, Events: []string{EventPolicyDenial}}
		if err := wh.Validate(true); err != nil {
			t.Errorf("Validate(true) rejected valid URL %q: %v", goodURL, err)
		}
	}

	// 2. FormatPayload renders ev.Details in Slack & PagerDuty and omits empty budget_id on non-budget alerts.
	nonBudgetEv := Event{
		ID:           "alrt_drift_1",
		Type:         EventToolSchemaDrift,
		Timestamp:    time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		TenantID:     "acme",
		Severity:     "warning",
		Title:        "Tool schema drift",
		Summary:      "Tool schema changed",
		ResourceKind: "mcp-connection",
		ResourceID:   "github",
		Reason:       "schema_hash_changed",
		Details: map[string]string{
			"tool_name": "create_issue",
			"old_hash":  "aaa",
		},
	}
	slackBytes, err := FormatPayload(FormatSlack, nonBudgetEv)
	if err != nil {
		t.Fatal(err)
	}
	slackStr := string(slackBytes)
	if !strings.Contains(slackStr, "tool_name") || !strings.Contains(slackStr, "create_issue") || !strings.Contains(slackStr, "old_hash") {
		t.Fatalf("Slack payload omitted ev.Details: %s", slackStr)
	}
	if strings.Contains(slackStr, "*Budget:*") {
		t.Fatalf("Slack payload should omit empty budget_id on non-budget event: %s", slackStr)
	}

	pdBytes, err := FormatPayload(FormatPagerDuty, nonBudgetEv)
	if err != nil {
		t.Fatal(err)
	}
	var pdMap map[string]any
	if err := json.Unmarshal(pdBytes, &pdMap); err != nil {
		t.Fatal(err)
	}
	if pdMap["dedup_key"] != "aiplex:acme:tool.schema_drift::mcp-connection:github:create_issue" {
		t.Fatalf("PagerDuty dedup_key = %v, expected tool_name suffix", pdMap["dedup_key"])
	}
	payloadMap := pdMap["payload"].(map[string]any)
	detailsMap := payloadMap["custom_details"].(map[string]any)
	if _, hasBudgetID := detailsMap["budget_id"]; hasBudgetID {
		t.Fatalf("PagerDuty custom_details should omit empty budget_id: %+v", detailsMap)
	}
	renderedDetails, _ := detailsMap["details"].(map[string]any)
	if renderedDetails == nil || renderedDetails["tool_name"] != "create_issue" || renderedDetails["old_hash"] != "aaa" {
		t.Fatalf("PagerDuty custom_details missing ev.Details: %+v", detailsMap)
	}

	// 3. DeduplicatingSink distinguishes EventToolSchemaDrift by details["tool_name"].
	rec := &recordingEventSink{allow: true}
	dedup := NewDeduplicatingSink(rec, 5*time.Minute, func() time.Time {
		return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	})
	if !dedup.Enqueue(nonBudgetEv) {
		t.Fatal("first schema drift event should be enqueued")
	}
	if dedup.Enqueue(nonBudgetEv) {
		t.Fatal("duplicate tool_name schema drift should be suppressed")
	}
	secondTool := nonBudgetEv
	secondTool.Details = map[string]string{"tool_name": "delete_issue"}
	if !dedup.Enqueue(secondTool) {
		t.Fatal("different tool_name on same resource should not be suppressed")
	}
	if rec.count() != 2 {
		t.Fatalf("recorded count = %d, want 2", rec.count())
	}

	// 4. Dispatcher isolates per-webhook timeouts, reuses per-origin client pool, and waits on Close().
	var slowEntered atomic.Bool
	unblockSlow := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slowEntered.Store(true)
		select {
		case <-r.Context().Done():
		case <-unblockSlow:
		}
	}))
	defer slowSrv.Close()
	defer close(unblockSlow)

	fastHits := make(chan struct{}, 2)
	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		fastHits <- struct{}{}
	}))
	defer fastSrv.Close()

	disp := NewDispatcher(func(context.Context, string) ([]WebhookSpec, error) {
		return []WebhookSpec{
			{ID: "slow", Enabled: true, Format: FormatGeneric, URL: slowSrv.URL, Events: []string{EventPolicyDenial}, TimeoutMS: 500},
			{ID: "fast", Enabled: true, Format: FormatGeneric, URL: fastSrv.URL, Events: []string{EventPolicyDenial}, TimeoutMS: 5000},
		}, nil
	}, nil, true)

	if !disp.Enqueue(Event{
		ID:           "alrt_timeout_iso",
		Type:         EventPolicyDenial,
		TenantID:     "acme",
		Severity:     "warning",
		Title:        "Denied",
		Summary:      "Denied",
		ResourceKind: "model",
		ResourceID:   "gpt-4o",
	}) {
		t.Fatal("failed to enqueue event")
	}
	select {
	case <-fastHits:
	case <-time.After(5 * time.Second):
		t.Fatal("fast webhook starved by slow webhook timeout")
	}
	wait.Until(t, 5*time.Second, "the request to the slow webhook", slowEntered.Load)
	// Repeat delivery to same origin verifies client cache hit.
	if _, err := disp.Deliver(context.Background(), WebhookSpec{ID: "fast", Enabled: true, Format: FormatGeneric, URL: fastSrv.URL, Events: []string{EventPolicyDenial}}, Event{
		ID: "alrt_sync_1", Type: EventPolicyDenial, TenantID: "acme", Severity: "warning", Title: "Denied", Summary: "Denied",
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-fastHits:
	case <-time.After(2 * time.Second):
		t.Fatal("expected cached delivery hit")
	}
	disp.clientsMu.Lock()
	cachedCount := len(disp.clients)
	disp.clientsMu.Unlock()
	if cachedCount != 2 {
		t.Fatalf("expected 2 cached origin clients, got %d", cachedCount)
	}
	disp.Close()
	disp.mu.Lock()
	left := len(disp.lanes)
	disp.mu.Unlock()
	if left != 0 {
		t.Fatalf("Close returned with %d lanes still working", left)
	}
}

func TestAlertUnknownExposureFormattingValidationAndDedup(t *testing.T) {
	ev := Event{
		ID:           "alrt_unknown_exp_1",
		Type:         EventUnknownExposure,
		Timestamp:    time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
		TenantID:     "acme",
		Severity:     "warning",
		Title:        "Unknown quota exposure exceeds threshold",
		Summary:      "2 unknown quota attempts exceed threshold 1h0m0s (oldest: 2h0m0s)",
		ResourceKind: "quota",
		ResourceID:   "unknown-exposure",
		Reason:       "oldest_age=2h0m0s threshold=1h0m0s attempts=2",
		Details: map[string]string{
			"attempts":          "2",
			"oldest_age":        "2h0m0s",
			"threshold":         "1h0m0s",
			"exposure_complete": "false",
			"exposure":          "usd: unknown",
		},
	}
	if err := ev.ValidateContentFree(); err != nil {
		t.Fatalf("ValidateContentFree failed: %v", err)
	}
	wh := WebhookSpec{ID: "ops", Enabled: true, Format: FormatSlack, URL: "https://hooks.example.com/1", Events: []string{EventUnknownExposure}}
	if !wh.Subscribes(EventUnknownExposure, "") {
		t.Fatal("webhook should subscribe to EventUnknownExposure")
	}
	slackBody, err := FormatPayload(FormatSlack, ev)
	if err != nil {
		t.Fatalf("FormatPayload Slack failed: %v", err)
	}
	slackText := string(slackBody)
	if !strings.Contains(slackText, "quota.unknown_exposure") || !strings.Contains(slackText, "usd: unknown") || strings.Contains(slackText, "*Budget:*") {
		t.Fatalf("unexpected Slack payload: %s", slackText)
	}
	pdBody, err := FormatPayload(FormatPagerDuty, ev)
	if err != nil {
		t.Fatalf("FormatPayload PagerDuty failed: %v", err)
	}
	var pdMap map[string]any
	if err := json.Unmarshal(pdBody, &pdMap); err != nil {
		t.Fatal(err)
	}
	if pdMap["dedup_key"] != "aiplex:acme:quota.unknown_exposure::quota:unknown-exposure" {
		t.Fatalf("unexpected PagerDuty dedup_key: %v", pdMap["dedup_key"])
	}
	payload := pdMap["payload"].(map[string]any)
	custom := payload["custom_details"].(map[string]any)
	if _, hasBudget := custom["budget_id"]; hasBudget {
		t.Fatalf("unexpected empty budget_id in custom_details: %v", custom)
	}
	details, _ := custom["details"].(map[string]any)
	if details == nil || details["attempts"] != "2" || details["exposure"] != "usd: unknown" {
		t.Fatalf("missing exposure details in custom_details: %v", custom)
	}

	rec := &recordingEventSink{allow: true}
	dedup := NewDeduplicatingSink(rec, time.Minute)
	if !dedup.Enqueue(ev) {
		t.Fatal("first unknown-exposure enqueue failed")
	}
	if dedup.Enqueue(ev) {
		t.Fatal("expected duplicate unknown-exposure enqueue to be suppressed")
	}
	if rec.count() != 1 {
		t.Fatalf("expected deduplication to suppress repeat within window, got %d", rec.count())
	}
}

func TestApprovalEventTypesWebhookValidation(t *testing.T) {
	all := AllEventTypes()
	if !slices.Contains(all, EventApprovalRequired) || !slices.Contains(all, EventApprovalDecided) {
		t.Fatalf("AllEventTypes missing approval events: %v", all)
	}
	wh := WebhookSpec{
		ID:      "approval-hooks",
		Enabled: true,
		Format:  FormatGeneric,
		URL:     "https://hooks.example.com/approvals",
		Events:  []string{EventApprovalRequired, EventApprovalDecided},
	}
	if err := wh.Validate(false); err != nil {
		t.Fatalf("expected approval webhook spec valid: %v", err)
	}
	if !wh.Subscribes(EventApprovalRequired, "") || !wh.Subscribes(EventApprovalDecided, "") {
		t.Fatalf("expected webhook to subscribe to both approval events")
	}

	ev := Event{
		ID:           "alrt_elev_1",
		Type:         EventApprovalRequired,
		Timestamp:    time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC),
		TenantID:     "acme",
		Severity:     "warning",
		Title:        "Elevation approval required",
		Summary:      "Tool execution requires approval",
		ResourceKind: "elevation-request",
		ResourceID:   "elev_0123456789abcdef01234567",
		Reason:       "approval_required",
	}
	if _, err := FormatPayload(FormatGeneric, ev); err != nil {
		t.Fatalf("FormatPayload generic failed for approval.required: %v", err)
	}
	ev.Type = EventApprovalDecided
	ev.Reason = "approved"
	if _, err := FormatPayload(FormatSlack, ev); err != nil {
		t.Fatalf("FormatPayload slack failed for approval.decided: %v", err)
	}
}

func TestWebhookDeliverFailsClosedWhenSigningSecretResolverMissing(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	d := NewDispatcher(nil, nil, true)
	defer d.Close()

	wh := WebhookSpec{
		ID:               "signed-hook",
		Enabled:          true,
		Format:           FormatGeneric,
		URL:              srv.URL + "/hook",
		SigningSecretRef: "projects/demo/secrets/hmac/versions/latest",
		Events:           []string{EventPolicyDenial},
	}
	ev := Event{
		ID:           "alrt_hmac_1",
		Type:         EventPolicyDenial,
		Timestamp:    time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC),
		TenantID:     "acme",
		Severity:     "warning",
		Title:        "Policy denied",
		Summary:      "Denied request",
		ResourceKind: "model",
		ResourceID:   "gpt-4o",
	}
	res, err := d.Deliver(context.Background(), wh, ev)
	if err == nil || res.Delivered {
		t.Fatalf("expected Deliver to fail closed without secret resolver, got res=%+v err=%v", res, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests when signing secret cannot be resolved, got %d", hits.Load())
	}
}

func TestBudgetTopUpEventTypesAndValidEventType(t *testing.T) {
	all := AllEventTypes()
	if !slices.Contains(all, EventBudgetTopUpRequested) || !slices.Contains(all, EventBudgetTopUpDecided) {
		t.Fatalf("AllEventTypes missing budget top-up events: %v", all)
	}
	for _, evType := range all {
		if !ValidEventType(evType) {
			t.Errorf("ValidEventType(%q) = false, want true", evType)
		}
	}
	if ValidEventType(EventTest) || ValidEventType("") || ValidEventType("budget.topup.unknown") {
		t.Fatal("ValidEventType accepted non-subscribable or unknown event type")
	}

	wh := WebhookSpec{
		ID:      "finops-topups",
		Enabled: true,
		Format:  FormatGeneric,
		URL:     "https://hooks.example.com/topups",
		Events:  []string{EventBudgetTopUpRequested, EventBudgetTopUpDecided},
	}
	if err := wh.Validate(false); err != nil {
		t.Fatalf("expected budget top-up webhook spec valid: %v", err)
	}
	if !wh.Subscribes(EventBudgetTopUpRequested, "team-eng") || !wh.Subscribes(EventBudgetTopUpDecided, "team-eng") {
		t.Fatal("expected webhook to subscribe to budget top-up events")
	}

	ev := Event{
		ID:           "alrt_topup_1",
		Type:         EventBudgetTopUpRequested,
		Timestamp:    time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC),
		TenantID:     "acme",
		Severity:     "info",
		Title:        "Budget top-up requested",
		Summary:      "Principal requested $50.00 top-up for team-eng",
		BudgetID:     "team-eng",
		Currency:     "USD",
		Limit:        "50.00",
		ResourceKind: "budget-topup-request",
		ResourceID:   "tur_0123456789abcdef01234567",
		Reason:       "requested",
	}
	if _, err := FormatPayload(FormatGeneric, ev); err != nil {
		t.Fatalf("FormatPayload generic failed: %v", err)
	}
	ev.Type = EventBudgetTopUpDecided
	ev.Reason = "approved"
	if _, err := FormatPayload(FormatSlack, ev); err != nil {
		t.Fatalf("FormatPayload slack failed: %v", err)
	}
	if _, err := FormatPayload(FormatPagerDuty, ev); err != nil {
		t.Fatalf("FormatPayload pagerduty failed: %v", err)
	}
}
