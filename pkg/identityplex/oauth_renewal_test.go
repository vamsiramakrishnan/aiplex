package identityplex_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
)

// tokenServer answers refresh requests after delay with access-1, access-2 and
// so on, or with the answer in reply.
type tokenServer struct {
	delay                time.Duration
	reply                atomic.Pointer[string] // status and body
	calls, running, peak atomic.Int32
}

func (s *tokenServer) answer(status int, body string) {
	r := fmt.Sprint(status, " ", body)
	s.reply.Store(&r)
}

func (s *tokenServer) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := http.StatusOK, fmt.Sprintf(`{"token_type":"Bearer","access_token":"access-%d","expires_in":3600}`, s.calls.Add(1))
	for now := s.running.Add(1); ; {
		if peak := s.peak.Load(); now <= peak || s.peak.CompareAndSwap(peak, now) {
			break
		}
	}
	defer s.running.Add(-1)
	select {
	case <-time.After(s.delay):
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	if reply := s.reply.Load(); reply != nil {
		_, _ = fmt.Sscan(*reply, &status)
		_, body, _ = strings.Cut(*reply, " ")
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func renewalProfile() identityplex.OAuthProfile {
	return identityplex.OAuthProfile{
		ID: "google-ws", Issuer: "https://accounts.google.com", AuthorizationEndpoint: "https://accounts.google.com/o/oauth2/v2/auth",
		TokenEndpoint: "https://oauth2.googleapis.com/token", RevocationEndpoint: "https://oauth2.googleapis.com/revoke",
		ClientID: "c1", Scopes: []string{"openid"}, RedirectURIs: []string{"https://app.example.com/cb"}, PKCERequired: true,
	}
}

// signIn stores a session whose access token expired, or is good for left.
func signIn(t *testing.T, store identityplex.SessionSecretStore, user string, left time.Duration) {
	t.Helper()
	p := renewalProfile()
	sealed, err := identityplex.MarshalSealedSession(identityplex.OAuthSession{
		TenantID: "acme", PrincipalID: user, ProfileID: p.ID, Issuer: p.Issuer, GrantedScopes: p.Scopes,
		AccessToken: "stored-" + user, RefreshToken: "refresh-" + user, ExpiresAt: bubble.Now().Add(left), UpdatedAt: bubble.Now(),
	})
	if err == nil {
		err = store.Put(t.Context(), "acme", identityplex.SessionStoreKey("acme", user, p.ID), sealed)
	}
	if err != nil {
		t.Fatal(err)
	}
}

type renewalOption func(*identityplex.OAuthBrokerConfig)

func renewalBroker(t *testing.T, store identityplex.SessionSecretStore, server http.RoundTripper, options ...renewalOption) *identityplex.OAuthBroker {
	t.Helper()
	cfg := identityplex.OAuthBrokerConfig{
		HTTP: &http.Client{Transport: server}, Sessions: store, SessionCacheTTL: 5 * time.Minute,
		CurrentProfile: func(context.Context, string, string) (identityplex.OAuthProfile, error) { return renewalProfile(), nil },
	}
	for _, o := range options {
		o(&cfg)
	}
	b, err := identityplex.NewOAuthBroker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b
}

func accessToken(t *testing.T, b *identityplex.OAuthBroker, user string) string {
	t.Helper()
	tok, err := b.AccessToken(t.Context(), "acme", user, renewalProfile())
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestRenewalAheadOfExpiry(t *testing.T) {
	for _, tc := range []struct {
		name          string
		ahead         bool
		waited, calls int
	}{{"on", true, 1, 14}, {"off", false, 12, 12}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, server := identityplex.NewMemorySessionSecretStore(), &tokenServer{delay: 1800 * time.Millisecond}
				signIn(t, store, "alice", 0)
				b := renewalBroker(t, store, server, func(c *identityplex.OAuthBrokerConfig) {
					if !tc.ahead {
						c.CurrentProfile = nil
					}
				})
				waited := 0
				for range 12 * 12 { // a call every five minutes for twelve hours
					start := bubble.Now()
					accessToken(t, b, "alice")
					if time.Since(start) > 0 {
						waited++
					}
					bubble.Pass(5 * time.Minute)
				}
				if calls := int(server.calls.Load()); waited != tc.waited || calls < tc.calls-1 || calls > tc.calls+1 {
					t.Fatalf("%d calls waited for the provider, %d exchanges", waited, calls)
				}
				b.Close()
			})
		})
	}
}

func TestRenewalStopsWithoutCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, server := identityplex.NewMemorySessionSecretStore(), &tokenServer{delay: time.Second}
		signIn(t, store, "alice", 0)
		b := renewalBroker(t, store, server)
		accessToken(t, b, "alice")
		bubble.Pass(48 * time.Minute)
		if n := server.calls.Load(); n != 1 {
			t.Fatalf("%d exchanges before the window", n)
		}
		bubble.Pass(7 * time.Minute)
		if n := server.calls.Load(); n != 2 {
			t.Fatalf("%d exchanges after the window", n)
		}
		bubble.Pass(12 * time.Hour)
		if n := server.calls.Load(); n != 2 {
			t.Fatalf("an unused token was renewed: %d exchanges", n)
		}
		b.Close()
	})
}

// A user who comes back in the last minutes of a token must not wait when it runs
// out.
func TestRenewalAfterAPause(t *testing.T) {
	for _, tc := range []struct {
		name              string
		life, away, every time.Duration
	}{
		{"most of the token is left", time.Hour, 40 * time.Minute, 10 * time.Second},
		{"a few minutes are left", time.Hour, 55 * time.Minute, 10 * time.Second},
		{"every call reads the session", time.Hour, 55 * time.Minute, 7 * time.Minute},
		{"no call reads the session", 5 * time.Minute, 215 * time.Second, 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, server := identityplex.NewMemorySessionSecretStore(), &tokenServer{delay: 1900 * time.Millisecond}
				server.answer(http.StatusOK, fmt.Sprintf(`{"token_type":"Bearer","access_token":"access","expires_in":%d}`, int(tc.life.Seconds())))
				signIn(t, store, "alice", 0)
				b := renewalBroker(t, store, server)
				accessToken(t, b, "alice")
				for server.calls.Load() < 2 { // The token was used, so it is renewed.
					bubble.Pass(time.Second)
				}
				bubble.Pass(tc.away)
				for back := bubble.Now(); time.Since(back) < 15*time.Minute; bubble.Pass(tc.every) {
					start := bubble.Now()
					accessToken(t, b, "alice")
					if waited := time.Since(start); waited > 0 {
						t.Errorf("a call waited %s, %s after the return", waited, start.Sub(back))
					}
				}
				b.Close()
			})
		})
	}
}

func TestRenewalFailureKeepsTheToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, server := identityplex.NewMemorySessionSecretStore(), &tokenServer{delay: 200 * time.Millisecond}
		signIn(t, store, "alice", 0)
		b := renewalBroker(t, store, server)
		accessToken(t, b, "alice")
		server.answer(http.StatusServiceUnavailable, `{}`)
		for start := bubble.Now(); time.Since(start) < 58*time.Minute; bubble.Pass(20 * time.Second) {
			if tok := accessToken(t, b, "alice"); tok != "access-1" {
				t.Fatal(tok)
			}
		}
		if n := server.calls.Load(); n < 3 || n > 10 {
			t.Fatalf("%d exchanges while the provider was down", n)
		}
		server.reply.Store(nil)
		bubble.Pass(3 * time.Minute)
		if tok := accessToken(t, b, "alice"); tok == "access-1" {
			t.Fatal("the expired token was used")
		}
		b.Close()
	})
}

// brokenEndpoint fails a request, or answers it with body.
type brokenEndpoint struct {
	err  error
	body io.Reader
}

func (e brokenEndpoint) RoundTrip(*http.Request) (*http.Response, error) {
	if e.err != nil {
		return nil, e.err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(e.body)}, nil
}

type clientSecret struct {
	value string
	err   error
}

func (s clientSecret) Resolve(context.Context, string, string) (string, error) { return s.value, s.err }

