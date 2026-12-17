package api

import (
	"strconv"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// Replay one held, budgeted request through the real host and memory store.
// A fixed attempt avoids measuring ledger growth. Additional ineligible accounts
// should not make preparing the same admission depend on the full policy size.
func BenchmarkQuotaHostPrepareReplay(b *testing.B) {
	for _, count := range []int{2, 64} {
		b.Run(strconv.Itoa(count)+"Accounts", func(b *testing.B) {
			now := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
			config := quotaHostTestConfig(now)
			policy := &config.Tenants[0].Policy
			for i := len(policy.Accounts); i < count; i++ {
				policy.Accounts = append(policy.Accounts, quotaplex.Account{
					ID:       "group-" + strconv.Itoa(i),
					Eligible: []quotaplex.Eligibility{{SubjectRole: "principal", SubjectID: "other"}},
				})
			}
			host, err := NewQuotaHost(b.Context(), config, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
			if err != nil {
				b.Fatal(err)
			}
			tree, err := budgets.NewTree([]budgets.Budget{reqBudget("team", "", "Team", "100", "engineering")})
			if err != nil {
				b.Fatal(err)
			}
			host.SetBudgets(&staticBudgets{tree: tree})
			r, in := quotaHostTestInvocation(quotaHostTestIdentity(b, now, nil), "retry", "{}")
			lease, err := host.Prepare(r.Context(), r, in)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := host.Prepare(r.Context(), r, in); err != nil {
					b.Fatal(err)
				}
			}
			if err := lease.Abort(r.Context()); err != nil {
				b.Fatal(err)
			}
		})
	}
}

func TestQuotaHostAdmissionSnapshotIsolation(t *testing.T) {
	now := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	store := quotaplex.NewMemoryStore()
	config := quotaHostTestConfig(now)
	config.Tenants[0].Policy.Concurrency[0].Match = quotaplex.Match{AccessPointID: "ide", CallerKind: CallerUser}
	host, err := NewQuotaHost(t.Context(), config, store, clock, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Neither constructor inputs nor the policy supplied to administrative
	// renderers may alter the controls used by an active host.
	rendered, ok := host.tenantPolicy("tenant")
	if !ok {
		t.Fatal("missing policy")
	}
	for _, policy := range []quotaplex.Policy{config.Tenants[0].Policy, rendered} {
		delete(policy.Meters, "requests")
		policy.Concurrency[0].Match.AccessPointID = "other"
	}

	// Automatic skill bindings need the original request meter. QoS must
	// still require an exact match on the original access point.
	r, in := quotaHostTestInvocation(quotaHostTestIdentity(t, now, nil), "held", "{}")
	in.Plane, in.OperationID, in.Model = "skillsplex", "skills/bundle", ""
	in.Target = quotaplex.Target{Provider: "aiplex-skills"}
	other := r.WithContext(withAccessPointCall(r.Context(), &accessPointCall{ID: "other", CallerKind: CallerUser, QoS: true}))
	if _, err := host.Prepare(other.Context(), other, in); quotaHostTestStatus(t, err, 503).Code != "QUOTA_ACCESS_POINT_UNCOVERED" {
		t.Fatal("mutation changed access point coverage", err)
	}
	r = r.WithContext(withAccessPointCall(r.Context(), &accessPointCall{ID: "ide", CallerKind: CallerUser, QoS: true}))
	held, err := host.Prepare(r.Context(), r, in)
	if err != nil {
		t.Fatal(err)
	}

	// Metadata is immutable, but activation must fence even a held lease.
	next := quotaHostTestConfig(now)
	next.Tenants[0].Policy.Concurrency[0].Match = quotaplex.Match{AccessPointID: "ide", CallerKind: CallerUser}
	next.Tenants[0].Policy.Revision++
	next.Tenants[0].ExpectedDigest = host.tenants["tenant"].policy.Reference().Digest
	if _, err := NewQuotaHost(t.Context(), next, store, clock, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := held.BeforeDispatch(r.Context()); err == nil {
		t.Fatal("stale host dispatched after policy activation")
	}
	if err := held.Abort(r.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Prepare(r.Context(), r, in); quotaHostTestStatus(t, err, 503).Code != "QUOTA_CONFIGURATION_INACTIVE" {
		t.Fatal("stale host admitted after policy activation", err)
	}
}
