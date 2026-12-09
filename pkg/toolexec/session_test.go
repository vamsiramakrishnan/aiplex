package toolexec

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func testOwner() SessionOwner {
	return SessionOwner{
		TenantID:      "tenant-a",
		PrincipalID:   "user-alice",
		ActorID:       "agent-1",
		AccessPointID: "ap-1",
		ConnectionID:  "conn-1",
	}
}

func TestSessionStoreOwnershipIsolationBothBackends(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	backends := map[string]func() SessionStore{
		"memory": func() SessionStore {
			return NewMemorySessionStore(WithSessionClock(clock))
		},
		"resource": func() SessionStore {
			return NewResourceSessionStore(resources.NewMemoryStore(), WithSessionClock(clock))
		},
	}

	for name, newStore := range backends {
		t.Run(name, func(t *testing.T) {
			store := newStore()
			owner := testOwner()
			sess := Session{
				ID:              "sess-1",
				Owner:           owner,
				ProtocolVersion: "2025-03-26",
				CreatedAt:       now,
				LastSeenAt:      now,
				ExpiresAt:       now.Add(10 * time.Minute),
			}
			if err := store.Put(ctx, sess); err != nil {
				t.Fatalf("Put: %v", err)
			}

			got, err := store.GetVerified(ctx, owner, sess.ID)
			if err != nil || got.ID != sess.ID || !got.Owner.Equal(owner) {
				t.Fatalf("GetVerified: %+v err=%v", got, err)
			}

			// Cross-tenant hijack fails closed with ErrSessionNotFound.
			crossTenant := owner
			crossTenant.TenantID = "tenant-b"
			if _, err := store.GetVerified(ctx, crossTenant, sess.ID); !errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("cross-tenant GetVerified=%v want ErrSessionNotFound", err)
			}
			if _, err := store.Touch(ctx, crossTenant, sess.ID, 5*time.Minute); !errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("cross-tenant Touch=%v want ErrSessionNotFound", err)
			}
			if err := store.Delete(ctx, crossTenant, sess.ID); !errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("cross-tenant Delete=%v want ErrSessionNotFound", err)
			}

			// Same-tenant cross-principal, cross-actor, cross-AP, and cross-connection hijacks fail with ErrSessionForbidden.
			hijackers := map[string]SessionOwner{
				"different principal": {TenantID: owner.TenantID, PrincipalID: "user-bob", ActorID: owner.ActorID, AccessPointID: owner.AccessPointID, ConnectionID: owner.ConnectionID},
				"different actor":     {TenantID: owner.TenantID, PrincipalID: owner.PrincipalID, ActorID: "agent-2", AccessPointID: owner.AccessPointID, ConnectionID: owner.ConnectionID},
				"empty actor":         {TenantID: owner.TenantID, PrincipalID: owner.PrincipalID, ActorID: "", AccessPointID: owner.AccessPointID, ConnectionID: owner.ConnectionID},
				"different ap":        {TenantID: owner.TenantID, PrincipalID: owner.PrincipalID, ActorID: owner.ActorID, AccessPointID: "ap-2", ConnectionID: owner.ConnectionID},
				"empty ap":            {TenantID: owner.TenantID, PrincipalID: owner.PrincipalID, ActorID: owner.ActorID, AccessPointID: "", ConnectionID: owner.ConnectionID},
				"different conn":      {TenantID: owner.TenantID, PrincipalID: owner.PrincipalID, ActorID: owner.ActorID, AccessPointID: owner.AccessPointID, ConnectionID: "conn-2"},
			}
			for label, hijacker := range hijackers {
				if _, err := store.GetVerified(ctx, hijacker, sess.ID); !errors.Is(err, ErrSessionForbidden) {
					t.Fatalf("%s GetVerified=%v want ErrSessionForbidden", label, err)
				}
				if _, err := store.Touch(ctx, hijacker, sess.ID, 5*time.Minute); !errors.Is(err, ErrSessionForbidden) {
					t.Fatalf("%s Touch=%v want ErrSessionForbidden", label, err)
				}
				if err := store.Delete(ctx, hijacker, sess.ID); !errors.Is(err, ErrSessionForbidden) {
					t.Fatalf("%s Delete=%v want ErrSessionForbidden", label, err)
				}
				hijackSess := sess
				hijackSess.Owner = hijacker
				if err := store.Put(ctx, hijackSess); !errors.Is(err, ErrSessionForbidden) {
					t.Fatalf("%s Put overwrite=%v want ErrSessionForbidden", label, err)
				}
			}

			// Owner session remains intact after all hijack attempts.
			now = now.Add(4 * time.Minute)
			touched, err := store.Touch(ctx, owner, sess.ID, 15*time.Minute)
			if err != nil || !touched.LastSeenAt.Equal(now) || !touched.ExpiresAt.Equal(now.Add(15*time.Minute)) {
				t.Fatalf("owner Touch after hijacks: %+v err=%v", touched, err)
			}

			// Owner can delete, after which GetVerified returns ErrSessionNotFound.
			if err := store.Delete(ctx, owner, sess.ID); err != nil {
				t.Fatalf("owner Delete: %v", err)
			}
			if _, err := store.GetVerified(ctx, owner, sess.ID); !errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("GetVerified after Delete=%v want ErrSessionNotFound", err)
			}
		})
	}
}

