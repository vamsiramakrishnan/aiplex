package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"

	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
)

func stubReconcileSessions(t *testing.T, fn func(context.Context, string, int) (secrets.SessionReport, error)) {
	t.Helper()
	t.Setenv("AIPLEX_CONTEXT", "")
	old := reconcileSessions
	t.Cleanup(func() { reconcileSessions = old })
	reconcileSessions = fn
}

func TestReconcileSessionsCLIRequiresExplicitScopeAndLimit(t *testing.T) {
	t.Setenv("GOOGLE_CLOUD_PROJECT", "ambient-project")
	stubReconcileSessions(t, func(context.Context, string, int) (secrets.SessionReport, error) {
		t.Fatal("invalid request started cloud initialization")
		return secrets.SessionReport{}, nil
	})
	for _, flags := range [][]string{
		{}, {"--project", "short"}, {"--project", "001"}, {"--project", "project-"},
		{"--project", "projects/private-value"}, {"--project", "example-project", "--project", "different-project"},
		{"--project", "example-project", "--apply"}, {"--project", "example-project", "--max-destroy", "1"},
		{"--project", "example-project", "--apply=false", "--max-destroy", "1"},
		{"--project", "example-project", "--apply=private-value", "--max-destroy", "1"},
		{"--project", "example-project", "--apply", "--max-destroy", "1", "--max-destroy", "2"},
		{"--project", "example-project", "--apply", "--max-destroy", "0"},
		{"--project", "example-project", "--apply", "--max-destroy", "-1"},
		{"--project", "example-project", "--apply", "--max-destroy", "10001"},
		{"--project", "example-project", "--apply", "--max-destroy", "0x20"},
	} {
		stdout, stderr, code := gpRun(t, append([]string{"identity", "reconcile-sessions"}, flags...)...)
		if code != exitUsage || stdout != "" || strings.Contains(stderr, "private-value") {
			t.Fatalf("%q: code=%d out=%q err=%q", flags, code, stdout, stderr)
		}
	}
}

func TestReconcileSessionsCLIReportsAggregateCounts(t *testing.T) {
	var projects []string
	var limits []int
	stubReconcileSessions(t, func(_ context.Context, project string, limit int) (secrets.SessionReport, error) {
		projects = append(projects, project)
		limits = append(limits, limit)
		return secrets.SessionReport{Sessions: 4, Empty: 1, Active: 8, Pending: 1, Eligible: 2, Skipped: 1, Complete: true}, nil
	})
	for _, tc := range []struct {
		project, format, contains string
		limit                     int
		flags                     []string
	}{
		{"example-project", "table", "audit", 0, nil},
		{"123456789012", "json", `"mode": "apply"`, 1, []string{"--apply", "--max-destroy", "1"}},
		{"example-project", "yaml", "mode: apply", 10000, []string{"--max-destroy=10000", "--apply"}},
	} {
		args := []string{"identity", "reconcile-sessions", "--project", tc.project, "-o", tc.format}
		out, stderr, code := gpRun(t, append(args, tc.flags...)...)
		if code != exitOK || stderr != "" || !strings.Contains(out, tc.contains) || strings.Contains(out, tc.project) || !strings.Contains(strings.ToLower(out), "pending") || !strings.Contains(strings.ToLower(out), "empty") {
			t.Fatalf("format=%s code=%d out=%q err=%q", tc.format, code, out, stderr)
		}
		if len(projects) != 1 || projects[0] != tc.project || limits[0] != tc.limit {
			t.Fatalf("unexpected requests %v %v", projects, limits)
		}
		projects, limits = nil, nil
	}
}

func TestReconcileSessionsCLIPreservesPartialReport(t *testing.T) {
	oldDebug := debug
	t.Cleanup(func() { debug = oldDebug })
	for _, tc := range []struct {
		complete bool
		failed   int
		err      error
	}{
		{false, 0, nil}, {true, 1, nil}, {false, 0, errors.New("private-value")},
	} {
		stubReconcileSessions(t, func(context.Context, string, int) (secrets.SessionReport, error) {
			return secrets.SessionReport{Sessions: 12, Destroyed: 2, Scheduled: 1, Failed: tc.failed, Complete: tc.complete}, tc.err
		})
		out, stderr, code := gpRun(t, "identity", "reconcile-sessions", "--project", "example-project", "--apply", "--max-destroy", "5", "-o", "json", "--debug")
		var report secrets.SessionReport
		if code != exitError || strings.Contains(out+stderr, "private-value") || json.Unmarshal([]byte(out), &report) != nil ||
			report.Sessions != 12 || report.Destroyed != 2 || report.Scheduled != 1 || report.Complete != tc.complete || report.Failed != tc.failed {
			t.Fatalf("code=%d out=%q err=%q", code, out, stderr)
		}
	}
}

func TestReconcileSessionsCLIPassesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	stubReconcileSessions(t, func(c context.Context, _ string, _ int) (secrets.SessionReport, error) {
		if !errors.Is(c.Err(), context.Canceled) {
			t.Fatal("operator cancellation was lost")
		}
		return secrets.SessionReport{}, c.Err()
	})
	cmd := identityCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"reconcile-sessions", "--project", "example-project"})
	if cmd.ExecuteContext(ctx) == nil {
		t.Fatal("cancelled scan returned success")
	}
}

func TestReconcileSessionsCLINamesFailureKindOnly(t *testing.T) {
	for _, tc := range []struct {
		err   error
		want  string
		table bool
	}{
		{&secrets.SessionError{Kind: secrets.SessionListFailed, Code: codes.PermissionDenied}, "list request failed (PermissionDenied)", false},
		{&secrets.SessionError{Kind: secrets.SessionIncomplete}, "one or more sessions failed", true},
		{fmt.Errorf("private-value: %w", &secrets.SessionError{Kind: secrets.SessionAmbiguousHistory}), "ambiguous history", false},
	} {
		stubReconcileSessions(t, func(context.Context, string, int) (secrets.SessionReport, error) {
			return secrets.SessionReport{Sessions: 3, Failed: 2, Failures: secrets.SessionFailures{Read: 1, Ambiguous: 1}}, tc.err
		})
		out, stderr, code := gpRun(t, "identity", "reconcile-sessions", "--project", "example-project", "--debug")
		if code != exitError || !strings.Contains(stderr, "did not finish successfully: "+tc.want) || strings.Contains(out+stderr, "private-value") {
			t.Fatalf("code=%d out=%q err=%q", code, out, stderr)
		}
		if !strings.Contains(out, "Failed: read") || !strings.Contains(out, "Failed: ambiguous") {
			t.Fatalf("failure kinds missing from table: %q", out)
		}
	}
	stubReconcileSessions(t, func(context.Context, string, int) (secrets.SessionReport, error) {
		return secrets.SessionReport{Sessions: 1, Failed: 1, Failures: secrets.SessionFailures{Destroy: 1}}, &secrets.SessionError{Kind: secrets.SessionIncomplete}
	})
	out, _, _ := gpRun(t, "identity", "reconcile-sessions", "--project", "example-project", "-o", "json")
	var report secrets.SessionReport
	if json.Unmarshal([]byte(out), &report) != nil || report.Failures.Destroy != 1 || !strings.Contains(out, `"destroy": 1`) {
		t.Fatalf("json failures: %q", out)
	}
}