// The operator reads in the log why a refresh failed, but nothing that belongs to
// the user or that came from the provider.
func TestFailedRefreshNamesItsCause(t *testing.T) {
	good := clientSecret{value: "client-secret"}
	cut := io.MultiReader(strings.NewReader(`{"access_token":"access-1`), iotest.ErrReader(io.ErrUnexpectedEOF))
	for want, tc := range map[string]struct {
		endpoint brokenEndpoint
		secret   clientSecret
	}{
		"dial tcp 192.0.2.1:443: connect: connection refused": {brokenEndpoint{err: errors.New("dial tcp 192.0.2.1:443: connect: connection refused")}, good},
		`malformed HTTP status code "..."`:                    {brokenEndpoint{err: errors.New(`malformed HTTP status code "refresh-alice"`)}, good},
		"could not be read: unexpected EOF":                   {brokenEndpoint{body: cut}, good},
		"exceeds its size limit":                              {brokenEndpoint{body: strings.NewReader(strings.Repeat("access-1", 1<<18))}, good},
		"PermissionDenied":                                    {brokenEndpoint{}, clientSecret{err: errors.New("tool secret unavailable: PermissionDenied")}},
		"holds a line break":                                  {brokenEndpoint{}, clientSecret{value: "client-secret\n"}},
	} {
		synctest.Test(t, func(t *testing.T) {
			store := identityplex.NewMemorySessionSecretStore()
			signIn(t, store, "alice", 0)
			b := renewalBroker(t, store, tc.endpoint, func(c *identityplex.OAuthBrokerConfig) { c.Secrets = tc.secret })
			p := renewalProfile()
			p.ClientSecretRef = "google-client"
			_, err := b.AccessToken(t.Context(), "acme", "alice", p)
			text := fmt.Sprint(err)
			if !strings.Contains(text, want) {
				t.Errorf("%s, want %q", text, want)
			}
			for _, private := range []string{"client-secret", "refresh-alice", "access-1", "googleapis.com"} {
				if strings.Contains(text, private) {
					t.Errorf("%s repeats %q", text, private)
				}
			}
		})
	}
}

func TestRenewalRefusalEndsTheSessionOnEveryReplica(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, server := identityplex.NewMemorySessionSecretStore(), &tokenServer{delay: 200 * time.Millisecond}
		signIn(t, store, "alice", 0)
		a, b := renewalBroker(t, store, server), renewalBroker(t, store, server)
		accessToken(t, a, "alice")
		bubble.Pass(10 * time.Minute)
		accessToken(t, b, "alice") // good for ten minutes longer than the token of a
		server.answer(http.StatusBadRequest, `{"error":"invalid_grant","error_subtype":"invalid_rapt"}`)
		bubble.Pass(45 * time.Minute)
		_, err := b.AccessToken(t.Context(), "acme", "alice", renewalProfile())
		if !errors.Is(err, identityplex.ErrDelegatedOAuthRequired) || identityplex.DelegatedOAuthReason(err) != identityplex.OAuthReasonSessionPolicy {
			t.Fatal(err)
		}
		a.Close()
		b.Close()
	})
}

func TestRenewalsAreBounded(t *testing.T) {
	const users = 1024 // a quarter of the table, all issued at the same moment
	synctest.Test(t, func(t *testing.T) {
		store, server := identityplex.NewMemorySessionSecretStore(), &tokenServer{delay: 5 * time.Second}
		for u := range users {
			signIn(t, store, fmt.Sprint("u", u), 0)
		}
		b := renewalBroker(t, store, server)
		var wg sync.WaitGroup
		for u := range users {
			wg.Go(func() { accessToken(t, b, fmt.Sprint("u", u)) })
		}
		wg.Wait()
		server.peak.Store(0)
		bubble.Pass(58 * time.Minute)
		if renewed, peak := server.calls.Load()-users, server.peak.Load(); renewed != users || peak != 16 {
			t.Fatalf("%d of %d tokens renewed in time, %d exchanges at once", renewed, users, peak)
		}
		b.Close()
	})
}

func TestRenewalUsesTheStoredProfile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, server := identityplex.NewMemorySessionSecretStore(), &tokenServer{delay: time.Second}
		signIn(t, store, "alice", 0)
		b := renewalBroker(t, store, server, func(c *identityplex.OAuthBrokerConfig) {
			c.CurrentProfile = func(context.Context, string, string) (identityplex.OAuthProfile, error) {
				p := renewalProfile()
				p.TokenEndpoint = "https://elsewhere.example.com/token"
				return p, nil
			}
		})
		accessToken(t, b, "alice")
		bubble.Pass(59 * time.Minute)
		if n := server.calls.Load(); n != 1 {
			t.Fatalf("the grant was sent %d times after the profile changed", n-1)
		}
		b.Close()
	})
}

