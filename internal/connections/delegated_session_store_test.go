package connections

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/guides"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// sharedStore is one implementation of the contract with a session of its own.
type sharedStore struct {
	identityplex.SharedSessionStore
	t *testing.T
}

func eachSharedStore(t *testing.T, run func(*testing.T, sharedStore)) {
	for name, open := range map[string]func() identityplex.SharedSessionStore{
		"Secret Manager": func() identityplex.SharedSessionStore { _, s := newVaultStore(); return s },
		"memory":         func() identityplex.SharedSessionStore { return identityplex.NewMemorySessionSecretStore() },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { run(t, sharedStore{open(), t}) })
		})
	}
}

// signIn returns the version of a new session with token.
func (s sharedStore) signIn(token string) string {
	s.t.Helper()
	if err := s.Put(s.t.Context(), "tenant", "key", sealedAt(s.t, token, bubble.Now())); err != nil {
		s.t.Fatal(err)
	}
	return s.expect(token)
}

// expect returns the version of the session, which has to hold token.
func (s sharedStore) expect(token string) string {
	s.t.Helper()
	raw, version, err := s.GetSessionVersion(s.t.Context(), "tenant", "key")
	if err != nil || tokenIn(s.t, raw) != token {
		s.t.Fatalf("got %q and %v, want %q", tokenIn(s.t, raw), err, token)
	}
	if current, err := s.SessionVersion(s.t.Context(), "tenant", "key"); err != nil || current != version {
		s.t.Fatalf("version %q, then %q and %v", version, current, err)
	}
	return version
}

// unavailable returns the reason why a call gets no session for now. The user
// is not asked to sign in.
func (s sharedStore) unavailable() string {
	s.t.Helper()
	raw, _, err := s.GetSessionVersion(s.t.Context(), "tenant", "key")
	var failure *identityplex.SessionUnavailableError
	if raw != nil || !errors.As(err, &failure) {
		s.t.Fatalf("got %q and %v", tokenIn(s.t, raw), err)
	}
	return failure.Reason
}

// signOut returns the token of the grant that the provider has to revoke. The
// user is signed out whatever the store returns.
func (s sharedStore) signOut() (token, version string, err error) {
	s.t.Helper()
	mustBe(s.t, s.SignOut(s.t.Context(), "tenant", "key"), nil)
	raw, version, err := s.UnrevokedGrant(s.t.Context(), "tenant", "key")
	if _, _, got := s.GetSessionVersion(s.t.Context(), "tenant", "key"); identityplex.DelegatedOAuthReason(got) != identityplex.OAuthReasonSignedOut {
		s.t.Fatalf("after the sign-out: %v", got)
	}
	return tokenIn(s.t, raw), version, err
}

func (s sharedStore) claim(version, name string) error {
	return s.ClaimRefresh(s.t.Context(), "tenant", "key", version, name)
}

func (s sharedStore) renew(version, name string) error {
	return s.RenewClaim(s.t.Context(), "tenant", "key", version, name)
}

func (s sharedStore) replace(version, token string) (string, error) {
	return s.ReplaceSession(s.t.Context(), "tenant", "key", version, sealedAt(s.t, token, bubble.Now()))
}

func (s sharedStore) removeGrant(version string) error {
	return s.RemoveGrant(s.t.Context(), "tenant", "key", version)
}

// tokenIn returns the access token of a sealed session, "" for none.
func tokenIn(t *testing.T, sealed []byte) string {
	t.Helper()
	if sealed == nil {
		return ""
	}
	sess, err := identityplex.UnmarshalSealedSession(sealed)
	if err != nil {
		t.Fatal(err)
	}
	return sess.AccessToken
}

func mustBe(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got error %v, want %v", got, want)
	}
}

func TestSharedStoreClaim(t *testing.T) {
	eachSharedStore(t, func(t *testing.T, s sharedStore) {
		version := s.signIn("one")
		mustBe(t, s.claim(version, "a"), nil)
		mustBe(t, s.claim(version, "a"), nil) // The answer to the first request was lost.
		mustBe(t, s.claim(version, "b"), identityplex.ErrRefreshClaimed)
		bubble.Pass(identityplex.RefreshClaimLife * 2 / 3)
		mustBe(t, s.renew(version, "a"), nil)
		bubble.Pass(identityplex.RefreshClaimLife * 2 / 3)
		mustBe(t, s.claim(version, "b"), identityplex.ErrNotStored)
		bubble.Pass(identityplex.RefreshClaimLife / 3)
		mustBe(t, s.claim(version, "b"), nil) // the first one ran out

		mustBe(t, s.ReleaseRefresh(t.Context(), "tenant", "key", "a"), nil) // not its claim any more
		mustBe(t, s.claim(version, "c"), identityplex.ErrRefreshClaimed)
		mustBe(t, s.ReleaseRefresh(t.Context(), "tenant", "key", "b"), nil)
		mustBe(t, s.claim(version, "c"), nil)
		mustBe(t, s.renew(version, "a"), nil) // c sends a refresh token that a has used
		mustBe(t, s.ReleaseRefresh(t.Context(), "tenant", "key", "c"), nil)
		mustBe(t, s.claim(version, "d"), identityplex.ErrNotStored)
		if s.expect("one") != version {
			t.Fatal("a claim changed the version, so every replica would drop its token")
		}

		replaced, err := s.replace(version, "two")
		mustBe(t, err, nil)
		mustBe(t, s.claim(version, "c"), identityplex.ErrSessionChanged)
		mustBe(t, s.renew(version, "a"), identityplex.ErrSessionChanged)
		mustBe(t, s.PrepareRefresh(t.Context(), "tenant", "key", version), identityplex.ErrSessionChanged)
		mustBe(t, s.PrepareRefresh(t.Context(), "tenant", "key", replaced), nil)
		mustBe(t, s.claim(replaced, "d"), nil) // the claim went with the version
		mustBe(t, s.claim(s.signIn("three"), "e"), nil)
	})
}

