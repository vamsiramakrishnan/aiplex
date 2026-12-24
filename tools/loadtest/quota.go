package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// quotaDatabase names the variable with the PostgreSQL URL of the database to
// load. A URL can hold a password, so it is not a flag.
const quotaDatabase = "AIPLEX_LOADTEST_DATABASE_URL"

const (
	quotaTenant = "load"
	// Admission reserves more than the call turns out to use, as it does for
	// tokens.
	quotaReserved, quotaUsed = 1000, 700
	quotaCallTimeout         = 30 * time.Second
	quotaBookingTimeout      = 5 * time.Second
)

// quotaLoad describes calls that all draw from one tenant budget, besides a budget
// of their caller. It uses the quota store the way API replicas do: each has its
// own connections and its own engine. There is no HTTP and no provider, so what it
// measures is the time that the quota store adds to a call.
type quotaLoad struct {
	rate      float64       // calls per second, on average
	duration  time.Duration // for how long calls are started
	call      time.Duration // how long a call takes, on average
	replicas  int
	users     int
	scheduler bool // admit through a fair scheduler
}

func quota(args []string, out io.Writer) error {
	var load quotaLoad
	flags := flag.NewFlagSet("quota", flag.ContinueOnError)
	flags.Float64Var(&load.rate, "rate", 20, "calls started per second, on average")
	flags.DurationVar(&load.duration, "duration", 10*time.Second, "for how long calls are started")
	flags.DurationVar(&load.call, "call", 1500*time.Millisecond, "how long a call takes, on average")
	flags.IntVar(&load.replicas, "replicas", 4, "API replicas, each with its own connection pool")
	flags.IntVar(&load.users, "users", 500, "different callers")
	flags.BoolVar(&load.scheduler, "scheduler", false, "admit the calls through a fair scheduler")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if load.rate <= 0 || load.duration <= 0 || load.call <= 0 || load.replicas < 1 || load.users < 1 {
		return errors.New("rate, duration, call, replicas and users must be positive")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	dsn, drop, err := temporarySchema(ctx, os.Getenv(quotaDatabase))
	if err != nil {
		return err
	}
	defer drop()
	return load.run(ctx, func() (*sqlstore.Store, error) { return sqlstore.Open(ctx, sqlstore.DialectPostgres, dsn) }, out)
}

// temporarySchema keeps the load apart from everything else in the database.
func temporarySchema(ctx context.Context, database string) (dsn string, drop func(), err error) {
	u, err := url.Parse(database)
	if err != nil || u.Host == "" {
		return "", nil, fmt.Errorf("set %s to a PostgreSQL URL (postgres://…)", quotaDatabase)
	}
	db, err := sql.Open("pgx", database)
	if err != nil {
		return "", nil, fmt.Errorf("open the database named by %s", quotaDatabase)
	}
	schema := fmt.Sprintf("aiplex_load_%d", time.Now().UnixNano())
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		_ = db.Close()
		return "", nil, fmt.Errorf("create a schema: %w", err)
	}
	query := u.Query()
	query.Set("search_path", schema)
	// The driver takes a + in the options of a URL literally.
	u.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	return u.String(), func() {
		if _, err := db.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			fmt.Fprintf(os.Stderr, "loadtest: drop schema %s: %v\n", schema, err)
		}
		_ = db.Close()
	}, nil
}

type quotaReplica struct {
	engine    *quotaplex.Engine
	scheduler *quotaplex.AtomicScheduler // nil without scheduled admission
}

func (l quotaLoad) run(ctx context.Context, open func() (*sqlstore.Store, error), out io.Writer) error {
	begin := time.Now().UTC() // replicas have to agree on their configuration
	policy, err := quotaplex.Compile(quotaplex.Policy{
		Version: quotaplex.Version, TenantID: quotaTenant, ID: "load", Revision: 1, EffectiveAt: begin.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"tokens": {ID: "tokens", Unit: "tokens"}},
		Accounts:    []quotaplex.Account{{ID: "default", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "open", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 100_000}},
	})
	if err != nil {
		return err
	}
	replicas := make([]*quotaReplica, l.replicas)
	for i := range replicas {
		store, err := open()
		if err != nil {
			return err
		}
		defer func() { _ = store.Close() }()
		engine, err := quotaplex.NewEngine(policy, store.QuotaStore(), nil)
		if err != nil {
			return err
		}
		if i == 0 {
			if err := engine.Activate(ctx, ""); err != nil {
				return err
			}
		}
		replicas[i] = &quotaReplica{engine: engine}
		if l.scheduler {
			if replicas[i].scheduler, err = loadScheduler(ctx, engine, begin); err != nil {
				return err
			}
		}
	}

	calls := make([]quotaCall, int(l.rate*l.duration.Seconds()))
	random := rand.New(rand.NewSource(1)) // the same calls in every run
	var running sync.WaitGroup
	start := time.NewTimer(0)
	defer start.Stop()
	for i := range calls {
		select {
		case <-ctx.Done():
			running.Wait()
			return ctx.Err()
		case <-start.C:
		}
		takes := time.Duration(random.ExpFloat64() * float64(l.call))
		demand := l.demand(i, fmt.Sprintf("caller-%d", random.Intn(l.users)))
		// Calls start on time even if the store is slow, as callers do not wait for
		// each other.
		running.Go(func() { calls[i] = replicas[i%l.replicas].run(ctx, demand, takes) })
		start.Reset(time.Duration(random.ExpFloat64() / l.rate * float64(time.Second)))
	}
	running.Wait()
	return l.report(ctx, replicas[0].engine, calls, out)
}

