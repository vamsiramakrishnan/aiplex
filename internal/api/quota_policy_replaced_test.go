package api

import (
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// A rollout with a new policy revision fences the replicas that still run the old
// one. Their callers learn that the call was not sent and when to try again, also
// if it had been admitted already. A quarantined binding is no matter of time.
func TestReplacedPolicyAsksForARetry(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	store := quotaplex.NewMemoryStore()
	old, err := NewQuotaHost(t.Context(), quotaHostTestConfig(now), store, clock, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, in := quotaHostTestInvocation(quotaHostTestIdentity(t, now, nil), "admitted", "{}")
	admitted, err := old.Prepare(r.Context(), r, in)
	if err != nil {
		t.Fatal(err)
	}

	next := quotaHostTestConfig(now)
	next.Tenants[0].Policy.Revision++
	next.Tenants[0].ExpectedDigest = old.tenants["tenant"].policy.Reference().Digest
	current, err := NewQuotaHost(t.Context(), next, store, clock, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	late, lateIn := quotaHostTestInvocation(quotaHostTestIdentity(t, now, nil), "late", "{}")
	_, refused := old.Prepare(late.Context(), late, lateIn)
	for name, err := range map[string]error{"new call": refused, "admitted call": admitted.BeforeDispatch(r.Context())} {
		status := quotaHostTestStatus(t, err, 503)
		if status.Code != "QUOTA_CONFIGURATION_INACTIVE" || status.RetryAfter != 5*time.Second || !strings.Contains(status.Message, "not sent") {
			t.Errorf("%s: %+v", name, status)
		}
	}
	if err := admitted.Abort(r.Context()); err != nil {
		t.Fatal(err)
	}

	binding := next.Bindings[0]
	if err := current.quarantineBinding(t.Context(), binding, binding.ModelVersion, "model_version_mismatch"); err != nil {
		t.Fatal(err)
	}
	_, err = current.Prepare(late.Context(), late, lateIn)
	if status := quotaHostTestStatus(t, err, 503); status.Code != "QUOTA_CONFIGURATION_INACTIVE" || status.RetryAfter != 0 {
		t.Errorf("quarantined binding: %+v", status)
	}
}
