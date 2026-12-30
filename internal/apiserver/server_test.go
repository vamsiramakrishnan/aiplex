package apiserver

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
)

func TestServerCloseNil(t *testing.T) {
	var s *server
	s.close()
}

// Requests that were cut off, what the parts of the server still hold and the
// connections under them share one deadline. A receiver that does not answer holds
// back neither the others nor the alerts.
func TestServerClosesWithinOneDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := api.NewDrainGate()
		if _, _, ok := gate.Acquire(t.Context()); !ok { // a request that never ends
			t.Fatal("refused")
		}
		var stored, alerted time.Duration
		var released []string
		s := &server{
			requests: gate,
			finish: []func(context.Context){
				func(ctx context.Context) { <-ctx.Done() }, // its receiver does not answer
				func(context.Context) {
					bubble.Take(time.Second)
					stored = bubble.Elapsed()
				},
			},
			stopModules: func(context.Context) { bubble.Take(2 * time.Second) },
			sendAlerts:  func(context.Context) { alerted = bubble.Elapsed() },
			closers: []func(){
				func() { released = append(released, "database") },
				func() { released = append(released, "cache") },
			},
		}
		s.close()
		if stored != cutOffGrace+time.Second {
			t.Errorf("stored after %s, want one second after the requests had their time", stored)
		}
		if want := cutOffGrace + 2*time.Second; alerted != want {
			t.Errorf("alerts were sent after %s, want %s, when the modules have stopped", alerted, want)
		}
		if took := bubble.Elapsed(); took != closeTimeout {
			t.Errorf("closed after %s, want %s", took, closeTimeout)
		}
		if !slices.Equal(released, []string{"cache", "database"}) {
			t.Errorf("released %v", released)
		}
	})
}

func TestNewServerErrorClosesEarlierResourcesWithoutPanic(t *testing.T) {
	t.Setenv("AIPLEX_TAG_KEYS_ALLOWED", "k1,k2,k3,k4,k5,k6,k7,k8,k9,k10,k11,k12,k13,k14,k15,k16,k17")

	var closed []string
	cfg, err := config.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cfg.DevelopmentMode = true
	srv, err := newServer(context.Background(), cfg, serverOptions{
		store: registry.NewMemoryStore(),
		closers: []func(){
			func() { closed = append(closed, "first") },
			func() { closed = append(closed, "second") },
		},
	})
	if err == nil {
		srv.close()
		t.Fatal("expected newServer to fail with 17 tag keys")
	}
	if srv != nil {
		t.Fatalf("expected nil server on error, got %+v", srv)
	}
	if !strings.Contains(err.Error(), "at most 16 keys") {
		t.Fatalf("unexpected error: %v", err)
	}
	wantClosed := []string{"second", "first"}
	if !reflect.DeepEqual(closed, wantClosed) {
		t.Fatalf("earlier closers = %v, want %v", closed, wantClosed)
	}
}

func TestAuditProbeDetailNamesWhereTheAuditLogIsKept(t *testing.T) {
	if got := auditProbeDetail(audit.NewMemoryStore(0), "firestore"); got != "memory" {
		t.Fatalf("in-memory audit store on firestore reported %q, want memory", got)
	}
	var persisted audit.Store = struct{ audit.Store }{}
	if got := auditProbeDetail(persisted, "postgres"); got != "postgres" {
		t.Fatalf("persisted audit store reported %q, want postgres", got)
	}
	if got := auditProbeDetail((&registry.FirestoreStore{}).AuditStore(), "firestore"); got != "firestore" {
		t.Fatalf("firestore audit store reported %q, want firestore", got)
	}
}

// A server that cannot share breakers must not start as if it did.
func TestSharedBreakersNeedASQLStore(t *testing.T) {
	for _, tc := range []struct{ storage, breakers, refused string }{
		{storage: "sqlite", breakers: "store"},
		{storage: "sqlite", breakers: "memory"},
		{storage: "memory", breakers: "memory"},
		{storage: "memory", breakers: "store", refused: "this server uses memory"},
	} {
		s := &server{}
		cfg := &config.Config{StorageBackend: tc.storage, SQLitePath: filepath.Join(t.TempDir(), "aiplex.db"), BreakerBackend: tc.breakers}
		st, err := openServerStorage(t.Context(), cfg, serverOptions{}, s)
		t.Cleanup(s.close)
		if tc.refused != "" {
			if err == nil || !strings.Contains(err.Error(), tc.refused) {
				t.Errorf("%+v: err=%v", tc, err)
			}
			continue
		}
		if err != nil || (st.breakers != nil) != (tc.breakers == "store") {
			t.Errorf("%+v: shared breakers %v, err=%v", tc, st.breakers, err)
		}
	}
}

// A server that cannot share the limit must not start as if it did.
func TestSharedCallerRateLimitNeedsASQLStore(t *testing.T) {
	for _, tc := range []struct{ storage, limits, refused string }{
		{storage: "sqlite", limits: "store"},
		{storage: "sqlite", limits: "memory"},
		{storage: "memory", limits: "memory"},
		{storage: "memory", limits: "store", refused: "this server uses memory"},
	} {
		s := &server{}
		cfg := &config.Config{StorageBackend: tc.storage, SQLitePath: filepath.Join(t.TempDir(), "aiplex.db"), RateLimitBackend: tc.limits}
		st, err := openServerStorage(t.Context(), cfg, serverOptions{}, s)
		t.Cleanup(s.close)
		if tc.refused != "" {
			if err == nil || !strings.Contains(err.Error(), tc.refused) {
				t.Errorf("%+v: err=%v", tc, err)
			}
			continue
		}
		if err != nil || (st.callers != nil) != (tc.limits == "store") {
			t.Errorf("%+v: shared counter %v, err=%v", tc, st.callers, err)
		}
	}
}
