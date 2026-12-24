package accounting

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

type faultStore struct {
	quotaplex.Store
	failCreate      string
	loseCommit      bool
	failAfterCommit string
}
type faultTx struct {
	quotaplex.Tx
	failCreate string
}

func (tx faultTx) Create(kind, id string, value any) error {
	if kind == tx.failCreate {
		return errors.New("injected durable write failure")
	}
	return tx.Tx.Create(kind, id, value)
}
func (s *faultStore) Update(ctx context.Context, tenant string, f func(quotaplex.Tx) error) error {
	err := s.Store.Update(ctx, tenant, func(tx quotaplex.Tx) error { return f(faultTx{Tx: tx, failCreate: s.failCreate}) })
	if err == nil && s.loseCommit {
		s.loseCommit = false
		s.failCreate = s.failAfterCommit
		return errors.New("injected lost commit acknowledgement")
	}
	return err
}

func accountingFixture(t *testing.T) (Config, *faultStore) {
	t.Helper()
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	policy := quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "quota", Revision: 1, EffectiveAt: now.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"work": {ID: "work", Unit: "calls"}},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Budgets:     []quotaplex.BudgetRule{{ID: "work", Scope: quotaplex.Scope{Kind: "account", ID: "team"}, MeterID: "work", Limit: 10, Period: quotaplex.Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(time.Hour)}}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "active", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 1}},
	}
	compiled, err := quotaplex.Compile(policy)
	if err != nil {
		t.Fatal(err)
	}
	store := &faultStore{Store: quotaplex.NewMemoryStore()}
	engine, err := quotaplex.NewEngine(compiled, store, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if err = engine.Activate(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	ref := contracts.SnapshotRef{ID: "membership", Version: "1"}
	demand := quotaplex.Demand{
		Version:   quotaplex.Version,
		Context:   contracts.RequestContext{Version: contracts.Version, TenantID: "tenant", RequestID: "request", PrincipalID: "principal", ResourceID: "surface", MembershipSnapshotRef: &ref},
		Principal: quotaplex.Subject{ID: "principal", Kind: "human", Membership: quotaplex.Membership{Ref: ref, TenantID: "tenant", SubjectID: "principal", IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)}},
		AttemptID: "attempt", LogicalOperationID: "operation", PayloadDigest: strings.Repeat("a", 64),
		Target: quotaplex.Target{Plane: "llmplex", Provider: "native", ResourceID: "surface", Operation: "invoke", ConfigurationDigest: strings.Repeat("b", 64)},
		Bounds: quotaplex.Vector{"work": 4},
	}
	return Config{Engine: engine, Demand: demand, Policy: UsagePolicy{Profile: "fixture", Plane: "llmplex", Meters: map[string]string{"native_work": "work"}, ZeroOnNotSent: true, ZeroOnRejection: true}, Authorize: func(context.Context, quotaplex.Demand) error { return nil }, Quarantine: func(context.Context, string, string) error { return nil }}, store
}

