package trust

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// used is an agent whose calls and judgements a test writes one by one.
type used struct {
	*testing.T
	*Service
	target     Target
	ledger     *usageledger.MemoryStore
	judgements *usageledger.MemoryFeedbackStore
	stored     *resources.MemoryStore
	now        time.Time
	last       string
}

func newUsed(t *testing.T) *used {
	u := &used{
		T: t, judgements: usageledger.NewMemoryFeedbackStore(0), stored: resources.NewMemoryStore(),
		now:    time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC),
		target: Target{TenantID: "t1", Plane: usageledger.PlaneA2A, ResourceID: "helper", TargetDigest: testDigestA, Owner: sharing.Owner{PrincipalID: "owner"}},
	}
	clock := func() time.Time { return u.now }
	u.ledger = usageledger.NewMemoryStore(usageledger.WithClock(clock))
	u.Service = NewService(u.ledger, u.stored, WithFeedbackStore(u.judgements), WithClock(clock))
	return u
}

// call records a call. Its class says why it failed, and is empty if it did not.
func (u *used) call(who, status, class string) {
	u.Helper()
	u.now = u.now.Add(time.Second)
	u.last = fmt.Sprintf("ul_%d", u.now.UnixNano())
	if err := u.ledger.Append(u.Context(), usageledger.Record{
		ID: u.last, TenantID: u.target.TenantID, StartedAt: u.now, FinishedAt: u.now, Plane: u.target.Plane, Operation: "query",
		ResourceID: u.target.ResourceID, ResourceDigest: u.target.TargetDigest, PrincipalID: who, CallerKind: sharing.CallerUser,
		Status: status, ErrorClass: class, Source: usageledger.SourceManaged, Requests: 1, Cost: usageledger.UnknownCost(),
	}); err != nil {
		u.Fatal(err)
	}
}

func (u *used) judge(who string, score float64) {
	u.Helper()
	if err := u.judgements.Append(u.Context(), usageledger.Feedback{ID: "fb_" + who + u.last, TenantID: "t1", RecordID: u.last, By: who, CreatedAt: u.now, Score: score}); err != nil {
		u.Fatal(err)
	}
}

// byAll records so many calls of each of five people.
func (u *used) byAll(calls int, status, class string) {
	u.Helper()
	for i := range 5 * calls {
		u.call(fmt.Sprintf("peer-%d", i%5), status, class)
	}
}

func (u *used) trust() Summary {
	u.Helper()
	sum, err := u.Evaluate(u.Context(), u.target)
	if err != nil {
		u.Fatal(err)
	}
	return sum
}

// One person can call an agent in a way that makes it fail, be refused, and judge every
// call negatively. That does not change what the agent is worth to others, neither after
// it has earned its tier nor before.
func TestOnePersonDoesNotDecideTheTier(t *testing.T) {
	spoil := func(u *used) {
		for range 10 { // days
			for range 8 {
				u.call("mallory", usageledger.StatusError, "timeout")
				u.judge("mallory", -1)
				u.call("mallory", usageledger.StatusDenied, "share_denied")
				u.call("mallory", usageledger.StatusError, "invalid_request")
			}
			u.now = u.now.Add(24 * time.Hour)
		}
	}
	clean := newUsed(t)
	clean.byAll(5, usageledger.StatusOK, "")
	want := clean.trust()
	if want.Tier != TierTrusted {
		t.Fatalf("%+v", want)
	}
	for name, order := range map[string][]func(*used){
		"afterwards": {func(u *used) { u.byAll(5, usageledger.StatusOK, "") }, spoil},
		"before":     {spoil, func(u *used) { u.byAll(5, usageledger.StatusOK, "") }},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUsed(t)
			for _, part := range order {
				part(u)
			}
			got := u.trust()
			if got.Quarantined || got.Tier != want.Tier || *got.WilsonLowerBound != *want.WilsonLowerBound || *got.TrustScore != *want.TrustScore {
				t.Errorf("%s %+v", got.QuarantineReason, got)
			}
			if got.Errors != 80 || got.Denied != 80 || got.NegativeFeedbackPrincipals != 1 {
				t.Errorf("the figures hide it: %+v", got)
			}
		})
	}
}

// Nor does one person lift an agent to a tier by calls that fail, however far it is.
func TestFailuresOfOnePersonEarnNothing(t *testing.T) {
	for people := range 6 {
		for calls := range 6 {
			clean, spoilt := newUsed(t), newUsed(t)
			for day := range 3 {
				for i := range people * calls {
					who := fmt.Sprintf("peer-%d", i%people)
					clean.call(who, usageledger.StatusOK, "")
					spoilt.call(who, usageledger.StatusOK, "")
				}
				for range 5 {
					spoilt.call("mallory", usageledger.StatusError, "timeout")
				}
				want, got := clean.trust(), spoilt.trust()
				if got.Tier != want.Tier || got.DistinctNonOwnerPrincipals != want.DistinctNonOwnerPrincipals ||
					want.TrustScore != nil && *got.TrustScore != *want.TrustScore {
					t.Errorf("%d people, %d calls, day %d:\nwithout %+v\nwith    %+v", people, calls, day, want, got)
				}
				clean.now, spoilt.now = clean.now.Add(24*time.Hour), spoilt.now.Add(24*time.Hour)
			}
		}
	}
}