// A refusal of a grant that has been replaced says nothing about the new one.
func TestSharedStoreEndSession(t *testing.T) {
	eachSharedStore(t, func(t *testing.T, s sharedStore) {
		end := func(version string) error {
			return s.EndSession(t.Context(), "tenant", "key", version, identityplex.OAuthReasonInvalidGrant)
		}
		old := s.signIn("one")
		version, err := s.replace(old, "two")
		mustBe(t, err, nil)
		mustBe(t, end(old), identityplex.ErrSessionChanged)
		if s.expect("two") != version || bubble.Elapsed() != 0 {
			t.Fatalf("version %q after %s", version, bubble.Elapsed())
		}
		mustBe(t, s.claim(version, "a"), nil)
		mustBe(t, end(version), nil)
		_, _, err = s.GetSessionVersion(t.Context(), "tenant", "key")
		if reason := identityplex.DelegatedOAuthReason(err); err == nil || reason != identityplex.OAuthReasonInvalidGrant {
			t.Fatalf("%v, reason %q", err, reason)
		}
		if token, _, err := s.signOut(); token != "" || err != nil {
			t.Fatalf("a sign-out after that has nothing to wait for or to revoke: %q %v", token, err)
		}
	})
}

func TestSharedStoreSignOut(t *testing.T) {
	eachSharedStore(t, func(t *testing.T, s sharedStore) {
		if token, _, err := s.signOut(); token != "" || err != nil {
			t.Fatalf("a user without a session: %q %v", token, err)
		}
		s.signIn("one")
		var version string
		for range 2 {
			token, v, err := s.signOut()
			if token != "one" || err != nil {
				t.Fatalf("got %q %v", token, err)
			}
			version = v
		}
		mustBe(t, s.removeGrant(version), nil)
		if token, _, err := s.signOut(); token != "" || err != nil {
			t.Fatalf("the grant came back: %q %v", token, err)
		}

		s.signIn("two")
		_, version, _ = s.signOut()
		s.signIn("three")
		mustBe(t, s.removeGrant(version), nil)
		s.expect("three")
		if raw, _, err := s.UnrevokedGrant(t.Context(), "tenant", "key"); raw != nil || err != nil {
			t.Fatalf("the provider has to revoke a session in use: %q %v", tokenIn(t, raw), err)
		}
		if token, _, err := s.signOut(); token != "three" || err != nil {
			t.Fatalf("got %q %v", token, err)
		}
	})
}

// The refresh token that comes out of a running exchange is the one that the
// provider has to revoke.
func TestSharedStoreSignOutDuringARefresh(t *testing.T) {
	eachSharedStore(t, func(t *testing.T, s sharedStore) {
		start := func() string {
			version := s.signIn("old")
			mustBe(t, s.claim(version, "a"), nil)
			_, _, err := s.signOut()
			mustBe(t, err, identityplex.ErrRefreshClaimed)
			return version
		}
		end := func(want string) {
			t.Helper()
			token, version, err := s.signOut()
			if token != want || err != nil {
				t.Fatalf("got %q and %v, want %q", token, err, want)
			}
			mustBe(t, s.removeGrant(version), nil)
		}

		version := start()
		_, err := s.replace(version, "new")
		mustBe(t, err, identityplex.ErrSessionChanged)
		end("new")

		start() // The exchange fails.
		mustBe(t, s.ReleaseRefresh(t.Context(), "tenant", "key", "a"), nil)
		end("old")

		version = start() // For a while the replica cannot store the new one.
		for range 3 {
			bubble.Pass(identityplex.RefreshClaimLife * 2 / 3)
			mustBe(t, s.renew(version, "a"), nil)
			mustBe(t, s.claim(version, "b"), identityplex.ErrSessionChanged)
			_, _, err = s.signOut()
			mustBe(t, err, identityplex.ErrRefreshClaimed)
		}
		_, err = s.replace(version, "new")
		mustBe(t, err, identityplex.ErrSessionChanged)
		mustBe(t, s.renew(version, "a"), identityplex.ErrSessionChanged)
		end("new")

		version = s.signIn("old") // Nobody claimed the exchange.
		_, _, err = s.signOut()
		mustBe(t, err, nil)
		mustBe(t, s.renew(version, "a"), nil)
		_, _, err = s.signOut()
		mustBe(t, err, identityplex.ErrRefreshClaimed)
		_, err = s.replace(version, "new")
		mustBe(t, err, identityplex.ErrSessionChanged)
		end("new")

		version = start() // The exchange takes longer than its claim.
		bubble.Pass(identityplex.RefreshClaimLife)
		token, waiting, err := s.signOut()
		if token != "old" || err != nil {
			t.Fatalf("%q %v", token, err)
		}
		_, err = s.replace(version, "late")
		mustBe(t, err, identityplex.ErrSessionChanged)
		mustBe(t, s.removeGrant(waiting), identityplex.ErrGrantNotRevoked)
		end("late")
		mustBe(t, s.removeGrant(waiting), nil) // Nothing is left.

		version = start() // The replica was cut off. It says too late that it keeps the new one.
		bubble.Pass(identityplex.RefreshClaimLife)
		token, waiting, err = s.signOut()
		if token != "old" || err != nil {
			t.Fatalf("%q %v", token, err)
		}
		mustBe(t, s.renew(version, "a"), nil)
		mustBe(t, s.removeGrant(waiting), identityplex.ErrGrantNotRevoked)
		_, err = s.replace(version, "kept")
		mustBe(t, err, identityplex.ErrSessionChanged)
		end("kept")

		version = start()
		bubble.Pass(identityplex.RefreshClaimLife)
		end("old")
		_, err = s.replace(version, "too late")
		mustBe(t, err, identityplex.ErrSessionChanged)
		end("")
	})
}

