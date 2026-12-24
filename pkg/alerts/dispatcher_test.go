package alerts

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
)

func TestDispatcherRetriesUntilAcceptedWithOneEventID(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		statuses := []int{503, 429, 408, 200}
		ops := &receiver{answer: func(n int, _ hit, w http.ResponseWriter) { w.WriteHeader(statuses[n-1]) }}
		d := network{"ops": ops}.dispatcher(fixed(hook("ops", "ops")))
		defer d.Close()
		if !d.Enqueue(alert("alrt_1", SeverityWarning)) {
			t.Fatal("not accepted")
		}
		bubble.Pass(time.Hour)
		hits := ops.got()
		if len(hits) != len(statuses) {
			t.Fatalf("requests = %d, want %d", len(hits), len(statuses))
		}
		for i, h := range hits {
			if h.id != "alrt_1" {
				t.Fatalf("the event ID changed between attempts: %+v", hits)
			}
			if i == 0 {
				continue
			}
			if longest := deliveryBackoff.Base << (i - 1); h.at-hits[i-1].at < longest/2 || h.at-hits[i-1].at > longest {
				t.Errorf("attempt %d came %s after the one before, want %s to %s", i+1, h.at-hits[i-1].at, longest/2, longest)
			}
		}
	})
	for _, want := range []string{`msg="alert delivered"`, "tenant_id=acme", "webhook_id=ops", "event=policy.denial", "event_id=alrt_1", "status_code=503", "attempt=1", "attempt=4", "retry_in="} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, logs)
		}
	}
}

func TestDispatcherDoesNotRepeatARefusalAndLogsIt(t *testing.T) {
	for _, status := range []int{301, 400, 401, 403, 404, 410} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			logs := captureLogs(t)
			synctest.Test(t, func(t *testing.T) {
				ops := &receiver{}
				ops.answers(status)
				d := network{"ops": ops}.dispatcher(fixed(hook("ops", "ops")))
				defer d.Close()
				d.Enqueue(alert("alrt_1", SeverityCritical))
				bubble.Pass(time.Hour)
				if n := len(ops.got()); n != 1 {
					t.Fatalf("requests = %d, want 1", n)
				}
			})
			for _, want := range []string{`level=ERROR msg="alert not delivered"`, "webhook_id=ops", fmt.Sprintf("status_code=%d", status), "action="} {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("log lacks %q: %s", want, logs)
				}
			}
		})
	}
}

// An alert is given up after ten attempts, or after 15 minutes when the receiver
// asks for long waits.
func TestDispatcherGivesUp(t *testing.T) {
	for name, tc := range map[string]struct {
		retryAfter string
		attempts   int
	}{
		"after the last attempt":        {"", maxDeliveryAttempts},
		"before it gets too old":        {"3600", int(maxDeliveryAge / deliveryBackoff.Max)},
		"with a wait that is too short": {"1", maxDeliveryAttempts},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			synctest.Test(t, func(t *testing.T) {
				ops := &receiver{answer: func(_ int, _ hit, w http.ResponseWriter) {
					if tc.retryAfter != "" {
						w.Header().Set("Retry-After", tc.retryAfter)
					}
					w.WriteHeader(http.StatusTooManyRequests)
				}}
				d := network{"ops": ops}.dispatcher(fixed(hook("ops", "ops")))
				defer d.Close()
				d.Enqueue(alert("alrt_1", SeverityWarning))
				bubble.Pass(time.Hour)
				hits := ops.got()
				if len(hits) != tc.attempts || hits[len(hits)-1].at >= maxDeliveryAge {
					t.Fatalf("%d attempts, the last after %s, want %d within %s", len(hits), hits[len(hits)-1].at, tc.attempts, maxDeliveryAge)
				}
			})
			if out := logs.String(); strings.Count(out, `msg="alert not delivered"`) != 1 || strings.Count(out, `msg="alert delivery failed"`) != tc.attempts-1 {
				t.Fatalf("log: %s", out)
			}
		})
	}
}

