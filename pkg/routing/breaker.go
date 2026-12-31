package routing

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// Breaker states.
const (
	StateClosed   = "closed"
	StateOpen     = "open"
	StateHalfOpen = "half_open"
)

// maxBreakers bounds the number of tracked backends per process.
const maxBreakers = 10000

// maxRecent is how many recent outcomes a breaker keeps for operators.
const maxRecent = 8

// RecentOutcome is one remembered attempt outcome (no request content).
type RecentOutcome struct {
	At             time.Time `json:"at"`
	Outcome        string    `json:"outcome"`
	UpstreamStatus int       `json:"upstream_status,omitempty"`
}

// BreakerState is the operator view of one backend's breaker.
type BreakerState struct {
	Key                 string          `json:"-"`
	State               string          `json:"state"`
	ConsecutiveFailures int             `json:"consecutive_failures"`
	OpenedAt            *time.Time      `json:"opened_at,omitempty"`
	RetryAt             *time.Time      `json:"half_open_at,omitempty"`
	Recent              []RecentOutcome `json:"recent,omitempty"`
}

type breaker struct {
	state    string
	failures int
	// unopened is how many of the failures are sessions that did not open.
	unopened int
	opened   time.Time
	openFor  time.Duration
	probing  bool
	gen      uint64
	recent   []RecentOutcome
	touched  time.Time
	// adopted is the last deadline from another replica this breaker has
	// taken into account.
	adopted time.Time
	// onTrial is set from the response head of a probe until an attempt ends well.
	onTrial bool
}

// Breakers holds the circuit breakers of one process. State is in memory
// only and is lost on restart. Adopt is the only input from other replicas.
type Breakers struct {
	mu   sync.Mutex
	m    map[string]*breaker
	next uint64
	now  func() time.Time
	// OnTransition, when set, is called (outside the lock) with the new
	// state each time a breaker changes state.
	OnTransition func(state string)
	// OnChange, when set, is called after OnTransition with the breaker's key
	// as well.
	OnChange func(key, state string)
}

// transitioned reports a change of state outside the lock.
func (s *Breakers) transitioned(key, state string) {
	if state == "" {
		return
	}
	if s.OnTransition != nil {
		s.OnTransition(state)
	}
	if s.OnChange != nil {
		s.OnChange(key, state)
	}
}

// NewBreakers returns an empty set. now may be nil (time.Now).
func NewBreakers(now func() time.Time) *Breakers {
	if now == nil {
		now = time.Now
	}
	return &Breakers{m: map[string]*breaker{}, now: now}
}

// Admission is the result of Allow.
type Admission struct {
	Allowed bool
	// Probe is true for the single half-open trial request; its result
	// closes or reopens the breaker.
	Probe bool
	State string
	// RetryAfter is, for a refusal, how long the breaker stays open: zero
	// while a probe is under way, whose answer decides.
	RetryAfter time.Duration
	// Session marks an attempt to open a WebSocket session. The caller of Allow
	// sets it.
	Session bool
	gen     uint64
	// accepted marks a probe whose response head has closed the breaker.
	accepted bool
}

func (s *Breakers) nextGen() uint64 {
	s.next++
	return s.next
}

func (s *Breakers) get(key string) *breaker {
	b := s.m[key]
	if b == nil {
		if len(s.m) >= maxBreakers {
			s.evict()
		}
		b = &breaker{state: StateClosed, gen: s.nextGen()}
		s.m[key] = b
	}
	b.touched = s.now()
	return b
}

// evict drops the least recently used closed breakers (never an open one).
func (s *Breakers) evict() {
	type kv struct {
		k string
		t time.Time
	}
	var closed []kv
	for k, b := range s.m {
		if b.state == StateClosed {
			closed = append(closed, kv{k, b.touched})
		}
	}
	sort.Slice(closed, func(i, j int) bool { return closed[i].t.Before(closed[j].t) })
	for i := 0; i < len(closed) && i < maxBreakers/10+1; i++ {
		delete(s.m, closed[i].k)
	}
}

