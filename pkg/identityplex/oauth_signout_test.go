package identityplex_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
)

// strictProvider accepts only the last refresh token that it issued. It ends
// the grant when it sees an earlier one again (RFC 9700, section 4.14.2), and
// to revoke an earlier one has no effect.
type strictProvider struct {
	delay      time.Duration // of the answer
	keeps      bool          // the refresh token
	retryAfter string        // header of the answer
	mu         sync.Mutex
	good       string // the last refresh token, or "" after the end of the grant
	issued     int
	answer     string      // status and body instead of its own answer
	asked      []time.Time // when a refresh request came
	revoked    []string    // tokens of the revocation requests
}

func newStrictProvider() *strictProvider { return &strictProvider{good: "refresh-alice"} }

// refreshes returns how many refresh requests came.
func (p *strictProvider) refreshes() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.asked)
}

func (p *strictProvider) answers(text string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answer = text
}

func (p *strictProvider) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := p.apply(r.URL.Path == "/revoke", r.PostFormValue("refresh_token")+r.PostFormValue("token"))
	select {
	case <-time.After(p.delay):
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}, "Retry-After": {p.retryAfter}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (p *strictProvider) apply(revocation bool, token string) (status int, body string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if revocation {
		p.revoked = append(p.revoked, token)
	} else {
		p.asked = append(p.asked, bubble.Now())
	}
	status = http.StatusOK
	switch valid := token == p.good; {
	case p.answer != "":
		_, _ = fmt.Sscan(p.answer, &status)
		_, body, _ = strings.Cut(p.answer, " ")
	case revocation && valid:
		p.good = ""
	case revocation:
		status, body = http.StatusBadRequest, `{"error":"invalid_token"}`
	case !valid:
		p.good = ""
		status, body = http.StatusBadRequest, `{"error":"invalid_grant"}`
	default:
		p.issued++
		if !p.keeps {
			p.good = fmt.Sprint("refresh-", p.issued)
		}
		body = fmt.Sprintf(`{"token_type":"Bearer","access_token":"access-%d","refresh_token":%q,"expires_in":3600}`, p.issued, p.good)
	}
	return status, body
}

func revoke(t *testing.T, b *identityplex.OAuthBroker) error {
	t.Helper()
	return b.Revoke(t.Context(), "acme", "alice", renewalProfile())
}

func refusal(t *testing.T, b *identityplex.OAuthBroker) string {
	t.Helper()
	token, err := b.AccessToken(t.Context(), "acme", "alice", renewalProfile())
	if token != "" || !errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
		t.Fatalf("got %q and %v from a user who signed out", token, err)
	}
	return identityplex.DelegatedOAuthReason(err)
}

var aliceKey = identityplex.SessionStoreKey("acme", "alice", "google-ws")

// lostClaim leaves the claim of a replica that stopped during its exchange.
func lostClaim(t *testing.T, store *identityplex.MemorySessionSecretStore) {
	t.Helper()
	version, err := store.SessionVersion(t.Context(), "acme", aliceKey)
	if err == nil {
		err = store.ClaimRefresh(t.Context(), "acme", aliceKey, version, "a replica that is gone")
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestReplicasTakeTurnsWithARefreshToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
		provider.delay = 2 * time.Second
		signIn(t, store, "alice", 0)
		var callers sync.WaitGroup
		for range 3 {
			b := renewalBroker(t, store, provider, func(c *identityplex.OAuthBrokerConfig) { c.CurrentProfile = nil })
			callers.Go(func() {
				if tok := accessToken(t, b, "alice"); tok != "access-1" {
					t.Errorf("got %s", tok)
				}
			})
		}
		callers.Wait()
		if provider.good != "refresh-1" || provider.issued != 1 {
			t.Fatalf("%d exchanges, the good refresh token is %q", provider.issued, provider.good)
		}
	})
}

