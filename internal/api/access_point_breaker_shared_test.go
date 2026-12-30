package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
)

// sharedBreakerFake is a shared breaker store in memory. With err it fails, and
// with hang it blocks until the caller's context ends.
type sharedBreakerFake struct {
	mu    sync.Mutex
	err   error
	hang  bool
	calls int
	keys  []string
	open  map[string]time.Time
}

func (f *sharedBreakerFake) begin(ctx context.Context, key string) error {
	f.mu.Lock()
	f.calls++
	f.keys = append(f.keys, key)
	hang, err := f.hang, f.err
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return err
}

func (f *sharedBreakerFake) OpenUntil(ctx context.Context, key string) (time.Time, error) {
	err := f.begin(ctx, key)
	f.mu.Lock()
	defer f.mu.Unlock()
	// The value comes back with the error too: a failed read must be ignored.
	return f.open[key], err
}

func (f *sharedBreakerFake) SetOpen(ctx context.Context, key string, until time.Time) error {
	if err := f.begin(ctx, key); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open == nil {
		f.open = map[string]time.Time{}
	}
	f.open[key] = until
	return nil
}

func (f *sharedBreakerFake) Clear(ctx context.Context, key string) error {
	if err := f.begin(ctx, key); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.open, key)
	return nil
}

func (f *sharedBreakerFake) set(err error, hang bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err, f.hang = err, hang
}

func (f *sharedBreakerFake) rows() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.open)
}

func (f *sharedBreakerFake) called() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// sharedBreakerNow is the fixed clock of the sharedBreakers unit tests.
var sharedBreakerNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func sharedBreakerClock() time.Time { return sharedBreakerNow }

var sharedBreakerKey = routing.BreakerKey("tenant-acme", "coding-ap", "smart-model",
	routing.Backend{SurfaceRef: "openai-surface", NativeModel: "gpt-native"})

func TestSharedBreakersRoundTrip(t *testing.T) {
	s := newSharedBreakers(&sharedBreakerFake{}, sharedBreakerClock)
	until := sharedBreakerNow.Add(time.Minute)

	s.setOpen(sharedBreakerKey, until)
	if got := s.openUntil(t.Context(), sharedBreakerKey); !got.Equal(until) {
		t.Fatalf("openUntil = %v, want %v", got, until)
	}
	s.clear(sharedBreakerKey)
	if got := s.openUntil(t.Context(), sharedBreakerKey); !got.IsZero() {
		t.Fatalf("openUntil after clear = %v, want zero", got)
	}
}

func TestSharedBreakersTimeout(t *testing.T) {
	store := &sharedBreakerFake{hang: true}
	now := sharedBreakerNow
	s := newSharedBreakers(store, func() time.Time { return now })

	late := time.After(time.Second)
	if got := s.openUntil(t.Context(), sharedBreakerKey); !got.IsZero() {
		t.Fatalf("openUntil = %v, want zero", got)
	}
	select {
	case <-late:
		t.Fatal("openUntil waited a second or more")
	default:
	}
	if p := s.paused.Load(); p == nil || p.reason != "timeout" {
		t.Fatalf("pause = %+v, want reason timeout", p)
	}
	now = now.Add(sharedCountPause - time.Millisecond)
	s.openUntil(t.Context(), sharedBreakerKey)
	s.setOpen(sharedBreakerKey, now.Add(time.Minute))
	s.clear(sharedBreakerKey)
	if got := store.called(); got != 1 {
		t.Fatalf("store calls = %d, want 1 during the pause", got)
	}
}

// A client that hangs up must not look like a failing store.
func TestSharedBreakersIgnoreClientCancellation(t *testing.T) {
	s := newSharedBreakers(&sharedBreakerFake{}, sharedBreakerClock)
	until := sharedBreakerNow.Add(time.Minute)
	s.setOpen(sharedBreakerKey, until)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := s.openUntil(ctx, sharedBreakerKey); !got.Equal(until) || s.paused.Load() != nil {
		t.Fatalf("openUntil = %v, pause = %+v, want %v and no pause", got, s.paused.Load(), until)
	}
}

