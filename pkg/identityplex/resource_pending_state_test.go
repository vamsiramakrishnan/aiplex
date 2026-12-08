package identityplex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestResourcePendingStateStoreCRUDExpiryAndRedaction(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	resStore := resources.NewMemoryStore()
	pendingStore := NewResourcePendingStateStore(resStore, 5*time.Minute, clock)

	const rawState = "RAW_STATE_SECRET_VALUE_ABC"
	const rawVerifier = "RAW_PKCE_VERIFIER_XYZ"
	ctx := context.Background()

	st := OAuthPendingState{
		State:       rawState,
		Verifier:    rawVerifier,
		TenantID:    "tenant-a",
		PrincipalID: "alice",
		ProfileID:   "google-ws",
		RedirectURI: "https://app.example.com/cb",
	}
	if err := pendingStore.Put(ctx, st); err != nil {
		t.Fatalf("Put: %v", err)
	}

	// Verify resource ID is SHA-256 hex digest and raw state does not appear in ID or spec.
	wantID := PendingStateResourceID(rawState)
	if wantID == rawState || len(wantID) != 64 {
		t.Fatalf("unexpected digest ID %q", wantID)
	}
	rec, err := resStore.Get(ctx, PendingStatePlatformTenant, KindPendingState, wantID)
	if err != nil {
		t.Fatalf("resources.Store.Get: %v", err)
	}
	if strings.Contains(rec.ID, rawState) || strings.Contains(string(rec.Spec), rawState) {
		t.Fatalf("raw state leaked into resources.Store record: id=%q spec=%s", rec.ID, string(rec.Spec))
	}
	if rendered := fmt.Sprintf("%v|%#v", pendingStore, pendingStore); strings.Contains(rendered, rawState) || strings.Contains(rendered, rawVerifier) {
		t.Fatalf("ResourcePendingStateStore formatting leaked secrets: %s", rendered)
	}

	// Duplicate active Put must fail closed without leaking state/verifier.
	if err := pendingStore.Put(ctx, st); err == nil {
		t.Fatal("expected duplicate Put to fail closed")
	} else if strings.Contains(err.Error(), rawState) || strings.Contains(err.Error(), rawVerifier) {
		t.Fatalf("duplicate Put error leaked state/verifier: %v", err)
	}

	// Missing state fails closed with ErrInvalidOAuthState / ErrInvalidState.
	if _, err := pendingStore.Consume(ctx, "missing-state"); !errors.Is(err, ErrInvalidOAuthState) || !errors.Is(err, ErrInvalidState) {
		t.Fatalf("missing state got %v, want ErrInvalidOAuthState/ErrInvalidState", err)
	}

	// Valid single-use Consume succeeds and deletes the resource.
	got, err := pendingStore.Consume(ctx, rawState)
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	if got.State != rawState || got.Verifier != rawVerifier || got.TenantID != "tenant-a" || got.PrincipalID != "alice" {
		t.Fatalf("unexpected consumed state: %+v", got)
	}
	if _, err := resStore.Get(ctx, PendingStatePlatformTenant, KindPendingState, wantID); !errors.Is(err, resources.ErrNotFound) {
		t.Fatalf("expected consumed state deleted from resources.Store, got %v", err)
	}

	// Replay after consumption fails closed.
	if _, err := pendingStore.Consume(ctx, rawState); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("replay got %v, want ErrInvalidState", err)
	}

	// Expired entry is deleted and fails closed.
	if err := pendingStore.Put(ctx, st); err != nil {
		t.Fatalf("Put before expiry test: %v", err)
	}
	advance(5 * time.Minute)
	if _, err := pendingStore.Consume(ctx, rawState); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("expired Consume got %v, want ErrInvalidState", err)
	}
	if _, err := resStore.Get(ctx, PendingStatePlatformTenant, KindPendingState, wantID); !errors.Is(err, resources.ErrNotFound) {
		t.Fatalf("expected expired state deleted from resources.Store, got %v", err)
	}

	// Put succeeds if an expired un-consumed record shares the same state key.
	st2 := st
	st2.State = "EXPIRING_REUSED_STATE"
	if err := pendingStore.Put(ctx, st2); err != nil {
		t.Fatalf("Put st2: %v", err)
	}
	advance(5 * time.Minute)
	if err := pendingStore.Put(ctx, st2); err != nil {
		t.Fatalf("re-Put after expiry: %v", err)
	}
	if _, err := pendingStore.Consume(ctx, st2.State); err != nil {
		t.Fatalf("Consume after re-Put: %v", err)
	}

	// Verify in-memory PendingStateStore adapter satisfies PendingStateBackend.
	mem := NewPendingStateStore(5*time.Minute, 16, clock)
	var backend PendingStateBackend = mem.Backend()
	if err := backend.Put(ctx, st); err != nil {
		t.Fatalf("adapter Put: %v", err)
	}
	memGot, err := backend.Consume(ctx, rawState)
	if err != nil || memGot.Verifier != rawVerifier {
		t.Fatalf("adapter Consume: got=%+v err=%v", memGot, err)
	}
}