// Two exchanges at once do no harm while the provider keeps the refresh token,
// so after its first exchange a replica does not wait for another one. After an
// exchange that replaced the token it does again.
func TestReplicasShareAStableRefreshToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
		provider.delay, provider.keeps = 2*time.Second, true
		signIn(t, store, "alice", 0)
		var replicas [2]*identityplex.OAuthBroker
		for i := range replicas {
			replicas[i] = renewalBroker(t, store, provider, func(c *identityplex.OAuthBrokerConfig) { c.CurrentProfile = nil })
			accessToken(t, replicas[i], "alice")
		}
		atOnce := func() time.Duration {
			bubble.Pass(time.Hour)
			start := bubble.Now()
			var callers sync.WaitGroup
			for _, b := range replicas {
				callers.Go(func() { accessToken(t, b, "alice") })
			}
			callers.Wait()
			return time.Since(start)
		}
		if waited := atOnce(); waited != provider.delay {
			t.Fatalf("both replicas had a token after %s", waited)
		}

		provider.keeps = false
		for _, b := range replicas {
			bubble.Pass(time.Hour)
			accessToken(t, b, "alice")
		}
		atOnce()
		if provider.good == "" {
			t.Fatal("the provider saw a used refresh token")
		}
	})
}

// A refused grant says nothing about whether the provider replaces the refresh
// tokens of others.
func TestReplicasTakeTurnsAfterARefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
		provider.answers(`400 {"error":"invalid_grant"}`)
		signIn(t, store, "alice", 0)
		var replicas [2]*identityplex.OAuthBroker
		for i := range replicas {
			signIn(t, store, "bob", 0)
			replicas[i] = renewalBroker(t, store, provider)
			if _, err := replicas[i].AccessToken(t.Context(), "acme", "bob", renewalProfile()); !errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
				t.Fatal(err)
			}
		}
		provider.answers("")
		provider.delay = 2 * time.Second
		var callers sync.WaitGroup
		for _, b := range replicas {
			callers.Go(func() { accessToken(t, b, "alice") })
		}
		callers.Wait()
		if provider.good != "refresh-1" {
			t.Fatalf("the good refresh token is %q", provider.good)
		}
	})
}

func TestClaimOfALostReplicaRunsOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
		signIn(t, store, "alice", 0)
		lostClaim(t, store)
		b, start := renewalBroker(t, store, provider), bubble.Now()
		_, err := b.AccessToken(t.Context(), "acme", "alice", renewalProfile())
		var unavailable *identityplex.SessionUnavailableError
		if !errors.As(err, &unavailable) || unavailable.Reason != identityplex.OAuthReasonRefreshFailed || provider.issued != 0 {
			t.Fatalf("%v, %d exchanges", err, provider.issued)
		}
		bubble.Pass(identityplex.RefreshClaimLife - time.Since(start))
		if tok := accessToken(t, b, "alice"); tok != "access-1" {
			t.Fatal(tok)
		}
		b.Close()
	})
}

// A request that is cut off can lose the new refresh token.
func TestExchangeAfterALongWaitIsNotCutOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
		provider.delay = 10 * time.Second
		signIn(t, store, "alice", 0)
		lostClaim(t, store)
		b := renewalBroker(t, store, provider, func(c *identityplex.OAuthBrokerConfig) { c.CurrentProfile = nil })
		called := make(chan string)
		go func() { called <- accessToken(t, b, "alice") }()
		bubble.Pass(25 * time.Second)
		if err := store.ReleaseRefresh(t.Context(), "acme", aliceKey, "a replica that is gone"); err != nil {
			t.Fatal(err)
		}
		if tok := <-called; tok != "access-1" {
			t.Fatal(tok)
		}
	})
}

// unansweredClaim applies the first claim without an answer.
type unansweredClaim struct {
	*identityplex.MemorySessionSecretStore
	done bool
}

func (s *unansweredClaim) ClaimRefresh(ctx context.Context, tenant, key, version, claim string) error {
	err := s.MemorySessionSecretStore.ClaimRefresh(ctx, tenant, key, version, claim)
	if !s.done {
		s.done, err = true, &identityplex.SessionUnavailableError{Reason: identityplex.OAuthReasonStorageUnavailable}
	}
	return err
}