func TestCloseWaitsForARunningExchange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, server := identityplex.NewMemorySessionSecretStore(), &tokenServer{delay: 3 * time.Second}
		signIn(t, store, "alice", 0)
		b := renewalBroker(t, store, server)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := b.AccessToken(ctx, "acme", "alice", renewalProfile()); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		start := bubble.Now()
		b.Close()
		if waited := time.Since(start); waited != 2*time.Second {
			t.Fatalf("Close returned after %s", waited)
		}
		if _, err := b.AccessToken(t.Context(), "acme", "alice", renewalProfile()); err == nil {
			t.Fatal("an exchange started after Close")
		}
	})
}

func TestCloseWaitsForARunningRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, server := identityplex.NewMemorySessionSecretStore(), &tokenServer{}
		signIn(t, store, "alice", 0)
		started, ended := make(chan struct{}), false
		b := renewalBroker(t, store, server, func(c *identityplex.OAuthBrokerConfig) {
			c.CurrentProfile = func(context.Context, string, string) (identityplex.OAuthProfile, error) {
				close(started)
				bubble.Take(2 * time.Second)
				ended = true
				return renewalProfile(), nil
			}
		})
		accessToken(t, b, "alice")
		<-started
		b.Close()
		if !ended || server.calls.Load() != 1 {
			t.Fatalf("renewal ended: %v, exchanges: %d", ended, server.calls.Load())
		}
	})
}

func TestUpstream401RefreshesOncePerTokenLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, server := identityplex.NewMemorySessionSecretStore(), &tokenServer{delay: time.Second}
		signIn(t, store, "alice", 0)
		b := renewalBroker(t, store, server, func(c *identityplex.OAuthBrokerConfig) { c.CurrentProfile = nil })
		for i, want := range []string{"access-1", "access-2", "access-2", "expire", "access-3", "access-4", "access-4"} {
			if want == "expire" {
				bubble.Pass(70 * time.Minute)
				continue
			}
			if tok := accessToken(t, b, "alice"); tok != want {
				t.Fatalf("call %d: %s, want %s", i, tok, want)
			}
			b.EvictCachedAccessToken("acme", "alice", "google-ws")
		}
		b.Close()
	})
}

// slowStore answers a read with the state at its start and calls after when a
// sign-out was recorded.
type slowStore struct {
	*identityplex.MemorySessionSecretStore
	delay time.Duration
	after func()
}

func (s slowStore) GetSessionVersion(ctx context.Context, tenant, key string) ([]byte, string, error) {
	raw, version, err := s.MemorySessionSecretStore.GetSessionVersion(ctx, tenant, key)
	bubble.Take(s.delay)
	return raw, version, err
}

func (s slowStore) SignOut(ctx context.Context, tenant, key string) error {
	err := s.MemorySessionSecretStore.SignOut(ctx, tenant, key)
	s.after()
	return err
}

func TestCallAfterASignInIgnoresAnEarlierRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := identityplex.NewMemorySessionSecretStore()
		b := renewalBroker(t, slowStore{MemorySessionSecretStore: store, delay: 100 * time.Millisecond}, &tokenServer{})
		// This call began before the sign-in. Both answers are right for it.
		go func() { _, _ = b.AccessToken(t.Context(), "acme", "alice", renewalProfile()) }()
		bubble.Pass(50 * time.Millisecond)
		signIn(t, store, "alice", time.Hour)
		if tok := accessToken(t, b, "alice"); tok != "stored-alice" {
			t.Fatal(tok)
		}
		b.Close()
	})
}

