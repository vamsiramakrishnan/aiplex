package apiserver

import (
	"context"
	"io"
	"math"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/sync/semaphore"
	"golang.org/x/time/rate"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

// CodeServerOverloaded is the retryable error code of a request the API
// refused because its lane's concurrency limit and queue were full.
const CodeServerOverloaded = "SERVER_OVERLOADED"

const (
	// slotsPerFreeSlot is how many slots of a lane one caller may hold for
	// every slot that is still free. Three caps a lone caller at three quarters
	// of a lane (384 of 512) and lower as other callers fill it, so the
	// heaviest caller is refused first and no caller can fill a lane alone.
	slotsPerFreeSlot = 3
	// refusalLogInterval bounds the log to one line per lane and reason.
	refusalLogInterval = 10 * time.Second
)

// loadShedExemptPaths are the operator probes. They never wait for a slot
// and are never counted, so readiness and scrapes keep answering while the
// API sheds: shedding must not make a replica look unready (that would move
// its load onto the others) nor hide the metrics that show it is shedding.
var loadShedExemptPaths = map[string]bool{
	"/healthz": true,
	"/readyz":  true,
	"/metrics": true,
}

// lane is a pool of request slots with a bounded queue in front of it.
type lane struct {
	name      string
	size      int64
	maxQueued int64
	sem       *semaphore.Weighted
	inFlight  atomic.Int64
	queued    atomic.Int64
	refusals  map[string]*refusalLog // by reason; fixed keys
	bodies    *openBodies            // of the gateway's requests; nil without a limit

	mu   sync.Mutex
	held map[holder]int64 // slots by holder; an entry ends at zero
}

// holder is whose share of a lane a request counts in. Settlements have their
// own: they end calls that have run, and the calls that the same caller still has
// running must not keep those from being booked.
type holder struct {
	caller  string
	settles bool
}

type refusalLog struct {
	count atomic.Int64 // refusals since the last line
	line  rate.Sometimes
}

func newLane(name string, maxInFlight, maxQueued int) *lane {
	p := &lane{name: name, size: int64(maxInFlight), maxQueued: int64(maxQueued), sem: semaphore.NewWeighted(int64(maxInFlight)),
		refusals: map[string]*refusalLog{}, held: map[holder]int64{}}
	for _, reason := range []string{telemetry.ShedQueueFull, telemetry.ShedQueueTimeout, telemetry.ShedCallerShare, telemetry.ShedBodyLimit, telemetry.ShedCallerBodyShare} {
		p.refusals[reason] = &refusalLog{line: rate.Sometimes{Interval: refusalLogInterval}}
	}
	return p
}

// take counts one more request of h, which already has a slot. With limited set
// it refuses a holder of slotsPerFreeSlot slots for every free one; the first
// request of a holder is always admitted.
func (p *lane) take(h holder, limited bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	held := p.held[h]
	if limited && held > 0 && held+1 > slotsPerFreeSlot*(p.size-p.inFlight.Load()) {
		return false
	}
	p.held[h] = held + 1
	return true
}

func (p *lane) give(h holder) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held[h]--; p.held[h] <= 0 {
		delete(p.held, h)
	}
}

func (p *lane) busiest() (caller string, held int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return most(p.held)
}

func most(held map[holder]int64) (caller string, n int64) {
	for h, has := range held {
		if has > n {
			caller, n = h.caller, has
		}
	}
	return caller, n
}

func (p *lane) logRefusal(reason string) {
	r := p.refusals[reason]
	r.count.Add(1)
	r.line.Do(func() {
		caller, held := p.busiest()
		line := log.Warn().Str("lane", p.name).Str("reason", reason).Int64("refused_since_last_line", r.count.Swap(0)).
			Int64("in_flight", p.inFlight.Load()).Int64("max_in_flight", p.size).Int64("queued", p.queued.Load()).
			Str("busiest_caller", caller).Int64("busiest_caller_in_flight", held)
		if p.bodies != nil {
			size, caller, held := p.bodies.largest()
			line.Int64("body_bytes", size).Int64("max_body_bytes", p.bodies.limit).
				Str("largest_caller", caller).Int64("largest_caller_body_bytes", held)
		}
		line.Msg("load shedding: requests refused")
	})
}

// openBodies limits the sum of the sizes of the request bodies that are open. A
// handler reads a body whole and needs a multiple of it while it checks it, so a
// few long prompts can fill the memory of a process that has most slots free.
type openBodies struct {
	limit   int64
	longest int64 // body of a model call; stands for one of unknown length until it has arrived

	mu   sync.Mutex
	size int64            // of all together
	held map[holder]int64 // by holder; an entry ends at zero
}

