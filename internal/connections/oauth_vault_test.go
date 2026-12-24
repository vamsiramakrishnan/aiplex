package connections

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"golang.org/x/time/rate"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newVaultStore() (*versionedFakeSecretStore, *SecretManagerSessionStore) {
	backend := newVersionedFakeSecretStore()
	return backend, newSessionStore(backend, resources.NewMemoryStore())
}

func TestOAuthVaultBlocksRefreshUntilCleanupRecovers(t *testing.T) {
	f := newOAuthTestFixture(t)
	ctx := WithDelegatedPrincipal(t.Context(), "tenant-a", "principal-alice")
	id := delegatedOAuthSecretID("tenant-a", identityplex.SessionStoreKey("tenant-a", "principal-alice", "google-ws"))
	assertState := func(writes, active int, exchanges int32) {
		t.Helper()
		f.store.mu.Lock()
		defer f.store.mu.Unlock()
		versions := f.store.versions[id]
		if len(versions) != writes || len(versions)-len(f.store.destroyed) != active || f.store.destroyed[versions[writes-1].name] || f.refreshCalls.Load() != exchanges {
			t.Fatalf("versions=%d active=%d exchanges=%d", len(versions), len(versions)-len(f.store.destroyed), f.refreshCalls.Load())
		}
	}
	// The rotated grant is stored and usable although the old version stays.
	f.advance(301 * time.Second)
	f.store.destroyErr = status.Error(codes.PermissionDenied, "private-error")
	for range 2 {
		if got, err := f.runtime.Token(ctx, "tenant-a", "drive-user"); got != "tok-refreshed-1" || err != nil {
			t.Fatalf("rotated access token unavailable: %q %v", got, err)
		}
	}
	assertState(2, 2, 1)
	// The next refresh waits, so that no more than one old grant exists.
	f.advance(601 * time.Second)
	attempts := f.store.destroyCalls
	for range 100 {
		got, err := f.runtime.Token(ctx, "tenant-a", "drive-user")
		var unavailable *identityplex.SessionUnavailableError
		if got != "" || !errors.As(err, &unavailable) || unavailable.Reason != identityplex.OAuthReasonCleanupPending || strings.Contains(err.Error(), "private-error") {
			t.Fatalf("expected a redacted, retryable failure, got %q %v", got, err)
		}
	}
	assertState(2, 2, 1)
	if attempts = f.store.destroyCalls - attempts; attempts != 1 {
		t.Fatalf("100 calls at once sent %d destroy requests", attempts)
	}
	f.store.destroyErr = nil
	f.advance(time.Second)
	if got, err := f.runtime.Token(ctx, "tenant-a", "drive-user"); got != "tok-refreshed-2" || err != nil {
		t.Fatalf("could not recover with the previously rotated grant: %q %v", got, err)
	}
	assertState(3, 1, 2)
}

func TestOAuthVaultRetiresOnlyCommittedPredecessors(t *testing.T) {
	ctx := t.Context()
	backend, store := newVaultStore()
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
	if raw, err := store.Get(ctx, "tenant", "profile"); string(raw) != "after-consent" || err != nil {
		t.Fatalf("%q %v", raw, err)
	}
	// The deletion marker before the new sign-in holds no grant.
	versions := backend.versions[id]
	if len(versions) != 4 || !backend.destroyed[versions[0].name] || !backend.destroyed[versions[1].name] || backend.destroyed[versions[3].name] {
		t.Fatal(len(versions), backend.destroyed)
	}
}

func TestOAuthVaultRepeatedSignOutFinishesCleanup(t *testing.T) {
	for name, signOut := range map[string]func(context.Context, *SecretManagerSessionStore) error{
		"nothing to revoke": func(ctx context.Context, store *SecretManagerSessionStore) error {
			return store.Delete(ctx, "tenant", "profile")
		},
		"after the revocation": func(ctx context.Context, store *SecretManagerSessionStore) error {
			if err := store.SignOut(ctx, "tenant", "profile"); err != nil {
				return err
			}
			_, version, err := store.UnrevokedGrant(ctx, "tenant", "profile")
			if err != nil {
				return err
			}
			return store.RemoveGrant(ctx, "tenant", "profile", version)
		},
	} {
		for _, code := range []codes.Code{codes.FailedPrecondition, codes.PermissionDenied, codes.DeadlineExceeded} {
			t.Run(name+", "+code.String(), func(t *testing.T) {
				ctx := t.Context()
				backend, store := newVaultStore()
				if err := store.Put(ctx, "tenant", "profile", []byte("initial")); err != nil {
					t.Fatal(err)
				}
				backend.destroyErr = status.Error(code, "untrusted upstream detail")
				for range 2 {
					if err := signOut(ctx, store); err == nil || strings.Contains(err.Error(), "untrusted") || !strings.Contains(err.Error(), "destroy: "+code.String()) {
						t.Fatalf("suppressed or leaked cleanup error: %v", err)
					}
				}
				if _, err := store.Get(ctx, "tenant", "profile"); identityplex.DelegatedOAuthReason(err) != identityplex.OAuthReasonSignedOut {
					t.Fatal("the sign-out must hold although its cleanup failed", err)
				}
				backend.destroyErr = nil
				for range 2 {
					if err := signOut(ctx, store); err != nil {
						t.Fatal(err)
					}
				}
				versions := backend.versions[delegatedOAuthSecretID("tenant", "profile")]
				if len(versions) != 2 || !backend.destroyed[versions[0].name] || backend.destroyed[versions[1].name] {
					t.Fatal("a repeated sign-out must clean up without another marker")
				}
			})
		}
	}
}

// The refusal is recorded, so it is final for every replica. The version that
// could not be destroyed blocks nothing: nobody refreshes an ended session.
func TestOAuthVaultRefusalStandsWhenItsCleanupFails(t *testing.T) {
	ctx := t.Context()
	backend, store := newVaultStore()
	if err := store.Put(ctx, "tenant", "key", sealedAt(t, "one", store.now())); err != nil {
		t.Fatal(err)
	}
	_, version, _ := sessionToken(t, store)
	backend.destroyErr = status.Error(codes.PermissionDenied, "private")
	if err := store.EndSession(ctx, "tenant", "key", version, identityplex.OAuthReasonSessionPolicy); err != nil {
		t.Fatal(err)
	}
	if token, _, reason := sessionToken(t, store); token != "" || reason != identityplex.OAuthReasonSessionPolicy {
		t.Fatalf("%q %q", token, reason)
	}
	backend.destroyErr = nil
	if err := store.Put(ctx, "tenant", "key", sealedAt(t, "two", store.now())); err != nil {
		t.Fatal(err)
	}
	// The refused version goes with the next refresh.
	if err := prepareRefresh(t, store); err != nil || liveSessions(backend) != 1 {
		t.Fatalf("%v, %d live sessions", err, liveSessions(backend))
	}
}

