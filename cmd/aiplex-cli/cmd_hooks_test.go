package main

import (
	"strings"
	"testing"
)

func TestHooksListShowsMode(t *testing.T) {
	t.Setenv("COLUMNS", "200")
	const list = `[
		{"id":"pii-strict","revision":3,"spec":{"id":"pii-strict","results":[]}},
		{"id":"pii-trial","revision":4,"spec":{"id":"pii-trial","mode":"shadow","results":[]}}]`
	rs := newFleetServer(t, map[string]string{"GET /api/v1/hooks/policies/": list})
	out, code := runFleet(t, "", fleetFlags(rs.URL, "hooks", "policies", "list")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatalf("want header and two rows, got:\n%s", out)
	}
	if !strings.Contains(lines[0], "MODE") {
		t.Errorf("header has no MODE column: %q", lines[0])
	}
	if !hasField(lines[1], "enforce") || hasField(lines[1], "shadow") {
		t.Errorf("enforcing row wrong: %q", lines[1])
	}
	if !hasField(lines[2], "shadow") || hasField(lines[2], "enforce") {
		t.Errorf("shadow row wrong: %q", lines[2])
	}
}

// hasField reports whether a table row has the word as one whole cell.
func hasField(row, word string) bool {
	for _, f := range strings.Fields(row) {
		if f == word {
			return true
		}
	}
	return false
}
