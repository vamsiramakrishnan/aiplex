package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func incrementalPolicy(id string, hold int, hooks ...Hook) Policy {
	return Policy{ID: id, Scope: Scope{Kind: ScopeTenant}, Streaming: StreamingIncremental, HoldBackBytes: hold, Hooks: hooks}
}

func responseHook(h Hook) Hook {
	h.Phases = []string{PhaseResponse}
	return h
}

func TestIncrementalPolicyValidation(t *testing.T) {
	denyRule := RedactRule{ID: "aws", Builtin: "aws_access_key_id", Action: ActionDeny}
	deny := responseHook(redactHook("d", denyRule))
	requestMask := redactHook("m", mask("email", "email"))
	requestMask.Phases = []string{PhaseRequest}
	size := responseHook(Hook{ID: "s", Type: TypeSizeLimit, SizeLimit: &SizeLimitConfig{MaxChars: 10}})
	sidecar := func(failOpen bool) Hook {
		return responseHook(Hook{ID: "h", Type: TypeHTTP, HTTP: &HTTPConfig{Endpoint: "https://example.com/hook", FailOpen: failOpen}})
	}
	armor := incrementalPolicy("p", 0, responseHook(Hook{ID: "a", Type: TypeModelArmor,
		ModelArmor: &ModelArmorConfig{Template: modelArmorTestTemplate, IdentityRef: "scanner", Action: ActionDeny}}))
	armor.NonText = "deny"
	armorBuffered := armor
	armorBuffered.Streaming = StreamingBuffer
	allow := deny
	allow.OnUninspectable = "allow"
	buffered := incrementalPolicy("p", MinHoldBack, deny)
	buffered.Streaming = StreamingBuffer

	reserved := responseHook(redactHook("r", RedactRule{ID: usageledger.HookRulePartialDelivery, Builtin: "aws_access_key_id", Action: ActionDeny}))

	cases := []struct {
		name   string
		policy Policy
		ok     bool
	}{
		{"reserved rule id", incrementalPolicy("p", 0, reserved), false},
		{"deny redact", incrementalPolicy("p", 0, deny), true},
		{"size limit", incrementalPolicy("p", 0, size), true},
		{"request mask rule", incrementalPolicy("p", 0, requestMask, deny), true},
		{"hold_back minimum", incrementalPolicy("p", MinHoldBack, deny), true},
		{"hold_back maximum", incrementalPolicy("p", MaxHoldBack, deny), true},
		{"response mask rule", incrementalPolicy("p", 0, responseHook(redactHook("m", denyRule, mask("email", "email")))), false},
		{"http", incrementalPolicy("p", 0, sidecar(false)), false},
		{"http fail_open", incrementalPolicy("p", 0, sidecar(true)), false},
		{"model_armor", armor, false},
		{"model_armor with buffer (control)", armorBuffered, true},
		{"on_uninspectable allow", incrementalPolicy("p", 0, allow), false},
		{"hold_back too small", incrementalPolicy("p", MinHoldBack-1, deny), false},
		{"hold_back too large", incrementalPolicy("p", MaxHoldBack+1, deny), false},
		{"hold_back negative", incrementalPolicy("p", -1, deny), false},
		{"hold_back with buffer", buffered, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw, err := json.Marshal(c.policy)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.policy.Validate(); (err == nil) != c.ok {
				t.Errorf("Validate: ok=%v, err=%v", c.ok, err)
			}
			if _, err := DecodePolicy("p", raw); (err == nil) != c.ok {
				t.Errorf("DecodePolicy: ok=%v, err=%v", c.ok, err)
			}
		})
	}
}

func TestIncrementalStrictness(t *testing.T) {
	deny := responseHook(redactHook("d", RedactRule{ID: "aws", Builtin: "aws_access_key_id", Action: ActionDeny}))
	with := func(id, streaming string) Policy {
		return Policy{ID: id, Scope: Scope{Kind: ScopeTenant}, Streaming: streaming, Hooks: []Hook{deny}}
	}
	cases := []struct {
		name      string
		policies  []Policy
		streaming string
		hold      int
	}{
		{"buffer beats incremental", []Policy{with("a", StreamingBuffer), incrementalPolicy("b", 512, deny)}, StreamingBuffer, 0},
		{"default deny beats incremental", []Policy{with("a", ""), incrementalPolicy("b", 512, deny)}, StreamingDeny, 0},
		{"incremental beats passthrough", []Policy{with("a", StreamingPassthrough), incrementalPolicy("b", 512, deny)}, StreamingIncremental, 512},
		{"largest hold_back wins", []Policy{incrementalPolicy("a", 4096, deny), incrementalPolicy("b", 256, deny)}, StreamingIncremental, 4096},
		{"unset hold_back", []Policy{incrementalPolicy("a", 0, deny)}, StreamingIncremental, DefaultHoldBack},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Resolve(c.policies, Target{Plane: PlaneModels})
			if got.Streaming != c.streaming || got.HoldBack != c.hold {
				t.Errorf("streaming %q hold %d, want %q %d", got.Streaming, got.HoldBack, c.streaming, c.hold)
			}
		})
	}
	if got := incrementalPolicy("a", 0, deny).Resolved(); got.Streaming != StreamingIncremental || got.HoldBack != DefaultHoldBack {
		t.Errorf("Resolved: streaming %q hold %d", got.Streaming, got.HoldBack)
	}
}

