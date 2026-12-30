package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// shadowPolicySpec would deny, mask and fail if it were enforced.
const shadowPolicySpec = `{"id":"trial","mode":"shadow","scope":{"kind":"tenant"},"non_text":"deny","hooks":[
 {"id":"deny","type":"redact","phases":["request","response"],"redact":{"rules":[{"id":"private_key","builtin":"private_key","action":"deny"}]}},
 {"id":"mask","type":"redact","phases":["request","response"],"redact":{"rules":[{"id":"email","builtin":"email","action":"mask"}]}},
 {"id":"side","type":"http","phases":["request"],"timeout_ms":500,"http":{"endpoint":"http://127.0.0.1:1/x"}}]}`

// shadowModelRun is what the upstream received and what the caller got.
type shadowModelRun struct {
	upstream string
	status   int
	body     string
}

// requestShadowResults returns the request-phase results of a record by hook
// id, each as its rules joined, and fails on anything that reads as enforced.
func requestShadowResults(t *testing.T, r usageledger.Record) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, result := range r.Hooks.Results {
		if result.Phase != hooks.PhaseRequest || !result.Shadow {
			continue
		}
		if result.Decision != usageledger.HookAllow && result.Decision != usageledger.HookSkipped || result.FailOpenUsed {
			t.Fatalf("shadow result reads as a decision: %+v", result)
		}
		var rules []string
		for _, rule := range result.Rules {
			rules = append(rules, rule.ID)
		}
		out[result.ID] = append(out[result.ID], strings.Join(rules, ","))
	}
	return out
}

func TestShadowPolicyNeverChangesModelRequests(t *testing.T) {
	probe := newLeakProbe(t)
	var mu sync.Mutex
	var upstreamBody string
	f := quotaHostModelNew(t, false, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		upstreamBody = string(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, quotaHostModelTerminal)
	}, nil)
	f.handler.Quota = nil
	records := attachLedger(t, f.handler)

	text := strings.Replace(quotaHostModelBody, "hello", "hello "+hookEmail+" "+hookPrivateKey, 1)
	image := strings.Replace(text, `}]}],`, `},{"inlineData":{"mimeType":"image/png","data":"aGk="}}]}],`, 1)
	cases := []struct {
		name, operation, body string
		want                  map[string]string // first rule by hook id
	}{
		{"unary", "generateContent", text, map[string]string{"trial/deny": "would_deny", "trial/mask": "would_transform", "trial/side": "would_error"}},
		{"image part", "generateContent", image, map[string]string{"trial/deny": "would_deny", "trial/mask": "would_deny", "trial/side": "would_deny"}},
		{"streamed", "streamGenerateContent", text, map[string]string{"trial/deny": "would_deny", "trial/mask": "would_transform", "trial/side": "would_error"}},
	}
	send := func(operation, body string) shadowModelRun {
		w := httptest.NewRecorder()
		f.serve(w, f.request(operation, "", body, false), false)
		mu.Lock()
		defer mu.Unlock()
		run := shadowModelRun{upstream: upstreamBody, status: w.Code, body: w.Body.String()}
		upstreamBody = ""
		return run
	}
	var baseline []shadowModelRun
	for _, c := range cases {
		run := send(c.operation, c.body)
		if run.status != 200 || run.upstream == "" {
			t.Fatalf("%s without a policy: %+v", c.name, run)
		}
		baseline = append(baseline, run)
	}
	seen := map[string]bool{}
	for _, r := range records() {
		seen[r.ID] = true
	}

	putHookPolicy(t, f.resources, shadowPolicySpec)
	var bodies []string
	for i, c := range cases {
		run := send(c.operation, c.body)
		if run != baseline[i] {
			t.Fatalf("%s: the shadow policy changed the exchange:\n%+v\n%+v", c.name, run, baseline[i])
		}
		var record *usageledger.Record
		for _, r := range records() {
			if !seen[r.ID] {
				seen[r.ID] = true
				record = &r
			}
		}
		if record == nil || record.Hooks == nil {
			t.Fatalf("%s: no hook record: %+v", c.name, record)
		}
		if record.Hooks.Decision != "" || record.Hooks.FailOpenUsed || record.Hooks.Withheld() || record.ErrorClass != "" {
			t.Fatalf("%s: shadow results counted: %+v class %q", c.name, record.Hooks, record.ErrorClass)
		}
		got := requestShadowResults(t, *record)
		for id, rule := range c.want {
			if len(got[id]) != 1 || strings.Split(got[id][0], ",")[0] != rule {
				t.Fatalf("%s: %s = %v, want %s", c.name, id, got[id], rule)
			}
		}
		// The planted marker is in the answer of no run; keep the check on
		// what AIPlex itself wrote.
		bodies = append(bodies, run.body)
	}
	if metrics := probe.metricText(t); !strings.Contains(metrics, "aiplex.hook.decision=would_deny") {
		t.Fatalf("shadow metrics missing: %s", metrics)
	}
	probe.assertClean(t, records(), bodies...)
}