// Allow asks whether an attempt may go to the backend. An open breaker whose
// interval has passed admits exactly one probe at a time.
func (s *Breakers) Allow(key string, e Effective) Admission {
	if !e.Breaker {
		return Admission{Allowed: true, State: StateClosed}
	}
	s.mu.Lock()
	b := s.get(key)
	now := s.now()
	var transition string
	defer func() {
		s.mu.Unlock()
		s.transitioned(key, transition)
	}()
	switch b.state {
	case StateOpen:
		if wait := b.openFor - now.Sub(b.opened); wait > 0 {
			return Admission{State: StateOpen, RetryAfter: wait}
		}
		b.state, b.probing, b.gen = StateHalfOpen, true, s.nextGen()
		transition = StateHalfOpen
		return Admission{Allowed: true, Probe: true, State: StateHalfOpen, gen: b.gen}
	case StateHalfOpen:
		if b.probing {
			return Admission{State: StateHalfOpen}
		}
		b.probing, b.gen = true, s.nextGen()
		return Admission{Allowed: true, Probe: true, State: StateHalfOpen, gen: b.gen}
	}
	return Admission{Allowed: true, State: StateClosed, gen: b.gen}
}

// Adopt takes over another replica's open deadline for key: the breaker stays
// open until then, for at most the policy's longest cooldown from now. It never
// shortens an open breaker or interrupts an undecided probe. A deadline value
// counts once, so one far in the future cannot keep being renewed. OnTransition
// and OnChange are not called: the caller would publish the deadline again.
func (s *Breakers) Adopt(key string, e Effective, until time.Time) {
	if !e.Breaker {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	wait := min(until.Sub(now), max(e.BreakerOpen, e.BreakerMaxOpen))
	if wait <= 0 {
		return
	}
	b := s.get(key)
	if until.Equal(b.adopted) || (b.state == StateHalfOpen && b.probing) {
		return
	}
	// Remembered even when the breaker already stays open long enough:
	// applying it on a later read would restart the cap.
	b.adopted = until
	if b.state == StateOpen && !b.opened.Add(b.openFor).Before(now.Add(wait)) {
		return
	}
	b.state, b.opened, b.openFor, b.gen = StateOpen, now, wait, s.nextGen()
}

// AcceptProbe closes a half-open breaker on the 2xx response head of its probe, so
// that other attempts need not wait until the answer has ended. The end is recorded
// with the admission that it returns. Until an attempt has ended well, the backend
// is on trial: if this one fails after all, the breaker opens again like after any
// failed probe. Another status, or an admission that is not the current probe,
// changes nothing and is returned as it is.
func (s *Breakers) AcceptProbe(key string, e Effective, a Admission, upstreamStatus int) Admission {
	if !e.Breaker || !a.Probe || UpstreamStatusClass(upstreamStatus) != OutcomeOK {
		return a
	}
	s.mu.Lock()
	b := s.m[key]
	if b == nil || b.gen != a.gen {
		s.mu.Unlock()
		return a
	}
	b.state, b.failures, b.unopened, b.probing, b.onTrial = StateClosed, 0, 0, false, true
	b.touched, b.gen = s.now(), s.nextGen()
	a = Admission{Allowed: true, State: StateClosed, gen: b.gen, accepted: true}
	s.mu.Unlock()
	s.transitioned(key, StateClosed)
	return a
}

// Record reports an attempt's outcome. A breaker failure counts towards the
// threshold; a success closes the breaker; any other outcome (a refusal by
// AIPlex, a client error, a skip, a cache hit, which says nothing about the
// backend) leaves the counts alone but ends a probe. A session has succeeded when
// the provider has opened it. Its model has not answered yet, so unless it is the
// probe, it only makes up for sessions that did not open.
func (s *Breakers) Record(key string, e Effective, a Admission, outcome string, upstreamStatus int) {
	if !e.Breaker || a.gen == 0 {
		return
	}
	s.mu.Lock()
	b := s.m[key]
	if b == nil || b.gen != a.gen {
		s.mu.Unlock()
		return
	}
	b.touched = s.now()
	now := b.touched
	b.recent = append(b.recent, RecentOutcome{At: now.UTC(), Outcome: outcome, UpstreamStatus: upstreamStatus})
	if len(b.recent) > maxRecent {
		b.recent = b.recent[len(b.recent)-maxRecent:]
	}
	transition := ""
	if a.Probe {
		b.probing = false
	}
	switch {
	case outcome == OutcomeOK && a.Session && !a.Probe:
		b.failures, b.unopened = b.failures-b.unopened, 0
	case outcome == OutcomeOK:
		if b.state != StateClosed {
			transition = StateClosed
		}
		b.state, b.failures, b.unopened, b.onTrial = StateClosed, 0, 0, false
		if a.Probe {
			b.gen = s.nextGen()
		}
	case e.counts(outcome):
		b.failures++
		if a.Session {
			b.unopened++
		}
		switch {
		case b.state == StateHalfOpen, b.onTrial && (a.accepted || b.failures >= e.BreakerFailures):
			// Nothing has ended well since the breaker was open: the backoff goes on.
			b.state, b.opened, b.openFor, b.gen = StateOpen, now, e.reopenFor(b.openFor), s.nextGen()
			transition = StateOpen
		case b.state == StateClosed && b.failures >= e.BreakerFailures:
			b.state, b.opened, b.openFor, b.gen = StateOpen, now, e.BreakerOpen, s.nextGen()
			transition = StateOpen
		}
	default:
		if a.Probe {
			b.gen = s.nextGen()
		}
	}
	s.mu.Unlock()
	s.transitioned(key, transition)
}

// reopenFor is how long a breaker whose probe failed stays open: twice as long
// as the last time, within BreakerOpen and BreakerMaxOpen.
func (e Effective) reopenFor(last time.Duration) time.Duration {
	if e.BreakerMaxOpen <= e.BreakerOpen {
		return e.BreakerOpen
	}
	next := max(last, e.BreakerOpen) * 2
	if next <= 0 || next > e.BreakerMaxOpen {
		return e.BreakerMaxOpen
	}
	return next
}

// Release ends a probe whose attempt never reached the backend.
func (s *Breakers) Release(key string, a Admission) {
	if !a.Probe || a.gen == 0 {
		return
	}
	s.mu.Lock()
	if b := s.m[key]; b != nil && b.gen == a.gen {
		b.probing = false
		b.gen = s.nextGen()
	}
	s.mu.Unlock()
}

// State returns one breaker's state (closed when unknown).
func (s *Breakers) State(key string) BreakerState {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.m[key]
	out := BreakerState{Key: key, State: StateClosed}
	if b == nil {
		return out
	}
	out.State, out.ConsecutiveFailures = b.state, b.failures
	if b.state == StateOpen && s.now().Sub(b.opened) >= b.openFor {
		// The next request will probe.
		out.State = StateHalfOpen
	}
	if b.state != StateClosed {
		opened, retry := b.opened.UTC(), b.opened.Add(b.openFor).UTC()
		out.OpenedAt, out.RetryAt = &opened, &retry
	}
	out.Recent = append([]RecentOutcome(nil), b.recent...)
	return out
}

// Counts returns how many tracked breakers are in each state.
func (s *Breakers) Counts() map[string]int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int64{StateClosed: 0, StateOpen: 0, StateHalfOpen: 0}
	now := s.now()
	for _, b := range s.m {
		state := b.state
		if state == StateOpen && now.Sub(b.opened) >= b.openFor {
			state = StateHalfOpen
		}
		out[state]++
	}
	return out
}

// Reset forgets every breaker whose key starts with prefix.
func (s *Breakers) Reset(prefix string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.m {
		if strings.HasPrefix(k, prefix) {
			delete(s.m, k)
		}
	}
}

// BreakerKey names one backend of one access-point model of one tenant.
func BreakerKey(tenant, accessPoint, model string, b Backend) string {
	return strings.Join([]string{tenant, accessPoint, model, b.SurfaceRef, b.NativeModel}, "\x00")
}
