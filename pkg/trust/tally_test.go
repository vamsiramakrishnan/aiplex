package trust

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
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
		Status: status, ErrorClass: class, HTTPStatus: map[string]int{"invalid_request": 400, "share_denied": 403}[class],
		Source: usageledger.SourceManaged, Requests: 1, Cost: usageledger.UnknownCost(),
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

// lockedOn220 evaluates the version as a replica of 2.2.0 does, and stores its lock. For
// judgements and refusals that replica does not go by the time: it subtracts what an
// operator had seen, which it finds in the record of the version itself.
func (u *used) lockedOn220() bool {
	u.Helper()
	ctx := u.Context()
	all, own, _, err := u.loadEvaluateState(ctx, u.target, &Summary{})
	if err != nil {
		u.Fatal(err)
	}
	if all != nil && all.Active || own != nil && own.Active {
		return true
	}
	var seen QuarantineRecord
	var cleared time.Time
	if own != nil && own.ClearedAt != nil {
		seen, cleared = *own, *own.ClearedAt
	}
	records, _, err := u.scanResourceRecords(ctx, "t1", u.target.Plane, "helper")
	if err != nil {
		u.Fatal(err)
	}
	inARow, broken, refused, last := 0, false, map[string]bool{}, map[string]usageledger.Feedback{}
	for _, r := range records { // the latest first
		switch {
		case r.Status == usageledger.StatusDenied:
			refused[r.PrincipalID], broken = true, true
			continue
		case r.HTTPStatus >= 400 && r.HTTPStatus < 500:
			continue
		case r.Status == usageledger.StatusOK || !r.StartedAt.After(cleared):
			broken = true
		case !broken:
			inARow++
		}
		history, err := u.judgements.History(ctx, "t1", r.ID, usageledger.MaxFeedbackHistory)
		if err != nil {
			u.Fatal(err)
		}
		for _, f := range slices.Backward(history) {
			if !f.CreatedAt.Before(last[f.By].CreatedAt) {
				last[f.By] = f
			}
		}
	}
	negative := int64(0)
	for _, f := range last {
		if f.Score < 0 {
			negative++
		}
	}
	switch {
	case inARow >= 5:
		u.lock220(fmt.Sprintf("auto_quarantine: %d consecutive errors", inARow))
	case negative-seen.ClearedNegativePrincipals >= 3:
		u.lock220(fmt.Sprintf("auto_quarantine: %d negative feedback principals", negative))
	case int64(len(refused))-seen.ClearedPolicyDenials >= 5:
		u.lock220(fmt.Sprintf("auto_quarantine: %d policy denials", len(refused)))
	default:
		return false
	}
	return true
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

// A clear ends the quarantines of what it names: one version, or all of them.
func TestClearEndsWhatItNames(t *testing.T) {
	versions := []string{testDigestA, "sha256:" + strings.Repeat("b", 64)}
	names := func(decision, digest string) bool { return decision == "" || decision == digest }
	for _, closed := range append(versions, "") {
		for _, cleared := range append(versions, "") {
			u := newUsed(t)
			_, err := u.Quarantine(t.Context(), operator, u.target.Plane, "helper", closed, "under review")
			if err == nil {
				_, err = u.ClearQuarantine(t.Context(), operator, u.target.Plane, "helper", cleared, "reviewed", versions...)
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, version := range versions {
				u.target.TargetDigest = version
				if got := u.trust().Quarantined; got != (names(closed, version) && !names(cleared, closed)) {
					t.Errorf("quarantine of %q, clear of %q: version %s is quarantined: %v", closed, cleared, version, got)
				}
			}
		}
	}
}

// busyStore lets something else happen before each of its reads and writes.
type busyStore struct {
	resources.Store
	before func()
}

func (s busyStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	s.before()
	return s.Store.Get(ctx, tenant, kind, id)
}

func (s busyStore) Put(ctx context.Context, rec resources.Record, revision uint64) (resources.Record, error) {
	s.before()
	return s.Store.Put(ctx, rec, revision)
}

// interrupted is the service for a call in which something else happens before the read or
// write with this number.
func (u *used) interrupted(step int, happens func()) *Service {
	return NewService(u.ledger, busyStore{u.stored, func() {
		if step == 0 {
			u.now = u.now.Add(time.Second)
			happens()
		}
		step--
	}}, WithFeedbackStore(u.judgements), WithClock(func() time.Time { return u.now }))
}

// Of two operators who decide about an agent at the same moment, the one who quarantines it
// prevails, unless the one who clears it had seen that quarantine.
func TestQuarantineDuringAClear(t *testing.T) {
	quarantine := func(s *Service, digest, reason string) QuarantineRecord {
		q, err := s.Quarantine(t.Context(), operator, usageledger.PlaneA2A, "helper", digest, reason)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	clear := func(s *Service) (QuarantineRecord, error) {
		versions := []string{testDigestA, "sha256:" + strings.Repeat("b", 64), testDigestA} // The last has the content of the first.
		return s.ClearQuarantine(t.Context(), operator, usageledger.PlaneA2A, "helper", "", "reviewed", versions...)
	}
	for _, digest := range []string{testDigestA, ""} {
		for step, during := 0, true; during; step++ {
			u := newUsed(t)
			quarantine(u.Service, digest, "first")
			var second QuarantineRecord
			var wasOpen bool
			during = false
			cleared, err := clear(u.interrupted(step, func() {
				during, wasOpen = true, !u.trust().Quarantined
				second = quarantine(u.Service, digest, "second")
			}))
			sum := u.trust()
			switch {
			case errors.Is(err, ErrQuarantineChanged) && strings.HasSuffix(err.Error(), ": second") && sum.QuarantineReason == "second": // The clear gives way and says why.
			case err == nil && wasOpen && sum.QuarantineReason == "second": // The clear was done with this record.
			case err == nil && !wasOpen && !sum.Quarantined && !second.UpdatedAt.After(cleared.UpdatedAt): // The clear has seen it.
			default:
				t.Errorf("quarantine of %q at %v, step %d of a clear at %v: %v, %+v", digest, second.UpdatedAt, step, cleared.UpdatedAt, err, sum)
			}
		}
	}
	for step := range 2 {
		u := newUsed(t)
		quarantine(u.interrupted(step, func() {
			if _, err := clear(u.Service); err != nil {
				t.Fatal(err)
			}
		}), testDigestA, "under review")
		if !u.trust().Quarantined {
			t.Errorf("a clear at step %d of a quarantine opened the version", step)
		}
	}
	u := newUsed(t)
	crowded := NewService(u.ledger, busyStore{u.stored, func() { quarantine(u.Service, testDigestA, "one more") }})
	if _, err := crowded.Quarantine(t.Context(), operator, usageledger.PlaneA2A, "helper", testDigestA, "never stored"); !errors.Is(err, resources.ErrConflict) {
		t.Errorf("a quarantine that could not be stored: %v", err)
	}
}

// Whatever happened to an agent, and in whichever order, one decision of an operator opens
// it until three more people judge it, also on a replica of 2.2.0 beside this one. What
// 2.2.0 locks for errors is open here.
func TestOneDecisionOpensAnAgent(t *testing.T) {
	quarantine := func(digest string) func(*used) {
		return func(u *used) {
			if _, err := u.Quarantine(t.Context(), operator, u.target.Plane, "helper", digest, "under review"); err != nil {
				t.Fatal(err)
			}
		}
	}
	down := func(u *used) { u.byAll(1, usageledger.StatusError, "timeout") }
	events := []struct {
		name  string
		event func(*used)
	}{
		{"quarantine", quarantine(testDigestA)},
		{"quarantine of all versions", quarantine("")},
		{"five errors", down},
		{"three judgements", (*used).rejected},
		{"three judgements of failures of AIPlex, and later ones of own mistakes", func(u *used) {
			for _, who := range []string{"d", "e", "f"} {
				u.call(who, usageledger.StatusError, "invocation_failed")
				u.judge(who, -1)
				u.call(who, usageledger.StatusError, "invalid_request")
				u.judge(who, 1)
			}
		}},
		{"five callers refused", func(u *used) {
			for i := range 5 {
				u.call(fmt.Sprint("stranger-", i), usageledger.StatusDenied, "share_denied")
			}
		}},
	}
	n := len(events)
	for order := range n * n * n {
		u := newUsed(t)
		var story []string
		happens := func(what string, event func(*used)) (there, here bool) {
			event(u)
			story = append(story, what)
			return u.lockedOn220(), u.trust().Quarantined
		}
		expect := func(want bool, what string, event func(*used)) {
			t.Helper()
			if there, here := happens(what, event); there != want || here != want {
				t.Errorf("%q: locked by 2.2.0 %v, by this version %v", story, there, here)
			}
		}
		clear := func(digest string) func(*used) {
			return func(u *used) {
				if _, err := u.ClearQuarantine(t.Context(), operator, u.target.Plane, "helper", digest, "reviewed", testDigestA); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, i := range []int{order / n / n, order / n % n, order % n} {
			happens(events[i].name, events[i].event)
		}
		expect(false, "clear of all versions", clear(""))
		for i, who := range []string{"x", "y", "z"} {
			expect(i == 2, "judgement of "+who, func(u *used) {
				u.call(who, usageledger.StatusOK, "")
				u.judge(who, -1)
			})
		}
		expect(false, "clear", clear(testDigestA))
		if there, here := happens("five errors", down); !there || here {
			t.Errorf("%q: locked by 2.2.0 %v, by this version %v", story, there, here)
		}
	}
}