func TestShadowBesideEnforcingPolicy(t *testing.T) {
	f := quotaHostModelNew(t, false, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, quotaHostModelTerminal)
	}, nil)
	f.handler.Quota = nil
	records := attachLedger(t, f.handler)
	putHookPolicy(t, f.resources, hookPolicySpec)
	putHookPolicy(t, f.resources, shadowPolicySpec)

	body := strings.Replace(quotaHostModelBody, "hello", "key "+hookPrivateKey, 1)
	w := httptest.NewRecorder()
	f.serve(w, f.request("generateContent", "", body, false), false)
	if w.Code != 403 || f.calls.Load() != 0 || !strings.Contains(w.Body.String(), hooks.CodeDenied) {
		t.Fatalf("enforcing deny: %d calls=%d %s", w.Code, f.calls.Load(), w.Body.String())
	}
	got := records()
	if len(got) != 1 || got[0].Hooks == nil || got[0].Hooks.Decision != usageledger.HookDeny || got[0].ErrorClass != "hook_denied" {
		t.Fatalf("record %+v", got)
	}
	if results := requestShadowResults(t, got[0]); len(results) != 3 || len(results["trial/deny"]) != 1 {
		t.Fatalf("shadow results beside a refusal: %v", results)
	}
}

func TestShadowRecordedOnceOnRoutedModel(t *testing.T) {
	const shadow = `{"id":"trial","mode":"shadow","scope":{"kind":"tenant"},"hooks":[{"id":"mask","type":"redact","phases":["request"],"redact":{"rules":[{"id":"email","builtin":"email","action":"mask"}]}}]}`
	const enforced = `{"id":"keys","scope":{"kind":"tenant"},"hooks":[{"id":"k","type":"redact","phases":["request"],"redact":{"rules":[{"id":"private_key","builtin":"private_key","action":"deny"}]}}]}`
	// Without an enforcing hook every attempt takes the first-attempt path;
	// with one, the second attempt reuses the first attempt's policies.
	for _, policies := range [][]string{{shadow}, {shadow, enforced}} {
		f := newRouteFixture(t)
		for _, spec := range policies {
			putHookPolicy(t, f.store, spec)
		}
		f.model(AccessPointModel{Name: "m", Backends: backends("a/m-fault-s503", "b/m-b")})
		w := f.chat(`{"model":"m","messages":[{"role":"user","content":"mail jane@example.com"}]}`)
		ra, rb := f.a.Requests(), f.b.Requests()
		if w.Code != 200 || len(ra) != 1 || len(rb) != 1 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if !strings.Contains(ra[0].Body, "jane@example.com") || !strings.Contains(rb[0].Body, "jane@example.com") {
			t.Fatalf("the shadow mask changed a dispatched body:\n%s\n%s", ra[0].Body, rb[0].Body)
		}
		r := f.records()[0]
		if r.Hooks == nil {
			t.Fatalf("no hook results: %+v", r)
		}
		got := requestShadowResults(t, r)
		if !slices.Equal(got["trial/mask"], []string{"would_transform,email"}) {
			t.Fatalf("policies %d: the shadow hook ran once: %v", len(policies), got)
		}
	}
}

// shadowResponseResults returns the response-phase shadow results of a record
// by hook id, each as its decision and rules joined.
func shadowResponseResults(r usageledger.Record) map[string][]string {
	out := map[string][]string{}
	if r.Hooks == nil {
		return out
	}
	for _, result := range r.Hooks.Results {
		if result.Phase != hooks.PhaseResponse || !result.Shadow {
			continue
		}
		text := result.Decision
		for _, rule := range result.Rules {
			text += "," + rule.ID
		}
		out[result.ID] = append(out[result.ID], text)
	}
	return out
}

var shadowNotRead = map[string][]string{"trial/deny": {"skipped,shadow_not_read"}, "trial/mask": {"skipped,shadow_not_read"}}

// geminiSSE is one Gemini stream event with the given text.
func geminiSSE(text string) string {
	return "data: " + strings.Replace(quotaHostModelTerminal, "native answer", text, 1) + "\n\n"
}

func newRecord(t *testing.T, records []usageledger.Record, seen map[string]bool) usageledger.Record {
	t.Helper()
	for _, r := range records {
		if !seen[r.ID] {
			seen[r.ID] = true
			return r
		}
	}
	t.Fatal("no ledger record")
	return usageledger.Record{}
}