func TestSessionStoreTTLExpirationAndBoundedCapacity(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	mem := NewMemorySessionStore(WithSessionClock(clock), WithSessionMaxEntries(2))
	resStore := resources.NewMemoryStore()
	res := NewResourceSessionStore(resStore, WithSessionClock(clock))

	owner := testOwner()
	otherPrincipal := owner
	otherPrincipal.PrincipalID = "user-bob"

	for name, store := range map[string]SessionStore{"memory": mem, "resource": res} {
		t.Run(name, func(t *testing.T) {
			t0 := clock()
			s := Session{ID: "ttl-" + name, Owner: owner, ProtocolVersion: "2025-03-26", CreatedAt: t0, LastSeenAt: t0, ExpiresAt: t0.Add(5 * time.Minute)}
			if err := store.Put(ctx, s); err != nil {
				t.Fatal(err)
			}
			advance(5 * time.Minute)
			if _, err := store.GetVerified(ctx, owner, s.ID); !errors.Is(err, ErrSessionExpired) {
				t.Fatalf("expired GetVerified=%v want ErrSessionExpired", err)
			}
			if _, err := store.Touch(ctx, owner, s.ID, 5*time.Minute); !errors.Is(err, ErrSessionExpired) {
				t.Fatalf("expired Touch=%v want ErrSessionExpired", err)
			}
			// Hijacker still gets ErrSessionForbidden even when expired.
			if _, err := store.GetVerified(ctx, otherPrincipal, s.ID); !errors.Is(err, ErrSessionForbidden) {
				t.Fatalf("expired wrong owner GetVerified=%v want ErrSessionForbidden", err)
			}
			if err := store.Delete(ctx, otherPrincipal, s.ID); !errors.Is(err, ErrSessionForbidden) {
				t.Fatalf("expired wrong owner Delete=%v want ErrSessionForbidden", err)
			}
			if err := store.Delete(ctx, owner, s.ID); err != nil {
				t.Fatalf("owner delete expired session: %v", err)
			}
		})
	}

	// Verify MemorySessionStore bounded capacity purges expired sessions before refusing.
	t0 := clock()
	mem2 := NewMemorySessionStore(WithSessionClock(clock), WithSessionMaxEntries(2))
	if err := mem2.Put(ctx, Session{ID: "s1", Owner: owner, CreatedAt: t0, LastSeenAt: t0, ExpiresAt: t0.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := mem2.Put(ctx, Session{ID: "s2", Owner: owner, CreatedAt: t0, LastSeenAt: t0, ExpiresAt: t0.Add(10 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := mem2.Put(ctx, Session{ID: "s3", Owner: owner, CreatedAt: t0, LastSeenAt: t0, ExpiresAt: t0.Add(10 * time.Minute)}); !errors.Is(err, ErrSessionStoreFull) {
		t.Fatalf("expected ErrSessionStoreFull at capacity, got %v", err)
	}
	advance(2 * time.Minute)
	t1 := clock()
	if err := mem2.Put(ctx, Session{ID: "s3", Owner: owner, CreatedAt: t1, LastSeenAt: t1, ExpiresAt: t1.Add(10 * time.Minute)}); err != nil {
		t.Fatalf("Put after expiry purge failed: %v", err)
	}
	if mem2.Len() != 2 {
		t.Fatalf("Len()=%d want 2", mem2.Len())
	}
}

func TestResourceSessionStore16GoroutineCASRaces(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	rawStore := resources.NewMemoryStore()
	store := NewResourceSessionStore(rawStore, WithSessionClock(clock))
	owner := testOwner()

	// 1) 16-goroutine CAS Put(rec, 0) race with same owner: exactly 1 wins.
	{
		start := make(chan struct{})
		var wins, conflicts atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				err := store.Put(ctx, Session{
					ID:              "race-put-same",
					Owner:           owner,
					ProtocolVersion: "2025-03-26",
					CreatedAt:       now,
					LastSeenAt:      now,
					ExpiresAt:       now.Add(10 * time.Minute),
				})
				if err == nil {
					wins.Add(1)
				} else if errors.Is(err, ErrSessionConflict) && errors.Is(err, resources.ErrConflict) {
					conflicts.Add(1)
				} else {
					t.Errorf("unexpected Put error: %v", err)
				}
			}()
		}
		close(start)
		wg.Wait()
		if wins.Load() != 1 || conflicts.Load() != 15 {
			t.Fatalf("same-owner Put race: wins=%d conflicts=%d", wins.Load(), conflicts.Load())
		}
		// Verify underlying resources.Store uses KindSession ("mcp-session").
		if _, err := rawStore.Get(ctx, owner.TenantID, KindSession, "race-put-same"); err != nil {
			t.Fatalf("missing resource record under KindSession: %v", err)
		}
	}

	// 2) 16-goroutine Put race across 16 distinct principals: 1 wins, 15 get ErrSessionForbidden.
	{
		start := make(chan struct{})
		var wins, forbidden atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				o := owner
				o.PrincipalID = "principal-" + string(rune('a'+idx))
				err := store.Put(ctx, Session{
					ID:              "race-put-diff",
					Owner:           o,
					ProtocolVersion: "2025-03-26",
					CreatedAt:       now,
					LastSeenAt:      now,
					ExpiresAt:       now.Add(10 * time.Minute),
				})
				if err == nil {
					wins.Add(1)
				} else if errors.Is(err, ErrSessionForbidden) {
					forbidden.Add(1)
				} else {
					t.Errorf("unexpected cross-principal Put error: %v", err)
				}
			}(i)
		}
		close(start)
		wg.Wait()
		if wins.Load() != 1 || forbidden.Load() != 15 {
			t.Fatalf("cross-principal Put race: wins=%d forbidden=%d", wins.Load(), forbidden.Load())
		}
	}

	// 3) 16-goroutine concurrent Touch race on a live session.
	{
		start := make(chan struct{})
		var successes atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				_, err := store.Touch(ctx, owner, "race-put-same", time.Duration(idx+1)*time.Minute)
				if err == nil {
					successes.Add(1)
				} else if !errors.Is(err, ErrSessionConflict) {
					t.Errorf("unexpected Touch error: %v", err)
				}
			}(i)
		}
		close(start)
		wg.Wait()
		if successes.Load() == 0 {
			t.Fatal("expected Touch CAS retries to succeed")
		}
	}

	// 4) 16-goroutine CAS Delete race: exactly 1 wins, remaining fail with NotFound/Conflict.
	{
		start := make(chan struct{})
		var wins, misses atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				err := store.Delete(ctx, owner, "race-put-same")
				if err == nil {
					wins.Add(1)
				} else if errors.Is(err, ErrSessionNotFound) || errors.Is(err, ErrSessionConflict) {
					misses.Add(1)
				} else {
					t.Errorf("unexpected Delete error: %v", err)
				}
			}()
		}
		close(start)
		wg.Wait()
		if wins.Load() != 1 || misses.Load() != 15 {
			t.Fatalf("Delete race: wins=%d misses=%d", wins.Load(), misses.Load())
		}
		if _, err := store.GetVerified(ctx, owner, "race-put-same"); !errors.Is(err, ErrSessionNotFound) {
			t.Fatalf("deleted session remained visible: %v", err)
		}
	}
}

