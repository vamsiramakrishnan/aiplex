package main

import (
	"reflect"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/harness"
)

func TestConnectPlanState(t *testing.T) {
	same := harness.Change{Path: "/c/same", Existed: true, Before: []byte("a"), After: []byte("a")}
	created := harness.Change{Path: "/c/new", After: []byte("a")}
	updated := harness.Change{Path: "/c/old", Existed: true, Before: []byte("a"), After: []byte("b")}
	removed := harness.Change{Path: "/c/gone", Existed: true, Before: []byte("a"), Delete: true}
	for _, tc := range []struct {
		name    string
		changes []harness.Change
		state   string
		files   []connectFile
	}{
		{"no changes", nil, "manual", []connectFile{}},
		{"unchanged", []harness.Change{same}, "current", []connectFile{{"/c/same", "unchanged"}}},
		{"new file", []harness.Change{created}, "changes_required", []connectFile{{"/c/new", "create"}}},
		{"changed file", []harness.Change{updated}, "changes_required", []connectFile{{"/c/old", "update"}}},
		{"delete", []harness.Change{removed}, "changes_required", []connectFile{{"/c/gone", "remove"}}},
		{"unchanged and changed", []harness.Change{updated, same}, "changes_required",
			[]connectFile{{"/c/old", "update"}, {"/c/same", "unchanged"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, files := connectPlanState(&harness.Plan{Changes: tc.changes})
			if state != tc.state {
				t.Errorf("state = %q, want %q", state, tc.state)
			}
			// DeepEqual tells an empty slice from nil; JSON output must be [] rather than null.
			if !reflect.DeepEqual(files, tc.files) {
				t.Errorf("files = %#v, want %#v", files, tc.files)
			}
		})
	}
}