func (l quotaLoad) demand(i int, caller string) quotaplex.Demand {
	now := time.Now().UTC()
	membership := contracts.SnapshotRef{ID: "membership", Version: "1"}
	return quotaplex.Demand{
		Version: quotaplex.Version, LogicalOperationID: "operation", AttemptID: fmt.Sprintf("attempt-%d", i),
		Context: contracts.RequestContext{Version: contracts.Version, TenantID: quotaTenant, RequestID: fmt.Sprintf("request-%d", i), PrincipalID: caller, MembershipSnapshotRef: &membership, ResourceID: "model"},
		Principal: quotaplex.Subject{ID: caller, Kind: "human", Membership: quotaplex.Membership{
			Ref: membership, TenantID: quotaTenant, SubjectID: caller, Groups: []quotaplex.GroupRef{{Source: "directory", ID: "engineering"}},
			IssuedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour),
		}},
		PayloadDigest: strings.Repeat("a", 64),
		Target:        quotaplex.Target{ConfigurationDigest: strings.Repeat("c", 64), Plane: "llmplex", Provider: "example", ResourceID: "model", Operation: "generate", BillingAccount: "billing", PoolID: "pool"},
		Bounds:        quotaplex.Vector{"tokens": quotaReserved},
		Budgets:       []quotaplex.BudgetDraw{tenantBudget(), callerBudget(caller)},
	}
}

func tenantBudget() quotaplex.BudgetDraw {
	month := quotaplex.Period{Kind: "calendar", CalendarUnit: "month", TimeZone: "UTC", Anchor: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	return quotaplex.BudgetDraw{ID: "tenant", WindowID: "month", Unit: "tokens", Limit: 1 << 50, Period: month, Thresholds: []int{50, 80, 100}}
}

func callerBudget(caller string) quotaplex.BudgetDraw {
	budget := tenantBudget()
	budget.ID, budget.Partition, budget.ScopeKey = "caller", "per_principal", caller
	return budget
}

// quotaCall is what one call saw of the quota store.
type quotaCall struct {
	refused            string // why the call did not run
	unbooked           bool   // the recovery worker has to book it
	admission, booking time.Duration
}

func (r *quotaReplica) run(ctx context.Context, demand quotaplex.Demand, takes time.Duration) (call quotaCall) {
	ctx, cancel := context.WithTimeout(ctx, quotaCallTimeout+takes)
	defer cancel()
	start := time.Now()
	provider, claim, err := r.admit(ctx, demand)
	if err != nil {
		call.refused = refusal(err)
		return call
	}
	call.admission = time.Since(start)
	select {
	case <-ctx.Done():
	case <-time.After(takes):
	}
	start = time.Now()
	ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), quotaBookingTimeout)
	defer cancel()
	ack, err := provider.CompleteTerminal(ctx, quotaplex.TerminalEvidence{
		Version: quotaplex.Version, ProducerID: "loadtest", ConfigurationDigest: demand.Target.ConfigurationDigest,
		Settlement: quotaplex.Settlement{TenantID: quotaTenant, AttemptID: demand.AttemptID, EventID: "event-" + demand.AttemptID, Claim: claim, Usage: quotaplex.Vector{"tokens": quotaUsed}},
	})
	call.booking, call.unbooked = time.Since(start), err != nil || ack.Status != quotaplex.UsageSettled
	return call
}

// admit does what the API does before it sends a call.
func (r *quotaReplica) admit(ctx context.Context, demand quotaplex.Demand) (*quotaplex.BoundProvider, quotaplex.DispatchClaim, error) {
	admission := r.engine.Admit
	if r.scheduler != nil {
		admission = func(ctx context.Context, demand quotaplex.Demand) (quotaplex.Decision, error) {
			return r.scheduler.Admit(ctx, quotaplex.ScheduledRequest{Demand: demand, FlowID: "flow", Deadline: time.Now().Add(quotaCallTimeout)}, quotaplex.SchedulerPoll)
		}
	}
	provider, err := r.engine.BindWithAdmission(demand, func(context.Context, quotaplex.Demand) error { return nil }, admission)
	if err != nil {
		return nil, quotaplex.DispatchClaim{}, err
	}
	if _, err := provider.Admit(ctx, demand.Context); err != nil {
		return nil, quotaplex.DispatchClaim{}, err
	}
	claim, err := provider.ClaimDispatch(ctx)
	return provider, claim, err
}

