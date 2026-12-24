package identityplex_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
)

// countingStore counts how often the secret is read.
type countingStore struct {
	*identityplex.MemorySessionSecretStore
	reads atomic.Int32
}

func (s *countingStore) GetSessionVersion(ctx context.Context, tenant, key string) ([]byte, string, error) {
	s.reads.Add(1)
	return s.MemorySessionSecretStore.GetSessionVersion(ctx, tenant, key)
}

func TestFailingTokenEndpointIsLeftAlone(t *testing.T) {
	for _, tc := range []struct {
		name, answer, retryAfter string
		pause                    time.Duration
	}{
		{"as long as the provider asks", `429 {"error":"private-detail"}`, "30", 30 * time.Second},
		{"until the time that it names", `503 {}`, "Sat, 01 Jan 2000 00:00:20 GMT", 20 * time.Second},
		{"for a minute at most", `429 {}`, "3600", time.Minute},
		{"for five seconds without a hint", `503 {}`, "", 5 * time.Second},
		{"for five seconds when the hint is zero", `429 {}`, "0", 5 * time.Second},
		{"when the client is refused", `401 {"error":"invalid_client"}`, "", 5 * time.Second},
		{"when the answer is useless", `200 {}`, "30", 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, provider := &countingStore{MemorySessionSecretStore: identityplex.NewMemorySessionSecretStore()}, newStrictProvider()
				signIn(t, store, "alice", 0)
				b := renewalBroker(t, store, provider)
				provider.retryAfter = tc.retryAfter
				provider.answers(tc.answer)
				for range 50 {
					left := tc.pause - bubble.Elapsed()
					_, err := b.AccessToken(t.Context(), "acme", "alice", renewalProfile())
					failure := new(identityplex.SessionUnavailableError)
					if !errors.As(err, &failure) || failure.Reason != identityplex.OAuthReasonRefreshFailed || failure.RetryAfter != left {
						t.Fatalf("%v with %s, want %s", err, failure.RetryAfter, left)
					}
					bubble.Pass(tc.pause / 50)
				}
				if provider.refreshes() != 1 || store.reads.Load() != 1 {
					t.Fatalf("%d requests to the provider and %d reads of the secret for 50 calls", provider.refreshes(), store.reads.Load())
				}
				provider.answers("")
				if tok := accessToken(t, b, "alice"); tok != "access-1" {
					t.Fatal(tok)
				}
			})
		})
	}
}

func TestPauseBelongsToOneSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
		signIn(t, store, "alice", 0)
		signIn(t, store, "bob", 0)
		b := renewalBroker(t, store, provider)
		provider.answers("503 {}")
		unavailable(t, b)
		if _, err := b.AccessToken(t.Context(), "acme", "bob", renewalProfile()); err == nil || provider.refreshes() != 2 {
			t.Fatalf("%v after %d requests to the provider", err, provider.refreshes())
		}
		signIn(t, store, "alice", time.Hour)
		if tok := accessToken(t, b, "alice"); tok != "stored-alice" || bubble.Elapsed() != 0 {
			t.Fatalf("%s after %s", tok, bubble.Elapsed())
		}
	})
}

// Without shared versions the stored bytes have to be read to know the session.
func TestPlainStorePauses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, provider := new(plainStore), newStrictProvider()
		signIn(t, store, "alice", 0)
		b := renewalBroker(t, store, provider)
		provider.answers("503 {}")
		for range 5 {
			unavailable(t, b)
		}
		if provider.refreshes() != 1 {
			t.Fatalf("%d requests to the provider", provider.refreshes())
		}
	})
}

// The token stays in use while the provider does not renew it.
func TestRenewalObeysThePause(t *testing.T) {
	for _, cached := range []time.Duration{0, 5 * time.Minute} {
		synctest.Test(t, func(t *testing.T) {
			store, provider := identityplex.NewMemorySessionSecretStore(), newStrictProvider()
			provider.retryAfter = "60"
			signIn(t, store, "alice", 0)
			b := renewalBroker(t, store, provider, func(c *identityplex.OAuthBrokerConfig) { c.SessionCacheTTL = cached })
			accessToken(t, b, "alice")
			provider.answers("429 {}")
			for bubble.Elapsed() < 59*time.Minute-time.Second {
				if tok := accessToken(t, b, "alice"); tok != "access-1" {
					t.Fatal(tok)
				}
				bubble.Pass(time.Second)
			}
			provider.mu.Lock()
			defer provider.mu.Unlock()
			if len(provider.asked) < 5 {
				t.Fatalf("only %d requests to the provider", len(provider.asked))
			}
			for i, at := range provider.asked[1:] {
				if since := at.Sub(provider.asked[i]); since < time.Minute {
					t.Fatalf("the provider was asked again after %s", since)
				}
			}
		})
	}
}
