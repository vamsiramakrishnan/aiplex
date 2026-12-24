package modelapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// AWS event stream framing (application/vnd.amazon.eventstream):
//
//	total length (uint32 BE) | headers length (uint32 BE) | prelude CRC32
//	headers | payload | message CRC32 (over everything before it)
//
// Header: name length (uint8), name, value type (uint8), value. CRCs are
// IEEE CRC-32. Each message is forwarded byte-for-byte after both checksums
// verify; a corrupted or truncated frame ends the stream as incomplete.
type eventMessage struct {
	raw     []byte
	headers map[string]string
	payload []byte
}

const (
	maxEventMessage  = 16 << 20
	eventStreamMedia = "application/vnd.amazon.eventstream"
)

var errEventStreamTruncated = errors.New("truncated event stream message")

func readEventMessage(r *bufio.Reader) (eventMessage, error) {
	prelude := make([]byte, 12)
	_, err := io.ReadFull(r, prelude)
	if err == io.EOF {
		return eventMessage{}, io.EOF
	}
	if err != nil {
		return eventMessage{}, insideMessage(err)
	}
	total := binary.BigEndian.Uint32(prelude[0:4])
	headersLength := binary.BigEndian.Uint32(prelude[4:8])
	if crc32.ChecksumIEEE(prelude[0:8]) != binary.BigEndian.Uint32(prelude[8:12]) {
		return eventMessage{}, fmt.Errorf("event stream prelude checksum mismatch")
	}
	if total < 16 || total > maxEventMessage || uint64(headersLength) > uint64(total)-16 {
		return eventMessage{}, fmt.Errorf("invalid event stream message length")
	}
	raw := make([]byte, total)
	copy(raw, prelude)
	if _, err = io.ReadFull(r, raw[12:]); err != nil {
		return eventMessage{}, insideMessage(err)
	}
	if crc32.ChecksumIEEE(raw[:total-4]) != binary.BigEndian.Uint32(raw[total-4:]) {
		return eventMessage{}, fmt.Errorf("event stream message checksum mismatch")
	}
	headers, err := parseEventHeaders(raw[12 : 12+headersLength])
	if err != nil {
		return eventMessage{}, err
	}
	return eventMessage{raw: raw, headers: headers, payload: raw[12+headersLength : total-4]}, nil
}

// insideMessage names a normal end in the middle of a message. A failure of the
// transport stays what it is.
func insideMessage(err error) error {
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return errEventStreamTruncated
	}
	return err
}

func parseEventHeaders(b []byte) (map[string]string, error) {
	out := map[string]string{}
	for len(b) > 0 {
		nameLength := int(b[0])
		if nameLength == 0 || len(b) < 1+nameLength+1 {
			return nil, fmt.Errorf("invalid event stream header")
		}
		name := string(b[1 : 1+nameLength])
		kind := b[1+nameLength]
		b = b[2+nameLength:]
		fixed := map[byte]int{0: 0, 1: 0, 2: 1, 3: 2, 4: 4, 5: 8, 8: 8, 9: 16}
		if size, ok := fixed[kind]; ok {
			if len(b) < size {
				return nil, fmt.Errorf("invalid event stream header value")
			}
			b = b[size:]
			continue
		}
		if kind != 6 && kind != 7 {
			return nil, fmt.Errorf("unknown event stream header type")
		}
		if len(b) < 2 {
			return nil, fmt.Errorf("invalid event stream header value")
		}
		size := int(binary.BigEndian.Uint16(b[:2]))
		if len(b) < 2+size {
			return nil, fmt.Errorf("invalid event stream header value")
		}
		if kind == 7 {
			if _, dup := out[name]; dup {
				return nil, fmt.Errorf("duplicate event stream header")
			}
			out[name] = string(b[2 : 2+size])
		}
		b = b[2+size:]
	}
	return out, nil
}

