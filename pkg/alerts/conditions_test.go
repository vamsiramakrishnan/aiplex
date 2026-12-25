package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// cluster is what replicas share: the store, the webhooks and the conditions.
type cluster struct {
	network
	store    resources.Store
	mu       sync.Mutex
	hooks    []WebhookSpec
	standing []Condition
}

func (c *cluster) set(hooks []WebhookSpec, standing ...Condition) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hooks, c.standing = hooks, standing
}

// start runs n replicas until stop. A tenant sent to changed is checked at once
// by one of them.
func (c *cluster) start(n int) (changed chan<- string, stop func()) {
	signal := make(chan string)
	var closers []func()
	for range n {
		d := c.dispatcher(func(context.Context, string) ([]WebhookSpec, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			return slices.Clone(c.hooks), nil
		})
		conditions := StartConditions(ConditionConfig{
			Dispatcher: d, Store: c.store, Tenants: []string{"acme"}, Changed: signal,
			Types: []string{EventProviderLimitExpiry, EventQuotaBindingExposure, EventUnknownExposure},
			Read: func(context.Context, string) ([]Condition, error) {
				c.mu.Lock()
				defer c.mu.Unlock()
				return slices.Clone(c.standing), nil
			},
		})
		closers = append(closers, func() { conditions.Close(); d.Close() })
	}
	return signal, func() {
		for _, f := range closers {
			f()
		}
	}
}

func (c *cluster) record(t *testing.T) (rec deliveryRecord) {
	t.Helper()
	stored, err := c.store.Get(t.Context(), "acme", DeliveryKind, "ops")
	if err == nil {
		err = json.Unmarshal(stored.Spec, &rec)
	}
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func (c *cluster) write(t *testing.T, rec deliveryRecord) {
	t.Helper()
	raw, err := json.Marshal(rec)
	if err == nil {
		_, err = c.store.Put(t.Context(), resources.Record{TenantID: "acme", Kind: DeliveryKind, ID: "ops", Spec: raw}, 0)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func expiry(binding, state string) Condition {
	severity := SeverityWarning
	if state == "expired" {
		severity = SeverityCritical
	}
	return Condition{
		State: state + "/2027-01-01",
		Event: Event{Type: EventProviderLimitExpiry, TenantID: "acme", Severity: severity, Title: "t", Summary: "s", ResourceKind: "provider-limit", ResourceID: binding, Reason: state},
	}
}

func TestConditionsReachAWebhookOnceForAllReplicasAndRestarts(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{}
		c := &cluster{network: network{"ops": ops}, store: resources.NewMemoryStore()}
		c.set([]WebhookSpec{hook("ops", "ops")}, expiry("b0", "expiring"), expiry("b1", "expiring"), expiry("b2", "expiring"), expiry("b3", "expiring"))
		for restart := range 3 {
			_, stop := c.start(3)
			bubble.Pass(time.Hour)
			stop()
			if n := len(ops.got()); n != 4 {
				t.Fatalf("after start %d: %d requests, want 4", restart+1, n)
			}
		}
		// The same evidence expires: another state, another alert.
		c.set(c.hooks, expiry("b0", "expired"), expiry("b1", "expiring"), expiry("b2", "expiring"), expiry("b3", "expiring"))
		_, stop := c.start(2)
		bubble.Pass(time.Hour)
		stop()
		if hits := ops.got(); len(hits) != 5 || hits[4].severity != SeverityCritical {
			t.Fatalf("requests: %+v", hits)
		}
	})
}

func TestConditionsRefusedAlertsAreOfferedUntilTheReceiverIsFixed(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{}
		ops.answers(http.StatusUnauthorized)
		c := &cluster{network: network{"ops": ops}, store: resources.NewMemoryStore()}
		c.set([]WebhookSpec{hook("ops", "ops")}, expiry("b1", "expiring"), expiry("b2", "expired"), expiry("b3", "expiring"))
		_, stop := c.start(3)
		defer stop()
		bubble.Pass(4 * time.Hour)
		hits := ops.got()
		// After 0, 1, 3, 7 and 15 minutes, and then every 15 or 16 minutes.
		if n := len(hits); n < 18 || n > 20 {
			t.Fatalf("%d requests in four hours to a receiver that answers 401, want about 19", n)
		}
		if hits[0].severity != SeverityCritical {
			t.Fatalf("the most severe alert was not first: %+v", hits[0])
		}
		ops.answers(http.StatusOK)
		bubble.Pass(conditionBackoff.Max + conditionInterval)
		seen := map[string]bool{}
		for _, h := range ops.got()[len(hits):] {
			seen[h.id] = true
		}
		if len(ops.got()) != len(hits)+3 || len(seen) != 3 {
			t.Fatalf("after the fix: %+v, want each alert once", ops.got()[len(hits):])
		}
	})
	if out := logs.String(); !strings.Contains(out, `level=ERROR msg="alert not delivered"`) || !strings.Contains(out, "status_code=401") {
		t.Fatalf("log: %.400s", out)
	}
}

