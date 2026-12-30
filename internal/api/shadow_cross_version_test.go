//go:build e2e && shadowcompat

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Keep this test source compatible with v2.3.3. The runner copies it into an
// isolated checkout, so both servers execute their own handlers and decoders.
// No provider, scanner, cloud service or paid inference is used.
func TestShadowCrossVersion(t *testing.T) {
	dir := os.Getenv("AIPLEX_SHADOW_EVIDENCE")
	version := os.Getenv("AIPLEX_SHADOW_SERVER")
	phase := os.Getenv("AIPLEX_SHADOW_PHASE")
	if dir == "" || version == "" || phase == "" {
		t.Fatal("use tools/shadowcompat/run.py; evidence, server and phase are required")
	}
	ctx := context.Background()
	db, err := sqlstore.Open(ctx, sqlstore.DialectSQLite, os.Getenv("AIPLEX_SHADOW_DATABASE"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ledger := db.UsageLedger(24 * time.Hour)
	store := db.ModuleResources()
	f := quotaHostModelNew(t, true, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, quotaHostModelTerminal)
	}, nil)
	// One policy clock keeps budget windows and policy revisions identical
	// across processes. Use the real SQL quota store through both binaries.
	f.now, err = time.Parse(time.RFC3339, os.Getenv("AIPLEX_SHADOW_CLOCK"))
	if err != nil {
		t.Fatal(err)
	}
	f.identity = quotaHostTestIdentity(t, f.now, nil)
	f.host, err = NewQuotaHost(ctx, quotaHostModelConfig(f.now, true), db.QuotaStore(), func() time.Time { return f.now }, nil, &quotaHostTestBounds{input: 100, expiry: f.now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	f.handler.Quota = f.host
	// Reuse the real fixture's connection and quota host; persist resources and
	// ledger in the same SQLite database through upgrade and downgrade.
	surface, err := f.resources.Get(ctx, "tenant", "model-surface", "surface")
	if err != nil {
		t.Fatal(err)
	}
	surface.Revision = 0
	if old, e := store.Get(ctx, "tenant", surface.Kind, surface.ID); e == nil {
		surface.Revision = old.Revision
	}
	if _, err = store.Put(ctx, surface, surface.Revision); err != nil {
		t.Fatal(err)
	}
	f.resources, f.handler.Store = store, store
	f.handler.Ledger = usageledger.NewRecorder(ledger)
	t.Cleanup(f.handler.Ledger.Flush)
	prior, err := ledger.List(ctx, "tenant", usageledger.Query{Limit: usageledger.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	settledBefore := 0
	recovered := map[string]quotaplex.Vector{}
	for _, record := range prior.Records {
		if record.Source != usageledger.SourceManaged || record.HTTPStatus != 200 || record.QuotaAttemptID == "" {
			continue
		}
		info := quotaHostModelAttempt(t, f, record.QuotaAttemptID)
		if info.Decision.State != "settled" || info.Actual["usd"] != 14 || info.Actual["uncached_input_tokens"] != 2 {
			t.Fatalf("durable quota recovery changed: %+v", info)
		}
		settledBefore++
		recovered[record.QuotaAttemptID] = info.Actual
	}
	if want := map[string]int{"baseline": 0, "upgrade": 1, "rollback": 4, "reupgrade": 5}[phase]; settledBefore != want {
		t.Fatalf("recovered %d settled requests on %s, want %d", settledBefore, phase, want)
	}
	recovery, err := json.MarshalIndent(recovered, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, phase+"-recovered-quota.json"), recovery, 0600); err != nil {
		t.Fatal(err)
	}
	putHookPolicy(t, store, hookPolicySpec)
	u := NewUsageHandler(ledger, f.handler.Tenant, false)
	router := chi.NewRouter()
	router.Get("/api/v1/inspection/preview", f.handler.PreviewInspection)
	router.Get("/api/v1/usage/records", u.ListRecords)
	router.Get("/api/v1/usage/records/{id}", u.GetRecord)
	router.Get("/api/v1/usage/requests/{id}/explanation", u.ExplainRequest)
	router.Post("/api/v1/usage/productivity", u.PostProductivity)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		access := adminAccess(f.identity.PrincipalID)
		c := context.WithValue(f.signedIn(r.Context()), keyWIFAccess, access)
		router.ServeHTTP(w, r.WithContext(c))
	}))
	t.Cleanup(server.Close)
	shadow := `{"id":"compat-shadow","mode":"shadow","scope":{"kind":"tenant"},"hooks":[{"id":"would-block","type":"redact","phases":["request","response"],"redact":{"rules":[{"id":"email","builtin":"email","action":"deny"}]}}]}`
	remove := func() {
		if rec, e := store.Get(ctx, "tenant", hooks.Kind, "compat-shadow"); e == nil {
			if err := store.Delete(ctx, "tenant", hooks.Kind, rec.ID, rec.Revision); err != nil {
				t.Fatal(err)
			}
		}
	}
	if phase == "rollback" {
		// A v2.3.3 replica sharing shadow configuration must fail closed before
		// dispatch. This is also the unsafe rollback counterexample.
		before := f.calls.Load()
		w := httptest.NewRecorder()
		f.serve(w, f.request("generateContent", "rollback-blocked", quotaHostModelBody, false), false)
		if w.Code != 503 || f.calls.Load() != before {
			t.Fatalf("old replica must fail closed: %d %s", w.Code, w.Body)
		}
		resp, err := http.Get(server.URL + "/api/v1/inspection/preview?surface=surface")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 503 {
			t.Fatalf("old preview: %d", resp.StatusCode)
		}
		t.Log("old replica with stored shadow mode: model and preview 503; zero provider dispatches")
		remove()
	}
	scenarios := []string{"disabled"}
	if phase == "upgrade" {
		scenarios = []string{"disabled", "enabled", "disabled-history"}
	}
	if phase == "rollback" || phase == "reupgrade" {
		scenarios = []string{"disabled-history"}
	}
	for index, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			if scenario == "enabled" {
				putHookPolicy(t, store, shadow)
			} else {
				remove()
			}
			w := httptest.NewRecorder()
			key := phase + "-" + scenario
			body := strings.Replace(quotaHostModelBody, "hello", "hello alice@example.com", 1)
			f.serve(w, f.request("generateContent", key, body, false), false)
			if w.Code != 200 || w.Body.String() != quotaHostModelTerminal {
				t.Fatalf("model: %d %s", w.Code, w.Body)
			}
			attempt := w.Header().Get(execution.AttemptHeader)
			info := quotaHostModelAttempt(t, f, attempt)
			want := quotaplex.Vector{"requests": 1, "uncached_input_tokens": 2, "cached_tokens": 1, "output_tokens": 2, "thought_tokens": 1, "usd": 14}
			if info.Decision.State != "settled" || quotaHostModelAck(t, f, attempt).Status != quotaplex.UsageSettled {
				t.Fatalf("not durably settled: %+v", info)
			}
			for meter, value := range want {
				if info.Actual[meter] != value {
					t.Fatalf("%s: %d != %d", meter, info.Actual[meter], value)
				}
			}
			for _, budget := range info.Plan.Budgets {
				balance, err := f.host.Engines()["tenant"].BudgetBalance(ctx, "tenant", budget.Key)
				if err != nil || balance.Held != 0 || balance.Consumed != int64(settledBefore+index+1)*want[budget.MeterID] {
					t.Fatalf("budget: %+v %v", balance, err)
				}
			}
			before := f.calls.Load()
			replay := httptest.NewRecorder()
			f.serve(replay, f.request("generateContent", key, body, false), false)
			if replay.Code != 409 || f.calls.Load() != before {
				t.Fatalf("idempotency: %d calls=%d", replay.Code, f.calls.Load())
			}
			denied := httptest.NewRecorder()
			f.serve(denied, f.request("generateContent", key+"-deny", strings.Replace(quotaHostModelBody, "hello", hookPrivateKey, 1), false), false)
			if denied.Code != 403 || f.calls.Load() != before {
				t.Fatalf("enforcing deny: %d %s", denied.Code, denied.Body)
			}
			f.handler.Ledger.Flush()
			page, err := ledger.List(ctx, "tenant", usageledger.Query{Limit: usageledger.MaxLimit})
			if err != nil {
				t.Fatal(err)
			}
			var record usageledger.Record
			for _, r := range page.Records {
				if r.QuotaAttemptID == attempt && r.HTTPStatus == 200 {
					record = r
					break
				}
			}
			if record.ID == "" || record.Usage == nil || record.Usage.CacheWriteTokens != nil {
				t.Fatalf("missing receipt or unknown became zero: %+v", record)
			}
			if record.Cost.Amount != "14" || record.Cost.Scale != 6 || record.Cost.Currency != "USD" || record.Cost.Basis != usageledger.BasisSettled {
				t.Fatalf("cost: %+v", record.Cost)
			}
			if record.Hooks == nil || record.Hooks.Decision != usageledger.HookTransform || record.Hooks.Withheld() || record.Hooks.FailOpenUsed {
				t.Fatalf("enforcement changed: %+v", record.Hooks)
			}
			stage := filepath.Join(dir, phase+"-"+scenario)
			if err := os.MkdirAll(stage, 0700); err != nil {
				t.Fatal(err)
			}
			save := func(name string, value any) {
				raw, err := json.MarshalIndent(value, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(stage, name+".json"), raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			save("quota", quotaHostModelAttempt(t, f, attempt).Actual)
			config := map[string]any{"url": server.URL, "record_id": record.ID, "request_id": record.RequestID, "scenario": scenario, "server": version, "phase": phase, "evidence": stage}
			save("config", config)
			for name, path := range map[string]string{"preview": "/api/v1/inspection/preview?surface=surface", "records": "/api/v1/usage/records", "record": "/api/v1/usage/records/" + record.ID, "explanation": "/api/v1/usage/requests/" + record.RequestID + "/explanation"} {
				resp, err := http.Get(server.URL + path)
				if err != nil {
					t.Fatal(err)
				}
				var data any
				err = json.NewDecoder(resp.Body).Decode(&data)
				_ = resp.Body.Close()
				if err != nil || resp.StatusCode != 200 {
					t.Fatalf("%s: %d %v", name, resp.StatusCode, err)
				}
				save(name, data)
			}
			// Run the pinned SDKs while this exact handler is listening. Their
			// public methods make real loopback requests, including productivity POST.
			cmd := exec.Command("python3", os.Getenv("AIPLEX_SHADOW_DRIVER"), "--clients", filepath.Join(stage, "config.json"))
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("clients: %v\n%s", err, output)
			}
			t.Logf("%s", output)
			t.Logf("%s %s: settled disjoint tokens and 14 micro-USD, enforcement 403, replay 409", version, scenario)
		})
	}
	if phase == "upgrade" {
		putHookPolicy(t, store, shadow) // Leave new configuration for the old replica.
	}
	f.handler.Ledger.Flush()
}
