package identityplex

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
)

// No sockets, sleeps or scheduler assumptions. synctest.Wait parks the
// callers at a blocked refresh until the test chooses the provider outcome.
type gatedOAuthProvider struct {
	release chan struct{}
	calls   atomic.Int32
	status  int
}

func (p *gatedOAuthProvider) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	status := http.StatusOK
	body := `{"access_token":"interactive","refresh_token":"current","expires_in":3600,"token_type":"Bearer"}`
	if req.PostFormValue("grant_type") == "refresh_token" {
		p.calls.Add(1)
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-p.release:
		}
		status = p.status
		switch status {
		case http.StatusServiceUnavailable:
			body = `{"error":"temporarily_unavailable"}`
		case http.StatusBadRequest:
			body = `{"error":"invalid_grant","error_subtype":"invalid_rapt"}`
		case http.StatusOK:
			body = `{"access_token":"recovered","refresh_token":"rotated","expires_in":3600,"token_type":"Bearer"}`
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func gatedOAuthBroker(t *testing.T, status int) (*OAuthBroker, OAuthProfile, *gatedOAuthProvider) {
	t.Helper()
	provider := &gatedOAuthProvider{release: make(chan struct{}), status: status}
	b, p, _, _ := seedExpiredOAuthWithClient(t, NewMemorySessionSecretStore(), &http.Client{Transport: provider}, GoogleWorkspaceTokenEndpoint)
	return b, p, provider
}

type accessResult struct {
	token string
	err   error
}

func requestAccess(ctx context.Context, b *OAuthBroker, p OAuthProfile) <-chan accessResult {
	out := make(chan accessResult, 1)
	go func() {
		token, err := b.AccessToken(ctx, "t", "alice", p)
		out <- accessResult{token, err}
	}()
	return out
}

func TestOAuthConcurrentFailureAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, p, provider := gatedOAuthBroker(t, http.StatusServiceUnavailable)
		results := make([]<-chan accessResult, 12)
		for i := range results {
			results[i] = requestAccess(t.Context(), b, p)
		}
		synctest.Wait()
		close(provider.release)
		for _, ch := range results {
			result := <-ch
			if result.token != "" || result.err == nil || errors.Is(result.err, ErrDelegatedOAuthRequired) {
				t.Fatalf("unexpected outage result: %v", result.err)
			}
		}
		if got := provider.calls.Load(); got != 1 {
			t.Errorf("%d simultaneous callers made %d refresh requests during one outage, want 1", len(results), got)
		}
		provider.status = http.StatusOK
		bubble.Pass(defaultRefreshPause)
		token, err := b.AccessToken(t.Context(), "t", "alice", p)
		if err != nil || token != "recovered" || provider.calls.Load() != 2 {
			t.Errorf("first call after recovery failed or duplicated the refresh (%d calls): %v", provider.calls.Load(), err)
		}
	})
}

func TestOAuthConcurrentSessionPolicyChallenge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, p, provider := gatedOAuthBroker(t, http.StatusBadRequest)
		first, second := requestAccess(t.Context(), b, p), requestAccess(t.Context(), b, p)
		synctest.Wait()
		close(provider.release)
		for _, result := range []accessResult{<-first, <-second} {
			if result.token != "" || !errors.Is(result.err, ErrDelegatedOAuthRequired) || DelegatedOAuthReason(result.err) != "invalid_rapt" {
				t.Errorf("caller lost session control reason: %v", result.err)
			}
		}
		if provider.calls.Load() != 1 {
			t.Fatal("duplicate refresh after session control rejection")
		}
	})
}

func TestOAuthCancelledWaiterPreservesRotation(t *testing.T) {
	for _, role := range []string{"leader", "follower"} {
		t.Run(role, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, p, provider := gatedOAuthBroker(t, http.StatusOK)
				waiting, cancel := context.WithCancel(t.Context())
				defer cancel()
				first, second := waiting, t.Context()
				if role == "follower" {
					first, second = second, first
				}
				cancelled := requestAccess(first, b, p)
				synctest.Wait()
				live := requestAccess(second, b, p)
				if role == "follower" {
					cancelled, live = live, cancelled
				}
				synctest.Wait()
				cancel()
				synctest.Wait()
				select {
				case result := <-cancelled:
					if result.token != "" || !errors.Is(result.err, context.Canceled) {
						t.Errorf("cancelled waiter returned %v", result.err)
					}
				default:
					t.Error("cancelled waiter blocked behind the provider")
				}
				close(provider.release)
				if result := <-live; result.err != nil || result.token != "recovered" {
					t.Fatalf("live caller lost refresh: %v", result.err)
				}
				raw, err := b.sessions.Get(t.Context(), "t", SessionStoreKey("t", "alice", p.ID))
				if err != nil {
					t.Fatal(err)
				}
				sess, err := UnmarshalSealedSession(raw)
				if err != nil || sess.RefreshToken != "rotated" || provider.calls.Load() != 1 {
					t.Errorf("rotation was lost or duplicated: %v", err)
				}
			})
		})
	}
}

func TestOAuthDisconnectedClientRetainsRotatedGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, p, provider := gatedOAuthBroker(t, http.StatusOK)
		ctx, cancel := context.WithCancel(t.Context())
		waiter := requestAccess(ctx, b, p)
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case result := <-waiter:
			if result.token != "" || !errors.Is(result.err, context.Canceled) {
				t.Errorf("disconnected caller received a result: %v", result.err)
			}
		default:
			t.Error("caller still waiting after disconnect")
		}
		close(provider.release)
		synctest.Wait()
		token, err := b.AccessToken(t.Context(), "t", "alice", p)
		if err != nil || token != "recovered" || provider.calls.Load() != 1 {
			t.Fatalf("reconnecting caller had to repeat the refresh: %v", err)
		}
	})
}

func TestOAuthInteractiveLoginWinsLateRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, p, provider := gatedOAuthBroker(t, http.StatusBadRequest)
		start, err := b.StartAuthorization(t.Context(), "t", "alice", p, p.RedirectURIs[0])
		if err != nil {
			t.Fatal(err)
		}
		stale := requestAccess(t.Context(), b, p)
		synctest.Wait()
		if _, err := b.CompleteAuthorization(t.Context(), "t", "alice", p, "code", start.State); err != nil {
			t.Fatal(err)
		}
		close(provider.release)
		if result := <-stale; result.err != nil || result.token != "interactive" {
			t.Errorf("stale refresh overrode the live authorization: %v", result.err)
		}
		token, err := b.AccessToken(t.Context(), "t", "alice", p)
		if token != "interactive" || err != nil {
			t.Error("interactive grant unavailable")
		}
	})
}

func TestOAuthRevokeWinsLateRotation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, p, provider := gatedOAuthBroker(t, http.StatusOK)
		stale := requestAccess(t.Context(), b, p)
		synctest.Wait()
		if err := b.Revoke(t.Context(), "t", "alice", p); err != nil {
			t.Fatal(err)
		}
		close(provider.release)
		if result := <-stale; result.token != "" || !errors.Is(result.err, ErrDelegatedOAuthRequired) {
			t.Errorf("late refresh reconnected revoked session: %v", result.err)
		}
		if status, err := b.Status(t.Context(), "t", "alice", p); err != nil || status.Connected {
			t.Fatal("revoked grant available")
		}
	})
}
