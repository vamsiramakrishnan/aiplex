package identityplex

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type interrogateFailingStore struct {
	inner    resources.Store
	failGet  error
	failDel  error
	failPut  error
	getCalls int
	delCalls int
	mu       sync.Mutex
}

func (s *interrogateFailingStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	s.mu.Lock()
	s.getCalls++
	err := s.failGet
	s.mu.Unlock()
	if err != nil {
		return resources.Record{}, err
	}
	return s.inner.Get(ctx, tenant, kind, id)
}

func (s *interrogateFailingStore) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	return s.inner.List(ctx, tenant, kind)
}

func (s *interrogateFailingStore) Put(ctx context.Context, rec resources.Record, expected uint64) (resources.Record, error) {
	s.mu.Lock()
	err := s.failPut
	s.mu.Unlock()
	if err != nil {
		return resources.Record{}, err
	}
	return s.inner.Put(ctx, rec, expected)
}

func (s *interrogateFailingStore) Delete(ctx context.Context, tenant, kind, id string, expected uint64) error {
	s.mu.Lock()
	s.delCalls++
	err := s.failDel
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.inner.Delete(ctx, tenant, kind, id, expected)
}

func TestPendingStateInterrogateMultiReplicaConsumeBoundRace(t *testing.T) {
	shared := resources.NewMemoryStore()
	now := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	replicaA := NewResourcePendingStateStore(shared, 5*time.Minute, clock)
	replicaB := NewResourcePendingStateStore(shared, 5*time.Minute, clock)
	ctx := context.Background()

	want := OAuthPendingState{
		State:       "state-multi-replica-cas-race-1",
		Verifier:    "verifier-secret-value-1234567890",
		TenantID:    "tenant-alpha",
		PrincipalID: "principal-alice",
		ProfileID:   "profile-github",
		RedirectURI: "https://app.example.com/oauth/cb",
	}
	if err := replicaA.Put(ctx, want); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	const workers = 16
	start := make(chan struct{})
	type outcome struct {
		st  OAuthPendingState
		err error
	}
	results := make(chan outcome, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		store := replicaA
		if i%2 == 1 {
			store = replicaB
		}
		wg.Add(1)
		go func(ps *ResourcePendingStateStore) {
			defer wg.Done()
			<-start
			got, err := ps.ConsumeBound(ctx, want.State, want.TenantID, want.PrincipalID, want.ProfileID)
			results <- outcome{st: got, err: err}
		}(store)
	}
	close(start)
	wg.Wait()
	close(results)

	var winners []OAuthPendingState
	invalidCount := 0
	for res := range results {
		if res.err == nil {
			winners = append(winners, res.st)
			continue
		}
		if !errors.Is(res.err, ErrInvalidOAuthState) {
			t.Fatalf("unexpected error during ConsumeBound race: %v", res.err)
		}
		invalidCount++
	}
	if len(winners) != 1 {
		t.Fatalf("ConsumeBound race winners = %d, want strictly 1", len(winners))
	}
	if invalidCount != workers-1 {
		t.Fatalf("ConsumeBound failures = %d, want %d", invalidCount, workers-1)
	}
	if winners[0].Verifier != want.Verifier || winners[0].RedirectURI != want.RedirectURI {
		t.Fatalf("winner returned tampered state: %+v", winners[0])
	}
}

