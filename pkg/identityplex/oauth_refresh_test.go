package identityplex

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type refreshReadProbe struct {
	SessionSecretStore
	reads, checks atomic.Int32
	blocked       atomic.Bool
}

func (s *refreshReadProbe) Get(ctx context.Context, tenant, key string) ([]byte, error) {
	s.reads.Add(1)
	return s.SessionSecretStore.Get(ctx, tenant, key)
}

func (s *refreshReadProbe) GetForRefresh(ctx context.Context, tenant, key string) ([]byte, error) {
	s.checks.Add(1)
	if s.blocked.Load() {
		return nil, errors.New("private-error")
	}
	return s.SessionSecretStore.Get(ctx, tenant, key)
}

func TestOAuthRefreshUsesGuardedReadOnlyBeforeExchange(t *testing.T) {
	store := &refreshReadProbe{SessionSecretStore: NewMemorySessionSecretStore()}
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		// Once the provider issues a rotation, even a new cleanup outage
		// must not prevent the ordinary commit-time read and grant save.
		store.blocked.Store(true)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"new","refresh_token":"rotated","expires_in":3600,"token_type":"Bearer"}`)
	}))
	defer srv.Close()
	b, p, key, old := seedExpiredOAuth(t, store, srv)
	ctx := t.Context()
	store.blocked.Store(true)
	token, err := b.AccessToken(ctx, "t", "alice", p)
	if token != "" || err == nil || errors.Is(err, ErrDelegatedOAuthRequired) || strings.Contains(err.Error(), "private-error") {
		t.Fatalf("expected a redacted service error without a consent challenge, got %v", err)
	}
	raw, err := store.SessionSecretStore.Get(ctx, "t", key)
	if err != nil || !bytes.Equal(raw, old) || calls.Load() != 0 || store.reads.Load() != 1 || store.checks.Load() != 1 {
		t.Fatal("blocked refresh reached provider, mutated the grant or performed extra reads")
	}
	store.blocked.Store(false)
	if got, err := b.AccessToken(ctx, "t", "alice", p); err != nil || got != "new" {
		t.Fatalf("retry failed: %v", err)
	}
	raw, err = store.SessionSecretStore.Get(ctx, "t", key)
	sess, decodeErr := UnmarshalSealedSession(raw)
	if err != nil || decodeErr != nil || sess.RefreshToken != "rotated" || store.reads.Load() != 3 {
		t.Fatal("rotated grant was not saved or an extra read was added")
	}
	if got, err := b.AccessToken(ctx, "t", "alice", p); err != nil || got != "new" {
		t.Fatalf("valid session unavailable: %v", err)
	}
	if st, err := b.Status(ctx, "t", "alice", p); err != nil || !st.Connected {
		t.Fatalf("session status unavailable: %v", err)
	}
	if err := b.Revoke(ctx, "t", "alice", p); err != nil {
		t.Fatal(err)
	}
	if _, err := b.AccessToken(ctx, "t", "alice", p); !errors.Is(err, ErrDelegatedOAuthRequired) {
		t.Fatal("revocation was not effective")
	}
	if store.checks.Load() != 2 || calls.Load() != 1 {
		t.Fatal("ordinary reads triggered cleanup or provider contact")
	}
}

type failingOAuthDelete struct{ SessionSecretStore }

func (failingOAuthDelete) Delete(context.Context, string, string) error {
	return errors.New("secret-store-private-error")
}

func TestOAuthBrokerRefreshFailures(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		reason     string
		failDelete bool
	}{
		{"bad client", 400, `{"error":"invalid_client","error_description":"private-error"}`, "", false},
		{"wrong client secret", 401, `{"error":"invalid_client","error_subtype":"invalid_rapt"}`, "", false},
		{"no JSON", 401, "private-error", "", false},
		{"malformed", 400, `{"error":"invalid_grant"}garbage`, "", false},
		{"ambiguous", 400, `{"error":"invalid_client","error":"invalid_grant"}`, "", false},
		{"case collision", 400, `{"Error":"invalid_client","error":"invalid_grant"}`, "", false},
		{"subtype alone", 400, `{"error":"invalid_rapt"}`, "", false},
		{"throttled", 429, `{"error":"invalid_grant"}`, "", false},
		{"unavailable", 503, `{"error":"invalid_grant"}`, "", false},
		{"revoked", 401, `{"error":"invalid_grant","error_subtype":"private-error"}`, "invalid_grant", false},
		{"session control", 400, `{"error":"invalid_grant","error_subtype":"invalid_rapt","error_description":"private-error"}`, "invalid_rapt", false},
		{"failed retirement", 400, `{"error":"invalid_grant"}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			var store SessionSecretStore = NewMemorySessionSecretStore()
			if tc.failDelete {
				store = failingOAuthDelete{store}
			}
			broker, p, key, old := seedExpiredOAuth(t, store, srv)
			token, err := broker.AccessToken(t.Context(), "t", "alice", p)
			if token != "" || err == nil || errors.Is(err, ErrDelegatedOAuthRequired) != (tc.reason != "") {
				t.Fatalf("unexpected authorization outcome: %v", err)
			}
			if got := DelegatedOAuthReason(err); tc.reason != "" && got != tc.reason {
				t.Fatalf("challenge reason = %q, want %q", got, tc.reason)
			}
			if strings.Contains(err.Error(), "private-error") {
				t.Fatal("provider or storage diagnostics leaked")
			}
			raw, err := store.Get(t.Context(), "t", key)
			if tc.reason != "" {
				if !errors.Is(err, ErrSessionNotFound) {
					t.Fatalf("rejected grant still present: %v", err)
				}
			} else if err != nil || !bytes.Equal(raw, old) {
				t.Fatalf("refresh failure changed the session: %v", err)
			}
		})
	}
}

