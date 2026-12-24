package apiserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/accounting"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

type scriptedPage struct {
	report quotaplex.RecoveryReport
	err    error
}

// scriptedRecovery answers each operation with the pages of its script, and with an
// empty list after the last one.
type scriptedRecovery struct {
	script map[string][]scriptedPage
	audits []scriptedAudit
	// after holds the position from which each page was asked for.
	after   map[string][]string
	audited int
}

type scriptedAudit struct {
	audit quotaplex.AttemptAudit
	err   error
}

func (s *scriptedRecovery) next(operation string, page quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error) {
	if s.after == nil {
		s.after = map[string][]string{}
	}
	s.after[operation] = append(s.after[operation], page.AfterID)
	pages := s.script[operation]
	if len(pages) == 0 {
		return quotaplex.RecoveryReport{Done: true, NextAfterID: page.AfterID}, nil
	}
	s.script[operation] = pages[1:]
	return pages[0].report, pages[0].err
}

func (s *scriptedRecovery) RunOnce(_ context.Context, page quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error) {
	return s.next("usage", page)
}
func (s *scriptedRecovery) RecoverAttempts(_ context.Context, page quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error) {
	return s.next("attempts", page)
}
func (s *scriptedRecovery) ReconcileLoans(_ context.Context, page quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error) {
	return s.next("loans", page)
}
func (s *scriptedRecovery) ReconcileOrganizationAllocations(_ context.Context, page quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error) {
	return s.next("organization allocations", page)
}
func (s *scriptedRecovery) AuditAttempts(context.Context, string) (quotaplex.AttemptAudit, error) {
	s.audited++
	if len(s.audits) == 0 {
		return quotaplex.AttemptAudit{Complete: true}, nil
	}
	next := s.audits[0]
	s.audits = s.audits[1:]
	return next.audit, next.err
}

// attempts sets the pages that the next scans of the attempts return.
func (s *scriptedRecovery) attempts(pages ...scriptedPage) {
	s.script = map[string][]scriptedPage{"attempts": pages}
}

func scriptedRuntime(fake *scriptedRecovery, clock *time.Time) *quotaRuntime {
	return &quotaRuntime{warnAfter: time.Hour, clock: func() time.Time { return *clock }, workers: []quotaWorker{{tenant: "tenant", recovery: fake}}}
}

func TestBacklogIsWorkedOffInOnePass(t *testing.T) {
	now := time.Date(2026, 11, 9, 14, 0, 0, 0, time.UTC)
	fake := &scriptedRecovery{script: map[string][]scriptedPage{}}
	want := []string{""}
	for i := range 5 * quotaIdlePages {
		id := fmt.Sprintf("event-%03d", i)
		fake.script["usage"] = append(fake.script["usage"], scriptedPage{report: quotaplex.RecoveryReport{Scanned: 100, Settled: 1, NextAfterID: id, Backlog: &quotaplex.EvidenceBacklog{AsOf: now}}})
		want = append(want, id)
	}
	m := scriptedRuntime(fake, &now)
	m.pass(t.Context())
	if !slices.Equal(fake.after["usage"], want) {
		t.Fatalf("one pass read %d pages, want %d: %v", len(fake.after["usage"]), len(want), fake.after["usage"])
	}
	m.pass(t.Context())
	if last := fake.after["usage"][len(want):]; !slices.Equal(last, []string{""}) {
		t.Fatal("a new scan starts at the beginning", last)
	}
}

// A long list on which nothing can be done yet must not take all the time.
func TestLongListIsReadOverSeveralPasses(t *testing.T) {
	now := time.Date(2026, 11, 9, 14, 0, 0, 0, time.UTC)
	old := now.Add(-2 * time.Hour)
	fake := &scriptedRecovery{}
	var pages []scriptedPage
	for i := range 2*quotaIdlePages + 1 {
		pages = append(pages, scriptedPage{report: quotaplex.RecoveryReport{Scanned: 100, Pending: 100, NextAfterID: fmt.Sprint("attempt-", i), Done: i == 2*quotaIdlePages, Unknown: unknownSummary(now, 100, &old)}})
	}
	fake.attempts(pages...)
	m := scriptedRuntime(fake, &now)
	for pass := 1; pass <= 2; pass++ {
		m.pass(t.Context())
		if read := len(fake.after["attempts"]); read != pass*quotaIdlePages {
			t.Fatalf("pass %d has read %d pages", pass, read)
		}
		if _, ok := m.unknownMetrics(); ok {
			t.Fatal("a part of a scan was published")
		}
	}
	if fake.after["attempts"][quotaIdlePages] != fmt.Sprint("attempt-", quotaIdlePages-1) {
		t.Fatal("the second pass did not go on where the first one stopped", fake.after)
	}
	m.pass(t.Context())
	if s, ok := m.unknownMetrics(); !ok || s.Attempts != int64(100*len(pages)) {
		t.Fatal(s, ok)
	}
	if len(fake.after["loans"]) != 3 {
		t.Fatal("a long list held up the other operations", fake.after)
	}
}