const (
	secretHead = "AKIAIOSF"
	secretTail = "ODNN7EXAMPLE"
)

func denyAWSHook() Hook {
	return responseHook(redactHook("d", RedactRule{ID: "aws", Builtin: "aws_access_key_id", Action: ActionDeny}))
}

func denyAWS() Resolved { return incrementalPolicy("p", MinHoldBack, denyAWSHook()).Resolved() }

func chatEvent(text string) string {
	raw, _ := json.Marshal(text)
	return `data: {"choices":[{"index":0,"delta":{"content":` + string(raw) + `}}]}` + "\n\n"
}

func anthropicEvent(text string) string {
	raw, _ := json.Marshal(text)
	return "event: content_block_delta\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + string(raw) + `}}` + "\n\n"
}

// filler is n events of 100 bytes of clean text.
func filler(event func(string) string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = event(strings.Repeat("word ", 20))
	}
	return out
}

// feed pushes the chunks until the first refusal and closes if there is none.
func feed(s *Incremental, chunks []string) (released string, beforeClose int, out Outcome) {
	var b strings.Builder
	for _, c := range chunks {
		got, refused := s.Push(context.Background(), []byte(c))
		b.Write(got)
		if refused != nil {
			return b.String(), b.Len(), *refused
		}
	}
	beforeClose = b.Len()
	got, out := s.Close(context.Background())
	b.Write(got)
	return b.String(), beforeClose, out
}

func chunksOf(s string, n int) []string {
	var out []string
	for len(s) > n {
		out, s = append(out, s[:n]), s[n:]
	}
	return append(out, s)
}

func TestIncrementalReleasesAsItGoes(t *testing.T) {
	events := append(filler(chatEvent, 30), ": keepalive\n\n", "data: [DONE]\n\n")
	whole := strings.Join(events, "")
	crlf := strings.ReplaceAll(whole, "\n", "\r\n")
	cases := map[string][]string{
		"event by event": events,
		"7 byte chunks":  chunksOf(whole, 7),
		"crlf":           chunksOf(crlf, 7),
	}
	for name, chunks := range cases {
		t.Run(name, func(t *testing.T) {
			s := NewIncremental(Runtime{}, denyAWS(), Meta{}, FormatOpenAIChat)
			released, beforeClose, out := feed(s, chunks)
			if out.Refused() {
				t.Fatalf("refused: %+v", out)
			}
			if beforeClose == 0 || !s.Delivered() {
				t.Error("nothing released before Close")
			}
			if released != strings.Join(chunks, "") {
				t.Errorf("output differs from input: %d of %d bytes", len(released), len(strings.Join(chunks, "")))
			}
		})
	}
}

func checkNeverDelivers(t *testing.T, format string, event func(string) string) {
	t.Helper()
	// The first half of the secret arrives with enough text to run a check
	// before the second half is there.
	chunks := append(filler(event, 8), event(strings.Repeat("x", 200)+" "+secretHead), event(secretTail+" "))
	chunks = append(chunks, filler(event, 8)...)
	s := NewIncremental(Runtime{}, denyAWS(), Meta{}, format)
	released, _, out := feed(s, chunks)
	if !out.Refused() || out.Status != http.StatusForbidden || out.Code != CodeDenied {
		t.Fatalf("outcome %+v, want a 403 refusal", out)
	}
	if released == "" {
		t.Fatal("nothing released before the refusal")
	}
	if strings.Contains(released, "AKIA") || strings.Contains(released, secretTail) {
		t.Fatalf("part of the secret was released: %q", released)
	}
	got, again := s.Push(context.Background(), []byte(event("more")))
	if len(got) != 0 || again == nil || again.Code != CodeDenied {
		t.Errorf("Push after refusal: %q %+v", got, again)
	}
	if got, last := s.Close(context.Background()); len(got) != 0 || !last.Refused() {
		t.Errorf("Close after refusal: %q %+v", got, last)
	}
}

func TestIncrementalNeverDeliversMatch(t *testing.T) {
	checkNeverDelivers(t, FormatOpenAIChat, chatEvent)
}

func TestIncrementalAnthropic(t *testing.T) {
	checkNeverDelivers(t, FormatAnthropicMessages, anthropicEvent)
}