func TestGatewaySessionBindingAndHijackRefusal(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	var upstreamCalls atomic.Int32
	var lastSeenHeader atomic.Value
	lastSeenHeader.Store("")
	upstreamSessionToReturn := "sess-alice"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		lastSeenHeader.Store(r.Header.Get("MCP-Session-Id"))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("MCP-Session-Id", upstreamSessionToReturn)
		_, _ = io.WriteString(w, toolResult)
	}))
	defer upstream.Close()

	sessions := NewResourceSessionStore(resources.NewMemoryStore(), WithSessionClock(clock))
	callerCtx := contracts.RequestContext{
		Version:     contracts.Version,
		TenantID:    "tenant-a",
		RequestID:   "req-1",
		PrincipalID: "alice",
		ActorID:     "agent-1",
		ResourceID:  "tool",
	}
	callerAP := "ap-1"

	opts := toolOptions(upstream, nil)
	opts.Prepare = nil
	opts.Sessions = sessions
	opts.SessionTTL = 5 * time.Minute
	opts.Now = clock
	opts.AccessPointID = func(*http.Request) string { return callerAP }
	opts.Context = func(*http.Request) (contracts.RequestContext, error) { return callerCtx, nil }

	gw, err := NewGateway(toolConnection(upstream), opts)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Alice makes initial sessionless call -> upstream issues sess-alice -> bound to Alice.
	w := httptest.NewRecorder()
	gw.ServeHTTP(w, toolRequest(toolBody))
	if w.Code != http.StatusOK || w.Header().Get("MCP-Session-Id") != "sess-alice" {
		t.Fatalf("session creation failed: status=%d hdr=%q body=%s", w.Code, w.Header().Get("MCP-Session-Id"), w.Body.String())
	}

	// 2. Alice uses sess-alice -> succeeds and forwards MCP-Session-Id upstream.
	advance(2 * time.Minute)
	req := toolRequest(toolBody)
	req.Header.Set("MCP-Session-Id", "sess-alice")
	w = httptest.NewRecorder()
	gw.ServeHTTP(w, req)
	if w.Code != http.StatusOK || upstreamCalls.Load() != 2 || lastSeenHeader.Load() != "sess-alice" {
		t.Fatalf("Alice session reuse failed: status=%d calls=%d hdr=%v body=%s", w.Code, upstreamCalls.Load(), lastSeenHeader.Load(), w.Body.String())
	}

	// 3. Cross-principal, cross-actor, cross-AP, and cross-tenant hijacks are refused without reaching upstream.
	for _, tc := range []struct {
		name       string
		wantStatus int
		mutate     func()
	}{
		{"cross-principal", http.StatusForbidden, func() { callerCtx.PrincipalID = "bob" }},
		{"cross-actor", http.StatusForbidden, func() { callerCtx.ActorID = "agent-2" }},
		{"cross-ap", http.StatusForbidden, func() { callerAP = "ap-2" }},
		{"cross-tenant", http.StatusNotFound, func() { callerCtx.TenantID = "tenant-b" }},
	} {
		callerCtx.TenantID, callerCtx.PrincipalID, callerCtx.ActorID, callerAP = "tenant-a", "alice", "agent-1", "ap-1"
		tc.mutate()
		before := upstreamCalls.Load()
		hijack := toolRequest(toolBody)
		hijack.Header.Set("MCP-Session-Id", "sess-alice")
		hw := httptest.NewRecorder()
		gw.ServeHTTP(hw, hijack)
		if hw.Code != tc.wantStatus || upstreamCalls.Load() != before {
			t.Fatalf("%s hijack: status=%d want=%d calls=%d/%d", tc.name, hw.Code, tc.wantStatus, upstreamCalls.Load(), before)
		}
	}

	// Restore Alice's context.
	callerCtx.TenantID, callerCtx.PrincipalID, callerCtx.ActorID, callerAP = "tenant-a", "alice", "agent-1", "ap-1"

	// 4. Upstream attempting to swap session ID mid-session fails closed (502).
	upstreamSessionToReturn = "sess-swapped"
	swapReq := toolRequest(toolBody)
	swapReq.Header.Set("MCP-Session-Id", "sess-alice")
	sw := httptest.NewRecorder()
	gw.ServeHTTP(sw, swapReq)
	if sw.Code != http.StatusBadGateway || sw.Header().Get("MCP-Session-Id") != "" {
		t.Fatalf("session swap was not refused: status=%d hdr=%q", sw.Code, sw.Header().Get("MCP-Session-Id"))
	}
	upstreamSessionToReturn = "sess-alice"

	// 5. Upstream handing out Alice's existing session ID to Bob's sessionless call is refused!
	callerCtx.PrincipalID = "bob"
	adoptW := httptest.NewRecorder()
	gw.ServeHTTP(adoptW, toolRequest(toolBody))
	if adoptW.Code != http.StatusForbidden || adoptW.Header().Get("MCP-Session-Id") != "" {
		t.Fatalf("cross-principal session adoption was not refused: status=%d hdr=%q", adoptW.Code, adoptW.Header().Get("MCP-Session-Id"))
	}

	// 6. Bob cannot DELETE Alice's session; Alice can DELETE it; afterwards it is NotFound.
	delBob := httptest.NewRequest(http.MethodDelete, "https://gateway.example/invoke", nil)
	delBob.Header.Set("MCP-Session-Id", "sess-alice")
	dw := httptest.NewRecorder()
	gw.ServeHTTP(dw, delBob)
	if dw.Code != http.StatusForbidden {
		t.Fatalf("Bob deleted Alice session: status=%d", dw.Code)
	}

	callerCtx.PrincipalID = "alice"
	delAlice := httptest.NewRequest(http.MethodDelete, "https://gateway.example/invoke", nil)
	delAlice.Header.Set("MCP-Session-Id", "sess-alice")
	dw = httptest.NewRecorder()
	gw.ServeHTTP(dw, delAlice)
	if dw.Code != http.StatusNoContent {
		t.Fatalf("Alice delete status=%d body=%s", dw.Code, dw.Body.String())
	}

	afterDel := toolRequest(toolBody)
	afterDel.Header.Set("MCP-Session-Id", "sess-alice")
	aw := httptest.NewRecorder()
	gw.ServeHTTP(aw, afterDel)
	if aw.Code != http.StatusNotFound || aw.Header().Get(errorcode.Header) != "SESSION_NOT_FOUND" {
		t.Fatalf("deleted session remained usable: status=%d code=%s", aw.Code, aw.Header().Get(errorcode.Header))
	}

	// 7. Expired session is refused with 401 SESSION_EXPIRED.
	upstreamSessionToReturn = "sess-expiring"
	cw := httptest.NewRecorder()
	gw.ServeHTTP(cw, toolRequest(toolBody))
	if cw.Code != http.StatusOK {
		t.Fatalf("failed to create sess-expiring: %d", cw.Code)
	}
	advance(6 * time.Minute)
	expReq := toolRequest(toolBody)
	expReq.Header.Set("MCP-Session-Id", "sess-expiring")
	ew := httptest.NewRecorder()
	gw.ServeHTTP(ew, expReq)
	if ew.Code != http.StatusUnauthorized || ew.Header().Get(errorcode.Header) != "SESSION_EXPIRED" {
		t.Fatalf("expired session status=%d code=%s", ew.Code, ew.Header().Get(errorcode.Header))
	}
}

