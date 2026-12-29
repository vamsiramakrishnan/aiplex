package api

import (
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/accounting"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// A rollout that changes the quota policy interrupts no call: until the handover is
// over, a replica with the old policy and the old bindings is ready, admits and
// dispatches. What it has learned about a binding still counts.
func TestReplicaServesDuringAHandover(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	store := quotaplex.NewMemoryStore()
	old, err := NewQuotaHost(t.Context(), quotaHostTestConfig(now), store, clock, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	next := quotaHostTestConfig(now)
	next.Tenants[0].Policy.Revision++
	next.Tenants[0].ExpectedDigest = old.tenants["tenant"].policy.Reference().Digest
	next.Bindings[0].Region = "europe-west1" // new bindings, too
	current, err := NewQuotaHost(t.Context(), next, store, clock, nil, nil, WithQuotaPolicyHandover(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	now = now.Add(9 * time.Minute)
	r, in := quotaHostTestInvocation(quotaHostTestIdentity(t, now, nil), "during", "{}")
	lease, err := old.Prepare(r.Context(), r, in)
	if err != nil {
		t.Fatal("refused during the handover", err)
	}
	if err := lease.BeforeDispatch(r.Context()); err != nil {
		t.Fatal("not dispatched during the handover", err)
	}
	if old.Ready(t.Context()) != nil || current.Ready(t.Context()) != nil {
		t.Error("both replicas have to be ready during the handover")
	}
	binding := old.bindings[quotaBindingCoordinate{tenant: "tenant", plane: "llmplex", resource: "surface", operation: "models.generateContent", model: "model-v1"}]
	if err := old.quarantineBinding(t.Context(), binding, binding.ModelVersion, accounting.RequireFallback); err != nil {
		t.Fatal(err)
	}
	if fallback, err := old.bindingFallback(t.Context(), "tenant", binding.ID); err != nil || !fallback {
		t.Errorf("the old replica forgot that the binding needs the full provider limits: %v %v", fallback, err)
	}

	now = now.Add(time.Minute)
	if old.Ready(t.Context()) == nil {
		t.Error("the old replica is ready after the handover")
	}
	r, in = quotaHostTestInvocation(quotaHostTestIdentity(t, now, nil), "after", "{}")
	if _, err := old.Prepare(r.Context(), r, in); quotaHostTestStatus(t, err, 503).Code != "QUOTA_CONFIGURATION_INACTIVE" {
		t.Error("admitted after the handover", err)
	}
	if current.Ready(t.Context()) != nil {
		t.Error("the new replica is not ready")
	}
	if _, err := NewQuotaHost(t.Context(), next, store, clock, nil, nil, WithQuotaPolicyHandover(2*time.Hour)); err == nil {
		t.Error("a handover of two hours was accepted")
	}
}