func TestOAuthVaultSignOutFindsTheGrant(t *testing.T) {
	now := new(SecretManagerSessionStore).now()
	put := func(t *testing.T, store *SecretManagerSessionStore, token string) {
		t.Helper()
		if err := store.Put(t.Context(), "tenant", "key", sealedAt(t, token, now)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		setUp func(*testing.T, *placedVault, *SecretManagerSessionStore)
		grant string
		in220 string // what a 2.2.0 replica reads while the grant waits
	}{
		{"of 2.2.0 that no call has used yet", func(t *testing.T, v *placedVault, _ *SecretManagerSessionStore) {
			release220Write(t, v.versionedFakeSecretStore, sealedAt(t, "one", now))
		}, "one", "signed out"},
		{"that 2.2.0 has refreshed", func(t *testing.T, v *placedVault, s *SecretManagerSessionStore) {
			put(t, s, "one")
			release220Write(t, v.versionedFakeSecretStore, sealedAt(t, "two", now.Add(time.Minute)))
			v.destroyed[v.versions[delegatedOAuthSecretID("tenant", "key")][0].name] = true
		}, "two", "signed out"},
		// No version can be added there, not even a deletion marker.
		{"in another location than the configured one", func(t *testing.T, v *placedVault, s *SecretManagerSessionStore) {
			put(t, s, "one")
			v.required = "there"
		}, "one", "one"},
		{"in the second secret", func(t *testing.T, v *placedVault, s *SecretManagerSessionStore) {
			put(t, s, "one")
			v.required = "there"
			put(t, s, "two")
		}, "two", "destroyed"},
		{"that the provider has refused", func(t *testing.T, _ *placedVault, s *SecretManagerSessionStore) {
			put(t, s, "one")
			_, version, _ := sessionToken(t, s)
			if err := s.EndSession(t.Context(), "tenant", "key", version, identityplex.OAuthReasonSessionPolicy); err != nil {
				t.Fatal(err)
			}
		}, "", "signed out"},
		{"that 2.2.0 has deleted", func(t *testing.T, v *placedVault, _ *SecretManagerSessionStore) {
			release220Write(t, v.versionedFakeSecretStore, nil)
		}, "", "signed out"},
		{"that cannot be decoded", func(t *testing.T, v *placedVault, _ *SecretManagerSessionStore) {
			_, err := v.PutVersion(t.Context(), delegatedOAuthSecretID("tenant", "key"), []byte("damaged"))
			mustBe(t, err, nil)
		}, "", "signed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend, store := newVaultStore()
			vault := &placedVault{backend, "here", map[string]string{delegatedOAuthSecretID("tenant", "key"): "here"}}
			store.Manager = vault
			tc.setUp(t, vault, store)

			// While nobody can read the grant, it stays and the user is signed out.
			s := sharedStore{store, t}
			backend.getErr = status.Error(codes.Unavailable, "private")
			var unavailable *identityplex.SessionUnavailableError
			if _, _, err := s.signOut(); !errors.As(err, &unavailable) || strings.Contains(err.Error(), "private") {
				t.Fatal(err)
			}
			backend.getErr = nil
			var version string
			for range 2 {
				token, v, err := s.signOut()
				if err != nil || token != tc.grant {
					t.Fatalf("got %q and %v, want %q", token, err, tc.grant)
				}
				if token := release220Read(t, backend); token != tc.in220 {
					t.Fatalf("a 2.2.0 replica reads %q, want %q", token, tc.in220)
				}
				version = v
			}
			if err := store.RemoveGrant(t.Context(), "tenant", "key", version); err != nil || liveSessions(backend) != 0 {
				t.Fatalf("%v, %d grants are left", err, liveSessions(backend))
			}
		})
	}
}

// The user signs in again while a sign-out is still at work. The new session
// stays, also while the sign-in has stored its version and not recorded it yet,
// and nobody asks the provider to revoke it.
func TestOAuthVaultSignInDuringASignOutSurvives(t *testing.T) {
	type sharedVault struct {
		sharedStore
		*hookedVault
	}
	revoke := func(t *testing.T, s sharedVault, want string) {
		t.Helper()
		var raw []byte
		var version string
		err := identityplex.ErrRefreshClaimed
		for errors.Is(err, identityplex.ErrRefreshClaimed) {
			raw, version, err = s.UnrevokedGrant(t.Context(), "tenant", "key")
			bubble.Pass(time.Second)
		}
		if token := tokenIn(t, raw); token != want || err != nil {
			t.Fatalf("the provider has to revoke %q, %v, want %q", token, err, want)
		}
		mustBe(t, s.removeGrant(version), nil)
	}
	for name, signOut := range map[string]func(t *testing.T, s sharedVault, signIn func()){
		"finds the grant": func(t *testing.T, s sharedVault, signIn func()) {
			release220Write(t, s.versionedFakeSecretStore, sealedAt(t, "one", bubble.Now()))
			mustBe(t, s.SignOut(t.Context(), "tenant", "key"), nil)
			s.beforeLatest = signIn
			revoke(t, s, "")
		},
		"cleans up": func(t *testing.T, s sharedVault, signIn func()) {
			s.signIn("one")
			mustBe(t, s.SignOut(t.Context(), "tenant", "key"), nil)
			s.beforeLatest = signIn
			revoke(t, s, "one")
		},
		"gets the result of a refresh": func(t *testing.T, s sharedVault, signIn func()) {
			version := s.signIn("one")
			mustBe(t, s.SignOut(t.Context(), "tenant", "key"), nil)
			s.beforeAppend = signIn
			_, err := s.replace(version, "refreshed")
			mustBe(t, err, identityplex.ErrSessionChanged)
			revoke(t, s, "")
		},
		"cleans up after a refresh": func(t *testing.T, s sharedVault, signIn func()) {
			version := s.signIn("one")
			mustBe(t, s.SignOut(t.Context(), "tenant", "key"), nil)
			s.beforeLatest = signIn
			_, err := s.replace(version, "refreshed")
			mustBe(t, err, identityplex.ErrSessionChanged)
			revoke(t, s, "")
		},
	} {
		// The sign-in stores its version at once and records it after two seconds.
		for _, wait := range []time.Duration{time.Second, 3 * time.Second} {
			t.Run(fmt.Sprintf("%s, %s after the sign-in", name, wait), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					backend, store := newVaultStore()
					vault := &hookedVault{versionedFakeSecretStore: backend}
					store.Manager = vault
					slow := newSessionStore(&hookedVault{versionedFakeSecretStore: backend, afterAppend: func() { bubble.Take(2 * time.Second) }}, store.Records)
					signedIn := make(chan error, 1)
					signOut(t, sharedVault{sharedStore{store, t}, vault}, func() {
						go func() { signedIn <- slow.Put(t.Context(), "tenant", "key", sealedAt(t, "two", bubble.Now())) }()
						bubble.Pass(wait)
					})
					mustBe(t, <-signedIn, nil)
					sharedStore{store, t}.expect("two")
					bubble.Pass(unrecordedGrace)
					if err := prepareRefresh(t, store); err != nil || liveSessions(backend) != 1 {
						t.Fatalf("%v, %d live sessions", err, liveSessions(backend))
					}
				})
			})
		}
	}
}

// Reading the secrets can take all the time that the caller has.
func TestOAuthVaultSignOutFinishesAfterItsCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		sharedStore{store, t}.signIn("one")
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		store.Manager = &hookedVault{versionedFakeSecretStore: backend, beforeLatest: func() { bubble.Take(2 * time.Second) }}
		mustBe(t, store.Delete(ctx, "tenant", "key"), nil)
		if live := liveSessions(backend); live != 0 {
			t.Fatalf("%d grants are left", live)
		}
	})
}

