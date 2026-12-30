package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func shadowTenant(id string, hooks ...Hook) Policy {
	return Policy{ID: id, Mode: ModeShadow, Scope: Scope{Kind: ScopeTenant}, Hooks: hooks}
}

func denyHook(id string) Hook {
	return Hook{ID: id, Type: TypeRedact, Phases: []string{PhaseRequest, PhaseResponse},
		Redact: &RedactConfig{Rules: []RedactRule{{ID: "aws", Builtin: "aws_access_key_id", Action: ActionDeny}}}}
}

func sidecarHook(id string) Hook {
	return Hook{ID: id, Type: TypeHTTP, Phases: []string{PhaseRequest},
		HTTP: &HTTPConfig{Endpoint: "https://sidecar.example.test/inspect"}}
}

func validated(t *testing.T, p Policy) Policy {
	t.Helper()
	if err := p.Validate(); err != nil {
		t.Fatalf("policy %s: %v", p.ID, err)
	}
	return p
}

func TestShadowPolicyResolvesSeparately(t *testing.T) {
	target := Target{Plane: PlaneModels}
	denyNonText := shadowTenant("watch", denyHook("h"))
	denyNonText.NonText = "deny"
	incremental := shadowTenant("watch", denyHook("h"))
	incremental.Streaming, incremental.HoldBackBytes = StreamingIncremental, 8192

	for name, p := range map[string]Policy{"default streaming": denyNonText, "incremental": incremental} {
		r := Resolve([]Policy{validated(t, p)}, target)
		if len(r.Hooks) != 0 || r.Streaming != StreamingPassthrough || r.HoldBack != 0 || r.NonText != "allow" {
			t.Errorf("%s: shadow policy changed enforcement: %+v", name, r)
		}
		if r.HasPhase(PhaseRequest) || r.HasPhase(PhaseResponse) || r.HasHook(TypeRedact, PhaseRequest) {
			t.Errorf("%s: shadow hook is visible as an enforcing hook", name)
		}
		if len(r.Shadow) != 1 || r.Shadow[0].Name() != "watch/h" || r.Shadow[0].nonText != p.NonText {
			t.Errorf("%s: shadow hooks = %+v", name, r.Shadow)
		}
		if !r.ShadowHasPhase(PhaseRequest) || !r.ShadowHasPhase(PhaseResponse) {
			t.Errorf("%s: ShadowHasPhase is false", name)
		}
	}

	enforce := Policy{ID: "block", Mode: ModeEnforce, Scope: Scope{Kind: ScopeTenant}, Streaming: StreamingIncremental,
		HoldBackBytes: 256, Hooks: []Hook{denyHook("h")}}
	watch := shadowTenant("watch", sidecarHook("s"))
	watch.NonText = "deny"
	r := Resolve([]Policy{validated(t, enforce), validated(t, watch)}, target)
	if r.Streaming != StreamingIncremental || r.HoldBack != 256 || r.NonText != "allow" || len(r.Hooks) != 1 || len(r.Shadow) != 1 {
		t.Fatalf("resolved = %+v", r)
	}
	if !IncrementalCapable(r, FormatOpenAIChat) {
		t.Fatal("shadow http hook changed IncrementalCapable")
	}
	if r.ShadowHasPhase(PhaseResponse) {
		t.Fatal("ShadowHasPhase(response) is true for a request-only shadow hook")
	}
}

