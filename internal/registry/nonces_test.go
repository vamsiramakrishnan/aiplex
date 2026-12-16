package registry

import (
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/noncetest"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestFirestoreNonceClaims(t *testing.T) {
	store, backend := parityWireFixture(t)
	noncetest.Check(t, store.ModuleResources(), store.ModuleResources())
	until := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	claims := store.ModuleResources().(resources.NonceStore)
	if ok, err := claims.ClaimOnce(t.Context(), "acme", "baic", "opaque", until); err != nil || !ok {
		t.Fatal(ok, err)
	}
	key, _, err := resources.NonceKey("acme", "baic", "opaque", until)
	if err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	for name, doc := range backend.documents {
		if strings.HasSuffix(name, "/documents/aiplex_nonces/"+key) {
			if len(doc.Fields) != 1 || !doc.Fields["expires_at"].GetTimestampValue().AsTime().Equal(until) {
				t.Fatalf("expected only a TTL timestamp: %v", doc.Fields)
			}
			return
		}
	}
	t.Fatal("no replay document under dedicated TTL collection")
}

func TestQuotaEmulatorProcessNonces(t *testing.T) {
	first, second, _ := quotaEmulatorStores(t)
	noncetest.Check(t, first.ModuleResources(), second.ModuleResources())
}

func TestFirestoreNonceContention(t *testing.T) {
	for _, tc := range []struct {
		name      string
		aborts    int
		failure   codes.Code
		replay    bool
		wantClaim bool
		wantCode  codes.Code
		wantCalls int
	}{
		{name: "transient", aborts: 2, wantClaim: true, wantCalls: 3},
		{name: "another replica won", aborts: 1, replay: true, wantCalls: 2},
		{name: "sustained", aborts: 100, wantCode: codes.Aborted, wantCalls: 5},
		{name: "denied", failure: codes.PermissionDenied, wantCode: codes.PermissionDenied, wantCalls: 1},
		{name: "uncertain", failure: codes.DeadlineExceeded, wantCode: codes.DeadlineExceeded, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, wire := parityWireFixture(t)
			claims := store.ModuleResources().(resources.NonceStore)
			until := time.Now().Add(time.Minute)
			claim := func() (bool, error) {
				return claims.ClaimOnce(t.Context(), "acme", "baic", "same", until)
			}
			if tc.replay {
				if ok, err := claim(); !ok || err != nil {
					t.Fatal(ok, err)
				}
			}
			wire.mu.Lock()
			wire.abortCommits, wire.commitFailure = tc.aborts, tc.failure
			before := wire.directCommits
			wire.mu.Unlock()
			ok, err := claim()
			wire.mu.Lock()
			defer wire.mu.Unlock()
			if calls := wire.directCommits - before; ok != tc.wantClaim || status.Code(err) != tc.wantCode || calls != tc.wantCalls {
				t.Fatalf("claimed=%t err=%v calls=%d, want %t %s %d", ok, err, calls, tc.wantClaim, tc.wantCode, tc.wantCalls)
			}
			wantDocs := 0
			if tc.replay || tc.wantClaim {
				wantDocs = 1
			}
			if len(wire.documents) != wantDocs {
				t.Fatalf("unexpected claim count: %d", len(wire.documents))
			}
		})
	}
}
