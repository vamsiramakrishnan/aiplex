package main

import (
	"encoding/json"
	"strings"
	"testing"
)

const sandboxCLIReceipt = `{"id":"lease-1","generation":2,"receipt":{"id":"receipt-1","runtime_id":"rt-1","outcome":"destroyed","cpu_millis_seconds":0}}`

func TestSandboxPolicyPinsAndReadsRevision(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/sandboxes/policy": `{"max_concurrent":2,"revision":5}`,
		"PUT /api/v1/sandboxes/policy": `{"max_concurrent":3,"revision":6}`,
	})
	output = "json"
	for _, tc := range []struct {
		spec    string
		flags   []string
		wantRev string
		n       int
	}{
		{"max_concurrent: 3\nrevision: 0", nil, "0", 1},
		{`{"max_concurrent":3}`, []string{"--expected-revision", "0"}, "0", 1},
		{`{"max_concurrent":3,"revision":4}`, nil, "4", 1},
		{`{"max_concurrent":3}`, nil, "5", 2},
	} {
		calls = nil
		out, err := runSP(t, tc.spec, sandboxesCmd(), append([]string{"policy", "apply", "-f", "-"}, tc.flags...)...)
		if err != nil || !json.Valid([]byte(out)) || len(calls) != tc.n {
			t.Fatal(out, err, calls)
		}
		put := lastPut(t, calls)
		if put.ifMatch != tc.wantRev || !strings.Contains(put.body, `"max_concurrent":3`) || strings.Contains(put.body, "revision") {
			t.Fatal(put)
		}
	}
	calls = nil
	for _, spec := range []string{`{"revision":4}`, `{"tenant_id":"other"}`, `{"max_mem_mib":4}`} {
		if _, err := runSP(t, spec, sandboxesCmd(), "policy", "apply", "-f", "-", "--expected-revision", "2"); err == nil || len(calls) > 0 {
			t.Fatal(spec, err, calls)
		}
	}
}

func TestSandboxInspectAndReconcile(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/sandboxes/leases":         `{"leases":[{"id":"lease-1","state":"unknown","actor":"alice"}]}`,
		"GET /api/v1/sandboxes/leases/lease-1": sandboxCLIReceipt,
		"POST /api/v1/sandboxes/reconcile":     sandboxCLIReceipt,
	})
	out, err := runSP(t, "", sandboxesCmd(), "list")
	if err != nil || !strings.Contains(out, "alice") || !strings.Contains(out, "unknown") {
		t.Fatal(out, err)
	}
	out, err = runSP(t, "", sandboxesCmd(), "get", "lease-1")
	if err != nil || !strings.Contains(out, "CPU millicore-seconds: 0") || !strings.Contains(out, "Storage byte-seconds: "+spUnknown) {
		t.Fatal(out, err)
	}
	calls = nil
	if _, err = runSP(t, sandboxCLIReceipt, sandboxesCmd(), "reconcile", "-f", "-"); err == nil || len(calls) > 0 {
		t.Fatal("accepted without confirmation", err, calls)
	}
	for _, bad := range []string{
		strings.ReplaceAll(sandboxCLIReceipt, "destroyed", "unknown"),
		strings.ReplaceAll(sandboxCLIReceipt, "rt-1", ""),
		strings.ReplaceAll(sandboxCLIReceipt, `"generation":2`, `"generation":0`),
		strings.ReplaceAll(sandboxCLIReceipt, "runtime_id", "actor"),
	} {
		if _, err = runSP(t, bad, sandboxesCmd(), "reconcile", "-f", "-", "--yes"); err == nil || len(calls) > 0 {
			t.Fatal(bad, err, calls)
		}
	}
	output = "json"
	out, err = runSP(t, sandboxCLIReceipt, sandboxesCmd(), "reconcile", "-f", "-", "--yes")
	if err != nil || !json.Valid([]byte(out)) || len(calls) != 1 || !strings.Contains(calls[0].body, `"generation":2`) || strings.Contains(out, "storage_bytes_seconds") {
		t.Fatal(out, err, calls)
	}
}

func TestSandboxAdmissionShowsExistingLease(t *testing.T) {
	for _, tc := range []struct{ resp, want string }{
		{`{"state":"admitted"}`, "No capacity reserved"},
		{`{"state":"active","id":"existing"}`, "Sandbox existing"},
	} {
		var calls []spCall
		spServer(t, &calls, map[string]string{"POST /api/v1/sandboxes/admit": tc.resp})
		out, err := runSP(t, `{"attempt_id":"build"}`, sandboxesCmd(), "admit", "-f", "-")
		if err != nil || !strings.Contains(out, tc.want) || len(calls) != 1 {
			t.Fatal(out, err, calls)
		}
	}
}

func TestSandboxIncompleteListIsNotEmpty(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/sandboxes/leases": `{}`})
	if out, err := runSP(t, "", sandboxesCmd(), "list"); err == nil || strings.Contains(out, "No outstanding") {
		t.Fatalf("misreported an invalid response: %q, %v", out, err)
	}
}
