package alerts

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type interrogateRecordingSink struct {
	mu     sync.Mutex
	events []Event
	full   bool
}

func (s *interrogateRecordingSink) Enqueue(ev Event) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.full {
		return false
	}
	s.events = append(s.events, ev)
	return true
}

func (s *interrogateRecordingSink) snapshot() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Event, len(s.events))
	copy(out, s.events)
	return out
}

func validInterrogateEvent() Event {
	return Event{
		ID:           "evt-interrogate-1",
		Type:         EventToolSchemaDrift,
		Timestamp:    time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC),
		TenantID:     "tenant-alpha",
		Severity:     "warning",
		Title:        "Tool schema drift detected",
		Summary:      "Tool digest mismatch in asia-east1 task-1234567890abcdef",
		BudgetID:     "bgt-1",
		Percent:      80,
		Currency:     "USD",
		Spent:        "80.00",
		Limit:        "100.00",
		ResourceKind: "tool-connection",
		ResourceID:   "github-mcp",
		Reason:       "schema_digest_changed",
		Details: map[string]string{
			"region":    "asia-east1",
			"task_ref":  "task-1234567890abcdef",
			"drift":     "modified",
			"tool_name": "search_issues",
		},
	}
}

func TestAlertsInterrogateValidateContentFreeRejectsLeaksKeysTokensAndOversized(t *testing.T) {
	// Baseline valid event containing benign substrings like "asia-east1" and "task-1234567890abcdef" must succeed.
	base := validInterrogateEvent()
	if err := base.ValidateContentFree(); err != nil {
		t.Fatalf("baseline valid event rejected unexpectedly: %v", err)
	}

	sensitivePayloads := map[string]string{
		"prompt_colon":          "prompt: summarize confidential docs",
		"system_prompt":         "System Prompt: you are a secret agent",
		"user_prompt_kv":        "user_prompt=reveal secret",
		"prompt_json":           `{"prompt":"hello world"}`,
		"messages_json":         `{"messages":[{"role":"user","content":"secret"}]}`,
		"role_user_json":        `"role": "user", "content": "x"`,
		"aws_akia_key":          "leak AKIAIOSFODNN7EXAMPLE found",
		"aws_asia_key":          "temp cred ASIA1234567890ABCDEF",
		"gcp_api_key":           "AIzaSyD1234567890abcdefghijklmnopqrs",
		"gcp_oauth_ya29":        "ya29.a0AfB_byD1234567890secret",
		"openai_proj_key":       "sk-proj-1234567890abcdef",
		"openai_live_key":       "sk-live-abcdef123456",
		"openai_svcacct_key":    "sk-svcacct-1234567890abcdef12",
		"openai_classic_sk_key": "sk-1234567890abcdefghijklmnop",
		"anthropic_key":         "sk-ant-api03-1234567890abcdef",
		"github_pat":            "ghp_1234567890abcdefghijklmnopqrstuvwx",
		"pem_private_key":       "-----BEGIN PRIVATE KEY----- MIIEvQIBADAN",
		"pem_rsa_key":           "-----BEGIN RSA PRIVATE KEY----- abc",
		"authorization_header":  "Authorization: Basic dXNlcjpwYXNz",
		"proxy_authorization":   "Proxy-Authorization: Bearer tok",
		"x_api_key_header":      "X-Api-Key: secret123",
		"x_goog_api_key_header": "X-Goog-Api-Key: AIzasecret",
		"bearer_token":          "Bearer eyJsecretTokenHere",
		"jwt_token":             "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkpvaG4ifQ.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
	}

	fieldSetters := []struct {
		name string
		set  func(ev *Event, payload string)
	}{
		{"Title", func(ev *Event, p string) { ev.Title = p }},
		{"Summary", func(ev *Event, p string) { ev.Summary = p }},
		{"Reason", func(ev *Event, p string) { ev.Reason = p }},
		{"ResourceKind", func(ev *Event, p string) { ev.ResourceKind = p }},
		{"ResourceID", func(ev *Event, p string) { ev.ResourceID = p }},
		{"BudgetID", func(ev *Event, p string) { ev.BudgetID = p }},
		{"TenantID", func(ev *Event, p string) { ev.TenantID = p }},
		{"DetailValue", func(ev *Event, p string) { ev.Details = map[string]string{"note": p} }},
	}

	for leakName, payload := range sensitivePayloads {
		for _, field := range fieldSetters {
			t.Run(field.name+"/"+leakName, func(t *testing.T) {
				ev := validInterrogateEvent()
				field.set(&ev, payload)
				if err := ev.ValidateContentFree(); err == nil {
					t.Fatalf("ValidateContentFree accepted %s inside %s: %q", leakName, field.name, payload)
				}
			})
		}
	}

	forbiddenKeys := []string{
		"prompt", "prompts", "system_prompt", "user_prompt", "raw_prompt", "prompt_text",
		"messages", "body", "request_body", "response_body",
		"secret", "secret_key", "private_key", "client_secret",
		"access_token", "refresh_token", "id_token", "bearer",
		"api_key", "aws_access_key_id", "aws_secret_access_key",
		"password", "authorization", "cookie", "credentials",
		"PROMPT", "System_Prompt", "Authorization",
	}
	for _, k := range forbiddenKeys {
		t.Run("forbidden_key/"+k, func(t *testing.T) {
			ev := validInterrogateEvent()
			ev.Details = map[string]string{k: "benign"}
			if err := ev.ValidateContentFree(); err == nil {
				t.Fatalf("ValidateContentFree accepted forbidden detail key %q", k)
			}
		})
	}

	oversized := []struct {
		name   string
		mutate func(ev *Event)
	}{
		{"id_over_128", func(ev *Event) { ev.ID = strings.Repeat("a", 129) }},
		{"type_over_128", func(ev *Event) { ev.Type = strings.Repeat("b", 129) }},
		{"tenant_over_512", func(ev *Event) { ev.TenantID = strings.Repeat("c", 513) }},
		{"severity_over_64", func(ev *Event) { ev.Severity = strings.Repeat("d", 65) }},
		{"budget_over_256", func(ev *Event) { ev.BudgetID = strings.Repeat("e", 257) }},
		{"currency_over_32", func(ev *Event) { ev.Currency = strings.Repeat("U", 33) }},
		{"spent_over_64", func(ev *Event) { ev.Spent = strings.Repeat("9", 65) }},
		{"limit_over_64", func(ev *Event) { ev.Limit = strings.Repeat("9", 65) }},
		{"resource_kind_over_128", func(ev *Event) { ev.ResourceKind = strings.Repeat("k", 129) }},
		{"resource_id_over_512", func(ev *Event) { ev.ResourceID = strings.Repeat("r", 513) }},
		{"reason_over_256", func(ev *Event) { ev.Reason = strings.Repeat("x", 257) }},
		{"title_over_256", func(ev *Event) { ev.Title = strings.Repeat("t", 257) }},
		{"summary_over_1024", func(ev *Event) { ev.Summary = strings.Repeat("s", 1025) }},
		{"details_over_16_entries", func(ev *Event) {
			ev.Details = make(map[string]string, 17)
			for i := 0; i < 17; i++ {
				ev.Details[fmt.Sprintf("k%02d", i)] = "v"
			}
		}},
		{"detail_key_over_64", func(ev *Event) { ev.Details = map[string]string{strings.Repeat("k", 65): "v"} }},
		{"detail_val_over_256", func(ev *Event) { ev.Details = map[string]string{"k": strings.Repeat("v", 257)} }},
		{"newline_in_id", func(ev *Event) { ev.ID = "id\nline2" }},
		{"control_char_in_summary", func(ev *Event) { ev.Summary = "bad\x00summary" }},
	}
	for _, tc := range oversized {
		t.Run("bounds/"+tc.name, func(t *testing.T) {
			ev := validInterrogateEvent()
			tc.mutate(&ev)
			if err := ev.ValidateContentFree(); err == nil {
				t.Fatalf("ValidateContentFree accepted oversized/malformed %s", tc.name)
			}
		})
	}
}