func TestCallAfterASignOutIgnoresAnEarlierRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := identityplex.NewMemorySessionSecretStore()
		signIn(t, store, "alice", time.Hour)
		b := renewalBroker(t, slowStore{MemorySessionSecretStore: store, delay: 100 * time.Millisecond}, &tokenServer{})
		go func() { _, _ = b.AccessToken(t.Context(), "acme", "alice", renewalProfile()) }()
		bubble.Pass(50 * time.Millisecond)
		if err := store.Delete(t.Context(), "acme", identityplex.SessionStoreKey("acme", "alice", "google-ws")); err != nil {
			t.Fatal(err)
		}
		if tok, err := b.AccessToken(t.Context(), "acme", "alice", renewalProfile()); !errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
			t.Fatalf("%q %v", tok, err)
		}
		b.Close()
	})
}

func TestSessionStoredByAFasterClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, server := identityplex.NewMemorySessionSecretStore(), &tokenServer{}
		signIn(t, store, "alice", time.Hour)
		b := renewalBroker(t, store, server, func(c *identityplex.OAuthBrokerConfig) {
			c.Clock = func() time.Time { return bubble.Now().Add(-2 * time.Second) }
		})
		for range 3 {
			if tok := accessToken(t, b, "alice"); tok != "stored-alice" {
				t.Fatal(tok)
			}
		}
		if n := server.calls.Load(); n != 0 {
			t.Fatalf("%d exchanges for a fresh token", n)
		}
		b.Close()
	})
}

func TestSignOutOfADisconnectedCallerRevokesTheGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, server := identityplex.NewMemorySessionSecretStore(), &tokenServer{delay: time.Second}
		signIn(t, store, "alice", 0)
		ctx, disconnect := context.WithCancel(t.Context())
		b := renewalBroker(t, slowStore{MemorySessionSecretStore: store, after: disconnect}, server)
		if err := b.Revoke(ctx, "acme", "alice", renewalProfile()); err != nil || server.calls.Load() != 1 {
			t.Fatalf("%v, %d requests to the provider", err, server.calls.Load())
		}
		b.Close()
	})
}

// contextStore gives up a request when its context ends, as a database does.
type contextStore struct {
	*identityplex.MemorySessionSecretStore
	delay time.Duration
}

func (s contextStore) wait(ctx context.Context) error {
	select {
	case <-time.After(s.delay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s contextStore) GetSessionVersion(ctx context.Context, tenant, key string) ([]byte, string, error) {
	if err := s.wait(ctx); err != nil {
		return nil, "", err
	}
	return s.MemorySessionSecretStore.GetSessionVersion(ctx, tenant, key)
}

func (s contextStore) Put(ctx context.Context, tenant, key string, sealed []byte) error {
	if err := s.wait(ctx); err != nil {
		return err
	}
	return s.MemorySessionSecretStore.Put(ctx, tenant, key, sealed)
}

func TestCallerThatLeavesDoesNotFailTheOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := contextStore{identityplex.NewMemorySessionSecretStore(), time.Second}
		signIn(t, store.MemorySessionSecretStore, "alice", time.Hour)
		b := renewalBroker(t, store, newStrictProvider())
		first, leave := context.WithCancel(t.Context())
		go func() { _, _ = b.AccessToken(first, "acme", "alice", renewalProfile()) }()
		bubble.Pass(100 * time.Millisecond)
		time.AfterFunc(100*time.Millisecond, leave)
		if tok := accessToken(t, b, "alice"); tok != "stored-alice" {
			t.Fatal(tok)
		}
		b.Close()
	})
}

// The code cannot be exchanged a second time.
func TestSignInIsStoredAlthoughTheCallerLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := contextStore{identityplex.NewMemorySessionSecretStore(), time.Second}
		b := renewalBroker(t, store, answering(func(string) string {
			return `{"token_type":"Bearer","access_token":"new","refresh_token":"new-refresh","expires_in":3600}`
		}))
		p := renewalProfile()
		start, err := b.StartAuthorization(t.Context(), "acme", "alice", p, p.RedirectURIs[0])
		if err != nil {
			t.Fatal(err)
		}
		caller, leave := context.WithTimeout(t.Context(), time.Second/2)
		defer leave()
		_, _ = b.CompleteAuthorization(caller, "acme", "alice", p, "code", start.State)
		bubble.Pass(time.Minute)
		if tok := accessToken(t, b, "alice"); tok != "new" {
			t.Fatal(tok)
		}
		b.Close()
	})
}
