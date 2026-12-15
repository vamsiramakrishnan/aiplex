package egresscallout

import "bytes"

const (
	// DefaultMaxSSELineBytes bounds a single SSE line before discarding the event.
	DefaultMaxSSELineBytes = 256 << 10
	// DefaultMaxSSEEventBytes bounds a single SSE event data payload before discarding the event.
	DefaultMaxSSEEventBytes = 512 << 10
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
// bounded O(1) memory across arbitrary chunk boundaries.
type SSEUsageAccumulator struct {
	wireFormat        string
	maxLineBytes      int
	maxEventBytes     int
	lineBuf           []byte
	eventBuf          []byte
	hasData           bool
	skipLine          bool
	skipEvent         bool
	sawOversizedEvent bool
	invalidBAICFrame  bool
	sawFirstLine      bool
	prevCR            bool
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
	i := 0
	if a.prevCR {
		a.prevCR = false
		if chunk[0] == '\n' {
			i = 1
		}
	}
	for i < len(chunk) {
		rel := bytes.IndexAny(chunk[i:], "\r\n")
		if rel < 0 {
			a.appendLineBytes(chunk[i:])
			return
		}
		if rel > 0 {
			a.appendLineBytes(chunk[i : i+rel])
		}
		sep := chunk[i+rel]
		a.endLine()
		i += rel + 1
		if sep == '\r' {
			if i < len(chunk) {
				if chunk[i] == '\n' {
					i++
				}
			} else {
				a.prevCR = true
			}
		}
	}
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
		if len(a.lineBuf) > 0 || a.skipLine {
			a.endLine()
		}
		if a.hasData || a.skipEvent {
			a.flushEvent()
		}
		a.lineBuf = nil
		a.eventBuf = nil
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

func (a *SSEUsageAccumulator) appendLineBytes(b []byte) {
	if a.skipLine || len(b) == 0 {
		return
	}
	if len(a.lineBuf)+len(b) > a.maxLineBytes {
		a.skipLine = true
		a.lineBuf = a.lineBuf[:0]
		a.markOversized()
		return
	}
	a.lineBuf = append(a.lineBuf, b...)
}

func (a *SSEUsageAccumulator) endLine() {
	wasSkipped := a.skipLine
	a.skipLine = false
	line := a.lineBuf
	a.lineBuf = a.lineBuf[:0]
	if wasSkipped {
		return
	}
	if !a.sawFirstLine {
		a.sawFirstLine = true
		line = bytes.TrimPrefix(line, []byte{0xef, 0xbb, 0xbf})
	}
	if len(line) == 0 {
		a.flushEvent()
		return
	}
	if a.skipEvent || !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	a.appendEventData(line[len("data:"):])
}

func (a *SSEUsageAccumulator) appendEventData(val []byte) {
	if len(val) > 0 && val[0] == ' ' {
		val = val[1:]
	}
	needed := len(val)
	if a.hasData {
		needed++
	}
	if len(a.eventBuf)+needed > a.maxEventBytes {
		a.markOversized()
		return
	}
	if a.hasData {
		a.eventBuf = append(a.eventBuf, '\n')
	}
	a.eventBuf = append(a.eventBuf, val...)
	a.hasData = true
}

func (a *SSEUsageAccumulator) markOversized() {
	a.merged = nil
	a.sawOversizedEvent = true
	a.invalidBAICFrame = isBAICWire(a.wireFormat)
	a.skipEvent = true
	a.hasData = false
	a.eventBuf = a.eventBuf[:0]
}

func (a *SSEUsageAccumulator) flushEvent() {
	skip := a.skipEvent
	hasData := a.hasData
	a.skipEvent = false
	a.hasData = false
	if skip || !hasData {
		a.eventBuf = a.eventBuf[:0]
		return
	}
	payload := bytes.TrimSpace(a.eventBuf)
	a.eventBuf = a.eventBuf[:0]
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return
	}
	u, valid := parseUsageFrame(a.wireFormat, payload)
	if !valid {
		a.invalidBAICFrame = isBAICWire(a.wireFormat)
		a.merged = nil
		return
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
