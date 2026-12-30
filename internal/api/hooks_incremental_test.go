package api

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const incrementalPolicy = `{"id":"inc","scope":{"kind":"tenant"},"streaming":"incremental","hold_back_bytes":256,"hooks":[
 {"id":"r","type":"redact","phases":["response"],"redact":{"rules":[{"id":"secret","pattern":"SECRET-[0-9]{6}","action":"deny"}]}}]}`

// chatSSE is an OpenAI Chat stream with one delta per text.
func chatSSE(texts ...string) string {
	var b strings.Builder
	for _, text := range texts {
		b.WriteString(`data: {"id":"c1","object":"chat.completion.chunk","model":"chat-model","choices":[{"index":0,"delta":{"content":"` + text + `"}}]}` + "\n\n")
	}
	b.WriteString(`data: {"id":"c1","object":"chat.completion.chunk","model":"chat-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n")
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

func TestModelHooksIncrementalStreaming(t *testing.T) {
	f := newAPFixture(t)
	var mu sync.Mutex
	var answer, mediaType string
	// The upstream sends one SSE event per write, as a provider does.
	f.upstream.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		defer mu.Unlock()
		f.mu.Lock()
		f.calls = append(f.calls, upstreamCall{Path: r.URL.Path})
		f.mu.Unlock()
		w.Header().Set("Content-Type", mediaType)
		for _, event := range strings.SplitAfter(answer, "\n\n") {
			_, _ = io.WriteString(w, event)
			w.(http.Flusher).Flush()
		}
	})
	records := attachLedger(t, f.h)
	putHookPolicy(t, f.store, incrementalPolicy)

	seen := map[string]bool{}
	// send makes one call and returns the answer and its ledger record.
	send := func(path, body, media, reply string) (int, string, usageledger.Record) {
		t.Helper()
		mu.Lock()
		answer, mediaType = reply, media
		mu.Unlock()
		w := f.do("POST", path, body)
		for _, r := range records() {
			if !seen[r.ID] {
				seen[r.ID] = true
				return w.Code, w.Body.String(), r
			}
		}
		t.Fatalf("no ledger record: %d %s", w.Code, w.Body.String())
		return 0, "", usageledger.Record{}
	}
	const chat = "/ap/ide/v1/chat/completions"
	const streamed = `{"model":"chat-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	filler := make([]string, 40)
	for i := range filler {
		filler[i] = strings.Repeat("a", 60)
	}
	long := func(tail ...string) string { return chatSSE(append(append([]string(nil), filler...), tail...)...) }

	clean := long("done")
	code, body, record := send(chat, streamed, "text/event-stream", clean)
	if code != 200 || body != clean {
		t.Fatalf("clean stream: %d, %d of %d bytes", code, len(body), len(clean))
	}
	if record.Hooks == nil || record.Hooks.Decision != usageledger.HookAllow || len(record.Hooks.Results) != 1 {
		t.Fatalf("clean stream record: %+v", record.Hooks)
	}

	code, body, record = send(chat, streamed, "text/event-stream", long("SECRET-", "123456", strings.Repeat("z", 600)))
	if code != 200 || !strings.Contains(body, strings.Repeat("a", 60)) || !strings.Contains(body, "hook_denied") || strings.Contains(body, "SECRET") || strings.Contains(body, "zzz") || strings.Contains(body, "[DONE]") {
		t.Fatalf("late deny: %d %s", code, body)
	}
	if record.Hooks == nil || len(record.Hooks.Results) != 1 || record.Hooks.Results[0].Decision != usageledger.HookDeny || !hasRuleID(record.Hooks.Results[0], usageledger.HookRulePartialDelivery) {
		t.Fatalf("late deny record: %+v", record.Hooks)
	}
	if record.Hooks.Withheld() || usageledger.ExchangeFacts(record).Delivery == "withheld" {
		t.Fatalf("a partly delivered answer was recorded as withheld: %+v", record.Hooks)
	}

	code, body, record = send(chat, streamed, "text/event-stream", chatSSE("SECRET-123456"))
	if code != 403 || strings.Contains(body, "SECRET") || !strings.Contains(body, "hook_denied") {
		t.Fatalf("early deny: %d %s", code, body)
	}
	if record.Hooks == nil || !record.Hooks.Withheld() {
		t.Fatalf("early deny record: %+v", record.Hooks)
	}

	// A provider that answers a streamed request without SSE is inspected whole.
	unary := func(text string) string {
		return `{"id":"c1","object":"chat.completion","model":"chat-model","choices":[{"index":0,"message":{"role":"assistant","content":"` + text + `"},"finish_reason":"stop"}]}`
	}
	const plain = `{"model":"chat-model","messages":[{"role":"user","content":"hi"}]}`
	if code, body, _ = send(chat, plain, "application/json", unary("fine")); code != 200 || body != unary("fine") {
		t.Fatalf("non-streamed: %d %s", code, body)
	}
	code, body, record = send(chat, plain, "application/json", unary("SECRET-123456"))
	if code != 403 || strings.Contains(body, "SECRET") || record.Hooks == nil || !record.Hooks.Withheld() {
		t.Fatalf("non-streamed deny: %d %s %+v", code, body, record.Hooks)
	}

	// Streams that cannot be inspected as they arrive are refused before dispatch.
	calls := len(f.upstreamCalls())
	code, body, record = send("/ap/ide/v1beta/models/gemini-pro:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, "text/event-stream", "")
	if code != 403 || len(f.upstreamCalls()) != calls {
		t.Fatalf("gemini stream: %d %s, %d upstream calls", code, body, len(f.upstreamCalls())-calls)
	}
	// Another policy loosens nothing by adding a hook that can fail open: its
	// own streaming setting is weaker, so the merged one stays incremental.
	putHookPolicy(t, f.store, `{"id":"side","scope":{"kind":"tenant"},"streaming":"passthrough_uninspected","hooks":[
	 {"id":"h","type":"http","phases":["response"],"on_uninspectable":"allow","http":{"endpoint":"`+f.upstream.URL+`/hook","fail_open":true}}]}`)
	code, body, record = send(chat, streamed, "text/event-stream", clean)
	if code != 403 || len(f.upstreamCalls()) != calls || record.Hooks == nil || !hasRuleID(record.Hooks.Results[0], "streaming_unsupported") {
		t.Fatalf("http hook: %d %s, %d upstream calls, %+v", code, body, len(f.upstreamCalls())-calls, record.Hooks)
	}
}

func hasRuleID(result usageledger.HookResult, id string) bool {
	for _, rule := range result.Rules {
		if rule.ID == id {
			return true
		}
	}
	return false
}