// Of a page that ran out of time, the part that was handled counts. A page that
// could not be read is read again. In both cases nothing is counted twice.
func TestInterruptedPageGoesOnWhereItStopped(t *testing.T) {
	logs := captureLog(t)
	now := time.Date(2026, 11, 9, 14, 0, 0, 0, time.UTC)
	backlog := &quotaplex.EvidenceBacklog{AsOf: now, Events: 1, OldestAcceptedAt: &now}
	fake := &scriptedRecovery{script: map[string][]scriptedPage{
		"usage": {
			{report: quotaplex.RecoveryReport{Scanned: 1, NextAfterID: "a", Backlog: backlog}, err: context.DeadlineExceeded},
			{err: errors.New("password=hunter2 rejected")},
			{report: quotaplex.RecoveryReport{Scanned: 1, NextAfterID: "b", Done: true, Backlog: backlog}},
		},
	}}
	m := scriptedRuntime(fake, &now)
	m.pass(t.Context())
	if logs.Len() != 0 {
		t.Fatalf("running out of time with a long list is normal: %s", logs)
	}
	m.pass(t.Context())
	if line := logs.String(); strings.Count(line, "quota recovery pass failed") != 1 || !strings.Contains(line, `"operation":"usage"`) || !strings.Contains(line, `"category":"store_error"`) || strings.Contains(line, "hunter2") {
		t.Fatalf("%s", line)
	}
	if health, _ := m.healthMetrics(); health.Backlog != nil {
		t.Fatal("an incomplete scan was published", health.Backlog)
	}
	m.pass(t.Context())
	if !slices.Equal(fake.after["usage"], []string{"", "a", "a"}) {
		t.Fatal(fake.after["usage"])
	}
	if health, _ := m.healthMetrics(); health.Backlog == nil || health.Backlog.Events != 2 {
		t.Fatalf("%+v", health.Backlog)
	}
}

func TestFirstAuditGetsMoreThanAPagePerPass(t *testing.T) {
	logs := captureLog(t)
	now := time.Date(2026, 11, 9, 14, 0, 0, 0, time.UTC)
	due := scriptedAudit{audit: quotaplex.AttemptAudit{Due: true}}
	fake := &scriptedRecovery{audits: []scriptedAudit{due, due, {audit: quotaplex.AttemptAudit{Complete: true}}}}
	noted := func() (started, complete int) {
		return strings.Count(logs.String(), "attempt audit has started"), strings.Count(logs.String(), "attempt audit is complete")
	}
	unaudited := unknownSummary(now, 1, nil)
	unaudited.Unaudited = true
	fake.attempts(scriptedPage{report: quotaplex.RecoveryReport{Scanned: 1, Done: true, Unknown: unaudited}}, scriptedPage{report: quotaplex.RecoveryReport{Done: true, Unknown: unknownSummary(now, 0, nil)}})
	m := scriptedRuntime(fake, &now)
	m.pass(t.Context())
	if started, complete := noted(); fake.audited != 3 || started != 1 || complete != 1 {
		t.Fatal("audited pages", fake.audited, logs)
	}
	if _, ok := m.unknownMetrics(); ok {
		t.Fatal("figures that may miss attempts were published")
	}
	fake.audits = []scriptedAudit{{audit: quotaplex.AttemptAudit{Complete: true, Due: true}}, due}
	m.pass(t.Context())
	if fake.audited != 4 {
		t.Fatal("a later round is not urgent, but took pages", fake.audited-3)
	}
	if s, ok := m.unknownMetrics(); !ok || s.Attempts != 0 {
		t.Fatal(s, ok)
	}
	fake.audits = []scriptedAudit{{err: errors.New("store unavailable")}}
	m.pass(t.Context())
	if fake.audited != 5 || strings.Count(logs.String(), `"operation":"attempt audit"`) != 1 {
		t.Fatal(fake.audited, logs)
	}
	if len(fake.after["usage"]) != 3 {
		t.Fatal("a failed audit held up the recovery")
	}
	if started, complete := noted(); started != 1 || complete != 1 {
		t.Fatal("the daily rounds are no news", logs)
	}
}

