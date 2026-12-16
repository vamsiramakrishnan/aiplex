package connections

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type repairingVault struct {
	*versionedFakeSecretStore
	checks    atomic.Int32
	scheduled string
}

func (v *repairingVault) EnsurePredecessorRetired(ctx context.Context, id, committed string) error {
	v.checks.Add(1)
	previous, err := secrets.PreviousVersion(id, committed)
	if err != nil || previous == "" {
		return err
	}
	v.mu.Lock()
	done := v.destroyed[previous] || previous == v.scheduled
	v.mu.Unlock()
	if done {
		return nil
	}
	return v.DestroyVersion(ctx, previous)
}

func TestOAuthVaultBlocksRefreshUntilCleanupRecovers(t *testing.T) {
	f := newOAuthTestFixture(t)
	vault := &repairingVault{versionedFakeSecretStore: f.store}
	f.sessionStore.Manager = vault
	ctx := WithDelegatedPrincipal(t.Context(), "tenant-a", "principal-alice")
	profile := f.profiles["tenant-a/google-ws"]
	access := func() (string, error) {
		return f.runtime.Token(ctx, "tenant-a", "drive-user")
	}
	id := delegatedOAuthSecretID("tenant-a", identityplex.SessionStoreKey("tenant-a", "principal-alice", profile.ID))
	assertState := func(writes, active int, exchanges, checks int32) {
		t.Helper()
		vault.mu.Lock()
		defer vault.mu.Unlock()
		versions := vault.versions[id]
		if len(versions) != writes || len(versions)-len(vault.destroyed) != active || vault.destroyed[versions[writes-1].name] {
			t.Fatalf("unexpected version history after %d refresh attempts", checks)
		}
		if f.refreshCalls.Load() != exchanges || vault.checks.Load() != checks {
			t.Fatalf("exchanges=%d checks=%d", f.refreshCalls.Load(), vault.checks.Load())
		}
		t.Logf("checks=%d provider exchanges=%d versions written=%d active=%d", checks, exchanges, writes, active)
	}

	// A post-commit outage must keep the new grant and access token usable.
	f.advance(301 * time.Second)
	vault.destroyErr = status.Error(codes.PermissionDenied, "private-error")
	if got, err := access(); got != "" || err == nil || errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
		t.Fatalf("expected a cleanup failure after grant rotation, got %v", err)
	}
	if got, err := access(); got != "tok-refreshed-1" || err != nil {
		t.Fatalf("rotated access token unavailable: %v", err)
	}
	assertState(2, 2, 1, 1)

	f.advance(601 * time.Second)
	for range 100 {
		got, err := access()
		if got != "" || !errors.Is(err, identityplex.ErrSessionRefreshUnavailable) || strings.Contains(err.Error(), "private-error") {
			t.Fatalf("expected a redacted, retryable failure, got %v", err)
		}
	}
	assertState(2, 2, 1, 101)
	vault.destroyErr = nil
	if got, err := access(); got != "tok-refreshed-2" || err != nil {
		t.Fatalf("could not recover with the previously rotated grant: %v", err)
	}
	assertState(3, 1, 2, 102)
}

