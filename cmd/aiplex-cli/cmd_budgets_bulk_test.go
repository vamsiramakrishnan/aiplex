package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// bulkAPI applies each idempotency key once, like the API.
type bulkAPI struct {
	t        *testing.T
	mu       sync.Mutex // held while a request is served
	runs     map[string][]aiplex.BulkAdjustmentItem
	granted  map[string]int // principal -> times granted
	requests []string       // keys in the order they arrived
	listener net.Listener
	// before answers a request instead of the API when it returns true.
	before func(w http.ResponseWriter, key string, n int) bool
	// cut drops the connection after the request was carried out.
	cut func(key string, n int) bool
}

func newBulkAPI(t *testing.T) *bulkAPI {
	t.Helper()
	api := &bulkAPI{t: t, runs: map[string][]aiplex.BulkAdjustmentItem{}, granted: map[string]int{}}
	srv := httptest.NewServer(api)
	api.listener = srv.Listener
	t.Cleanup(srv.Close)
	oldURL, oldToken, oldOutput, oldRetry := apiURL, token, output, bulkAdjustRetry
	apiURL, token, output = srv.URL, "admin", "table"
	bulkAdjustRetry.Backoff.Base, bulkAdjustRetry.Backoff.Max, bulkAdjustRetry.MaxAttempts = time.Millisecond, time.Millisecond, 20
	t.Cleanup(func() { apiURL, token, output, bulkAdjustRetry = oldURL, oldToken, oldOutput, oldRetry })
	return api
}

