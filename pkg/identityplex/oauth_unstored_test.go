package identityplex_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// refusingStore takes no refreshed session while refuse is above zero, and
// counts it down.
type refusingStore struct {
	*identityplex.MemorySessionSecretStore
	refuse   atomic.Int64
	noClaims atomic.Bool
}

const always = 1 << 40

func newRefusingStore(refuse int64) *refusingStore {
	s := &refusingStore{MemorySessionSecretStore: identityplex.NewMemorySessionSecretStore()}
	s.refuse.Store(refuse)
	return s
}

// RenewClaim fails while the other requests work.
func (s *refusingStore) RenewClaim(ctx context.Context, tenant, key, version, claim string) error {
	if s.noClaims.Load() {
		return errors.New("private-detail")
	}
	return s.MemorySessionSecretStore.RenewClaim(ctx, tenant, key, version, claim)
}

func (s *refusingStore) ReplaceSession(ctx context.Context, tenant, key, version string, sealed []byte) (string, error) {
	if s.refuse.Add(-1) >= 0 {
		return "", errors.New("private-detail")
	}
	return s.MemorySessionSecretStore.ReplaceSession(ctx, tenant, key, version, sealed)
}

// unavailable returns the reason why alice has no token for now.
func unavailable(t *testing.T, b *identityplex.OAuthBroker) string {
	t.Helper()
	token, err := b.AccessToken(t.Context(), "acme", "alice", renewalProfile())
	var failure *identityplex.SessionUnavailableError
	if token != "" || !errors.As(err, &failure) || strings.Contains(err.Error(), "private-detail") {
		t.Fatalf("got %q and %v", token, err)
	}
	return failure.Reason
}

// The provider ends the grant when it sees a used refresh token again. While
// the new one cannot be stored, nobody may send the one in the store. A call on
// another replica learns that at once: it would hold a request slot meanwhile.
func TestRefreshedSessionIsKeptUntilItIsStored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := newRefusingStore(always), newStrictProvider()
		signIn(t, store, "alice", 0)
		a, b := renewalBroker(t, store, provider), renewalBroker(t, store, provider)
		for bubble.Elapsed() < 5*identityplex.RefreshClaimLife {
			if tok := accessToken(t, a, "alice"); tok != "access-1" {
				t.Fatal(tok)
			}
			bubble.Pass(time.Millisecond)
			start := bubble.Now()
			if reason := unavailable(t, b); reason != identityplex.OAuthReasonStorageUnavailable || provider.refreshes() != 1 || time.Since(start) != 0 {
				t.Fatalf("%s after %d requests to the provider and %s", reason, provider.refreshes(), time.Since(start))
			}
			bubble.Pass(7 * time.Second)
		}
		store.refuse.Store(0)
		bubble.Pass(11 * time.Second)
		if tok := accessToken(t, b, "alice"); tok != "access-1" || provider.refreshes() != 1 {
			t.Fatalf("%s after %d requests to the provider", tok, provider.refreshes())
		}
		bubble.Pass(time.Hour)
		if tok := accessToken(t, b, "alice"); tok != "access-2" || provider.refreshes() != 2 {
			t.Fatalf("%s after %d requests to the provider", tok, provider.refreshes())
		}
	})
}

// Without shared versions every call reads the old session and finds it expired.
func TestPlainStoreGetsTheRefreshedSessionLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := new(plainStore), newStrictProvider()
		signIn(t, store, "alice", 0)
		store.refuses.Store(true)
		b := renewalBroker(t, store, provider)
		for range 3 {
			if tok := accessToken(t, b, "alice"); tok != "access-1" {
				t.Fatal(tok)
			}
			bubble.Pass(20 * time.Second)
		}
		store.refuses.Store(false)
		bubble.Pass(11 * time.Second)
		if tok := accessToken(t, renewalBroker(t, store, provider), "alice"); tok != "access-1" || provider.refreshes() != 1 {
			t.Fatalf("%s after %d requests to the provider", tok, provider.refreshes())
		}
	})
}

// The kept session has to be stored before its refresh token can be used. Calls
// do not add to the attempts of the replica.
func TestKeptSessionOutlivesItsToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := newRefusingStore(always), newStrictProvider()
		signIn(t, store, "alice", 0)
		b := renewalBroker(t, store, provider)
		accessToken(t, b, "alice")
		bubble.Pass(2*time.Hour + time.Second)
		left := store.refuse.Load()
		for range 100 {
			if reason := unavailable(t, b); reason != identityplex.OAuthReasonStorageUnavailable || provider.refreshes() != 1 {
				t.Fatalf("%s after %d requests to the provider", reason, provider.refreshes())
			}
			bubble.Pass(time.Second)
		}
		if attempts := left - store.refuse.Load(); attempts < 9 || attempts > 10 {
			t.Fatalf("%d attempts to store the session in 100 seconds", attempts)
		}
		store.refuse.Store(0)
		bubble.Pass(11 * time.Second)
		if tok := accessToken(t, b, "alice"); tok != "access-2" || provider.refreshes() != 2 {
			t.Fatalf("%s after %d requests to the provider", tok, provider.refreshes())
		}
	})
}