type failingPutSessionStore struct {
	SessionStore
	putErr error
}

func (s failingPutSessionStore) Put(context.Context, Session) error {
	return s.putErr
}

func TestGatewaySettlesTerminalUsageBeforeFailingSessionBind(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("MCP-Session-Id", "sess-new")
		_, _ = io.WriteString(w, toolResult)
	}))
	defer upstream.Close()

	lease := &profiledLease{profile: MeteringProfileToolUsage}
	opts := toolOptions(upstream, &lease.recordingLease)
	opts.Sessions = failingPutSessionStore{
		SessionStore: NewMemorySessionStore(),
		putErr:       errors.New("session store write unavailable"),
	}
	var observedUsage []map[string]int64
	opts.ObserveUsage = func(_ context.Context, counters map[string]int64) {
		observedUsage = append(observedUsage, counters)
	}
	gw, err := NewGateway(toolConnection(upstream), opts)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	gw.ServeHTTP(w, toolRequest(toolBody))

	if w.Code != http.StatusServiceUnavailable || w.Header().Get(errorcode.Header) != "SESSION_UNAVAILABLE" {
		t.Fatalf("expected 503 SESSION_UNAVAILABLE, got status=%d code=%s body=%s", w.Code, w.Header().Get(errorcode.Header), w.Body.String())
	}
	if w.Header().Get("MCP-Session-Id") != "" {
		t.Fatalf("unbound session header leaked: %q", w.Header().Get("MCP-Session-Id"))
	}
	if len(lease.observations) != 1 || !lease.observations[0].Terminal || lease.observations[0].Counters["requests"] != 1 || lease.observations[0].Counters["tool_calls"] != 1 || lease.observations[0].Counters[CounterToolResponseBytes] != int64(len(toolResult)) {
		t.Fatalf("terminal observation missing after failing session bind: %+v", lease.observations)
	}
	if len(lease.results) != 1 || !lease.results[0].Terminal || !lease.results[0].ResponseComplete || lease.results[0].Err != nil || lease.results[0].StatusCode != http.StatusOK {
		t.Fatalf("quota was left unknown instead of settled terminal: %+v", lease.results)
	}
	if len(observedUsage) != 0 {
		t.Fatalf("ObserveUsage should not fire when lease handles usage: %+v", observedUsage)
	}
}