func (a *bulkAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/v1/budgets/seat/adjustments:bulk" {
		http.NotFound(w, r) // explaining a refusal reads other routes
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var req aiplex.BulkAdjustmentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		a.t.Error(err)
	}
	a.requests = append(a.requests, req.IdempotencyKey)
	if a.before != nil && a.before(w, req.IdempotencyKey, len(a.requests)) {
		return
	}
	resp := aiplex.BulkAdjustmentResponse{BudgetID: "seat", IdempotencyKey: req.IdempotencyKey, DryRun: req.DryRun, Total: len(req.Items)}
	prior, replay := a.runs[req.IdempotencyKey]
	if replay && !reflect.DeepEqual(prior, req.Items) {
		bulkRefusal(w, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "idempotency_key was already used with a different request payload")
		return
	}
	resp.Replayed = replay
	check := req.DryRun && !replay
	for i, it := range req.Items {
		var row aiplex.BulkAdjustmentRowResponse
		row.Row, row.ScopeKey, row.Amount = i, "principal:"+it.PrincipalID, it.Amount
		switch {
		case it.Amount == "bad" && check:
			row.Status, row.Error = "invalid", "bad amount"
			resp.Failed++
			resp.Invalid++
		case it.Amount == "bad":
			row.Status, row.Error = "failed", "bad amount"
			resp.Failed++
		case check:
			row.Status = "valid"
			resp.Valid++
		default:
			row.Status = "applied"
			resp.Applied++
			if !replay {
				a.granted[it.PrincipalID]++
			}
		}
		resp.Results = append(resp.Results, row)
	}
	if !req.DryRun {
		a.runs[req.IdempotencyKey] = req.Items
	}
	if a.cut != nil && a.cut(req.IdempotencyKey, len(a.requests)) {
		panic(http.ErrAbortHandler)
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func bulkRefusal(w http.ResponseWriter, status int, code, message string) {
	if code == "BULK_ADJUSTMENT_PENDING" {
		w.Header().Set("Retry-After", "300")
	}
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"code":%q,"message":%q}`, code, message)
}

func bulkItems(n int, bad ...int) []aiplex.BulkAdjustmentItem {
	items := make([]aiplex.BulkAdjustmentItem, n)
	for i := range items {
		items[i] = aiplex.BulkAdjustmentItem{PrincipalID: fmt.Sprintf("p%d", i), Amount: "1.00"}
	}
	for _, i := range bad {
		items[i].Amount = "bad"
	}
	return items
}

func bulkFile(t *testing.T, items []aiplex.BulkAdjustmentItem) string {
	t.Helper()
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "rows.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// adjust runs the command. A dropped connection does not show the race detector
// that the request was over before the test goes on; the lock does.
func (a *bulkAPI) adjust(path string, extra ...string) (string, error) {
	a.t.Helper()
	out, err := runSP(a.t, "", budgetsCmd(), append([]string{"bulk-adjust", "seat", "-f", path, "--mode", "top_up", "--unit", "cost"}, extra...)...)
	a.mu.Lock()
	defer a.mu.Unlock()
	return out, err
}

func (a *bulkAPI) mustHaveGrantedOnce(n int) {
	a.t.Helper()
	for i := range n {
		if got := a.granted[fmt.Sprintf("p%d", i)]; got != 1 {
			a.t.Fatalf("p%d granted %d times", i, got)
		}
	}
	if len(a.granted) != n {
		a.t.Fatalf("%d principals granted, want %d", len(a.granted), n)
	}
}

func TestBulkAdjustSplitsLargeFiles(t *testing.T) {
	api := newBulkAPI(t)
	path := bulkFile(t, bulkItems(20000))
	out, err := api.adjust(path, "--dry-run")
	if err != nil || !strings.Contains(out, "total=20000 applied=0 failed=0 valid=20000") || strings.Contains(out, "Idempotency key") {
		t.Fatal(err, out)
	}
	if len(api.requests) != 20 || len(api.granted) != 0 {
		t.Fatal(len(api.requests), len(api.granted))
	}
	api.requests = nil
	out, err = api.adjust(path, "--idempotency-key", "k")
	if err != nil || !strings.Contains(out, "Rows 1000-1999 of 20000: 1000 applied, 0 failed") || !strings.Contains(out, "applied=20000") {
		t.Fatal(err, out)
	}
	if len(api.requests) != 20 || api.requests[0] != "k" || api.requests[1] != "k/2" || api.requests[19] != "k/20" {
		t.Fatal(api.requests)
	}
	api.mustHaveGrantedOnce(20000)
}

func TestBulkAdjustReportsRowsByTheirPlaceInTheFile(t *testing.T) {
	api := newBulkAPI(t)
	path := bulkFile(t, bulkItems(2500, 7, 2001))
	out, err := api.adjust(path)
	if err == nil || err.Error() != "2 of 2500 rows were not applied" {
		t.Fatal(err)
	}
	if !strings.Contains(out, "2001") || !strings.Contains(out, "principal:p2001") || strings.Contains(out, "principal:p2000") {
		t.Fatal(out)
	}
	output = "json"
	out, err = api.adjust(path)
	if err == nil {
		t.Fatal("failed rows did not fail the command")
	}
	var resp aiplex.BulkAdjustmentResponse
	if err := json.Unmarshal([]byte(out[strings.Index(out, "\n{"):]), &resp); err != nil {
		t.Fatal(err, out)
	}
	if resp.Total != 2500 || resp.Applied != 2498 || resp.Failed != 2 || len(resp.Results) != 2500 || resp.Results[2001].Row != 2001 || resp.Results[2001].Status != "failed" {
		t.Fatalf("%+v", resp.Results[2001])
	}
}

func TestBulkAdjustAsksAgainUntilTheResultIsKnown(t *testing.T) {
	api := newBulkAPI(t)
	api.cut = func(key string, n int) bool { return key == "k/2" && n == 2 }
	api.before = func(w http.ResponseWriter, key string, n int) bool {
		if n != 3 {
			return false
		}
		bulkRefusal(w, http.StatusConflict, "BULK_ADJUSTMENT_PENDING", "no result yet")
		return true
	}
	out, err := api.adjust(bulkFile(t, bulkItems(2500)), "--idempotency-key", "k")
	if err != nil || !strings.Contains(out, "Rows 1000-1999 of 2500: no result yet") || !strings.Contains(out, "applied=2500") {
		t.Fatal(err, out)
	}
	if want := []string{"k", "k/2", "k/2", "k/2", "k/3"}; !reflect.DeepEqual(api.requests, want) {
		t.Fatal(api.requests)
	}
	api.mustHaveGrantedOnce(2500)
}

// A file of many parts can reach the rate limit of the API, which lasts longer
// than the command asks again.
func TestBulkAdjustWaitsForTheRateLimit(t *testing.T) {
	api := newBulkAPI(t)
	pauses := recordPauses(t)
	bulkAdjustRetry.MaxAttempts = 1
	api.before = func(w http.ResponseWriter, _ string, n int) bool {
		if n != 2 {
			return false
		}
		w.Header().Set("Retry-After", "60")
		bulkRefusal(w, http.StatusTooManyRequests, "RATE_LIMITED", "too many requests")
		return true
	}
	out, err := api.adjust(bulkFile(t, bulkItems(2500)), "--idempotency-key", "k")
	if err != nil || !strings.Contains(out, "The API's rate limit is reached. Waiting 1m0s.") || strings.Contains(out, "asking again") {
		t.Error(err, out)
	}
	if want := []time.Duration{time.Minute}; !slices.Equal(*pauses, want) {
		t.Errorf("waited %v, want %v", *pauses, want)
	}
	api.mustHaveGrantedOnce(2500)
}

// Whatever ends a run, repeating the command grants the rest and nothing twice.
func TestBulkAdjustContinuesWhereItStopped(t *testing.T) {
	refuse := func(status int, code string) func(http.ResponseWriter, string, int) bool {
		return func(w http.ResponseWriter, key string, _ int) bool {
			if key != "k/2" {
				return false
			}
			bulkRefusal(w, status, code, "stopped")
			return true
		}
	}
	for _, tc := range []struct {
		name   string
		before func(http.ResponseWriter, string, int) bool
		cut    func(string, int) bool
		says   string
	}{
		{"token expired", refuse(http.StatusForbidden, "FORBIDDEN"), nil, "Rows 1000-1999 were refused as a whole."},
		{"store down", refuse(http.StatusServiceUnavailable, "STORE_UNAVAILABLE"), nil, "Rows 1000-1999 have no confirmed result."},
		{"run interrupted", refuse(http.StatusConflict, "BULK_ADJUSTMENT_PENDING"), nil, "Rows 1000-1999 have no confirmed result."},
		{"answers lost", nil, func(key string, _ int) bool { return key == "k/2" }, "Rows 1000-1999 have no confirmed result."},
		{"answer lost, then refused", func(w http.ResponseWriter, _ string, n int) bool {
			if n != 3 {
				return false
			}
			bulkRefusal(w, http.StatusUnauthorized, "UNAUTHORIZED", "token expired")
			return true
		}, func(_ string, n int) bool { return n == 2 }, "Rows 1000-1999 have no confirmed result."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newBulkAPI(t)
			api.before, api.cut = tc.before, tc.cut
			path := bulkFile(t, bulkItems(2500))
			out, err := api.adjust(path, "--idempotency-key", "k")
			ce, ok := err.(*cliError)
			if !ok || ce.code == exitOK {
				t.Fatalf("%T %v", err, err)
			}
			report := strings.Join(ce.hints, "\n")
			for _, want := range []string{tc.says, "Rows 2000-2499 were not sent.", "run the same command with --idempotency-key k."} {
				if !strings.Contains(report, want) {
					t.Errorf("report lacks %q:\n%s", want, report)
				}
			}
			if later := strings.Contains(report, "the same command finishes it from") && strings.Contains(report, "(in 5m0s)"); later != (tc.name == "run interrupted") {
				t.Errorf("says when the run can be finished: %v\n%s", later, report)
			}
			if !strings.Contains(out, "total=2500 applied=1000") {
				t.Error(out)
			}
			for _, key := range api.requests {
				if key == "k/3" {
					t.Fatal("went on after a part without an answer")
				}
			}
			api.before, api.cut = nil, nil
			if out, err = api.adjust(path, "--idempotency-key", "k"); err != nil || !strings.Contains(out, "1000 applied, 0 failed by an earlier run") {
				t.Fatal(err, out)
			}
			api.mustHaveGrantedOnce(2500)
		})
	}
}

// Rows added to a file, or changed in it, must never grant earlier rows again.
func TestBulkAdjustRefusesAnEditedFileUnderTheSameKey(t *testing.T) {
	api := newBulkAPI(t)
	if _, err := api.adjust(bulkFile(t, bulkItems(1500)), "--idempotency-key", "k"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		items    []aiplex.BulkAdjustmentItem
		requests int
	}{
		{"rows added", bulkItems(2500), 2},
		{"first row changed", bulkItems(1500, 0), 2},
		{"cut to one request", bulkItems(900), 1},
	} {
		api.requests = nil
		_, err := api.adjust(bulkFile(t, tc.items), "--idempotency-key", "k")
		ce, ok := err.(*cliError)
		if !ok || ce.code != exitConflict || !strings.Contains(ce.msg, "different request payload") || len(api.requests) != tc.requests {
			t.Fatalf("%s: %T %v after %d requests", tc.name, err, err, len(api.requests))
		}
		if report := strings.Join(ce.hints, "\n"); !strings.Contains(report, "A new key applies every row of this file") || strings.Contains(report, "To continue") {
			t.Fatalf("%s: %s", tc.name, report)
		}
	}
	api.mustHaveGrantedOnce(1500)
}

// 2.2.0 sent a file as one request, however long. Its key is the key of part 1
// here, so the API takes part 1 for another request.
func TestBulkAdjustRecognisesAFileThat220Sent(t *testing.T) {
	refuseFrom := func(from, status int, code string) func(http.ResponseWriter, string, int) bool {
		return func(w http.ResponseWriter, _ string, n int) bool {
			if n >= from {
				bulkRefusal(w, status, code, "refused")
			}
			return n >= from
		}
	}
	for _, tc := range []struct {
		name     string
		sent     []aiplex.BulkAdjustmentItem // by 2.2.0
		before   func(http.ResponseWriter, string, int) bool
		cut      func(string, int) bool
		requests int
		err      string
		says     string
		never    string
	}{
		{name: "same file", sent: bulkItems(2500), requests: 2},
		{name: "same file, result not there yet", sent: bulkItems(2500), requests: 3, before: func(w http.ResponseWriter, _ string, n int) bool {
			if n == 2 {
				bulkRefusal(w, http.StatusConflict, "BULK_ADJUSTMENT_PENDING", "no result yet")
			}
			return n == 2
		}},
		{name: "same file, answer lost", sent: bulkItems(2500), requests: 3, cut: func(_ string, n int) bool { return n == 2 }},
		{name: "same file, interrupted", sent: bulkItems(2500), requests: 21, before: refuseFrom(2, http.StatusConflict, "BULK_ADJUSTMENT_PENDING"), err: "refused", says: "Rows 0-2499 have no confirmed result.", never: "were not sent"},
		{name: "another file", sent: bulkItems(2400), requests: 2, err: "different request payload", says: "A new key applies every row of this file", never: "To continue"},
		{name: "too long to ask", sent: bulkItems(2400), requests: 2, before: refuseFrom(2, http.StatusBadRequest, "INVALID_SPEC"), err: "different request payload", says: "A new key applies every row of this file", never: "To continue"},
	} {
		for _, dryRun := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, dry run %v", tc.name, dryRun), func(t *testing.T) {
				api := newBulkAPI(t)
				api.runs["k"], api.before, api.cut = tc.sent, tc.before, tc.cut
				args := []string{"--idempotency-key", "k"}
				if dryRun {
					args = append(args, "--dry-run")
				}
				out, err := api.adjust(bulkFile(t, bulkItems(2500)), args...)
				if tc.err == "" {
					if err != nil || !strings.Contains(out, "[replayed]): total=2500 applied=2500 failed=0") {
						t.Fatal(err, out)
					}
				} else {
					ce, ok := err.(*cliError)
					if !ok || ce.code != exitConflict || !strings.Contains(ce.msg, tc.err) {
						t.Fatalf("%T %v", err, err)
					}
					// A dry run leaves no rows in doubt.
					report := strings.Join(ce.hints, "\n")
					if strings.Contains(report, tc.never) || !strings.Contains(report, tc.says) && !(dryRun && strings.HasPrefix(tc.says, "Rows")) {
						t.Fatal(report)
					}
				}
				for _, key := range api.requests {
					if key != "k" {
						t.Fatal(api.requests)
					}
				}
				if len(api.requests) != tc.requests || len(api.granted) != 0 {
					t.Fatalf("%d requests, %d granted", len(api.requests), len(api.granted))
				}
			})
		}
	}
}

// A person who is in a file twice is most likely there by mistake, and the two
// rows can be in different requests.
func TestBulkAdjustRefusesTwoRowsForOneScope(t *testing.T) {
	twice := func(row func(*aiplex.BulkAdjustmentItem)) []aiplex.BulkAdjustmentItem {
		items := bulkItems(1500)
		items[1400] = aiplex.BulkAdjustmentItem{PrincipalID: "p3", Amount: "1.00"}
		row(&items[1400])
		return items
	}
	own := func(it *aiplex.BulkAdjustmentItem) { it.EntryID = "e-2" }
	approvals := twice(own)
	approvals[3].EntryID = "e-1"
	for _, tc := range []struct {
		name  string
		items []aiplex.BulkAdjustmentItem
		args  []string
		hint  bool // about two top-ups
		sent  bool
	}{
		{name: "same row", items: twice(func(*aiplex.BulkAdjustmentItem) {}), hint: true},
		{name: "dry run", items: twice(func(*aiplex.BulkAdjustmentItem) {}), args: []string{"--dry-run"}, hint: true},
		{name: "scope spelled out", items: twice(func(it *aiplex.BulkAdjustmentItem) { it.PrincipalID, it.ScopeKey = "", " principal:p3 " }), hint: true},
		{name: "one entry_id", items: twice(own), hint: true},
		{name: "two approvals", items: approvals, sent: true},
		{name: "two limits", items: approvals, args: []string{"--mode", "override_limit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newBulkAPI(t)
			_, err := api.adjust(bulkFile(t, tc.items), tc.args...)
			if tc.sent {
				if err != nil || api.granted["p3"] != 2 {
					t.Fatal(err, api.granted["p3"])
				}
				return
			}
			ce, ok := err.(*cliError)
			if !ok || ce.code != exitUsage || len(api.requests) != 0 {
				t.Fatalf("%T %v, %d requests", err, err, len(api.requests))
			}
			report := strings.Join(ce.hints, "\n")
			if !strings.Contains(report, `Rows 3 and 1400 are both for "p3".`) || strings.Contains(report, "set a different entry_id") != tc.hint {
				t.Fatal(report)
			}
		})
	}
}

func TestBulkAdjustSaysWhenTopUpsNeverExpire(t *testing.T) {
	const notice = "They count in every window until they are removed."
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{nil, true},
		{[]string{"--dry-run"}, true},
		{[]string{"--expires-in-seconds", "3600"}, false},
		{[]string{"--expires-at", "2099-01-01T00:00:00Z"}, false},
		{[]string{"--mode", "override_limit"}, false},
	} {
		api := newBulkAPI(t)
		told := false
		cmd := budgetsCmd()
		api.before = func(http.ResponseWriter, string, int) bool {
			told = strings.Contains(cmd.ErrOrStderr().(fmt.Stringer).String(), notice)
			return false
		}
		path := bulkFile(t, bulkItems(1))
		if _, err := runSP(t, "", cmd, append([]string{"bulk-adjust", "seat", "-f", path, "--mode", "top_up", "--unit", "cost"}, tc.args...)...); err != nil {
			t.Fatal(err)
		}
		if told != tc.want {
			t.Errorf("%v: told before the request %v, want %v", tc.args, told, tc.want)
		}
	}
}

// After an interruption a dry run tells applied rows from open and bad ones. To
// correct the file and send all of it under a new key would apply rows twice.
func TestBulkAdjustDryRunOfAnInterruptedRun(t *testing.T) {
	api := newBulkAPI(t)
	api.runs["k"] = bulkItems(1000)
	api.before = func(w http.ResponseWriter, key string, _ int) bool {
		if key != "k/2" {
			return false
		}
		_ = json.NewEncoder(w).Encode(aiplex.BulkAdjustmentResponse{BudgetID: "seat", DryRun: true, Total: 1000, Applied: 125, Valid: 874, Invalid: 1, Failed: 1})
		return true
	}
	out, err := api.adjust(bulkFile(t, bulkItems(2500)), "--idempotency-key", "k", "--dry-run")
	ce, ok := err.(*cliError)
	if !ok || ce.code != exitError || ce.msg != "1 of 2500 rows are not valid" || !strings.Contains(strings.Join(ce.hints, "\n"), "run only them, under a new --idempotency-key") {
		t.Fatalf("%T %v", err, err)
	}
	for _, want := range []string{
		"Rows 0-999 of 2500: 1000 applied, 0 failed by an earlier run",
		"Rows 1000-1999 of 2500: 874 valid, 1 invalid, 125 applied by an earlier run",
		"Rows 2000-2499 of 2500: 500 valid, 0 invalid",
		"total=2500 applied=1125 failed=1 valid=1374 invalid=1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	api.runs = nil
	_, err = api.adjust(bulkFile(t, bulkItems(10, 4)), "--dry-run")
	if ce, ok = err.(*cliError); !ok || ce.code != exitError || ce.msg != "1 of 10 rows are not valid" || len(ce.hints) != 0 {
		t.Fatalf("%T %v", err, err)
	}
}

func TestBulkAdjustChecksTheKeyLengthBeforeSending(t *testing.T) {
	api := newBulkAPI(t)
	key := strings.Repeat("k", 126)
	_, err := api.adjust(bulkFile(t, bulkItems(1001)), "--idempotency-key", key+"k")
	if err == nil || !strings.Contains(err.Error(), "at most 126 bytes") || len(api.requests) != 0 {
		t.Fatal(err, len(api.requests))
	}
	if _, err = api.adjust(bulkFile(t, bulkItems(1001)), "--idempotency-key", key); err != nil {
		t.Fatal(err)
	}
}

func TestBulkAdjustFailsAtOnceWhenNothingAnswers(t *testing.T) {
	newBulkAPI(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	apiURL = srv.URL
	srv.Close()
	bulkAdjustRetry.MaxAttempts = math.MaxInt
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := budgetsCmd()
	cmd.SetContext(ctx)
	_, err := runSP(t, "", cmd, "bulk-adjust", "seat", "-f", bulkFile(t, bulkItems(1)), "--mode", "top_up", "--unit", "cost")
	ce, ok := err.(*cliError)
	if !ok || ce.code != exitUnreachable || ctx.Err() != nil {
		t.Fatalf("%v %v", err, ctx.Err())
	}
	if strings.Contains(strings.Join(ce.hints, "\n"), "Rows ") {
		t.Fatalf("nothing was sent: %q", ce.hints)
	}
}

func TestBulkAdjustTellsUnsentRowsFromUnconfirmedOnes(t *testing.T) {
	api := newBulkAPI(t)
	api.before = func(w http.ResponseWriter, _ string, _ int) bool {
		w.Header().Set("Connection", "close")
		_ = api.listener.Close() // nobody accepts the second part
		return false
	}
	_, err := api.adjust(bulkFile(t, bulkItems(2500)), "--idempotency-key", "k")
	ce, ok := err.(*cliError)
	if !ok || ce.code != exitUnreachable {
		t.Fatalf("%T %v", err, err)
	}
	report := strings.Join(ce.hints, "\n")
	if !strings.Contains(report, "Rows 1000-2499 were not sent.") || strings.Contains(report, "no confirmed result") {
		t.Fatal(report)
	}
}
