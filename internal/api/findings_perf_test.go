package api

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/accounting"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type countingResourceStore struct {
	resources.Store
	fpStore   resources.KindFingerprinter
	gets      atomic.Int64
	lists     atomic.Int64
	fpQueries atomic.Int64
}

func (c *countingResourceStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	c.gets.Add(1)
	return c.Store.Get(ctx, tenant, kind, id)
}

func (c *countingResourceStore) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	c.lists.Add(1)
	return c.Store.List(ctx, tenant, kind)
}

func (c *countingResourceStore) KindFingerprints(ctx context.Context, tenant string) (map[string]string, error) {
	c.fpQueries.Add(1)
	return c.fpStore.KindFingerprints(ctx, tenant)
}

type countingQuotaStore struct {
	quotaplex.Store
	views   atomic.Int64
	updates atomic.Int64
}

func (c *countingQuotaStore) View(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	c.views.Add(1)
	return c.Store.View(ctx, tenant, fn)
}

func (c *countingQuotaStore) Update(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	c.updates.Add(1)
	return c.Store.Update(ctx, tenant, fn)
}

func TestKindFingerprintCacheAvoidsRepeatedListAndInvalidatesImmediately(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "perf.db")
	st, err := sqlstore.Open(t.Context(), sqlstore.DialectSQLite, dbPath)
	if err != nil {
		t.Fatalf("open sqlstore: %v", err)
	}
	defer func() { _ = st.Close() }()

	res := st.ModuleResources()
	fp, ok := res.(resources.KindFingerprinter)
	if !ok {
		t.Fatal("sqlstore ResourceStore must implement resources.KindFingerprinter")
	}
	counted := &countingResourceStore{Store: res, fpStore: fp}
	h := &ConnectedHandler{Store: counted}

	apRaw1, err := json.Marshal(accesspolicy.Policy{
		ID:     "ap-allow",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{{
			ID:       "r1",
			Effect:   accesspolicy.EffectDeny,
			Subjects: accesspolicy.SubjectSpec{Any: true},
			Targets:  accesspolicy.TargetSpec{Models: []string{"blocked-model"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	hpRaw, err := json.Marshal(hooks.Policy{
		ID:        "hp-1",
		Scope:     hooks.Scope{Kind: hooks.ScopeTenant},
		Planes:    []string{hooks.PlaneModels},
		Streaming: hooks.StreamingBuffer,
		Hooks: []hooks.Hook{{
			ID:     "h1",
			Type:   hooks.TypeRedact,
			Phases: []string{hooks.PhaseResponse},
			Redact: &hooks.RedactConfig{Rules: []hooks.RedactRule{{ID: "aws", Builtin: "aws_access_key_id", Action: hooks.ActionDeny}}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed one access policy and one hook policy.
	if _, err := res.Put(t.Context(), resources.Record{
		TenantID: "tenant",
		Kind:     AccessPolicyKind,
		ID:       "ap-allow",
		Spec:     apRaw1,
	}, 0); err != nil {
		t.Fatalf("put access policy: %v", err)
	}
	if _, err := res.Put(t.Context(), resources.Record{
		TenantID: "tenant",
		Kind:     hooks.Kind,
		ID:       "hp-1",
		Spec:     hpRaw,
	}, 0); err != nil {
		t.Fatalf("put hook policy: %v", err)
	}

	// First request loads both policies once and shares ONE KindFingerprints query.
	ctx1 := withRequestKindFingerprints(t.Context(), counted, "tenant")
	if _, err := h.accessPolicySnapshot(ctx1, "tenant"); err != nil {
		t.Fatalf("accessPolicySnapshot 1: %v", err)
	}
	if _, err := h.hookPolicies(ctx1, "tenant"); err != nil {
		t.Fatalf("hookPolicies 1: %v", err)
	}
	if _, err := h.ModelPrices(ctx1, "tenant"); err != nil {
		t.Fatalf("ModelPrices 1: %v", err)
	}
	if counted.lists.Load() != 3 || counted.fpQueries.Load() != 1 {
		t.Fatalf("first request: want lists=3 fpQueries=1, got lists=%d fpQueries=%d", counted.lists.Load(), counted.fpQueries.Load())
	}

	// Second request hits every cache: ZERO Store.List calls, ONE KindFingerprints query.
	ctx2 := withRequestKindFingerprints(t.Context(), counted, "tenant")
	if _, err := h.accessPolicySnapshot(ctx2, "tenant"); err != nil {
		t.Fatalf("accessPolicySnapshot 2: %v", err)
	}
	if _, err := h.hookPolicies(ctx2, "tenant"); err != nil {
		t.Fatalf("hookPolicies 2: %v", err)
	}
	if prices, err := h.ModelPrices(ctx2, "tenant"); err != nil || len(prices) != 0 {
		t.Fatalf("ModelPrices 2: %d %v", len(prices), err)
	}
	if counted.lists.Load() != 3 || counted.fpQueries.Load() != 2 {
		t.Fatalf("second request: want lists=3 fpQueries=2, got lists=%d fpQueries=%d", counted.lists.Load(), counted.fpQueries.Load())
	}

	// Direct DB write invalidates access policy immediately without stale window,
	// while hook policy stays cached!
	apRaw2, err := json.Marshal(accesspolicy.Policy{
		ID:     "ap-allow",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Mode:   accesspolicy.ModeAudit,
		Rules: []accesspolicy.Rule{{
			ID:       "r1",
			Effect:   accesspolicy.EffectDeny,
			Subjects: accesspolicy.SubjectSpec{Any: true},
			Targets:  accesspolicy.TargetSpec{Models: []string{"blocked-model"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.Put(t.Context(), resources.Record{
		TenantID: "tenant",
		Kind:     AccessPolicyKind,
		ID:       "ap-allow",
		Spec:     apRaw2,
	}, 1); err != nil {
		t.Fatalf("update access policy: %v", err)
	}
	ctx3 := withRequestKindFingerprints(t.Context(), counted, "tenant")
	snap3, err := h.accessPolicySnapshot(ctx3, "tenant")
	if err != nil {
		t.Fatalf("accessPolicySnapshot 3: %v", err)
	}
	if len(snap3.compiled) != 1 || snap3.compiled[0].Policy.Mode != accesspolicy.ModeAudit {
		t.Fatalf("expected updated mode=audit immediately, got %+v", snap3.compiled)
	}
	if _, err := h.hookPolicies(ctx3, "tenant"); err != nil {
		t.Fatalf("hookPolicies 3: %v", err)
	}
	if counted.lists.Load() != 4 || counted.fpQueries.Load() != 3 {
		t.Fatalf("third request after mutation: want lists=4 fpQueries=3, got lists=%d fpQueries=%d", counted.lists.Load(), counted.fpQueries.Load())
	}

	// The first price of a tenant that had none applies to the next request.
	putModelPrice(t, res, `{"id":"p","model_id":"m","currency":"USD","scale":6,"meters":{"input_tokens":{"numerator":1,"denominator":1}}}`)
	ctx4 := withRequestKindFingerprints(t.Context(), counted, "tenant")
	if prices, err := h.ModelPrices(ctx4, "tenant"); err != nil || len(prices) != 1 {
		t.Fatalf("ModelPrices 4: %d %v", len(prices), err)
	}
}

func TestBindingFallbackUsesSingleReadTransaction(t *testing.T) {
	f := newAPFixture(t)
	base := withAPQuota(t, f, nil)
	qs := &countingQuotaStore{Store: quotaplex.NewMemoryStore()}
	policy := base.tenants["tenant"].policy.Policy()
	binding := QuotaBinding{
		ID: "b1", TenantID: "tenant", Plane: "llmplex", ResourceID: "surf", OperationID: "models.generateContent",
		Provider: "google", Profile: quotaProfileRequests, Meters: map[string]string{"requests": "requests"},
	}
	host, err := NewQuotaHost(t.Context(), QuotaHostConfig{
		Tenants:  []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{binding},
	}, qs, base.clock, nil, nil)
	if err != nil {
		t.Fatalf("NewQuotaHost: %v", err)
	}
	beforeViews := qs.views.Load()
	fb, err := host.bindingFallback(t.Context(), "tenant", "b1")
	if err != nil || fb {
		t.Fatalf("bindingFallback: fb=%v err=%v", fb, err)
	}
	if got := qs.views.Load() - beforeViews; got != 1 {
		t.Fatalf("expected bindingFallback to use 1 View transaction (combining Ready + config + quarantine), got %d", got)
	}
}

func TestClassifyQuotaUnavailableError(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{context.Canceled, "context_canceled"},
		{context.DeadlineExceeded, "deadline_exceeded"},
		{errors.New("ERROR: could not serialize access due to concurrent update (SQLSTATE 40001)"), "serialization_conflict"},
		{errors.New("database is locked (SQLITE_BUSY)"), "serialization_conflict"},
		{errors.New("FATAL: sorry, too many clients already"), "pool_timeout"},
		{errors.New("quota binding generation is quarantined"), "not_ready"},
		{errors.New("unexpected disk failure"), "store_error"},
	}
	for _, tc := range cases {
		if got := accounting.ClassifyQuotaUnavailableError(tc.err); got != tc.want {
			t.Errorf("ClassifyQuotaUnavailableError(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