// A sign-out must not name the used refresh token to the provider and call that
// a success, however long the replica keeps the good one.
func TestSignOutWaitsForAKeptSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := newRefusingStore(always), newStrictProvider()
		signIn(t, store, "alice", 0)
		a, b := renewalBroker(t, store, provider), renewalBroker(t, store, provider)
		accessToken(t, a, "alice")
		for range 5 {
			if err := revoke(t, b); !errors.Is(err, identityplex.ErrGrantNotRevoked) || len(provider.revoked) != 0 {
				t.Fatalf("%v, revocations of %v", err, provider.revoked)
			}
			for _, r := range []*identityplex.OAuthBroker{a, b} {
				if reason := refusal(t, r); reason != identityplex.OAuthReasonSignedOut {
					t.Fatal(reason)
				}
			}
			bubble.Pass(time.Minute)
		}
		store.refuse.Store(0)
		if err := revoke(t, b); err != nil || provider.good != "" || !slices.Equal(provider.revoked, []string{"refresh-1"}) {
			t.Fatalf("%v, revocations of %v, good is %q", err, provider.revoked, provider.good)
		}
		bubble.Pass(time.Minute)
		refusal(t, a)
	})
}

func TestKeptSessionDoesNotComeBack(t *testing.T) {
	noRevocation := renewalProfile()
	noRevocation.RevocationEndpoint = ""
	for name, tc := range map[string]struct {
		change func(*testing.T, *refusingStore, *identityplex.OAuthBroker)
		want   string // token
	}{
		"after a sign-out": {func(t *testing.T, _ *refusingStore, b *identityplex.OAuthBroker) {
			if err := b.Revoke(t.Context(), "acme", "alice", noRevocation); err != nil {
				t.Fatal(err)
			}
		}, ""},
		"after a sign-in": {func(t *testing.T, store *refusingStore, _ *identityplex.OAuthBroker) {
			signIn(t, store, "alice", time.Hour)
		}, "stored-alice"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, provider := newRefusingStore(always), newStrictProvider()
				signIn(t, store, "alice", 0)
				a, b := renewalBroker(t, store, provider), renewalBroker(t, store, provider)
				accessToken(t, a, "alice")
				tc.change(t, store, b)
				store.refuse.Store(0)
				bubble.Pass(time.Minute)
				for _, r := range []*identityplex.OAuthBroker{a, b} {
					if tok, err := r.AccessToken(t.Context(), "acme", "alice", noRevocation); tok != tc.want || errors.Is(err, identityplex.ErrDelegatedOAuthRequired) != (tc.want == "") {
						t.Fatalf("got %q and %v", tok, err)
					}
				}
			})
		})
	}
}

func TestCloseStoresWhatIsLeft(t *testing.T) {
	const alreadyKept = 15 * time.Second // The replica has tried three times by then.
	for name, tc := range map[string]struct {
		refuse int64
		delay  time.Duration // of the provider
		before time.Duration // from the call for alice to Close
		others []string      // users whose exchange begins right before Close
	}{
		"kept for a while":       {refuse: 3, before: alreadyKept},
		"exchange still running": {refuse: 1, delay: 2 * time.Second, before: time.Second},
		"another exchange hangs": {refuse: 3, delay: 10 * time.Second, before: 10*time.Second + alreadyKept, others: []string{"bob"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, provider := newRefusingStore(tc.refuse), newStrictProvider()
				provider.delay = tc.delay
				a := renewalBroker(t, store, provider)
				call := func(user string) {
					signIn(t, store, user, 0)
					go func() { _, _ = a.AccessToken(t.Context(), "acme", user, renewalProfile()) }()
				}
				call("alice")
				bubble.Pass(tc.before)
				for _, user := range tc.others {
					call(user)
				}
				bubble.Pass(time.Millisecond)
				a.Close()
				start := bubble.Now()
				tok := accessToken(t, renewalBroker(t, store, provider), "alice")
				if tok != "access-1" || provider.refreshes() != 1+len(tc.others) || time.Since(start) != 0 {
					t.Fatalf("%s after %d requests to the provider and %s", tok, provider.refreshes(), time.Since(start))
				}
			})
		})
	}
}