func TestLateBookingsAreReported(t *testing.T) {
	logs := captureLog(t)
	now := time.Date(2026, 11, 9, 14, 0, 0, 0, time.UTC)
	accepted := now
	fake := &scriptedRecovery{}
	m := scriptedRuntime(fake, &now)
	scan := func(events int, failing map[string]int) {
		backlog := &quotaplex.EvidenceBacklog{AsOf: now, Events: events, Failing: failing}
		if events > 0 {
			backlog.OldestAcceptedAt = &accepted
		}
		fake.script = map[string][]scriptedPage{"usage": {{report: quotaplex.RecoveryReport{Done: true, Backlog: backlog}}}}
		m.pass(t.Context())
	}
	codes := func() []string {
		t.Helper()
		warnings, err := m.Diagnostics(t.Context(), "tenant")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, w := range warnings {
			out = append(out, w.Code)
		}
		return out
	}
	if health, _ := m.healthMetrics(); health.Backlog != nil {
		t.Fatal("a backlog that nobody has looked at is not zero", health.Backlog)
	}
	now = accepted.Add(quotaBacklogWarnAfter)
	scan(7, nil)
	if logs.Len() != 0 || len(codes()) != 0 {
		t.Fatalf("events that have just arrived are not late: %s %v", logs, codes())
	}
	if health, _ := m.healthMetrics(); health.Backlog == nil || health.Backlog.Events != 7 || !health.Backlog.OldestAgeKnown || health.Backlog.OldestAge != time.Minute {
		t.Fatalf("%+v", health.Backlog)
	}
	for i := range 4 { // over eleven minutes
		now = accepted.Add(time.Duration(i+1) * 220 * time.Second)
		scan(100+i, nil)
	}
	if n := strings.Count(logs.String(), "waits to be booked"); n != 2 || !strings.Contains(logs.String(), `"oldest_age":"3m40s"`) {
		t.Fatalf("%d warnings in eleven minutes: %s", n, logs)
	}
	if got := codes(); !slices.Equal(got, []string{"QUOTA_SETTLEMENT_BACKLOG"}) {
		t.Fatal(got)
	}
	scan(3, map[string]int{"records_busy": 2, "price_unavailable": 1})
	if got := codes(); !slices.Equal(got, []string{"QUOTA_SETTLEMENT_BACKLOG", "QUOTA_RECOVERY_PENDING_FAILURES"}) {
		t.Fatal(got)
	}
	if health, _ := m.healthMetrics(); health.PendingRecoveryFailures != 3 {
		t.Fatal(health.PendingRecoveryFailures)
	}
	scan(0, nil)
	if health, _ := m.healthMetrics(); len(codes()) != 0 || health.PendingRecoveryFailures != 0 || health.Backlog == nil || health.Backlog.Events != 0 {
		t.Fatalf("%v %+v", codes(), health)
	}
}

// sharedQuotaRegistry gives several servers one quota store, as a database does.
type sharedQuotaRegistry struct {
	registry.Store
	quota quotaplex.Store
}

func (s sharedQuotaRegistry) QuotaStore() quotaplex.Store { return s.quota }

// refusingStore refuses changes in one namespace.
type refusingStore struct {
	quotaplex.Store
	namespace string
}

func (s *refusingStore) Update(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	if tenant == s.namespace {
		return errors.New("read-only")
	}
	return s.Store.Update(ctx, tenant, fn)
}

func quotaReplicaRuntime(t *testing.T, store quotaplex.Store, file string) *quotaRuntime {
	t.Helper()
	cfg := config.Config{DevelopmentMode: true, QuotaFile: file, EnabledModules: []string{"mcplex", "quotaplex"}}
	runtime, err := configureQuota(t.Context(), &cfg, sharedQuotaRegistry{registry.NewMemoryStore(), store}, api.NewConnectedHandler(nil, nil, nil, nil, true))
	if err != nil {
		t.Fatal(err)
	}
	return runtime
}

// manualRecovery writes a quota configuration whose recovery only runs when a test
// calls pass.
func manualRecovery(t *testing.T) (now time.Time, file string) {
	t.Helper()
	now = time.Now().UTC()
	spec := quotaStartupSpec(now)
	spec.RecoveryInterval = "1h"
	return now, quotaStartupFile(t, spec)
}

