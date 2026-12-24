package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

// auditStoreFake stores the batches that append lets through.
type auditStoreFake struct {
	audit.Store
	append  func(ctx context.Context, events []audit.Event) error
	batches [][]string // event IDs
}

func (s *auditStoreFake) AppendAll(ctx context.Context, events []audit.Event) error {
	if err := s.append(ctx, events); err != nil {
		return err
	}
	ids := make([]string, len(events))
	for i, e := range events {
		ids[i] = e.ID
	}
	s.batches = append(s.batches, ids)
	return nil
}

// takes lets every transaction last d.
func takes(d time.Duration) func(context.Context, []audit.Event) error {
	return func(context.Context, []audit.Event) error {
		bubble.Pass(d)
		return nil
	}
}

func auditEvents(name string, n int) []audit.Event {
	events := make([]audit.Event, n)
	for i := range events {
		events[i] = audit.Event{ID: fmt.Sprint(name, i), TenantID: "acme", StatusCode: http.StatusOK}
	}
	return events
}

// lostAuditEvents counts the events lost so far, by reason.
func lostAuditEvents(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	lost := map[string]int64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != telemetry.MetricAuditEventsLost {
				continue
			}
			for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
				reason, _ := p.Attributes.Value(telemetry.AttrAuditReason)
				lost[reason.AsString()] += p.Value
			}
		}
	}
	return lost
}

func TestAuditWriterStoresTogetherWhatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &auditStoreFake{append: takes(10 * time.Millisecond)}
		w := NewAuditWriter(store)
		refused := auditEvents("refused", 500)
		w.Record(refused[0])
		synctest.Wait() // the store has the first event, the others gather
		for _, e := range refused[1:] {
			w.Record(e)
		}
		w.RecordChange(t.Context(), audit.Event{ID: "change"})
		if waited := bubble.Elapsed(); waited != 20*time.Millisecond {
			t.Errorf("the change waited %s, want the transaction before it and its own", waited)
		}
		w.Close(t.Context())

		var got []int
		for _, batch := range store.batches {
			got = append(got, len(batch))
		}
		if !slices.Equal(got, []int{1, 200, 200, 100}) || store.batches[1][0] != "change" {
			t.Fatalf("batches of %v events, second starts with %s", got, store.batches[1][0])
		}
		want := []string{"refused0", "change"}
		for _, e := range refused[1:] {
			want = append(want, e.ID)
		}
		if stored := slices.Concat(store.batches...); !slices.Equal(stored, want) {
			t.Errorf("stored %v", stored)
		}
	})
}

func TestAuditWriterKeepsEventsWhileTheStoreIsAway(t *testing.T) {
	probe := newLeakProbe(t)
	synctest.Test(t, func(t *testing.T) {
		const outage = 5 * time.Minute
		store := &auditStoreFake{append: func(context.Context, []audit.Event) error {
			if bubble.Elapsed() < outage {
				return errors.New("the database is away")
			}
			return nil
		}}
		w := NewAuditWriter(store)
		w.RecordChange(t.Context(), audit.Event{ID: "patient"})
		if waited := bubble.Elapsed(); waited != auditAppendTimeout {
			t.Errorf("a caller waited %s", waited)
		}
		left, leave := context.WithCancel(t.Context())
		leave()
		w.RecordChange(left, audit.Event{ID: "left"})
		w.Record(audit.Event{ID: "refused"})
		if waited := bubble.Elapsed(); waited != auditAppendTimeout {
			t.Errorf("a caller who left, or was refused, waited until %s", waited)
		}
		bubble.Pass(outage)
		synctest.Wait()
		if got := slices.Concat(store.batches...); !slices.Equal(got, []string{"patient", "left", "refused"}) {
			t.Errorf("stored %v", got)
		}
		if n := strings.Count(probe.logs.String(), "audit events wait for the store"); n < 1 || n > 6 {
			t.Errorf("%d log lines in %s", n, outage)
		}
	})
	if lost := lostAuditEvents(t, probe.metrics); len(lost) != 0 {
		t.Errorf("lost %v", lost)
	}
}

