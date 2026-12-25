package accounting

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// FuzzCallEndings ends calls in every way a call can end, on two replicas that are
// killed and cut off from their database. Only the provider knows what it has served.
// After every step the budget must agree with it: a call is booked with what it used,
// or its whole reservation is held, or it is booked with an estimate that says so. An
// estimate is only for what no running replica knows. Once the replicas run without a
// fault, no call stays open.
func FuzzCallEndings(f *testing.F) {
	for seed := range uint64(60) {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		fleet := newFleet(t, seed)
		for range 40 {
			fleet.step()
			fleet.check()
		}
		fleet.finish()
	})
}

const callBound = 20 // reserved for each call

type fleet struct {
	t       *testing.T
	rng     *rand.Rand
	now     time.Time
	policy  *quotaplex.CompiledPolicy
	db      quotaplex.Store
	books   *quotaplex.Engine // reads the database whatever the replicas can reach
	members []*member
	booted  int
	calls   []*fleetCall
	budget  string
	trail   []string
}

// member is one process of the API.
type member struct {
	name       string
	store      *awayStore
	engine     *quotaplex.Engine
	replica    *quotaplex.Replica
	worker     *quotaplex.Recovery
	unreported *Unreported
}

type fleetCall struct {
	id     string
	member *member
	lease  *Lease // nil once the call has ended for its replica
	served int64  // what the provider did for it
	known  bool   // its replica runs and knows exactly what the provider did
}

// ending is one way in which a call can end.
type ending struct {
	name string
	// known tells whether the replica then knows what the provider did, and none that
	// it did nothing.
	known, none bool
	end         func(ctx context.Context, l *Lease, served int64)
}

func reportedWork(work int64, final bool) execution.Observation {
	return execution.Observation{Source: "upstream", Counters: map[string]int64{"native_work": work}, Cumulative: true, Terminal: final}
}

var endings = []ending{
	{name: "final usage", known: true, end: func(ctx context.Context, l *Lease, served int64) {
		err := l.Observe(ctx, reportedWork(served, true))
		_ = l.Finish(ctx, execution.Result{StatusCode: 200, ResponseComplete: true, Err: err})
	}},
	{name: "final usage, repeated", known: true, end: func(ctx context.Context, l *Lease, served int64) {
		_ = l.Observe(ctx, reportedWork(served, true))
		_ = l.Observe(ctx, reportedWork(served, true))
		_ = l.Finish(ctx, execution.Result{StatusCode: 200, ResponseComplete: true})
	}},
	{name: "refused by the provider", known: true, none: true, end: func(ctx context.Context, l *Lease, _ int64) {
		_ = l.Finish(ctx, execution.Result{StatusCode: 429, ResponseComplete: true, Rejected: true})
	}},
	{name: "never sent", known: true, none: true, end: func(ctx context.Context, l *Lease, _ int64) {
		_ = l.Finish(ctx, execution.Result{NotSent: true})
	}},
	{name: "complete without usage", end: func(ctx context.Context, l *Lease, _ int64) {
		_ = l.Finish(ctx, execution.Result{StatusCode: 200, ResponseComplete: true, OutputTextBytes: 9})
	}},
	{name: "caller left after a first report", end: func(ctx context.Context, l *Lease, served int64) {
		_ = l.Observe(ctx, reportedWork(served/2, false))
		_ = l.Finish(ctx, execution.Result{StatusCode: 200, CallerGone: true})
	}},
	{name: "caller left", end: func(ctx context.Context, l *Lease, _ int64) {
		_ = l.Finish(ctx, execution.Result{StatusCode: 200, CallerGone: true})
	}},
	{name: "stream broke", end: func(ctx context.Context, l *Lease, _ int64) {
		_ = l.Finish(ctx, execution.Result{StatusCode: 200, Err: errors.New("connection reset")})
	}},
	{name: "no answer in time", end: func(ctx context.Context, l *Lease, _ int64) {
		_ = l.Finish(ctx, execution.Result{Err: context.DeadlineExceeded})
	}},
}

// end lets a running call end. A call that its replica cannot report stays its secret
// until the database is back.
func (f *fleet) end(call *fleetCall, how ending) {
	f.note("%s: %s", call.id, how.name)
	if how.none {
		call.served = 0
	}
	how.end(f.t.Context(), call.lease, call.served)
	call.lease, call.known = nil, how.known
}

