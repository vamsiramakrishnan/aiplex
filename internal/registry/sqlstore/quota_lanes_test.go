package sqlstore

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestQuotaLaneKeepsOrderAndBoundsBatches(t *testing.T) {
	var lanes quotaLanes
	var mu sync.Mutex
	var batches [][]*quotaTransition
	started, release := make(chan struct{}), make(chan struct{})
	commit := func(batch []*quotaTransition) {
		mu.Lock()
		batches = append(batches, batch)
		first := len(batches) == 1
		mu.Unlock()
		if first {
			close(started)
			<-release
		}
		for _, transition := range batch {
			transition.finish(nil)
		}
	}
	var sent []*quotaTransition
	join := func() {
		transition := newQuotaTransition(t.Context(), quotaplex.Footprint{}, nil)
		sent = append(sent, transition)
		lanes.join("tenant", transition, commit)
	}
	join()
	<-started
	for range 2*maxQuotaBatch + 5 {
		join()
	}
	close(release)
	for _, transition := range sent {
		if err := transition.wait(); err != nil {
			t.Fatal(err)
		}
	}
	var sizes []int
	for _, batch := range batches {
		sizes = append(sizes, len(batch))
	}
	if !slices.Equal(sizes, []int{1, maxQuotaBatch, maxQuotaBatch, 5}) {
		t.Fatalf("batch sizes %v", sizes)
	}
	if !slices.Equal(slices.Concat(batches...), sent) {
		t.Fatal("transitions changed their order")
	}
	// An idle tenant leaves nothing behind.
	wait.Until(t, 5*time.Second, "the idle lane to end", func() bool {
		lanes.mu.Lock()
		defer lanes.mu.Unlock()
		return len(lanes.waiting) == 0
	})
}

func TestQuotaLanesDoNotWaitForAnotherTenant(t *testing.T) {
	var lanes quotaLanes
	busy, release := make(chan struct{}), make(chan struct{})
	slow, fast := newQuotaTransition(t.Context(), quotaplex.Footprint{}, nil), newQuotaTransition(t.Context(), quotaplex.Footprint{}, nil)
	lanes.join("slow", slow, func(batch []*quotaTransition) {
		close(busy)
		<-release
		batch[0].finish(nil)
	})
	<-busy
	lanes.join("fast", fast, func(batch []*quotaTransition) { batch[0].finish(nil) })
	if err := fast.wait(); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := slow.wait(); err != nil {
		t.Fatal(err)
	}
}