func TestClaimWithoutAnAnswerIsReleased(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &unansweredClaim{MemorySessionSecretStore: identityplex.NewMemorySessionSecretStore()}
		signIn(t, store, "alice", 0)
		b := renewalBroker(t, store, newStrictProvider())
		if _, err := b.AccessToken(t.Context(), "acme", "alice", renewalProfile()); err == nil {
			t.Fatal("the claim should have failed")
		}
		if tok := accessToken(t, b, "alice"); tok != "access-1" || bubble.Elapsed() != 0 {
			t.Fatalf("%s after %s", tok, bubble.Elapsed())
		}
		b.Close()
	})
}

func TestFailedExchangeLetsTheNextReplicaAsk(t *testing.T) {
	for _, answer := range []string{`503 {}`, `400 {"error":"invalid_client"}`} {
		synctest.Test(t, func(t *testing.T) {
			store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
			signIn(t, store, "alice", 0)
			a, b := renewalBroker(t, store, provider), renewalBroker(t, store, provider)
			provider.answers(answer)
			if _, err := a.AccessToken(t.Context(), "acme", "alice", renewalProfile()); err == nil {
				t.Fatal("the exchange should have failed")
			}
			provider.answers("")
			start := bubble.Now()
			if tok := accessToken(t, b, "alice"); tok != "access-1" || time.Since(start) != 0 {
				t.Fatalf("%s after %s", tok, time.Since(start))
			}
			a.Close()
			b.Close()
		})
	}
}

// plainStore has only the three methods that every store has. It does not know
// why a session ended.
type plainStore struct {
	values   sync.Map
	afterGet func() // runs once
	refuses  atomic.Bool
}

func (s *plainStore) Get(_ context.Context, tenant, key string) ([]byte, error) {
	value, ok := s.values.Load([2]string{tenant, key})
	if hook := s.afterGet; hook != nil {
		s.afterGet = nil
		hook()
	}
	if !ok {
		return nil, identityplex.ErrSessionNotFound
	}
	return value.([]byte), nil
}

func (s *plainStore) Put(_ context.Context, tenant, key string, value []byte) error {
	if s.refuses.Load() {
		// As from a request of its own that the store gave up.
		return fmt.Errorf("private-detail: %w", context.Canceled)
	}
	s.values.Store([2]string{tenant, key}, value)
	return nil
}

func (s *plainStore) Delete(_ context.Context, tenant, key string) error {
	s.values.Delete([2]string{tenant, key})
	return nil
}

func TestSignOutKeepsTheGrantUntilItIsRevoked(t *testing.T) {
	for name, store := range map[string]identityplex.SessionSecretStore{
		"shared store": identityplex.NewMemorySessionSecretStore(),
		"plain store":  new(plainStore),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				provider := newStrictProvider()
				signIn(t, store, "alice", time.Hour)
				a, b := renewalBroker(t, store, provider), renewalBroker(t, store, provider)
				accessToken(t, b, "alice")
				provider.answers(`503 {"error":"private-detail"}`)
				for range 2 {
					if err := revoke(t, a); !errors.Is(err, identityplex.ErrGrantNotRevoked) || strings.Contains(err.Error(), "private-detail") {
						t.Fatal(err)
					}
					if reason := refusal(t, b); reason != identityplex.OAuthReasonSignedOut {
						t.Fatal(reason)
					}
				}
				provider.answers("")
				for range 2 { // The second time nothing is left to do.
					if err := revoke(t, b); err != nil {
						t.Fatal(err)
					}
				}
				if want := []string{"refresh-alice", "refresh-alice", "refresh-alice"}; !slices.Equal(provider.revoked, want) || provider.good != "" {
					t.Fatalf("revocations of %v, good is %q", provider.revoked, provider.good)
				}
				refusal(t, a)
				a.Close()
				b.Close()
			})
		})
	}
}

func TestSignOutThatCannotBeStored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := new(plainStore), newStrictProvider()
		signIn(t, store, "alice", time.Hour)
		b := renewalBroker(t, store, provider)
		store.refuses.Store(true)
		err := revoke(t, b)
		if err == nil || errors.Is(err, identityplex.ErrGrantNotRevoked) || errors.Is(err, identityplex.ErrGrantNotRemoved) || strings.Contains(err.Error(), "private-detail") {
			t.Fatalf("the session is still in use, and the answer is %v", err)
		}
		accessToken(t, b, "alice")
		if len(provider.revoked) != 0 {
			t.Fatalf("revocations of %v", provider.revoked)
		}
	})
}

