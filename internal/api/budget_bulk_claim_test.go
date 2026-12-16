package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// Pause the first writer between claiming the payload and changing rows.
// Different principals share no revision and would otherwise both commit.
type pausedBulkWriter struct {
	*resources.MemoryStore
	started chan struct{}
	resume  chan struct{}
}

func (s *pausedBulkWriter) Put(ctx context.Context, r resources.Record, expected uint64) (resources.Record, error) {
	rec, err := s.MemoryStore.Put(ctx, r, expected)
	if r.Kind == budgets.KindBulkAdjustmentRun && expected == 0 && err == nil {
		close(s.started)
		select {
		case <-ctx.Done():
			return resources.Record{}, ctx.Err()
		case <-s.resume:
		}
	}
	return rec, err
}

func TestBulkAdjustmentFencesInFlightRetriesBeforeMutatingRows(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	createSeatCostBudget(t, b, "class")
	store := &pausedBulkWriter{MemoryStore: b.h.Store.(*resources.MemoryStore), started: make(chan struct{}), resume: make(chan struct{})}
	b.h.Store = store
	const path = "/api/v1/budgets/class/adjustments:bulk"
	const original = `{"idempotency_key":"batch","unit":"cost","mode":"top_up","expires_in_seconds":3600,"items":[{"principal_id":"alice","amount":"6"}]}`
	finished := make(chan *httptest.ResponseRecorder, 1)
	go func() { finished <- b.call(http.MethodPost, path, original) }()
	select {
	case <-store.started:
	case <-time.After(5 * time.Second):
		close(store.resume)
		t.Fatal("claim never persisted")
	}
	retry := b.call(http.MethodPost, path, original)
	conflict := b.call(http.MethodPost, path, strings.Replace(original, "alice", "bob", 1))
	before, err := store.List(t.Context(), "tenant", budgets.KindAdjustment)
	close(store.resume)
	first := <-finished
	if err != nil || len(before) != 0 {
		t.Fatal("changed rows before owning the key", err, len(before))
	}
	if retry.Code != 409 || !strings.Contains(retry.Body.String(), "BULK_ADJUSTMENT_PENDING") {
		t.Fatal(retry.Code, retry.Body.String())
	}
	if conflict.Code != 409 || !strings.Contains(conflict.Body.String(), "IDEMPOTENCY_CONFLICT") {
		t.Fatal(conflict.Code, conflict.Body.String())
	}
	if first.Code != 200 {
		t.Fatal(first.Code, first.Body.String())
	}
	replay := b.call(http.MethodPost, path, original)
	if replay.Code != 200 || !strings.Contains(replay.Body.String(), `"replayed":true`) {
		t.Fatal(replay.Code, replay.Body.String())
	}
	after, err := store.List(t.Context(), "tenant", budgets.KindAdjustment)
	if err != nil || len(after) != 2 || after[0].Revision != 1 || after[1].Revision != 1 || !strings.HasPrefix(after[1].ID, "grant:") {
		t.Fatal("grant applied multiple times", err, len(after))
	}
	if _, err = store.Get(t.Context(), "tenant", budgets.KindAdjustment, budgets.AdjustmentResourceID("budget", "class", "principal:bob")); !errors.Is(err, resources.ErrNotFound) {
		t.Fatal("conflicting grant committed", err)
	}
}
