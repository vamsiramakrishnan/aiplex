package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// A caller without an operator role gets caller views from the API. The list
// shows them as such, and JSON carries the views, never records with an empty
// specification and revision 0.
func TestAccessPointsListShowsCallerViewsToNonOperators(t *testing.T) {
	views := `[{"id":"ide","display_name":"IDE","endpoints":[]}]`
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/access-points/": views,
		"GET /api/v1/access-points":  views,
	})
	out, err := runSP(t, "", accessPointsCmd(), "list")
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "ide") || !strings.Contains(out, "IDE") || !strings.Contains(out, "/ap/ide") || !strings.Contains(out, "admit you") {
		t.Fatalf("table:\n%s", out)
	}
	if strings.Contains(out, "REV") {
		t.Fatalf("caller views have no revision:\n%s", out)
	}

	prev := output
	output = "json"
	t.Cleanup(func() { output = prev })
	out, err = runSP(t, "", accessPointsCmd(), "list")
	if err != nil {
		t.Fatal(err, out)
	}
	var got []map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if len(got) != 1 || got[0]["id"] != "ide" {
		t.Fatalf("json: %s", out)
	}
	for _, key := range []string{"revision", "spec", "kind", "tenant_id"} {
		if _, ok := got[0][key]; ok {
			t.Fatalf("caller view printed as a record (%s):\n%s", key, out)
		}
	}
}

// The legacy lists say what they are: the most recent page, with a way to see
// more, and delegations as reported history.
func TestLegacyListsStateTheirPage(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/a2a/delegations": "[" + a2aDelegationJSON + "," + a2aDelegationJSON + "]",
		"GET /api/v1/dashboard/denials": `[{"id":"x1","plane":"llmplex","agent_id":"a","action":"chat","reason":"scope","timestamp":"2026-11-01T10:00:00Z"},
			{"id":"x2","plane":"llmplex","agent_id":"a","action":"chat","reason":"scope","timestamp":"2026-11-01T10:00:00Z"}]`,
	})
	out, err := runSP(t, "", listCmd(), "delegations", "--limit", "2", "--agent", "tutor")
	if err != nil {
		t.Fatal(err, out)
	}
	if calls[len(calls)-1].query != "agent_id=tutor&limit=2" {
		t.Fatalf("query %q", calls[len(calls)-1].query)
	}
	if !strings.Contains(out, "2 delegation(s); this is the most recent page") || !strings.Contains(out, "reported history") {
		t.Fatalf("delegations:\n%s", out)
	}

	out, err = runSP(t, "", listCmd(), "denials", "--limit", "2")
	if err != nil {
		t.Fatal(err, out)
	}
	if calls[len(calls)-1].query != "limit=2" || !strings.Contains(out, "2 denial(s); this is the most recent page") {
		t.Fatalf("denials %q:\n%s", calls[len(calls)-1].query, out)
	}

	// Fewer rows than the default page: complete, no note.
	out, err = runSP(t, "", listCmd(), "denials")
	if err != nil || calls[len(calls)-1].query != "" || strings.Contains(out, "most recent page") {
		t.Fatalf("default denials %q (%v):\n%s", calls[len(calls)-1].query, err, out)
	}

	cmd := listCmd()
	if _, err := runSP(t, "", cmd, "denials", "--limit", "0"); codeOf(cmd, err) != exitUsage {
		t.Fatalf("limit 0: %v", err)
	}
}
