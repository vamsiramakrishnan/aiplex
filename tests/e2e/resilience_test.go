//go:build e2e

package e2e

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// The primary fails before the response is committed, then recovers. A request
// budget counts every complete provider exchange, including explicit rejections.
// The usage ledger groups attempts by the client's logical request.
func TestResilienceProviderRecovery(t *testing.T) {
	scale := 1
	if raw := os.Getenv("AIPLEX_RESILIENCE_SCALE"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			t.Fatal("AIPLEX_RESILIENCE_SCALE must be between 1 and 100")
		}
		scale = n
	}
	var failures atomic.Int64
	var offline atomic.Bool
	primary := new(devstack.MockModels)
	server, origin, err := devstack.Listen(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			failures.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"maintenance"}}`))
			return
		}
		primary.ServeHTTP(w, r)
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	path := filepath.Join(t.TempDir(), "resilience.db")
	e, _ := budgetEnv(t, func(o *devstack.Options) {
		o.ExtraOrigins = append(o.ExtraOrigins, origin)
		// Leave room for 3,200 calls plus setup and probes within one
		// minute. The independent request budget still counts each attempt.
		o.Env = append(o.Env, "AIPLEX_STORAGE_BACKEND=sqlite", "AIPLEX_SQLITE_PATH="+path,
			"AIPLEX_CALLER_RATE_LIMIT_RPM=4000")
	})
	surface, _, err := devstack.SurfaceSpec(devstack.SeedSurface, "mock", origin, devstack.MockModel)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.api.Upsert(t.Context(), "/api/v1/llm/surfaces/local-models", surface); err != nil {
		t.Fatal(err)
	}
	e.mustCLI("access-points", "apply", "-f", writeFile(t, "drill.yaml", `id: drill
caller_kinds: [user]
models:
  - name: mock-gpt
    backends:
      - {surface_ref: local-models, native_model: mock-gpt}
      - {surface_ref: local-models-b, native_model: mock-gpt}
    routing:
      retry: {max_attempts: 2, base_backoff_ms: 5, max_backoff_ms: 10}
      breaker: {disabled: true}
`))
	const workers, rounds = 4, 4
	const phaseSize = workers * rounds
	// Two primary failures and one fallback while offline, one exchange
	// after recovery. Anchor the counter away from wall-clock boundaries.
	budget := 4 * phaseSize * scale
	anchor := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	e.mustCLI("budgets", "create", "drill", "--unit", "requests", "--amount", strconv.Itoa(budget), "--window", "6h", "--anchor", anchor, "--access-point", "drill")

	const endpoint = "/ap/drill/v1/chat/completions"
	const body = `{"model":"mock-gpt","messages":[{"role":"user","content":"check"}]}`
	// Force a real write error in this test's temporary database only.
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), `CREATE TRIGGER reject_admit BEFORE INSERT ON quota_records WHEN NEW.kind='attempt'
		BEGIN SELECT RAISE(ABORT, 'internal-drill-detail'); END`); err != nil {
		t.Fatal(err)
	}
	res := e.post(endpoint, body, "X-Client-Request-Id", "admission-outage")
	if res.Status != 503 || res.Header.Get("X-Aiplex-Attempts") != "0" || strings.Contains(res.Body, "internal-drill-detail") || len(primary.Requests())+len(e.stack.ModelsB.Requests()) != 0 {
		t.Fatalf("admission outage must fail closed: %d %.300s", res.Status, res.Body)
	}
	if _, err := db.ExecContext(t.Context(), "DROP TRIGGER reject_admit"); err != nil {
		t.Fatal(err)
	}
	want := make(map[string]string, 2*phaseSize*scale)
	for _, down := range []bool{true, false} {
		offline.Store(down)
		outcomes := "local-models:ok"
		if down {
			outcomes = "local-models:unavailable,local-models:unavailable,local-models-b:ok"
		}
		ids := make([]string, phaseSize*scale)
		durations := make([]time.Duration, len(ids))
		for i := range ids {
			ids[i] = fmt.Sprintf("drill-%t-%d", down, i)
			want[ids[i]] = outcomes
		}
		var wg sync.WaitGroup
		for worker := range workers {
			wg.Go(func() {
				for i := worker; i < len(ids); i += workers {
					started := time.Now()
					headers := map[string]string{"X-Client-Request-Id": ids[i]}
					if err := e.api.Do(t.Context(), "POST", endpoint, headers, json.RawMessage(body), nil); err != nil {
						t.Errorf("%s: %v", ids[i], err)
						return
					}
					durations[i] = time.Since(started)
				}
			})
		}
		wg.Wait()
		if t.Failed() {
			return
		}
		slices.Sort(durations)
		t.Logf("primary offline=%t requests=%d p50=%v p95=%v max=%v", down, len(ids),
			durations[(len(ids)-1)/2], durations[(len(ids)*95-1)/100], durations[len(ids)-1])
	}
	// Ledger writes finish asynchronously. Wait for the outage and all
	// completed requests before restarting, then inspect them via the API.
	eventually(t, 15*time.Second, func() error {
		var n int
		if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM usage_ledger_records WHERE access_point_id='drill'").Scan(&n); err != nil {
			return err
		}
		if n != len(want)+1 {
			return fmt.Errorf("stored %d records, want %d", n, len(want)+1)
		}
		return nil
	})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.stack.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}
	verifyDrillLedger(t, e, want)
	status := budgetStatusOf(t, e.mustCLI("budgets", "status", "drill", "-o", "json"))
	if status["spent"] != strconv.Itoa(budget) || status["remaining"] != "0" {
		t.Fatalf("budget after restart: %v", status)
	}
	if r := e.post(endpoint, body); r.Status != 429 || r.Header.Get("X-Aiplex-Attempts") != "0" ||
		r.Header.Get("X-Aiplex-Error-Code") != "QUOTA_BUDGET_EXHAUSTED" {
		t.Fatalf("budget denial after restart: %d %.300s", r.Status, r.Body)
	}
	if failures.Load() != int64(2*phaseSize*scale) || len(primary.Requests()) != phaseSize*scale || len(e.stack.ModelsB.Requests()) != phaseSize*scale {
		t.Fatalf("failed %d, recovered %d, fallback %d", failures.Load(), len(primary.Requests()), len(e.stack.ModelsB.Requests()))
	}
	t.Logf("%d requests, %d provider attempts, budget enforced across restart", 2*phaseSize*scale, budget)
}

func verifyDrillLedger(t *testing.T, e *env, want map[string]string) {
	t.Helper()
	var outage bool
	for cursor := ""; ; {
		var page usageledger.Page
		path := "/api/v1/usage/records?access_point_id=drill&limit=200&cursor=" + url.QueryEscape(cursor)
		if err := e.api.Do(t.Context(), "GET", path, nil, nil, &page); err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Records {
			if r.ClientRequestID == "admission-outage" && !outage && r.HTTPStatus == 503 {
				outage = true
				continue
			}
			if outcomes, ok := want[r.ClientRequestID]; !ok || r.Status != usageledger.StatusOK || outcomes != attemptOutcomes(r) {
				t.Fatalf("request %s (%d): got %s, want %s", r.ClientRequestID, r.HTTPStatus, attemptOutcomes(r), outcomes)
			}
			delete(want, r.ClientRequestID)
		}
		if page.NextCursor == "" {
			break
		}
		if len(page.Records) == 0 || page.NextCursor == cursor {
			t.Fatal("usage pagination stalled")
		}
		cursor = page.NextCursor
	}
	if !outage || len(want) != 0 {
		t.Fatalf("outage recorded=%t, missing successful requests=%d", outage, len(want))
	}
}
