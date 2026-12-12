package hooks

import (
	"strings"
	"testing"
)

func TestRedactBudgetAcrossRulesAndParts(t *testing.T) {
	rule := RedactRule{ID: "short", Pattern: "x", Action: ActionMask, Placeholder: "y"}
	other := rule
	other.ID = "overlap"
	h := resolvedOf(redactHook("mask", rule, other)).Hooks[0]
	half := strings.Repeat("x", maxRedactCandidates/2)
	got, err := runRedact(h, Input{Parts: []Part{{Text: half}}})
	if err != nil || got.Action != Transform || got.Counts["short"] != len(half) || got.Counts["overlap"] != 0 {
		t.Fatalf("exact match limit or rule priority changed: action=%s counts=%v err=%v", got.Action, got.Counts, err)
	}
	got, err = runRedact(h, Input{Parts: []Part{{Text: half}, {Text: "x"}}})
	if err != nil || got.Action != Deny || got.Rule != "inspect_limit" || got.Replacements != nil {
		t.Fatalf("candidate limit: action=%s rule=%s err=%v", got.Action, got.Rule, err)
	}
	rule.Placeholder = strings.Repeat("y", 64)
	h = resolvedOf(redactHook("mask", rule)).Hooks[0]
	got, err = runRedact(h, Input{Parts: []Part{{Text: half}, {Text: half}, {Text: "!"}}})
	if err != nil || got.Action != Deny || got.Rule != "inspect_limit" || got.Replacements != nil {
		t.Fatalf("output limit: action=%s rule=%s err=%v", got.Action, got.Rule, err)
	}
	for _, text := range []string{strings.Repeat("!", MaxInspectBytes+1), half + half + "x", half + half + "!"} {
		out, deny, err := RedactText(*h.Redact, text)
		if err != nil || out != "" || deny != "inspect_limit" {
			t.Fatalf("direct screening: bytes=%d rule=%s err=%v", len(out), deny, err)
		}
	}
}

func FuzzRedactLimits(f *testing.F) {
	f.Add("normal text")
	f.Add("12x34")
	f.Add("x" + strings.Repeat("a", 1024))
	cfg := RedactConfig{Rules: []RedactRule{
		{ID: "mask", Pattern: "[0-9x]+", Action: ActionMask, Placeholder: "[MASK]"},
		{ID: "deny", Pattern: "x", Action: ActionDeny},
	}}
	f.Fuzz(func(t *testing.T, text string) {
		out, deny, err := RedactText(cfg, text)
		if err != nil || len(out) > MaxInspectBytes {
			t.Fatalf("size=%d err=%v", len(out), err)
		}
		if deny == "inspect_limit" {
			if out != "" {
				t.Fatal("partial transformation returned")
			}
			return
		}
		if (deny == "deny") != strings.Contains(text, "x") || strings.ContainsAny(out, "0123456789x") {
			t.Fatal("overlap changed deny or mask semantics")
		}
	})
}