func TestOAuthVaultRejectsSessionsOfAnotherBinding(t *testing.T) {
	ctx := t.Context()
	backend, store := newVaultStore()
	if err := store.Put(ctx, "tenant", "key", []byte("initial")); err != nil {
		t.Fatal(err)
	}
	raw := backend.versions[delegatedOAuthSecretID("tenant", "key")][0].data
	for _, dest := range [][2]string{{"other", "key"}, {"tenant", "other"}} {
		id := delegatedOAuthSecretID(dest[0], dest[1])
		if _, err := backend.PutVersion(ctx, id, raw); err != nil {
			t.Fatal(err)
		}
		// Waiting does not repair it, so the user is asked to sign in.
		data, err := store.Get(ctx, dest[0], dest[1])
		if data != nil || !errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
			t.Fatal("accepted a session from another binding", err)
		}
		if err := store.Delete(ctx, dest[0], dest[1]); err != nil || !backend.destroyed[backend.versions[id][0].name] {
			t.Fatal("a sign-out must also remove it", err)
		}
		if err := store.Put(ctx, dest[0], dest[1], []byte("new")); err != nil {
			t.Fatal(err)
		}
		if data, err := store.Get(ctx, dest[0], dest[1]); string(data) != "new" || err != nil {
			t.Fatal("a sign-in must replace it", err)
		}
	}
}

func TestOAuthVaultConcurrentSignInsLeaveOneSession(t *testing.T) {
	ctx := t.Context()
	backend := newVersionedFakeSecretStore()
	records := resources.NewMemoryStore()
	var writers sync.WaitGroup
	const count = 4
	for i := range count {
		writers.Go(func() {
			store := newSessionStore(backend, records)
			if err := store.Put(ctx, "tenant", "profile", fmt.Appendf(nil, "session-%d", i)); err != nil {
				t.Error(err)
			}
		})
	}
	writers.Wait()
	store := newSessionStore(backend, records)
	raw, version, err := store.GetSessionVersion(ctx, "tenant", "profile")
	if err != nil || !strings.HasPrefix(string(raw), "session-") {
		t.Fatalf("%q %v", raw, err)
	}
	// The next refresh removes what the concurrent sign-ins left.
	if err := store.PrepareRefresh(ctx, "tenant", "profile", version); err != nil {
		t.Fatal(err)
	}
	if live := count - len(backend.destroyed); live != 1 {
		t.Fatalf("%d live versions", live)
	}
}

func TestOAuthVaultVersionsAreNeverReused(t *testing.T) {
	ctx := t.Context()
	_, store := newVaultStore()
	seen := map[string]bool{}
	for range 3 {
		if err := store.Put(ctx, "tenant", "session", []byte("sealed")); err != nil {
			t.Fatal(err)
		}
		value, version, err := store.GetSessionVersion(ctx, "tenant", "session")
		if err != nil || string(value) != "sealed" || seen[version] {
			t.Fatalf("identical consent must have a new version: %q %v", version, err)
		}
		seen[version] = true
		if same, err := store.SessionVersion(ctx, "tenant", "session"); err != nil || same != version {
			t.Fatalf("%q %q %v", same, version, err)
		}
		if err := store.Delete(ctx, "tenant", "session"); err != nil {
			t.Fatal(err)
		}
		if value, version, err := store.GetSessionVersion(ctx, "tenant", "session"); value != nil || version != "" || !errors.Is(err, identityplex.ErrSessionNotFound) {
			t.Fatal("a sign-out must never expose a version")
		}
	}
}

// Neither a damaged record nor one of a later release may lock the user out.
func TestOAuthVaultSignInRepairsAnUnreadableRecord(t *testing.T) {
	ctx := t.Context()
	backend, store := newVaultStore()
	logs := captureStorageLog(t)
	session := func(token string) []byte { return sealedAt(t, token, store.now()) }
	if err := store.Put(ctx, "tenant", "key", session("one")); err != nil {
		t.Fatal(err)
	}
	_, before, err := store.GetSessionVersion(ctx, "tenant", "key")
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range []string{`{"version":"v2","tenant_id":"tenant","generation":1}`, `{"version":"v1","tenant_id":"other","generation":1}`, `[]`} {
		rec, err := store.Records.Get(ctx, identityplex.PendingStatePlatformTenant, identityplex.KindOAuthSession, recordID("tenant", "key"))
		if err != nil {
			t.Fatal(err)
		}
		rec.Spec = []byte(spec)
		if _, err := store.Records.Put(ctx, rec, rec.Revision); err != nil {
			t.Fatal(err)
		}
		var ended *identityplex.SessionEndedError
		if raw, _, err := store.GetSessionVersion(ctx, "tenant", "key"); raw != nil || !errors.As(err, &ended) || ended.Reason != identityplex.OAuthReasonNoSession {
			t.Fatalf("%s: got a session or %v", spec, err)
		}
		if line := logs.String(); !strings.Contains(line, `"event":"oauth_session_unreadable"`) || !strings.Contains(line, "later release") {
			t.Fatalf("%s: the operator reads %q", spec, line)
		}
		logs.Reset()
		storageErrorLog = new(rate.Sometimes)
		if err := store.Put(ctx, "tenant", "key", session("two")); err != nil {
			t.Fatalf("%s: sign-in: %v", spec, err)
		}
		_, after, err := store.GetSessionVersion(ctx, "tenant", "key")
		if err != nil || after == before {
			t.Fatalf("%s: %q %v", spec, after, err)
		}
		before = after
	}
	if n := len(backend.versions[delegatedOAuthSecretID("tenant", "key")]); n != 4 {
		t.Fatalf("%d versions", n)
	}
}