// Without shared versions the stored bytes are all that a broker can compare.
func TestPlainStoreSharesEveryRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := new(plainStore), newStrictProvider()
		a, b := renewalBroker(t, store, provider), renewalBroker(t, store, provider)
		signIn(t, store, "alice", 0)
		if first, second := accessToken(t, a, "alice"), accessToken(t, b, "alice"); first != "access-1" || second != "access-1" {
			t.Fatalf("%s, then %s", first, second)
		}

		// A grant that another broker replaces right after the read is not sent
		// again.
		bubble.Pass(time.Hour)
		store.afterGet = func() { accessToken(t, b, "alice") }
		if got := accessToken(t, a, "alice"); got != "access-2" || provider.good != "refresh-2" {
			t.Fatalf("%s, good is %q", got, provider.good)
		}

		// A refresh does not bring back a user who has signed out meanwhile.
		bubble.Pass(time.Hour)
		provider.delay = 2 * time.Second
		called := make(chan string)
		go func() { called <- refusal(t, a) }()
		bubble.Pass(time.Second)
		if err := revoke(t, b); err != nil {
			t.Fatal(err)
		}
		<-called
		refusal(t, b)

		// After a refusal the other broker does not ask the provider again.
		provider.answers(`400 {"error":"invalid_grant"}`)
		signIn(t, store, "alice", 0)
		if first, second := refusal(t, a), refusal(t, b); first != identityplex.OAuthReasonInvalidGrant || second != identityplex.OAuthReasonNoSession {
			t.Fatalf("%s, then %s", first, second)
		}
	})
}

func TestSignInDuringARevocationSurvives(t *testing.T) {
	for name, store := range map[string]identityplex.SessionSecretStore{
		"shared store": identityplex.NewMemorySessionSecretStore(),
		"plain store":  new(plainStore),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				provider := newStrictProvider()
				provider.delay = 10 * time.Second
				signIn(t, store, "alice", time.Hour)
				b := renewalBroker(t, store, provider)
				signInDuringASignOut := func() <-chan error {
					done := make(chan error, 1)
					go func() { done <- revoke(t, b) }()
					bubble.Pass(5 * time.Second)
					signIn(t, store, "alice", time.Hour)
					return done
				}
				if err := <-signInDuringASignOut(); err != nil {
					t.Fatal(err)
				}
				if tok := accessToken(t, b, "alice"); tok != "stored-alice" {
					t.Fatal(tok)
				}

				// Now the user also signs out again, and the provider fails. The
				// first sign-out must not remove the grant of the second.
				first := signInDuringASignOut()
				provider.answers("503 {}")
				if err := revoke(t, b); !errors.Is(err, identityplex.ErrGrantNotRevoked) {
					t.Fatal(err)
				}
				<-first
				provider.answers("")
				if err := revoke(t, b); err != nil || len(provider.revoked) != 4 {
					t.Fatalf("%v after %d revocation requests", err, len(provider.revoked))
				}
				b.Close()
			})
		})
	}
}

// Only the refresh token that comes out of a running exchange ends the grant.
func TestSignOutDuringARefreshRevokesTheNewToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
		provider.delay = 2 * time.Second
		signIn(t, store, "alice", 0)
		a, b := renewalBroker(t, store, provider), renewalBroker(t, store, provider)
		called := make(chan string)
		go func() { called <- refusal(t, a) }()
		bubble.Pass(time.Second)
		start := bubble.Now()
		done := make(chan error)
		go func() { done <- revoke(t, b) }()
		bubble.Pass(100 * time.Millisecond)
		if reason := refusal(t, b); reason != identityplex.OAuthReasonSignedOut || time.Since(start) > time.Second/2 {
			t.Fatalf("%q after %s", reason, time.Since(start))
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if reason := <-called; reason != identityplex.OAuthReasonSignedOut {
			t.Fatal(reason)
		}
		if provider.good != "" || !slices.Equal(provider.revoked, []string{"refresh-1"}) {
			t.Fatalf("revocations of %v, good is %q", provider.revoked, provider.good)
		}
		a.Close()
		b.Close()
	})
}

