package hooks

import (
	"context"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Bounds of one incrementally inspected stream. Past either, the stream is
// refused (rule inspect_limit).
const (
	maxIncrementalText = 128 << 10
	maxIncrementalHeld = 1 << 20
)

// IncrementalCapable reports whether a stream in format can be inspected
// while it is forwarded under r. The hooks are checked again here because
// policies merge: one policy's incremental setting can meet another's hooks.
func IncrementalCapable(r Resolved, format string) bool {
	if format != FormatOpenAIChat && format != FormatAnthropicMessages {
		return false
	}
	if r.Streaming != StreamingIncremental || r.HoldBack < MinHoldBack || r.HoldBack > MaxHoldBack {
		return false
	}
	for _, h := range r.Hooks {
		if h.runsIn(PhaseResponse) && !incrementalHook(h.Hook) {
			return false
		}
	}
	return true
}

// heldEvent is one complete event waiting to be released. end is the stream
// text seen up to and including it.
type heldEvent struct {
	raw []byte
	end int
}

// Incremental inspects one streamed response as it arrives. It holds back
// every event whose text ends within the last Resolved.HoldBack bytes of text
// seen, and runs the response hooks over all text seen each time half that
// many new bytes arrive, and once at the end. A deny match longer than the
// hold-back can be partly released before it is refused.
//
// It is not safe for concurrent use.
type Incremental struct {
	rt       Runtime
	resolved Resolved
	meta     Meta
	format   string

	pending []byte      // bytes of the event not yet complete
	queue   []heldEvent // complete events not yet released
	held    int         // bytes in queue

	texts       []string       // text per locator, in first-seen order
	locators    map[string]int // locator to index in texts
	uninspected []Uninspected
	seen        map[string]bool // uninspected locators
	total       int             // bytes of text seen
	checked     int             // total at the last check
	unchecked   bool            // an uninspected part arrived since then

	out       Outcome // the last outcome only, so results are recorded once
	refused   bool
	delivered bool
}

// NewIncremental returns an inspector. If IncrementalCapable is false for r
// and format, the first Push or Close refuses.
func NewIncremental(rt Runtime, r Resolved, meta Meta, format string) *Incremental {
	return &Incremental{rt: rt, resolved: r, meta: meta, format: format, locators: map[string]int{}, seen: map[string]bool{}}
}

// Delivered reports whether any byte was ever released.
func (s *Incremental) Delivered() bool { return s.delivered }

// Push adds the next bytes of the stream and returns those that may now be
// sent. A non-nil outcome is a refusal: nothing is released with it or after.
func (s *Incremental) Push(ctx context.Context, chunk []byte) ([]byte, *Outcome) {
	if !s.ready() {
		return nil, s.refusal()
	}
	s.pending = append(s.pending, chunk...)
	if !s.take(ctx) {
		return nil, s.refusal()
	}
	if s.total > maxIncrementalText || s.held+len(s.pending) > maxIncrementalHeld {
		s.refusePolicy(http.StatusForbidden, CodeDenied, MessageResponse, "inspect_limit", Deny)
		return nil, s.refusal()
	}
	if s.unchecked || s.total-s.checked >= s.resolved.HoldBack/2 {
		if !s.check(ctx) {
			return nil, s.refusal()
		}
	}
	return s.release(s.checked - s.resolved.HoldBack), nil
}

// Close checks everything once more and releases the rest.
func (s *Incremental) Close(ctx context.Context) ([]byte, Outcome) {
	if !s.ready() {
		return nil, s.out
	}
	if len(s.pending) > 0 {
		s.refuseExtract(ctx, uninspectable("the stream ends inside an event"))
		return nil, s.out
	}
	if !s.check(ctx) {
		return nil, s.out
	}
	return s.release(s.total), s.out
}

// ready refuses an inspector that was built on input it cannot inspect, and
// reports whether the stream may still be processed.
func (s *Incremental) ready() bool {
	if !s.refused && !IncrementalCapable(s.resolved, s.format) {
		s.refusePolicy(http.StatusServiceUnavailable, CodeUnavailable, MessageUnavailable, "incremental_unsupported", usageledger.HookError)
	}
	return !s.refused
}

func (s *Incremental) refusal() *Outcome {
	out := s.out
	return &out
}

// take moves the complete events of pending into the queue and collects their
// text. A trailing carriage return stays pending: its line feed may follow.
func (s *Incremental) take(ctx context.Context) bool {
	rest := s.pending
	if n := len(rest); n > 0 && rest[n-1] == '\r' {
		rest = rest[:n-1]
	}
	used := 0
	for _, ev := range parseSSE(rest).events {
		if ev.doc == -2 {
			break
		}
		// One event at a time is complete input for the two formats: neither
		// extractor carries state from one event to the next.
		content, err := extractStream(s.format, ev.raw)
		if err != nil {
			s.refuseExtract(ctx, err)
			return false
		}
		s.collect(content)
		s.queue = append(s.queue, heldEvent{raw: ev.raw, end: s.total})
		s.held += len(ev.raw)
		used += len(ev.raw)
	}
	if used > 0 {
		// A new array: the queued events keep pointing into the old one.
		s.pending = append([]byte(nil), s.pending[used:]...)
	}
	return true
}

func (s *Incremental) collect(content *Content) {
	for _, p := range content.Parts {
		i, ok := s.locators[p.Locator]
		if !ok {
			i = len(s.texts)
			s.locators[p.Locator] = i
			s.texts = append(s.texts, "")
		}
		s.texts[i] += p.Text
		s.total += len(p.Text)
	}
	for _, u := range content.Uninspected {
		if !s.seen[u.Locator] {
			s.seen[u.Locator] = true
			s.uninspected = append(s.uninspected, u)
			s.unchecked = true
		}
	}
}

// check runs the response hooks over all text seen. A hook error or timeout
// comes back from Run as a refusal.
func (s *Incremental) check(ctx context.Context) bool {
	content := PlainText(s.texts)
	if len(content.Parts) != len(s.texts) {
		s.refuseExtract(ctx, uninspectable("the collected text cannot be inspected"))
		return false
	}
	content.Uninspected = s.uninspected
	out := Run(ctx, s.rt, s.resolved, s.meta, PhaseResponse, content, nil)
	switch {
	case out.Refused():
		s.refuse(out)
	case out.Action == Transform:
		// Events already released cannot be rewritten.
		refused := deny(http.StatusServiceUnavailable, CodeUnavailable, MessageUnavailable)
		refused.Results, refused.Uninspected = out.Results, out.Uninspected
		for i := range refused.Results {
			if refused.Results[i].Decision == Transform {
				refused.Results[i].Decision = usageledger.HookError
			}
		}
		s.refuse(refused)
	default:
		s.out, s.checked, s.unchecked = out, s.total, false
		return true
	}
	return false
}

// release returns the queued events that end at or before limit.
func (s *Incremental) release(limit int) []byte {
	var out []byte
	n := 0
	for ; n < len(s.queue) && s.queue[n].end <= limit; n++ {
		out = append(out, s.queue[n].raw...)
	}
	s.queue = s.queue[n:]
	s.held -= len(out)
	s.delivered = s.delivered || len(out) > 0
	return out
}

func (s *Incremental) refuseExtract(ctx context.Context, err error) {
	out := Run(ctx, s.rt, s.resolved, s.meta, PhaseResponse, nil, err)
	if !out.Refused() {
		// No response hook to decide it: still refuse.
		s.refusePolicy(http.StatusForbidden, CodeDenied, MessageUninspectable, "uninspectable", Deny)
		return
	}
	s.refuse(out)
}

// refusePolicy refuses for a reason no configured hook decided.
func (s *Incremental) refusePolicy(status int, code, message, rule, decision string) {
	out := deny(status, code, message)
	out.Uninspected = len(s.uninspected)
	out.Results = []usageledger.HookResult{{ID: "policy/" + rule, Type: "policy", Phase: PhaseResponse, Decision: decision, Rules: []usageledger.HookRuleCount{{ID: rule, Count: 1}}}}
	s.refuse(out)
}

// refuse ends the stream. After any delivery the refusing results say so, so
// the ledger does not call the response withheld.
func (s *Incremental) refuse(out Outcome) {
	if s.delivered {
		for i := range out.Results {
			r := &out.Results[i]
			if r.Decision == Deny || r.Decision == usageledger.HookError {
				r.Rules = append(r.Rules, usageledger.HookRuleCount{ID: usageledger.HookRulePartialDelivery, Count: 1})
			}
		}
	}
	s.out, s.refused = out, true
	s.pending, s.queue, s.held = nil, nil, 0
}