// captureStorageLog returns what the store logs. The log takes one more event of
// a kind that repeats each time storageErrorLog is renewed.
func captureStorageLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	logger, limit := log.Logger, storageErrorLog
	log.Logger, storageErrorLog = zerolog.New(&logs), new(rate.Sometimes)
	t.Cleanup(func() { log.Logger, storageErrorLog = logger, limit })
	return &logs
}

func TestOAuthVaultCancelledCallerIsNotAStorageFailure(t *testing.T) {
	_, store := newVaultStore()
	if err := store.Put(t.Context(), "tenant", "key", []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	store.Records = cancelingRecords{store.Records, cancel}
	var unavailable *identityplex.SessionUnavailableError
	if _, err := store.SessionVersion(ctx, "tenant", "key"); !errors.Is(err, context.Canceled) || errors.As(err, &unavailable) {
		t.Fatalf("got %v", err)
	}
}

// cancelingRecords fails a read because its caller went away.
type cancelingRecords struct {
	resources.Store
	cancel context.CancelFunc
}

func (c cancelingRecords) Get(ctx context.Context, _, _, _ string) (resources.Record, error) {
	c.cancel()
	return resources.Record{}, ctx.Err()
}

// The next caller must not get the answer that a disconnected one got. A question
// that ran into its time limit counts like a refused one.
func TestOAuthVaultUnansweredQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		s := sharedStore{store, t}
		version := s.signIn("one")
		release220Write(t, backend, sealedAt(t, "two", store.now().Add(time.Second)))
		mustBe(t, backend.DestroyVersion(t.Context(), secretVersion(version)), nil)
		vault := &silentVault{versionedFakeSecretStore: backend}
		store.Manager = vault
		left, leave := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, leave)
		_, _, err := store.GetSessionVersion(left, "tenant", "key")
		mustBe(t, err, context.Canceled)
		for range 5 {
			limited, cancel := context.WithTimeout(t.Context(), time.Second)
			_, _, err := store.GetSessionVersion(limited, "tenant", "key")
			cancel()
			var unavailable *identityplex.SessionUnavailableError
			if !errors.As(err, &unavailable) {
				t.Fatal(err)
			}
		}
		if vault.asked != 2 {
			t.Fatalf("%d questions", vault.asked)
		}
		store.Manager = backend
		bubble.Pass(knownVersionLife)
		s.expect("two")
	})
}

// silentVault never answers a question for metadata.
type silentVault struct {
	*versionedFakeSecretStore
	asked int
}

func (v *silentVault) DescribeVersion(ctx context.Context, _, _ string) (secrets.StoredVersion, error) {
	v.asked++
	<-ctx.Done()
	return secrets.StoredVersion{}, status.FromContextError(ctx.Err()).Err()
}

// hookedVault runs a hook once, at a moment when another replica interferes.
type hookedVault struct {
	*versionedFakeSecretStore
	beforeRead, beforeLatest, beforeAppend, afterAppend func()
	answerLost                                          bool // of the next append, which secrets.Manager repeats
}

func once(hook *func()) {
	if f := *hook; f != nil {
		*hook = nil
		f()
	}
}

func (v *hookedVault) GetVersion(ctx context.Context, name string) ([]byte, error) {
	once(&v.beforeRead)
	return v.versionedFakeSecretStore.GetVersion(ctx, name)
}

func (v *hookedVault) GetLatestVersion(ctx context.Context, id string) ([]byte, string, error) {
	once(&v.beforeLatest)
	return v.versionedFakeSecretStore.GetLatestVersion(ctx, id)
}

func (v *hookedVault) AppendVersion(ctx context.Context, id string, data []byte) (secrets.StoredVersion, error) {
	once(&v.beforeAppend)
	out, err := v.versionedFakeSecretStore.AppendVersion(ctx, id, data)
	once(&v.afterAppend)
	if v.answerLost {
		v.answerLost = false
		return v.versionedFakeSecretStore.AppendVersion(ctx, id, data)
	}
	return out, err
}

func sealedAt(t *testing.T, token string, updated time.Time) []byte {
	t.Helper()
	raw, err := identityplex.MarshalSealedSession(identityplex.OAuthSession{TenantID: "tenant", PrincipalID: "alice", ProfileID: "google-ws", Issuer: "https://accounts.google.com", AccessToken: token, RefreshToken: "refresh", ExpiresAt: updated.Add(time.Hour), UpdatedAt: updated})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func sessionToken(t *testing.T, store *SecretManagerSessionStore) (token, version, reason string) {
	t.Helper()
	raw, version, err := store.GetSessionVersion(t.Context(), "tenant", "key")
	if err != nil {
		return "", "", identityplex.DelegatedOAuthReason(err)
	}
	s, err := identityplex.UnmarshalSealedSession(raw)
	if err != nil {
		t.Fatal(err)
	}
	return s.AccessToken, version, ""
}

// prepareRefresh does what precedes the exchange of the current session.
func prepareRefresh(t *testing.T, store *SecretManagerSessionStore) error {
	t.Helper()
	_, version, _ := sessionToken(t, store)
	return store.PrepareRefresh(t.Context(), "tenant", "key", version)
}

// Two replicas refresh one grant, the provider rotates it for the first request
// and refuses the second, and the refusal is recorded first.
func TestOAuthVaultRotatedGrantDisprovesARefusal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reason  string
		signOut bool
		kept    bool
	}{
		{"refused because it was used", identityplex.OAuthReasonInvalidGrant, false, true},
		{"refused by policy", identityplex.OAuthReasonSessionPolicy, false, false},
		{"signed out afterwards", identityplex.OAuthReasonInvalidGrant, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				backend, store := newVaultStore()
				if err := store.Put(ctx, "tenant", "key", sealedAt(t, "one", store.now())); err != nil {
					t.Fatal(err)
				}
				_, version, _ := sessionToken(t, store)
				if err := store.EndSession(ctx, "tenant", "key", version, tc.reason); err != nil {
					t.Fatal(err)
				}
				want := tc.reason
				if tc.signOut {
					want = identityplex.OAuthReasonSignedOut
					if err := store.Delete(ctx, "tenant", "key"); err != nil {
						t.Fatal(err)
					}
				}
				bubble.Pass(time.Second)
				var changed error
				if !tc.kept {
					changed = identityplex.ErrSessionChanged
				}
				mustBe(t, store.RenewClaim(ctx, "tenant", "key", version, "a"), changed)
				_, err := store.ReplaceSession(ctx, "tenant", "key", version, sealedAt(t, "two", store.now()))
				token, _, reason := sessionToken(t, store)
				if tc.kept && (err != nil || token != "two") {
					t.Fatalf("%q %q %v", token, reason, err)
				}
				if !tc.kept && (!errors.Is(err, identityplex.ErrSessionChanged) || reason != want) {
					t.Fatalf("%q %q %v", token, reason, err)
				}
				if live := liveSessions(backend); (live == 1) != tc.kept {
					t.Fatalf("%d live sessions", live)
				}
			})
		})
	}
}