func TestAuditWriterDropsOnlyTheEventThatIsRejected(t *testing.T) {
	probe := newLeakProbe(t)
	synctest.Test(t, func(t *testing.T) {
		store := &auditStoreFake{append: func(_ context.Context, events []audit.Event) error {
			bubble.Pass(time.Millisecond)
			if slices.ContainsFunc(events, func(e audit.Event) bool { return e.ID == "bad" }) {
				return fmt.Errorf("%w: invalid byte sequence", audit.ErrRejected)
			}
			return nil
		}}
		w := NewAuditWriter(store)
		w.Record(audit.Event{ID: "first"})
		synctest.Wait()
		w.Record(audit.Event{ID: "before"})
		w.Record(audit.Event{ID: "after"})
		w.RecordChange(t.Context(), audit.Event{ID: "bad"})
		if waited := bubble.Elapsed(); waited > time.Second {
			t.Errorf("the caller of a rejected event waited %s", waited)
		}
		w.Close(t.Context())
		if got := slices.Concat(store.batches...); !slices.Equal(got, []string{"first", "before", "after"}) {
			t.Errorf("stored %v", got)
		}
	})
	if lost := lostAuditEvents(t, probe.metrics); len(lost) != 1 || lost[telemetry.AuditRejected] != 1 {
		t.Errorf("lost %v", lost)
	}
}

func TestAuditWriterBoundsItsBacklog(t *testing.T) {
	probe := newLeakProbe(t)
	synctest.Test(t, func(t *testing.T) {
		store := &auditStoreFake{append: takes(time.Second)}
		w := NewAuditWriter(store)
		w.Record(audit.Event{ID: "first"})
		synctest.Wait()
		for _, e := range auditEvents("refused", auditBacklog+7) {
			w.Record(e)
		}
		w.RecordChange(t.Context(), audit.Event{ID: "change"})
		bubble.Pass(time.Hour)
		synctest.Wait()
		if got := slices.Concat(store.batches...); len(got) != auditBacklog+2 || got[1] != "change" {
			t.Errorf("%d events stored", len(got))
		}
	})
	if lost := lostAuditEvents(t, probe.metrics); len(lost) != 1 || lost[telemetry.AuditBacklogFull] != 7 {
		t.Errorf("lost %v", lost)
	}
}

func TestAuditWriterCloseGivesUp(t *testing.T) {
	probe := newLeakProbe(t)
	synctest.Test(t, func(t *testing.T) {
		store := &auditStoreFake{append: func(ctx context.Context, _ []audit.Event) error {
			<-ctx.Done()
			return ctx.Err()
		}}
		w := NewAuditWriter(store)
		for _, e := range auditEvents("refused", 300) {
			w.Record(e)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		w.Close(ctx)
		if took := bubble.Elapsed(); took != 5*time.Second {
			t.Errorf("Close took %s", took)
		}
	})
	if lost := lostAuditEvents(t, probe.metrics); len(lost) != 1 || lost[telemetry.AuditShutdown] != 300 {
		t.Errorf("lost %v", lost)
	}
}

func TestAuditLogWaitsForTheEventsOfChangesOnly(t *testing.T) {
	change := func(*http.Request) (RouteRule, bool) { return RouteRule{Access: RouteAdmin}, true }
	call := func(*http.Request) (RouteRule, bool) {
		return RouteRule{Access: RouteAuthenticated, Gateway: true}, true
	}
	callback := func(*http.Request) (RouteRule, bool) { return RouteRule{Access: RouteInternal}, true }
	for name, tc := range map[string]struct {
		rule          func(*http.Request) (RouteRule, bool)
		method, path  string
		status        int
		waits, stored bool
	}{
		"change":                      {change, "PUT", "/api/v1/budgets/b", 200, true, true},
		"refused change":              {change, "PUT", "/api/v1/budgets/b", 403, false, true},
		"failed change":               {change, "PUT", "/api/v1/budgets/b", 503, false, true},
		"read":                        {change, "GET", "/api/v1/budgets/b", 200, false, false},
		"call":                        {call, "POST", "/api/v1/llm/native/p/v1/chat/completions", 200, false, true},
		"call in the usage ledger":    {call, "POST", "/ap/team/v1/chat/completions", 200, false, false},
		"no such route":               {func(*http.Request) (RouteRule, bool) { return RouteRule{}, false }, "POST", "/nope", 404, false, false},
		"public document":             {func(*http.Request) (RouteRule, bool) { return RouteRule{Access: RoutePublic}, true }, "POST", "/mcp/client-metadata/x", 405, false, false},
		"callback":                    {callback, "POST", "/auth/token-hook", 200, true, true},
		"callback, refused":           {callback, "POST", "/auth/token-hook", 403, false, true},
		"callback without its secret": {callback, "POST", "/auth/token-hook", 401, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := &auditStoreFake{append: takes(time.Second)}
				w := NewAuditWriter(store)
				h := AuditLogWithStore(w, fixedTenantResolver("acme"), tc.rule)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.status)
				}))
				h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil))
				if waits := bubble.Elapsed() > 0; waits != tc.waits {
					t.Errorf("waited %s", bubble.Elapsed())
				}
				w.Close(t.Context())
				if stored := len(store.batches) == 1; stored != tc.stored {
					t.Errorf("stored %v", store.batches)
				}
			})
		})
	}
}
