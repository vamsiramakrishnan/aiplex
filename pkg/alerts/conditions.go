package alerts

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

// DeliveryKind is the resource kind that records which standing conditions one
// webhook has accepted. The record's ID is the webhook's ID.
const DeliveryKind = "alert-delivery"

const (
	conditionInterval = time.Minute
	// A round starts no request after conditionRound. A request takes at most
	// MaxTimeoutMS (30s), so the claim outlives it by another 30 seconds in
	// which the result is written.
	conditionRound = time.Minute
	conditionLease = 2 * time.Minute
	// Clocks of two replicas may differ by this much.
	conditionClockSkew = time.Minute
	// conditionMemory keeps conditions that no longer stand. Replicas with an
	// old and a new configuration run side by side during a rollout, and one
	// must not forget what the other still sees.
	conditionMemory = 24 * time.Hour
	// maxConcurrentRounds bounds database work and connections.
	maxConcurrentRounds = 8
	// closeGrace is how long Close waits for the answer to a request.
	closeGrace = 2 * time.Second
)

// conditionBackoff is the pause after a failed round. It is stored, so it holds
// for all replicas together: a receiver that is down or refuses the alerts gets
// four requests an hour once the pause has reached its maximum, and four more if
// it asks for them with Retry-After.
var conditionBackoff = retry.Backoff{Base: time.Minute, Max: 15 * time.Minute, Jitter: retry.NoJitter}

// Condition is a state that lasts until someone changes it and that every
// replica can read again at any time, such as evidence that has expired. It
// needs no queue: a webhook that has not accepted it is offered it again, by
// whichever replica gets there first, for as long as the condition stands.
type Condition struct {
	// Event is the alert. Its ID is set on delivery. A zero Timestamp becomes the
	// time at which the alert was first due for the webhook.
	Event Event
	// State tells two occurrences on the same resource apart. A webhook accepts
	// each State once.
	State string
	// Repeat offers the alert again this long after it was accepted. Zero means
	// never.
	Repeat time.Duration
}