// A replica that dies while it holds the claim delays the alert, and the next one
// sends the same alert.
func TestConditionsDeadReplicaIsReplacedAndTheAlertStays(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{}
		c := &cluster{network: network{"ops": ops}, store: resources.NewMemoryStore()}
		c.set([]WebhookSpec{hook("ops", "ops")}, expiry("b1", "expired"))
		raised := bubble.Start.Add(-time.Hour)
		c.write(t, deliveryRecord{Target: targetOf(c.hooks[0]), Owner: "dead", LeaseUntil: bubble.Start.Add(conditionLease),
			Conditions: map[string]conditionRecord{c.standing[0].key(): {RaisedAt: raised, Attempts: 1}}})
		_, stop := c.start(1)
		defer stop()
		bubble.Pass(conditionLease + conditionInterval)
		if hits := ops.got(); len(hits) != 1 || hits[0].at < conditionLease || hits[0].id != c.standing[0].eventID("acme", raised) || !hits[0].raised.Equal(raised) {
			t.Fatalf("requests: %+v, want the alert of the dead replica once after %s", hits, conditionLease)
		}
	})
}

// Every attempt carries the same ID and time. A later occurrence is another alert,
// also when the record no longer knows the first one.
func TestConditionsAttemptsShareAnAlertAndOccurrencesDoNot(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{}
		ops.answers(http.StatusServiceUnavailable)
		c := &cluster{network: network{"ops": ops}, store: resources.NewMemoryStore()}
		exposure := Condition{State: "standing", Repeat: time.Hour, Event: Event{Type: EventUnknownExposure, TenantID: "acme", Severity: SeverityWarning, Title: "t", Summary: "s", ResourceKind: "quota", ResourceID: "unknown-exposure"}}
		c.set([]WebhookSpec{hook("ops", "ops")}, exposure)
		_, stop := c.start(2)
		defer stop()
		bubble.Pass(10 * time.Minute)
		refused := ops.got()
		if len(refused) != 4 {
			t.Fatalf("%d attempts in ten minutes, want 4", len(refused))
		}
		ops.answers(http.StatusOK)
		bubble.Pass(10 * time.Minute)
		first := ops.got()
		for _, h := range first {
			if h.id != first[0].id || !h.raised.Equal(bubble.Start) {
				t.Fatalf("the attempts differ: %+v", first)
			}
		}
		c.set(c.hooks) // it ends
		bubble.Pass(2 * conditionMemory)
		c.set(c.hooks, expiry("b1", "expired")) // another alert, and the record forgets the first
		bubble.Pass(time.Hour)
		if _, known := c.record(t).Conditions[exposure.key()]; known {
			t.Fatal("the first occurrence is still in the record")
		}
		c.set(c.hooks, expiry("b1", "expired"), exposure)
		bubble.Pass(2 * conditionInterval)
		all := ops.got()
		if len(all) != len(first)+2 || all[len(all)-1].event != EventUnknownExposure || all[len(all)-1].id == first[0].id {
			t.Fatalf("requests: %+v, want the second occurrence with another ID", all)
		}
	})
}

