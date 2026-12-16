package connections

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestOAuthVaultRetiresOnlyCommittedPredecessors(t *testing.T) {
	ctx := t.Context()
	backend := newVersionedFakeSecretStore()
	store := SecretManagerSessionStore{Manager: backend}
	id := delegatedOAuthSecretID("tenant", "profile")
	write := func(value string) {
		t.Helper()
		if err := store.Put(ctx, "tenant", "profile", []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	write("initial")
	backend.putErr = errors.New("backend write failure")
	if err := store.Put(ctx, "tenant", "profile", []byte("failed")); err == nil || backend.destroyCalls != 0 {
		t.Fatal("failed write retired a live session")
	}
	backend.putErr = nil
	write("refreshed")
	if err := store.Delete(ctx, "tenant", "profile"); err != nil {
		t.Fatal(err)
	}
	write("after-consent")
	versions := backend.versions[id]
	if len(versions) != 4 || backend.destroyCalls != 3 {
		t.Fatal(len(versions), backend.destroyCalls)
	}
	for i, version := range versions {
		if backend.destroyed[version.name] != (i < 3) {
			t.Fatalf("unexpected state for version %d", i+1)
		}
	}
}

func TestOAuthVaultDeleteRetriesAfterCommittedTombstone(t *testing.T) {
	for _, code := range []codes.Code{codes.FailedPrecondition, codes.PermissionDenied} {
		t.Run(code.String(), func(t *testing.T) {
			ctx := t.Context()
			backend := newVersionedFakeSecretStore()
			store := SecretManagerSessionStore{Manager: backend}
			if err := store.Put(ctx, "tenant", "profile", []byte("initial")); err != nil {
				t.Fatal(err)
			}
			backend.destroyErr = status.Error(code, "untrusted upstream detail")
			if err := store.Delete(ctx, "tenant", "profile"); err == nil || strings.Contains(err.Error(), "untrusted") {
				t.Fatalf("suppressed or leaked cleanup error: %v", err)
			}
			if _, err := store.Get(ctx, "tenant", "profile"); !errors.Is(err, identityplex.ErrSessionNotFound) {
				t.Fatal("tombstone missing after cleanup failure", err)
			}
			backend.destroyErr = nil
			if err := store.Delete(ctx, "tenant", "profile"); err != nil {
				t.Fatal(err)
			}
			versions := backend.versions[delegatedOAuthSecretID("tenant", "profile")]
			if len(versions) != 2 || !backend.destroyed[versions[0].name] || backend.destroyed[versions[1].name] {
				t.Fatal("retry must clean up without appending or destroying the tombstone")
			}
		})
	}
}

func TestOAuthVaultConcurrentWritesLeaveOneActiveVersion(t *testing.T) {
	ctx := t.Context()
	backend := newVersionedFakeSecretStore()
	var writers sync.WaitGroup
	const count = 32
	for i := range count {
		writers.Go(func() {
			store := SecretManagerSessionStore{Manager: backend}
			if err := store.Put(ctx, "tenant", "profile", fmt.Appendf(nil, "session-%d", i)); err != nil {
				t.Error(err)
			}
		})
	}
	writers.Wait()
	versions := backend.versions[delegatedOAuthSecretID("tenant", "profile")]
	if len(versions) != count || len(backend.destroyed) != count-1 || backend.destroyed[versions[count-1].name] {
		t.Fatal("concurrent writes retired the current version or leaked superseded versions")
	}
}