// Alerts that wait behind a receiver that is down get too old as well.
func TestDispatcherSendsNothingOld(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		never := make(chan struct{})
		defer close(never)
		ops := &receiver{answer: func(int, hit, http.ResponseWriter) { <-never }}
		wh := hook("ops", "ops")
		wh.TimeoutMS = MaxTimeoutMS
		d := network{"ops": ops}.dispatcher(fixed(wh))
		defer d.Close()
		for i := range 50 {
			d.Enqueue(alert(fmt.Sprintf("alrt_%d", i), SeverityWarning))
		}
		bubble.Pass(time.Hour)
		if hits := ops.got(); hits[len(hits)-1].at >= maxDeliveryAge {
			t.Fatalf("an alert was sent %s after it was raised", hits[len(hits)-1].at)
		}
	})
	if n := strings.Count(logs.String(), `msg="alert not delivered"`); n != 50 {
		t.Fatalf("%d of 50 lost alerts were logged", n)
	}
}

func TestDispatcherWaitsAsLongAsTheReceiverAsks(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{answer: func(n int, _ hit, w http.ResponseWriter) {
			if n == 1 {
				w.Header().Set("Retry-After", "90")
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		}}
		d := network{"ops": ops}.dispatcher(fixed(hook("ops", "ops")))
		defer d.Close()
		d.Enqueue(alert("alrt_1", SeverityWarning))
		bubble.Pass(time.Hour)
		if hits := ops.got(); len(hits) != 2 || hits[1].at != 90*time.Second {
			t.Fatalf("requests: %+v, want the second after 90s", hits)
		}
	})
}

func TestDispatcherEndsARequestAfterTheWebhooksTimeout(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		never := make(chan struct{})
		defer close(never)
		ops := &receiver{answer: func(n int, _ hit, _ http.ResponseWriter) {
			if n == 1 {
				<-never
			}
		}}
		wh := hook("ops", "ops")
		wh.TimeoutMS = MaxTimeoutMS
		d := network{"ops": ops}.dispatcher(fixed(wh))
		defer d.Close()
		d.Enqueue(alert("alrt_1", SeverityWarning))
		bubble.Pass(time.Hour)
		if hits := ops.got(); len(hits) != 2 || hits[1].at < MaxTimeoutMS*time.Millisecond {
			t.Fatalf("requests: %+v, want a second one after the timeout", hits)
		}
	})
	if !strings.Contains(logs.String(), "reason=timeout") {
		t.Fatalf("log: %s", logs)
	}
}

// The path of a Slack or PagerDuty URL is a credential, and the error of a
// failed connection quotes the URL.
func TestDispatcherLogsNeverHoldTheURLOrTheSecret(t *testing.T) {
	closed := httptest.NewServer(nil)
	closed.Close()
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		wh := hook("ops", "")
		wh.URL = closed.URL + "/services/T000/B000/hush?token=quiet"
		wh.SigningSecretRef = "aiplex-key"
		d := NewDispatcher(fixed(wh), func(context.Context, string, string) (string, error) { return "sssh", nil }, true)
		defer d.Close()
		d.Enqueue(alert("alrt_1", SeverityWarning))
		bubble.Pass(time.Hour)
	})
	out := logs.String()
	if strings.Count(out, "reason=connection_failed") != maxDeliveryAttempts || strings.Count(out, `msg="alert not delivered"`) != 1 {
		t.Fatalf("log: %s", out)
	}
	for _, secret := range []string{"hush", "quiet", "services", "sssh"} {
		if strings.Contains(out, secret) {
			t.Fatalf("log leaks %q:\n%s", secret, out)
		}
	}
}

func TestDispatcherOneFailingAlertDoesNotHoldUpOthers(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{answer: func(_ int, h hit, w http.ResponseWriter) {
			if h.id == "alrt_poison" {
				w.WriteHeader(http.StatusInternalServerError)
			}
		}}
		d := network{"ops": ops}.dispatcher(fixed(hook("ops", "ops")))
		defer d.Close()
		d.Enqueue(alert("alrt_poison", SeverityCritical))
		synctest.Wait()
		for i := range 20 {
			d.Enqueue(alert(fmt.Sprintf("alrt_%d", i), SeverityInfo))
		}
		bubble.Pass(deliveryBackoff.Base)
		if hits := ops.got(); len(hits) < 21 || hits[0].id != "alrt_poison" {
			t.Fatalf("%d requests after the first pause, want all 20 other alerts: %+v", len(hits), hits)
		} else {
			for _, h := range hits[1:21] {
				if h.id == "alrt_poison" {
					t.Fatalf("the refused alert was repeated before the others were sent: %+v", hits)
				}
			}
		}
	})
}