// encodeEventMessage frames string headers and a payload. The gateway sends its own
// error that way, in the protocol's form for an error outside the service model. It
// never re-encodes a frame of the upstream.
func encodeEventMessage(headers [][2]string, payload []byte) []byte {
	var h bytes.Buffer
	for _, kv := range headers {
		h.WriteByte(byte(len(kv[0])))
		h.WriteString(kv[0])
		h.WriteByte(7)
		_ = binary.Write(&h, binary.BigEndian, uint16(len(kv[1])))
		h.WriteString(kv[1])
	}
	total := uint32(12 + h.Len() + len(payload) + 4)
	out := make([]byte, 12, total)
	binary.BigEndian.PutUint32(out[0:4], total)
	binary.BigEndian.PutUint32(out[4:8], uint32(h.Len()))
	binary.BigEndian.PutUint32(out[8:12], crc32.ChecksumIEEE(out[0:8]))
	out = append(out, h.Bytes()...)
	out = append(out, payload...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out))
}

// bedrockStream reads the evidence of a Bedrock event stream. InvokeModel chunks
// carry model-native payloads ({"bytes": base64}); when the decoded payload is the
// Anthropic Messages event shape its cumulative usage is observed exactly as for
// Messages SSE (message_start input, cumulative message_delta, message_stop), and
// any other payload's usage stays unknown.
type bedrockStream struct {
	*exchange
	converse          bool
	events            int
	stopped, metadata bool            // ConverseStream
	invoke            messageProgress // Anthropic-shaped InvokeModel stream
	usage             *UsageObservation
}

// closed reports that the provider has ended its protocol. The last chunk of a model
// that is not Anthropic's has no mark, so there only an empty stream is not closed.
func (s *bedrockStream) closed() bool {
	switch {
	case s.converse:
		return s.stopped
	case s.invoke.phase != messageIdle:
		return s.invoke.phase == messageStopped
	}
	return s.events > 0
}

// complete reports a closed stream that had every part of its usage report: for
// Anthropic message_start, a final cumulative message_delta usage report and
// message_stop.
func (s *bedrockStream) complete() bool {
	return s.usage != nil && len(s.usage.Counters) > 0 && (s.converse || s.invoke.complete())
}

func (s *bedrockStream) handleMessage(message eventMessage) error {
	s.events++
	event := message.headers[":event-type"]
	switch kind := message.headers[":message-type"]; {
	case kind == "exception" || kind == "error":
		return &providerError{code: shortCode(message.headers[":exception-type"], message.headers[":error-code"]), event: message.raw}
	case kind == "event" && s.converse:
		return s.handleConverse(event, message.payload)
	case kind == "event" && event == "chunk":
		return s.handleChunk(message.payload)
	}
	return nil
}

func (s *bedrockStream) handleConverse(event string, payload []byte) error {
	if s.stopped && event != "metadata" {
		return errors.New("native data followed stream completion")
	}
	switch event {
	case "contentBlockDelta":
		s.run.received(nativePayload{data: payload})
	case "messageStop":
		var stop struct {
			Reason string `json:"stopReason"`
		}
		if json.Unmarshal(payload, &stop) != nil || stop.Reason == "" {
			return errors.New("invalid Bedrock stop event")
		}
		s.stopped = true
	case "metadata":
		if !s.stopped || s.metadata {
			return errors.New("invalid Bedrock metadata sequence")
		}
		s.metadata = true
		var metadata map[string]json.RawMessage
		if json.Unmarshal(payload, &metadata) != nil || metadata == nil {
			return errors.New("invalid Bedrock metadata event")
		}
		if raw := metadata["usage"]; raw != nil {
			counters, err := bedrockUsageCounters(raw)
			if err != nil {
				return err
			}
			s.usage = &UsageObservation{Source: "upstream", SurfaceID: s.g.surface.ID, OperationID: s.op.ID, Counters: counters, Cumulative: true}
			return s.observe()
		}
	}
	return nil
}

