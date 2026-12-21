package identityplex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Each successful write gets a fresh generation, including identical bytes.
type versionedOAuthTestStore struct {
	*MemorySessionSecretStore
	mu                          sync.Mutex
	reads, checks, writes       int
	readErr, checkErr, writeErr error
	noVersion                   bool
	onRead                      func()
}

func (s *versionedOAuthTestStore) GetSessionVersion(ctx context.Context, tenant, key string, refresh bool) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.onRead != nil {
		s.onRead()
	}
	if s.readErr != nil {
		return nil, "", s.readErr
	}
	if refresh {
		s.checks++
		if s.checkErr != nil {
			return nil, "", s.checkErr
		}
	}
	raw, err := s.Get(ctx, tenant, key)
	if s.noVersion {
		return raw, "", err
	}
	return raw, strconv.Itoa(s.writes), err
}

func (s *versionedOAuthTestStore) Put(ctx context.Context, tenant, key string, raw []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writeErr != nil {
		return s.writeErr
	}
	if err := s.MemorySessionSecretStore.Put(ctx, tenant, key, raw); err != nil {
		return err
	}
	s.writes++
	return nil
}

type localRefreshProvider struct {
	calls     atomic.Int32
	extra     string
	onRefresh func()
	reject    bool
}

func (p *localRefreshProvider) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	if req.PostFormValue("grant_type") != "refresh_token" || req.PostFormValue("refresh_token") == "" {
		return nil, errors.New("expected refresh grant")
	}
	n := p.calls.Add(1)
	if p.onRefresh != nil {
		p.onRefresh()
	}
	status := http.StatusOK
	body := fmt.Sprintf(`{"token_type":"Bearer","access_token":"access-%d","expires_in":3600%s}`, n, p.extra)
	if p.reject {
		status = http.StatusBadRequest
		body = `{"error":"invalid_grant"}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func newLocalRefreshBroker(t *testing.T) (*OAuthBroker, OAuthProfile, *versionedOAuthTestStore, *localRefreshProvider) {
	t.Helper()
	store := &versionedOAuthTestStore{MemorySessionSecretStore: NewMemorySessionSecretStore()}
	provider := &localRefreshProvider{}
	b, p, _, _ := seedExpiredOAuthWithClient(t, store, &http.Client{Transport: provider}, GoogleWorkspaceTokenEndpoint)
	return b, p, store, provider
}

func requireLocalAccess(t *testing.T, b *OAuthBroker, p OAuthProfile, n int) {
	t.Helper()
	got, err := b.AccessToken(t.Context(), "t", "alice", p)
	if err != nil || got != fmt.Sprintf("access-%d", n) {
		t.Fatalf("expected provider response %d, got unexpected token or error %v", n, err)
	}
}

func TestOAuthStableGrantAvoidsVersionChurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, p, store, provider := newLocalRefreshBroker(t)
		key := SessionStoreKey("t", "alice", p.ID)
		before, err := store.Get(t.Context(), "t", key)
		if err != nil {
			t.Fatal(err)
		}
		// Each tick in the synctest clock starts a new refresh window.
		windows := time.NewTicker(time.Hour - DefaultRefreshLead)
		defer windows.Stop()
		for i := 1; i <= 100; i++ {
			if i%2 == 0 {
				provider.extra = `,"refresh_token":"refresh"`
			} else {
				provider.extra = ""
			}
			requireLocalAccess(t, b, p, i)
			reads := store.reads
			requireLocalAccess(t, b, p, i)
			if store.reads != reads+1 {
				t.Fatal("ordinary access must read the authoritative grant exactly once")
			}
			status, err := b.Status(t.Context(), "t", "alice", p)
			if err != nil || !status.Connected || !status.ExpiresAt.Equal(time.Now().Add(time.Hour)) {
				t.Fatalf("missing local expiry at refresh %d: %v", i, err)
			}
			<-windows.C
		}
		after, err := store.Get(t.Context(), "t", key)
		if err != nil || !bytes.Equal(before, after) || store.writes != 1 || store.checks != 100 || provider.calls.Load() != 100 {
			t.Fatalf("stable refresh changed durable grant or skipped cleanup: writes=%d checks=%d exchanges=%d", store.writes, store.checks, provider.calls.Load())
		}
		t.Logf("provider exchanges=%d preflight checks=%d durable writes=%d (initial grant only)", provider.calls.Load(), store.checks, store.writes)
	})
}

func TestOAuthLocalAccessRespectsRevocationAcrossBrokers(t *testing.T) {
	b, p, store, provider := newLocalRefreshBroker(t)
	second, err := NewOAuthBroker(OAuthBrokerConfig{Sessions: store, HTTP: &http.Client{Transport: provider}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(second.Close)
	ctx := t.Context()
	key := SessionStoreKey("t", "alice", p.ID)
	raw, err := store.Get(ctx, "t", key)
	if err != nil {
		t.Fatal(err)
	}
	requireLocalAccess(t, b, p, 1)
	requireLocalAccess(t, second, p, 2)
	requireLocalAccess(t, b, p, 1)
	if err := second.Revoke(ctx, "t", "alice", p); err != nil {
		t.Fatal(err)
	}
	if got, err := b.AccessToken(ctx, "t", "alice", p); got != "" || !errors.Is(err, ErrDelegatedOAuthRequired) {
		t.Fatal("a revoked grant authorized a local access token")
	}
	if err := store.Put(ctx, "t", key, raw); err != nil {
		t.Fatal(err)
	}
	requireLocalAccess(t, b, p, 3)
	// This time the first broker never sees the intervening tombstone.
	if err := second.Revoke(ctx, "t", "alice", p); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(ctx, "t", key, raw); err != nil {
		t.Fatal(err)
	}
	requireLocalAccess(t, b, p, 4)
	if provider.calls.Load() != 4 || store.writes != 3 {
		t.Fatal("identical reauthorization reused an old generation")
	}
}

func TestOAuthLocalAccessPersistsGrantChanges(t *testing.T) {
	for _, change := range []struct {
		name, fields string
		validate     func(OAuthSession) bool
	}{
		{"rotation", `,"refresh_token":"rotated"`, func(s OAuthSession) bool { return s.RefreshToken == "rotated" }},
		{"scopes", `,"scope":"read"`, func(s OAuthSession) bool { return len(s.GrantedScopes) == 1 && s.GrantedScopes[0] == "read" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			b, p, store, provider := newLocalRefreshBroker(t)
			provider.extra = change.fields
			store.writeErr = errors.New("private-store-detail")
			if got, err := b.AccessToken(t.Context(), "t", "alice", p); got != "" || err == nil || strings.Contains(err.Error(), "private-store-detail") {
				t.Fatal("grant change was usable before persistence or leaked details")
			}
			store.writeErr = nil
			requireLocalAccess(t, b, p, 2)
			raw, err := store.Get(t.Context(), "t", SessionStoreKey("t", "alice", p.ID))
			s, decodeErr := UnmarshalSealedSession(raw)
			if err != nil || decodeErr != nil || store.writes != 2 || s.AccessToken != "access-2" || !change.validate(s) {
				t.Fatal("grant change was not committed before dispatch")
			}
			requireLocalAccess(t, b, p, 2)
		})
	}
	t.Run("id_token_only_stays_local", func(t *testing.T) {
		b, p, store, provider := newLocalRefreshBroker(t)
		provider.extra = `,"id_token":"rotated-oidc-id-token"`
		requireLocalAccess(t, b, p, 1)
		if store.writes != 1 {
			t.Fatalf("id_token-only refresh wrote %d versions, want 1 (initial seed only)", store.writes)
		}
		requireLocalAccess(t, b, p, 1)
		if store.writes != 1 {
			t.Fatalf("repeated access after id_token-only refresh wrote %d versions, want 1", store.writes)
		}
	})
}

func TestOAuthLocalAccessInvalidation(t *testing.T) {
	t.Run("profile and sealed bytes", func(t *testing.T) {
		b, p, store, _ := newLocalRefreshBroker(t)
		requireLocalAccess(t, b, p, 1)
		revised := p
		revised.ClientID = "revised-client"
		requireLocalAccess(t, b, revised, 2)
		requireLocalAccess(t, b, p, 3)
		key := SessionStoreKey("t", "alice", p.ID)
		raw, err := store.Get(t.Context(), "t", key)
		if err != nil {
			t.Fatal(err)
		}
		// Even a broken adapter returning a stale version must not mask a changed grant.
		raw = bytes.Replace(raw, []byte(`"refresh"`), []byte(`"another"`), 1)
		if err := store.MemorySessionSecretStore.Put(t.Context(), "t", key, raw); err != nil {
			t.Fatal(err)
		}
		requireLocalAccess(t, b, p, 4)
	})
	t.Run("unreadable or unknown version", func(t *testing.T) {
		b, p, store, provider := newLocalRefreshBroker(t)
		requireLocalAccess(t, b, p, 1)
		store.readErr = errors.New("private-store-detail")
		for range 2 {
			got, err := b.AccessToken(t.Context(), "t", "alice", p)
			if got != "" || err == nil || strings.Contains(err.Error(), "private-store-detail") || provider.calls.Load() != 1 {
				t.Fatal("authoritative read failure was masked or leaked details")
			}
			store.readErr, store.noVersion = nil, true
		}
		store.noVersion = false
		requireLocalAccess(t, b, p, 2)
	})
	t.Run("expiry cleanup rejection", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, p, store, provider := newLocalRefreshBroker(t)
			requireLocalAccess(t, b, p, 1)
			<-time.After(time.Hour) // Virtual expiry inside synctest.
			store.checkErr = ErrSessionRefreshUnavailable
			if got, err := b.AccessToken(t.Context(), "t", "alice", p); got != "" || !errors.Is(err, ErrSessionRefreshUnavailable) || provider.calls.Load() != 1 {
				t.Fatal("expired overlay bypassed preflight")
			}
			store.checkErr = nil
			provider.reject = true
			for range 2 {
				if got, err := b.AccessToken(t.Context(), "t", "alice", p); got != "" || !errors.Is(err, ErrDelegatedOAuthRequired) {
					t.Fatal("rejected grant remained usable")
				}
			}
			if provider.calls.Load() != 2 {
				t.Fatal("retired grant was exchanged again")
			}
		})
	})
}

func TestOAuthLocalAccessBounds(t *testing.T) {
	b, _, _, _ := newLocalRefreshBroker(t)
	o := b.local
	now := time.Now()
	deadline := now.Add(time.Hour)
	snap := grantSnapshot{OAuthSession: OAuthSession{
		AccessToken: "small", IDToken: "secret-id", RefreshToken: "secret-grant",
		UpdatedAt: now, ExpiresAt: deadline,
	}}
	for i := range maxLocalAccessTokens {
		snap.key = strconv.Itoa(i)
		o.remember(snap, deadline)
	}
	snap.key = "0"
	o.apply(&snap, now, 0)
	snap.key = "extra"
	o.remember(snap, deadline)
	if o.entries.Len() != maxLocalAccessTokens || !o.entries.Contains("0") || o.entries.Contains("1") || o.bytes != maxLocalAccessTokens*len(snap.AccessToken) {
		t.Fatal("entry cap or least-recently-used eviction failed")
	}
	snap.AccessToken = strings.Repeat("x", 65536)
	for i := range maxLocalAccessBytes/len(snap.AccessToken) + 1 {
		snap.key = "large-" + strconv.Itoa(i)
		o.remember(snap, deadline)
	}
	if o.bytes != maxLocalAccessBytes || o.entries.Contains("large-0") || o.entries.Len() != maxLocalAccessBytes/len(snap.AccessToken) {
		t.Fatal("byte cap or eviction bookkeeping failed")
	}
	last, ok := o.entries.Peek(snap.key)
	if !ok {
		t.Fatal("newest token missing")
	}
	if got := fmt.Sprintf("%v %#v", last, last); strings.Contains(got, "xxxx") || strings.Contains(got, "secret") {
		t.Fatal("local entry leaked credentials")
	}
	remaining := maxLocalAccessBytes - len(snap.AccessToken)
	snap.AccessToken = "replacement"
	o.remember(snap, deadline)
	if o.bytes != remaining+len(snap.AccessToken) {
		t.Fatal("replacement double-counted token bytes")
	}
	o.apply(&snap, deadline, 0)
	o.apply(&snap, deadline, 0)
	if o.bytes != remaining {
		t.Fatal("expired token bytes were not released exactly once")
	}
	o.forget(snap.key)
	if o.bytes != remaining {
		t.Fatal("removing a stale marker changed token bytes")
	}
	b.Close()
	o.remember(snap, deadline)
	if o.bytes != 0 || o.entries.Len() != 0 {
		t.Fatal("closed broker retained access tokens")
	}
}

func TestOAuthLocalAccessClockChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, p, store, provider := newLocalRefreshBroker(t)
		wall := time.Now().UTC()
		b.clock = func() time.Time { return wall }
		// The durable token will also appear valid if the wall clock rewinds.
		key := SessionStoreKey("t", "alice", p.ID)
		raw, err := store.Get(t.Context(), "t", key)
		if err != nil {
			t.Fatal(err)
		}
		s, err := UnmarshalSealedSession(raw)
		if err != nil {
			t.Fatal(err)
		}
		s.ExpiresAt = wall.Add(-time.Minute)
		raw, err = MarshalSealedSession(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Put(t.Context(), "t", key, raw); err != nil {
			t.Fatal(err)
		}
		requireLocalAccess(t, b, p, 1)
		wall = wall.Add(-time.Hour)
		requireLocalAccess(t, b, p, 2)
		// Even with frozen wall time, elapsed time must force another exchange.
		<-time.After(time.Hour) // Virtual expiry inside synctest.
		requireLocalAccess(t, b, p, 3)
		provider.onRefresh = func() { store.onRead = func() { wall = wall.Add(time.Hour) } }
		wall = wall.Add(time.Hour)
		if got, err := b.AccessToken(t.Context(), "t", "alice", p); got != "" || err == nil {
			t.Fatal("refresh expired before dispatch but was returned")
		}
	})
}

func TestOAuthLocalAccessConcurrentReplacement(t *testing.T) {
	for _, mode := range []string{"revoke", "identical relogin", "identical relogin on rejection"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, p, store, provider := newLocalRefreshBroker(t)
				key := SessionStoreKey("t", "alice", p.ID)
				ctx := t.Context()
				raw, err := store.Get(ctx, "t", key)
				if err != nil {
					t.Fatal(err)
				}
				release := make(chan struct{})
				provider.onRefresh = func() { <-release }
				provider.reject = strings.HasSuffix(mode, "rejection")
				var waits [12]<-chan accessResult
				for i := range waits {
					waits[i] = requestAccess(ctx, b, p)
				}
				synctest.Wait()
				if err := store.Delete(ctx, "t", key); err != nil {
					t.Fatal(err)
				}
				if mode != "revoke" {
					if err := store.Put(ctx, "t", key, raw); err != nil {
						t.Fatal(err)
					}
				}
				close(release)
				for _, ch := range waits {
					if got := <-ch; got.token != "" || got.err == nil {
						t.Fatal("late result authorized an obsolete grant")
					}
				}
				if provider.calls.Load() != 1 || store.checks != 1 {
					t.Fatal("concurrent exchanges were not coalesced")
				}
				if mode != "revoke" {
					provider.reject = false
					requireLocalAccess(t, b, p, 2)
				}
			})
		})
	}
}

func TestOAuthSessionReadCacheSkipsStorageAndInvalidates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		store := &versionedOAuthTestStore{MemorySessionSecretStore: NewMemorySessionSecretStore()}
		now := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
		seed := OAuthSession{
			TenantID:      "t",
			PrincipalID:   "alice",
			ProfileID:     "google-baic",
			Issuer:        "https://accounts.google.com",
			GrantedScopes: []string{"openid", "email"},
			AccessToken:   "tok-cached-1",
			RefreshToken:  "refresh-1",
			ExpiresAt:     now.Add(time.Hour),
			UpdatedAt:     now,
		}
		raw, err := MarshalSealedSession(seed)
		if err != nil {
			t.Fatal(err)
		}
		key := SessionStoreKey("t", "alice", "google-baic")
		if err := store.Put(ctx, "t", key, raw); err != nil {
			t.Fatal(err)
		}
		p := OAuthProfile{
			ID:                    "google-baic",
			Issuer:                "https://accounts.google.com",
			AuthorizationEndpoint: "https://accounts.google.com/o/oauth2/v2/auth",
			TokenEndpoint:         "https://oauth2.googleapis.com/token",
			ClientID:              "client-1",
			Scopes:                []string{"openid", "email"},
			RedirectURIs:          []string{"https://app.example.com/cb"},
			PKCERequired:          true,
		}
		b, err := NewOAuthBroker(OAuthBrokerConfig{
			Sessions:        store,
			SessionCacheTTL: 30 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()

		// First read hits storage; subsequent reads within TTL hit cache (0 extra reads).
		tok, err := b.AccessToken(ctx, "t", "alice", p)
		if err != nil || tok != "tok-cached-1" || store.reads != 1 {
			t.Fatalf("first read: tok=%q err=%v reads=%d", tok, err, store.reads)
		}
		for range 5 {
			tok, err = b.AccessToken(ctx, "t", "alice", p)
			if err != nil || tok != "tok-cached-1" {
				t.Fatalf("cached read: tok=%q err=%v", tok, err)
			}
		}
		if store.reads != 1 {
			t.Fatalf("cached reads hit storage: reads=%d, want 1", store.reads)
		}

		// EvictCachedAccessToken (e.g. upstream 401) forces a fresh storage read.
		b.EvictCachedAccessToken("t", "alice", p.ID)
		tok, err = b.AccessToken(ctx, "t", "alice", p)
		if err != nil || tok != "tok-cached-1" || store.reads != 2 {
			t.Fatalf("post-evict read: tok=%q err=%v reads=%d", tok, err, store.reads)
		}

		// Profile change immediately misses cache.
		p2 := p
		p2.ClientID = "client-2"
		tok, err = b.AccessToken(ctx, "t", "alice", p2)
		if err != nil || tok != "tok-cached-1" || store.reads != 3 {
			t.Fatalf("profile-change read: tok=%q err=%v reads=%d", tok, err, store.reads)
		}

		// TTL expiry forces a fresh storage read.
		<-time.After(31 * time.Second)
		tok, err = b.AccessToken(ctx, "t", "alice", p)
		if err != nil || tok != "tok-cached-1" || store.reads != 4 {
			t.Fatalf("post-TTL read: tok=%q err=%v reads=%d", tok, err, store.reads)
		}

		// Local revoke immediately invalidates the cache.
		if err := b.Revoke(ctx, "t", "alice", p); err != nil {
			t.Fatal(err)
		}
		if got, err := b.AccessToken(ctx, "t", "alice", p); got != "" || !errors.Is(err, ErrDelegatedOAuthRequired) {
			t.Fatalf("post-revoke read returned tok=%q err=%v, want ErrDelegatedOAuthRequired", got, err)
		}
	})
}