func TestDispatcherSlowWebhookDelaysOnlyItself(t *testing.T) {
	captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		block := make(chan struct{})
		slow, fast := &receiver{answer: func(int, hit, http.ResponseWriter) { <-block }}, &receiver{}
		d := network{"slow": slow, "fast": fast}.dispatcher(fixed(hook("slow", "slow"), hook("fast", "fast")))
		defer d.Close()
		for i := range 5 {
			d.Enqueue(alert(fmt.Sprintf("alrt_%d", i), SeverityWarning))
		}
		synctest.Wait()
		if len(fast.got()) != 5 || len(slow.got()) != 1 {
			t.Fatalf("the fast webhook got %d of 5, the slow one has %d requests open, want 1", len(fast.got()), len(slow.got()))
		}
		close(block)
	})
}

// Alerts that wait behind a failing one follow a correction of the webhook too,
// although they have not been tried yet.
func TestDispatcherReadsTheWebhookBeforeEveryAttempt(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		bad, good := &receiver{}, &receiver{}
		bad.answers(http.StatusServiceUnavailable)
		var current atomic.Pointer[WebhookSpec]
		set := func(host string, enabled bool) {
			wh := hook("ops", host)
			wh.Enabled = enabled
			current.Store(&wh)
		}
		d := network{"bad": bad, "good": good}.dispatcher(func(context.Context, string) ([]WebhookSpec, error) { return []WebhookSpec{*current.Load()}, nil })
		defer d.Close()
		const waiting = 12
		raise := func(name string) {
			for i := range waiting {
				d.Enqueue(alert(fmt.Sprintf("alrt_%s%d", name, i), SeverityWarning))
			}
			synctest.Wait()
		}

		set("bad", true)
		raise("a")
		set("good", true)
		bubble.Pass(time.Minute)
		if len(bad.got()) != 1 || len(good.got()) != waiting {
			t.Fatalf("the corrected URL got %d of %d alerts, the old one %d requests, want 1", len(good.got()), waiting, len(bad.got()))
		}

		set("bad", true)
		raise("b")
		set("bad", false)
		bubble.Pass(time.Hour)
		if len(bad.got()) != 2 {
			t.Fatalf("a webhook that was switched off got %d requests, want the one before", len(bad.got())-1)
		}
	})
	if n := strings.Count(logs.String(), "no longer wants it"); n != 12 {
		t.Fatalf("%d of 12 alerts for the webhook that was switched off were logged: %s", n, logs)
	}
}

func TestDispatcherListingFailureIsRetried(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		ops := &receiver{}
		var calls atomic.Int64
		d := network{"ops": ops}.dispatcher(func(context.Context, string) ([]WebhookSpec, error) {
			if calls.Add(1) <= 3 {
				return nil, errors.New("database is down")
			}
			return []WebhookSpec{hook("ops", "ops")}, nil
		})
		defer d.Close()
		d.Enqueue(alert("alrt_1", SeverityWarning))
		bubble.Pass(time.Minute)
		if n := len(ops.got()); n != 1 {
			t.Fatalf("requests = %d, want 1", n)
		}
	})
	if n := strings.Count(logs.String(), "reason=webhook_lookup_failed"); n != 3 {
		t.Fatalf("lookup failures logged = %d, want 3", n)
	}
}

func TestDispatcherFullQueueKeepsTheMostSevere(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		block := make(chan struct{})
		d := network{}.dispatcher(func(ctx context.Context, _ string) ([]WebhookSpec, error) {
			select {
			case <-block:
			case <-ctx.Done():
			}
			return nil, nil
		})
		defer d.Close()
		d.Enqueue(alert("alrt_first", SeverityWarning))
		synctest.Wait() // the worker has taken it
		if !d.Enqueue(alert("alrt_critical", SeverityCritical)) {
			t.Fatal("critical refused")
		}
		required := alert("alrt_approval", SeverityWarning)
		required.Type = EventApprovalRequired
		d.Enqueue(required)
		for i := range 2 * MaxQueueSize {
			if !d.Enqueue(alert(fmt.Sprintf("alrt_%d", i), SeverityWarning)) {
				t.Fatalf("event %d refused, the oldest of the flood should go", i)
			}
		}
		d.mu.Lock()
		kept := map[string]bool{}
		for _, p := range d.lanes[laneKey{}].pending {
			kept[p.ev.ID] = true
		}
		n := d.pending
		d.mu.Unlock()
		if n != MaxQueueSize || !kept["alrt_critical"] || !kept["alrt_approval"] {
			t.Fatalf("pending = %d, critical kept = %t, approval kept = %t", n, kept["alrt_critical"], kept["alrt_approval"])
		}
		close(block)
	})
	if got := strings.Count(logs.String(), "reason=queue_full"); got != MaxQueueSize+2 {
		t.Fatalf("drops logged = %d, want %d", got, MaxQueueSize+2)
	}
}

