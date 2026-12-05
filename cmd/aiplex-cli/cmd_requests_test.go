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