// A pod has a few seconds to stop. A provider that does not answer must not cost
// it the sessions that only it has.
func TestShutdownStoresKeptSessionsBeforeItWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := newRefusingStore(1), newStrictProvider()
		store.noClaims.Store(true) // Nothing is stored before Shutdown.
		a := renewalBroker(t, store, provider)
		signIn(t, store, "alice", 0)
		accessToken(t, a, "alice")
		provider.delay = time.Hour
		signIn(t, store, "bob", 0)
		go func() { _, _ = a.AccessToken(t.Context(), "acme", "bob", renewalProfile()) }()
		bubble.Pass(time.Second)
		start := bubble.Now()
		limit, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		a.Shutdown(limit)
		if took := time.Since(start); took > 3*time.Second {
			t.Fatalf("Shutdown took %s", took)
		}
		if sealed, err := store.Get(t.Context(), "acme", aliceKey); err != nil || !strings.Contains(string(sealed), "refresh-1") {
			t.Fatalf("the new refresh token is lost: %v", err)
		}
		bubble.Pass(time.Minute)
	})
}

// The log says that a replica must not stop yet, and what was lost if it did.
func TestKeptSessionsAreLogged(t *testing.T) {
	event := regexp.MustCompile(`"event":"(\w+)","sessions":(\d+)`)
	for name, tc := range map[string]struct {
		refuse int64
		last   []string
	}{
		"stored at the end": {refuse: 7},
		"never stored":      {refuse: always, last: []string{"oauth_sessions_lost 1"}},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := log.Logger
			log.Logger = zerolog.New(&logs)
			defer func() { log.Logger = previous }()
			synctest.Test(t, func(t *testing.T) {
				store := newRefusingStore(tc.refuse)
				b := renewalBroker(t, store, newStrictProvider())
				signIn(t, store, "alice", 0)
				accessToken(t, b, "alice")
				bubble.Pass(55 * time.Second)
				b.Close()
				synctest.Wait()
				var got []string
				for _, m := range event.FindAllStringSubmatch(logs.String(), -1) {
					got = append(got, m[1]+" "+m[2])
				}
				want := append(slices.Repeat([]string{"oauth_sessions_not_stored 1"}, 6), tc.last...)
				if !slices.Equal(got, want) {
					t.Fatalf("got %q", got)
				}
			})
		})
	}
}

// An exchange that begins while the process ends can lose the new refresh token.
func TestCloseEndsTheWaitForAClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
		signIn(t, store, "alice", 0)
		lostClaim(t, store)
		b := renewalBroker(t, store, provider)
		called := make(chan string)
		go func() { called <- unavailable(t, b) }()
		bubble.Pass(time.Second)
		start := bubble.Now()
		b.Close()
		if waited := time.Since(start); waited > time.Second/2 {
			t.Fatalf("Close took %s", waited)
		}
		<-called
		if err := store.ReleaseRefresh(t.Context(), "acme", aliceKey, "a replica that is gone"); err != nil {
			t.Fatal(err)
		}
		bubble.Pass(time.Minute)
		if provider.refreshes() != 0 {
			t.Fatal("the closed broker asked the provider")
		}
	})
}

// All sessions stay reserved in an outage, although the replica tries to store
// only a few of them. Afterwards it stores all of them in two rounds, also if
// they were refreshed at the same moment.
func TestManyKeptSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const users = 1000
		store := newRefusingStore(always)
		b := renewalBroker(t, store, answering(func(user string) string {
			return fmt.Sprintf(`{"token_type":"Bearer","access_token":"new-%[1]s","refresh_token":"new-refresh-%[1]s","expires_in":36000}`, user)
		}))
		var callers sync.WaitGroup
		for i := range users {
			user := fmt.Sprint("user-", i)
			signIn(t, store, user, 0)
			callers.Go(func() { accessToken(t, b, user) })
		}
		callers.Wait()
		left := store.refuse.Load()
		for range 30 {
			bubble.Pass(17 * time.Second)
			for i := range users {
				key := identityplex.SessionStoreKey("acme", fmt.Sprint("user-", i), "google-ws")
				version, err := store.SessionVersion(t.Context(), "acme", key)
				if err == nil {
					err = store.ClaimRefresh(t.Context(), "acme", key, version, "another replica")
				}
				if !errors.Is(err, identityplex.ErrNotStored) {
					t.Fatalf("after %s the used refresh token of user %d is free: %v", bubble.Elapsed(), i, err)
				}
			}
		}
		if perMinute := float64(left-store.refuse.Load()) / (30 * 17 / 60.0); perMinute < 80 || perMinute > 100 {
			t.Fatalf("%.0f attempts per minute", perMinute)
		}
		store.refuse.Store(0)
		bubble.Pass(22 * time.Second)
		for i := range users {
			sealed, err := store.Get(t.Context(), "acme", identityplex.SessionStoreKey("acme", fmt.Sprint("user-", i), "google-ws"))
			if err != nil || !strings.Contains(string(sealed), "new-refresh-") {
				t.Fatalf("the session of user %d is not stored: %v", i, err)
			}
		}
	})
}

