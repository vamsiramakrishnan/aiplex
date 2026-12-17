package egresscallout

import (
	"bytes"

	"github.com/vamsiramakrishnan/aiplex/pkg/sse"
)

const (
	// DefaultMaxSSELineBytes bounds a single SSE line before discarding the event.
	DefaultMaxSSELineBytes = sse.DefaultMaxLineBytes
	// DefaultMaxSSEEventBytes bounds a single SSE event data payload before discarding the event.
	DefaultMaxSSEEventBytes = sse.DefaultMaxEventBytes
)

// SSEAccumulatorOption configures an SSEUsageAccumulator.
type SSEAccumulatorOption func(*SSEUsageAccumulator)

// WithMaxSSELineBytes sets the maximum bytes retained for a single SSE line.
// Values <= 0 are ignored.
func WithMaxSSELineBytes(limit int) SSEAccumulatorOption {
	return func(a *SSEUsageAccumulator) {
		if limit > 0 {
			a.maxLineBytes = limit
		}
	}
}

// WithMaxSSEEventBytes sets the maximum bytes retained for a single SSE event
// data payload. Values <= 0 are ignored.
func WithMaxSSEEventBytes(limit int) SSEAccumulatorOption {
	return func(a *SSEUsageAccumulator) {
		if limit > 0 {
			a.maxEventBytes = limit
		}
	}
}

// SSEUsageAccumulator incrementally parses SSE streams for usage metadata in
// bounded O(1) memory across arbitrary chunk boundaries. Framing is the
// shared WHATWG decoder (pkg/sse); this type keeps only the usage reduction.
type SSEUsageAccumulator struct {
	wireFormat        string
	maxLineBytes      int
	maxEventBytes     int
	decoder           *sse.Decoder
	sawOversizedEvent bool
	invalidBAICFrame  bool
	finished          bool
	merged            *ObservedUsage
}

// NewSSEUsageAccumulator constructs a bounded incremental SSE usage accumulator
// for wireFormat.
func NewSSEUsageAccumulator(wireFormat string, opts ...SSEAccumulatorOption) *SSEUsageAccumulator {
	acc := &SSEUsageAccumulator{
		wireFormat:    wireFormat,
		maxLineBytes:  DefaultMaxSSELineBytes,
		maxEventBytes: DefaultMaxSSEEventBytes,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(acc)
		}
	}
	// An oversized line or event is discarded and poisons the usage; the
	// stream itself keeps flowing. A final event without its blank line still
	// counts once the proxy has seen the end of the stream.
	acc.decoder = sse.NewDecoder(sse.Options{
		MaxLineBytes:       acc.maxLineBytes,
		MaxEventBytes:      acc.maxEventBytes,
		SkipOversized:      true,
		Oversize:           acc.markOversized,
		DispatchIncomplete: true,
	}, acc.event)
	return acc
}

// SawOversizedEvent reports whether any line or event exceeded configured bounds
// and was discarded.
func (a *SSEUsageAccumulator) SawOversizedEvent() bool {
	return a != nil && a.sawOversizedEvent
}

// Feed consumes the next raw byte slice from an SSE stream, handling arbitrary
// chunk boundaries, CRLF/LF/CR line endings, comments, and oversized events.
func (a *SSEUsageAccumulator) Feed(chunk []byte) {
	if a == nil || a.finished || len(chunk) == 0 {
		return
	}
	// Oversized input is skipped, never an error, and event never fails.
	_ = a.decoder.Feed(chunk)
}

// Finish concludes SSE accumulation. When endOfStream is false, buffered
// incomplete events are not flushed and usage is marked UsageUnknown=true with
// complete=false so truncated streams fail closed.
func (a *SSEUsageAccumulator) Finish(endOfStream bool) (*ObservedUsage, bool) {
	if a == nil {
		return &ObservedUsage{UsageUnknown: true}, false
	}
	if !endOfStream {
		return a.incompleteUsage(), false
	}
	if !a.finished {
		a.finished = true
		_ = a.decoder.Close()
	}
	if a.merged.validateWire(a.wireFormat) != nil {
		return &ObservedUsage{UsageUnknown: true}, false
	}
	if a.invalidBAICFrame || !isCompleteSSEUsage(a.wireFormat, a.merged) {
		return a.incompleteUsage(), false
	}
	out := a.merged.Clone()
	out.UsageUnknown = false
	return out, true
}

func (a *SSEUsageAccumulator) markOversized() {
	a.merged = nil
	a.sawOversizedEvent = true
	a.invalidBAICFrame = isBAICWire(a.wireFormat)
}

func (a *SSEUsageAccumulator) event(ev sse.Event) error {
	payload := bytes.TrimSpace(ev.Data)
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return nil
	}
	u, valid := parseUsageFrame(a.wireFormat, payload)
	if !valid {
		a.invalidBAICFrame = isBAICWire(a.wireFormat)
		a.merged = nil
		return nil
	}
	// BAIC reports cumulative snapshots. Only a prompt-only prefix can
	// supply a missing input count. Never carry a discount or total forward.
	if isBAICWire(a.wireFormat) {
		// A later cumulative snapshot can omit an earlier cache write.
		// Once seen, the four-meter tariff cannot settle this stream.
		if u.hasCacheWrite() {
			a.invalidBAICFrame = true
		}
		prev := a.merged
		a.merged = nil
		if prev != nil && prev.InputTokens != nil && prev.OutputTokens == nil && prev.TotalTokens == nil &&
			prev.ThoughtTokens == nil && u.Known() && u.InputTokens == nil {
			u.InputTokens = prev.InputTokens
		}
	}
	a.merged = mergeLatestSSEUsage(a.merged, u)
	return nil
}

func (a *SSEUsageAccumulator) incompleteUsage() *ObservedUsage {
	if a.merged == nil || a.merged.validateWire(a.wireFormat) != nil {
		return &ObservedUsage{UsageUnknown: true}
	}
	out := a.merged.Clone()
	out.UsageUnknown = true
	return out
}

func isCompleteSSEUsage(wireFormat string, merged *ObservedUsage) bool {
	if merged == nil {
		return false
	}
	switch wireFormat {
	case WireAnthropic:
		return merged.OutputTokens != nil
	case WireGenAI, WireBusinessAICode, WireCloudCodePA, WireAntigravityWeb, WireOpenAI:
		return merged.OutputTokens != nil || merged.TotalTokens != nil
	default:
		return false
	}
}