// A 2.2.0 replica reads the latest version, also one that a slow refresh
// appended after the deletion marker.
func TestOAuthVaultRefreshAfterASignOutIsCovered(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		backend, store := newVaultStore()
		s := sharedStore{store, t}
		if err := store.Put(t.Context(), "tenant", "key", sealedAt(t, "one", store.now())); err != nil {
			t.Fatal(err)
		}
		_, version, _ := sessionToken(t, store)
		_, waiting, err := s.signOut()
		mustBe(t, err, nil)
		if revoked {
			mustBe(t, s.removeGrant(waiting), nil)
		}
		_, err = store.ReplaceSession(t.Context(), "tenant", "key", version, sealedAt(t, "two", store.now()))
		mustBe(t, err, identityplex.ErrSessionChanged)
		if token := release220Read(t, backend); token != "signed out" {
			t.Fatalf("a 2.2.0 replica uses %q", token)
		}
	}
}

// A refresh that lost to a sign-in cleans up behind itself. By now that user can
// have signed out as well, and a refresh of the second session can have stored a
// version that it has not recorded yet. The sign-out needs that one.
func TestOAuthVaultLateResultLeavesTheGrantOfASignOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		late := sharedStore{store, t}
		other := sharedStore{newSessionStore(backend, store.Records), t}
		one := late.signIn("one")
		recorded := make(chan error)
		store.Manager = &hookedVault{versionedFakeSecretStore: backend, afterAppend: func() {
			two := other.signIn("two")
			mustBe(t, other.claim(two, "a"), nil)
			_, _, err := other.signOut()
			mustBe(t, err, identityplex.ErrRefreshClaimed)
			slow := newSessionStore(&hookedVault{versionedFakeSecretStore: backend, afterAppend: func() { bubble.Take(5 * time.Second) }}, store.Records)
			go func() {
				_, err := sharedStore{slow, t}.replace(two, "refreshed")
				recorded <- err
			}()
			bubble.Pass(time.Second)
		}}
		_, err := late.replace(one, "late")
		mustBe(t, err, identityplex.ErrSessionChanged)
		mustBe(t, <-recorded, identityplex.ErrSessionChanged)
		token, version, err := other.signOut()
		if token != "refreshed" || err != nil {
			t.Fatalf("the provider has to revoke %q, %v", token, err)
		}
		mustBe(t, other.removeGrant(version), nil)
		if live := liveSessions(backend); live != 0 {
			t.Fatalf("%d live sessions", live)
		}
	})
}

// The claim of a refresh has run out, so a sign-out goes on with the old grant.
// While it cleans up, the replica can store the new one after all.
func TestOAuthVaultSignOutLeavesAResultInProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		s := sharedStore{store, t}
		one := s.signIn("one")
		slow := sharedStore{newSessionStore(&hookedVault{versionedFakeSecretStore: backend, afterAppend: func() { bubble.Take(2 * time.Second) }}, store.Records), t}
		recorded := make(chan error, 1)
		store.Manager = &hookedVault{versionedFakeSecretStore: backend, beforeLatest: func() {
			mustBe(t, slow.renew(one, "a"), nil)
			go func() {
				_, err := slow.replace(one, "refreshed")
				recorded <- err
			}()
			bubble.Pass(time.Second)
		}}
		token, old, err := s.signOut()
		if token != "one" || err != nil {
			t.Fatalf("the provider has to revoke %q, %v", token, err)
		}
		mustBe(t, <-recorded, identityplex.ErrSessionChanged)
		mustBe(t, s.removeGrant(old), identityplex.ErrGrantNotRevoked)
		token, refreshed, err := s.signOut()
		if token != "refreshed" || err != nil {
			t.Fatalf("the provider has to revoke %q, %v", token, err)
		}
		mustBe(t, s.removeGrant(refreshed), nil)
		if live := liveSessions(backend); live != 0 {
			t.Fatalf("%d live sessions", live)
		}
	})
}

// While a sign-out waits for a refresh, the database fails for a few attempts to
// store its result.
func TestOAuthVaultUnrecordedResultsGoWithTheGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		s := sharedStore{store, t}
		version := s.signIn("one")
		mustBe(t, s.claim(version, "a"), nil)
		mustBe(t, s.SignOut(t.Context(), "tenant", "key"), nil)
		refreshed := func() error {
			_, err := s.replace(version, "refreshed")
			return err
		}
		for range 3 {
			unrecorded(t, backend, store, refreshed)
		}
		mustBe(t, refreshed(), identityplex.ErrSessionChanged)
		token, version, err := s.signOut()
		if token != "refreshed" || err != nil {
			t.Fatalf("the provider has to revoke %q, %v", token, err)
		}
		mustBe(t, s.removeGrant(version), nil)
		if live := liveSessions(backend); live != 0 {
			t.Fatalf("%d live sessions", live)
		}
	})
}

// Two replicas can exchange one refresh token at once when one of them claims
// nothing. The provider refuses one, and the other one may still have to store
// its result.
func TestOAuthVaultRefusalBeforeTheResultOfAnotherReplica(t *testing.T) {
	t.Run("a second later", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			_, store := newVaultStore()
			s := sharedStore{store, t}
			version, refused := s.signIn("one"), make(chan error)
			go func() {
				refused <- s.EndSession(t.Context(), "tenant", "key", version, identityplex.OAuthReasonInvalidGrant)
			}()
			bubble.Pass(time.Second)
			s.expect("one")
			_, err := s.replace(version, "two")
			mustBe(t, err, nil)
			mustBe(t, <-refused, identityplex.ErrSessionChanged)
			s.expect("two")
		})
	})
	t.Run("stored, but not recorded in time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			backend, store := newVaultStore()
			slow, other := sharedStore{store, t}, sharedStore{newSessionStore(backend, store.Records), t}
			version, found := slow.signIn("one"), ""
			bubble.Pass(time.Second)
			store.Manager = &hookedVault{versionedFakeSecretStore: backend, afterAppend: func() {
				mustBe(t, other.EndSession(t.Context(), "tenant", "key", version, identityplex.OAuthReasonInvalidGrant), identityplex.ErrSessionChanged)
				found = other.expect("two")
			}}
			replaced, err := slow.replace(version, "two")
			mustBe(t, err, nil)
			if replaced != found || slow.expect("two") != found {
				t.Fatalf("version %q, a call had found %q", replaced, found)
			}
		})
	})
	t.Run("stored, and a 2.2.0 replica was refused as well", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			backend, store := newVaultStore()
			slow, other := sharedStore{store, t}, sharedStore{newSessionStore(backend, store.Records), t}
			version := slow.signIn("one")
			store.Manager = &hookedVault{versionedFakeSecretStore: backend, afterAppend: func() {
				release220Write(t, backend, nil)
				mustBe(t, other.EndSession(t.Context(), "tenant", "key", version, identityplex.OAuthReasonInvalidGrant), nil)
			}}
			_, err := slow.replace(version, "two")
			mustBe(t, err, nil)
			slow.expect("two")
		})
	})
}

