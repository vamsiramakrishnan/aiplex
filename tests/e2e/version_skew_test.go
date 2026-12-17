//go:build e2e && versionskew

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Keep the CLI home, issuer, URL, upstream and SQLite file intact. Starting a
// fresh stack per version would hide lost balances, backups and request IDs.
func TestVersionSkewPersistentUpgrade(t *testing.T) {
	previous := os.Getenv("E2E_PREVIOUS_BINARY")
	if !filepath.IsAbs(previous) || previous == cliBin || os.Getenv("E2E_CLI_SOURCE") != "" {
		t.Fatal("run tools/qualification/version-skew.sh with distinct previous and current builds")
	}
	for _, order := range []string{"API-first", "CLI-first"} {
		t.Run(order, func(t *testing.T) {
			dir := t.TempDir()
			server := filepath.Join(dir, "aiplex")
			if err := os.Symlink(previous, server); err != nil {
				t.Fatal(err)
			}
			e, _ := budgetEnv(t, func(o *devstack.Options) {
				o.APIBinary, o.APIArgs = server, []string{"serve"}
				o.Env = append(o.Env, "AIPLEX_STORAGE_BACKEND=sqlite",
					"AIPLEX_SQLITE_PATH="+filepath.Join(dir, "upgrade.db"))
			})
			e.cliPath = previous
			switchAPI := func(binary string) {
				t.Helper()
				e.stack.StopAPI()
				if err := os.Remove(server); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(binary, server); err != nil {
					t.Fatal(err)
				}
				if err := e.stack.Restart(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			anchor := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
			e.mustCLI("budgets", "create", "upgrade", "--unit", "requests", "--amount", "3",
				"--window", "6h", "--anchor", anchor, "--group", devstack.DevGroup)
			e.mustCLI("connect", "local", "--client", "codex", "--write", "--yes")
			config := filepath.Join(e.home, ".codex", "config.toml")
			original := fileText(t, config)
			pid := auth.CanonicalPrincipalID(e.stack.IssuerURL, devstack.DevPoolID, devstack.DevSubject)

			// Each successful response is one streamed exchange. Exhaustion after
			// rollback and re-upgrade must leave all three settlements unchanged.
			var first string
			records := map[string]usageledger.Record{}
			check := func(stage string, want int) {
				t.Helper()
				t.Log(stage)
				r := e.post("/ap/local/v1/responses", `{"model":"mock-responses","input":"hi","stream":true}`)
				id := r.Header.Get("X-Aiplex-Request-Id")
				if _, seen := records[id]; seen || id == "" || r.Status != want {
					t.Fatalf("expected unique request and HTTP %d, got %q %d %.240s", want, id, r.Status, r.Body)
				}
				if want == 200 {
					contains(t, r.Body, "response.completed", "complete stream")
				} else if r.Header.Get("X-Aiplex-Error-Code") != "QUOTA_BUDGET_EXHAUSTED" || r.Header.Get("Retry-After") == "" {
					t.Fatal("missing actionable quota refusal")
				}
				all := waitRecords(t, e, "local", len(records)+1)
				if len(all) != len(records)+1 {
					t.Fatalf("got %d records, want %d", len(all), len(records)+1)
				}
				seen := map[string]bool{}
				for _, rec := range all {
					old, known := records[rec.RequestID]
					if rec.ID == "" || seen[rec.RequestID] || rec.PrincipalID != pid || rec.TenantID != devstack.DevTenant ||
						(known && (old.ID != rec.ID || old.QuotaAttemptID != rec.QuotaAttemptID || old.HTTPStatus != rec.HTTPStatus)) ||
						(!known && (rec.RequestID != id || rec.HTTPStatus != want)) {
						t.Fatalf("lost, duplicated or replaced exchange %q", rec.RequestID)
					}
					if rec.HTTPStatus == 200 && (rec.QuotaAttemptID == "" || rec.Cost.Basis != usageledger.BasisSettled || rec.NetCostUSD != "0.001000") {
						t.Fatalf("changed settlement for %q", rec.RequestID)
					}
					if rec.HTTPStatus == 429 && (rec.Usage != nil || len(rec.BudgetIDs) != 0) {
						t.Fatalf("refusal charged %q", rec.RequestID)
					}
					seen[rec.RequestID] = true
					records[rec.RequestID] = rec
				}
				if first == "" {
					first = id
				}
				proof := e.mustCLI("connect", "--client", "codex", "--check", "--request-id", first, "-o", "json")
				var report map[string]any
				if json.Unmarshal([]byte(proof.Out), &report) != nil || report["managed_request"] != "verified" ||
					report["state"] != "current" || fileText(t, config) != original {
					t.Fatal("connection changed or original request became unverifiable")
				}
				status := budgetStatusOf(t, e.mustCLI("budgets", "status", "upgrade", "-o", "json"))
				spent := min(len(records), 3)
				if status["spent"] != strconv.Itoa(spent) || status["remaining"] != strconv.Itoa(3-spent) ||
					status["reserved"] != "0" || len(e.stack.Models.Requests()) != spent || len(e.stack.ModelsB.Requests()) != 0 {
					t.Fatalf("incorrect balance or duplicate dispatch after %s: %v", stage, status)
				}
			}

			check("previous release", 200)
			if order == "API-first" {
				switchAPI(cliBin)
				check("current API and previous CLI", 200)
				e.cliPath = cliBin
			} else {
				e.cliPath = cliBin
				check("current CLI and previous API", 200)
				switchAPI(cliBin)
			}
			check("both current", 200)
			e.cliPath = previous
			switchAPI(previous)
			check("rollback to previous release", 429)
			e.cliPath = cliBin
			switchAPI(cliBin)
			check("upgrade again", 429)
			assertNoTokenAnywhere(t, e)
			e.mustCLI("connect", "--undo", "--client", "codex", "--yes")
			if _, err := os.Stat(config); !os.IsNotExist(err) {
				t.Fatal("current CLI could not undo setup from previous release")
			}
		})
	}
}