// liveSessions counts the versions that hold a grant.
func liveSessions(backend *versionedFakeSecretStore) int {
	backend.mu.Lock()
	defer backend.mu.Unlock()
	n := 0
	for _, versions := range backend.versions {
		for _, v := range versions {
			if !backend.destroyed[v.name] && !strings.Contains(string(v.data), `"deleted":true`) {
				n++
			}
		}
	}
	return n
}

func TestOAuthVaultRefreshThatLosesLeavesNoGrant(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name   string
		change func(*SecretManagerSessionStore) error
		token  string
		live   int
	}{
		{"to a sign-out", func(s *SecretManagerSessionStore) error { return s.Delete(ctx, "tenant", "key") }, "", 0},
		{"to a sign-in", func(s *SecretManagerSessionStore) error {
			return s.Put(ctx, "tenant", "key", sealedAt(t, "new", s.now()))
		}, "new", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend, store := newVaultStore()
			if err := store.Put(ctx, "tenant", "key", sealedAt(t, "one", store.now())); err != nil {
				t.Fatal(err)
			}
			_, version, _ := sessionToken(t, store)
			other := newSessionStore(backend, store.Records)
			store.Manager = &hookedVault{versionedFakeSecretStore: backend, afterAppend: func() {
				if err := tc.change(other); err != nil {
					t.Error(err)
				}
			}}
			if _, err := store.ReplaceSession(ctx, "tenant", "key", version, sealedAt(t, "refreshed", store.now())); !errors.Is(err, identityplex.ErrSessionChanged) {
				t.Fatal(err)
			}
			if token, _, _ := sessionToken(t, store); token != tc.token || liveSessions(backend) != tc.live {
				t.Fatalf("%q, %d live sessions", token, liveSessions(backend))
			}
		})
	}
}

// unrecorded runs a write whose version is stored, but the database fails before
// the store can record it.
func unrecorded(t *testing.T, backend *versionedFakeSecretStore, store *SecretManagerSessionStore, write func() error) {
	t.Helper()
	records, vault := store.Records, store.Manager
	store.Manager = &hookedVault{versionedFakeSecretStore: backend, afterAppend: func() { store.Records = failingRecords{records, true} }}
	var unavailable *identityplex.SessionUnavailableError
	if err := write(); !errors.As(err, &unavailable) {
		t.Fatalf("a write without a record must fail: %v", err)
	}
	store.Records, store.Manager = records, vault
}

func signInUnrecorded(t *testing.T, backend *versionedFakeSecretStore, store *SecretManagerSessionStore, token string) {
	t.Helper()
	unrecorded(t, backend, store, func() error {
		return store.Put(t.Context(), "tenant", "key", sealedAt(t, token, store.now()))
	})
}

// A replica stops, or its database fails, between the two writes of a sign-in.
// This can happen more than once in a row.
func TestOAuthVaultUnrecordedSignInsAreRemovedLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		s := sharedStore{store, t}
		signInUnrecorded(t, backend, store, "lost")
		signInUnrecorded(t, backend, store, "lost")
		s.signIn("one")
		// For now they can belong to a sign-in that is about to record them.
		// That is no reason for a refresh to wait.
		for _, live := range []int{3, 1} {
			if err := prepareRefresh(t, store); err != nil || liveSessions(backend) != live {
				t.Fatalf("%v, %d live sessions, want %d", err, liveSessions(backend), live)
			}
			bubble.Pass(unrecordedGrace)
		}

		// Nobody comes back for them after a sign-out.
		for _, signOut := range []func() error{
			func() error { return store.Delete(t.Context(), "tenant", "key") },
			func() error {
				_, version, err := s.signOut()
				if live := liveSessions(backend); live != 1 {
					t.Fatalf("%d grants wait for the revocation", live)
				}
				return errors.Join(err, s.removeGrant(version))
			},
		} {
			for _, before := range []string{"in use", "gone", "signed out"} {
				version := s.signIn("two")
				switch before {
				case "gone": // The sign-out finds only the last one.
					mustBe(t, backend.DestroyVersion(t.Context(), secretVersion(version)), nil)
				case "signed out":
					mustBe(t, signOut(), nil)
				}
				signInUnrecorded(t, backend, store, "lost")
				signInUnrecorded(t, backend, store, "lost")
				mustBe(t, signOut(), nil)
				if live := liveSessions(backend); live != 0 {
					t.Fatalf("%s: %d live sessions after a sign-out", before, live)
				}
			}
		}
	})
}

// The next sign-in has listed them for later, but nobody comes back after a
// sign-out.
func TestOAuthVaultSignOutRemovesWhatFailedSignInsLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		sharedStore{store, t}.signIn("one")
		signInUnrecorded(t, backend, store, "lost")
		sharedStore{store, t}.signIn("two")
		mustBe(t, store.Delete(t.Context(), "tenant", "key"), nil)
		if live := liveSessions(backend); live != 0 {
			t.Fatalf("%d live sessions", live)
		}
	})
}

// secretVersion returns the secret version in the version of a session.
func secretVersion(version string) string {
	name, _, _ := strings.Cut(version, "#")
	return name
}

// While the database takes no writes, a sign-in would leave only a grant that
// nobody has named.
func TestOAuthVaultSignInWithoutADatabaseStoresNothing(t *testing.T) {
	backend, store := newVaultStore()
	store.Records = failingRecords{store.Records, true}
	var unavailable *identityplex.SessionUnavailableError
	if err := store.Put(t.Context(), "tenant", "key", sealedAt(t, "one", store.now())); !errors.As(err, &unavailable) {
		t.Fatal(err)
	}
	if live := liveSessions(backend); live != 0 {
		t.Fatalf("%d live sessions", live)
	}
}