func TestResourcePendingStateStoreCASRace16Goroutines(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	resStore := resources.NewMemoryStore()

	replicaA := NewResourcePendingStateStore(resStore, 10*time.Minute, clock)
	replicaB := NewResourcePendingStateStore(resStore, 10*time.Minute, clock)

	const raceState = "MULTI_REPLICA_RACE_STATE"
	st := OAuthPendingState{
		State:       raceState,
		Verifier:    "RACE_VERIFIER",
		TenantID:    "tenant-a",
		PrincipalID: "alice",
		ProfileID:   "google-ws",
		RedirectURI: "https://app.example.com/cb",
	}
	if err := replicaA.Put(context.Background(), st); err != nil {
		t.Fatalf("replicaA.Put: %v", err)
	}

	const workers = 16
	var ready sync.WaitGroup
	ready.Add(workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var winners atomic.Int64
	var losers atomic.Int64

	for i := 0; i < workers; i++ {
		wg.Add(1)
		store := replicaA
		if i%2 == 1 {
			store = replicaB
		}
		go func(s *ResourcePendingStateStore) {
			defer wg.Done()
			ready.Done()
			<-start
			got, err := s.Consume(context.Background(), raceState)
			switch {
			case err == nil:
				if got.Verifier != "RACE_VERIFIER" {
					t.Errorf("unexpected verifier %q", got.Verifier)
				}
				winners.Add(1)
			case errors.Is(err, ErrInvalidState):
				losers.Add(1)
			default:
				t.Errorf("unexpected error during CAS race: %v", err)
			}
		}(store)
	}

	ready.Wait()
	close(start)
	wg.Wait()

	if winners.Load() != 1 || losers.Load() != 15 {
		t.Fatalf("expected 1 winner and 15 ErrInvalidState losers, got winners=%d losers=%d", winners.Load(), losers.Load())
	}
}

func TestOAuthBrokerWithResourcePendingStateBackend(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := r.ParseForm(); err != nil || r.PostForm.Get("code_verifier") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"tok-durable","refresh_token":"rt-durable","token_type":"Bearer","expires_in":3600,"scope":"openid email"}`)
	}))
	defer srv.Close()

	resStore := resources.NewMemoryStore()
	sessions := NewMemorySessionSecretStore()
	backendA := NewResourcePendingStateStore(resStore, 5*time.Minute, clock)
	backendB := NewResourcePendingStateStore(resStore, 5*time.Minute, clock)

	brokerA, err := NewOAuthBroker(OAuthBrokerConfig{
		HTTP:                 srv.Client(),
		Sessions:             sessions,
		PendingStatesBackend: backendA,
		Clock:                clock,
	})
	if err != nil {
		t.Fatalf("NewOAuthBroker A: %v", err)
	}
	brokerB, err := NewOAuthBroker(OAuthBrokerConfig{
		HTTP:                 srv.Client(),
		Sessions:             sessions,
		PendingStatesBackend: backendB,
		Clock:                clock,
	})
	if err != nil {
		t.Fatalf("NewOAuthBroker B: %v", err)
	}

	profile := OAuthProfile{
		ID:                    "corp-google",
		Preset:                OAuthPresetGoogleWorkspace,
		Issuer:                srv.URL,
		AuthorizationEndpoint: srv.URL + "/auth",
		TokenEndpoint:         srv.URL + "/token",
		ClientID:              "client-1",
		Scopes:                []string{"openid", "email"},
		RedirectURIs:          []string{"https://app.example.com/cb"},
		PKCERequired:          true,
	}

	// Start on replica A, reject wrong principal on replica B without consuming state,
	// then complete cleanly on replica B.
	start, err := brokerA.StartAuthorization(context.Background(), "tenant-a", "alice", profile, "https://app.example.com/cb")
	if err != nil {
		t.Fatalf("StartAuthorization: %v", err)
	}
	if !start.ExpiresAt.Equal(now.Add(5 * time.Minute)) {
		t.Fatalf("ExpiresAt = %v, want %v", start.ExpiresAt, now.Add(5*time.Minute))
	}

	if _, err := brokerB.CompleteAuthorization(context.Background(), "tenant-a", "bob", profile, "code-1", start.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("wrong principal got %v, want ErrInvalidOAuthState", err)
	}
	if _, err := brokerB.CompleteAuthorization(context.Background(), "tenant-b", "alice", profile, "code-1", start.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("wrong tenant got %v, want ErrInvalidOAuthState", err)
	}

	status, err := brokerB.CompleteAuthorization(context.Background(), "tenant-a", "alice", profile, "code-1", start.State)
	if err != nil || !status.Connected || !status.HasRefreshToken {
		t.Fatalf("cross-replica CompleteAuthorization failed: st=%+v err=%v", status, err)
	}

	// Replay on replica A fails closed.
	if _, err := brokerA.CompleteAuthorization(context.Background(), "tenant-a", "alice", profile, "code-1", start.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("replay on replica A got %v, want ErrInvalidOAuthState", err)
	}

	// Verify a custom PendingStateBackend (without ConsumeBound) works and enforces binding.
	custom := &mockPlainPendingBackend{items: map[string]OAuthPendingState{}}
	brokerC, err := NewOAuthBroker(OAuthBrokerConfig{
		HTTP:                 srv.Client(),
		Sessions:             NewMemorySessionSecretStore(),
		PendingStatesBackend: custom,
		Clock:                clock,
	})
	if err != nil {
		t.Fatalf("NewOAuthBroker C: %v", err)
	}
	startC, err := brokerC.StartAuthorization(context.Background(), "tenant-a", "alice", profile, "https://app.example.com/cb")
	if err != nil {
		t.Fatalf("StartAuthorization C: %v", err)
	}
	if st, err := brokerC.CompleteAuthorization(context.Background(), "tenant-a", "alice", profile, "code-2", startC.State); err != nil || !st.Connected {
		t.Fatalf("CompleteAuthorization C failed: st=%+v err=%v", st, err)
	}
	var rawStart json.RawMessage
	rawStart, _ = json.Marshal(startC)
	if strings.Contains(string(rawStart), "verifier") {
		t.Fatalf("start leaked verifier: %s", string(rawStart))
	}
}

type mockPlainPendingBackend struct {
	mu    sync.Mutex
	items map[string]OAuthPendingState
}

func (m *mockPlainPendingBackend) Put(ctx context.Context, st OAuthPendingState) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[st.State] = st
	return nil
}

func (m *mockPlainPendingBackend) Consume(ctx context.Context, state string) (OAuthPendingState, error) {
	if err := ctx.Err(); err != nil {
		return OAuthPendingState{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.items[state]
	if !ok {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	delete(m.items, state)
	return st, nil
}