func TestIncrementalFailsClosed(t *testing.T) {
	withCompiled := func(rules []compiledRule, err error) Resolved {
		r := denyAWS()
		r.Hooks[0].compiledRedact, r.Hooks[0].redactCompileErr = rules, err
		return r
	}
	masking, err := compileRedact(RedactConfig{Rules: []RedactRule{mask("email", "email")}})
	if err != nil {
		t.Fatal(err)
	}
	maskHook := incrementalPolicy("p", MinHoldBack, responseHook(redactHook("m", mask("email", "email")))).Resolved()
	sidecar := incrementalPolicy("p", MinHoldBack, responseHook(Hook{ID: "h", Type: TypeHTTP,
		HTTP: &HTTPConfig{Endpoint: "https://example.com/hook", FailOpen: true}})).Resolved()
	big := chatEvent(strings.Repeat("a ", 40<<10))
	comment := ": " + strings.Repeat("a", 600<<10) + "\n\n"
	cases := []struct {
		name     string
		resolved Resolved
		chunks   []string
		status   int
		code     string
		rule     string
	}{
		{"bad JSON", denyAWS(), []string{"data: {nope\n\n"}, 403, CodeDenied, "uninspectable"},
		{"lone carriage return", denyAWS(), []string{": c\rdata: {}\n\n"}, 403, CodeDenied, "uninspectable"},
		{"unterminated final event", denyAWS(), []string{chatEvent("hi"), "data: {}\n"}, 403, CodeDenied, "uninspectable"},
		{"too much text", denyAWS(), []string{big, big}, 403, CodeDenied, "inspect_limit"},
		{"too many held bytes", denyAWS(), []string{comment, comment}, 403, CodeDenied, "inspect_limit"},
		{"event that never ends", denyAWS(), []string{strings.Repeat("a", 2<<20)}, 403, CodeDenied, "inspect_limit"},
		{"hook error", withCompiled(nil, errors.New("broken")), []string{chatEvent("hi")}, 503, CodeUnavailable, ""},
		{"transform", withCompiled(masking, nil), []string{chatEvent("a@example.com")}, 503, CodeUnavailable, ""},
		{"mask rule", maskHook, []string{chatEvent("hi")}, 503, CodeUnavailable, "incremental_unsupported"},
		{"http fail_open", sidecar, []string{chatEvent("hi")}, 503, CodeUnavailable, "incremental_unsupported"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := NewIncremental(Runtime{}, c.resolved, Meta{}, FormatOpenAIChat)
			released, _, out := feed(s, c.chunks)
			if released != "" || !out.Refused() || out.Status != c.status || out.Code != c.code {
				t.Fatalf("released %d bytes, outcome %+v", len(released), out)
			}
			if len(out.Results) != 1 {
				t.Fatalf("results %+v", out.Results)
			}
			if c.rule != "" && (len(out.Results[0].Rules) == 0 || out.Results[0].Rules[0].ID != c.rule) {
				t.Errorf("rules %+v, want %s", out.Results[0].Rules, c.rule)
			}
		})
	}
	if IncrementalCapable(sidecar, FormatOpenAIChat) || IncrementalCapable(maskHook, FormatOpenAIChat) {
		t.Error("capable with a hook that cannot run on a partial stream")
	}
	if !IncrementalCapable(denyAWS(), FormatAnthropicMessages) || IncrementalCapable(denyAWS(), FormatGemini) {
		t.Error("wrong formats")
	}
	for _, hold := range []int{0, MinHoldBack - 1, MaxHoldBack + 1} {
		r := denyAWS()
		r.HoldBack = hold
		if IncrementalCapable(r, FormatOpenAIChat) {
			t.Errorf("capable with hold-back %d", hold)
		}
	}
	if _, refused := NewIncremental(Runtime{}, sidecar, Meta{}, FormatOpenAIChat).Push(context.Background(), []byte(chatEvent("hi"))); refused == nil {
		t.Error("Push accepted an http hook")
	}
}

func TestIncrementalMarksPartialDelivery(t *testing.T) {
	secret := chatEvent(secretHead + secretTail + " ")
	cases := []struct {
		name    string
		chunks  []string
		partial bool
	}{
		{"deny after a release", append(filler(chatEvent, 8), secret), true},
		{"error after a release", append(filler(chatEvent, 8), "data: {nope\n\n"), true},
		{"deny before any release", []string{secret}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := NewIncremental(Runtime{}, denyAWS(), Meta{}, FormatOpenAIChat)
			_, _, out := feed(s, c.chunks)
			if !out.Refused() || s.Delivered() != c.partial {
				t.Fatalf("delivered %v, outcome %+v", s.Delivered(), out)
			}
			var summary usageledger.HookSummary
			marked := false
			for _, r := range out.Results {
				for _, rule := range r.Rules {
					marked = marked || rule.ID == usageledger.HookRulePartialDelivery
				}
				summary.Add(r)
			}
			if marked != c.partial || summary.Withheld() == c.partial {
				t.Errorf("marked %v withheld %v, results %+v", marked, summary.Withheld(), out.Results)
			}
		})
	}
}