func seedExpiredOAuth(t *testing.T, store SessionSecretStore, srv *httptest.Server) (*OAuthBroker, OAuthProfile, string, []byte) {
	t.Helper()
	return seedExpiredOAuthWithClient(t, store, srv.Client(), srv.URL)
}

func seedExpiredOAuthWithClient(t *testing.T, store SessionSecretStore, client *http.Client, endpoint string) (*OAuthBroker, OAuthProfile, string, []byte) {
	t.Helper()
	b, err := NewOAuthBroker(OAuthBrokerConfig{HTTP: client, Sessions: store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	p := OAuthProfile{ID: "ws", Preset: OAuthPresetGoogleWorkspace, TokenEndpoint: endpoint, ClientID: "client", RedirectURIs: []string{"http://localhost:8080/cb"}, PKCERequired: true}
	raw, err := MarshalSealedSession(OAuthSession{
		TenantID: "t", PrincipalID: "alice", ProfileID: p.ID, Issuer: GoogleWorkspaceIssuer,
		AccessToken: "expired", RefreshToken: "refresh", UpdatedAt: time.Unix(100, 0), ExpiresAt: time.Unix(200, 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	key := SessionStoreKey("t", "alice", p.ID)
	if err := store.Put(t.Context(), "t", key, raw); err != nil {
		t.Fatal(err)
	}
	return b, p, key, raw
}

func TestOAuthRefreshDoesNotOverwriteObservedNewSession(t *testing.T) {
	for _, tc := range []struct {
		name              string
		rejected, revoked bool
	}{
		{"other replica refreshed", false, false},
		{"other replica reauthorized", true, false},
		{"other replica revoked", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemorySessionSecretStore()
			key := SessionStoreKey("t", "alice", "ws")
			newSession, err := MarshalSealedSession(OAuthSession{
				TenantID: "t", PrincipalID: "alice", ProfileID: "ws", Issuer: GoogleWorkspaceIssuer,
				AccessToken: "new", RefreshToken: "new-refresh", UpdatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
			})
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Another broker writes to shared storage while the grant is in flight.
				if tc.revoked {
					if err := store.Delete(r.Context(), "t", key); err != nil {
						t.Error(err)
					}
				} else if err := store.Put(r.Context(), "t", key, newSession); err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.rejected {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
					return
				}
				_, _ = io.WriteString(w, `{"token_type":"Bearer","access_token":"stale","expires_in":3600}`)
			}))
			defer srv.Close()
			b, p, _, _ := seedExpiredOAuth(t, store, srv)
			token, err := b.AccessToken(t.Context(), "t", "alice", p)
			stored, readErr := store.Get(t.Context(), "t", key)
			if tc.revoked {
				if token != "" || !errors.Is(err, ErrDelegatedOAuthRequired) || !errors.Is(readErr, ErrSessionNotFound) {
					t.Fatalf("revoked grant restored: %v, %v", err, readErr)
				}
			} else if token != "new" || err != nil || readErr != nil || !bytes.Equal(stored, newSession) {
				t.Fatalf("new session changed: %v, %v", err, readErr)
			}
		})
	}
}