func (c Condition) key() string {
	sum := sha256.Sum256([]byte(strings.Join([]string{c.Event.Type, c.Event.ResourceKind, c.Event.ResourceID, c.State}, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// eventID is the same for every attempt on every replica, so a receiver can drop
// a duplicate. A repetition and a later occurrence are raised at another time and
// have another ID.
func (c Condition) eventID(tenant string, raised time.Time) string {
	sum := sha256.Sum256([]byte(tenant + "\x00" + c.key() + "\x00" + strconv.FormatInt(raised.UnixNano(), 10)))
	return "alrt_" + hex.EncodeToString(sum[:10])
}

type deliveryRecord struct {
	// Target is a digest of where and how alerts are sent. A webhook that points
	// somewhere else starts over.
	Target string `json:"target"`
	// Owner is the replica that works on the record until LeaseUntil.
	Owner      string    `json:"owner,omitempty"`
	LeaseUntil time.Time `json:"lease_until,omitzero"`
	// Failures counts failed rounds in a row; RetryAt ends the pause after them.
	Failures   int                        `json:"failures,omitempty"`
	RetryAt    time.Time                  `json:"retry_at,omitzero"`
	Conditions map[string]conditionRecord `json:"conditions,omitempty"`
}

type conditionRecord struct {
	AcceptedAt time.Time `json:"accepted_at,omitzero"`
	// RaisedAt is when the alert that is not accepted yet was first due.
	RaisedAt time.Time `json:"raised_at,omitzero"`
	// Attempts counts attempts since RaisedAt.
	Attempts int `json:"attempts,omitempty"`
}

func targetOf(wh WebhookSpec) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{wh.URL, wh.Format, wh.SigningSecretRef}, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// due returns the conditions the webhook still has to accept: fewest attempts
// first, so that one alert the receiver refuses cannot hold up the others, then
// the most severe.
func (r deliveryRecord) due(conditions []Condition, now time.Time) []Condition {
	var out []Condition
	for _, c := range conditions {
		at := r.Conditions[c.key()].AcceptedAt
		// A repetition is also due when the last one was accepted in the future:
		// the clock of that replica was wrong.
		if age := now.Sub(at); at.IsZero() || c.Repeat > 0 && (age >= c.Repeat || age < -conditionClockSkew) {
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b Condition) int {
		return cmp.Or(
			cmp.Compare(r.Conditions[a.key()].Attempts, r.Conditions[b.key()].Attempts),
			cmp.Compare(severityRank(b.Event.Severity), severityRank(a.Event.Severity)),
		)
	})
	return out
}

// raise notes when each due alert was raised. The claim stores it before anything
// is sent, so whichever replica sends the alert next sends the same one.
func (r *deliveryRecord) raise(due []Condition, now time.Time) {
	if r.Conditions == nil {
		r.Conditions = map[string]conditionRecord{}
	}
	for _, c := range due {
		if state := r.Conditions[c.key()]; state.RaisedAt.IsZero() {
			state.RaisedAt = now
			r.Conditions[c.key()] = state
		}
	}
}

// ahead reports whether t lies in the future by no more than a replica could
// have meant. A time further ahead comes from a clock that was wrong.
func ahead(t, now time.Time, atMost time.Duration) bool {
	d := t.Sub(now)
	return d > 0 && d <= atMost+conditionClockSkew
}

// ConditionConfig connects StartConditions with its surroundings.
type ConditionConfig struct {
	Dispatcher *Dispatcher
	// Store is shared by all replicas. With a memory store every process sends
	// the conditions once after it starts.
	Store   resources.Store
	Tenants []string
	// Types lists the event types Read can return.
	Types []string
	// Read returns the conditions that stand now. When a part cannot be read it
	// returns the rest together with the error.
	Read func(ctx context.Context, tenant string) ([]Condition, error)
	// Changed names a tenant whose conditions have just changed. It only makes
	// delivery faster: every tenant is checked once a minute.
	Changed <-chan string
}

// Conditions sends standing conditions to the webhooks that subscribe to them,
// once per webhook and state for all replicas together.
type Conditions struct {
	cfg   ConditionConfig
	owner string
	// ctx ends when Close is called. The context of the requests ends closeGrace
	// later.
	ctx, requests context.Context
	cancel, abort context.CancelFunc
	done          chan struct{}
	places        chan struct{}
	rounds        sync.WaitGroup

	mu   sync.Mutex
	busy map[laneKey]bool // webhooks with a round in progress on this replica
}

// StartConditions checks the conditions now, every minute and on Changed.
func StartConditions(cfg ConditionConfig) *Conditions {
	c := &Conditions{
		cfg: cfg, owner: strings.TrimPrefix(NewEventID(), "alrt_"),
		done: make(chan struct{}), places: make(chan struct{}, maxConcurrentRounds),
		busy: map[laneKey]bool{},
	}
	c.requests, c.abort = context.WithCancel(context.Background())
	c.ctx, c.cancel = context.WithCancel(c.requests)
	go c.run()
	return c
}

// Close stops the checks and gives up the claims. It waits a moment for the
// answer to a request that is under way. The receiver has the alert already and
// would get it again otherwise.
func (c *Conditions) Close() {
	c.cancel()
	defer c.abort()
	defer time.AfterFunc(closeGrace, c.abort).Stop()
	<-c.done
	c.rounds.Wait()
}

func (c *Conditions) run() {
	defer close(c.done)
	ticker := time.NewTicker(conditionInterval)
	defer ticker.Stop()
	for {
		for _, tenant := range c.cfg.Tenants {
			c.check(tenant, false)
		}
		for waiting := true; waiting; {
			select {
			case <-c.ctx.Done():
				return
			case <-ticker.C:
				waiting = false
			case tenant := <-c.cfg.Changed:
				c.check(tenant, true)
			}
		}
	}
}

// check reads the tenant's conditions and starts a round for every webhook that
// subscribes to one of them. A fresh change is offered at once, even during the
// pause after a failed round.
func (c *Conditions) check(tenant string, fresh bool) {
	if c.ctx.Err() != nil {
		return
	}
	webhooks, err := c.cfg.Dispatcher.webhooks(c.ctx, tenant)
	if err != nil {
		slog.Warn("alert webhooks could not be read", "tenant_id", tenant, "error", err)
		return
	}
	webhooks = slices.DeleteFunc(webhooks, func(wh WebhookSpec) bool {
		return !slices.ContainsFunc(c.cfg.Types, func(t string) bool { return wh.Subscribes(t, "") })
	})
	if len(webhooks) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, lookupTimeout)
	standing, err := c.cfg.Read(ctx, tenant)
	cancel()
	if err != nil {
		slog.Warn("alert conditions could not be read completely", "tenant_id", tenant, "error", err)
	}
	for _, wh := range webhooks {
		c.start(laneKey{tenant, wh.ID}, wh, standing, err == nil, fresh)
	}
}

func (c *Conditions) start(key laneKey, wh WebhookSpec, standing []Condition, complete, fresh bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.busy[key] || len(wanted(wh, standing)) == 0 {
		return
	}
	c.busy[key] = true
	c.rounds.Add(1)
	go func() {
		defer c.rounds.Done()
		defer func() {
			c.mu.Lock()
			delete(c.busy, key)
			c.mu.Unlock()
		}()
		select {
		case c.places <- struct{}{}:
			defer func() { <-c.places }()
			c.round(key, wh, standing, complete, fresh)
		case <-c.ctx.Done():
		}
	}()
}

func wanted(wh WebhookSpec, standing []Condition) []Condition {
	return slices.DeleteFunc(slices.Clone(standing), func(c Condition) bool {
		return !wh.Subscribes(c.Event.Type, c.Event.BudgetID)
	})
}

// round compares the conditions with what the webhook has accepted. If one is due
// it claims the webhook's record, offers what is due and writes down what was
// accepted. Only the replica whose claim was written sends. If it dies the
// claim runs out and another replica sends the same event IDs.
func (c *Conditions) round(key laneKey, wh WebhookSpec, standing []Condition, complete, fresh bool) {
	rec, revision, err := c.load(key)
	if err != nil {
		slog.Warn("alert delivery record could not be read", "tenant_id", key.tenant, "webhook_id", key.webhook, "error", err)
		return
	}
	if target := targetOf(wh); rec.Target != target {
		rec = deliveryRecord{Target: target}
	}
	start := time.Now() // keeps the monotonic clock, so a clock step cannot stretch the round
	now := start.UTC()
	due := rec.due(wanted(wh, standing), now)
	if len(due) == 0 || ahead(rec.LeaseUntil, now, conditionLease) || !fresh && ahead(rec.RetryAt, now, conditionBackoff.Max) {
		return
	}
	rec.Owner, rec.LeaseUntil = c.owner, now.Add(conditionLease)
	rec.raise(due, now)
	if revision, err = c.save(c.ctx, key, rec, revision); err != nil {
		if !errors.Is(err, resources.ErrConflict) { // a conflict means another replica was faster
			slog.Warn("alert delivery could not be claimed", "tenant_id", key.tenant, "webhook_id", key.webhook, "error", err)
		}
		return
	}
	c.offer(key, wh, &rec, due, start.Add(conditionRound))
	rec.Owner, rec.LeaseUntil = "", time.Time{}
	if complete {
		rec.forget(standing, now)
	}
	// A shutdown must not lose what was accepted or leave the claim behind.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), 2*time.Second)
	defer cancel()
	err = retry.Do(ctx, retry.Policy{MaxAttempts: 3, Backoff: retry.Backoff{Base: 200 * time.Millisecond}}, func(ctx context.Context, _ int) error {
		_, err := c.save(ctx, key, rec, revision)
		if errors.Is(err, resources.ErrConflict) {
			return retry.Permanent(err)
		}
		return err
	})
	if err != nil {
		slog.Warn("alert delivery could not be recorded, accepted alerts may be sent again", "tenant_id", key.tenant, "webhook_id", key.webhook, "error", err)
	}
}

// offer sends the due conditions one after another until one fails.
func (c *Conditions) offer(key laneKey, wh WebhookSpec, rec *deliveryRecord, due []Condition, end time.Time) {
	waited := false // for the receiver, before the alert that is next
	for len(due) > 0 && time.Now().Before(end) && c.ctx.Err() == nil {
		cond := due[0]
		state := rec.Conditions[cond.key()]
		ev := cloneEvent(cond.Event)
		ev.ID = cond.eventID(key.tenant, state.RaisedAt)
		if ev.Timestamp.IsZero() {
			ev.Timestamp = state.RaisedAt
		}
		got := c.cfg.Dispatcher.send(c.requests, wh, ev)
		if c.ctx.Err() != nil && !got.res.Delivered {
			return
		}
		state.Attempts++
		if got.res.Delivered {
			logDelivery(slog.LevelInfo, "alert delivered", telemetry.AlertDelivered, key, ev, state.Attempts, got, "duration_ms", got.res.DurationMS)
			rec.Conditions[cond.key()] = conditionRecord{AcceptedAt: time.Now().UTC()}
			rec.Failures, rec.RetryAt = 0, time.Time{}
			due, waited = due[1:], false
			continue
		}
		rec.Conditions[cond.key()] = state
		if got.retryAfter > 0 && !waited && time.Now().Add(got.retryAfter).Before(end) {
			// The receiver limits its rate. Keep to its pace within this round, as
			// long as that gets the alerts through.
			waited = true
			logDelivery(slog.LevelWarn, "alert delivery failed", telemetry.AlertRetried, key, ev, state.Attempts, got, "retry_in", got.retryAfter.String())
			_ = retry.Sleep(c.ctx, got.retryAfter)
			continue
		}
		rec.Failures++
		wait := max(conditionBackoff.Delay(rec.Failures), got.retryAfter)
		rec.RetryAt = time.Now().UTC().Add(wait)
		if got.retryable && wait < conditionBackoff.Max {
			logDelivery(slog.LevelWarn, "alert delivery failed", telemetry.AlertRetried, key, ev, state.Attempts, got, "retry_in", wait.String())
		} else {
			logDelivery(slog.LevelError, "alert not delivered", telemetry.AlertFailed, key, ev, state.Attempts, got, "retry_in", wait.String(), "action", adviceFor(got))
		}
		return
	}
}

// forget drops conditions that have not stood for conditionMemory.
func (r *deliveryRecord) forget(standing []Condition, now time.Time) {
	stands := make(map[string]bool, len(standing))
	for _, c := range standing {
		stands[c.key()] = true
	}
	for k, state := range r.Conditions {
		if !stands[k] && now.Sub(state.AcceptedAt) > conditionMemory {
			delete(r.Conditions, k)
		}
	}
}

func (c *Conditions) load(key laneKey) (deliveryRecord, uint64, error) {
	ctx, cancel := context.WithTimeout(c.ctx, lookupTimeout)
	defer cancel()
	stored, err := c.cfg.Store.Get(ctx, key.tenant, DeliveryKind, key.webhook)
	if errors.Is(err, resources.ErrNotFound) {
		return deliveryRecord{}, 0, nil
	}
	if err != nil {
		return deliveryRecord{}, 0, err
	}
	var rec deliveryRecord
	if err := json.Unmarshal(stored.Spec, &rec); err != nil {
		// Unreadable is not "accepted": start over and repeat the alerts.
		return deliveryRecord{}, stored.Revision, nil
	}
	return rec, stored.Revision, nil
}

func (c *Conditions) save(ctx context.Context, key laneKey, rec deliveryRecord, revision uint64) (uint64, error) {
	raw, err := json.Marshal(rec)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	saved, err := c.cfg.Store.Put(ctx, resources.Record{TenantID: key.tenant, Kind: DeliveryKind, ID: key.webhook, Spec: raw}, revision)
	return saved.Revision, err
}

// ForgetDeliveries removes what a deleted webhook has accepted, so that a new
// webhook with the same ID gets every condition that stands.
func ForgetDeliveries(ctx context.Context, store resources.Store, tenant, webhook string) error {
	// Only a round in progress changes the record between the read and the delete.
	policy := retry.Policy{MaxAttempts: 3, Backoff: retry.Backoff{Base: 100 * time.Millisecond}}
	return retry.Do(ctx, policy, func(ctx context.Context, _ int) error {
		rec, err := store.Get(ctx, tenant, DeliveryKind, webhook)
		if err == nil {
			err = store.Delete(ctx, tenant, DeliveryKind, webhook, rec.Revision)
		}
		if errors.Is(err, resources.ErrNotFound) {
			return nil
		}
		return err
	})
}
