package sqlstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

const quotaTestTenant = "tenant"

func quotaKey(kind, id string) quotaplex.Key { return quotaplex.Key{Kind: kind, ID: id} }

// openPostgresQuota returns the quota stores of replicas that share a database.
func openPostgresQuota(t testing.TB, dsn string, replicas int) []postgresQuota {
	t.Helper()
	stores := make([]postgresQuota, replicas)
	for i, store := range openReplicas(t, DialectPostgres, dsn, replicas) {
		stores[i] = store.QuotaStore().(postgresQuota)
	}
	return stores
}

func readQuota[T any](t testing.TB, store quotaplex.Store, kind, id string) (value T, found bool) {
	t.Helper()
	err := store.View(t.Context(), quotaTestTenant, func(tx quotaplex.Tx) error { return tx.Get(kind, id, &value) })
	if err != nil && !errors.Is(err, quotaplex.ErrNotFound) {
		t.Fatal(err)
	}
	return value, err == nil
}

// addOne changes a counter that every caller shares.
func addOne(tx quotaplex.Tx) error {
	var n int
	if err := tx.Get("counter", "shared", &n); err != nil && !errors.Is(err, quotaplex.ErrNotFound) {
		return err
	}
	return tx.Put("counter", "shared", n+1)
}

var sharedCounter = quotaplex.Footprint{Shared: []quotaplex.Key{quotaKey("counter", "shared")}}

// commitTogether gives the transitions to one transaction: it keeps the lane busy
// until all of them wait behind it. A panic is returned as its caller saw it.
func commitTogether(t *testing.T, store postgresQuota, transitions ...func(quotaplex.Tx) error) []any {
	t.Helper()
	var wg sync.WaitGroup
	busy, release := make(chan struct{}), make(chan struct{})
	wg.Go(func() {
		first := quotaplex.Footprint{Shared: []quotaplex.Key{quotaKey("counter", "gate")}}
		if err := store.UpdateKeys(t.Context(), quotaTestTenant, first, func(quotaplex.Tx) error {
			close(busy)
			<-release
			return nil
		}); err != nil {
			t.Error(err)
		}
	})
	<-busy
	outcomes := make([]any, len(transitions))
	for i, fn := range transitions {
		wg.Go(func() {
			defer func() {
				if value := recover(); value != nil {
					outcomes[i] = value
				}
			}()
			if err := store.UpdateKeys(t.Context(), quotaTestTenant, sharedCounter, fn); err != nil {
				outcomes[i] = err
			}
		})
		// Join one after the other, so that a test knows the order.
		waitForQueue(t, store.lanes, i+1)
	}
	close(release)
	wg.Wait()
	return outcomes
}

func waitForQueue(t *testing.T, lanes *quotaLanes, length int) {
	t.Helper()
	wait.Until(t, 5*time.Second, fmt.Sprintf("%d transitions in the queue", length), func() bool {
		lanes.mu.Lock()
		defer lanes.mu.Unlock()
		return len(lanes.waiting[quotaTestTenant]) == length
	})
}

func TestPostgresQuotaBatchMembersSucceedOrFailAlone(t *testing.T) {
	store := openPostgresQuota(t, postgresTestDSN(t), 1)[0]
	refused := errors.New("refused by the callback")
	member := func(id string, end func() error) func(quotaplex.Tx) error {
		return func(tx quotaplex.Tx) error {
			if err := addOne(tx); err != nil {
				return err
			}
			if err := tx.Create("member", id, id); err != nil {
				return err
			}
			return end()
		}
	}
	outcomes := commitTogether(t, store,
		member("first", func() error { return nil }),
		member("failed", func() error { return refused }),
		member("panicked", func() error { panic("broken callback") }),
		member("last", func() error { return nil }),
	)
	if outcomes[0] != nil || outcomes[1] != refused || outcomes[3] != nil {
		t.Fatalf("outcomes: %v", outcomes)
	}
	if failure, ok := outcomes[2].(*transitionPanic); !ok || failure.value != "broken callback" || !strings.Contains(failure.Error(), "quota_postgres_test.go") {
		t.Fatalf("the panic did not reach its caller with its stack: %v", outcomes[2])
	}
	// The successful members saw each other's change, and nothing of the others.
	if n, _ := readQuota[int](t, store, "counter", "shared"); n != 2 {
		t.Fatalf("counter is %d, want 2", n)
	}
	var members, transactions int
	err := store.db.QueryRowContext(t.Context(), `SELECT count(*), count(DISTINCT xmin::text) FROM quota_records WHERE kind = 'member'`).Scan(&members, &transactions)
	if err != nil || members != 2 || transactions != 1 {
		t.Fatalf("%d members in %d transactions, want 2 in 1: %v", members, transactions, err)
	}
}