// A provider that rotates refresh tokens leaves the only copy of the new one
// with the replica that asked for it.
func TestOAuthVaultRotatedGrantSurvivesARecordOutage(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		moved, reads, keeps, signsOut bool
	}{
		{name: "record unreadable"},
		{name: "record not writable", reads: true},
		{name: "old version stays", keeps: true},
		{name: "sign-out", signsOut: true},
		{name: "moved", moved: true},
		{name: "moved, old version stays", moved: true, keeps: true},
		{name: "moved, sign-out", moved: true, signsOut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				backend, store := newVaultStore()
				vault := &placedVault{backend, "here", map[string]string{}}
				store.Manager = vault
				signIn := func(token string) {
					if err := store.Put(ctx, "tenant", "key", sealedAt(t, token, store.now())); err != nil {
						t.Fatal(err)
					}
					bubble.Pass(time.Second)
				}
				signIn("zero")
				if tc.moved {
					vault.required = "there"
				}
				signIn("one")
				_, version, _ := sessionToken(t, store)
				records := store.Records
				store.Records = failingRecords{records, tc.reads}
				if tc.keeps {
					backend.destroyErr = status.Error(codes.Unavailable, "private")
				}
				var unavailable *identityplex.SessionUnavailableError
				if _, err := store.ReplaceSession(ctx, "tenant", "key", version, sealedAt(t, "two", store.now())); !errors.As(err, &unavailable) {
					t.Fatal(err)
				}
				store.Records, backend.destroyErr = records, nil
				if tc.signsOut {
					if err := store.Delete(ctx, "tenant", "key"); err != nil || liveSessions(backend) != 0 {
						t.Fatalf("%v, %d live sessions", err, liveSessions(backend))
					}
					return
				}
				if tc.keeps {
					// The provider refuses the used refresh token.
					if err := store.EndSession(ctx, "tenant", "key", version, identityplex.OAuthReasonInvalidGrant); !errors.Is(err, identityplex.ErrSessionChanged) {
						t.Fatal(err)
					}
				}
				if token, _, reason := sessionToken(t, store); token != "two" {
					t.Fatalf("%q %q", token, reason)
				}
				if err := prepareRefresh(t, store); err != nil || liveSessions(backend) != 1 {
					t.Fatalf("%v, %d live sessions", err, liveSessions(backend))
				}
			})
		})
	}
}

// placedVault refuses to add a version to a secret that another storage
// setting created, like secrets.Manager.
type placedVault struct {
	*versionedFakeSecretStore
	required string
	placed   map[string]string
}

func (v *placedVault) RequiredStorage() string { return v.required }

func (v *placedVault) AppendVersion(ctx context.Context, id string, data []byte) (secrets.StoredVersion, error) {
	if place, ok := v.placed[id]; ok && place != v.required {
		return secrets.StoredVersion{}, &secrets.VersionPolicyMismatchError{SecretID: id}
	}
	v.placed[id] = v.required
	out, err := v.versionedFakeSecretStore.AppendVersion(ctx, id, data)
	out.Storage = v.required
	return out, err
}

func (v *placedVault) DescribeVersion(ctx context.Context, id, name string) (secrets.StoredVersion, error) {
	out, err := v.versionedFakeSecretStore.DescribeVersion(ctx, id, name)
	out.Storage = v.placed[id]
	return out, err
}

// failingRecords is a database that answers no write, and no read unless reads
// is set.
type failingRecords struct {
	resources.Store
	reads bool
}

func (f failingRecords) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if !f.reads {
		return resources.Record{}, errors.New("database is down")
	}
	return f.Store.Get(ctx, tenant, kind, id)
}

func (failingRecords) Put(context.Context, resources.Record, uint64) (resources.Record, error) {
	return resources.Record{}, errors.New("database is down")
}

func TestOAuthVaultLostVersionEndsTheSessionAndItsLeftovers(t *testing.T) {
	ctx := t.Context()
	backend, store := newVaultStore()
	put := func(token string) {
		t.Helper()
		if err := store.Put(ctx, "tenant", "key", sealedAt(t, token, store.now())); err != nil {
			t.Fatal(err)
		}
	}
	put("one")
	_, version, _ := sessionToken(t, store)
	// A refresh loses to a sign-in, and its version cannot be destroyed. It is
	// the latest one and holds the newest token.
	store.Manager = &hookedVault{versionedFakeSecretStore: backend, beforeAppend: func() {
		put("two")
		backend.destroyErr = status.Error(codes.PermissionDenied, "denied")
	}}
	if _, err := store.ReplaceSession(ctx, "tenant", "key", version, sealedAt(t, "lost", store.now().Add(time.Minute))); !errors.Is(err, identityplex.ErrSessionChanged) {
		t.Fatal(err)
	}
	backend.destroyErr = nil
	versions := backend.versions[delegatedOAuthSecretID("tenant", "key")]
	if err := backend.DestroyVersion(ctx, versions[1].name); err != nil { // by an administrator
		t.Fatal(err)
	}
	if token, _, reason := sessionToken(t, store); reason != identityplex.OAuthReasonNoSession || liveSessions(backend) != 0 {
		t.Fatalf("%q, reason %q, %d live sessions", token, reason, liveSessions(backend))
	}
	put("three")
	if token, _, reason := sessionToken(t, store); token != "three" {
		t.Fatal(reason)
	}
}

