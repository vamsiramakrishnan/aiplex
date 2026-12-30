package usageledger

import (
	"runtime"

	"context"
	"errors"
	"fmt"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBatchStore counts what it was given. A record whose ID starts with "bad"
// is refused. When hold is set, every write waits for it or for its context.
type fakeBatchStore struct {
	hold    chan struct{}
	started chan struct{} // receives once per write call, if set
	panics  bool
	yields  int  // scheduler yields per write, to let other writers queue
	short   bool // AppendBatch returns too few results

	mu      sync.Mutex
	written map[string]int
	appends int
	batches []int
}

func (s *fakeBatchStore) Get(context.Context, string, string) (Record, error) {
	return Record{}, ErrNotFound
}

func (s *fakeBatchStore) List(context.Context, string, Query) (Page, error) { return Page{}, nil }

func (s *fakeBatchStore) wait(ctx context.Context) error {
	if s.started != nil {
		s.started <- struct{}{}
	}
	for range s.yields {
		runtime.Gosched()
	}
	if s.hold == nil {
		return ctx.Err()
	}
	select {
	case <-s.hold:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *fakeBatchStore) store(r Record) error {
	if strings.HasPrefix(r.ID, "bad") {
		return fmt.Errorf("%s: %w", r.ID, ErrConflict)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.written == nil {
		s.written = map[string]int{}
	}
	s.written[r.ID]++
	return nil
}

func (s *fakeBatchStore) Append(ctx context.Context, r Record) error {
	s.mu.Lock()
	s.appends++
	s.mu.Unlock()
	if err := s.wait(ctx); err != nil {
		return err
	}
	return s.store(r)
}

func (s *fakeBatchStore) AppendBatch(ctx context.Context, records []Record) []error {
	s.mu.Lock()
	s.batches = append(s.batches, len(records))
	s.mu.Unlock()
	if err := s.wait(ctx); err != nil {
		return sameError(len(records), err)
	}
	if s.panics {
		panic("batch bug")
	}
	errs := make([]error, len(records))
	for i, r := range records {
		errs[i] = s.store(r)
	}
	if s.short {
		return errs[1:]
	}
	return errs
}

type failures struct {
	mu   sync.Mutex
	byID map[string][]error
}

func (f *failures) handle(r Record, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.byID == nil {
		f.byID = map[string][]error{}
	}
	f.byID[r.ID] = append(f.byID[r.ID], err)
}

func submitID(rec *Recorder, id string) {
	rec.Submit(context.Background(), func(context.Context) (Record, error) {
		return record("t", id, groupTestTime), nil
	})
}

func queued(t *testing.T, rec *Recorder, n int) {
	t.Helper()
	wait.Until(t, 5*time.Second, fmt.Sprintf("%d records queued", n), func() bool {
		rec.group.mu.Lock()
		defer rec.group.mu.Unlock()
		return len(rec.group.queue) == n
	})
}

var groupTestTime = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

// blocked returns a recorder whose first write is held in the store, so that
// later records queue behind it.
func blocked(t *testing.T, store *fakeBatchStore, opts ...RecorderOption) *Recorder {
	t.Helper()
	store.hold, store.started = make(chan struct{}), make(chan struct{}, 1000)
	rec := NewRecorder(store, opts...)
	submitID(rec, "first")
	<-store.started
	return rec
}

func TestRecorderGroupsQueuedRecords(t *testing.T) {
	store, lost := &fakeBatchStore{}, &failures{}
	tracker := NewWriteLossTracker()
	rec := blocked(t, store, WithErrorHandler(lost.handle), WithWriteLossTracker(tracker))
	for i := range 40 {
		id := fmt.Sprintf("ok-%d", i)
		if i%10 == 3 {
			id = fmt.Sprintf("bad-%d", i)
		}
		submitID(rec, id)
	}
	queued(t, rec, 40)
	flushed := make(chan struct{})
	go func() { rec.Flush(); close(flushed) }()
	select {
	case <-flushed:
		t.Fatal("Flush returned with records still queued")
	case <-time.After(20 * time.Millisecond):
	}
	close(store.hold)
	<-flushed
	if store.appends != 1 || len(store.batches) != 2 || store.batches[0] != maxGroupedRecords || store.batches[1] != 8 {
		t.Fatalf("appends %d, batches %v", store.appends, store.batches)
	}
	if len(store.written) != 37 || len(lost.byID) != 4 || tracker.Count("t") != 4 {
		t.Fatalf("written %d, failed %v, counted %d", len(store.written), lost.byID, tracker.Count("t"))
	}
	for id, errs := range lost.byID {
		if len(errs) != 1 || !errors.Is(errs[0], ErrConflict) || !strings.Contains(errs[0].Error(), id) {
			t.Fatalf("record %s got %v", id, errs)
		}
	}
}

func TestRecorderGroupFailsEveryRecordOfABrokenBatch(t *testing.T) {
	for name, store := range map[string]*fakeBatchStore{"panic": {panics: true}, "short": {short: true}} {
		t.Run(name, func(t *testing.T) {
			lost := &failures{}
			tracker := NewWriteLossTracker()
			rec := blocked(t, store, WithErrorHandler(lost.handle), WithWriteLossTracker(tracker))
			for i := range 5 {
				submitID(rec, fmt.Sprint(i))
			}
			queued(t, rec, 5)
			close(store.hold)
			rec.Flush()
			if len(lost.byID) != 5 || tracker.Count("t") != 5 || lost.byID["first"] != nil {
				t.Fatalf("failed %v, counted %d", lost.byID, tracker.Count("t"))
			}
			if name == "panic" && !errors.Is(lost.byID["0"][0], ErrWritePanicked) {
				t.Fatalf("got %v", lost.byID["0"])
			}
			// The turn was given up: a later record is still written.
			submitID(rec, "after")
			rec.Flush()
			if store.written["after"] != 1 {
				t.Fatalf("written %v", store.written)
			}
		})
	}
}

func TestRecorderGroupKeepsPerRecordTimeout(t *testing.T) {
	store, lost := &fakeBatchStore{}, &failures{}
	rec := blocked(t, store, WithErrorHandler(lost.handle), WithWriteTimeout(30*time.Millisecond))
	for i := range 3 {
		submitID(rec, fmt.Sprint(i))
	}
	rec.Flush() // the store is never released: only the timeouts end the writes
	if len(store.written) != 0 || len(lost.byID) != 4 {
		t.Fatalf("batches %v, written %v, failed %v", store.batches, store.written, lost.byID)
	}
	for id, errs := range lost.byID {
		if len(errs) != 1 || !errors.Is(errs[0], context.DeadlineExceeded) {
			t.Fatalf("record %s got %v", id, errs)
		}
	}
}

func TestRecorderGroupShutdownCountsWhatItGivesUp(t *testing.T) {
	store, lost := &fakeBatchStore{}, &failures{}
	rec := blocked(t, store, WithErrorHandler(lost.handle))
	for i := range 40 {
		submitID(rec, fmt.Sprint(i))
	}
	queued(t, rec, 40)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec.Shutdown(ctx)
	if len(lost.byID) != 41 || len(store.written) != 0 {
		t.Fatalf("failed %d, written %v", len(lost.byID), store.written)
	}
}

// Many writers, some inline because the semaphore is full: every record is
// stored exactly once, in fewer calls than records.
func TestRecorderGroupConcurrentSubmits(t *testing.T) {
	store, lost := &fakeBatchStore{yields: 200}, &failures{}
	rec := NewRecorder(store, WithErrorHandler(lost.handle), WithConcurrency(8))
	var wg sync.WaitGroup
	for g := range 32 {
		wg.Go(func() {
			for i := range 25 {
				submitID(rec, fmt.Sprintf("%d-%d", g, i))
				if i%10 == 0 {
					rec.Flush()
				}
			}
		})
	}
	wg.Wait()
	rec.Flush()
	if len(store.written) != 800 || len(lost.byID) != 0 {
		t.Fatalf("written %d, failed %v", len(store.written), lost.byID)
	}
	for id, n := range store.written {
		if n != 1 {
			t.Fatalf("record %s written %d times", id, n)
		}
	}
	if calls := store.appends + len(store.batches); len(store.batches) == 0 || calls >= 800 {
		t.Fatalf("%d calls, batches %d", calls, len(store.batches))
	}
}

type declinedStore struct{ *fakeBatchStore }

func (declinedStore) GroupWrites() bool { return false }

func TestRecorderDoesNotGroupWhenTheStoreDeclines(t *testing.T) {
	if rec := NewRecorder(declinedStore{&fakeBatchStore{}}); rec.group != nil {
		t.Fatal("grouping a store that declined")
	}
}