func TestConditionsNewWebhookAndNewTargetGetWhatStands(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		first, second := &receiver{}, &receiver{}
		c := &cluster{network: network{"first": first, "second": second}, store: resources.NewMemoryStore()}
		stands := expiry("b1", "expired")
		c.set(nil, stands)
		_, stop := c.start(1)
		defer stop()
		bubble.Pass(time.Hour)
		c.set([]WebhookSpec{hook("ops", "first")}, stands)
		bubble.Pass(2 * conditionInterval)
		if n := len(first.got()); n != 1 {
			t.Fatalf("a webhook created after the condition got %d alerts", n)
		}
		c.set([]WebhookSpec{hook("ops", "second")}, stands)
		bubble.Pass(time.Hour)
		if len(first.got()) != 1 || len(second.got()) != 1 {
			t.Fatalf("after the change of the URL: first = %d, second = %d", len(first.got()), len(second.got()))
		}
	})
}

func TestConditionsSwitchedOffWebhookGetsWhatItMissed(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{}
		c := &cluster{network: network{"ops": ops}, store: resources.NewMemoryStore()}
		c.set([]WebhookSpec{hook("ops", "ops")}, expiry("b1", "expired"))
		_, stop := c.start(1)
		defer stop()
		bubble.Pass(time.Hour)
		off := hook("ops", "ops")
		off.Enabled = false
		c.set([]WebhookSpec{off}, expiry("b1", "expired"), expiry("b2", "expired"))
		bubble.Pass(time.Hour)
		if n := len(ops.got()); n != 1 {
			t.Fatalf("a webhook that is switched off got %d alerts", n-1)
		}
		c.set([]WebhookSpec{hook("ops", "ops")}, expiry("b1", "expired"), expiry("b2", "expired"))
		bubble.Pass(time.Hour)
		if n := len(ops.got()); n != 2 {
			t.Fatalf("after it was switched on: %d alerts in all, want the one before and the one that it missed", n)
		}
	})
}

// A webhook that is deleted and created again is a new one, however short the time
// between the two.
func TestConditionsRecreatedWebhookGetsWhatStands(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{}
		c := &cluster{network: network{"ops": ops}, store: resources.NewMemoryStore()}
		c.set([]WebhookSpec{hook("ops", "ops")}, expiry("b1", "expired"))
		_, stop := c.start(2)
		defer stop()
		bubble.Pass(time.Hour)
		for range 2 { // the second time there is no record
			if err := ForgetDeliveries(t.Context(), c.store, "acme", "ops"); err != nil {
				t.Fatal(err)
			}
		}
		bubble.Pass(2 * conditionInterval)
		if n := len(ops.got()); n != 2 {
			t.Fatalf("%d alerts, want one for each of the two webhooks", n)
		}
	})
}

func TestConditionsRepeatOncePerInterval(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{}
		c := &cluster{network: network{"ops": ops}, store: resources.NewMemoryStore()}
		c.set([]WebhookSpec{hook("ops", "ops")}, Condition{State: "standing", Repeat: time.Hour, Event: Event{Type: EventUnknownExposure, TenantID: "acme", Severity: SeverityWarning, Title: "t", Summary: "s", ResourceKind: "quota", ResourceID: "unknown-exposure"}})
		_, stop := c.start(3)
		defer stop()
		bubble.Pass(3*time.Hour - time.Second)
		hits := ops.got()
		if len(hits) != 3 {
			t.Fatalf("%d alerts in three hours, want 3", len(hits))
		}
		if hits[0].id == hits[1].id || hits[1].id == hits[2].id {
			t.Fatalf("a repeated alert needs a new ID: %+v", hits)
		}
	})
}

