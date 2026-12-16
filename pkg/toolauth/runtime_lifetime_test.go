package toolauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type deadlineVault struct {
	*MemorySessionVault
	deadlines []time.Time
}

func (v *deadlineVault) SealUntil(ctx context.Context, binding string, secret SessionSecrets, deadline time.Time) (string, error) {
	v.deadlines = append(v.deadlines, deadline)
	return v.Seal(ctx, binding, secret)
}

func TestToolOAuthSecretDeadlines(t *testing.T) {
	f := newRuntimeFixture(t)
	vault := &deadlineVault{MemorySessionVault: f.vault}
	f.runtime.vault = vault
	f.runtime.authorizationTTL, f.runtime.sessionTTL = 2*time.Minute, 4*time.Hour
	ctx := context.Background()
	challenge, in := f.start(t)
	f.now = f.now.Add(time.Minute)
	session, err := f.runtime.Complete(ctx, f.key, in)
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(40 * time.Second)
	if _, err := f.runtime.AccessToken(ctx, f.key, session.GrantID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(vault.deadlines, []time.Time{challenge.ExpiresAt, session.ExpiresAt, session.ExpiresAt}) {
		t.Fatalf("verifier, grant and rotated grant deadlines = %v", vault.deadlines)
	}
	if len(f.vault.values) != 1 {
		t.Fatal("verifier or previous token survived rotation")
	}
	f.now = session.ExpiresAt
	if _, err := f.runtime.AccessToken(ctx, f.key, session.GrantID); err == nil || f.calls.Load() != 2 {
		t.Fatal("provider buffer extended local access")
	}
}

func TestToolOAuthVerifierCleanup(t *testing.T) {
	for _, scenario := range []string{"expired", "superseded", "exchange failed", "retry cleanup"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			f := newRuntimeFixture(t)
			live := f.authorize(t)
			challenge, in := f.start(t)
			cleanup := &runtimeCleanupVault{MemorySessionVault: f.vault}
			f.runtime.vault = cleanup
			switch scenario {
			case "expired":
				f.now = challenge.ExpiresAt
			case "superseded":
				live = f.authorize(t)
			default:
				f.tokenHandler = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }
				cleanup.fail.Store(scenario == "retry cleanup")
			}
			if _, err := f.runtime.Complete(ctx, f.key, in); err == nil {
				t.Fatal("failed flow accepted")
			}
			if cleanup.fail.Swap(false) {
				if len(f.vault.values) != 2 {
					t.Fatal("fault injection missed verifier cleanup")
				}
				calls := f.calls.Load()
				if _, err := f.runtime.Complete(ctx, f.key, in); err == nil || f.calls.Load() != calls {
					t.Fatal("cleanup retried a consumed exchange")
				}
			}
			rec, err := f.store.Get(ctx, f.key.Owner.TenantID, "tool-oauth-flow", in.FlowID)
			var flow authorizationRecord
			if err != nil || json.Unmarshal(rec.Spec, &flow) != nil || flow.SecretRef != "" || len(f.vault.values) != 1 {
				t.Fatal("verifier or its cleanup reference leaked")
			}
			if _, err := f.runtime.AccessToken(ctx, f.key, live.GrantID); err != nil {
				t.Fatal("failed replacement destroyed the current grant", err)
			}
		})
	}
}

// Simulate a successful commit followed by a conflicting retry and a failed
// readback. The caller must return uncertainty without deleting the live token.
type ambiguousGrantStore struct {
	resources.Store
	denyRead bool
}

func (s *ambiguousGrantStore) Put(ctx context.Context, in resources.Record, expected uint64) (resources.Record, error) {
	rec, err := s.Store.Put(ctx, in, expected)
	var saved sessionRecord
	if err == nil && in.Kind == "tool-oauth-session" && json.Unmarshal(in.Spec, &saved) == nil && saved.Status == "active" {
		s.denyRead = true
		return resources.Record{}, resources.ErrConflict
	}
	return rec, err
}

func (s *ambiguousGrantStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if kind == "tool-oauth-session" && s.denyRead {
		s.denyRead = false
		return resources.Record{}, errors.New("readback unavailable")
	}
	return s.Store.Get(ctx, tenant, kind, id)
}

func TestToolOAuthAmbiguousGrantWrite(t *testing.T) {
	ctx := context.Background()
	f := newRuntimeFixture(t)
	f.runtime.store = &ambiguousGrantStore{Store: f.store}
	_, in := f.start(t)
	if _, err := f.runtime.Complete(ctx, f.key, in); err == nil {
		t.Fatal("unverified write acknowledged")
	}
	if token, err := f.runtime.AccessToken(ctx, f.key, in.FlowID); err != nil || token != "access-1" || len(f.vault.values) != 1 {
		t.Fatal("unverified write lost the current grant or retained a verifier")
	}
	f.now = f.now.Add(40 * time.Second)
	if _, err := f.runtime.AccessToken(ctx, f.key, in.FlowID); err == nil {
		t.Fatal("unverified rotation acknowledged")
	}
	if token, err := f.runtime.AccessToken(ctx, f.key, in.FlowID); err != nil || token != "access-2" || f.calls.Load() != 2 {
		t.Fatal("unverified rotation lost the current grant or repeated the exchange")
	}
}
