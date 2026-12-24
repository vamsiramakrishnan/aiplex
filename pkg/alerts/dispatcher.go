package alerts

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

const (
	maxAlertCachedClients = 256
	// maxPendingDeliveries bounds the memory of all lanes together. An alert is
	// typically about 1 KiB and at most about 8 KiB.
	maxPendingDeliveries = 4096
	// maxConcurrentSends bounds open connections and lookups in the database. A
	// webhook uses one place at a time.
	maxConcurrentSends = 16
	// An alert is given up after either bound. The waits below add up to about
	// ten minutes, which covers a receiver that is redeployed.
	maxDeliveryAttempts = 10
	maxDeliveryAge      = 15 * time.Minute
	lookupTimeout       = 5 * time.Second
	// closeTimeout fits the 15 seconds a pod has left after draining requests.
	closeTimeout = 5 * time.Second
)

var deliveryBackoff = retry.Backoff{Base: 2 * time.Second, Max: 5 * time.Minute, Jitter: retry.EqualJitter}

// Reasons of a delivery that did not succeed. They appear in log lines.
const (
	reasonHTTPStatus      = "http_status"
	reasonTimeout         = "timeout"
	reasonConnection      = "connection_failed"
	reasonEndpointBlocked = "endpoint_blocked"
	reasonSecret          = "secret_unavailable"
	reasonLookup          = "webhook_lookup_failed"
	reasonInvalid         = "invalid_alert"
	reasonQueueFull       = "queue_full"
	reasonShutdown        = "shutdown"
	reasonTooOld          = "too_old"
)

// laneKey names the webhook a lane belongs to. The zero key is the intake: its
// deliveries are alerts whose webhooks have not been looked up yet.
type laneKey struct{ tenant, webhook string }

type delivery struct {
	ev       Event
	raised   time.Time
	attempts int
	last     attempt // the latest failure, for the log line that gives up
}

// byUrgency orders deliveries: fewest attempts, most severe, oldest. Attempts
// come first so that one alert a receiver keeps refusing cannot hold up others.
func byUrgency(a, b *delivery) int {
	return cmp.Or(
		cmp.Compare(a.attempts, b.attempts),
		cmp.Compare(severityRank(b.ev.Severity), severityRank(a.ev.Severity)),
		a.raised.Compare(b.raised),
	)
}

// lane holds the deliveries of one webhook. One goroutine works on it while it
// is not empty, so a webhook that is slow or down delays only itself.
type lane struct {
	pending []*delivery
	working bool
}

// victim is the delivery to give up when there is no room: the oldest one of
// the most frequent type within the lowest severity. A flood of one alert type
// therefore displaces itself and never a more severe alert.
func (l *lane) victim() int {
	lowest := severityRank(SeverityCritical)
	for _, p := range l.pending {
		lowest = min(lowest, severityRank(p.ev.Severity))
	}
	count := map[string]int{}
	for _, p := range l.pending {
		if severityRank(p.ev.Severity) == lowest {
			count[p.ev.Type]++
		}
	}
	best := -1
	for i, p := range l.pending {
		if severityRank(p.ev.Severity) != lowest {
			continue
		}
		if best < 0 || cmp.Or(cmp.Compare(count[l.pending[best].ev.Type], count[p.ev.Type]), p.raised.Compare(l.pending[best].raised)) < 0 {
			best = i
		}
	}
	return best
}

// Dispatcher delivers alerts to webhooks in the background. It keeps them in
// memory: each is tried up to maxDeliveryAttempts times within maxDeliveryAge,
// always with the same event ID, and every alert that is given up is logged and
// counted. Destinations are checked by endpointpolicy.
type Dispatcher struct {
	lister           WebhookLister
	resolveSecret    SecretResolver
	allowDevLoopback bool
	client           *http.Client
	clientsMu        sync.Mutex
	clients          map[string]*http.Client

	sends chan struct{}

	mu      sync.Mutex
	lanes   map[laneKey]*lane
	pending int
	closed  bool
	workers sync.WaitGroup

	closeOnce sync.Once
	// open ends when Close begins and cuts the waits between attempts short.
	// alive ends when Close runs out of time and aborts requests in flight.
	open, alive context.Context
	stop, kill  context.CancelFunc
}

