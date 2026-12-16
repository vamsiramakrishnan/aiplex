package sandboxplex

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// The transaction is durable, but this replica loses its reply.
type lostBatchReply struct{ *resources.MemoryStore }

func (s lostBatchReply) ApplyBatch(ctx context.Context, tenant, kind string, ops []resources.BatchOp) ([]resources.Record, error) {
	if _, err := s.MemoryStore.ApplyBatch(ctx, tenant, kind, ops); err != nil {
		return nil, err
	}
	return nil, errors.New("connection closed after commit")
}

func TestReceiptReplayAfterLostReplyAndClockSkew(t *testing.T) {
	store := resources.NewMemoryStore()
	primary, disconnected, peer := New(store), New(lostBatchReply{store}), New(store)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	primary.now = func() time.Time { return now }
	disconnected.now = func() time.Time { return now.Add(time.Millisecond) }
	peer.now = func() time.Time { return now.Add(-time.Millisecond) }
	q := limits()
	q.MaxConcurrent = 1
	configure(t, primary, q)
	job := request("job")
	l := activate(t, primary, must(t, primary, scheduler, "reserve", job))
	unknown, proof := settle(l, "unknown"), settle(l, "destroyed")
	proof.Receipt.ID = "proof"
	// A lagging clock still cannot author a new receipt in the past.
	refuses(t, peer, scheduler, "settle", unknown, ErrConflict)
	for _, step := range []struct {
		actor, action, state string
		req                  Request
	}{
		{scheduler, "settle", "unknown", unknown},
		{"", "reconcile", "settled", proof},
	} {
		refuses(t, disconnected, step.actor, step.action, step.req, ErrUnavailable)
		committed, err := primary.Get(t.Context(), tenant, scheduler, l.ID)
		if err != nil || committed.State != step.state {
			t.Fatalf("committed %s: %+v, %v", step.action, committed, err)
		}
		version := store.KindVersion(tenant, kind)
		replay := must(t, peer, step.actor, step.action, step.req)
		if !reflect.DeepEqual(replay, committed) || store.KindVersion(tenant, kind) != version {
			t.Fatalf("%s retry rewrote its decision: %+v", step.action, replay)
		}
		if step.state == "unknown" {
			refuses(t, peer, scheduler, "reserve", request("next"), ErrExhausted)
			refuses(t, peer, "", "reconcile", proof, ErrConflict)
		}
	}
	if replay := must(t, peer, scheduler, "reserve", job); replay.State != "settled" || replay.UnknownReceipt == nil {
		t.Fatalf("attempt was reopened or lost its uncertain receipt: %+v", replay)
	}
	must(t, primary, scheduler, "reserve", request("next"))
	proof.Receipt.ID = "different"
	refuses(t, primary, "", "reconcile", proof, ErrConflict)
	refuses(t, primary, scheduler, "reserve", request("extra"), ErrExhausted)
}