// dispatchCall lets a server admit and claim a call, and returns its lease.
func dispatchCall(t *testing.T, server *quotaRuntime, id string, now time.Time) *accounting.Lease {
	t.Helper()
	lease, err := accounting.Admit(t.Context(), accounting.Config{
		Engine: server.host.Engines()["tenant"], Demand: schedulingDemand(now, id), Unreported: server.host.Unreported(),
		Policy:     accounting.UsagePolicy{Plane: "mcplex", Mode: accounting.RequestCount, Meters: map[string]string{"requests": "requests"}},
		Authorize:  func(context.Context, quotaplex.Demand) error { return nil },
		Quarantine: func(context.Context, string, string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = lease.BeforeDispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	return lease
}

// The whole way from a call to the report: a server dispatches calls and stops, and
// another one finds the call that it left behind.
func TestCallOfAStoppedServerBecomesUnknown(t *testing.T) {
	logs := captureLog(t)
	now, file := manualRecovery(t)
	store := quotaplex.NewMemoryStore()
	server, observer := quotaReplicaRuntime(t, store, file), quotaReplicaRuntime(t, store, file)
	requireState := func(id, state, reason string) {
		t.Helper()
		observer.pass(t.Context())
		info, err := observer.host.Engines()["tenant"].GetAttempt(t.Context(), "tenant", id)
		if err != nil || info.Decision.State != state || info.UnknownReason != reason {
			t.Fatalf("%s is %s (%s) %v, want %s (%s)", id, info.Decision.State, info.UnknownReason, err, state, reason)
		}
	}
	if err := server.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, server, "first", now)
	requireState("first", "dispatching", "")
	if err := server.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireState("first", "unknown", "replica_lost")
	if s, ok := observer.unknownMetrics(); !ok || s.Attempts != 1 {
		t.Fatal(s, ok)
	}
	if !strings.Contains(logs.String(), "nobody can report the outcome") {
		t.Fatalf("a lost call goes unnoticed: %s", logs)
	}

	// A module that starts again is registered again.
	if err := server.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, server, "second", now)
	requireState("second", "dispatching", "")
	if err := server.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}

	refusing := quotaReplicaRuntime(t, &refusingStore{Store: store, namespace: "__replicas__"}, file)
	if err := refusing.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "register quota replica") {
		t.Fatal("a server whose calls would be taken for lost has started", err)
	}
}

// outageStore can be out of reach, like a database during a failover.
type outageStore struct {
	quotaplex.Store
	away atomic.Bool
}

func (s *outageStore) Update(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	if s.away.Load() {
		return errors.New("connection refused")
	}
	return s.Store.Update(ctx, tenant, fn)
}

func (s *outageStore) View(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	if s.away.Load() {
		return errors.New("connection refused")
	}
	return s.Store.View(ctx, tenant, fn)
}

// Calls that end while the database is away are booked when it is back, at the
// latest when the server stops.
func TestCallsThatEndDuringAnOutageAreBooked(t *testing.T) {
	logs := captureLog(t)
	now, file := manualRecovery(t)
	store := &outageStore{Store: quotaplex.NewMemoryStore()}
	server := quotaReplicaRuntime(t, store, file)
	endDuringOutage := func(id string) {
		t.Helper()
		lease := dispatchCall(t, server, id, now)
		store.away.Store(true)
		if err := lease.Finish(t.Context(), execution.Result{StatusCode: 200, ResponseComplete: true}); err == nil {
			t.Fatal("the end of a call was stored without a store")
		}
	}
	requireState := func(id, state string) {
		t.Helper()
		info, err := server.host.Engines()["tenant"].GetAttempt(t.Context(), "tenant", id)
		if err != nil || info.Decision.State != state {
			t.Fatalf("%s is %s %v, want %s", id, info.Decision.State, err, state)
		}
	}
	lines := func(message string) int { return strings.Count(logs.String(), message) }

	endDuringOutage("first")
	server.pass(t.Context())
	server.pass(t.Context())
	if n := lines("the quota store does not take it"); n != 1 || !strings.Contains(logs.String(), `"calls":1`) {
		t.Fatalf("%d warnings in two passes: %s", n, logs)
	}
	store.away.Store(false)
	server.pass(t.Context())
	requireState("first", "settled")
	if lines("the quota store has now taken") != 1 {
		t.Fatalf("nobody learns that it is over: %s", logs)
	}

	if err := server.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	endDuringOutage("second")
	store.away.Store(false)
	if err := server.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireState("second", "settled")

	if err := server.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	endDuringOutage("third")
	if err := server.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if lines("is lost") != 1 {
		t.Fatalf("a server forgets a call without a word: %s", logs)
	}
	server.running, server.cancel, server.done = true, func() {}, make(chan struct{}) // a loop that never comes back from the store
	expired, cancel := context.WithCancel(t.Context())
	cancel()
	if err := server.Stop(expired); err == nil || lines("is lost") != 2 {
		t.Fatalf("%v; a server that gives up on its loop forgets a call without a word: %s", err, logs)
	}
	store.away.Store(false)
	requireState("third", "dispatching")
}