func TestShadowModeValidation(t *testing.T) {
	for _, mode := range []string{"", ModeEnforce, ModeShadow} {
		p := shadowTenant("p", denyHook("h"))
		p.Mode = mode
		validated(t, p)
	}
	p := shadowTenant("p", denyHook("h"))
	p.Mode = "audit"
	if err := p.Validate(); err == nil {
		t.Fatal("Validate accepted mode audit")
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodePolicy("p", raw); err == nil {
		t.Fatal("DecodePolicy accepted mode audit")
	}
}

func TestPreviewListsShadowSeparately(t *testing.T) {
	enforce := Policy{ID: "block", Scope: Scope{Kind: ScopeTenant}, Streaming: StreamingBuffer, Hooks: []Hook{denyHook("h")}}
	watch := shadowTenant("watch", sidecarHook("s"))
	watch.Revision = 7
	preview := PreviewTarget([]Policy{enforce, watch}, Target{Plane: PlaneModels})
	if len(preview.Hooks) != 1 || preview.Hooks[0].Name != "block/h" || preview.Streaming != StreamingBuffer {
		t.Fatalf("preview = %+v", preview)
	}
	if len(preview.ShadowHooks) != 1 || preview.ShadowHooks[0].Name != "watch/s" || preview.ShadowHooks[0].Revision != 7 ||
		preview.ShadowHooks[0].Scope.Kind != ScopeTenant || preview.ShadowHooks[0].OnUninspectable != "deny" {
		t.Fatalf("shadow hooks = %+v", preview.ShadowHooks)
	}

	only := PreviewTarget([]Policy{watch}, Target{Plane: PlaneModels})
	raw, err := json.Marshal(only)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if string(out["hooks"]) != "[]" || out["shadow_hooks"] == nil {
		t.Fatalf("preview JSON = %s", raw)
	}
}

const shadowSecret = "AKIAABCDEFGHIJKLMNOP"

type shadowCase struct {
	name     string
	hook     Hook
	nonText  string
	body     string
	decision string
	rules    []string
}

func shadowCases(t *testing.T) []shadowCase {
	t.Helper()
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"decision":"allow","rules":[{"id":"would_deny","count":1},{"id":"zz","count":1}]}`))
	}))
	t.Cleanup(sidecar.Close)
	calls := func(endpoint string, failOpen bool) Hook {
		h := sidecarHook("h")
		h.HTTP = &HTTPConfig{Endpoint: endpoint, FailOpen: failOpen}
		return h
	}
	mask := denyHook("h")
	mask.Redact = &RedactConfig{Rules: []RedactRule{{ID: "aws", Builtin: "aws_access_key_id", Action: ActionMask}}}
	size := Hook{ID: "h", Type: TypeSizeLimit, Phases: []string{PhaseRequest}, SizeLimit: &SizeLimitConfig{MaxChars: 1}}
	allowBlind := denyHook("h")
	allowBlind.OnUninspectable = "allow"
	text := `{"messages":[{"role":"user","content":"key ` + shadowSecret + `"}]}`
	image := `{"messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"x"}}]}]}`
	return []shadowCase{
		{name: "deny rule", hook: denyHook("h"), body: text, decision: usageledger.HookAllow, rules: []string{"would_deny", "aws"}},
		{name: "mask rule", hook: mask, body: text, decision: usageledger.HookAllow, rules: []string{"would_transform", "aws"}},
		{name: "size limit", hook: size, body: text, decision: usageledger.HookAllow, rules: []string{"would_deny", "max_chars"}},
		{name: "sidecar down", hook: calls("http://127.0.0.1:1", false), body: text, decision: usageledger.HookSkipped, rules: []string{"would_error"}},
		{name: "sidecar down, fail open", hook: calls("http://127.0.0.1:1", true), body: text, decision: usageledger.HookSkipped, rules: []string{"would_error"}},
		{name: "sidecar rule named would_deny", hook: calls(sidecar.URL, false), body: text, decision: usageledger.HookAllow, rules: []string{"zz"}},
		{name: "uninspectable", hook: denyHook("h"), decision: usageledger.HookAllow, rules: []string{"would_deny", "uninspectable"}},
		{name: "uninspectable allowed", hook: allowBlind, decision: usageledger.HookSkipped, rules: []string{"uninspectable"}},
		{name: "non text", hook: denyHook("h"), nonText: "deny", body: image, decision: usageledger.HookAllow, rules: []string{"would_deny", "non_text"}},
		{name: "clean", hook: denyHook("h"), body: image, decision: usageledger.HookAllow},
	}
}

// runShadowCase runs one case and checks that neither the body nor the
// extracted texts changed.
func runShadowCase(t *testing.T, c shadowCase) usageledger.HookResult {
	t.Helper()
	p := shadowTenant("watch", c.hook)
	p.NonText, p.Revision = c.nonText, 3
	r := Resolve([]Policy{validated(t, p)}, Target{Plane: PlaneModels})
	var (
		content    *Content
		extractErr error = ErrUninspectable
		texts      []string
	)
	body := []byte(c.body)
	if c.body != "" {
		content, extractErr = ExtractRequest(FormatOpenAIChat, body)
		if extractErr != nil {
			t.Fatal(extractErr)
		}
		texts = content.Texts()
	}
	results := RunShadow(context.Background(), Runtime{Client: &http.Client{}}, r, Meta{Plane: PlaneModels}, PhaseRequest, content, extractErr)
	if !bytes.Equal(body, []byte(c.body)) || content != nil && !reflect.DeepEqual(content.Texts(), texts) {
		t.Fatal("RunShadow changed the content")
	}
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	return results[0]
}

func TestRunShadowNeverDeniesOrTransforms(t *testing.T) {
	for _, c := range shadowCases(t) {
		t.Run(c.name, func(t *testing.T) {
			res := runShadowCase(t, c)
			if res.ID != "watch/h" || res.PolicyRevision != 3 || res.Type != c.hook.Type || res.Phase != PhaseRequest {
				t.Errorf("identity = %+v", res)
			}
			var rules []string
			for _, rule := range res.Rules {
				rules = append(rules, rule.ID)
			}
			if res.Decision != c.decision || !slices.Equal(rules, c.rules) || !res.Shadow || res.FailOpenUsed {
				t.Errorf("result = %+v, want decision %s rules %v", res, c.decision, c.rules)
			}
		})
	}
}

func TestShadowResultIsNeverWithheld(t *testing.T) {
	for _, c := range shadowCases(t) {
		res := runShadowCase(t, c)
		res.Phase = PhaseResponse
		var s usageledger.HookSummary
		s.Add(res)
		if s.Withheld() || s.Decision != "" || s.FailOpenUsed {
			t.Errorf("%s: summary = %+v", c.name, s)
		}
	}
}

func TestShadowDecisionLabel(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range shadowCases(t) {
		res := runShadowCase(t, c)
		want := c.decision
		if len(c.rules) > 0 && slices.Contains([]string{"would_deny", "would_transform", "would_error"}, c.rules[0]) {
			want = c.rules[0]
		}
		if got := ShadowDecision(res); got != want {
			t.Errorf("%s: label %q, want %q", c.name, got, want)
		}
		seen[want] = true
	}
	if len(seen) != 5 {
		t.Fatalf("labels covered = %v", seen)
	}

	r := Resolve([]Policy{shadowTenant("watch", denyHook("a"), sidecarHook("b"))}, Target{Plane: PlaneModels})
	skipped := ShadowSkipped(r, PhaseResponse, "shadow_not_read")
	if len(skipped) != 1 || skipped[0].ID != "watch/a" || !skipped[0].Shadow ||
		skipped[0].Decision != usageledger.HookSkipped || ShadowDecision(skipped[0]) != usageledger.HookSkipped ||
		len(skipped[0].Rules) != 1 || skipped[0].Rules[0].ID != "shadow_not_read" {
		t.Fatalf("skipped = %+v", skipped)
	}
}