func TestSharedBreakersResumeAfterPause(t *testing.T) {
	store := &sharedBreakerFake{err: errors.New("down")}
	now := sharedBreakerNow
	s := newSharedBreakers(store, func() time.Time { return now })
	s.openUntil(t.Context(), sharedBreakerKey)

	// The one call that tries again fails and starts the next pause.
	now = now.Add(sharedCountPause)
	s.openUntil(t.Context(), sharedBreakerKey)
	s.openUntil(t.Context(), sharedBreakerKey)
	if got := store.called(); got != 2 {
		t.Fatalf("store calls = %d, want 2", got)
	}

	store.set(nil, false)
	now = now.Add(sharedCountPause)
	until := now.Add(time.Minute)
	s.setOpen(sharedBreakerKey, until)
	if s.paused.Load() != nil {
		t.Fatal("a success did not end the pause")
	}
	if got := s.openUntil(t.Context(), sharedBreakerKey); !got.Equal(until) || store.called() != 4 {
		t.Fatalf("openUntil = %v after %d calls, want %v after 4", got, store.called(), until)
	}
}

func TestSharedBreakersStoreError(t *testing.T) {
	store := &sharedBreakerFake{}
	s := newSharedBreakers(store, sharedBreakerClock)
	s.setOpen(sharedBreakerKey, sharedBreakerNow.Add(time.Minute))
	store.set(errors.New("down"), false)

	if got := s.openUntil(t.Context(), sharedBreakerKey); !got.IsZero() {
		t.Fatalf("openUntil = %v, want zero", got)
	}
	if p := s.paused.Load(); p == nil || p.reason != "store_error" {
		t.Fatalf("pause = %+v, want reason store_error", p)
	}
}

func TestSharedBreakersHashKey(t *testing.T) {
	store := &sharedBreakerFake{}
	s := newSharedBreakers(store, sharedBreakerClock)
	s.setOpen(sharedBreakerKey, sharedBreakerNow.Add(time.Minute))
	s.openUntil(t.Context(), sharedBreakerKey)
	s.clear(sharedBreakerKey)

	hexKey := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, key := range store.keys {
		if !hexKey.MatchString(key) || key != store.keys[0] {
			t.Fatalf("store key %q, want the same 64 hex characters each time", key)
		}
		for _, part := range strings.Split(sharedBreakerKey, "\x00") {
			if strings.Contains(key, part) {
				t.Fatalf("store key %q contains %q", key, part)
			}
		}
	}
	if len(store.keys) != 3 {
		t.Fatalf("store calls = %d, want 3", len(store.keys))
	}
}

func TestSharedBreakersNil(t *testing.T) {
	var s *sharedBreakers
	s.setOpen(sharedBreakerKey, sharedBreakerNow)
	s.clear(sharedBreakerKey)
	if got := s.openUntil(t.Context(), sharedBreakerKey); !got.IsZero() {
		t.Fatalf("openUntil = %v, want zero", got)
	}
}

// newReplica is a breaker fixture whose handler shares open breakers through
// store. Each replica has its own providers, so their requests count apart.
func newReplica(t *testing.T, store SharedBreakerStore, failures int) *breakerFixture {
	t.Helper()
	f := newBreakerFixture(t, failures)
	f.h.AccessPoint.SharedBreakers = store
	return f
}

// open makes the provider of the model "m" fail until the breaker opens.
func (f *breakerFixture) open(t *testing.T, failures int) {
	t.Helper()
	for range failures {
		f.chat(hello)
	}
	f.expectRefused(t, "30", failures)
}

func TestOpenBreakerReachesTheOtherReplica(t *testing.T) {
	store := &sharedBreakerFake{}
	a, b := newReplica(t, store, 3), newReplica(t, store, 3)
	m := AccessPointModel{Name: "m", SurfaceRef: "a", NativeModel: "m-fault-s503"}
	a.model(m)
	b.model(m)
	a.open(t, 3)
	b.expectRefused(t, "30", 0)
	// After the cooldown B sends its own probe.
	b.advance(30 * time.Second)
	b.chat(hello)
	if got := len(b.a.Requests()); got != 1 {
		t.Fatalf("B's provider got %d requests, want the probe", got)
	}
}