func TestOAuthVaultRepeatedSignOutAcceptsScheduledPredecessor(t *testing.T) {
	f := newOAuthTestFixture(t)
	vault := &repairingVault{versionedFakeSecretStore: f.store}
	f.sessionStore.Manager = vault
	ctx := t.Context()
	profile := f.profiles["tenant-a/google-ws"]
	id := delegatedOAuthSecretID("tenant-a", identityplex.SessionStoreKey("tenant-a", "principal-alice", profile.ID))
	signOut := func() error {
		return f.broker.Revoke(ctx, "tenant-a", "principal-alice", profile)
	}
	// The first sign-out committed a tombstone but lost the cleanup reply.
	vault.destroyErr = status.Error(codes.DeadlineExceeded, "private-error")
	if err := signOut(); err == nil || vault.checks.Load() != 0 || vault.destroyCalls != 1 {
		t.Fatal("initial sign-out must commit before attempting cleanup")
	}
	if err := signOut(); err == nil || strings.Contains(err.Error(), "private-error") || vault.checks.Load() != 1 {
		t.Fatal("expected one metadata check and a redacted cleanup failure")
	}
	// The service now confirms delayed destruction. A fresh destroy request
	// would still fail and must not be sent.
	vault.scheduled = vault.versions[id][0].name
	for range 2 {
		if err := signOut(); err != nil {
			t.Fatal("scheduled destruction must satisfy a repeated sign-out", err)
		}
	}
	versions := vault.versions[id]
	if len(versions) != 2 || vault.destroyCalls != 2 || vault.checks.Load() != 3 || vault.destroyed[versions[1].name] {
		t.Fatal("repeated sign-out appended a version or retried scheduled destruction")
	}
	if got, err := f.broker.AccessToken(ctx, "tenant-a", "principal-alice", profile); got != "" || !errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
		t.Fatal("revocation was lost during cleanup retry")
	}
}

func TestOAuthVaultRefreshChecksOnlyBoundSessions(t *testing.T) {
	ctx := t.Context()
	vault := &repairingVault{versionedFakeSecretStore: newVersionedFakeSecretStore()}
	store := SecretManagerSessionStore{Manager: vault}
	if err := store.Put(ctx, "tenant", "key", []byte("initial")); err != nil {
		t.Fatal(err)
	}
	raw, _, err := vault.GetLatestVersion(ctx, delegatedOAuthSecretID("tenant", "key"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dest := range [][2]string{{"other", "key"}, {"tenant", "other"}} {
		if _, err := vault.PutVersion(ctx, delegatedOAuthSecretID(dest[0], dest[1]), raw); err != nil {
			t.Fatal(err)
		}
		if data, err := store.GetForRefresh(ctx, dest[0], dest[1]); data != nil || err == nil {
			t.Fatal("accepted a session from another binding")
		}
	}
	if err := store.Delete(ctx, "tenant", "key"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetForRefresh(ctx, "tenant", "key"); !errors.Is(err, identityplex.ErrSessionNotFound) {
		t.Fatal("tombstone must remain authoritative", err)
	}
	if err := store.Put(ctx, "tenant", "key", []byte("reauthorized")); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(ctx, "tenant", "key"); string(got) != "reauthorized" || err != nil || vault.checks.Load() != 0 {
		t.Fatal("refresh maintenance ran outside a bound session refresh", err)
	}
	if got, err := store.GetForRefresh(ctx, "tenant", "key"); string(got) != "reauthorized" || err != nil || vault.checks.Load() != 1 {
		t.Fatal("missing bound session check", err)
	}
}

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

func TestOAuthVaultReturnsImmutableGeneration(t *testing.T) {
	ctx := t.Context()
	vault := &repairingVault{versionedFakeSecretStore: newVersionedFakeSecretStore()}
	store := SecretManagerSessionStore{Manager: vault}
	const tenant, key = "tenant-a", "session"
	var previous string
	for i := 1; i <= 2; i++ {
		if err := store.Put(ctx, tenant, key, []byte("sealed")); err != nil {
			t.Fatal(err)
		}
		value, version, err := store.GetSessionVersion(ctx, tenant, key, false)
		if err != nil || string(value) != "sealed" || !strings.HasSuffix(version, fmt.Sprintf("/versions/%d", i)) || version == previous {
			t.Fatal("identical consent must have a new immutable generation")
		}
		previous = version
		value[0] = 0
		fresh, same, err := store.GetSessionVersion(ctx, tenant, key, true)
		if err != nil || string(fresh) != "sealed" || same != version || int(vault.checks.Load()) != i {
			t.Fatal("refresh must check cleanup against the same durable generation")
		}
	}
	if err := store.Delete(ctx, tenant, key); err != nil {
		t.Fatal(err)
	}
	value, version, err := store.GetSessionVersion(ctx, tenant, key, false)
	if value != nil || version != "" || !errors.Is(err, identityplex.ErrSessionNotFound) {
		t.Fatal("a tombstone must never expose a reusable generation")
	}
}
