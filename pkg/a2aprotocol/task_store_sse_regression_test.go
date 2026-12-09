package a2aprotocol

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestTaskStoreAndSSEEoFRegressions(t *testing.T) {
	t.Run("memory_store_cross_tenant_isolation", func(t *testing.T) {
		ctx := context.Background()
		store := NewMemoryTaskStore(WithTaskTTL(5 * time.Minute))

		a := TaskOwner{TaskID: "shared-task", TenantID: "tenant-a", PrincipalID: "alice", ConnectionID: "c-a"}
		b := TaskOwner{TaskID: "shared-task", TenantID: "tenant-b", PrincipalID: "bob", ConnectionID: "c-b"}

		if err := store.Bind(ctx, a); err != nil {
			t.Fatalf("tenant-a Bind: %v", err)
		}
		if err := store.Bind(ctx, b); err != nil {
			t.Fatalf("tenant-b Bind with same task_id failed: %v", err)
		}
		if _, err := store.VerifyOwner(ctx, "tenant-a", "alice", "", "c-a", "shared-task"); err != nil {
			t.Fatalf("tenant-a VerifyOwner: %v", err)
		}
		if _, err := store.VerifyOwner(ctx, "tenant-b", "bob", "", "c-b", "shared-task"); err != nil {
			t.Fatalf("tenant-b VerifyOwner: %v", err)
		}
		if _, err := store.VerifyOwner(ctx, "tenant-c", "alice", "", "c-a", "shared-task"); !errors.Is(err, ErrTaskNotFound) {
			t.Fatalf("tenant-c VerifyOwner = %v, want ErrTaskNotFound", err)
		}
	})

	t.Run("memory_store_expired_rebind_checks_expiry_before_owner", func(t *testing.T) {
		var mu sync.Mutex
		now := time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)
		clock := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		store := NewMemoryTaskStore(WithTaskClock(clock), WithTaskTTL(5*time.Minute))
		ctx := context.Background()

		if err := store.Bind(ctx, TaskOwner{TaskID: "t1", TenantID: "tenant-a", PrincipalID: "alice", ConnectionID: "c1"}); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		now = now.Add(6 * time.Minute)
		mu.Unlock()

		err := store.Bind(ctx, TaskOwner{TaskID: "t1", TenantID: "tenant-a", PrincipalID: "bob", ConnectionID: "c2"})
		if !errors.Is(err, ErrTaskExpired) {
			t.Fatalf("expired Bind by another caller = %v, want ErrTaskExpired", err)
		}
	})

	t.Run("resource_store_bounded_ttl_cleanup", func(t *testing.T) {
		var mu sync.Mutex
		now := time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)
		clock := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		resStore := resources.NewMemoryStore()
		store := NewResourceTaskStore(resStore, WithTaskClock(clock), WithTaskTTL(5*time.Minute))
		ctx := context.Background()

		for i := 0; i < 10; i++ {
			if err := store.Bind(ctx, TaskOwner{
				TaskID:       fmt.Sprintf("old-%d", i),
				TenantID:     "tenant-a",
				PrincipalID:  "alice",
				ConnectionID: "c1",
			}); err != nil {
				t.Fatalf("bind old-%d: %v", i, err)
			}
		}

		// Advance past TTL, add 2 fresh live entries (Wait: bind triggers sweep, so add fresh entries before advancing or test CleanupExpired first).
		mu.Lock()
		now = now.Add(6 * time.Minute)
		mu.Unlock()

		// Explicitly clean up bounded batch of 4 out of 10 expired records.
		deleted, err := store.CleanupExpired(ctx, "tenant-a", 4)
		if err != nil {
			t.Fatalf("CleanupExpired: %v", err)
		}
		if deleted != 4 {
			t.Fatalf("CleanupExpired(4) deleted = %d, want 4", deleted)
		}
		recs, err := resStore.List(ctx, "tenant-a", KindTaskOwner)
		if err != nil || len(recs) != 6 {
			t.Fatalf("remaining after bounded cleanup = %d (err=%v), want 6", len(recs), err)
		}

		// Re-binding one of the remaining expired tasks must still return ErrTaskExpired (not delete itself).
		if err := store.Bind(ctx, TaskOwner{
			TaskID:       recs[0].ID,
			TenantID:     "tenant-a",
			PrincipalID:  "alice",
			ConnectionID: "c1",
		}); !errors.Is(err, ErrTaskExpired) {
			t.Fatalf("re-bind expired %s = %v, want ErrTaskExpired", recs[0].ID, err)
		}

		// Binding a new live task sweeps remaining expired tasks and keeps the live one.
		if err := store.Bind(ctx, TaskOwner{
			TaskID:       "live-1",
			TenantID:     "tenant-a",
			PrincipalID:  "alice",
			ConnectionID: "c1",
		}); err != nil {
			t.Fatalf("bind live-1: %v", err)
		}
		recs, err = resStore.List(ctx, "tenant-a", KindTaskOwner)
		if err != nil || len(recs) != 1 || recs[0].ID != "live-1" {
			t.Fatalf("records after Bind sweep = %+v (err=%v), want [live-1]", recs, err)
		}
	})

	t.Run("sse_trailing_extra_newline_after_delimiter_accepted", func(t *testing.T) {
		stream := "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"}}}\n\n\n"
		if err := ValidateTaskStream(strings.NewReader(stream), 4096, 5, time.Second); err != nil {
			t.Fatalf("SSE stream with trailing blank newline rejected: %v", err)
		}

		incomplete := "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"}}}\n\ndata: {\"jsonrpc\":\"2.0\""
		if err := ValidateTaskStream(strings.NewReader(incomplete), 4096, 5, time.Second); !errors.Is(err, ErrStreamInvalid) {
			t.Fatalf("incomplete trailing SSE frame = %v, want ErrStreamInvalid", err)
		}
	})
}