// The remaining tests cover replicas of 2.2.0, which read and write the latest
// version of the secret and nothing else.
func release220Write(t *testing.T, backend *versionedFakeSecretStore, sealed []byte) {
	t.Helper()
	raw, err := json.Marshal(delegatedOAuthSessionEnvelope{Version: "v1", TenantID: "tenant", Key: "key", Deleted: sealed == nil, Sealed: sealed})
	if err == nil {
		_, err = backend.PutVersion(t.Context(), delegatedOAuthSecretID("tenant", "key"), raw)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func release220Read(t *testing.T, backend *versionedFakeSecretStore) (token string) {
	t.Helper()
	raw, _, err := backend.GetLatestVersion(t.Context(), delegatedOAuthSecretID("tenant", "key"))
	if status.Code(err) == codes.FailedPrecondition {
		return "destroyed"
	}
	if err != nil {
		t.Fatal(err)
	}
	env, err := decodeDelegatedSessionEnvelope(raw, "tenant", "key")
	if err != nil {
		t.Fatal(err)
	}
	if env.Deleted {
		return "signed out"
	}
	s, err := identityplex.UnmarshalSealedSession(env.Sealed)
	if err != nil {
		t.Fatal(err)
	}
	return s.AccessToken
}

func TestOAuthVaultSessionsOfRelease220(t *testing.T) {
	now := new(SecretManagerSessionStore).now()
	t.Run("taken over", func(t *testing.T) {
		backend, store := newVaultStore()
		release220Write(t, backend, sealedAt(t, "one", now))
		if token, _, reason := sessionToken(t, store); token != "one" {
			t.Fatal(reason)
		}
	})
	t.Run("replaced by a sign-in that moves to another secret", func(t *testing.T) {
		backend, store := newVaultStore()
		release220Write(t, backend, sealedAt(t, "one", now))
		store.Manager = &placedVault{backend, "there", map[string]string{delegatedOAuthSecretID("tenant", "key"): "here"}}
		if err := store.Put(t.Context(), "tenant", "key", sealedAt(t, "two", now.Add(time.Minute))); err != nil {
			t.Fatal(err)
		}
		if token, _, reason := sessionToken(t, store); token != "two" || liveSessions(backend) != 1 {
			t.Fatalf("%q, reason %q, %d live sessions", token, reason, liveSessions(backend))
		}
	})
	t.Run("taken over while 2.2.0 stores a refreshed one", func(t *testing.T) {
		backend, store := newVaultStore()
		release220Write(t, backend, sealedAt(t, "one", now.Add(-time.Hour)))
		refreshed := sealedAt(t, "two", store.now())
		_, version, _ := sessionToken(t, store)
		release220Write(t, backend, refreshed)
		mustBe(t, backend.DestroyVersion(t.Context(), secretVersion(version)), nil)
		if token, _, reason := sessionToken(t, store); token != "two" {
			t.Fatal(reason)
		}
	})
	// 2.2.0 has destroyed what it replaced, often hundreds of versions. To ask
	// for that again would use up the quota after an upgrade.
	for _, signedOut := range []bool{false, true} {
		t.Run(fmt.Sprintf("many versions, signed out %t", signedOut), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend, store := newVaultStore()
				for range 2 * maxRecordCleanup {
					release220Write(t, backend, sealedAt(t, "one", store.now()))
				}
				if signedOut {
					release220Write(t, backend, nil)
					sharedStore{store, t}.signIn("two")
				}
				sessionToken(t, store)
				bubble.Pass(time.Hour)
				backend.destroyCalls = 0
				if err := prepareRefresh(t, store); err != nil || backend.destroyCalls != 1 {
					t.Fatalf("%v, %d destroy requests", err, backend.destroyCalls)
				}
			})
		})
	}
	t.Run("signed out before the upgrade", func(t *testing.T) {
		backend, store := newVaultStore()
		release220Write(t, backend, sealedAt(t, "one", now))
		release220Write(t, backend, nil)
		if _, _, reason := sessionToken(t, store); reason != identityplex.OAuthReasonNoSession {
			t.Fatal(reason)
		}
	})
	t.Run("sign-in disproves a refusal", func(t *testing.T) {
		backend, store := newVaultStore()
		if err := store.Put(t.Context(), "tenant", "key", sealedAt(t, "one", now)); err != nil {
			t.Fatal(err)
		}
		_, version, _ := sessionToken(t, store)
		release220Write(t, backend, sealedAt(t, "two", now.Add(time.Minute)))
		if err := store.EndSession(t.Context(), "tenant", "key", version, identityplex.OAuthReasonSessionPolicy); !errors.Is(err, identityplex.ErrSessionChanged) {
			t.Fatal(err)
		}
		if token, _, reason := sessionToken(t, store); token != "two" {
			t.Fatal(reason)
		}
	})
	t.Run("sign-out is final", func(t *testing.T) {
		backend, store := newVaultStore()
		if err := store.Put(t.Context(), "tenant", "key", sealedAt(t, "one", now)); err != nil {
			t.Fatal(err)
		}
		if err := store.Delete(t.Context(), "tenant", "key"); err != nil {
			t.Fatal(err)
		}
		if token := release220Read(t, backend); token != "signed out" {
			t.Fatal(token)
		}
		release220Write(t, backend, sealedAt(t, "refreshed meanwhile", now.Add(time.Minute)))
		if _, _, reason := sessionToken(t, store); reason != identityplex.OAuthReasonSignedOut {
			t.Fatal(reason)
		}
	})
	t.Run("a late marker does not hide a new sign-in", func(t *testing.T) {
		backend, store := newVaultStore()
		if err := store.Put(t.Context(), "tenant", "key", sealedAt(t, "one", now)); err != nil {
			t.Fatal(err)
		}
		other := newSessionStore(backend, store.Records)
		store.Manager = &hookedVault{versionedFakeSecretStore: backend, beforeLatest: func() {
			if err := other.Put(t.Context(), "tenant", "key", sealedAt(t, "two", now.Add(time.Minute))); err != nil {
				t.Error(err)
			}
		}}
		if err := store.Delete(t.Context(), "tenant", "key"); err != nil {
			t.Fatal(err)
		}
		if token := release220Read(t, backend); token != "two" {
			t.Fatal(token)
		}
	})
}

// restartedVault counts what a replica asks for after its start.
type restartedVault struct {
	*placedVault
	fail error // of a question for the latest version
	requests
}

type requests struct{ reads, metadata int }

func (v *restartedVault) GetLatestVersion(ctx context.Context, id string) ([]byte, string, error) {
	v.reads++
	if v.fail != nil {
		return nil, "", v.fail
	}
	return v.placedVault.GetLatestVersion(ctx, id)
}

func (v *restartedVault) DescribeVersion(ctx context.Context, id, name string) (secrets.StoredVersion, error) {
	v.metadata++
	return v.placedVault.DescribeVersion(ctx, id, name)
}