func TestPendingStateInterrogateWrongBindingPreservesState(t *testing.T) {
	shared := resources.NewMemoryStore()
	now := time.Date(2026, 12, 8, 6, 5, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	replicaA := NewResourcePendingStateStore(shared, 5*time.Minute, clock)
	replicaB := NewResourcePendingStateStore(shared, 5*time.Minute, clock)
	ctx := context.Background()

	want := OAuthPendingState{
		State:       "state-preserve-on-hijack-1",
		Verifier:    "verifier-preserve-987654321",
		TenantID:    "tenant-alpha",
		PrincipalID: "principal-alice",
		ProfileID:   "profile-one",
		RedirectURI: "https://app.example.com/cb",
	}
	if err := replicaA.Put(ctx, want); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	mismatches := []struct {
		name        string
		tenantID    string
		principalID string
		profileID   string
	}{
		{name: "cross-tenant", tenantID: "tenant-beta", principalID: want.PrincipalID, profileID: want.ProfileID},
		{name: "cross-principal", tenantID: want.TenantID, principalID: "principal-mallory", profileID: want.ProfileID},
		{name: "wrong-profile", tenantID: want.TenantID, principalID: want.PrincipalID, profileID: "profile-two"},
		{name: "empty-tenant", tenantID: "", principalID: want.PrincipalID, profileID: want.ProfileID},
		{name: "empty-principal", tenantID: want.TenantID, principalID: "", profileID: want.ProfileID},
		{name: "empty-profile", tenantID: want.TenantID, principalID: want.PrincipalID, profileID: ""},
	}
	for _, tc := range mismatches {
		if _, err := replicaB.ConsumeBound(ctx, want.State, tc.tenantID, tc.principalID, tc.profileID); !errors.Is(err, ErrInvalidOAuthState) {
			t.Fatalf("%s ConsumeBound = %v, want ErrInvalidOAuthState", tc.name, err)
		}
	}

	// Legitimate owner must still succeed after failed hijack probes.
	got, err := replicaB.ConsumeBound(ctx, want.State, want.TenantID, want.PrincipalID, want.ProfileID)
	if err != nil {
		t.Fatalf("legitimate owner ConsumeBound failed after hijack probes: %v", err)
	}
	if got.Verifier != want.Verifier {
		t.Fatalf("got verifier %q, want %q", got.Verifier, want.Verifier)
	}
	// Replay after legitimate consumption must fail.
	if _, err := replicaA.Consume(ctx, want.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("replay Consume = %v, want ErrInvalidOAuthState", err)
	}

	// Mixed concurrent race: wrong bindings + 16 legitimate callers must yield strictly 1 legitimate winner.
	want2 := want
	want2.State = "state-mixed-race-2"
	want2.Verifier = "verifier-mixed-race-2"
	if err := replicaA.Put(ctx, want2); err != nil {
		t.Fatalf("Put want2 failed: %v", err)
	}

	start := make(chan struct{})
	attackerErrs := make(chan error, 12)
	ownerRes := make(chan error, 16)
	var wg sync.WaitGroup

	for i := 0; i < 12; i++ {
		store := replicaA
		if i%2 == 1 {
			store = replicaB
		}
		m := mismatches[i%len(mismatches)]
		wg.Add(1)
		go func(ps *ResourcePendingStateStore, tenantID, principalID, profileID string) {
			defer wg.Done()
			<-start
			_, err := ps.ConsumeBound(ctx, want2.State, tenantID, principalID, profileID)
			attackerErrs <- err
		}(store, m.tenantID, m.principalID, m.profileID)
	}
	for i := 0; i < 16; i++ {
		store := replicaB
		if i%2 == 1 {
			store = replicaA
		}
		wg.Add(1)
		go func(ps *ResourcePendingStateStore) {
			defer wg.Done()
			<-start
			_, err := ps.ConsumeBound(ctx, want2.State, want2.TenantID, want2.PrincipalID, want2.ProfileID)
			ownerRes <- err
		}(store)
	}
	close(start)
	wg.Wait()
	close(attackerErrs)
	close(ownerRes)

	for err := range attackerErrs {
		if !errors.Is(err, ErrInvalidOAuthState) {
			t.Fatalf("attacker won or got unexpected error: %v", err)
		}
	}
	ownerWins := 0
	for err := range ownerRes {
		if err == nil {
			ownerWins++
		} else if !errors.Is(err, ErrInvalidOAuthState) {
			t.Fatalf("unexpected legitimate error: %v", err)
		}
	}
	if ownerWins != 1 {
		t.Fatalf("owner wins = %d, want strictly 1", ownerWins)
	}
}

func TestPendingStateInterrogateExpiryAndDuplicateCAS(t *testing.T) {
	shared := resources.NewMemoryStore()
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 6, 10, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	replicaA := NewResourcePendingStateStore(shared, 2*time.Minute, clock)
	replicaB := NewResourcePendingStateStore(shared, 2*time.Minute, clock)
	ctx := context.Background()

	st := OAuthPendingState{
		State:       "state-expiring-cas",
		Verifier:    "verifier-expiring",
		TenantID:    "tenant-a",
		PrincipalID: "alice",
		ProfileID:   "prof-1",
		RedirectURI: "https://app.example.com/cb",
	}
	if err := replicaA.Put(ctx, st); err != nil {
		t.Fatalf("initial Put failed: %v", err)
	}
	// Duplicate Put of an active state must fail closed via CAS expected=0.
	if err := replicaB.Put(ctx, st); err == nil {
		t.Fatalf("expected duplicate Put to fail closed")
	}

	// Advance clock past TTL.
	clockMu.Lock()
	now = now.Add(2*time.Minute + time.Millisecond)
	clockMu.Unlock()

	const workers = 16
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		ps := replicaA
		if i%2 == 1 {
			ps = replicaB
		}
		wg.Add(1)
		go func(store *ResourcePendingStateStore) {
			defer wg.Done()
			<-start
			_, err := store.ConsumeBound(ctx, st.State, st.TenantID, st.PrincipalID, st.ProfileID)
			errs <- err
		}(ps)
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		if !errors.Is(err, ErrInvalidOAuthState) {
			t.Fatalf("expired race returned %v, want ErrInvalidOAuthState", err)
		}
	}

	// Rewinding the injected clock cannot resurrect a deleted expired state.
	clockMu.Lock()
	now = now.Add(-1 * time.Minute)
	clockMu.Unlock()
	if _, err := replicaA.Consume(ctx, st.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("Consume after expiry returned %v, want ErrInvalidOAuthState", err)
	}
}

