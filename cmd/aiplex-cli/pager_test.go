package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPaginateCursorDetectsCycleAndReportsResumeCursor(t *testing.T) {
	pages := []string{"c1", "c2", "c1"}
	var got []string
	idx := 0
	state, err := paginateCursor(
		pagerOptions{InitialCursor: "", MaxPages: 10},
		func(cursor string) (string, string, error) {
			next := pages[idx]
			idx++
			return next, next, nil
		},
		func(page string) error {
			got = append(got, page)
			return nil
		},
	)
	if !errors.Is(err, errPagerCursorCycle) {
		t.Fatalf("expected errPagerCursorCycle, got %v", err)
	}
	if !state.StoppedEarly || state.Pages != 3 || state.LastCursor != "c2" || state.NextCursor != "c1" || len(got) != 3 {
		t.Fatalf("unexpected state=%+v got=%v", state, got)
	}
}

func TestPaginateCursorEnforcesMaxPagesAndPreservesResumeCursor(t *testing.T) {
	var calls int
	state, err := paginateCursor(
		pagerOptions{InitialCursor: "start", MaxPages: 2},
		func(cursor string) (string, string, error) {
			calls++
			if calls == 1 {
				return "p2", "p2", nil
			}
			return "p3", "p3", nil
		},
		func(page string) error {
			return nil
		},
	)
	if !errors.Is(err, errPagerMaxPages) {
		t.Fatalf("expected errPagerMaxPages, got %v", err)
	}
	if !state.StoppedEarly || state.Pages != 2 || state.NextCursor != "p3" {
		t.Fatalf("unexpected state: %+v", state)
	}
}

func TestPaginateCursorReportsPartialProgressOnMidStreamError(t *testing.T) {
	boom := errors.New("backend read failed")
	calls := 0
	state, err := paginateCursor(
		pagerOptions{InitialCursor: "", MaxPages: 10},
		func(cursor string) (string, string, error) {
			calls++
			if calls == 1 {
				return "cur-2", "cur-2", nil
			}
			return "", "", boom
		},
		func(page string) error {
			return nil
		},
	)
	if !errors.Is(err, boom) {
		t.Fatalf("expected boom, got %v", err)
	}
	if !state.StoppedEarly || state.Pages != 1 || state.NextCursor != "cur-2" {
		t.Fatalf("unexpected state: %+v", state)
	}
}

func TestUsageBackfillDetectsCursorCycleAndMidStreamResume(t *testing.T) {
	var mode string
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/usage/backfill" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		n := hits.Add(1)
		if n == 1 {
			_, _ = w.Write([]byte(`{"scanned":2,"eligible":1,"updated":0,"dry_run":true,"totals":[{"currency":"USD","basis":"estimated","amount":"1500","scale":6,"records":1}],"next_cursor":"cur-1"}`))
			return
		}
		if mode == "error" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"USAGE_UNAVAILABLE","message":"ledger busy"}`))
			return
		}
		_, _ = w.Write([]byte(`{"scanned":1,"eligible":1,"updated":0,"dry_run":true,"totals":[{"currency":"USD","basis":"estimated","amount":"500","scale":6,"records":1}],"next_cursor":"cur-1"}`))
	}))
	t.Cleanup(srv.Close)
	prevURL, prevTok, prevOut := apiURL, token, output
	apiURL, token, output = srv.URL, "t", "table"
	t.Cleanup(func() { apiURL, token, output = prevURL, prevTok, prevOut })

	// 1. Cycle detection reports partial totals and stops.
	mode = "cycle"
	hits.Store(0)
	cmd := usagePricesBackfillCmd()
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--since", "24h", "--dry-run"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "already returned") {
		t.Fatalf("expected cycle error, got %v (stderr=%s)", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "Partial progress across 2 page(s) before stopping: scanned 3 records; 2 would be updated.") || !strings.Contains(stderr.String(), "USD 0.002000") {
		t.Errorf("missing partial totals in stderr:\n%s", stderr.String())
	}

	// 2. Mid-stream error reports partial totals AND resume cursor.
	mode = "error"
	hits.Store(0)
	stderr.Reset()
	cmd = usagePricesBackfillCmd()
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--since", "24h", "--dry-run"})
	err = cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "ledger busy") {
		t.Fatalf("expected mid-stream error, got %v", err)
	}
	if !strings.Contains(stderr.String(), "Resume with: aiplex usage prices backfill --cursor cur-1") {
		t.Errorf("missing resume cursor in stderr:\n%s", stderr.String())
	}
}

func TestLLMBatchesAllDetectsCursorCycleAndReportsResumeCursor(t *testing.T) {
	var mode string
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/llm/batches" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		n := hits.Add(1)
		if n == 1 {
			_, _ = w.Write([]byte(`{"batches":[{"batch_id":"b-1","surface_id":"openai","provider":"openai","state":"settled","provider_status":"completed"}],"next_cursor":"cur-a"}`))
			return
		}
		if mode == "error" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"INTERNAL","message":"boom"}`))
			return
		}
		_, _ = w.Write([]byte(`{"batches":[{"batch_id":"b-2","surface_id":"openai","provider":"openai","state":"open","provider_status":"in_progress"}],"next_cursor":"cur-a"}`))
	}))
	t.Cleanup(srv.Close)
	prevURL, prevTok, prevOut := apiURL, token, output
	apiURL, token, output = srv.URL, "t", "table"
	t.Cleanup(func() { apiURL, token, output = prevURL, prevTok, prevOut })

	// 1. Cycle detection reports partial progress and stops.
	mode = "cycle"
	hits.Store(0)
	cmd := llmxBatchesCmd()
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"list", "--all", "--limit", "1"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "already returned") {
		t.Fatalf("expected cycle error, got %v", err)
	}
	if !strings.Contains(stderr.String(), "Partial progress: fetched 2 batch(es) across 2 page(s)") {
		t.Errorf("missing partial progress in stderr:\n%s", stderr.String())
	}

	// 2. Mid-stream error reports partial progress AND resume cursor.
	mode = "error"
	hits.Store(0)
	stderr.Reset()
	cmd = llmxBatchesCmd()
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"list", "--all", "--limit", "1"})
	err = cmd.Execute()
	if err == nil {
		t.Fatal("expected mid-stream error")
	}
	if !strings.Contains(stderr.String(), "Resume with: aiplex llm batches list --all --cursor cur-a") {
		t.Errorf("missing resume hint in stderr:\n%s", stderr.String())
	}
}

func TestLLMBatchesEmptyPageWithCursorDoesNotSayNoBatches(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/llm/batches": `{"batches":[],"next_cursor":"cur-next"}`,
	})
	out, err := captureStdout(t, func() error {
		_, e := runSP(t, "", llmxBatchesCmd(), "list")
		return e
	})
	if err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, out)
	}
	if strings.Contains(out, "No batches match.") {
		t.Errorf("empty page with cursor falsely claimed no batches:\n%s", out)
	}
	if !strings.Contains(out, "--cursor cur-next") {
		t.Errorf("missing continuation cursor:\n%s", out)
	}
	output = "json"
	jout, err := captureStdout(t, func() error {
		_, e := runSP(t, "", llmxBatchesCmd(), "list")
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	var page map[string]any
	if json.Unmarshal([]byte(jout), &page) != nil || page["next_cursor"] != "cur-next" {
		t.Fatalf("json lost next_cursor: %s", jout)
	}
}