func TestPostgresQuotaBatchOutlivesARefusedStatement(t *testing.T) {
	store := openPostgresQuota(t, postgresTestDSN(t), 1)[0]
	if _, err := store.db.ExecContext(t.Context(), `ALTER TABLE quota_records ADD CONSTRAINT no_poison CHECK (kind <> 'poison')`); err != nil {
		t.Fatal(err)
	}
	outcomes := commitTogether(t, store, addOne,
		func(tx quotaplex.Tx) error { return errors.Join(addOne(tx), tx.Create("poison", "id", true)) },
		addOne)
	if outcomes[0] != nil || outcomes[2] != nil {
		t.Fatalf("one member's statement failed the others: %v", outcomes)
	}
	if err, ok := outcomes[1].(error); !ok || !strings.Contains(err.Error(), "no_poison") {
		t.Fatalf("the refused member reported %v", outcomes[1])
	}
	if n, _ := readQuota[int](t, store, "counter", "shared"); n != 2 {
		t.Fatalf("counter is %d, want 2", n)
	}
}

// A full disk refuses every member alike. Trying them one by one would only keep
// the tenant's other callers waiting.
func TestPostgresQuotaBatchFailsOnceWithTheDatabase(t *testing.T) {
	store := openPostgresQuota(t, postgresTestDSN(t), 1)[0]
	// A sequence keeps its count when the transaction is rolled back.
	if _, err := store.db.ExecContext(t.Context(), `
		CREATE SEQUENCE tries;
		CREATE FUNCTION refuse_for_space() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				PERFORM nextval('tries');
				RAISE EXCEPTION 'could not extend file' USING ERRCODE = 'disk_full';
			END $$;
		CREATE TRIGGER no_space BEFORE INSERT ON quota_records FOR EACH STATEMENT EXECUTE FUNCTION refuse_for_space()`); err != nil {
		t.Fatal(err)
	}
	for i, outcome := range commitTogether(t, store, addOne, addOne, addOne) {
		if err, ok := outcome.(error); !ok || !strings.Contains(err.Error(), "could not extend file") {
			t.Errorf("member %d reported %v", i, outcome)
		}
	}
	var tries int
	if err := store.db.QueryRowContext(t.Context(), `SELECT last_value FROM tries`).Scan(&tries); err != nil || tries != 1 {
		t.Fatalf("%d transactions, want the one of the batch; %v", tries, err)
	}
}

func TestPostgresQuotaCallerCanLeaveOnlyWhileItWaits(t *testing.T) {
	store := openPostgresQuota(t, postgresTestDSN(t), 1)[0]
	busy, release := make(chan struct{}), make(chan struct{})
	running, stop := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() {
		first <- store.UpdateKeys(running, quotaTestTenant, sharedCounter, func(tx quotaplex.Tx) error {
			err := addOne(tx)
			close(busy)
			<-release
			return err
		})
	}()
	<-busy
	waiting, leave := context.WithCancel(t.Context())
	second := make(chan error, 1)
	go func() {
		second <- store.UpdateKeys(waiting, quotaTestTenant, sharedCounter, func(quotaplex.Tx) error {
			t.Error("a withdrawn transition ran")
			return nil
		})
	}()
	waitForQueue(t, store.lanes, 1)
	leave()
	if err := <-second; !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting caller got %v", err)
	}
	// The running transition can still commit, so its caller learns the outcome.
	stop()
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("a committed transition reported %v", err)
	}
	if n, _ := readQuota[int](t, store, "counter", "shared"); n != 1 {
		t.Fatalf("counter is %d, want 1", n)
	}
}