// The sign-out ends the session that it found, not the one that begins while it
// waits for the refresh.
func TestSignInWhileASignOutWaitsSurvives(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
		signIn(t, store, "alice", 0)
		lostClaim(t, store)
		b, done := renewalBroker(t, store, provider), make(chan error)
		go func() { done <- revoke(t, b) }()
		bubble.Pass(time.Second)
		signIn(t, store, "alice", time.Hour)
		if err := <-done; err != nil || len(provider.revoked) != 0 {
			t.Fatalf("%v, revocations of %v", err, provider.revoked)
		}
		if tok := accessToken(t, b, "alice"); tok != "stored-alice" {
			t.Fatal(tok)
		}
	})
}

func TestSignOutDoesNotWaitLongForALostReplica(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
		signIn(t, store, "alice", 0)
		lostClaim(t, store)
		b, start := renewalBroker(t, store, provider), bubble.Now()
		if err := revoke(t, b); !errors.Is(err, identityplex.ErrGrantNotRevoked) || !errors.Is(err, identityplex.ErrRefreshClaimed) || time.Since(start) > 15*time.Second {
			t.Fatalf("%v after %s", err, time.Since(start))
		}
		if reason := refusal(t, b); reason != identityplex.OAuthReasonSignedOut || len(provider.revoked) != 0 {
			t.Fatalf("%q, revocations of %v", reason, provider.revoked)
		}
		bubble.Pass(identityplex.RefreshClaimLife - time.Since(start))
		if err := revoke(t, b); err != nil || provider.good != "" {
			t.Fatalf("%v, good is %q", err, provider.good)
		}
		b.Close()
	})
}

func TestRevocationAnswers(t *testing.T) {
	for _, tc := range []struct {
		answer  string
		revoked bool
	}{
		{`200 `, true},
		{`200 {"unexpected":true}`, true},
		{`400 {"error":"invalid_token"}`, true}, // it was not valid any more
		{`400 {"error":"unsupported_token_type"}`, false},
		{`400 {"error":"invalid_token","error":"invalid_client"}`, false},
		{`400 invalid_token`, false},
		{`401 {"error":"invalid_token"}`, false},
		{`302 `, false},
		{`500 {"error":"invalid_token"}`, false},
	} {
		t.Run(tc.answer, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
				signIn(t, store, "alice", time.Hour)
				provider.answers(tc.answer)
				b := renewalBroker(t, store, provider)
				err := revoke(t, b)
				if (err == nil) != tc.revoked || (err != nil && !errors.Is(err, identityplex.ErrGrantNotRevoked)) {
					t.Fatal(err)
				}
				refusal(t, b)
				b.Close()
			})
		})
	}
}

func TestRevocationNamesTheRightToken(t *testing.T) {
	for _, tc := range []struct {
		name, issuer, refresh string
		left                  time.Duration
		sent                  []string
		revoked               bool
	}{
		{"refresh token", "https://accounts.google.com", "refresh", time.Hour, []string{"refresh"}, true},
		{"access token only", "https://accounts.google.com", "", time.Hour, []string{"access"}, true},
		{"expired access token only", "https://accounts.google.com", "", -time.Hour, nil, true},
		{"grant of another issuer", "https://login.example.com", "refresh", time.Hour, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
				sealed, err := identityplex.MarshalSealedSession(identityplex.OAuthSession{
					TenantID: "acme", PrincipalID: "alice", ProfileID: "google-ws", Issuer: tc.issuer,
					AccessToken: "access", RefreshToken: tc.refresh, ExpiresAt: bubble.Now().Add(tc.left), UpdatedAt: bubble.Now(),
				})
				if err == nil {
					err = store.Put(t.Context(), "acme", aliceKey, sealed)
				}
				if err != nil {
					t.Fatal(err)
				}
				b := renewalBroker(t, store, provider)
				if err := revoke(t, b); (err == nil) != tc.revoked || !slices.Equal(provider.revoked, tc.sent) {
					t.Fatalf("%v, revocations of %v", err, provider.revoked)
				}
				b.Close()
			})
		})
	}
}

