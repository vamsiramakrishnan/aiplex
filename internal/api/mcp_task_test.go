package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

const taskTestSpec = `{"source":"call('catalog__search', {}).content[0].text","verify":"call('catalog__search', {}).content[0].text == input.value","input":"private input","max_calls":2,"verify_calls":1}`
const taskTestRun = `{"jsonrpc":"2.0","method":"aiplex/tasks/run","params":{"key":"run1","task":` + taskTestSpec + `},"id":42}`
const taskTestGet = `{"jsonrpc":"2.0","method":"aiplex/tasks/get","params":{"key":"run1"},"id":42}`

func taskReceiptOf(t *testing.T, w *httptest.ResponseRecorder) mcpcode.TaskReceipt {
	t.Helper()
	var wire struct{ Result mcpcode.TaskReceipt }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &wire) != nil || wire.Result.ID == "" || strings.Contains(w.Body.String(), "private input") || strings.Contains(w.Body.String(), "found") {
		t.Fatalf("expected a content-free receipt, got HTTP %d %s", w.Code, w.Body)
	}
	return wire.Result
}

func TestMCPTaskConcurrentReplayAndOwnerScope(t *testing.T) {
	f, calls, _, _, _, _ := taskDispatchFixture(t)
	var writers [8]*httptest.ResponseRecorder
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() { writers[i] = mcpPost(f, codeEndpoint, taskTestRun, codeModeHeader, "v1") })
	}
	wg.Wait()
	receipt := taskReceiptOf(t, mcpPost(f, codeEndpoint, taskTestGet, codeModeHeader, "v1"))
	if receipt.State != "passed" || len(receipt.Attempts) != 2 || len(receipt.Budgets) != 1 || receipt.Budgets[0].Settled != 2 || calls.Load() != 2 {
		t.Fatalf("one key must run exactly once: %+v, upstream calls=%d", receipt, calls.Load())
	}
	for _, w := range writers {
		got := taskReceiptOf(t, w)
		if got.ID != receipt.ID || (got.State != "passed" && got.State != "running") {
			t.Fatal(got)
		}
	}
	changed := strings.Replace(taskTestRun, "private input", "different input", 1)
	if w := mcpPost(f, codeEndpoint, changed, codeModeHeader, "v1"); w.Code != 409 {
		t.Fatalf("key reused for new input: %d %s", w.Code, w.Body)
	}
	if w := mcpPost(f, "/ap/other/mcp", taskTestGet, codeModeHeader, "v1"); w.Code != 404 {
		t.Fatalf("receipt crossed access points: %d", w.Code)
	}
	other := *f.identity
	other.AuthorizedParty = "other-application"
	f.as(&other, apAllScopes...)
	if w := mcpPost(f, codeEndpoint, taskTestGet, codeModeHeader, "v1"); w.Code != 404 {
		t.Fatalf("receipt crossed clients: %d", w.Code)
	}
	f.as(apUser("bob", "platform-eng"), apAllScopes...)
	if w := mcpPost(f, codeEndpoint, taskTestGet, codeModeHeader, "v1"); w.Code != 404 {
		t.Fatalf("receipt crossed principals: %d", w.Code)
	}
	if calls.Load() != 2 {
		t.Fatal("receipt lookup or replay repeated the program")
	}
}

func TestMCPTaskRequiresVerifiedPath(t *testing.T) {
	f, calls, _, _, _, _ := taskDispatchFixture(t)
	requireCodeRefusal(t, mcpPost(f, codeEndpoint, taskTestRun))
	for _, body := range []string{
		strings.Replace(taskTestRun, `"key":`, `"phase":"verify","key":`, 1),
		strings.Replace(taskTestRun, `"key":`, `"key":"other","key":`, 1),
		strings.Replace(taskTestRun, `"source":`, `"contract":null,"source":`, 1),
		strings.Replace(taskTestRun, `"source":`, `"Source":`, 1),
		strings.Replace(taskTestRun, `"source":`, `"max_usd":"0.20","verify_usd":"0.04","source":`, 1),
		strings.Replace(taskTestRun, "catalog__search", "catalog__delete", 1),
		strings.Replace(taskTestRun, "catalog__search", "aiplex_memory__put", 1),
	} {
		requireCodeRefusal(t, mcpPost(f, codeEndpoint, body, codeModeHeader, "v1"))
	}
	f.h.Quota = nil
	if w := mcpPost(f, codeEndpoint, taskTestRun, codeModeHeader, "v1"); w.Code != http.StatusServiceUnavailable {
		t.Fatal(w.Code, w.Body)
	}
	if calls.Load() != 0 {
		t.Fatal("an unsupported task reached a tool")
	}
}

func TestMCPTaskChecksCredentialAgainBeforeVerification(t *testing.T) {
	f, calls, _, _, _, _ := taskDispatchFixture(t)
	issued := f.h.authorizationClock()
	expires := f.identity.VerifiedEvidence.ExpiresAt
	f.h.authorizationClock = func() time.Time {
		if calls.Load() > 0 {
			return expires
		}
		return issued
	}
	receipt := taskReceiptOf(t, mcpPost(f, codeEndpoint, taskTestRun, codeModeHeader, "v1"))
	if calls.Load() != 1 || receipt.State != "incomplete" || receipt.Budgets[0].Settled != 1 {
		t.Fatalf("expired evidence must stop verification and preserve the work charge: calls=%d receipt=%+v", calls.Load(), receipt)
	}
}

func TestMCPTaskInterruptedOwnerCannotReopen(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	journal := taskJournal{host: &QuotaHost{store: quotaplex.NewMemoryStore(), clock: func() time.Time { return now }}, tenant: "tenant", key: "hashed-key"}
	expires := now.Add(taskDeadline)
	rec := taskRecord{ID: "task-a", State: "running", Fingerprint: "original", Contract: "pin", PolicyID: "policy", ExpiresAt: expires,
		Budgets: []quotaplex.TaskBudget{{ID: "task-a/calls", Period: quotaplex.Period{Kind: "fixed", Start: now, End: expires}, Unit: quotaplex.DrawRequests, Limit: 2, VerifyReserve: 1}}}
	if err := journal.create(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if err := journal.link(rec.ID, "work")(ctx, "request", "attempt"); err != nil {
		t.Fatal(err)
	}
	now = expires
	if err := journal.link(rec.ID, "verify")(ctx, "second", "later"); !errors.Is(err, quotaplex.ErrConflict) {
		t.Fatal("expired owner could continue", err)
	}
	if err := journal.create(ctx, rec); !errors.Is(err, quotaplex.ErrConflict) {
		t.Fatal("expired key reopened", err)
	}
	result, err := journal.receipt(ctx, "original")
	if err != nil || result.State != "incomplete" || result.Reason != "deadline_elapsed" || len(result.Attempts) != 1 || result.Attempts[0].State != "pending" {
		t.Fatalf("interrupted task lost its last durable fact: %+v %v", result, err)
	}
}