// Without a revocation endpoint a sign-out does not wait for a refresh. The
// replica with the result cannot reach the database at first, so it stores a
// version that nobody else knows.
func TestOAuthVaultLateResultGoesAfterASignOut(t *testing.T) {
	for name, retry := range map[string]func(sharedStore, string) error{
		"with the next attempt": func(s sharedStore, version string) error { return s.renew(version, "a") },
		"when the replica stops": func(s sharedStore, version string) error {
			_, err := s.replace(version, "refreshed")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend, store := newVaultStore()
				s := sharedStore{store, t}
				version, records := s.signIn("one"), store.Records
				mustBe(t, s.claim(version, "a"), nil)
				mustBe(t, newSessionStore(backend, records).Delete(t.Context(), "tenant", "key"), nil)
				store.Records = failingRecords{records, false}
				if _, err := s.replace(version, "refreshed"); err == nil || liveSessions(backend) != 1 {
					t.Fatalf("%v, %d live sessions", err, liveSessions(backend))
				}
				store.Records = records
				mustBe(t, retry(s, version), identityplex.ErrSessionChanged)
				if live := liveSessions(backend); live != 0 {
					t.Fatalf("%d live sessions", live)
				}
			})
		})
	}
}

// A sign-in overlaps a sign-out, stores its version and fails. Something else is
// stored after it, so no later sign-out finds it as the last version.
func TestOAuthVaultSignInThatFailsDuringASignOut(t *testing.T) {
	type replicas struct {
		sharedStore
		backend *versionedFakeSecretStore
		one     *SecretManagerSessionStore // behind sharedStore
		two     *SecretManagerSessionStore
	}
	fail := func(r replicas) { signInUnrecorded(r.t, r.backend, r.two, "lost") }
	for name, overlap := range map[string]func(replicas){
		"before the result of a refresh": func(r replicas) {
			version := r.signIn("one")
			mustBe(r.t, r.claim(version, "a"), nil)
			mustBe(r.t, r.SignOut(r.t.Context(), "tenant", "key"), nil)
			fail(r)
			_, err := r.replace(version, "refreshed")
			mustBe(r.t, err, identityplex.ErrSessionChanged)
		},
		"before the deletion marker": func(r replicas) {
			r.signIn("one")
			r.one.Manager = &hookedVault{versionedFakeSecretStore: r.backend, beforeAppend: func() { fail(r) }}
			mustBe(r.t, r.Delete(r.t.Context(), "tenant", "key"), nil)
		},
		"before a result that comes too late": func(r replicas) {
			version := r.signIn("one")
			mustBe(r.t, r.claim(version, "a"), nil)
			r.one.Manager = &hookedVault{versionedFakeSecretStore: r.backend, beforeAppend: func() {
				mustBe(r.t, r.two.Delete(r.t.Context(), "tenant", "key"), nil)
				fail(r)
			}}
			_, err := r.replace(version, "refreshed")
			mustBe(r.t, err, identityplex.ErrSessionChanged)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend, one := newVaultStore()
				r := replicas{sharedStore{one, t}, backend, one, newSessionStore(backend, one.Records)}
				overlap(r)
				_, version, err := r.signOut()
				mustBe(t, err, nil)
				mustBe(t, r.removeGrant(version), nil)
				if live := liveSessions(backend); live != 0 {
					t.Fatalf("%d live sessions after another sign-out", live)
				}
			})
		})
	}
}

// The sign-in of the test before can also be slow. Its version has to stay until
// it is recorded.
func TestOAuthVaultSlowSignInDuringASignOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		s := sharedStore{store, t}
		version := s.signIn("one")
		mustBe(t, s.claim(version, "a"), nil)
		mustBe(t, s.SignOut(t.Context(), "tenant", "key"), nil)
		slow := newSessionStore(&hookedVault{versionedFakeSecretStore: backend, afterAppend: func() {
			_, err := s.replace(version, "refreshed")
			mustBe(t, err, identityplex.ErrSessionChanged)
			bubble.Pass(10 * time.Second)
		}}, store.Records)
		mustBe(t, slow.Put(t.Context(), "tenant", "key", sealedAt(t, "two", bubble.Now())), nil)
		s.expect("two")
		bubble.Pass(unrecordedGrace)
		if err := prepareRefresh(t, store); err != nil || liveSessions(backend) != 1 {
			t.Fatalf("%v, %d live sessions", err, liveSessions(backend))
		}
	})
}

// A 2.2.0 replica can store a refreshed session just before the marker.
func TestOAuthVaultMarkerHidesNoGrant(t *testing.T) {
	backend, store := newVaultStore()
	mustBe(t, store.Put(t.Context(), "tenant", "key", sealedAt(t, "one", store.now())), nil)
	store.Manager = &hookedVault{versionedFakeSecretStore: backend, beforeAppend: func() {
		release220Write(t, backend, sealedAt(t, "two", store.now()))
	}}
	mustBe(t, store.Delete(t.Context(), "tenant", "key"), nil)
	if live := liveSessions(backend); live != 0 {
		t.Fatalf("%d grants are left behind the marker", live)
	}
}

func TestOAuthVaultSignInReplacesAWaitingGrant(t *testing.T) {
	backend, store := newVaultStore()
	s := sharedStore{store, t}
	for _, token := range []string{"one", "two"} {
		if err := store.Put(t.Context(), "tenant", "key", sealedAt(t, token, store.now())); err != nil {
			t.Fatal(err)
		}
		if live := liveSessions(backend); live != 1 {
			t.Fatalf("%d grants after the sign-in", live)
		}
		_, _, err := s.signOut()
		mustBe(t, err, nil)
		if live := liveSessions(backend); live != 1 {
			t.Fatalf("%d grants wait for the revocation", live)
		}
	}
}