func admitFixture(t *testing.T, cfg Config) *Lease {
	t.Helper()
	lease, err := Admit(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return lease
}
func balance(t *testing.T, cfg Config) quotaplex.BudgetBalance {
	t.Helper()
	info, err := cfg.Engine.GetAttempt(context.Background(), "tenant", cfg.Demand.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := cfg.Engine.BudgetBalance(context.Background(), "tenant", info.Plan.Budgets[0].Key)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAccountingLostDispatchAcknowledgementRetainsExposure(t *testing.T) {
	cfg, store := accountingFixture(t)
	lease := admitFixture(t, cfg)
	store.loseCommit = true
	if err := lease.BeforeDispatch(context.Background()); err == nil {
		t.Fatal("lost claim acknowledgement accepted")
	}
	if err := lease.Abort(context.Background()); !errors.Is(err, quotaplex.ErrInvalidTransition) {
		t.Fatalf("possibly claimed work was refunded: %v", err)
	}
	info, err := cfg.Engine.GetAttempt(context.Background(), "tenant", "attempt")
	if err != nil || info.Decision.State != "unknown" || info.Claim.Fence == 0 {
		t.Fatalf("claim not recovered: %+v %v", info, err)
	}
	if got := balance(t, cfg); got.Held != 4 || got.Consumed != 0 {
		t.Fatalf("exposure lost: %+v", got)
	}
}

func TestLostDispatchAcknowledgementThenUnknownWriteFailure(t *testing.T) {
	cfg, store := accountingFixture(t)
	lease := admitFixture(t, cfg)
	store.loseCommit, store.failAfterCommit = true, "ledger"
	ctx := context.Background()
	var status *execution.StatusError
	err := lease.BeforeDispatch(ctx)
	if !errors.As(err, &status) || status.Status != 503 || status.Code != "QUOTA_UNKNOWN_UNACKNOWLEDGED" {
		t.Fatalf("unknown write failure was hidden: %v", err)
	}
	if err := lease.Abort(ctx); !errors.Is(err, quotaplex.ErrInvalidTransition) {
		t.Fatalf("possibly dispatched work was refundable: %v", err)
	}
	store.failCreate = ""
	if err := lease.Finish(ctx, execution.Result{}); !errors.Is(err, quotaplex.ErrTerminalEvidenceRequired) {
		t.Fatalf("recovery without terminal usage: %v", err)
	}
	info, err := cfg.Engine.GetAttempt(ctx, "tenant", cfg.Demand.AttemptID)
	if err != nil || info.Decision.State != "unknown" || balance(t, cfg).Held != 4 {
		t.Fatalf("recovery did not retain an unknown hold: %+v %v", info, err)
	}
}

// The host's checks refer to the request. A call can wait minutes for its provider,
// and its lease must not keep the request in memory for so long.
func TestDispatchedCallLetsGoOfItsRequest(t *testing.T) {
	cfg, _ := accountingFixture(t)
	engine := cfg.Engine
	held := func() weak.Pointer[[1 << 16]byte] {
		request := new([1 << 16]byte)
		cfg.Admit = func(ctx context.Context, demand quotaplex.Demand) (quotaplex.Decision, error) {
			request[0]++
			return engine.Admit(ctx, demand)
		}
		cfg.Authorize = func(context.Context, quotaplex.Demand) error {
			request[0]++
			return nil
		}
		return weak.Make(request)
	}()
	lease, err := Admit(t.Context(), cfg)
	cfg = Config{}
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GC(); held.Value() == nil {
		t.Fatal("the checks before the dispatch have lost their request")
	}
	if err := lease.BeforeDispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if runtime.GC(); held.Value() != nil {
		t.Error("a dispatched call still holds its request")
	}
	runtime.KeepAlive(lease)
}

func TestAccountingTerminalOutboxRetryAndReplayDoNotDoubleCharge(t *testing.T) {
	cfg, store := accountingFixture(t)
	lease := admitFixture(t, cfg)
	if err := lease.BeforeDispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	final := execution.Observation{Source: "upstream", Counters: map[string]int64{"native_work": 3}, Cumulative: true, Terminal: true}
	store.failCreate = "terminal-evidence"
	if err := lease.Observe(context.Background(), final); err == nil {
		t.Fatal("terminal bytes could escape before acknowledgement")
	}
	if got := balance(t, cfg); got.Held != 4 || got.Consumed != 0 {
		t.Fatalf("failed outbox write changed budget: %+v", got)
	}
	store.failCreate = ""
	// A caller disconnect cannot erase the known terminal facts waiting for ack.
	if err := lease.Finish(context.Background(), execution.Result{Err: context.Canceled}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Observe(context.Background(), final); err != nil {
		t.Fatal(err)
	}
	if got := balance(t, cfg); got.Held != 0 || got.Consumed != 3 {
		t.Fatalf("retry changed exact consumption: %+v", got)
	}
	final.Counters["native_work"] = 2
	if err := lease.Observe(context.Background(), final); err == nil {
		t.Fatal("terminal replay rewrote consumption")
	}
	if got := balance(t, cfg); got.Consumed != 3 {
		t.Fatalf("conflicting replay charged again: %+v", got)
	}
}

func TestAccountingContradictoryResultCannotReleaseReservation(t *testing.T) {
	cfg, _ := accountingFixture(t)
	lease := admitFixture(t, cfg)
	if err := lease.BeforeDispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	err := lease.Finish(context.Background(), execution.Result{NotSent: true, StatusCode: 200, ResponseComplete: true})
	if !errors.Is(err, execution.ErrContradictoryResult) {
		t.Fatalf("invalid evidence accepted: %v", err)
	}
	if got := balance(t, cfg); got.Held != 4 || got.Consumed != 0 {
		t.Fatalf("contradiction released exposure: %+v", got)
	}
	info, err := cfg.Engine.GetAttempt(context.Background(), "tenant", "attempt")
	if err != nil || info.Decision.State != "unknown" {
		t.Fatalf("contradiction not recoverable: %+v %v", info, err)
	}
}

func TestAccountingDispositionCannotEraseObservedProviderWork(t *testing.T) {
	for name, result := range map[string]execution.Result{
		"not sent":  {NotSent: true},
		"cache":     {Cached: true, ResponseComplete: true},
		"rejection": {Rejected: true, ResponseComplete: true, StatusCode: 429},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, _ := accountingFixture(t)
			lease := admitFixture(t, cfg)
			if err := lease.BeforeDispatch(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := lease.Observe(context.Background(), execution.Observation{Source: "upstream", Counters: map[string]int64{"native_work": 2}, Cumulative: true}); err != nil {
				t.Fatal(err)
			}
			if err := lease.Finish(context.Background(), result); !errors.Is(err, execution.ErrContradictoryResult) {
				t.Fatalf("observed work erased: %v", err)
			}
			if got := balance(t, cfg); got.Held != 4 || got.Consumed != 0 {
				t.Fatalf("observed work refunded: %+v", got)
			}
		})
	}
}

func TestAccountingAdmissionOwnsDemandAndMeterMapping(t *testing.T) {
	cfg, _ := accountingFixture(t)
	lease := admitFixture(t, cfg)
	cfg.Demand.Bounds["work"] = 0
	cfg.Policy.Meters["native_work"] = "unrelated"
	if err := lease.BeforeDispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := lease.Observe(context.Background(), execution.Observation{Source: "upstream", Counters: map[string]int64{"native_work": 3}, Cumulative: true, Terminal: true}); err != nil {
		t.Fatal(err)
	}
	if got := balance(t, cfg); got.Consumed != 3 {
		t.Fatalf("caller mutated the admitted mapping: %+v", got)
	}
}

// The provider works on a batch that it has accepted, and will charge for it,
// whatever happens here afterwards. Such an attempt must never look like a call
// whose outcome is merely unknown, because those may be released by age.
func TestAccountingBatchCreationRetainsExposureUntilResults(t *testing.T) {
	const waiting = quotaplex.UnknownAwaitingResults
	for name, test := range map[string]struct {
		id     string // recorded before the exchange ends
		result execution.Result
		err    error
		reason string
	}{
		"created":                    {"batches/1", execution.Result{StatusCode: 201, ResponseComplete: true}, nil, waiting},
		"created, but not delivered": {"batches/1", execution.Result{StatusCode: 201, Err: io.ErrUnexpectedEOF}, quotaplex.ErrTerminalEvidenceRequired, waiting},
		"created without an id":      {"", execution.Result{StatusCode: 200, Err: errors.New("invalid resource response")}, quotaplex.ErrTerminalEvidenceRequired, waiting},
		"failed":                     {"", execution.Result{StatusCode: 500, ResponseComplete: true}, quotaplex.ErrTerminalEvidenceRequired, usageUnavailable},
		"no answer":                  {"", execution.Result{Err: io.ErrUnexpectedEOF}, quotaplex.ErrTerminalEvidenceRequired, usageUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			cfg, _ := accountingFixture(t)
			cfg.Policy.Mode = AsyncBatch
			lease := admitFixture(t, cfg)
			if err := lease.BeforeDispatch(ctx); err != nil {
				t.Fatal(err)
			}
			check := func(reason string) {
				t.Helper()
				info, err := cfg.Engine.GetAttempt(ctx, "tenant", "attempt")
				if err != nil || info.Decision.State != "unknown" || info.UnknownReason != reason || info.ProviderResource != test.id {
					t.Fatalf("%+v %v", info, err)
				}
			}
			if test.id != "" {
				if err := lease.Resource(ctx, execution.Resource{Kind: "batch", ID: test.id}); err != nil {
					t.Fatal(err)
				}
				check(waiting) // this process may be gone before it calls Finish
			}
			if err := lease.Finish(ctx, test.result); !errors.Is(err, test.err) {
				t.Fatal(err)
			}
			check(test.reason)
			if got := balance(t, cfg); got.Held != 4 || got.Consumed != 0 {
				t.Fatalf("batch acceptance became zero usage: %+v", got)
			}
		})
	}
}

// After an answer from two model versions no price can be trusted, so such an
// attempt waits for a review like one that another model answered from the start.
func TestAccountingNamesAChangeOfTheModel(t *testing.T) {
	for reason, versions := range map[string][]string{
		quotaplex.UnknownModelMismatch: {"other"},
		quotaplex.UnknownModelChanged:  {"model-v1", "other"},
	} {
		ctx := t.Context()
		cfg, _ := accountingFixture(t)
		cfg.Policy.ModelVersion, cfg.Demand.Target.ModelVersion = "model-v1", "model-v1"
		lease := admitFixture(t, cfg)
		if err := lease.BeforeDispatch(ctx); err != nil {
			t.Fatal(err)
		}
		for _, version := range versions {
			err := lease.Observe(ctx, execution.Observation{Source: "upstream", ModelVersion: version})
			if (err != nil) != (version == "other") {
				t.Fatal(version, err)
			}
		}
		if err := lease.Finish(ctx, execution.Result{StatusCode: 200, Err: context.Canceled}); !errors.Is(err, quotaplex.ErrTerminalEvidenceRequired) {
			t.Fatal(err)
		}
		if info, err := cfg.Engine.GetAttempt(ctx, "tenant", "attempt"); err != nil || info.UnknownReason != reason {
			t.Fatalf("%s, want %s (%v)", info.UnknownReason, reason, err)
		}
	}
}

func TestAdmissionErrorMapsClosedReasonSet(t *testing.T) {
	all := quotaplex.AllDenialReasons()
	if len(all) == 0 {
		t.Fatal("expected non-empty closed denial reason set")
	}
	for _, info := range all {
		err := AdmissionError(&quotaplex.AdmissionDenied{
			Decision: quotaplex.Decision{
				Reason:     info.Reason,
				RetryAfter: 3 * time.Second,
			},
		})
		var status *execution.StatusError
		if !errors.As(err, &status) {
			t.Fatalf("%s: expected StatusError, got %T", info.Reason, err)
		}
		wantStatus := 429
		if info.Category == quotaplex.CategoryFunding {
			wantStatus = 403
		}
		if status.Status != wantStatus {
			t.Errorf("%s (%s): status = %d, want %d", info.Reason, info.Category, status.Status, wantStatus)
		}
		if wantCode := "QUOTA_" + strings.ToUpper(info.Reason); status.Code != wantCode {
			t.Errorf("%s: code = %q, want %q", info.Reason, status.Code, wantCode)
		}
		if (status.Headers["X-Should-Retry"] == "false") != (info.Reason == quotaplex.ReasonBudgetExhausted) {
			t.Errorf("%s: unexpected retry instructions: %v", info.Reason, status.Headers)
		}
		if status.RetryAfter != 3*time.Second {
			t.Errorf("%s: RetryAfter = %v, want 3s", info.Reason, status.RetryAfter)
		}
		// The caller may have no running call at all.
		if strings.Contains(status.Message, "counts until it is settled") != (info.Reason == quotaplex.ReasonConcurrencyExhausted) {
			t.Errorf("%s: %s", info.Reason, status.Message)
		}
	}
}

func TestAdmissionErrorTellsBusyRecordsFromAnUnavailableStore(t *testing.T) {
	busy := fmt.Errorf("%w: could not obtain lock on row", quotaplex.ErrContention)
	for _, test := range []struct {
		err        error
		code       string
		retryAfter time.Duration
	}{
		{busy, "QUOTA_BUSY", busyRetryAfter},
		{fmt.Errorf("claim: %w", busy), "QUOTA_BUSY", busyRetryAfter},
		{errors.New("connection refused"), "QUOTA_UNAVAILABLE", 0},
		{context.DeadlineExceeded, "QUOTA_UNAVAILABLE", 0},
	} {
		var status *execution.StatusError
		if !errors.As(AdmissionError(test.err), &status) || status.Status != 503 || status.Code != test.code || status.RetryAfter != test.retryAfter {
			t.Errorf("%v: %+v", test.err, status)
		}
	}
	if category := ClassifyQuotaUnavailableError(busy); category != "serialization_conflict" {
		t.Error(category)
	}
}

func TestAccountingBatchNotSentSettlesZero(t *testing.T) {
	cfg, _ := accountingFixture(t)
	cfg.Policy.Mode = AsyncBatch
	cfg.Policy.Strict = true
	cfg.Policy.ModelVersion = "model-v1"
	cfg.Demand.Target.ModelVersion = "model-v1"
	cfg.Demand.RequireModelVersion = true
	var quarantined bool
	cfg.Quarantine = func(_ context.Context, reason, detail string) error {
		quarantined = true
		t.Errorf("unexpected quarantine %s: %s", reason, detail)
		return nil
	}
	lease := admitFixture(t, cfg)
	if err := lease.BeforeDispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := lease.Finish(context.Background(), execution.Result{NotSent: true, Err: errors.New("dial tcp: connection refused")}); err != nil {
		t.Fatalf("batch NotSent Finish failed: %v", err)
	}
	if quarantined {
		t.Fatal("batch NotSent triggered quarantine")
	}
	got := balance(t, cfg)
	if got.Held != 0 || got.Consumed != 0 {
		t.Fatalf("batch NotSent should settle zero, got: %+v", got)
	}
}

func TestAccountingBatchStrictRejectionDoesNotQuarantine(t *testing.T) {
	cfg, _ := accountingFixture(t)
	cfg.Policy.Mode = AsyncBatch
	cfg.Policy.Strict = true
	cfg.Policy.ModelVersion = "model-v1"
	cfg.Demand.Target.ModelVersion = "model-v1"
	cfg.Demand.RequireModelVersion = true
	var quarantined bool
	cfg.Quarantine = func(_ context.Context, reason, detail string) error {
		quarantined = true
		t.Errorf("unexpected quarantine %s: %s", reason, detail)
		return nil
	}
	lease := admitFixture(t, cfg)
	if err := lease.BeforeDispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := lease.Finish(context.Background(), execution.Result{StatusCode: 400, ResponseComplete: true, Rejected: true}); err != nil {
		t.Fatalf("batch strict rejection Finish failed: %v", err)
	}
	if quarantined {
		t.Fatal("batch strict rejection triggered quarantine")
	}
	got := balance(t, cfg)
	if got.Held != 0 || got.Consumed != 0 {
		t.Fatalf("batch rejection should release hold cleanly, got: %+v", got)
	}
}
