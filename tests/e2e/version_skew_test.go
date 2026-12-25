//go:build e2e && versionskew

package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Keep the CLI home, issuer, URL, upstream and SQLite file intact. Starting a
// fresh stack per version would hide lost balances, backups and request IDs.
func TestVersionSkewPersistentUpgrade(t *testing.T) {
	previous := previousBinary(t)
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
			createRequestBudget(e, "upgrade", 3)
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

// TestVersionSkewSharedDatabase is a rolling upgrade: a replica of the previous
// release and a current one serve one budget from one PostgreSQL database.
func TestVersionSkewSharedDatabase(t *testing.T) {
	previous, database := previousBinary(t), emptySchema(t)
	e, _ := budgetEnv(t, func(o *devstack.Options) {
		o.APIBinary, o.APIArgs = previous, []string{"serve"}
		o.Env = append(o.Env, "AIPLEX_STORAGE_BACKEND=postgres", "AIPLEX_DATABASE_URL="+database)
	})
	createRequestBudget(e, "fleet", 100000)
	old := e.stack.APIURL
	on := func(server string, args ...string) result {
		t.Helper()
		r := e.cliEnv([]string{"AIPLEX_URL=" + server, "AIPLEX_TOKEN=" + e.stack.Token}, args...)
		if r.Code != 0 {
			t.Fatalf("%v at %s: %s", args, server, r)
		}
		return r
	}
	limit := func(server string, requests int) {
		t.Helper()
		on(server, "budgets", "update", "fleet", "--amount", strconv.Itoa(requests))
	}
	call := func(server string) string {
		req, err := http.NewRequest("POST", server+"/ap/local/v1/chat/completions",
			strings.NewReader(`{"model":"mock-gpt","messages":[{"role":"user","content":"hi"}]}`))
		if err != nil {
			return err.Error()
		}
		req.Header.Set("Authorization", "Bearer "+e.stack.Token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err.Error()
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return strings.TrimSpace(strconv.Itoa(resp.StatusCode) + " " + resp.Header.Get("X-Aiplex-Error-Code"))
	}
	expect := func(server, want string) {
		t.Helper()
		if got := call(server); got != want {
			t.Fatalf("%s answered %s, want %s", server, got, want)
		}
	}
	// A replica keeps budget definitions for five seconds.
	follows := func(server, want string) {
		t.Helper()
		eventually(t, 15*time.Second, func() error {
			if got := call(server); got != want {
				return fmt.Errorf("%s answered %s after the limit changed, want %s", server, got, want)
			}
			return nil
		})
	}
	const ran, exhausted = "200", "429 QUOTA_BUDGET_EXHAUSTED"
	settled := func(requests int, servers ...string) {
		t.Helper()
		if sent := len(e.stack.Models.Requests()); sent != requests {
			t.Fatalf("the provider received %d calls, want %d", sent, requests)
		}
		for _, server := range servers {
			eventually(t, 30*time.Second, func() error {
				status := budgetStatusOf(t, on(server, "budgets", "status", "fleet", "-o", "json"))
				if status["spent"] != strconv.Itoa(requests) || status["reserved"] != "0" || status["remaining"] != "0" {
					return fmt.Errorf("%s reports %v", server, status)
				}
				return nil
			})
		}
	}

	// Every call succeeds while the current release starts and migrates.
	current, stop := startReplica(e, cliBin, "serve")
	eventually(t, time.Minute, func() error {
		expect(old, ran)
		resp, err := http.Get(current + "/readyz")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return errString(resp.Status)
		}
		return nil
	})

	// Both obey a limit that was set through the current one.
	limit(current, 1)
	follows(old, exhausted)
	follows(current, exhausted)
	amount := len(e.stack.Models.Requests()) + 60
	limit(current, amount)
	follows(old, ran)
	follows(current, ran)

	// Together they spend the budget, and not one call more than it allows.
	var wg sync.WaitGroup
	for _, server := range []string{old, current, old, current} {
		wg.Go(func() {
			for range amount {
				// 2.2.0 gives up on a budget that many calls want at once.
				if got := call(server); got == exhausted {
					return
				} else if got != ran && (server != old || got != "503 QUOTA_UNAVAILABLE") {
					t.Errorf("%s answered %s", server, got)
				}
			}
		})
	}
	wg.Wait()
	for call(current) == ran { // what a call that gave up has released
	}
	settled(amount, old, current)

	// The same for a limit that was set through the previous release.
	limit(old, amount+1)
	follows(current, ran)
	expect(current, exhausted)
	expect(old, exhausted)

	// Rollback: the previous release starts on the migrated database.
	stop(syscall.SIGTERM)
	if err := e.stack.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(old, exhausted)
	limit(old, amount+2)
	expect(old, ran)
	expect(old, exhausted)
	settled(amount+2, old)
}

// TestVersionSkewConversations is a rolling upgrade in the middle of
// conversations: each replica goes on with what the other one began.
func TestVersionSkewConversations(t *testing.T) {
	previous, database := previousBinary(t), emptySchema(t)
	e, alice := conversationEnv(t, func(o *devstack.Options) {
		o.APIBinary, o.APIArgs = previous, []string{"serve"}
		o.Env = append(o.Env, "AIPLEX_STORAGE_BACKEND=postgres", "AIPLEX_DATABASE_URL="+database)
	})
	old := e.stack.APIURL
	current, _ := startReplica(e, cliBin, "serve")
	ready(t, current)
	both := func() (atOld, atCurrent string) {
		t.Helper()
		atOld, atCurrent = begin(t, old, e.stack.Token), begin(t, current, e.stack.Token)
		goesOn(t, current, e.stack.Token, atOld)
		goesOn(t, old, e.stack.Token, atCurrent)
		if status, _ := converse(t, current, alice, atOld); status != http.StatusForbidden {
			t.Fatalf("next turn of another user: %d", status)
		}
		return atOld, atCurrent
	}
	atOld, atCurrent := both()

	// After the surface is saved the current release goes on with both. The
	// previous one refuses them, which is what the current one repairs.
	saveSurface(e, current, "local-responses")
	goesOn(t, current, e.stack.Token, atOld)
	goesOn(t, current, e.stack.Token, atCurrent)
	both()
}

// ready waits until an API process that has just started serves requests.
func ready(t *testing.T, server string) {
	t.Helper()
	eventually(t, time.Minute, func() error {
		resp, err := http.Get(server + "/readyz")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return errString(resp.Status)
		}
		return nil
	})
}

// previousBinary is the unified binary of the release to upgrade from.
func previousBinary(t *testing.T) string {
	t.Helper()
	previous := os.Getenv("E2E_PREVIOUS_BINARY")
	if !filepath.IsAbs(previous) || previous == cliBin || os.Getenv("E2E_CLI_SOURCE") != "" {
		t.Fatal("run tools/qualification/version-skew.sh with distinct previous and current builds")
	}
	return previous
}

// createRequestBudget limits the developer to a number of requests in a window
// that does not end during the test.
func createRequestBudget(e *env, id string, requests int) {
	e.t.Helper()
	anchor := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	e.mustCLI("budgets", "create", id, "--unit", "requests", "--amount", strconv.Itoa(requests),
		"--window", "6h", "--anchor", anchor, "--group", devstack.DevGroup)
}