func TestDispatcherProcessBoundHitsTheLongestBacklog(t *testing.T) {
	captureLogs(t)
	d := network{}.dispatcher(nil)
	defer d.Close()
	d.mu.Lock()
	for i := range maxPendingDeliveries / MaxQueueSize {
		l := &lane{working: true}
		for range MaxQueueSize {
			l.pending = append(l.pending, &delivery{ev: alert("alrt_down", SeverityWarning), raised: bubble.Start})
		}
		d.lanes[laneKey{"acme", fmt.Sprint("down", i)}] = l
		d.pending += len(l.pending)
	}
	healthy := laneKey{"acme", "healthy"}
	d.lanes[healthy] = &lane{working: true}
	d.mu.Unlock()
	if !d.add(healthy, &delivery{ev: alert("alrt_h", SeverityInfo), raised: bubble.Start}) {
		t.Fatal("a webhook without a backlog lost its alert to the backlog of others")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending != maxPendingDeliveries || len(d.lanes[healthy].pending) != 1 {
		t.Fatalf("pending = %d", d.pending)
	}
}

func TestDispatcherCloseSendsWhatIsLeftAndLogsTheRest(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		bad, good := &receiver{}, &receiver{answer: func(int, hit, http.ResponseWriter) { bubble.Pass(100 * time.Millisecond) }}
		bad.answers(http.StatusServiceUnavailable)
		d := network{"good": good, "bad": bad}.dispatcher(fixed(hook("good", "good"), hook("bad", "bad")))
		for i := range 10 {
			d.Enqueue(alert(fmt.Sprintf("alrt_%d", i), SeverityWarning))
		}
		synctest.Wait()
		d.Close()
		if took := bubble.Elapsed(); took != time.Second {
			t.Fatalf("Close took %s, want the second that ten alerts take", took)
		}
		if n := len(good.got()); n != 10 {
			t.Fatalf("the good webhook got %d of 10", n)
		}
		if n := len(bad.got()); n != 2 {
			t.Fatalf("the bad webhook got %d requests, want one before and one during Close", n)
		}
		if d.Enqueue(alert("alrt_late", SeverityWarning)) {
			t.Fatal("accepted after Close")
		}
	})
	if n := strings.Count(logs.String(), "reason=shutdown"); n != 11 {
		t.Fatalf("dropped alerts logged = %d, want the ten of the bad webhook and the late one", n)
	}
}

func TestDispatcherShutdownIsBounded(t *testing.T) {
	const limit = 5 * time.Second
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		block := make(chan struct{})
		defer close(block)
		stuck := &receiver{answer: func(int, hit, http.ResponseWriter) { <-block }}
		wh := hook("stuck", "stuck")
		wh.TimeoutMS = MaxTimeoutMS
		d := network{"stuck": stuck}.dispatcher(fixed(wh))
		d.Enqueue(alert("alrt_1", SeverityWarning))
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), limit)
		defer cancel()
		d.Shutdown(ctx)
		if took := bubble.Elapsed(); took != limit {
			t.Fatalf("Shutdown took %s, want %s", took, limit)
		}
	})
	if !strings.Contains(logs.String(), "reason=shutdown") {
		t.Fatalf("log: %s", logs)
	}
}

func TestDispatcherAllowsTheLongestTimeout(t *testing.T) {
	d := NewDispatcher(nil, nil, false)
	defer d.Close()
	c, _, _, err := d.clientForOrigin("https://hooks.example.com", "https://hooks.example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	if c.Timeout < MaxTimeoutMS*time.Millisecond {
		t.Fatalf("client timeout %s is shorter than the longest webhook timeout", c.Timeout)
	}
}

func TestDispatcherReportsUnregisteredTypes(t *testing.T) {
	logs := captureLogs(t)
	d := NewDispatcher(nil, nil, false)
	defer d.Close()
	ev := alert("alrt_1", SeverityWarning)
	ev.Type = "budget.vanished"
	if d.Enqueue(ev) || NewDeduplicatingSink(d, time.Minute).Enqueue(ev) {
		t.Fatal("accepted an alert nobody can subscribe to")
	}
	if n := strings.Count(logs.String(), "unregistered alert event type"); n != 2 {
		t.Fatalf("log: %s", logs)
	}
}