// A disabled key concerns every user of a replica, and the quota for metadata is
// small.
func TestOAuthVaultAsksOnceWhyASessionCannotBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const users = 3000
		backend, store := newVaultStore()
		vault := &restartedVault{placedVault: &placedVault{backend, "", map[string]string{}}}
		store.Manager = vault
		sealed := sealedAt(t, "one", store.now())
		for i := range users {
			mustBe(t, store.Put(t.Context(), "tenant", fmt.Sprint("key-", i), sealed), nil)
		}
		vault.metadata = 0
		backend.getErr = status.Error(codes.FailedPrecondition, "the key is disabled")
		for i := range 2 * users {
			var unavailable *identityplex.SessionUnavailableError
			if _, _, err := store.GetSessionVersion(t.Context(), "tenant", fmt.Sprint("key-", i%users)); !errors.As(err, &unavailable) {
				t.Fatal(err)
			}
		}
		if vault.metadata != users {
			t.Fatalf("%d requests for metadata", vault.metadata)
		}
	})
}

// After a rollback 2.2.0 uses only the first secret of the user, once an
// administrator has deleted the one in the wrong place.
func TestOAuthVaultMovedSessionAfterARollback(t *testing.T) {
	first := delegatedOAuthSecretID("tenant", "key")
	for _, tc := range []struct {
		name          string
		before, after func(*testing.T, *versionedFakeSecretStore, *SecretManagerSessionStore) // the rollback
		token, reason string
		live          int
		starts        [2]requests // of three calls
	}{
		{name: "nobody used 2.2.0", token: "moved", live: 1, starts: [2]requests{{reads: 1}, {reads: 1}}},
		{
			name: "signed in",
			after: func(t *testing.T, backend *versionedFakeSecretStore, store *SecretManagerSessionStore) {
				delete(backend.versions, first)
				backend.destroyed = map[string]bool{}
				release220Write(t, backend, sealedAt(t, "newer", store.now()))
			},
			token: "newer", live: 1, starts: [2]requests{{reads: 1, metadata: 1}, {}},
		},
		{
			name: "signed in and out",
			after: func(t *testing.T, backend *versionedFakeSecretStore, _ *SecretManagerSessionStore) {
				release220Write(t, backend, nil)
			},
			// Every call looks for a new sign-in after the end of the session.
			reason: identityplex.OAuthReasonNoSession, starts: [2]requests{{reads: 4, metadata: 2}, {reads: 3, metadata: 1}},
		},
		{
			name: "signed out before the move",
			before: func(t *testing.T, _ *versionedFakeSecretStore, store *SecretManagerSessionStore) {
				mustBe(t, store.Delete(t.Context(), "tenant", "key"), nil)
			},
			token: "moved", live: 1, starts: [2]requests{{reads: 1, metadata: 1}, {reads: 1}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend, store := newVaultStore()
				vault := &placedVault{backend, "here", map[string]string{}}
				store.Manager = vault
				mustBe(t, store.Put(t.Context(), "tenant", "key", sealedAt(t, "first", store.now())), nil)
				if tc.before != nil {
					tc.before(t, backend, store)
				}
				bubble.Pass(time.Minute)
				vault.required = "there"
				mustBe(t, store.Put(t.Context(), "tenant", "key", sealedAt(t, "moved", store.now())), nil)
				bubble.Pass(time.Hour)
				if tc.after != nil {
					tc.after(t, backend, store)
					vault.placed[first] = "there"
				}

				for n, want := range tc.starts {
					restarted := &restartedVault{placedVault: vault}
					store = newSessionStore(restarted, store.Records)
					for range 3 {
						if token, _, reason := sessionToken(t, store); token != tc.token || reason != tc.reason {
							t.Fatalf("%q %q", token, reason)
						}
					}
					if restarted.requests != want {
						t.Fatalf("start %d: %+v, want %+v", n, restarted.requests, want)
					}
				}
				if tc.token != "" {
					mustBe(t, prepareRefresh(t, store), nil)
				}
				if live := liveSessions(backend); live != tc.live {
					t.Fatalf("%d live sessions", live)
				}
			})
		})
	}
}

// The old location can be the reason for the move: it does not answer, perhaps
// for good.
func TestOAuthVaultMovedSessionWhileItsFirstSecretIsGone(t *testing.T) {
	for _, code := range []codes.Code{codes.Unavailable, codes.PermissionDenied} {
		synctest.Test(t, func(t *testing.T) {
			backend, store := newVaultStore()
			vault := &placedVault{backend, "here", map[string]string{}}
			store.Manager = vault
			sharedStore{store, t}.signIn("first")
			bubble.Pass(time.Hour)
			vault.required = "there"
			gone := &restartedVault{placedVault: vault, fail: status.Error(code, "private")}
			restarted := sharedStore{newSessionStore(gone, store.Records), t}
			bubble.Pass(time.Second)
			restarted.signIn("moved") // Whatever 2.2.0 did there is older.
			bubble.Pass(time.Hour)
			restarted.expect("moved")

			// 2.2.0 could have ended the session before this replica started.
			later := newSessionStore(gone, store.Records)
			var unavailable *identityplex.SessionUnavailableError
			if _, _, err := later.GetSessionVersion(t.Context(), "tenant", "key"); !errors.As(err, &unavailable) {
				t.Fatalf("a replica that cannot look must not go on: %v", err)
			}
			gone.fail = status.Error(codes.NotFound, "deleted by an administrator")
			sharedStore{later, t}.expect("moved")
		})
	}
}