func TestPendingStateInterrogateStoreErrorsFailClosed(t *testing.T) {
	now := time.Date(2026, 12, 8, 6, 15, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	backing := resources.NewMemoryStore()
	wrapper := &interrogateFailingStore{inner: backing}
	ps := NewResourcePendingStateStore(wrapper, 5*time.Minute, clock)
	ctx := context.Background()

	st := OAuthPendingState{
		State:       "state-store-io-error",
		Verifier:    "verifier-io",
		TenantID:    "tenant-a",
		PrincipalID: "alice",
		ProfileID:   "prof-1",
		RedirectURI: "https://app.example.com/cb",
	}
	if err := ps.Put(ctx, st); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	ioErr := fmt.Errorf("injected store i/o failure")
	wrapper.mu.Lock()
	wrapper.failGet = ioErr
	wrapper.mu.Unlock()
	if _, err := ps.ConsumeBound(ctx, st.State, st.TenantID, st.PrincipalID, st.ProfileID); err == nil || errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("ConsumeBound with failing Get = %v, want non-nil non-ErrInvalidOAuthState fail-closed error", err)
	}

	wrapper.mu.Lock()
	wrapper.failGet = nil
	wrapper.failDel = ioErr
	wrapper.mu.Unlock()
	if _, err := ps.ConsumeBound(ctx, st.State, st.TenantID, st.PrincipalID, st.ProfileID); err == nil || errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("ConsumeBound with failing Delete = %v, want non-nil non-ErrInvalidOAuthState error (must not grant consumption)", err)
	}

	wrapper.mu.Lock()
	wrapper.failDel = context.Canceled
	wrapper.mu.Unlock()
	if _, err := ps.ConsumeBound(ctx, st.State, st.TenantID, st.PrincipalID, st.ProfileID); !errors.Is(err, context.Canceled) {
		t.Fatalf("ConsumeBound with context.Canceled Delete = %v, want context.Canceled", err)
	}

	wrapper.mu.Lock()
	wrapper.failDel = nil
	wrapper.mu.Unlock()
	got, err := ps.ConsumeBound(ctx, st.State, st.TenantID, st.PrincipalID, st.ProfileID)
	if err != nil || got.Verifier != st.Verifier {
		t.Fatalf("legitimate ConsumeBound after transient Delete error failed: got=%+v err=%v", got, err)
	}
}