func TestPostgresQuotaKeyedTransitionCannotReadRangesOrWriteReferences(t *testing.T) {
	store := openPostgresQuota(t, postgresTestDSN(t), 1)[0]
	if err := store.Update(t.Context(), quotaTestTenant, func(tx quotaplex.Tx) error { return tx.Create("policy", "active", 1) }); err != nil {
		t.Fatal(err)
	}
	footprint := quotaplex.Footprint{Own: []quotaplex.Key{quotaKey("own", "id")}, Reference: []quotaplex.Key{quotaKey("policy", "active")}}
	for name, fn := range map[string]func(quotaplex.Tx) error{
		"list":  func(tx quotaplex.Tx) error { _, _ = tx.List("own"); return nil },
		"scan":  func(tx quotaplex.Tx) error { _, _ = tx.Scan("own", "", 1); return nil },
		"write": func(tx quotaplex.Tx) error { _ = tx.Put("policy", "active", 2); return nil },
	} {
		// The callback discards the error. The transition must fail regardless.
		err := store.UpdateKeys(t.Context(), quotaTestTenant, footprint, func(tx quotaplex.Tx) error {
			return errors.Join(tx.Create("own", "id", name), fn(tx))
		})
		if err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if value, found := readQuota[string](t, store, "own", "id"); found {
		t.Errorf("a refused transition stored %q", value)
	}
	if revision, _ := readQuota[int](t, store, "policy", "active"); revision != 1 {
		t.Errorf("reference record changed to %d", revision)
	}
}

func TestPostgresQuotaStartsOverWhenARecordAppears(t *testing.T) {
	replicas := openPostgresQuota(t, postgresTestDSN(t), 2)
	footprint := quotaplex.Footprint{Own: []quotaplex.Key{quotaKey("attempt", "id")}}
	runs := 0
	err := replicas[0].UpdateKeys(t.Context(), quotaTestTenant, footprint, func(tx quotaplex.Tx) error {
		runs++
		err := tx.Create("attempt", "id", "first")
		if runs == 1 {
			// A missing record cannot be locked, so the other replica gets through.
			if err := replicas[1].UpdateKeys(t.Context(), quotaTestTenant, footprint, func(tx quotaplex.Tx) error {
				return tx.Create("attempt", "id", "second")
			}); err != nil {
				t.Error(err)
			}
		}
		return err
	})
	if !errors.Is(err, quotaplex.ErrConflict) || runs != 2 {
		t.Fatalf("got %v after %d runs, want a conflict on the second", err, runs)
	}
	if value, _ := readQuota[string](t, replicas[0], "attempt", "id"); value != "second" {
		t.Fatalf("stored %q", value)
	}
}

// The reported usage of a call is a record of its own next to the attempt. Whoever
// has waited for the attempt must see the report too, or books an estimate instead.
func TestPostgresQuotaSeesWhatWasCreatedWhileItWaited(t *testing.T) {
	attempt, report := quotaKey("attempt", "id"), quotaKey("report", "id")
	for name, footprint := range map[string]quotaplex.Footprint{
		"in the footprint": {Own: []quotaplex.Key{attempt, report}},
		"read later":       {Own: []quotaplex.Key{quotaKey("other", "id")}},
	} {
		t.Run(name, func(t *testing.T) {
			replicas := openPostgresQuota(t, postgresTestDSN(t), 2)
			if err := replicas[0].Update(t.Context(), quotaTestTenant, func(tx quotaplex.Tx) error { return tx.Create(attempt.Kind, attempt.ID, "open") }); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			defer wg.Wait()
			locked, release := make(chan uint32, 1), make(chan struct{})
			wg.Go(func() {
				err := replicas[0].UpdateKeys(t.Context(), quotaTestTenant, quotaplex.Footprint{Own: []quotaplex.Key{attempt, report}}, func(tx quotaplex.Tx) error {
					locked <- tx.(*quotaTx).rows.backend.(*pgQuotaTx).conn.PgConn().PID()
					<-release
					return tx.Create(report.Kind, report.ID, "arrived")
				})
				if err != nil {
					t.Error(err)
				}
			})
			holder := <-locked
			wg.Go(func() {
				err := replicas[1].UpdateKeys(t.Context(), quotaTestTenant, footprint, func(tx quotaplex.Tx) error {
					var usage string
					return errors.Join(tx.Prefetch([]quotaplex.Key{attempt, report}), tx.Get(report.Kind, report.ID, &usage), tx.Put(attempt.Kind, attempt.ID, usage))
				})
				if err != nil {
					t.Errorf("the transition that waited does not see the report: %v", err)
				}
			})
			defer close(release)
			wait.Until(t, 5*time.Second, "a transition that waits for the attempt", func() bool {
				var waits bool
				if err := replicas[0].db.QueryRowContext(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1::int = ANY (pg_blocking_pids(pid)))`, holder).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits
			})
		})
	}
}

// Every transition finds its records by key. What that costs must not depend on the
// planner's statistics, which know nothing of what happened since the last ANALYZE:
// a tenant that is new, or a table that was empty when the plans were made.
func TestPostgresQuotaReadsByKeyWithStaleStatistics(t *testing.T) {
	for name, analyzed := range map[string]bool{"a new tenant": true, "a new table": false} {
		t.Run(name, func(t *testing.T) {
			store := openPostgresQuota(t, postgresTestDSN(t), 1)[0]
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := store.db.ExecContext(t.Context(), query, args...); err != nil {
					t.Fatal(err)
				}
			}
			fill := func(tenant string, records int) {
				t.Helper()
				exec(`INSERT INTO quota_records (tenant_id, kind, id, value_json) SELECT $1, 'ledger', 'entry-' || n, '{}' FROM generate_series(1, $2::int) n`, tenant, records)
			}
			calls := 0
			call := func() {
				t.Helper()
				previous, next := fmt.Sprint("call-", calls), fmt.Sprint("call-", calls+1)
				calls++
				footprint := quotaplex.Footprint{Shared: sharedCounter.Shared, Own: []quotaplex.Key{quotaKey("open", previous), quotaKey("open", next)}}
				if err := store.UpdateKeys(t.Context(), quotaTestTenant, footprint, func(tx quotaplex.Tx) error {
					if err := tx.Delete("open", previous); err != nil && !errors.Is(err, quotaplex.ErrNotFound) {
						return err
					}
					return errors.Join(tx.Create("open", next, "open"), addOne(tx))
				}); err != nil {
					t.Fatal(err)
				}
				if _, found := readQuota[string](t, store, "open", next); !found {
					t.Fatal("the call is not stored")
				}
			}

			exec(`ALTER TABLE quota_records SET (autovacuum_enabled = false)`)
			entriesRead := countEntriesRead(t, store.db, "quota_records")
			if analyzed {
				fill("established", 5000)
				exec(`ANALYZE quota_records`)
			}
			for range 10 { // after five executions PostgreSQL may keep a statement's plan
				call()
			}
			fill(quotaTestTenant, 2000)
			before := entriesRead()
			const measured = 20
			for range measured {
				call()
			}
			if n := entriesRead() - before; n > measured*20 {
				t.Errorf("%d calls read %d entries", measured, n)
			}
		})
	}
}

func TestPostgresQuotaReportsARecordThatStaysLocked(t *testing.T) {
	t.Parallel() // it waits for lock_timeout
	store := openPostgresQuota(t, postgresTestDSN(t), 1)[0]
	if err := store.UpdateKeys(t.Context(), quotaTestTenant, sharedCounter, addOne); err != nil {
		t.Fatal(err)
	}
	holder, err := store.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	if _, err := holder.ExecContext(t.Context(), `SELECT 1 FROM quota_records FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	err = store.UpdateKeys(t.Context(), quotaTestTenant, sharedCounter, func(quotaplex.Tx) error {
		t.Error("a transition ran without its records")
		return nil
	})
	if !errors.Is(err, quotaplex.ErrContention) {
		t.Fatalf("got %v, want ErrContention", err)
	}
}

// lossyProxy forwards connections to PostgreSQL. It loses one reply together with
// its connection, as in a failover: the next one that contains what lose names.
type lossyProxy struct {
	target string
	lose   atomic.Pointer[string]
}

const (
	anyReply    = ""
	commitReply = "COMMIT\x00" // the end of a CommandComplete message
)

func (p *lossyProxy) loseReply(content string) { p.lose.Store(&content) }

func newLossyProxy(t *testing.T, dsn string) (*lossyProxy, string) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil || u.Host == "" {
		t.Skip("needs a PostgreSQL server that is reached over TCP")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	p := &lossyProxy{target: u.Host}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go p.relay(client)
		}
	}()
	u.Host = listener.Addr().String()
	return p, u.String()
}

func (p *lossyProxy) relay(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", p.target)
	if err != nil {
		return
	}
	defer server.Close()
	go func() {
		_, _ = io.Copy(server, client)
		_ = server.Close()
	}()
	buffer := make([]byte, 32<<10)
	for {
		n, err := server.Read(buffer)
		if lose := p.lose.Load(); n > 0 && lose != nil && bytes.Contains(buffer[:n], []byte(*lose)) {
			p.lose.Store(nil)
			return
		}
		if n > 0 {
			if _, err := client.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func TestPostgresQuotaLostConnection(t *testing.T) {
	for _, mode := range []string{"direct", "lane", "serializable"} {
		t.Run(mode, func(t *testing.T) {
			dsn := postgresTestDSN(t)
			proxy, lossy := newLossyProxy(t, dsn)
			store, witness := openPostgresQuota(t, lossy, 1)[0], openPostgresQuota(t, dsn, 1)[0]
			update := func(fn func(quotaplex.Tx) error) error {
				switch mode {
				case "direct":
					return store.UpdateKeys(t.Context(), quotaTestTenant, quotaplex.Footprint{Own: sharedCounter.Shared}, fn)
				case "lane":
					return store.UpdateKeys(t.Context(), quotaTestTenant, sharedCounter, fn)
				}
				return store.Update(t.Context(), quotaTestTenant, fn)
			}

			// Before the commit nothing can have happened: it starts over.
			proxy.loseReply(anyReply)
			if err := update(addOne); err != nil || proxy.lose.Load() != nil {
				t.Fatalf("lost read was not repeated: %v", err)
			}
			if n, _ := readQuota[int](t, witness, "counter", "shared"); n != 1 {
				t.Fatalf("counter is %d, want 1", n)
			}

			// Afterwards the change may be stored. Only the caller knows whether
			// a second one is safe.
			runs := 0
			proxy.loseReply(commitReply)
			err := update(func(tx quotaplex.Tx) error { runs++; return addOne(tx) })
			if err == nil || errors.Is(err, quotaplex.ErrContention) || runs != 1 {
				t.Fatalf("lost commit reply: %v after %d runs", err, runs)
			}
			if n, _ := readQuota[int](t, witness, "counter", "shared"); n != 2 {
				t.Fatalf("counter is %d, want 2", n)
			}
		})
	}
}

// serializableOnly hides the keyed updates, like a replica of release 2.2 or the
// scheduler, which finds its records only inside its transaction.
type serializableOnly struct{ quotaplex.Store }

func postgresQuotaEngines(t *testing.T, policy quotaplex.Policy, now time.Time, wrap ...func(quotaplex.Store) quotaplex.Store) []*quotaplex.Engine {
	t.Helper()
	compiled, err := quotaplex.Compile(policy)
	if err != nil {
		t.Fatal(err)
	}
	engines := make([]*quotaplex.Engine, len(wrap))
	for i, store := range openPostgresQuota(t, postgresTestDSN(t), len(wrap)) {
		var backend quotaplex.Store = store
		if wrap[i] != nil {
			backend = wrap[i](store)
		}
		if engines[i], err = quotaplex.NewEngine(compiled, backend, func() time.Time { return now }); err != nil {
			t.Fatal(err)
		}
		if err := engines[i].Activate(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
	}
	return engines
}

func asSerializable(s quotaplex.Store) quotaplex.Store { return serializableOnly{s} }

func reportedTokens(claim quotaplex.DispatchClaim, tokens int64) quotaplex.TerminalEvidence {
	return quotaplex.TerminalEvidence{
		Version: quotaplex.Version, ProducerID: "worker", ConfigurationDigest: strings.Repeat("c", 64),
		Settlement: quotaplex.Settlement{TenantID: claim.TenantID, AttemptID: claim.AttemptID, EventID: "event-" + claim.AttemptID, Claim: claim,
			Usage: quotaplex.Vector{"requests": 1, "tokens": tokens}, ModelVersion: "resolved-v1"},
	}
}

// interruptedStore calls a function at the end of its next transaction, before
// anything of it is written.
type interruptedStore struct {
	quotaplex.Store
	interrupt func()
}

func (s *interruptedStore) Update(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	return s.Store.Update(ctx, tenant, func(tx quotaplex.Tx) error {
		err := fn(tx)
		if interrupt := s.interrupt; interrupt != nil {
			s.interrupt = nil
			interrupt()
		}
		return err
	})
}

// A 2.2 replica releases an attempt by age in a serializable transaction, and
// PostgreSQL protects those only from each other. Usage that a newer replica accepts
// at the same moment must still win: the two meet at the record of the attempt.
func TestPostgresQuotaAcceptedUsageStopsAReleaseByAnEarlierVersion(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	policy := sqliteLinPolicy(now)
	policy.Budgets[0].Limit = 1000
	earlier := &interruptedStore{}
	engines := postgresQuotaEngines(t, policy, now, nil, func(s quotaplex.Store) quotaplex.Store {
		earlier.Store = asSerializable(s)
		return earlier
	})
	if decision, err := engines[0].Admit(t.Context(), sqliteLinDemand(now, "stream", "lender", 500)); err != nil || !decision.Allowed {
		t.Fatal(decision, err)
	}
	claim, err := engines[0].ClaimDispatch(t.Context(), quotaTestTenant, "stream")
	if err != nil {
		t.Fatal(err)
	}
	if err := engines[0].MarkUnknown(t.Context(), claim, "timeout"); err != nil {
		t.Fatal(err)
	}
	evidence := reportedTokens(claim, 400)
	earlier.interrupt = func() {
		if _, err := engines[0].EnqueueTerminal(t.Context(), evidence); err != nil {
			t.Error(err)
		}
	}
	release := evidence.Settlement
	release.EventID, release.Usage = "release", quotaplex.Vector{"requests": 1, "tokens": 0}
	if decision, err := engines[1].Settle(t.Context(), release); err == nil {
		t.Errorf("the release did not notice the report: %+v", decision)
	}
	if ack, err := engines[0].ProcessTerminal(t.Context(), quotaTestTenant, evidence.Settlement.EventID); err != nil || ack.Status != quotaplex.UsageSettled {
		t.Fatal(ack, err)
	}
	if info, err := engines[0].GetAttempt(t.Context(), quotaTestTenant, "stream"); err != nil || info.Actual["tokens"] != 400 {
		t.Fatalf("%+v %v", info, err)
	}
}

// Replicas that lock their records and replicas that use serializable
// transactions share one budget, as they do during a rolling upgrade.
func TestPostgresQuotaMixedReplicasConserveABudget(t *testing.T) {
	const attempts, limit = 120, 400
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	policy := sqliteLinPolicy(now)
	policy.Budgets[0].Limit = limit
	engines := postgresQuotaEngines(t, policy, now, nil, nil, asSerializable)
	compiled, err := quotaplex.Compile(policy)
	if err != nil {
		t.Fatal(err)
	}
	budget, _ := sqliteBudgetKeys(t, compiled, now)

	var held, consumed, busy atomic.Int64
	settled := func(err error) bool {
		if errors.Is(err, quotaplex.ErrContention) {
			busy.Add(1) // a serializable replica may give up, but never half-way
			return false
		}
		if err != nil {
			t.Error(err)
		}
		return err == nil
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 12)
	for i := range attempts {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			id, bound := fmt.Sprintf("mixed-%d", i), int64(1+i%5)
			at := func(step int) *quotaplex.Engine { return engines[(i+step)%len(engines)] }
			decision, err := at(0).Admit(t.Context(), sqliteLinDemand(now, id, "lender", bound))
			if !settled(err) || !decision.Allowed {
				return
			}
			if i%4 == 0 {
				if !settled(at(1).Abort(t.Context(), quotaTestTenant, id)) {
					held.Add(bound)
				}
				return
			}
			claim, err := at(1).ClaimDispatch(t.Context(), quotaTestTenant, id)
			if !settled(err) || i%4 == 1 {
				held.Add(bound)
				return
			}
			ack, err := at(2).CompleteTerminal(t.Context(), reportedTokens(claim, 1))
			if settled(err) && ack.Status == quotaplex.UsageSettled {
				consumed.Add(1)
			} else {
				held.Add(bound)
			}
		})
	}
	wg.Wait()
	balance, err := engines[0].BudgetBalance(t.Context(), quotaTestTenant, budget)
	if err != nil || balance.Held != held.Load() || balance.Consumed != consumed.Load() || balance.Held+balance.Consumed > limit {
		t.Fatalf("balance %+v (%v), want held %d and consumed %d of %d", balance, err, held.Load(), consumed.Load(), limit)
	}
	if consumed.Load() == 0 || held.Load() == 0 {
		t.Fatal("the test did not exercise both outcomes")
	}
	t.Logf("held %d, consumed %d, %d busy", held.Load(), consumed.Load(), busy.Load())
}

// Lowering an organization grant checks a budget that an admission changes, and
// an admission reads the grant. Whichever comes second must see the other.
func TestPostgresOrganizationGrantAndAdmissionCannotMissEachOther(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for name, admission := range map[string]func(quotaplex.Store) quotaplex.Store{"keyed": nil, "serializable": asSerializable} {
		t.Run(name, func(t *testing.T) {
			outcomes := map[bool]int{}
			for round := range 12 {
				start := now.Add(-time.Duration(round) * time.Minute) // a window of its own
				policy := sqliteLinPolicy(now)
				policy.Organization = &quotaplex.OrganizationPolicy{ID: "org", Unit: quotaplex.DrawRequests, Limit: 1,
					Period: quotaplex.Period{Kind: "fixed", Start: start, End: now.Add(time.Hour)}}
				engines := postgresQuotaEngines(t, policy, now, nil, admission)
				if _, err := engines[0].SetOrganizationAllocation(t.Context(), start, 0, 1, "ops"); err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				var reduction error
				var decision quotaplex.Decision
				wg.Go(func() { _, reduction = engines[0].SetOrganizationAllocation(t.Context(), start, 1, 0, "ops") })
				wg.Go(func() {
					for range round % 4 { // so that each of the two comes first at times
						_, _ = engines[1].GetAttempt(t.Context(), "tenant", "race")
					}
					var err error
					if decision, err = engines[1].Admit(t.Context(), sqliteLinDemand(now, "race", "lender", 1)); err != nil {
						t.Error(err)
					}
				})
				wg.Wait()
				if decision.Allowed != errors.Is(reduction, quotaplex.ErrOrganizationExposure) || (!decision.Allowed && (reduction != nil || decision.Reason != quotaplex.ReasonOrganizationUnfunded)) {
					t.Fatalf("round %d: admission %+v, reduction %v", round, decision, reduction)
				}
				outcomes[decision.Allowed]++
			}
			t.Logf("admitted first %d times, lowered first %d times", outcomes[true], outcomes[false])
		})
	}
}
