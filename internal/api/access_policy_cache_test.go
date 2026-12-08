package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type countingPlainStore struct {
	resources.Store
	mu        sync.Mutex
	listCalls int
}

func (s *countingPlainStore) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	if kind == AccessPolicyKind {
		s.mu.Lock()
		s.listCalls++
		s.mu.Unlock()
	}
	return s.Store.List(ctx, tenant, kind)
}

func (s *countingPlainStore) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listCalls
}

type countingVersionedStore struct {
	*countingPlainStore
	vs resources.VersionedStore
}

func (s *countingVersionedStore) KindVersion(tenant, kind string) uint64 {
	return s.vs.KindVersion(tenant, kind)
}

func TestAccessPolicySnapshotCacheHitsAndInvalidation(t *testing.T) {
	ctx := context.Background()
	f := newAPFixture(t)

	claudeOps, err := modelapi.SelectOperations("models.rawPredict", "models.streamRawPredict")
	if err != nil {
		t.Fatal(err)
	}
	putProviderSurface(t, f.store, ModelConnection{
		Surface: modelapi.Surface{
			ID:         "cache-claude",
			Origin:     f.upstream.URL,
			APIVersion: "v1",
			Project:    "project",
			Location:   "global",
			Protocol:   clientplex.Messages,
			Publisher:  "anthropic",
			Models:     []string{"claude-opus-4-6", "claude-sonnet-4-5"},
			Operations: claudeOps,
		},
		IdentityRef: "host",
	})

	source := auth.MembershipSource(apIssuer, "people")
	f.put(AccessPointKind, "cache-ap", AccessPoint{
		ID:          "cache-ap",
		DisplayName: "Cache AP",
		CallerKinds: []string{CallerUser},
		Subjects: AccessPointSubjects{
			Groups: []quotaplex.GroupRef{{Source: source, ID: "interns"}},
		},
		Models: []AccessPointModel{
			{Name: "claude-opus-4-6", SurfaceRef: "cache-claude", NativeModel: "claude-opus-4-6"},
			{Name: "claude-sonnet-4-5", SurfaceRef: "cache-claude", NativeModel: "claude-sonnet-4-5"},
		},
	})

	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:     "cache-deny-opus",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{{
			ID:       "deny-opus",
			Effect:   accesspolicy.EffectDeny,
			Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: source, ID: "interns"}}},
			Targets:  accesspolicy.TargetSpec{Models: []string{"claude-opus-*"}},
			Message:  "opus blocked",
		}},
	})

	// 1. VersionedStore path: second read skips List and reuses compiled pointer.
	baseVS, ok := f.store.(resources.VersionedStore)
	if !ok {
		t.Fatalf("expected *resources.MemoryStore to implement resources.VersionedStore")
	}
	vsWrapper := &countingVersionedStore{
		countingPlainStore: &countingPlainStore{Store: f.store},
		vs:                 baseVS,
	}
	f.h.Store = vsWrapper
	f.h.invalidateAccessPolicyCache("tenant")

	c1, err := f.h.compiledAccessPolicies(ctx, "tenant")
	if err != nil || len(c1) != 1 {
		t.Fatalf("first compiledAccessPolicies failed: len=%d err=%v", len(c1), err)
	}
	if vsWrapper.calls() != 1 {
		t.Fatalf("expected 1 List call on cold cache, got %d", vsWrapper.calls())
	}
	c2, err := f.h.compiledAccessPolicies(ctx, "tenant")
	if err != nil || len(c2) != 1 {
		t.Fatalf("second compiledAccessPolicies failed: len=%d err=%v", len(c2), err)
	}
	if vsWrapper.calls() != 1 {
		t.Fatalf("expected 0 extra List calls on warm VersionedStore cache hit, got %d", vsWrapper.calls())
	}
	if c1[0] != c2[0] {
		t.Fatalf("expected cached compiled pointer reuse across calls")
	}

	// 2. Non-VersionedStore fallback path: Lists to fingerprint, still reuses compiled pointer.
	plainWrapper := &countingPlainStore{Store: f.store}
	f.h.Store = plainWrapper
	f.h.invalidateAccessPolicyCache("tenant")

	p1, err := f.h.compiledAccessPolicies(ctx, "tenant")
	if err != nil || len(p1) != 1 {
		t.Fatalf("plain store first compiledAccessPolicies failed: len=%d err=%v", len(p1), err)
	}
	p2, err := f.h.compiledAccessPolicies(ctx, "tenant")
	if err != nil || len(p2) != 1 {
		t.Fatalf("plain store second compiledAccessPolicies failed: len=%d err=%v", len(p2), err)
	}
	if plainWrapper.calls() != 2 {
		t.Fatalf("expected plain store fingerprint List calls = 2, got %d", plainWrapper.calls())
	}
	if p1[0] != p2[0] {
		t.Fatalf("expected non-versioned fallback to reuse compiled pointer on matching fingerprint")
	}

	// Restore VersionedStore-backed store for HTTP enforcement checks.
	f.h.Store = vsWrapper
	f.h.invalidateAccessPolicyCache("tenant")

	// 3. Direct f.store.Put and Delete invalidate immediately with zero staleness on HTTP traffic.
	f.as(apUser("intern-1", "interns"), "llm:surface:cache-claude:*", "llm:model:claude-opus-4-6", "llm:model:claude-sonnet-4-5")
	opusReq := `{"model":"claude-opus-4-6","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`

	w := f.do(http.MethodPost, "/ap/cache-ap/v1/messages", opusReq, "Content-Type", "application/json")
	if w.Code != http.StatusForbidden {
		t.Fatalf("initial denied opus call got %d, want 403: %s", w.Code, w.Body.String())
	}
	w = f.do(http.MethodPost, "/ap/cache-ap/v1/messages", opusReq, "Content-Type", "application/json")
	if w.Code != http.StatusForbidden {
		t.Fatalf("repeat cached denied opus call got %d, want 403: %s", w.Code, w.Body.String())
	}

	// Direct store update allowing models (bypassing ConnectedHandler.Resources) -> immediately 200.
	rec, err := f.store.Get(ctx, "tenant", AccessPolicyKind, "cache-deny-opus")
	if err != nil {
		t.Fatal(err)
	}
	allowRaw, _ := json.Marshal(accesspolicy.Policy{
		ID:     "cache-deny-opus",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{{
			ID:       "deny-other",
			Effect:   accesspolicy.EffectDeny,
			Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: source, ID: "interns"}}},
			Targets:  accesspolicy.TargetSpec{Models: []string{"other-model"}},
		}},
	})
	recUpdated, err := f.store.Put(ctx, resources.Record{TenantID: "tenant", Kind: AccessPolicyKind, ID: "cache-deny-opus", Spec: allowRaw}, rec.Revision)
	if err != nil {
		t.Fatal(err)
	}
	w = f.do(http.MethodPost, "/ap/cache-ap/v1/messages", opusReq, "Content-Type", "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("after direct store.Put relaxing policy got %d, want 200: %s", w.Code, w.Body.String())
	}

	// Re-apply deny via ConnectedHandler.Resources PUT -> immediately 403.
	denyRaw, _ := json.Marshal(accesspolicy.Policy{
		ID:     "cache-deny-opus",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{{
			ID:       "deny-opus",
			Effect:   accesspolicy.EffectDeny,
			Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: source, ID: "interns"}}},
			Targets:  accesspolicy.TargetSpec{Models: []string{"claude-opus-*"}},
		}},
	})
	f.h.invalidateAccessPolicyCache("tenant") // ensure Resources invalidates next
	recAfterPut, err := f.store.Put(ctx, resources.Record{TenantID: "tenant", Kind: AccessPolicyKind, ID: "cache-deny-opus", Spec: denyRaw}, recUpdated.Revision)
	if err != nil {
		t.Fatal(err)
	}
	w = f.do(http.MethodPost, "/ap/cache-ap/v1/messages", opusReq, "Content-Type", "application/json")
	if w.Code != http.StatusForbidden {
		t.Fatalf("after re-denying opus got %d, want 403: %s", w.Code, w.Body.String())
	}

	// Direct store.Delete -> immediately 200.
	if err := f.store.Delete(ctx, "tenant", AccessPolicyKind, "cache-deny-opus", recAfterPut.Revision); err != nil {
		t.Fatal(err)
	}
	w = f.do(http.MethodPost, "/ap/cache-ap/v1/messages", opusReq, "Content-Type", "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("after direct store.Delete got %d, want 200: %s", w.Code, w.Body.String())
	}

	// 4. Corrupted stored policy evicts cache and fails closed with 503 ACCESS_POLICY_UNAVAILABLE.
	corrupted, err := f.store.Put(ctx, resources.Record{
		TenantID: "tenant",
		Kind:     AccessPolicyKind,
		ID:       "corrupt-cache-policy",
		Spec:     []byte(`{"id":"corrupt-cache-policy","scope":{"kind":"tenant"},"mode":"not-a-mode"}`),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	w = f.do(http.MethodPost, "/ap/cache-ap/v1/messages", opusReq, "Content-Type", "application/json")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(strings.ToLower(w.Body.String()), "access_policy_unavailable") {
		t.Fatalf("corrupted policy expected 503 ACCESS_POLICY_UNAVAILABLE, got %d %s", w.Code, w.Body.String())
	}
	f.h.policyCacheMu.RLock()
	_, stillCached := f.h.policyCache["tenant"]
	f.h.policyCacheMu.RUnlock()
	if stillCached {
		t.Fatalf("expected cache entry evicted on corrupted policy load")
	}

	// Recover once corrupted record is removed.
	if err := f.store.Delete(ctx, "tenant", AccessPolicyKind, "corrupt-cache-policy", corrupted.Revision); err != nil {
		t.Fatal(err)
	}
	w = f.do(http.MethodPost, "/ap/cache-ap/v1/messages", opusReq, "Content-Type", "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("after deleting corrupted policy expected recovery 200, got %d %s", w.Code, w.Body.String())
	}

	// 5. Concurrent reads and mutations under -race.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var rev uint64
		for i := range 20 {
			spec := allowRaw
			if i%2 == 0 {
				spec = denyRaw
			}
			r, putErr := f.store.Put(ctx, resources.Record{TenantID: "tenant", Kind: AccessPolicyKind, ID: "race-pol", Spec: spec}, rev)
			if putErr != nil {
				t.Errorf("concurrent Put: %v", putErr)
				return
			}
			rev = r.Revision
		}
	}()
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				if _, cErr := f.h.compiledAccessPolicies(ctx, "tenant"); cErr != nil {
					t.Errorf("concurrent compiledAccessPolicies: %v", cErr)
					return
				}
			}
		}()
	}
	wg.Wait()
}