// open counts the body of a request that nothing has read yet, or returns the
// reason to refuse the request. Holders share the limit like the slots of a lane.
// No body counts for more than one holder may have alone, so one that is larger
// than the limit can be sent too, and still leaves something to others.
func (b *openBodies) open(h holder, r *http.Request) (*openBody, string) {
	size := r.ContentLength
	if size < 0 {
		size = b.longest
	}
	size = min(size, b.limit-b.limit/(slotsPerFreeSlot+1))
	b.mu.Lock()
	defer b.mu.Unlock()
	held, free := b.held[h], b.limit-b.size-size
	switch {
	case free < 0:
		return nil, telemetry.ShedBodyLimit
	case held > 0 && held+size > slotsPerFreeSlot*free:
		return nil, telemetry.ShedCallerBodyShare
	}
	b.size += size
	b.held[h] = held + size
	return &openBody{ReadCloser: r.Body, all: b, holder: h, size: size}, ""
}

func (b *openBodies) largest() (size int64, caller string, held int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	caller, held = most(b.held)
	return b.size, caller, held
}

// openBody counts until its handler returns. A handler that lets go of the content
// before, for example while it streams a long answer, closes the body.
type openBody struct {
	io.ReadCloser
	all     *openBodies
	holder  holder
	size    int64 // what it counts for
	arrived int64
}

func (o *openBody) Read(p []byte) (int, error) {
	n, err := o.ReadCloser.Read(p)
	o.arrived += int64(n)
	if err == io.EOF {
		o.shrink(o.arrived) // a body of unknown length counted for more
	}
	return n, err
}

func (o *openBody) Close() error {
	o.shrink(0)
	return o.ReadCloser.Close()
}

// shrink gives back what the body counts for beyond size.
func (o *openBody) shrink(size int64) {
	b := o.all
	b.mu.Lock()
	defer b.mu.Unlock()
	less := o.size - size
	if less <= 0 {
		return
	}
	o.size = size
	b.size -= less
	if b.held[o.holder] -= less; b.held[o.holder] <= 0 {
		delete(b.held, o.holder)
	}
}

// loadShedder bounds how many API requests execute at once in this process.
// A request takes one slot of its lane for as long as its handler runs,
// including the whole of a long-lived stream (SSE, WebSocket, streamed model
// responses). Its route decides the lane (api.RouteRule.Lane), so gateway
// traffic, operators and ordinary callers' own requests cannot take each
// other's slots.
type loadShedder struct {
	lanes      map[string]*lane
	laneOf     func(*http.Request) string
	timeout    time.Duration
	retryAfter string
	bodyWait   func(http.Handler) http.Handler // limits it for bodies that are refused
	// onQueued, when set, runs after a request joins the queue (tests).
	onQueued func()
}

func newLoadShedder(cfg *config.Config, laneOf func(*http.Request) string) *loadShedder {
	timeout := cfg.EffectiveQueueTimeout()
	gateway := newLane(telemetry.LaneGateway, cfg.EffectiveMaxInFlight(), cfg.EffectiveMaxQueued())
	if limit := cfg.EffectiveMaxInFlightBodyBytes(); limit > 0 {
		gateway.bodies = &openBodies{limit: limit, longest: cfg.EffectiveMaxModelBodyBytes(), held: map[holder]int64{}}
	}
	admin, self := gateway, gateway
	if size := cfg.EffectiveAdminMaxInFlight(); size > 0 {
		admin = newLane(telemetry.LaneAdmin, size, cfg.EffectiveAdminMaxQueued())
		self = newLane(telemetry.LaneSelfService, size, cfg.EffectiveAdminMaxQueued())
	}
	return &loadShedder{
		lanes:      map[string]*lane{telemetry.LaneGateway: gateway, telemetry.LaneAdmin: admin, telemetry.LaneSelfService: self},
		laneOf:     laneOf,
		timeout:    timeout,
		retryAfter: strconv.Itoa(max(1, int(math.Ceil(timeout.Seconds())))),
		bodyWait:   api.LimitBodyWait(cfg.EffectiveReadHeaderTimeout()),
	}
}

type slotKey struct{}

// slot is a request's place in a lane.
type slot struct {
	lane    *lane
	limited bool // the caller's share of the lane is limited
	gateway bool // the route's lane, also when every route shares one
}

// admit gives the request a slot of its route's lane, or refuses it.
func (l *loadShedder) admit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if loadShedExemptPaths[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		ctx := r.Context()
		// One Instruments for the whole request, so the gauge's increment and
		// decrement land on the same instrument.
		m := telemetry.Metrics()
		name := l.laneOf(r)
		p := l.lanes[name]
		if !p.sem.TryAcquire(1) {
			if reason, ok := l.wait(ctx, m, p); !ok {
				l.refuse(w, r, p, reason)
				return
			}
		}
		p.inFlight.Add(1)
		m.AddHTTPInFlight(ctx, 1)
		m.AddHTTPLaneInFlight(ctx, p.name, 1)
		defer func() {
			p.inFlight.Add(-1)
			p.sem.Release(1)
			m.AddHTTPInFlight(ctx, -1)
			m.AddHTTPLaneInFlight(ctx, p.name, -1)
		}()
		// Operators and connectors may use their whole lane: a burst of theirs
		// waits in the queue rather than being refused.
		s := slot{lane: p, limited: name != telemetry.LaneAdmin, gateway: name == telemetry.LaneGateway}
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, slotKey{}, s)))
	})
}

