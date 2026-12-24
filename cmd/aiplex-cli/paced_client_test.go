package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// recordPauses replaces the waiting for the rate limit.
func recordPauses(t *testing.T) *[]time.Duration {
	t.Helper()
	var pauses []time.Duration
	wait := waitForRateLimit
	waitForRateLimit = func(_ context.Context, d time.Duration) error {
		pauses = append(pauses, d)
		return nil
	}
	t.Cleanup(func() { waitForRateLimit = wait })
	return &pauses
}

func TestExportAndImportWaitForTheRateLimit(t *testing.T) {
	api := newTenantAPI(t)
	pauses := recordPauses(t)
	refused := map[string]bool{}
	api.answer = func(w http.ResponseWriter, r *http.Request) bool {
		request := r.Method + " " + r.URL.Path
		if refused[request] {
			return false
		}
		refused[request] = true
		w.Header().Set("Retry-After", "7")
		http.Error(w, `{"code":"RATE_LIMITED","message":"slow down"}`, http.StatusTooManyRequests)
		return true
	}
	pausedOnceEach := func(said string) {
		t.Helper()
		if len(refused) == 0 || len(*pauses) != len(refused) || strings.Count(said, "The API's rate limit is reached. Waiting 7s.\n") != len(refused) {
			t.Errorf("%d kinds of requests, pauses %v:\n%s", len(refused), *pauses, said)
		}
		clear(refused)
		*pauses = nil
	}

	bundle := teamBundle(t)
	report, said, err := importBundle(t, bundle, "--dry-run")
	if err != nil || report.Created != 18 {
		t.Fatalf("%v\n%+v", err, report)
	}
	pausedOnceEach(said)
	if report, said, err = importBundle(t, bundle); err != nil || report.Created != 18 {
		t.Fatalf("%v\n%+v", err, report)
	}
	pausedOnceEach(said)
	exported, said := exportBundle(t)
	pausedOnceEach(said)
	// The repeated writes were complete.
	if report, _, err = importBundle(t, exported); err != nil || report.Unchanged != 18 {
		t.Fatalf("%v\n%+v", err, report)
	}
}

func TestPacedClientRepeatsNothingElse(t *testing.T) {
	pauses := recordPauses(t)
	answers := []int{http.StatusTooManyRequests, http.StatusServiceUnavailable}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(answers[0]) // without Retry-After
		answers = answers[1:]
	}))
	defer srv.Close()
	oldURL := apiURL
	apiURL = srv.URL
	defer func() { apiURL = oldURL }()

	out, err := runSP(t, "", exportCmd())
	if err == nil || !strings.Contains(err.Error(), "503") || len(answers) != 0 {
		t.Errorf("%v with %v left\n%s", err, answers, out)
	}
	if !slices.Equal(*pauses, []time.Duration{time.Second}) {
		t.Errorf("pauses %v", *pauses)
	}
}

func TestPauseEndsWithTheCommand(t *testing.T) {
	ctx, interrupt := context.WithCancel(t.Context())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	oldURL, wait := apiURL, waitForRateLimit
	apiURL = srv.URL
	waitForRateLimit = func(ctx context.Context, d time.Duration) error {
		interrupt()
		return wait(ctx, d)
	}
	defer func() { apiURL, waitForRateLimit = oldURL, wait }()

	cmd := exportCmd()
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetErr(io.Discard)
	cmd.SetArgs(nil)
	if err := cmd.ExecuteContext(ctx); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}
