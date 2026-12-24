package apiserver

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
)

func TestServerCloseNil(t *testing.T) {
	var s *server
	s.close()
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