func TestShadowPolicyNeverChangesModelResponses(t *testing.T) {
	probe := newLeakProbe(t)
	var mode string
	firstSeen := make(chan struct{}, 1)
	var relayed atomic.Bool
	answer := hookEmail + " " + hookPrivateKey
	f := quotaHostModelNew(t, false, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch mode {
		case "unary":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, strings.Replace(quotaHostModelTerminal, "native answer", answer, 1))
		case "failed":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"code":500,"message":"broken"}}`)
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, strings.Replace(geminiSSE(answer), `"finishReason":"STOP"`, `"finishReason":""`, 1))
			w.(http.Flusher).Flush()
			// The caller must see the first event before the stream ends.
			select {
			case <-firstSeen:
				relayed.Store(true)
			case <-time.After(5 * time.Second):
				relayed.Store(false)
			}
			_, _ = io.WriteString(w, geminiSSE("end"))
		}
	}, nil)
	f.handler.Quota = nil
	records := attachLedger(t, f.handler)
	send := func(m, operation string) (int, string) {
		mode = m
		select {
		case <-firstSeen:
		default:
		}
		w := &quotaHostModelInspectWriter{ResponseRecorder: httptest.NewRecorder()}
		w.beforeWrite = func([]byte) {
			select {
			case firstSeen <- struct{}{}:
			default:
			}
		}
		f.serve(w, f.request(operation, "", quotaHostModelBody, false), false)
		return w.Code, w.Body.String()
	}
	cases := []struct {
		mode, operation string
		status          int
		want            map[string][]string
	}{
		{"unary", "generateContent", 200, map[string][]string{"trial/deny": {"allow,would_deny,private_key"}, "trial/mask": {"allow,would_transform,email"}}},
		{"streamed", "streamGenerateContent", 200, shadowNotRead},
		{"failed", "generateContent", 500, map[string][]string{}},
	}
	var baseline []string
	for _, c := range cases {
		code, body := send(c.mode, c.operation)
		if code != c.status || c.mode == "streamed" && !relayed.Load() {
			t.Fatalf("%s without a policy: %d relayed=%v %s", c.mode, code, relayed.Load(), body)
		}
		baseline = append(baseline, body)
	}
	seen := map[string]bool{}
	for _, r := range records() {
		seen[r.ID] = true
	}

	putHookPolicy(t, f.resources, shadowPolicySpec)
	for i, c := range cases {
		relayed.Store(false)
		code, body := send(c.mode, c.operation)
		if code != c.status || body != baseline[i] {
			t.Fatalf("%s: the shadow policy changed the answer: %d\n%s\n%s", c.mode, code, body, baseline[i])
		}
		if c.mode == "streamed" && !relayed.Load() {
			t.Fatal("a shadow policy made AIPlex buffer a relayed stream")
		}
		record := newRecord(t, records(), seen)
		if got := shadowResponseResults(record); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%s: response shadow results %v, want %v", c.mode, got, c.want)
		}
		if record.Hooks != nil && (record.Hooks.Decision != "" || record.Hooks.Withheld()) {
			t.Fatalf("%s: shadow results counted: %+v", c.mode, record.Hooks)
		}
	}
	if metrics := probe.metricText(t); !strings.Contains(metrics, "aiplex.hook.decision=would_deny") {
		t.Fatalf("shadow metrics missing: %s", metrics)
	}
}

func TestShadowResponseBesideBuffer(t *testing.T) {
	f := quotaHostModelNew(t, false, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, geminiSSE("mail "+hookEmail))
	}, nil)
	f.handler.Quota = nil
	records := attachLedger(t, f.handler)
	putHookPolicy(t, f.resources, strings.Replace(hookPolicySpec, `"scope"`, `"streaming":"buffer","scope"`, 1))
	putHookPolicy(t, f.resources, shadowPolicySpec)

	w := httptest.NewRecorder()
	f.serve(w, f.request("streamGenerateContent", "", quotaHostModelBody, false), false)
	if w.Code != 200 || strings.Contains(w.Body.String(), hookEmail) {
		t.Fatalf("the enforcing mask did not decide: %d %s", w.Code, w.Body.String())
	}
	got := records()
	if len(got) != 1 || got[0].Hooks == nil || got[0].Hooks.Decision != usageledger.HookTransform {
		t.Fatalf("record %+v", got)
	}
	want := map[string][]string{"trial/deny": {"allow"}, "trial/mask": {"allow,would_transform,email"}}
	if results := shadowResponseResults(got[0]); !reflect.DeepEqual(results, want) {
		t.Fatalf("response shadow results %v, want %v", results, want)
	}
}

func TestShadowResponseBesideIncremental(t *testing.T) {
	f := newAPFixture(t)
	answer := chatSSE(strings.Repeat("a", 600), "mail "+hookEmail)
	f.upstream.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range strings.SplitAfter(answer, "\n\n") {
			_, _ = io.WriteString(w, event)
			w.(http.Flusher).Flush()
		}
	})
	records := attachLedger(t, f.h)
	putHookPolicy(t, f.store, incrementalPolicy)
	putHookPolicy(t, f.store, shadowPolicySpec)

	w := f.do("POST", "/ap/ide/v1/chat/completions", `{"model":"chat-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if w.Code != 200 || w.Body.String() != answer {
		t.Fatalf("stream: %d, %d of %d bytes: %s", w.Code, w.Body.Len(), len(answer), w.Body.String())
	}
	got := records()
	if len(got) != 1 || got[0].Hooks == nil || got[0].Hooks.Decision != usageledger.HookAllow {
		t.Fatalf("record %+v", got)
	}
	if results := shadowResponseResults(got[0]); !reflect.DeepEqual(results, shadowNotRead) {
		t.Fatalf("response shadow results %v, want %v", results, shadowNotRead)
	}
}