// An administrator lets the profile name another provider. That one must not see
// the refresh token of the first; the user signs in there.
func TestGrantIsNotSentToAnotherIssuer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
		signIn(t, store, "alice", 0)
		moved := renewalProfile()
		moved.Issuer, moved.TokenEndpoint = "https://idp.example.com", "https://idp.example.com/token"
		b := renewalBroker(t, store, provider)
		token, err := b.AccessToken(t.Context(), "acme", "alice", moved)
		if reason := identityplex.DelegatedOAuthReason(err); token != "" || reason != identityplex.OAuthReasonNoSession || provider.refreshes() != 0 {
			t.Fatalf("%q %v after %d requests to the provider", token, err, provider.refreshes())
		}
		b.Close()
	})
}

// brokenStore fails one step of a sign-out.
type brokenStore struct {
	*identityplex.MemorySessionSecretStore
	signOut, unrevokedGrant, removeGrant error
	delete                               error // after the session has ended
}

func (s *brokenStore) SignOut(ctx context.Context, tenant, key string) error {
	if s.signOut != nil {
		return s.signOut
	}
	return s.MemorySessionSecretStore.SignOut(ctx, tenant, key)
}

func (s *brokenStore) UnrevokedGrant(ctx context.Context, tenant, key string) ([]byte, string, error) {
	if s.unrevokedGrant != nil {
		return nil, "", s.unrevokedGrant
	}
	return s.MemorySessionSecretStore.UnrevokedGrant(ctx, tenant, key)
}

func (s *brokenStore) RemoveGrant(ctx context.Context, tenant, key, version string) error {
	if s.removeGrant != nil {
		return s.removeGrant
	}
	return s.MemorySessionSecretStore.RemoveGrant(ctx, tenant, key, version)
}

func (s *brokenStore) Delete(ctx context.Context, tenant, key string) error {
	return errors.Join(s.MemorySessionSecretStore.Delete(ctx, tenant, key), s.delete)
}

// The caller can tell whether the user is signed out.
func TestSignOutFailuresAreToldApart(t *testing.T) {
	const endpoint = "https://oauth2.googleapis.com/revoke"
	detail := errors.New("private-detail")
	for _, tc := range []struct {
		name       string
		store      brokenStore
		revocation string // the endpoint of the profile
		want       error
	}{
		{"end not recorded", brokenStore{signOut: detail}, endpoint, nil},
		{"grant not readable", brokenStore{unrevokedGrant: detail}, endpoint, identityplex.ErrGrantNotRevoked},
		{"grant not removed", brokenStore{removeGrant: detail}, endpoint, identityplex.ErrGrantNotRemoved},
		{"grant replaced by a refresh", brokenStore{removeGrant: identityplex.ErrGrantNotRevoked}, endpoint, identityplex.ErrGrantNotRevoked},
		{"end not recorded, nothing to revoke", brokenStore{delete: detail}, "", nil},
		{"grant not removed, nothing to revoke", brokenStore{delete: identityplex.ErrGrantNotRemoved}, "", identityplex.ErrGrantNotRemoved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tc.store.MemorySessionSecretStore = identityplex.NewMemorySessionSecretStore()
				signIn(t, &tc.store, "alice", time.Hour)
				b, profile := renewalBroker(t, &tc.store, newStrictProvider()), renewalProfile()
				profile.RevocationEndpoint = tc.revocation
				err := b.Revoke(t.Context(), "acme", "alice", profile)
				if err == nil || strings.Contains(err.Error(), "private-detail") {
					t.Fatal(err)
				}
				for _, signedOut := range []error{identityplex.ErrGrantNotRevoked, identityplex.ErrGrantNotRemoved} {
					if errors.Is(err, signedOut) != (tc.want == signedOut) {
						t.Fatalf("got %v, want %v", err, tc.want)
					}
				}
				b.Close()
			})
		})
	}
}