// A replica that still has the old setting can finish something in the first
// secret after the session has moved. That is no change by 2.2.0.
func TestOAuthVaultLateWriteToTheFirstSecret(t *testing.T) {
	for name, finish := range map[string]func(old sharedStore, version string, move func()){
		"a refresh": func(old sharedStore, version string, move func()) {
			move()
			store := old.SharedSessionStore.(*SecretManagerSessionStore)
			records := store.Records
			store.Records = failingRecords{records, false} // or it would know better
			var unavailable *identityplex.SessionUnavailableError
			if _, err := old.replace(version, "refreshed"); !errors.As(err, &unavailable) {
				old.t.Fatal(err)
			}
			store.Records = records
		},
		"a sign-out": func(old sharedStore, _ string, move func()) {
			store := old.SharedSessionStore.(*SecretManagerSessionStore)
			vault := store.Manager
			store.Manager = &hookedVault{versionedFakeSecretStore: vault.(*placedVault).versionedFakeSecretStore, beforeAppend: move}
			mustBe(old.t, store.Delete(old.t.Context(), "tenant", "key"), nil)
			store.Manager = vault
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend, store := newVaultStore()
				vault := &placedVault{backend, "here", map[string]string{}}
				store.Manager = vault
				old := sharedStore{store, t}
				version := old.signIn("first")
				moved := &placedVault{backend, "there", vault.placed}
				bubble.Pass(time.Hour)
				finish(old, version, func() {
					sharedStore{newSessionStore(moved, store.Records), t}.signIn("moved")
					bubble.Pass(time.Second)
				})
				bubble.Pass(time.Second)
				restarted := sharedStore{newSessionStore(moved, store.Records), t}
				restarted.expect("moved")
				mustBe(t, prepareRefresh(t, restarted.SharedSessionStore.(*SecretManagerSessionStore)), nil)
				if live := liveSessions(backend); live != 1 {
					t.Fatalf("%d live sessions", live)
				}
			})
		})
	}
}

// Every session of 2.2.0 is taken over by its first call, and two replicas can
// get one at once.
func TestOAuthVaultTwoReplicasTakeOverOneSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		release220Write(t, backend, sealedAt(t, "of 2.2.0", store.now()))
		other := newSessionStore(backend, store.Records)
		store.Manager = &hookedVault{versionedFakeSecretStore: backend, beforeLatest: func() { sharedStore{other, t}.expect("of 2.2.0") }}
		sharedStore{store, t}.expect("of 2.2.0")
	})
}

// meteredVault answers no question for metadata while its quota is used up.
type meteredVault struct {
	*placedVault
	usedUp bool
}

func (v *meteredVault) DescribeVersion(ctx context.Context, id, name string) (secrets.StoredVersion, error) {
	if v.usedUp {
		return secrets.StoredVersion{}, status.Error(codes.ResourceExhausted, "private")
	}
	return v.placedVault.DescribeVersion(ctx, id, name)
}

// After a location was configured the first call of every user asks for
// metadata. An answer that does not come signs nobody out.
func TestOAuthVaultThrottledMetadataEndsNoSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		s := sharedStore{store, t}
		s.signIn("one")
		vault := &meteredVault{&placedVault{backend, "here", map[string]string{delegatedOAuthSecretID("tenant", "key"): "here"}}, true}
		store.Manager = vault
		if reason := s.unavailable(); reason != identityplex.OAuthReasonStorageRateLimited {
			t.Fatal(reason)
		}
		vault.usedUp = false
		s.expect("one")
	})
}

// A user who signed out at 2.2.0 during a rollback stays signed out while nobody
// says how old the deletion marker is.
func TestOAuthVaultMarkerOf220CountsBeforeItsAgeIsKnown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		vault := &meteredVault{placedVault: &placedVault{backend, "here", map[string]string{}}}
		store.Manager = vault
		sharedStore{store, t}.signIn("first")
		vault.required = "there"
		sharedStore{store, t}.signIn("moved")
		bubble.Pass(time.Hour)
		release220Write(t, backend, nil)

		restarted := newSessionStore(vault, store.Records)
		vault.usedUp = true
		for range 2 {
			if reason := (sharedStore{restarted, t}).unavailable(); reason != identityplex.OAuthReasonStorageRateLimited {
				t.Fatal(reason)
			}
		}
		vault.usedUp = false
		if token, _, reason := sessionToken(t, restarted); token != "" || reason != identityplex.OAuthReasonNoSession {
			t.Fatalf("%q %q", token, reason)
		}
	})
}

// The operator configured another location with the upgrade, and the user signs
// in before anybody has used the session of 2.2.0. The new record has to name
// that session although nobody can say where it is stored.
func TestOAuthVaultSignInRemovesTheSessionOf220(t *testing.T) {
	for _, usedUp := range []bool{false, true} {
		t.Run(fmt.Sprintf("metadata quota used up %t", usedUp), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend, store := newVaultStore()
				release220Write(t, backend, sealedAt(t, "of 2.2.0", store.now()))
				store.Manager = &meteredVault{&placedVault{backend, "there", map[string]string{delegatedOAuthSecretID("tenant", "key"): "here"}}, usedUp}
				bubble.Pass(time.Minute)
				s := sharedStore{store, t}
				version := s.signIn("new")
				bubble.Pass(time.Hour)
				mustBe(t, s.PrepareRefresh(t.Context(), "tenant", "key", version), nil)
				if live := liveSessions(backend); live != 1 {
					t.Fatalf("%d live sessions, 2.2.0 reads %q", live, release220Read(t, backend))
				}
			})
		})
	}
}

// 2.2.0 knows the first secret only. While it runs beside this release it can
// store a grant there, also after the session has moved.
func TestOAuthVaultSignOutOfAMovedSessionReaches220(t *testing.T) {
	for name, signOut := range map[string]func(sharedStore) error{
		"nothing to revoke": func(s sharedStore) error { return s.Delete(s.t.Context(), "tenant", "key") },
		"after the revocation": func(s sharedStore) error {
			_, version, err := s.signOut()
			if err != nil {
				return err
			}
			return s.removeGrant(version)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend, store := newVaultStore()
				vault := &placedVault{backend, "here", map[string]string{}}
				store.Manager = vault
				s := sharedStore{store, t}
				s.signIn("first")
				bubble.Pass(time.Hour)
				vault.required = "there"
				s.signIn("moved")
				bubble.Pass(time.Hour)
				release220Write(t, backend, sealedAt(t, "at 2.2.0", store.now()))
				mustBe(t, signOut(s), nil)
				if token := release220Read(t, backend); token == "at 2.2.0" || liveSessions(backend) != 0 {
					t.Fatalf("2.2.0 reads %q, %d live sessions", token, liveSessions(backend))
				}
				destroyed := backend.destroyCalls
				mustBe(t, signOut(s), nil)
				if backend.destroyCalls != destroyed {
					t.Fatalf("a second sign-out sends %d destroy requests", backend.destroyCalls-destroyed)
				}
			})
		})
	}
}