// shadowToolRun is what the upstream received and what the caller got from a
// call and from the one after it, which the one-call budget refuses.
type shadowToolRun struct {
	upstream       []string
	status, next   int
	body, nextBody string
}

func TestShadowPolicyNeverChangesToolCalls(t *testing.T) {
	probe := newLeakProbe(t)
	result := strings.Replace(managedToolResponse, "native tool result", "result "+hookPrivateKey, 1)
	var mu sync.Mutex
	var upstreamBodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		// The trace context differs on every call.
		sent, _, _ := strings.Cut(string(body), `,"_meta"`)
		upstreamBodies = append(upstreamBodies, sent)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, result)
	}))
	defer upstream.Close()
	t.Setenv("COHESION_HOST_CREDENTIAL", "operator-tool-token")
	arguments := `{"query":"` + hookEmail + `"}`
	run := func(policy string) (shadowToolRun, []usageledger.Record) {
		h, _, request := protectedToolFixture(t, upstream.URL+"/mcp")
		records := attachLedger(t, h)
		if policy != "" {
			putHookPolicy(t, h.Store, policy)
		}
		call := func(key string) *httptest.ResponseRecorder {
			r := request(key)
			body := strings.Replace(managedToolBody, `{"query":"hello"}`, arguments, 1)
			r.Body = io.NopCloser(strings.NewReader(body))
			r.ContentLength = int64(len(body))
			w := httptest.NewRecorder()
			h.NativeTool(w, r)
			return w
		}
		first, second := call("first"), call("second")
		got := records()
		mu.Lock()
		defer mu.Unlock()
		out := shadowToolRun{upstream: upstreamBodies, status: first.Code, body: first.Body.String(), next: second.Code, nextBody: second.Body.String()}
		upstreamBodies = nil
		return out, got
	}
	baseline, _ := run("")
	if baseline.status != 200 || baseline.next == 200 || len(baseline.upstream) != 1 {
		t.Fatalf("without a policy: %+v", baseline)
	}
	got, records := run(`{"id":"tools","mode":"shadow","scope":{"kind":"tool_connection","id":"surface"},"hooks":[
	 {"id":"mask","type":"redact","phases":["request","response"],"redact":{"rules":[
	   {"id":"email","builtin":"email","action":"mask"},{"id":"private_key","builtin":"private_key","action":"deny"}]}}]}`)
	if !reflect.DeepEqual(got, baseline) {
		t.Fatalf("the shadow policy changed the exchange:\n%+v\n%+v", got, baseline)
	}
	if !strings.Contains(got.upstream[0], hookEmail) || !strings.Contains(got.body, hookPrivateKey) {
		t.Fatalf("content changed: %+v", got)
	}
	var seen []string
	for _, r := range records {
		if r.Hooks == nil {
			continue
		}
		if r.Hooks.Decision != "" || r.Hooks.Withheld() {
			t.Fatalf("shadow results counted: %+v", r.Hooks)
		}
		for _, res := range r.Hooks.Results {
			if !res.Shadow || res.Decision != usageledger.HookAllow || len(res.Rules) == 0 {
				t.Fatalf("shadow result: %+v", res)
			}
			seen = append(seen, res.Phase+" "+res.Rules[0].ID)
		}
	}
	// The second call is inspected on its way in, then refused by the budget.
	slices.Sort(seen)
	if want := []string{"request would_transform", "request would_transform", "response would_deny"}; !slices.Equal(seen, want) {
		t.Fatalf("shadow results %v, want %v", seen, want)
	}
	probe.assertClean(t, records)
}
