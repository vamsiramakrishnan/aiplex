package main

import (
	"strings"
	"testing"
)

// The usage filters name the ledger field they match and keep principal,
// delegated actor and OAuth client apart (docs/naming.md): a workload calling
// as itself is a principal, so --agent does not find it.
func TestUsageIdentityFiltersSayWhatTheyMatch(t *testing.T) {
	records, _, err := newTestRootCmd(t).Find([]string{"usage", "records"})
	if err != nil {
		t.Fatal(err)
	}
	for flag, want := range map[string][]string{
		"agent":  {"actor_id", "Delegated actor", "use --user"},
		"user":   {"principal_id", "person or workload"},
		"client": {"client_id", "OAuth client"},
	} {
		f := records.Flags().Lookup(flag)
		if f == nil {
			t.Fatalf("usage records has no --%s", flag)
		}
		for _, w := range want {
			if !strings.Contains(f.Usage, w) {
				t.Errorf("--%s help %q lacks %q", flag, f.Usage, w)
			}
		}
		if strings.HasPrefix(f.Usage, "User /") || strings.HasPrefix(f.Usage, "Agent /") {
			t.Errorf("--%s help still conflates kinds: %q", flag, f.Usage)
		}
	}
}