// Three replicas: one stores a new session, one commits a refresh and one
// begins the next refresh before the first has recorded its session.
func TestOAuthVaultRefreshLeavesASignInInProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		backend, store := newVaultStore()
		first := sharedStore{newSessionStore(backend, store.Records), t}
		old := first.signIn("one")
		store.Manager = &hookedVault{versionedFakeSecretStore: backend, afterAppend: func() {
			refreshed, err := first.replace(old, "refreshed")
			mustBe(t, err, nil)
			mustBe(t, first.PrepareRefresh(ctx, "tenant", "key", refreshed), nil)
		}}
		mustBe(t, store.Put(ctx, "tenant", "key", sealedAt(t, "two", store.now())), nil)
		version := first.expect("two")
		mustBe(t, first.PrepareRefresh(ctx, "tenant", "key", version), nil)
		if live := liveSessions(backend); live != 1 {
			t.Fatalf("%d live sessions", live)
		}
	})
}

// The cleanup list was read together with a version that is outdated by now.
func TestOAuthVaultOutdatedRefreshDestroysNothing(t *testing.T) {
	backend, store := newVaultStore()
	s := sharedStore{store, t}
	put := func(token string) string {
		mustBe(t, store.Put(t.Context(), "tenant", "key", sealedAt(t, token, store.now())), nil)
		return s.expect(token)
	}
	outdated := put("one")
	backend.destroyErr = status.Error(codes.Unavailable, "private")
	put("two")
	backend.destroyErr = nil
	calls := backend.destroyCalls
	mustBe(t, store.PrepareRefresh(t.Context(), "tenant", "key", outdated), identityplex.ErrSessionChanged)
	if backend.destroyCalls != calls {
		t.Fatal("a refresh of an outdated session destroyed a version")
	}
}

// Another replica must not use what a sign-in has stored before the sign-in has
// recorded it. A call could refresh it, and the sign-in would then bring back
// the used refresh token.
func TestOAuthVaultSignInInProgress(t *testing.T) {
	for _, answerLost := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			backend, store := newVaultStore()
			other := newSessionStore(backend, store.Records)
			inUse, refusal := "", identityplex.OAuthReasonNoSession
			for _, next := range []string{"one", "two"} {
				calls := 0
				store.Manager = &hookedVault{versionedFakeSecretStore: backend, answerLost: answerLost, afterAppend: func() {
					calls++
					if token, _, reason := sessionToken(t, other); token != inUse || reason != refusal {
						t.Errorf("a call during the sign-in gets %q %q, want %q %q", token, reason, inUse, refusal)
					}
				}}
				mustBe(t, store.Put(t.Context(), "tenant", "key", sealedAt(t, next, store.now())), nil)
				if token, _, reason := sessionToken(t, other); token != next || calls != 1 {
					t.Fatalf("after the sign-in: %q %q", token, reason)
				}
				inUse, refusal = next, ""
			}
			bubble.Pass(unrecordedGrace)
			if err := prepareRefresh(t, other); err != nil || liveSessions(backend) != 1 {
				t.Fatalf("%v, %d live sessions", err, liveSessions(backend))
			}
		})
	}
}

// The provider refuses the old grant while the user signs in again. The calls
// get its reason until the sign-in is recorded.
func TestOAuthVaultRefusalDuringASignIn(t *testing.T) {
	for _, stored := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			backend, store := newVaultStore()
			other := sharedStore{newSessionStore(backend, store.Records), t}
			one := other.signIn("one")
			bubble.Pass(time.Second)
			refuse := func(want error) func() {
				return func() {
					mustBe(t, other.EndSession(t.Context(), "tenant", "key", one, identityplex.OAuthReasonInvalidGrant), want)
					if token, _, reason := sessionToken(t, store); reason != identityplex.OAuthReasonInvalidGrant {
						t.Errorf("a call during the sign-in gets %q %q", token, reason)
					}
				}
			}
			vault := &hookedVault{versionedFakeSecretStore: backend, beforeAppend: refuse(nil)}
			if stored {
				vault = &hookedVault{versionedFakeSecretStore: backend, afterAppend: refuse(identityplex.ErrSessionChanged)}
			}
			store.Manager = vault
			mustBe(t, store.Put(t.Context(), "tenant", "key", sealedAt(t, "two", store.now())), nil)
			other.expect("two")
			bubble.Pass(unrecordedGrace)
			if err := prepareRefresh(t, store); err != nil || liveSessions(backend) != 1 {
				t.Fatalf("%v, %d live sessions", err, liveSessions(backend))
			}
		})
	}
}

// A sign-in is on its way or has just failed. Between the two requests of a call
// another replica replaces the version, and the user has not signed out.
func TestOAuthVaultCallDuringASecondSignIn(t *testing.T) {
	for name, begin := range map[string]func(*versionedFakeSecretStore, sharedStore) (replace func(), token string){
		"that ends": func(backend *versionedFakeSecretStore, other sharedStore) (func(), string) {
			begun, goOn, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			other.SharedSessionStore.(*SecretManagerSessionStore).Manager = &hookedVault{versionedFakeSecretStore: backend, beforeAppend: func() {
				close(begun)
				<-goOn
			}}
			go func() { done <- other.Put(other.t.Context(), "tenant", "key", sealedAt(other.t, "two", bubble.Now())) }()
			<-begun
			return func() {
				close(goOn)
				mustBe(other.t, <-done, nil)
			}, "two"
		},
		"that failed": func(backend *versionedFakeSecretStore, other sharedStore) (func(), string) {
			version := other.expect("one")
			backend.putErr = status.Error(codes.Internal, "private")
			if err := other.Put(other.t.Context(), "tenant", "key", sealedAt(other.t, "two", bubble.Now())); err == nil {
				other.t.Fatal("the sign-in has to fail")
			}
			backend.putErr = nil
			return func() {
				_, err := other.replace(version, "refreshed")
				mustBe(other.t, err, nil)
			}, "refreshed"
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend, store := newVaultStore()
				s := sharedStore{store, t}
				s.signIn("one")
				bubble.Pass(time.Hour)
				replace, want := begin(backend, sharedStore{newSessionStore(backend, store.Records), t})
				store.Manager = &hookedVault{versionedFakeSecretStore: backend, beforeRead: replace}
				raw, _, err := s.GetSessionVersion(t.Context(), "tenant", "key")
				if got := tokenIn(t, raw); err != nil || got != want {
					t.Fatalf("the call gets %q and %v, want %q", got, err, want)
				}
			})
		})
	}
}