func TestOpenBreakerOfARoutedModelReachesTheOtherReplica(t *testing.T) {
	store := &sharedBreakerFake{}
	a, b := newReplica(t, store, 3), newReplica(t, store, 3)
	m := AccessPointModel{Name: "m", Backends: backends("a/m-fault-s503", "b/m-b"), Routing: &routing.Routing{Breaker: &routing.Breaker{FailureThreshold: 2, OpenMS: 30000}}}
	a.model(m)
	b.model(m)
	for range 2 {
		a.chat(hello)
	}
	if w := b.chat(hello); w.Code != http.StatusOK || len(b.a.Requests()) != 0 {
		t.Fatalf("B skips the backend that A found down: %d a=%d %s", w.Code, len(b.a.Requests()), w.Body)
	}
	if got := outcomes(b.records()[0]); got != "a:breaker_open,b:ok" {
		t.Fatalf("attempts %s", got)
	}
}

func TestBreakerCloseClearsSharedState(t *testing.T) {
	store := &sharedBreakerFake{}
	f := newReplica(t, store, 3)
	f.model(AccessPointModel{Name: "m", SurfaceRef: "a", NativeModel: "m-fault-s503-n1"})
	// One failure opens a breaker with a threshold of one; then the provider
	// answers again.
	f.h.AccessPoint.UpstreamBreaker.Failures = 1
	f.open(t, 1)
	if got := store.rows(); got != 1 {
		t.Fatalf("shared rows after opening = %d, want 1", got)
	}
	f.advance(30 * time.Second)
	if w := f.chat(hello); w.Code != http.StatusOK {
		t.Fatalf("probe: %d %s", w.Code, w.Body)
	}
	if got := store.rows(); got != 0 {
		t.Fatalf("shared rows after the good probe = %d, want 0", got)
	}
}

func TestSharedBreakerStoreDownUsesLocal(t *testing.T) {
	for name, store := range map[string]*sharedBreakerFake{
		"error": {err: errors.New("down")},
		"hang":  {hang: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReplica(t, store, 3)
			f.model(AccessPointModel{Name: "m", SurfaceRef: "a", NativeModel: "m-fault-s503"})
			for i := range 3 {
				late := time.After(time.Second)
				f.chat(hello)
				select {
				case <-late:
					t.Fatalf("call %d waited a second or more", i+1)
				default:
				}
				if len(f.a.Requests()) != i+1 {
					t.Fatalf("call %d: provider got %d", i+1, len(f.a.Requests()))
				}
			}
			f.expectRefused(t, "30", 3)
			if store.called() == 0 {
				t.Fatal("the store was never asked")
			}
		})
	}
}

// badRowStore has one far-future row that nothing removes or replaces.
type badRowStore struct{ until time.Time }

func (s badRowStore) OpenUntil(context.Context, string) (time.Time, error) { return s.until, nil }
func (s badRowStore) SetOpen(context.Context, string, time.Time) error     { return nil }
func (s badRowStore) Clear(context.Context, string) error                  { return nil }

func TestSharedBreakerBadRowIsBounded(t *testing.T) {
	store := &badRowStore{}
	f := newReplica(t, store, 3)
	store.until = f.clock().Add(24 * time.Hour)
	f.model(AccessPointModel{Name: "m", SurfaceRef: "a", NativeModel: "m"})
	// The policy's longest cooldown is five minutes.
	f.expectRefused(t, "300", 0)
	f.advance(5*time.Minute - time.Second)
	f.expectRefused(t, "1", 0)
	f.advance(time.Second)
	for i := range 2 {
		if w := f.chat(hello); w.Code != http.StatusOK || len(f.a.Requests()) != i+1 {
			t.Fatalf("call %d after the cap: %d a=%d %s", i+1, w.Code, len(f.a.Requests()), w.Body)
		}
	}
}