// share keeps one caller from filling a lane, and the bodies of the gateway's
// requests within their limit. It runs once the caller is verified and before
// anything is read for the request, which holds its slot by then.
func (l *loadShedder) share(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := r.Context().Value(slotKey{}).(slot)
		if !ok { // a probe
			next.ServeHTTP(w, r)
			return
		}
		h := holder{caller: api.CallerKey(r), settles: r.URL.Path == api.EgressSettlePath}
		if !s.lane.take(h, s.limited) {
			l.refuse(w, r, s.lane, telemetry.ShedCallerShare)
			return
		}
		defer s.lane.give(h)
		// A settlement is small, and calls that are open must not keep it out.
		if b := s.lane.bodies; b != nil && s.gateway && !h.settles && r.ContentLength != 0 {
			body, reason := b.open(h, r)
			if body == nil {
				l.refuse(w, r, s.lane, reason)
				return
			}
			defer body.shrink(0)
			r.Body = body
		}
		next.ServeHTTP(w, r)
	})
}

// wait queues the request for a slot. It returns ok when the request holds a
// slot, otherwise the shed reason ("" when the caller went away first).
func (l *loadShedder) wait(ctx context.Context, m *telemetry.Instruments, p *lane) (reason string, ok bool) {
	if p.queued.Add(1) > p.maxQueued {
		p.queued.Add(-1)
		return telemetry.ShedQueueFull, false
	}
	m.AddHTTPQueued(ctx, 1)
	defer func() {
		p.queued.Add(-1)
		m.AddHTTPQueued(ctx, -1)
	}()
	if l.onQueued != nil {
		l.onQueued()
	}
	started := time.Now()
	waitCtx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()
	// Acquire is FIFO and never holds a slot when it returns an error.
	err := p.sem.Acquire(waitCtx, 1)
	waited := time.Since(started).Seconds()
	switch {
	case err == nil:
		m.RecordHTTPQueueWait(ctx, telemetry.QueueAdmitted, waited)
		return "", true
	case ctx.Err() != nil:
		// The caller cancelled (or disconnected) while queued.
		m.RecordHTTPQueueWait(ctx, telemetry.QueueCanceled, waited)
		return "", false
	default:
		m.RecordHTTPQueueWait(ctx, telemetry.QueueTimedOut, waited)
		return telemetry.ShedQueueTimeout, false
	}
}

// overShare says what a caller over its share is told.
var overShare = map[string]string{
	telemetry.ShedCallerShare:     "too many of your requests are running at once; wait for one to finish",
	telemetry.ShedCallerBodyShare: "your running requests are too large together; wait for one to finish",
}

// refuse answers a request that gets no slot or whose body does not fit. A full
// lane is the server's condition: 503. A caller over its share is told so with
// 429, which proxies do not count as a failing replica.
func (l *loadShedder) refuse(w http.ResponseWriter, r *http.Request, p *lane, reason string) {
	if reason == "" {
		w.Header().Set("Retry-After", l.retryAfter)
		api.RefuseRetryable(w, r, http.StatusServiceUnavailable, CodeServerOverloaded, "request cancelled while waiting for capacity", "")
		return
	}
	telemetry.Metrics().RecordHTTPShed(r.Context(), p.name, reason)
	p.logRefusal(reason)
	answer := func(w http.ResponseWriter, r *http.Request) {
		if message, ok := overShare[reason]; ok {
			w.Header().Set("Retry-After", "1")
			api.RefuseRetryable(w, r, http.StatusTooManyRequests, "RATE_LIMITED", message, reason)
			return
		}
		w.Header().Set("Retry-After", l.retryAfter)
		api.RefuseRetryable(w, r, http.StatusServiceUnavailable, CodeServerOverloaded, "server is overloaded; retry the request", reason)
	}
	if reason == telemetry.ShedBodyLimit || reason == telemetry.ShedCallerBodyShare {
		l.afterBody(w, r, p.bodies.longest, answer)
		return
	}
	answer(w, r)
}

// afterBody answers when the client has sent its body, which is dropped. Many clients
// send all of it before they read, and net/http closes a connection on which much of it
// is left: they would get an error instead of the answer. A client that asks first, with
// Expect: 100-continue, sends nothing, and nobody waits for more than longest.
func (l *loadShedder) afterBody(w http.ResponseWriter, r *http.Request, longest int64, answer http.HandlerFunc) {
	if r.Header.Get("Expect") != "" || r.ContentLength > longest {
		answer(w, r)
		return
	}
	l.bodyWait(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.CopyN(io.Discard, r.Body, longest)
		answer(w, r)
	})).ServeHTTP(w, r)
}