func TestConditionsFreshChangeIgnoresThePause(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{}
		ops.answers(http.StatusServiceUnavailable)
		c := &cluster{network: network{"ops": ops}, store: resources.NewMemoryStore()}
		c.set([]WebhookSpec{hook("ops", "ops")}, expiry("b1", "expiring"))
		changed, stop := c.start(1)
		defer stop()
		bubble.Pass(time.Hour + time.Second)
		ops.answers(http.StatusOK)
		before := len(ops.got())
		c.set(c.hooks, expiry("b1", "expiring"), expiry("b2", "expired"))
		changed <- "acme"
		synctest.Wait()
		if after := ops.got()[before:]; len(after) != 2 || after[0].severity != SeverityCritical {
			t.Fatalf("a fresh change was not offered at once: %+v", after)
		}
	})
}

// A receiver that limits its rate gets the alerts at its own pace.
func TestConditionsKeepToTheReceiversPace(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{answer: func(n int, _ hit, w http.ResponseWriter) {
			if n%2 == 0 {
				w.Header().Set("Retry-After", "5")
				w.WriteHeader(http.StatusTooManyRequests)
			}
		}}
		c := &cluster{network: network{"ops": ops}, store: resources.NewMemoryStore()}
		c.set([]WebhookSpec{hook("ops", "ops")}, expiry("b1", "expired"), expiry("b2", "expired"), expiry("b3", "expired"))
		_, stop := c.start(2)
		defer stop()
		bubble.Pass(time.Hour)
		if hits := ops.got(); len(hits) != 5 || hits[4].at != 10*time.Second {
			t.Fatalf("requests: %+v, want three alerts and two refusals in ten seconds", hits)
		}
	})
}

// One that only ever asks for another second is treated like one that is down.
func TestConditionsReceiverThatNeverAcceptsIsNotAskedAllTheTime(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{answer: func(_ int, _ hit, w http.ResponseWriter) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		}}
		c := &cluster{network: network{"ops": ops}, store: resources.NewMemoryStore()}
		c.set([]WebhookSpec{hook("ops", "ops")}, expiry("b1", "expired"), expiry("b2", "expired"))
		_, stop := c.start(2)
		defer stop()
		bubble.Pass(4 * time.Hour)
		// Two requests after 0, 1, 3, 7 and 15 minutes, and then every 15 or 16 minutes.
		if n := len(ops.got()); n < 36 || n > 40 {
			t.Fatalf("%d requests in four hours, want about 38", n)
		}
	})
}

func TestConditionsClockFarAheadDoesNotSilenceAlerts(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{}
		c := &cluster{network: network{"ops": ops}, store: resources.NewMemoryStore()}
		repeated := expiry("b2", "expired")
		repeated.Repeat = time.Hour
		c.set([]WebhookSpec{hook("ops", "ops")}, expiry("b1", "expired"), repeated)
		wrong := bubble.Start.AddDate(1, 0, 0)
		c.write(t, deliveryRecord{Target: targetOf(c.hooks[0]), Owner: "x", LeaseUntil: wrong, RetryAt: wrong,
			Conditions: map[string]conditionRecord{repeated.key(): {AcceptedAt: wrong}}})
		_, stop := c.start(1)
		defer stop()
		bubble.Pass(time.Minute)
		if n := len(ops.got()); n != 2 {
			t.Fatalf("%d requests, want 2", n)
		}
	})
}

// unreachable is a store whose writes fail while down is set.
type unreachable struct {
	resources.Store
	down atomic.Bool
}

func (s *unreachable) Put(ctx context.Context, r resources.Record, expected uint64) (resources.Record, error) {
	if s.down.Load() {
		return resources.Record{}, errors.New("database is down")
	}
	return s.Store.Put(ctx, r, expected)
}

func TestConditionsStoreOutageSendsNothingUnclaimed(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops, store := &receiver{}, &unreachable{Store: resources.NewMemoryStore()}
		store.down.Store(true)
		c := &cluster{network: network{"ops": ops}, store: store}
		c.set([]WebhookSpec{hook("ops", "ops")}, expiry("b1", "expired"))
		_, stop := c.start(2)
		defer stop()
		bubble.Pass(time.Hour + time.Second)
		if n := len(ops.got()); n != 0 {
			t.Fatalf("%d requests without a claim", n)
		}
		store.down.Store(false)
		bubble.Pass(conditionInterval)
		if n := len(ops.got()); n != 1 {
			t.Fatalf("%d requests after the store came back, want 1", n)
		}
	})
	if !strings.Contains(logs.String(), "could not be claimed") {
		t.Fatalf("log: %s", logs)
	}
}

