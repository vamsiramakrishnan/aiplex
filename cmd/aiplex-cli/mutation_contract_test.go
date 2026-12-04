package main

import (
	"strings"
	"testing"
)

func TestResourceWriteVerbsPreserveTheirPreconditions(t *testing.T) {
	const resource = `{"tenant_id":"t","kind":"tool-connection","id":"docs","revision":3,"spec":{"name":"docs"}}`
	for _, tc := range []struct {
		verb         string
		flags        []string
		wantRevision string
		wantRead     bool
		wantError    bool
	}{
		{verb: "create", wantRevision: "0"},
		{verb: "replace", flags: []string{"--expected-revision", "3"}, wantRevision: "3"},
		{verb: "replace", wantError: true},
		{verb: "replace", flags: []string{"--expected-revision", "0"}, wantError: true},
		{verb: "create", flags: []string{"--expected-revision", "3"}, wantError: true},
		{verb: "apply", wantRevision: "3", wantRead: true},
		{verb: "apply", flags: []string{"--expected-revision", "3"}, wantRevision: "3"},
		{verb: "apply", flags: []string{"--revision", "3"}, wantRevision: "3"},
		{verb: "apply", flags: []string{"--revision", "3", "--expected-revision", "3"}, wantError: true},
	} {
		t.Run(tc.verb+strings.Join(tc.flags, "_"), func(t *testing.T) {
			var calls []spCall
			spServer(t, &calls, map[string]string{
				"GET /api/v1/mcp/connections/docs": resource,
				"PUT /api/v1/mcp/connections/docs": resource,
			})
			args := append([]string{tc.verb, "tool-connection", "docs", "-f", "-"}, tc.flags...)
			_, err := runSP(t, `{"name":"docs"}`, resourcesCmd(), args...)
			if tc.wantError {
				if err == nil || len(calls) != 0 {
					t.Fatalf("invalid write reached API: %v %+v", err, calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantCalls := 1
			if tc.wantRead {
				wantCalls++
			}
			if len(calls) != wantCalls {
				t.Fatalf("unexpected calls %+v", calls)
			}
			write := calls[len(calls)-1]
			if write.method != "PUT" || strings.Trim(write.ifMatch, "\"") != tc.wantRevision {
				t.Fatalf("wrong precondition: %+v", write)
			}
		})
	}
}

func TestDelegationRecordAndLegacyAliasSubmitEvidenceOnly(t *testing.T) {
	for _, args := range [][]string{{"delegations", "record"}, {"delegate"}} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			var calls []spCall
			spServer(t, &calls, map[string]string{"POST /api/v1/a2a/delegations": a2aDelegationJSON})
			args = append(args, "--caller", "tutor", "--callee", "research", "--task", "research")
			if _, err := runSP(t, "", a2aCmd(), args...); err != nil {
				t.Fatal(err)
			}
			if len(calls) != 1 || calls[0].path != "/api/v1/a2a/delegations" || calls[0].method != "POST" {
				t.Fatalf("unexpected execution path: %+v", calls)
			}
		})
	}
}