func refusal(err error) string {
	var denied *quotaplex.AdmissionDenied
	switch {
	case errors.As(err, &denied):
		return denied.Decision.Reason
	case errors.Is(err, quotaplex.ErrContention):
		return "records busy"
	case errors.Is(err, context.DeadlineExceeded):
		return "too slow"
	default:
		return err.Error()
	}
}

func loadScheduler(ctx context.Context, engine *quotaplex.Engine, begin time.Time) (*quotaplex.AtomicScheduler, error) {
	scheduler, err := quotaplex.NewAtomicScheduler(engine, quotaplex.SchedulerConfig{
		ID:    "pool",
		Queue: quotaplex.QueuePolicy{TenantID: quotaTenant, PoolID: "pool", Generation: 1, MeterID: "tokens", Weights: map[string]uint32{"flow": 1}, Quantum: 100 * quotaReserved, MaxCost: 100 * quotaReserved, MaxEntries: 512, MaxReceipts: 1024, MaxWait: quotaCallTimeout},
		Capacity: quotaplex.CapacityAttestation{
			ID: "capacity", SourceRef: "loadtest", Version: "1", TenantID: quotaTenant, PoolID: "pool", MeterID: "tokens",
			Target: quotaplex.Match{Provider: "example", PoolID: "pool"}, Rate: 1 << 40, Burst: 1 << 40, Interval: time.Second,
			IssuedAt: begin.Add(-time.Hour), ExpiresAt: begin.AddDate(1, 0, 0),
		},
	})
	if err != nil {
		return nil, err
	}
	return scheduler, scheduler.Activate(ctx)
}

// report prints what the calls saw. It fails if the tenant budget does not match
// the calls that ran.
func (l quotaLoad) report(ctx context.Context, engine *quotaplex.Engine, calls []quotaCall, out io.Writer) error {
	refused, ran, unbooked := map[string]int{}, 0, 0
	var admission, booking []time.Duration
	for _, call := range calls {
		if call.refused != "" {
			refused[call.refused]++
			continue
		}
		ran++
		admission, booking = append(admission, call.admission), append(booking, call.booking)
		if call.unbooked {
			unbooked++
		}
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%d calls at %g/s, %d callers, %d replicas, %s per call\n", len(calls), l.rate, l.users, l.replicas, l.call)
	fmt.Fprintf(&text, "ran               %d (%.1f%%)\n", ran, 100*float64(ran)/float64(max(1, len(calls))))
	reasons := make([]string, 0, len(refused))
	for reason := range refused {
		reasons = append(reasons, reason)
	}
	slices.Sort(reasons)
	for _, reason := range reasons {
		fmt.Fprintf(&text, "refused           %d: %s\n", refused[reason], reason)
	}
	fmt.Fprintf(&text, "added before      %s\n", percentiles(admission))
	fmt.Fprintf(&text, "booking after     %s\n", percentiles(booking))
	fmt.Fprintf(&text, "booked by worker  %d\n", unbooked)
	if _, err := io.WriteString(out, text.String()); err != nil {
		return err
	}
	if err := bookWaiting(ctx, engine); err != nil {
		return err
	}
	balance, err := engine.DrawBalance(ctx, quotaTenant, tenantBudget(), time.Now().UTC())
	if err != nil {
		return err
	}
	if want := int64(ran) * quotaUsed; balance.Held != 0 || balance.Consumed != want {
		return fmt.Errorf("the tenant budget has %d tokens held and %d consumed; %d calls ran, so it should be 0 and %d", balance.Held, balance.Consumed, ran, want)
	}
	return nil
}

func percentiles(times []time.Duration) string {
	if len(times) == 0 {
		return "unknown"
	}
	slices.Sort(times)
	at := func(share float64) time.Duration {
		return times[int(share*float64(len(times)-1))].Round(100 * time.Microsecond)
	}
	return fmt.Sprintf("p50 %s  p95 %s  p99 %s", at(.5), at(.95), at(.99))
}

// bookWaiting books what the calls could not book themselves.
func bookWaiting(ctx context.Context, engine *quotaplex.Engine) error {
	recovery, err := quotaplex.NewRecovery(engine, nil)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		var scan quotaplex.RecoveryReport
		for !scan.Done {
			page, err := recovery.RunOnce(ctx, quotaplex.RecoveryPage{TenantID: quotaTenant, AfterID: scan.NextAfterID, Limit: 100})
			if err != nil {
				return fmt.Errorf("book what waits: %w", err)
			}
			scan.Merge(page)
		}
		if scan.Backlog == nil || scan.Backlog.Events == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d calls are still not booked: %w", scan.Backlog.Events, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}