// An agent that is down for everybody is not locked, and those who need its tier to
// call it still can when it works again.
func TestTierOutlastsAnOutage(t *testing.T) {
	u := newUsed(t)
	u.byAll(5, usageledger.StatusOK, "")
	u.now = u.now.Add(24 * time.Hour)
	u.byAll(20, usageledger.StatusError, "upstream_error")
	if got := u.trust(); got.Quarantined || got.Tier != TierTrusted || got.ConsecutiveErrors != 100 {
		t.Fatalf("during the outage: %+v", got)
	}
	u.call("peer-0", usageledger.StatusOK, "")
	if got := u.trust(); got.Tier != TierTrusted || got.ConsecutiveErrors != 0 || got.Errors != 100 {
		t.Fatalf("after it: %+v", got)
	}
}

// What fails for several people does not earn a tier.
func TestUnreliableVersionEarnsNoTier(t *testing.T) {
	u := newUsed(t)
	for range 10 { // days
		u.byAll(2, usageledger.StatusError, "upstream_error")
		u.byAll(1, usageledger.StatusOK, "")
		u.now = u.now.Add(24 * time.Hour)
	}
	if got := u.trust(); got.Quarantined || got.Tier != TierUnverified || got.Errors != 100 {
		t.Fatalf("%+v", got)
	}
}

var operator = sharing.Caller{TenantID: "t1", PrincipalID: "ops", IsAdmin: true}

// rejected records a negative judgement of each of three people, who lock a version.
func (u *used) rejected() {
	u.Helper()
	for _, who := range []string{"a", "b", "c"} {
		u.call(who, usageledger.StatusOK, "")
		u.judge(who, -1)
	}
}

// lock220 stores an automatic quarantine as 2.2.0 does, which replaces what an operator
// has decided.
func (u *used) lock220(reason string) {
	u.Helper()
	u.now = u.now.Add(time.Second)
	id := RecordKey(u.target.Plane, "helper", testDigestA)
	spec, err := json.Marshal(QuarantineRecord{Plane: u.target.Plane, ResourceID: "helper", Digest: testDigestA, Active: true, Auto: true, Reason: reason, UpdatedAt: u.now})
	if err != nil {
		u.Fatal(err)
	}
	before, _ := u.stored.Get(u.Context(), "t1", KindTrustQuarantine, id)
	if _, err := u.stored.Put(u.Context(), resources.Record{TenantID: "t1", Kind: KindTrustQuarantine, ID: id, Spec: spec}, before.Revision); err != nil {
		u.Fatal(err)
	}
}

// 2.2.0 locked an agent for errors in a row and for refused callers, and stored that.
func TestAutomaticQuarantinesOf220(t *testing.T) {
	for reason, holds := range map[string]bool{
		"auto_quarantine: 5 consecutive errors":                                    false,
		"auto_quarantine: 6 consecutive errors since operator clear":               false,
		"auto_quarantine: 5 policy denials":                                        false,
		"auto_quarantine: 5 new policy denials since operator clear":               false,
		"auto_quarantine: 3 negative feedback principals":                          true,
		"auto_quarantine: 3 new negative feedback principals since operator clear": true,
	} {
		u := newUsed(t)
		u.lock220(reason)
		if got := u.trust(); got.Quarantined != holds {
			t.Errorf("%s: %+v", reason, got)
		}

		// An operator can clear any of them, so that it does not hold on a replica of
		// 2.2.0 either. There the callers refused so far must not lock the agent again.
		for i := range 7 {
			u.call(fmt.Sprintf("stranger-%d", i), usageledger.StatusDenied, "share_denied")
		}
		cleared, err := u.ClearQuarantine(t.Context(), operator, u.target.Plane, "helper", testDigestA, "works again")
		if err != nil || cleared.Active || cleared.ClearedPolicyDenials < 7 {
			t.Errorf("%s: %+v, %v", reason, cleared, err)
		}
		// New feedback of three people replaces what is stored.
		u.rejected()
		if got := u.trust(); !got.Quarantined {
			t.Errorf("%s: %+v", reason, got)
		}
	}
}

// Whatever happened to an agent, and in whichever order, one decision of an operator opens
// it, and only what people say afterwards locks it again. That is so too when 2.2.0 has
// replaced the decision.
func TestOneDecisionOpensAnAgent(t *testing.T) {
	quarantine := func(digest string) func(*used) {
		return func(u *used) {
			if _, err := u.Quarantine(t.Context(), operator, u.target.Plane, "helper", digest, "under review"); err != nil {
				t.Fatal(err)
			}
		}
	}
	clear := func(u *used, digest string) {
		if _, err := u.ClearQuarantine(t.Context(), operator, u.target.Plane, "helper", digest, "reviewed"); err != nil {
			t.Fatal(err)
		}
	}
	errors220 := func(u *used) { u.lock220("auto_quarantine: 5 consecutive errors") }
	events := [4]func(*used){(*used).rejected, quarantine(testDigestA), quarantine(""), errors220}
	for order := range 64 {
		u := newUsed(t)
		for _, event := range []int{order / 16, order / 4 % 4, order % 4} {
			events[event](u)
			u.trust()
		}
		clear(u, "")
		if got := u.trust(); got.Quarantined {
			t.Errorf("order %d: closed after a decision about all versions: %+v", order, got)
		}
		u.rejected()
		if got := u.trust(); !got.Quarantined {
			t.Errorf("order %d: open after new judgements: %+v", order, got)
		}
		clear(u, testDigestA)
		errors220(u)
		if got := u.trust(); got.Quarantined {
			t.Errorf("order %d: closed after 2.2.0 has replaced the decision: %+v", order, got)
		}
	}
}