// A replica has refreshed the session and cannot record it. The record says so,
// and the version that it names is gone. A call on another replica must not end
// the session when it does not find the new version either.
func TestOAuthVaultCallWhileAReplicaKeepsTheSession(t *testing.T) {
	for name, tc := range map[string]struct {
		ahead  time.Duration // the clock of the replica with the sign-in
		before func(*testing.T, *versionedFakeSecretStore, *SecretManagerSessionStore)
		after  func(*testing.T, *versionedFakeSecretStore, *SecretManagerSessionStore)
	}{
		"another clock": {ahead: 2 * time.Second},
		"a late write of an older session": {after: func(t *testing.T, backend *versionedFakeSecretStore, _ *SecretManagerSessionStore) {
			release220Write(t, backend, sealedAt(t, "older", bubble.Now().Add(-time.Hour)))
		}},
		"a sign-in that failed": {before: func(t *testing.T, backend *versionedFakeSecretStore, store *SecretManagerSessionStore) {
			signInUnrecorded(t, backend, store, "lost")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend, store := newVaultStore()
				first := newSessionStore(backend, store.Records)
				first.Now = func() time.Time { return bubble.Now().Add(tc.ahead) }
				mustBe(t, first.Put(t.Context(), "tenant", "key", sealedAt(t, "one", first.Now())), nil)
				vault := &restartedVault{placedVault: &placedVault{backend, "", map[string]string{}}}
				s, other := sharedStore{store, t}, sharedStore{newSessionStore(vault, store.Records), t}
				version := s.expect("one")
				bubble.Pass(time.Second)
				mustBe(t, s.claim(version, "a"), nil)
				if tc.before != nil {
					tc.before(t, backend, store)
				}
				unrecorded(t, backend, store, func() error { _, err := s.replace(version, "refreshed"); return err })
				if tc.after != nil {
					tc.after(t, backend, store)
				}
				mustBe(t, s.renew(version, "a"), nil)
				if reason := other.unavailable(); reason != identityplex.OAuthReasonStorageUnavailable || vault.reads > 1 {
					t.Fatalf("%s after %d questions for the latest version", reason, vault.reads)
				}
				_, err := s.replace(version, "refreshed")
				mustBe(t, err, nil)
				other.expect("refreshed")
			})
		})
	}
}

// The user has seen an error. The session is there all the same, once the
// sign-in cannot record it any more.
func TestOAuthVaultCallFindsAnUnrecordedSignIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		signInUnrecorded(t, backend, store, "one")
		signInUnrecorded(t, backend, store, "two")
		for range 2 {
			if _, _, reason := sessionToken(t, store); reason != identityplex.OAuthReasonNoSession {
				t.Fatalf("%s after the write: reason %q", bubble.Elapsed(), reason)
			}
			bubble.Pass(unrecordedGrace / 2)
		}
		sharedStore{store, t}.expect("two")
		bubble.Pass(unrecordedGrace)
		if err := prepareRefresh(t, store); err != nil || liveSessions(backend) != 1 {
			t.Fatalf("%v, %d live sessions", err, liveSessions(backend))
		}
	})
}

func TestOAuthVaultSecretThatWasDeletedMeanwhile(t *testing.T) {
	backend, store := newVaultStore()
	s := sharedStore{store, t}
	release220Write(t, backend, sealedAt(t, "one", store.now()))
	before := s.expect("one")
	backend.versions = map[string][]secretRecordVersion{}
	mustBe(t, store.Put(t.Context(), "tenant", "key", sealedAt(t, "two", store.now())), nil)
	if after := s.expect("two"); after == before {
		t.Fatal("a new session has the version of the old one")
	}
}

// slowDestroy answers no destroy request for the versions in slow.
type slowDestroy struct {
	*versionedFakeSecretStore
	slow map[string]bool
}

func (v slowDestroy) DestroyVersion(ctx context.Context, name string) error {
	if v.slow[name] {
		<-ctx.Done()
		bubble.Pass(time.Millisecond) // Every other limit of the same length has passed too.
	}
	if err := ctx.Err(); err != nil {
		return status.FromContextError(err).Err()
	}
	return v.versionedFakeSecretStore.DestroyVersion(ctx, name)
}

// The next attempt must know what is left, also when Secret Manager has used up
// the time for the cleanup.
func TestOAuthVaultRemembersWhatItCouldNotDestroy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		backend, store := newVaultStore()
		s := sharedStore{store, t}
		vault := slowDestroy{backend, map[string]bool{}}
		store.Manager = vault
		listed := func(want ...string) {
			t.Helper()
			r, err := store.readRecord(ctx, "tenant", "key")
			mustBe(t, err, nil)
			if len(r.Cleanup) != len(want) {
				t.Fatalf("cleanup list %v, want %v", r.Cleanup, want)
			}
			for _, name := range want {
				if _, ok := r.Cleanup[name]; !ok {
					t.Fatalf("cleanup list %v, want %v", r.Cleanup, want)
				}
			}
		}
		name := func(n int) string {
			return fmt.Sprintf("projects/test-proj/secrets/%s/versions/%d", delegatedOAuthSecretID("tenant", "key"), n)
		}

		// A refresh loses to a sign-in and cannot remove its own version, the
		// latest one, which no other replica knows.
		vault.slow[name(3)] = true
		old := s.signIn("one")
		store.Manager = &hookedVault{versionedFakeSecretStore: backend, beforeAppend: func() {
			store.Manager = vault
			s.signIn("two")
		}}
		_, err := s.replace(old, "refreshed")
		mustBe(t, err, identityplex.ErrSessionChanged)
		listed(name(3))
		s.expect("two")

		// What could be destroyed goes off the list although the rest took all
		// the time.
		mustBe(t, store.Delete(ctx, "tenant", "key"), identityplex.ErrGrantNotRemoved)
		listed(name(3))
		vault.slow[name(3)] = false
		mustBe(t, store.Delete(ctx, "tenant", "key"), nil)
		listed()
		if live := liveSessions(backend); live != 0 {
			t.Fatalf("%d live sessions", live)
		}
	})
}

// refusedDestroy refuses the destroy requests for all secrets but one.
type refusedDestroy struct {
	*versionedFakeSecretStore
	allowed string
	refused int
}

func (v *refusedDestroy) DestroyVersion(ctx context.Context, name string) error {
	if secrets.SecretIDOf(name) != v.allowed {
		v.refused++
		return status.Error(codes.PermissionDenied, "private")
	}
	return v.versionedFakeSecretStore.DestroyVersion(ctx, name)
}