func (s *bedrockStream) handleChunk(payload []byte) error {
	if s.invoke.phase == messageStopped {
		return errors.New("native data followed stream completion")
	}
	var wrapper struct {
		Bytes []byte `json:"bytes"`
	}
	// An id that names a vendor other than Anthropic never reaches
	// this parser (bedrock_invoke_families.go).
	if json.Unmarshal(payload, &wrapper) != nil || !anthropicShaped(wrapper.Bytes) || !invokeRouteOf(s.r.Context()).anthropic {
		return nil
	}
	s.run.received(nativePayload{data: wrapper.Bytes})
	value, err := s.g.inspectJSON(s.r.Context(), s.owner, s.op, wrapper.Bytes, false, true)
	if err != nil {
		return err
	}
	if err := s.invoke.observe(value); err != nil {
		return err
	}
	if value.usage == nil {
		return nil
	}
	// Per-field last value wins: message_delta usage is cumulative
	// and replaces message_start counters; never summed.
	if s.usage == nil {
		s.usage = &UsageObservation{Source: "upstream", SurfaceID: s.g.surface.ID, OperationID: s.op.ID, Counters: map[string]int64{}, Cumulative: true}
	}
	for key, n := range value.usage.Counters {
		if prior, ok := s.usage.Counters[key]; ok && n < prior {
			return execution.ErrUsageRegression
		}
		s.usage.Counters[key] = n
	}
	if value.usage.ModelVersion != "" {
		s.usage.ModelVersion = value.usage.ModelVersion
	}
	if value.usage.ResourceID != "" {
		s.usage.ResourceID = value.usage.ResourceID
	}
	return s.observe()
}

// observe reports the usage so far. The end of the stream repeats it as final.
func (s *bedrockStream) observe() error {
	value := *s.usage
	value.Counters = maps.Clone(value.Counters)
	if s.run != nil {
		if err := s.run.observe(value); err != nil {
			return err
		}
	}
	s.g.emitLegacy(s.r.Context(), s.owner, &value)
	return nil
}

// handleEOF reports the final usage and settles the lease, if there is one.
func (s *bedrockStream) handleEOF() *fault {
	if !s.closed() {
		return s.fail(execution.ProtocolIncomplete, s.endedEarly(errNoLastEvent))
	}
	if !s.complete() {
		if err := observeVersionMetadata(s.run, jsonObservation{}); err != nil {
			return s.fail(execution.ProtocolComplete, err)
		}
		return s.settleStream(false)
	}
	s.usage.Terminal = true
	var err error
	if s.run != nil {
		s.run.modelIdentity(s.usage)
		err = normalizeForRun(s.op, s.usage, s.run)
	}
	if err == nil {
		err = s.observe()
	}
	if err != nil {
		return s.fail(execution.ProtocolComplete, err)
	}
	return s.settleStream(true)
}

// copyEventStream forwards verified Bedrock event-stream messages. Under an execution
// lease the end of the answer (messageStop and metadata of ConverseStream, or
// message_stop) is withheld until its usage is acknowledged, and an exception ends
// the relay. Without a lease the messages are relayed whatever their evidence says;
// only a message that is cut or damaged ends the stream, because it is not relayed.
func (x *exchange) copyEventStream() *fault {
	reader := bufio.NewReaderSize(x.response.Body, 64<<10)
	stream := &bedrockStream{exchange: x, converse: bedrockConverse(x.op)}
	readable := true
	var tail bytes.Buffer
	for {
		message, err := readEventMessage(reader)
		if x.gone() {
			err = context.Canceled
		}
		// As in relayLeased.
		if err == io.EOF || err == context.Canceled && stream.complete() {
			break
		}
		if err == errEventStreamTruncated {
			err = x.endedEarly(err)
		}
		if err != nil {
			return x.fail(execution.ProtocolIncomplete, err)
		}
		if readable {
			err = stream.handleMessage(message)
		}
		if err != nil && x.run != nil {
			protocol := execution.ProtocolIncomplete
			if errors.As(err, new(*providerError)) {
				protocol = execution.ProtocolComplete // the exception is the provider's last message
			}
			return x.fail(protocol, err)
		}
		if err != nil {
			readable = false
			x.noteProviderError(err)
		}
		if x.run != nil && (stream.stopped || stream.invoke.phase == messageStopped) {
			if tail.Len()+len(message.raw) > maxEventMessage {
				return x.fail(execution.ProtocolIncomplete, errBodyTooLarge)
			}
			tail.Write(message.raw)
		} else if _, err = x.Write(message.raw); err != nil && !(x.gone() && stream.complete()) {
			return x.undelivered(err)
		}
	}
	if x.run == nil && (!readable || !stream.closed()) {
		x.start() // the body may be empty
		return nil
	}
	if broken := stream.handleEOF(); broken != nil {
		return broken
	}
	if _, err := x.Write(tail.Bytes()); err != nil {
		return x.undelivered(err)
	}
	return nil
}