func newFleet(t *testing.T, seed uint64) *fleet {
	t.Helper()
	start := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	policy, err := quotaplex.Compile(quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "quota", Revision: 1, EffectiveAt: start.Add(-time.Hour),
		Meters:   map[string]quotaplex.Meter{"work": {ID: "work", Unit: "tokens"}},
		Accounts: []quotaplex.Account{{ID: "team", TenantWide: true}},
		Budgets: []quotaplex.BudgetRule{{
			ID: "work", Scope: quotaplex.Scope{Kind: "account", ID: "team"}, MeterID: "work", Limit: 1_000_000,
			Period: quotaplex.Period{Kind: "fixed", Start: start.Add(-time.Hour), End: start.Add(365 * 24 * time.Hour)},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &fleet{t: t, rng: rand.New(rand.NewPCG(seed, 1)), now: start, policy: policy, db: quotaplex.NewMemoryStore()}
	f.books = f.engine(f.db)
	if err := f.books.Activate(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	f.members = []*member{f.boot(), f.boot()}
	return f
}

func (f *fleet) engine(store quotaplex.Store) *quotaplex.Engine {
	f.t.Helper()
	engine, err := quotaplex.NewEngine(f.policy, store, func() time.Time { return f.now })
	if err != nil {
		f.t.Fatal(err)
	}
	return engine
}

// boot starts a process. It knows only what the database knows.
func (f *fleet) boot() *member {
	f.t.Helper()
	f.booted++
	m := &member{name: fmt.Sprint("pod-", f.booted), store: &awayStore{Store: f.db}, unreported: &Unreported{}}
	m.engine = f.engine(m.store)
	var err error
	if m.replica, err = quotaplex.NewReplica(m.store, m.name); err != nil {
		f.t.Fatal(err)
	}
	if _, err = m.replica.Renew(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
	m.engine.SetReplica(m.replica.ID())
	if m.worker, err = quotaplex.NewRecovery(m.engine, nil); err != nil {
		f.t.Fatal(err)
	}
	m.worker.SetAutoResolution(5*time.Minute, 24*time.Hour, nil)
	return m
}

func (f *fleet) fatalf(format string, args ...any) {
	f.t.Helper()
	f.t.Fatalf("%s\nafter: %s", fmt.Sprintf(format, args...), strings.Join(f.trail, "; "))
}

func (f *fleet) note(format string, args ...any) {
	f.trail = append(f.trail, fmt.Sprintf(format, args...))
}

func (f *fleet) step() {
	at := f.rng.IntN(len(f.members))
	m := f.members[at]
	running := slices.DeleteFunc(slices.Clone(f.calls), func(c *fleetCall) bool { return c.lease == nil })
	switch action := f.rng.IntN(20); {
	case action < 8:
		f.dispatch(m)
	case action < 14 && len(running) > 0:
		f.end(running[f.rng.IntN(len(running))], endings[f.rng.IntN(len(endings))])
	case action == 14:
		f.note("%s loses the database", m.name)
		m.store.away = true
	case action == 15:
		f.note("%s loses the answer to its next write", m.name)
		m.store.leaves = true
	case action == 16:
		f.note("%s is killed", m.name)
		for _, call := range f.calls {
			if call.member == m {
				call.lease, call.known = nil, false
			}
		}
		f.members[at] = f.boot()
	default:
		f.pass(time.Duration(1+f.rng.IntN(30)) * time.Minute)
	}
}

// dispatch admits a call and sends it. The provider starts to work at once.
func (f *fleet) dispatch(m *member) {
	call := &fleetCall{id: fmt.Sprint("call-", len(f.calls)), member: m}
	f.calls = append(f.calls, call)
	ref := contracts.SnapshotRef{ID: "membership", Version: "1"}
	lease, err := Admit(f.t.Context(), Config{
		Engine: m.engine, Unreported: m.unreported,
		Demand: quotaplex.Demand{
			Version:   quotaplex.Version,
			Context:   contracts.RequestContext{Version: contracts.Version, TenantID: "tenant", RequestID: call.id, PrincipalID: "principal", ResourceID: "surface", MembershipSnapshotRef: &ref},
			Principal: quotaplex.Subject{ID: "principal", Kind: "human", Membership: quotaplex.Membership{Ref: ref, TenantID: "tenant", SubjectID: "principal", IssuedAt: f.now.Add(-time.Minute), ExpiresAt: f.now.Add(time.Hour)}},
			AttemptID: call.id, LogicalOperationID: call.id, PayloadDigest: strings.Repeat("a", 64),
			Target: quotaplex.Target{Plane: "llmplex", Provider: "native", ResourceID: "surface", Operation: "invoke", ConfigurationDigest: strings.Repeat("b", 64)},
			Bounds: quotaplex.Vector{"work": callBound},
		},
		Policy: UsagePolicy{
			Profile: "fixture", Plane: "llmplex", Meters: map[string]string{"native_work": "work"}, ZeroOnNotSent: true, ZeroOnRejection: true,
			Partial: func(interim map[string]int64, text int64) (observed, estimated map[string]int64) {
				return interim, map[string]int64{"native_work": 3 + text}
			},
		},
		Authorize:  func(context.Context, quotaplex.Demand) error { return nil },
		Quarantine: func(context.Context, string, string) error { return nil },
	})
	if err == nil {
		m.store.leaves = f.rng.IntN(8) == 0
		err = lease.BeforeDispatch(f.t.Context())
	}
	if err != nil {
		f.note("%s is refused on %s", call.id, m.name)
		return
	}
	call.lease, call.served = lease, f.rng.Int64N(callBound+1)
	f.note("%s on %s uses %d", call.id, m.name, call.served)
}

// pass lets the time go by in which replicas renew their entry, repeat what the
// database did not take and look for calls that nobody will report.
func (f *fleet) pass(d time.Duration) {
	f.note("%s pass", d)
	f.now = f.now.Add(d)
	for _, m := range f.members {
		if m.store.away && f.rng.IntN(3) == 0 {
			f.note("%s has its database back", m.name)
			m.store.away = false
		}
		// Each of them fails while the database is away, and is tried again later.
		_, _ = m.replica.Renew(f.t.Context())
		_, _ = m.unreported.Retry(f.t.Context())
		page := quotaplex.RecoveryPage{TenantID: "tenant", Limit: 256}
		_, _ = m.worker.RunOnce(f.t.Context(), page)
		_, _ = m.worker.RecoverAttempts(f.t.Context(), page)
	}
}

// finish lets the last calls end and the replicas work without a fault.
func (f *fleet) finish() {
	f.t.Helper()
	for _, call := range f.calls {
		if call.lease != nil {
			f.end(call, endings[0])
		}
	}
	for _, m := range f.members {
		m.store.away, m.store.leaves = false, false
	}
	for range 6 {
		f.pass(15 * time.Second)
	}
	f.check()
	if left := f.inState("dispatching"); len(left) != 0 {
		f.fatalf("nobody works on these calls any more: %v", left)
	}
	f.pass(24 * time.Hour)
	f.check()
	if open := f.inState("admitted", "dispatching", "unknown"); len(open) != 0 {
		f.fatalf("calls without an end: %v", open)
	}
}

func (f *fleet) inState(states ...string) (found []string) {
	for _, call := range f.calls {
		info, err := f.books.GetAttempt(f.t.Context(), "tenant", call.id)
		if err == nil && slices.Contains(states, info.Decision.State) {
			found = append(found, call.id+" is "+info.Decision.State)
		}
	}
	return found
}

// check compares the budget with what the provider has served.
func (f *fleet) check() {
	f.t.Helper()
	var held, booked, estimated int64
	for _, call := range f.calls {
		info, err := f.books.GetAttempt(f.t.Context(), "tenant", call.id)
		if errors.Is(err, quotaplex.ErrNotFound) && call.served == 0 {
			continue // refused before anything was stored
		}
		if err != nil {
			f.fatalf("%s: %v", call.id, err)
		}
		f.budget = info.Plan.Budgets[0].Key
		switch state := info.Decision.State; state {
		case "settled":
			used := info.Actual["work"]
			booked += used
			if len(info.UsageBasis) != 0 {
				estimated++
				if call.known {
					f.fatalf("%s is booked with an estimate, but %s knows that the provider served %d", call.id, call.member.name, call.served)
				}
			} else if used != call.served {
				f.fatalf("%s is booked with %d, but the provider served %d", call.id, used, call.served)
			}
		case "aborted", "denied":
			if call.served != 0 {
				f.fatalf("%s is %s, but the provider served %d", call.id, state, call.served)
			}
		default:
			held += callBound
		}
	}
	if f.budget == "" {
		return
	}
	got, err := f.books.BudgetBalance(f.t.Context(), "tenant", f.budget)
	if err != nil || got.Held != held || got.Consumed != booked || got.Estimated != estimated {
		f.fatalf("the budget says held=%d consumed=%d estimated=%d, its calls held=%d consumed=%d estimated=%d (%v)", got.Held, got.Consumed, got.Estimated, held, booked, estimated, err)
	}
}