// Secret Manager counts refused requests as well, and sign-ins need the same
// quota for writes.
func TestOAuthVaultFailedCleanupsTakeTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const users = 20
		backend, store := newVaultStore()
		vault := &refusedDestroy{versionedFakeSecretStore: backend}
		store.Manager = vault
		key := func(user int) string { return fmt.Sprint("user-", user) }
		version := func(user int) string {
			version, err := store.SessionVersion(t.Context(), "tenant", key(user))
			mustBe(t, err, nil)
			return version
		}
		refresh := func(user int) error {
			return store.PrepareRefresh(t.Context(), "tenant", key(user), version(user))
		}
		// Each user has a second session, and the first one could not be destroyed.
		for user := range 2 * users {
			mustBe(t, store.Put(t.Context(), "tenant", key(user%users), sealedAt(t, "token", bubble.Now())), nil)
		}
		vault.refused = 0
		for range 10 {
			for user := range users {
				var unavailable *identityplex.SessionUnavailableError
				if err := refresh(user); !errors.As(err, &unavailable) || unavailable.Reason != identityplex.OAuthReasonCleanupPending {
					t.Fatalf("user %d: %v", user, err)
				}
			}
			bubble.Pass(time.Second)
		}
		if vault.refused != 10 {
			t.Fatalf("%d refreshes sent %d destroy requests in 10 seconds", 10*users, vault.refused)
		}
		// A user has to wait no longer when another replica has cleaned up.
		vault.allowed = delegatedOAuthSecretID("tenant", key(0))
		_ = refresh(1) // It takes the turn of this second.
		mustBe(t, newSessionStore(vault, store.Records).PrepareRefresh(t.Context(), "tenant", key(0), version(0)), nil)
		mustBe(t, refresh(0), nil)
		// When one cleanup works again, all others go on at once.
		bubble.Pass(time.Second)
		vault.allowed = delegatedOAuthSecretID("tenant", key(users-1))
		mustBe(t, refresh(users-1), nil)
		vault.refused = 0
		for user := range users {
			_ = refresh(user)
		}
		if vault.refused != users-2 {
			t.Fatalf("%d of %d users tried again", vault.refused, users-2)
		}
	})
}

// Why a session ended is known without Secret Manager.
func TestOAuthVaultRecordedEndStands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		s := sharedStore{store, t}
		mustBe(t, s.EndSession(t.Context(), "tenant", "key", s.signIn("one"), identityplex.OAuthReasonSessionPolicy), nil)
		backend.getErr = status.Error(codes.Unavailable, "private")
		if _, _, reason := sessionToken(t, store); reason != identityplex.OAuthReasonSessionPolicy {
			t.Fatal(reason)
		}
	})
}

// The record stays small although nothing can be destroyed for a long time.
func TestOAuthVaultCleanupListIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, store := newVaultStore()
		s := sharedStore{store, t}
		backend.destroyErr = status.Error(codes.PermissionDenied, "private")
		for range maxRecordCleanup + 2 {
			s.signIn("token")
			bubble.Pass(time.Minute)
		}
		r, err := store.readRecord(t.Context(), "tenant", "key")
		mustBe(t, err, nil)
		versions := backend.versions[delegatedOAuthSecretID("tenant", "key")]
		_, oldest := r.Cleanup[versions[0].name]
		_, latest := r.Cleanup[versions[maxRecordCleanup].name]
		if len(r.Cleanup) != maxRecordCleanup || oldest || !latest {
			t.Fatalf("%d entries, the oldest version is one of them: %t, the last replaced one: %t", len(r.Cleanup), oldest, latest)
		}
	})
}

// A session can be older than the setting for its location.
func TestOAuthVaultLocationConfiguredAfterTheSignIn(t *testing.T) {
	for configured, want := range map[string]string{"here": "", "there": identityplex.OAuthReasonStoragePolicy} {
		backend, store := newVaultStore()
		mustBe(t, store.Put(t.Context(), "tenant", "key", sealedAt(t, "one", store.now())), nil)
		store.Manager = &placedVault{backend, configured, map[string]string{delegatedOAuthSecretID("tenant", "key"): "here"}}
		if _, _, reason := sessionToken(t, store); reason != want {
			t.Errorf("stored here, configured %s: reason %q, want %q", configured, reason, want)
		}
		if r, err := store.readRecord(t.Context(), "tenant", "key"); err != nil || r.Storage != "here" {
			t.Errorf("the record says %q, %v", r.Storage, err)
		}
	}
}

// otherStorageVault stores every version elsewhere than configured. For
// example, the setting names a KMS key by project number, and Secret Manager
// answers with the project ID.
type otherStorageVault struct{ *versionedFakeSecretStore }

func (otherStorageVault) RequiredStorage() string { return "configured" }

func (otherStorageVault) AppendVersion(_ context.Context, id string, _ []byte) (secrets.StoredVersion, error) {
	return secrets.StoredVersion{}, &secrets.VersionPolicyMismatchError{SecretID: id, ActualSummary: "actual"}
}

func TestOAuthVaultLogsWhySignInsCannotBeStored(t *testing.T) {
	logs := captureStorageLog(t)
	backend, store := newVaultStore()
	store.Manager = otherStorageVault{backend}
	mustBe(t, store.Put(t.Context(), "tenant", "key", sealedAt(t, "private", store.now())), identityplex.ErrSessionStoragePolicyMismatch)
	want := `{"level":"error","event":"oauth_session_policy_mismatch","tenant_id":"tenant","secret_id":"` + movedSecretID("tenant", "key", "configured") + `","expected_storage":"configured","actual_storage":"actual",`
	if !strings.HasPrefix(logs.String(), want) || strings.Count(logs.String(), "\n") != 1 {
		t.Fatal(logs.String())
	}
}

// An administrator who has to delete the secret of a user computes its name with
// the commands in the guide, which also shows what they print.
func TestGuideNamesTheSecretOfAUser(t *testing.T) {
	key := identityplex.SessionStoreKey("acme", "https://idp.example.com|00u1abcd", "google-ws")
	want := delegatedOAuthSecretID("acme", key) + "\n" + movedSecretID("acme", key, "user_managed(europe-west1:google-managed)")
	if !strings.Contains(guides.Pages(t)["docs/gcp-permissions.md"], "```text\n"+want+"\n```") {
		t.Fatalf("the commands in the guide have to print\n%s", want)
	}
}
