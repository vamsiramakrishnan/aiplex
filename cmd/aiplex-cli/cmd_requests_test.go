package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestRequestInspectionDetails(t *testing.T) {
	var inspection usageledger.HookSummary
	const receipt = `{"decision":"deny","omitted_results":2,"fail_open_used":true,"results":[
		{"id":"pii/armor","policy_revision":7,"phase":"response","decision":"deny","rules":[{"id":"sdp_match","count":1}]},
		{"id":"limits/size","phase":"request","decision":"allow"}]}`
	if err := json.Unmarshal([]byte(receipt), &inspection); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COLUMNS", "200")
	var out bytes.Buffer
	writeInspectionDetails(&out, "req", "rec", &inspection)
	for _, s := range []string{"Inspection for req (record rec)", "Hook results omitted: 2", "sdp_match (1)", "A hook failed open."} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("missing %q in %s", s, out.String())
		}
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	for i, want := range []string{"pii/armor 7 response deny sdp_match (1)", "limits/size unknown request allow -"} {
		if got := strings.Join(strings.Fields(lines[len(lines)-2+i]), " "); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestRequestInspectionShowsShadow(t *testing.T) {
	var inspection usageledger.HookSummary
	const receipt = `{"decision":"","results":[
		{"id":"pii/guard","policy_revision":2,"phase":"request","decision":"allow","shadow":true,"rules":[{"id":"would_deny","count":1}]}]}`
	if err := json.Unmarshal([]byte(receipt), &inspection); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COLUMNS", "200")
	var out bytes.Buffer
	writeInspectionDetails(&out, "req", "rec", &inspection)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	want := "pii/guard 2 request shadow allow would_deny (1)"
	if got := strings.Join(strings.Fields(lines[len(lines)-1]), " "); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestUsageHooksCellIgnoresShadowRules(t *testing.T) {
	r := usageledger.Record{Hooks: &usageledger.HookSummary{Decision: usageledger.HookAllow, Results: []usageledger.HookResult{
		{Decision: usageledger.HookAllow, Rules: []usageledger.HookRuleCount{{ID: "email", Count: 1}}},
		{Shadow: true, Decision: usageledger.HookAllow, Rules: []usageledger.HookRuleCount{{ID: "would_deny", Count: 1}, {ID: "email", Count: 1}}},
	}}}
	if got, want := usageHooksCell(r), "allow (email×1)"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