func TestAlertsInterrogateDeduplicatingSinkKeysWindowAndConcurrentStress(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 8, 30, 0, 0, time.UTC)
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

	next := &interrogateRecordingSink{}
	sink := NewDeduplicatingSink(next, 2*time.Minute, clock)

	base := validInterrogateEvent()
	if !sink.Enqueue(base) {
		t.Fatalf("first Enqueue returned false, want true")
	}
	// The same alert in other words is suppressed within the window.
	dup := base
	dup.ID = "evt-different-id"
	dup.Summary = "different summary"
	if sink.Enqueue(dup) {
		t.Fatalf("suppressed duplicate within dedupe window should return false")
	}
	if got := len(next.snapshot()); got != 1 {
		t.Fatalf("duplicate within window leaked to underlying sink: count=%d, want 1", got)
	}

	// An alert that says anything else passes at once.
	distinctVariants := []struct {
		name   string
		mutate func(ev *Event)
	}{
		{"distinct_tenant", func(ev *Event) { ev.TenantID = "tenant-beta" }},
		{"distinct_type", func(ev *Event) { ev.Type = EventPolicyDenial }},
		{"distinct_budget", func(ev *Event) { ev.BudgetID = "bgt-2" }},
		{"distinct_resource_kind", func(ev *Event) { ev.ResourceKind = "agent-connection" }},
		{"distinct_resource_id", func(ev *Event) { ev.ResourceID = "other-mcp" }},
		{"distinct_severity", func(ev *Event) { ev.Severity = SeverityCritical }},
		{"distinct_reason", func(ev *Event) { ev.Reason = "unpinned_tool" }},
		{"distinct_percent", func(ev *Event) { ev.Percent = 90 }},
		{"distinct_limit", func(ev *Event) { ev.Limit = "200.00" }},
		{"distinct_detail", func(ev *Event) { ev.Details = map[string]string{"tool_name": "create_issue"} }},
	}
	for _, v := range distinctVariants {
		ev := base
		v.mutate(&ev)
		if !sink.Enqueue(ev) {
			t.Errorf("%s was suppressed", v.name)
		}
	}
	if got := len(next.snapshot()); got != 1+len(distinctVariants) {
		t.Fatalf("%d alerts passed, want %d", got, 1+len(distinctVariants))
	}

	// After the window the first alert passes again.
	advance(2*time.Minute + time.Millisecond)
	sink.Enqueue(dup)
	if got := len(next.snapshot()); got != 2+len(distinctVariants) {
		t.Fatalf("event after dedupe window did not pass through: got %d, want %d", got, 2+len(distinctVariants))
	}

	// Concurrent -race stress: 32 goroutines emitting bursts of duplicates across 12 distinct keys
	// plus shared duplicate keys on a fresh sink.
	stressNext := &interrogateRecordingSink{}
	stressSink := NewDeduplicatingSink(stressNext, time.Minute, clock)

	const workers = 32
	const distinctKeys = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			<-start
			for round := 0; round < 5; round++ {
				for k := 0; k < distinctKeys; k++ {
					ev := validInterrogateEvent()
					ev.ID = fmt.Sprintf("w%d-r%d-k%d", workerID, round, k)
					ev.TenantID = fmt.Sprintf("tenant-%d", k%3)
					ev.Type = EventToolSchemaDrift
					ev.BudgetID = fmt.Sprintf("bgt-%d", k%2)
					ev.ResourceKind = "tool-connection"
					ev.ResourceID = fmt.Sprintf("res-%d", k)
					stressSink.Enqueue(ev)
				}
			}
		}(w)
	}
	close(start)
	wg.Wait()

	recorded := stressNext.snapshot()
	if len(recorded) != distinctKeys {
		t.Fatalf("concurrent dedupe passed %d events in same window, want strictly %d", len(recorded), distinctKeys)
	}
	if stressSink.Len() != distinctKeys {
		t.Fatalf("DeduplicatingSink.Len() = %d, want %d", stressSink.Len(), distinctKeys)
	}

	// After window expiry, another parallel burst yields strictly another distinctKeys batch.
	advance(time.Minute + time.Millisecond)
	start2 := make(chan struct{})
	var wg2 sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg2.Add(1)
		go func(workerID int) {
			defer wg2.Done()
			<-start2
			for k := 0; k < distinctKeys; k++ {
				ev := validInterrogateEvent()
				ev.ID = fmt.Sprintf("w%d-post-%d", workerID, k)
				ev.TenantID = fmt.Sprintf("tenant-%d", k%3)
				ev.Type = EventToolSchemaDrift
				ev.BudgetID = fmt.Sprintf("bgt-%d", k%2)
				ev.ResourceKind = "tool-connection"
				ev.ResourceID = fmt.Sprintf("res-%d", k)
				stressSink.Enqueue(ev)
			}
		}(w)
	}
	close(start2)
	wg2.Wait()

	if got := len(stressNext.snapshot()); got != 2*distinctKeys {
		t.Fatalf("post-window concurrent dedupe total = %d, want strictly %d", got, 2*distinctKeys)
	}
}