// NewDispatcher creates a dispatcher. Close it to release its goroutines.
func NewDispatcher(lister WebhookLister, resolveSecret SecretResolver, allowDevLoopback bool) *Dispatcher {
	d := &Dispatcher{
		lister:           lister,
		resolveSecret:    resolveSecret,
		allowDevLoopback: allowDevLoopback,
		clients:          make(map[string]*http.Client),
		sends:            make(chan struct{}, maxConcurrentSends),
		lanes:            make(map[laneKey]*lane),
	}
	d.open, d.stop = context.WithCancel(context.Background())
	d.alive, d.kill = context.WithCancel(context.Background())
	return d
}

// Enqueue accepts an alert without blocking the caller. It reports false when
// the alert is not a valid event, when there is no room for it, or when the
// dispatcher is closed; each of these is logged.
func (d *Dispatcher) Enqueue(ev Event) bool {
	if d == nil {
		return false
	}
	ev = cloneEvent(ev)
	if ev.ID == "" {
		ev.ID = NewEventID()
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if err := ev.validate(); err != nil {
		refuse(ev, err)
		return false
	}
	return d.add(laneKey{}, &delivery{ev: ev, raised: time.Now()})
}

// add puts a delivery into a lane and starts the lane's worker when none runs.
// It reports whether the delivery itself was kept.
func (d *Dispatcher) add(key laneKey, item *delivery) bool {
	d.mu.Lock()
	if d.closed && key == (laneKey{}) {
		d.mu.Unlock()
		d.dropped(key, item, reasonShutdown)
		return false
	}
	l := d.lanes[key]
	if l == nil {
		l = &lane{}
		d.lanes[key] = l
	}
	l.pending = append(l.pending, item)
	d.pending++
	var lost *delivery
	lostKey := key
	if full := l; len(l.pending) > MaxQueueSize || d.pending > maxPendingDeliveries {
		if len(l.pending) <= MaxQueueSize {
			// The process is full, not this lane: the longest backlog pays.
			for k, other := range d.lanes {
				if len(other.pending) > len(full.pending) {
					full, lostKey = other, k
				}
			}
		}
		i := full.victim()
		lost = full.pending[i]
		full.pending = slices.Delete(full.pending, i, i+1)
		d.pending--
	}
	if !l.working {
		l.working = true
		d.workers.Add(1)
		go d.work(key, l)
	}
	d.mu.Unlock()
	if lost != nil {
		d.dropped(lostKey, lost, reasonQueueFull)
	}
	return lost != item
}

// next takes the most urgent delivery out of the lane. It gives up those that
// are too old and ends the lane when nothing is left.
func (d *Dispatcher) next(key laneKey, l *lane) *delivery {
	d.mu.Lock()
	now := time.Now()
	var late []*delivery
	l.pending = slices.DeleteFunc(l.pending, func(p *delivery) bool {
		if now.Sub(p.raised) < maxDeliveryAge {
			return false
		}
		late = append(late, p)
		return true
	})
	d.pending -= len(late)
	var item *delivery
	if len(l.pending) > 0 {
		item = slices.MinFunc(l.pending, byUrgency)
		l.pending = slices.DeleteFunc(l.pending, func(p *delivery) bool { return p == item })
		d.pending--
	} else {
		l.working = false
		delete(d.lanes, key)
	}
	d.mu.Unlock()
	for _, p := range late {
		if p.last.reason == "" {
			p.last.reason = reasonTooOld
		}
		d.gaveUp(key, p)
	}
	return item
}

func (d *Dispatcher) work(key laneKey, l *lane) {
	defer d.workers.Done()
	failures := 0 // in a row, for this webhook
	for {
		item := d.next(key, l)
		if item == nil {
			return
		}
		item.attempts++
		if key == (laneKey{}) {
			item.last = d.fanOut(item)
		} else {
			item.last = d.deliver(key, item)
		}
		if !item.last.retryable {
			failures = 0
			if item.last.reason != "" {
				d.gaveUp(key, item)
			}
			continue
		}
		if d.open.Err() != nil {
			d.abandon(key, l, item)
			return
		}
		failures++
		wait := max(deliveryBackoff.Delay(failures), item.last.retryAfter)
		if item.attempts >= maxDeliveryAttempts || time.Since(item.raised)+wait >= maxDeliveryAge {
			d.gaveUp(key, item)
		} else {
			d.failed(key, item, wait)
			d.add(key, item)
		}
		_ = retry.Sleep(d.open, wait)
	}
}

// abandon drops item and whatever else the lane holds when the process stops.
func (d *Dispatcher) abandon(key laneKey, l *lane, item *delivery) {
	d.mu.Lock()
	left := append([]*delivery{item}, l.pending...)
	d.pending -= len(l.pending)
	l.pending, l.working = nil, false
	delete(d.lanes, key)
	d.mu.Unlock()
	for _, p := range left {
		d.dropped(key, p, reasonShutdown)
	}
}

// fanOut looks the tenant's webhooks up and gives each subscribed one its own
// delivery.
func (d *Dispatcher) fanOut(item *delivery) attempt {
	if d.lister == nil {
		return attempt{}
	}
	webhooks, err := d.webhooks(d.alive, item.ev.TenantID)
	if err != nil {
		return attempt{reason: reasonLookup, retryable: true, err: err}
	}
	for _, wh := range webhooks {
		if wh.Subscribes(item.ev.Type, item.ev.BudgetID) {
			d.add(laneKey{item.ev.TenantID, wh.ID}, &delivery{ev: item.ev, raised: item.raised})
		}
	}
	return attempt{}
}

func (d *Dispatcher) webhooks(ctx context.Context, tenant string) ([]WebhookSpec, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	return d.lister(ctx, tenant)
}

// deliver makes one attempt as soon as one of the maxConcurrentSends places is
// free. Every attempt reads the webhook, because an alert can have waited for
// minutes behind others: a corrected URL or secret takes effect at once, and a
// webhook that was deleted or switched off gets nothing more.
func (d *Dispatcher) deliver(key laneKey, item *delivery) attempt {
	select {
	case d.sends <- struct{}{}:
		defer func() { <-d.sends }()
	case <-d.alive.Done():
		return attempt{reason: reasonShutdown, retryable: true}
	}
	webhooks, err := d.webhooks(d.alive, key.tenant)
	if err != nil {
		return attempt{reason: reasonLookup, retryable: true, err: err}
	}
	i := slices.IndexFunc(webhooks, func(wh WebhookSpec) bool { return wh.ID == key.webhook })
	if i < 0 || !webhooks[i].Subscribes(item.ev.Type, item.ev.BudgetID) {
		slog.Info("alert not sent, the webhook no longer wants it", "tenant_id", key.tenant, "webhook_id", key.webhook, "event", item.ev.Type, "event_id", item.ev.ID)
		return attempt{}
	}
	got := d.send(d.alive, webhooks[i], item.ev)
	if got.res.Delivered {
		logDelivery(slog.LevelInfo, "alert delivered", telemetry.AlertDelivered, key, item.ev, item.attempts, got, "duration_ms", got.res.DurationMS)
	}
	return got
}

// attempt is what one try taught us. An empty reason means there is nothing
// more to do for this delivery.
type attempt struct {
	res        DeliveryResult
	reason     string
	retryable  bool
	retryAfter time.Duration
	err        error // safe to log: never contains the URL
}

// send performs one POST. Only its result decides whether another try makes
// sense: no answer, 408, 429 and 5xx may pass; any other status is a refusal
// that a repetition does not change.
func (d *Dispatcher) send(ctx context.Context, wh WebhookSpec, ev Event) attempt {
	start := time.Now()
	out := attempt{res: DeliveryResult{WebhookID: wh.ID, EventID: ev.ID}}
	fail := func(reason, text string, retryable bool, err error) attempt {
		out.res.DurationMS = time.Since(start).Milliseconds()
		out.res.Error, out.reason, out.retryable, out.err = text, reason, retryable, err
		return out
	}
	u, err := url.Parse(wh.URL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fail(reasonEndpointBlocked, "invalid webhook URL", false, errors.New("invalid webhook URL"))
	}
	payload, err := FormatPayload(wh.Format, ev)
	if err != nil {
		return fail(reasonInvalid, "failed to format payload", false, err)
	}
	client, ephemeral, text, err := d.clientForOrigin(u.Scheme+"://"+u.Host, wh.URL)
	if err != nil {
		return fail(reasonEndpointBlocked, text, false, err)
	}
	if ephemeral {
		defer client.CloseIdleConnections()
	}
	timeout := time.Duration(wh.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Duration(DefaultTimeoutMS) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, wh.URL, bytes.NewReader(payload))
	if err != nil {
		return fail(reasonEndpointBlocked, "failed to build request", false, errors.New("failed to build request"))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "AIPlex-Alerts/1.0")
	req.Header.Set("X-Aiplex-Event", ev.Type)
	req.Header.Set("X-Aiplex-Delivery", ev.ID)
	if wh.SigningSecretRef != "" {
		if d == nil || d.resolveSecret == nil {
			return fail(reasonSecret, "signing secret reference unavailable", false, errors.New("signing secret resolver unavailable"))
		}
		secret, serr := d.resolveSecret(ctx, ev.TenantID, wh.SigningSecretRef)
		if serr != nil {
			return fail(reasonSecret, "signing secret reference unavailable", true, serr)
		}
		req.Header.Set("X-Aiplex-Signature-256", SignPayload(secret, payload))
	}
	resp, err := client.Do(req)
	if err != nil {
		// *url.Error prints the whole URL, and the path of a Slack or PagerDuty
		// URL is a credential. Only its cause may be logged.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fail(reasonTimeout, fmt.Sprintf("no answer within %s", timeout), true, err)
		}
		return fail(reasonConnection, "delivery failed", true, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	out.res.DurationMS = time.Since(start).Milliseconds()
	out.res.StatusCode = resp.StatusCode
	out.res.Delivered = resp.StatusCode >= 200 && resp.StatusCode < 300
	if out.res.Delivered {
		return out
	}
	out.reason = reasonHTTPStatus
	out.res.Error = fmt.Sprintf("webhook returned HTTP %d", resp.StatusCode)
	out.retryable = resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
	if out.retryable {
		// Longer than the longest wait would outlive the alerts that wait behind
		// this one, so a receiver that asks for more is still asked again.
		out.retryAfter, _, _ = retry.FromHeader(resp.Header, time.Now(), deliveryBackoff.Max)
	}
	return out
}

// Deliver performs one synchronous POST and returns its result. It never
// retries and takes no place of the background work; the test endpoint uses it.
func (d *Dispatcher) Deliver(ctx context.Context, wh WebhookSpec, ev Event) (DeliveryResult, error) {
	got := d.send(ctx, wh, ev)
	return got.res, got.err
}

// Close stops the dispatcher. It cuts waits short, gives every webhook a last
// chance to take its pending alerts, and returns after closeTimeout at the
// latest. What is left is logged and counted as dropped.
func (d *Dispatcher) Close() {
	if d == nil {
		return
	}
	d.closeOnce.Do(func() {
		d.mu.Lock()
		d.closed = true
		d.mu.Unlock()
		d.stop()
		timer := time.AfterFunc(closeTimeout, d.kill)
		d.workers.Wait()
		timer.Stop()
		d.kill()
		d.clientsMu.Lock()
		for origin, c := range d.clients {
			c.CloseIdleConnections()
			delete(d.clients, origin)
		}
		d.clientsMu.Unlock()
	})
}

// logDelivery writes the one line and the one count that belong to a result.
// Neither holds the URL, the signing secret or the answer's body.
func logDelivery(level slog.Level, msg, outcome string, key laneKey, ev Event, attempts int, got attempt, more ...any) {
	ctx := context.Background()
	telemetry.Metrics().RecordAlertDelivery(ctx, ev.Type, outcome)
	attrs := []any{"tenant_id", ev.TenantID, "webhook_id", key.webhook, "event", ev.Type, "event_id", ev.ID, "severity", ev.Severity, "attempt", attempts}
	if got.reason != "" {
		attrs = append(attrs, "reason", got.reason)
	}
	if got.res.StatusCode > 0 {
		attrs = append(attrs, "status_code", got.res.StatusCode)
	}
	if got.err != nil {
		attrs = append(attrs, "error", got.err.Error())
	}
	slog.Log(ctx, level, msg, append(attrs, more...)...)
}

func (d *Dispatcher) failed(key laneKey, item *delivery, wait time.Duration) {
	logDelivery(slog.LevelWarn, "alert delivery failed", telemetry.AlertRetried, key, item.ev, item.attempts, item.last, "retry_in", wait.Round(time.Millisecond).String())
}

func (d *Dispatcher) gaveUp(key laneKey, item *delivery) {
	logDelivery(slog.LevelError, "alert not delivered", telemetry.AlertFailed, key, item.ev, item.attempts, item.last, "action", adviceFor(item.last))
}

func (d *Dispatcher) dropped(key laneKey, item *delivery, reason string) {
	logDelivery(slog.LevelError, "alert dropped", telemetry.AlertDropped, key, item.ev, item.attempts, attempt{reason: reason})
}

func adviceFor(got attempt) string {
	switch {
	case got.reason == reasonLookup:
		return "Check the database."
	case got.res.StatusCode == http.StatusUnauthorized || got.res.StatusCode == http.StatusForbidden:
		return "The receiver refused the credentials. Check the webhook's URL and signing secret, then run aiplex alerts test."
	default:
		return "Check the webhook's URL and the receiver, then run aiplex alerts test."
	}
}

// refuse reports an event that is not a valid alert. That is a defect in the
// caller. Apart from the tenant, which comes from the verified identity, the
// event's own text is left out: it failed the check that keeps credentials out.
func refuse(ev Event, err error) {
	kind := "other"
	if ValidEventType(ev.Type) {
		kind = ev.Type
	}
	telemetry.Metrics().RecordAlertDelivery(context.Background(), kind, telemetry.AlertDropped)
	slog.Error("alert dropped", "tenant_id", ev.TenantID, "event", kind, "reason", reasonInvalid, "error", err.Error())
}

func (d *Dispatcher) clientForOrigin(origin, rawURL string) (client *http.Client, ephemeral bool, resErrMsg string, err error) {
	if d != nil && d.client != nil {
		return d.client, false, "", nil
	}
	polCfg := endpointpolicy.Config{
		AllowedOrigins: []string{origin},
		AllowLoopback:  d != nil && d.allowDevLoopback,
		// The webhook's own timeout_ms ends a request. The client must allow the
		// longest one; its default is 15 seconds.
		Timeout: MaxTimeoutMS * time.Millisecond,
	}
	pol, perr := endpointpolicy.New(polCfg)
	if perr != nil {
		return nil, false, "webhook endpoint policy failed", perr
	}
	if verr := pol.ValidateURL(rawURL); verr != nil {
		return nil, false, "webhook destination blocked by endpoint policy", verr
	}
	if d == nil {
		c, cerr := endpointpolicy.NewClient(polCfg)
		if cerr != nil {
			return nil, false, "webhook HTTP client failed", cerr
		}
		return c, true, "", nil
	}
	d.clientsMu.Lock()
	cached, ok := d.clients[origin]
	d.clientsMu.Unlock()
	if ok {
		return cached, false, "", nil
	}
	c, cerr := endpointpolicy.NewClient(polCfg)
	if cerr != nil {
		return nil, false, "webhook HTTP client failed", cerr
	}
	d.clientsMu.Lock()
	defer d.clientsMu.Unlock()
	if existing, ok := d.clients[origin]; ok {
		c.CloseIdleConnections()
		return existing, false, "", nil
	}
	if len(d.clients) < maxAlertCachedClients {
		d.clients[origin] = c
		return c, false, "", nil
	}
	return c, true, "", nil
}