func TestConditionsForgetOnlyWhatIsOldAndCompletelyRead(t *testing.T) {
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	stands := expiry("b1", "expired")
	rec := deliveryRecord{Conditions: map[string]conditionRecord{
		stands.key(): {AcceptedAt: now.AddDate(0, -1, 0)},
		"recent":     {AcceptedAt: now.Add(-time.Hour)},
		"old":        {AcceptedAt: now.Add(-25 * time.Hour)},
	}}
	rec.forget([]Condition{stands}, now)
	if len(rec.Conditions) != 2 || rec.Conditions["old"] != (conditionRecord{}) {
		t.Fatalf("kept %v", rec.Conditions)
	}
}

// A replica stops while the receiver has the second of three alerts. The answer
// still counts if it comes soon. The third alert is left to another replica.
func TestConditionsCloseGivesUpTheClaim(t *testing.T) {
	for name, tc := range map[string]struct {
		answer, closed time.Duration
		accepted       []bool
	}{
		"the answer is under way": {answer: time.Second, closed: time.Second, accepted: []bool{true, true, false}},
		"no answer":               {answer: time.Hour, closed: closeGrace, accepted: []bool{true, false, false}},
	} {
		t.Run(name, func(t *testing.T) {
			captureLogs(t)
			synctest.Test(t, func(t *testing.T) {
				ops := &receiver{answer: func(n int, _ hit, _ http.ResponseWriter) {
					if n == 2 {
						bubble.Take(tc.answer)
					}
				}}
				defer bubble.Pass(tc.answer) // the receiver has to end before the bubble does
				c := &cluster{network: network{"ops": ops}, store: resources.NewMemoryStore()}
				c.set([]WebhookSpec{hook("ops", "ops")}, expiry("b1", "expired"), expiry("b2", "expiring"), expiry("b3", "expiring"))
				_, stop := c.start(1)
				synctest.Wait()
				if rec := c.record(t); len(ops.got()) != 2 || rec.Owner == "" || !rec.Conditions[c.standing[1].key()].RaisedAt.Equal(bubble.Start) {
					t.Fatalf("%d requests while the record says %+v", len(ops.got()), rec)
				}
				stop()
				rec := c.record(t)
				if took := bubble.Elapsed(); took != tc.closed || rec.Owner != "" || !rec.LeaseUntil.IsZero() {
					t.Errorf("closed after %s, want %s, with the record %+v", took, tc.closed, rec)
				}
				for i, want := range tc.accepted {
					if state := rec.Conditions[c.standing[i].key()]; state.AcceptedAt.IsZero() == want {
						t.Errorf("alert %d: accepted at %s, want accepted: %t", i, state.AcceptedAt, want)
					}
				}
			})
		})
	}
}

// A webhook's record stays far below the 1 MiB that a resource may have, also with
// the 256 limits that a quota file can hold in all their states and with every
// time that an entry can hold.
func TestConditionsRecordStaysSmall(t *testing.T) {
	rec := deliveryRecord{Target: targetOf(hook("ops", "ops")), Conditions: map[string]conditionRecord{}}
	for i := range 256 {
		for _, state := range []string{"expiring", "expired"} {
			at := bubble.Start.Add(time.Nanosecond)
			rec.Conditions[expiry(fmt.Sprint(i), state).key()] = conditionRecord{AcceptedAt: at, RaisedAt: at, Attempts: 100}
		}
	}
	if raw, err := json.Marshal(rec); err != nil || len(raw) > 128<<10 {
		t.Fatalf("%d bytes, %v", len(raw), err)
	}
}