// notStored returns the gauge that tells whether a replica can stop.
func notStored(t *testing.T, metrics *sdkmetric.ManualReader) int64 {
	t.Helper()
	var all metricdata.ResourceMetrics
	if err := metrics.Collect(t.Context(), &all); err != nil {
		t.Fatal(err)
	}
	for _, scope := range all.ScopeMetrics {
		for _, m := range scope.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == telemetry.MetricOAuthSessionsNotStored {
				return sum.DataPoints[0].Value
			}
		}
	}
	t.Fatal("no gauge")
	return 0
}

func TestSessionsThatAreNotStoredAreCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		metrics := sdkmetric.NewManualReader()
		defer telemetry.UseMeterProviderForTest(sdkmetric.NewMeterProvider(sdkmetric.WithReader(metrics)))()
		store := newRefusingStore(always)
		b := renewalBroker(t, store, answering(func(user string) string {
			return fmt.Sprintf(`{"token_type":"Bearer","access_token":"new","refresh_token":"new-refresh-%s","expires_in":3600}`, user)
		}))
		want := func(sessions int64) {
			t.Helper()
			if got := notStored(t, metrics); got != sessions {
				t.Fatalf("%d sessions are not stored, want %d", got, sessions)
			}
		}
		want(0)
		for _, user := range []string{"alice", "bob"} {
			signIn(t, store, user, 0)
			accessToken(t, b, user)
		}
		bubble.Pass(time.Minute)
		want(2)
		signIn(t, store, "bob", time.Hour) // replaces the kept one
		bubble.Pass(11 * time.Second)
		want(1)
		store.refuse.Store(0)
		bubble.Pass(11 * time.Second)
		want(0)
	})
}

// The claim counts from the end of the exchange, not from its start. A store that
// takes no claim cannot record the session either. An attempt would only add a
// secret version.
func TestKeptSessionStaysClaimedWhileNoClaimCanBeWritten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := newRefusingStore(always), newStrictProvider()
		provider.delay = 10 * time.Second
		signIn(t, store, "alice", 0)
		a, b := renewalBroker(t, store, provider), renewalBroker(t, store, provider)
		accessToken(t, a, "alice")
		bubble.Pass(time.Millisecond)
		store.noClaims.Store(true)
		left := store.refuse.Load()
		bubble.Pass(identityplex.RefreshClaimLife - time.Second)
		if reason := unavailable(t, b); reason != identityplex.OAuthReasonStorageUnavailable || provider.refreshes() != 1 {
			t.Fatalf("%s after %d requests to the provider", reason, provider.refreshes())
		}
		if attempts := left - store.refuse.Load(); attempts != 0 {
			t.Fatalf("%d attempts to store the session", attempts)
		}
	})
}

// Writing it all the same would only add a version that has to be destroyed.
func TestReplacedSessionIsNotWrittenAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newRefusingStore(always)
		a := renewalBroker(t, store, answering(func(string) string {
			return `{"token_type":"Bearer","access_token":"new","refresh_token":"new-refresh","expires_in":3600}`
		}))
		signIn(t, store, "alice", 0)
		accessToken(t, a, "alice")
		bubble.Pass(time.Millisecond)
		signIn(t, store, "alice", time.Hour)
		left := store.refuse.Load()
		bubble.Pass(time.Minute)
		if attempts := left - store.refuse.Load(); attempts != 0 {
			t.Fatalf("%d attempts to store a session that nobody needs", attempts)
		}
	})
}

// Every replica still has the refresh token, so the others need not wait until
// the store takes the new scopes.
func TestSessionWithTheSameRefreshTokenIsNotKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newRefusingStore(always)
		provider := answering(func(user string) string {
			return fmt.Sprintf(`{"token_type":"Bearer","access_token":"new","refresh_token":"refresh-%s","scope":"openid email","expires_in":3600}`, user)
		})
		signIn(t, store, "alice", 0)
		for range 2 {
			start := bubble.Now()
			if tok := accessToken(t, renewalBroker(t, store, provider), "alice"); tok != "new" || time.Since(start) != 0 {
				t.Fatalf("%s after %s", tok, time.Since(start))
			}
			bubble.Pass(time.Second)
		}
	})
}

// answering is a token endpoint that keeps no state.
type answering func(user string) string

func (f answering) RoundTrip(r *http.Request) (*http.Response, error) {
	body := f(strings.TrimPrefix(r.PostFormValue("refresh_token"), "refresh-"))
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}
