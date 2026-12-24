package bridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/sse"
)

type anthropicCacheCreation struct {
	Ephemeral5mInputTokens *int64 `json:"ephemeral_5m_input_tokens,omitempty"`
	Ephemeral1hInputTokens *int64 `json:"ephemeral_1h_input_tokens,omitempty"`
}

type anthropicUsage struct {
	InputTokens              *int64                  `json:"input_tokens,omitempty"`
	OutputTokens             *int64                  `json:"output_tokens,omitempty"`
	CacheReadInputTokens     *int64                  `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens *int64                  `json:"cache_creation_input_tokens,omitempty"`
	CacheCreation            *anthropicCacheCreation `json:"cache_creation,omitempty"`
	OutputTokensDetails      *struct {
		ThinkingTokens *int64 `json:"thinking_tokens,omitempty"`
	} `json:"output_tokens_details,omitempty"`
}

func (u *anthropicUsage) effectiveCacheCreationTokens() *int64 {
	if u == nil {
		return nil
	}
	if u.CacheCreationInputTokens != nil {
		return u.CacheCreationInputTokens
	}
	if u.CacheCreation == nil {
		return nil
	}
	var total int64
	has := false
	if u.CacheCreation.Ephemeral5mInputTokens != nil {
		total += *u.CacheCreation.Ephemeral5mInputTokens
		has = true
	}
	if u.CacheCreation.Ephemeral1hInputTokens != nil {
		total += *u.CacheCreation.Ephemeral1hInputTokens
		has = true
	}
	if !has {
		return nil
	}
	return &total
}

func (u *anthropicUsage) hasAnyCounter() bool {
	if u == nil {
		return false
	}
	if u.InputTokens != nil || u.OutputTokens != nil || u.CacheReadInputTokens != nil || u.effectiveCacheCreationTokens() != nil {
		return true
	}
	return u.OutputTokensDetails != nil && u.OutputTokensDetails.ThinkingTokens != nil
}

type anthropicRespBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
}

type anthropicMessageResp struct {
	ID           string               `json:"id"`
	Type         string               `json:"type"`
	Role         string               `json:"role"`
	Model        string               `json:"model"`
	Content      []anthropicRespBlock `json:"content"`
	StopReason   string               `json:"stop_reason"`
	StopSequence *string              `json:"stop_sequence,omitempty"`
	Usage        *anthropicUsage      `json:"usage,omitempty"`
}

const (
	maxSSELineBytes       = 4 << 20
	maxSSEEventBytes      = 16 << 20
	maxToolInputBytes     = 4 << 20
	maxUnaryResponseBytes = 16 << 20
)

type streamBlockState struct {
	kind      string
	id        string
	name      string
	openAIIdx int
	inputBuf  strings.Builder
}

// StreamTranslator incrementally translates SSE bytes for a configured bridge
// and writes the translated SSE frames to an underlying io.Writer.
type StreamTranslator struct {
	mu         sync.Mutex
	w          io.Writer
	bridgeName string
	handler    streamHandler
	decoder    *sse.Decoder
	finished   bool
	failure    error
}

// NewStreamTranslator constructs a StreamTranslator that reads target-wire SSE
// frames written to it and emits translated source-wire SSE frames to w.
func NewStreamTranslator(w io.Writer, bridgeName, clientModel string) (*StreamTranslator, error) {
	if w == nil {
		return nil, fmt.Errorf("output writer is required")
	}
	a, ok := lookupAdapter(bridgeName)
	if !ok {
		return nil, fmt.Errorf("unsupported bridge %q", bridgeName)
	}
	return newStreamTranslator(w, bridgeName, a.newStream(w, clientModel, time.Now().Unix())), nil
}

func newStreamTranslatorWithCreated(w io.Writer, bridgeName, clientModel string, created int64) (*StreamTranslator, error) {
	if w == nil {
		return nil, fmt.Errorf("output writer is required")
	}
	a, ok := lookupAdapter(bridgeName)
	if !ok {
		return nil, fmt.Errorf("unsupported bridge %q", bridgeName)
	}
	return newStreamTranslator(w, bridgeName, a.newStream(w, clientModel, created)), nil
}

// newStreamTranslator frames upstream bytes with the shared WHATWG decoder
// (CR, LF or CRLF line endings, bounded lines and events). A final event
// without its blank line is still translated when the stream finishes.
func newStreamTranslator(w io.Writer, bridgeName string, handler streamHandler) *StreamTranslator {
	st := &StreamTranslator{w: w, bridgeName: bridgeName, handler: handler}
	st.decoder = sse.NewDecoder(sse.Options{
		MaxLineBytes:       maxSSELineBytes,
		MaxEventBytes:      maxSSEEventBytes,
		DispatchIncomplete: true,
	}, func(ev sse.Event) error {
		// Handlers may keep the data; the decoder reuses its buffer.
		return st.handler.consumeEvent(ev.Type, bytes.Clone(ev.Data))
	})
	return st
}

// failLocked ends a stream that has no further translation. The caller gets an error
// event, unless writing to the caller is what failed.
func (st *StreamTranslator) failLocked(err error) error {
	if !errors.As(err, new(deliveryError)) {
		_ = writeError(st.w, callerWire(st.bridgeName), "bridge_error", "upstream response could not be translated")
	}
	return sseBoundError(err)
}

func sseBoundError(err error) error {
	switch {
	case errors.Is(err, sse.ErrLineTooLong):
		return fmt.Errorf("SSE line exceeds maximum size (%d bytes)", maxSSELineBytes)
	case errors.Is(err, sse.ErrEventTooLarge):
		return fmt.Errorf("SSE event payload exceeds maximum size (%d bytes)", maxSSEEventBytes)
	}
	return err
}

// Write consumes an arbitrary slice of upstream SSE bytes, translating any
// completed SSE events immediately.
func (st *StreamTranslator) Write(p []byte) (int, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.failure != nil {
		return 0, st.failure
	}
	if st.finished {
		return 0, io.ErrClosedPipe
	}
	if err := st.decoder.Feed(p); err != nil {
		st.failure = st.failLocked(err)
		return 0, st.failure
	}
	return len(p), nil
}

func (st *StreamTranslator) Flush() { _ = st.FlushError() }

// FlushError preserves the first failure. Cleanup must never emit a new
// completion frame after part of a translated event failed to reach the client.
func (st *StreamTranslator) FlushError() error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.failure == nil && !st.finished {
		st.failure = flushWriter(st.w)
	}
	return st.failure
}

// Finish dispatches any pending SSE line/event without trailing newline and
// finalizes the stream translator. It is safe to call multiple times.
func (st *StreamTranslator) Finish() error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.finished || st.failure != nil {
		return st.failure
	}
	st.finished = true
	st.failure = st.finishLocked()
	return st.failure
}

func (st *StreamTranslator) finishLocked() error {
	if err := st.decoder.Close(); err != nil {
		return st.failLocked(err)
	}
	if err := st.handler.finish(); err != nil {
		return err
	}
	return flushWriter(st.w)
}

// Close implements io.Closer by calling Finish.
func (st *StreamTranslator) Close() error {
	return st.Finish()
}

// ResponseWriter wraps an http.ResponseWriter to translate upstream target-wire
// responses (both unary JSON and incremental SSE) back to the caller's source
// protocol across all supported bridges. Non-2xx responses (including >= 400
// errors) pass through unmodified.
type ResponseWriter struct {
	mu          sync.Mutex
	w           http.ResponseWriter
	bridgeName  string
	clientModel string
	stream      bool
	created     int64

	hdr         http.Header
	status      int
	wroteHeader bool
	passthrough bool
	finished    bool

	// Unary buffer
	buf bytes.Buffer

	// Streaming translator
	translator *StreamTranslator
	initErr    error
	failure    error
}

// NewResponseWriter returns a ResponseWriter that translates upstream responses
// into the source format implied by bridgeName.
func NewResponseWriter(w http.ResponseWriter, bridgeName, clientModel string, stream bool) *ResponseWriter {
	created := time.Now().Unix()
	rw := &ResponseWriter{
		w:           w,
		bridgeName:  bridgeName,
		clientModel: clientModel,
		stream:      stream,
		created:     created,
		hdr:         http.Header{},
	}
	if stream {
		tr, err := newStreamTranslatorWithCreated(w, bridgeName, clientModel, created)
		if err != nil {
			rw.initErr = err
		} else {
			rw.translator = tr
		}
	}
	return rw
}

// Passthrough reports whether the writer passed the upstream status/body
// straight through unmodified.
func (rw *ResponseWriter) Passthrough() bool {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	return rw.passthrough
}

func (rw *ResponseWriter) Header() http.Header {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if rw.passthrough {
		return rw.w.Header()
	}
	return rw.hdr
}

func (rw *ResponseWriter) WriteHeader(status int) {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	rw.writeHeaderLocked(status)
}

func (rw *ResponseWriter) writeHeaderLocked(status int) {
	if rw.wroteHeader {
		return
	}
	if status == 0 {
		status = http.StatusOK
	}
	rw.status = status
	rw.wroteHeader = true
	if IsPassthroughStatus(status) {
		rw.passthrough = true
		copyHeaders(rw.w.Header(), rw.hdr, true)
		rw.w.WriteHeader(status)
		return
	}
	if rw.stream {
		copyHeaders(rw.w.Header(), rw.hdr, false)
		rw.w.Header().Set("Content-Type", "text/event-stream")
		if rw.w.Header().Get("Cache-Control") == "" {
			rw.w.Header().Set("Cache-Control", "no-cache, no-transform")
		}
		rw.w.Header().Set("X-Accel-Buffering", "no")
		rw.w.WriteHeader(status)
		rw.failure = flushWriter(rw.w)
	}
}

func (rw *ResponseWriter) Write(p []byte) (int, error) {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if !rw.wroteHeader {
		rw.writeHeaderLocked(http.StatusOK)
	}
	if rw.failure != nil {
		return 0, rw.failure
	}
	if rw.finished {
		return 0, io.ErrClosedPipe
	}
	if rw.passthrough {
		n, err := rw.w.Write(p)
		if err == nil && n != len(p) {
			err = io.ErrShortWrite
		}
		rw.failure = err
		return n, err
	}
	if !rw.stream {
		if rw.buf.Len()+len(p) > maxUnaryResponseBytes {
			return 0, fmt.Errorf("upstream response exceeds maximum size (%d bytes)", maxUnaryResponseBytes)
		}
		return rw.buf.Write(p)
	}
	if rw.initErr != nil {
		return 0, rw.initErr
	}
	n, err := rw.translator.Write(p)
	rw.failure = err
	return n, err
}

func (rw *ResponseWriter) Flush() { _ = rw.FlushError() }

// FlushError carries transport failures through http.ResponseController.
func (rw *ResponseWriter) FlushError() error {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if rw.failure == nil && !rw.finished && (rw.passthrough || rw.stream) {
		rw.failure = flushWriter(rw.w)
	}
	return rw.failure
}

// Finish flushes any pending unary or trailing SSE state. It is safe to call
// multiple times.
func (rw *ResponseWriter) Finish() error {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if rw.finished || rw.failure != nil {
		return rw.failure
	}
	rw.finished = true
	rw.failure = rw.finishLocked()
	return rw.failure
}

func (rw *ResponseWriter) finishLocked() error {
	if !rw.wroteHeader {
		rw.writeHeaderLocked(http.StatusOK)
	}
	if rw.passthrough || rw.failure != nil {
		return rw.failure
	}
	if rw.stream {
		if rw.initErr != nil {
			return rw.initErr
		}
		return rw.translator.Finish()
	}

	raw := rw.buf.Bytes()
	var translated []byte
	var err error
	a, ok := lookupAdapter(rw.bridgeName)
	if !ok {
		err = fmt.Errorf("unsupported bridge %q", rw.bridgeName)
	} else {
		translated, err = a.translateResponse(rw.clientModel, rw.created, raw)
	}
	if err != nil {
		WriteBridgeError(rw.w, rw.bridgeName, http.StatusBadGateway, "upstream response could not be translated")
		return err
	}
	copyHeaders(rw.w.Header(), rw.hdr, false)
	rw.w.Header().Set("Content-Type", "application/json")
	rw.w.WriteHeader(rw.status)
	_, err = rw.w.Write(translated)
	return err
}

// deliveryError is a failure to write to the caller. Every other failure of a
// translation comes from an event that has none.
type deliveryError struct{ error }

func (e deliveryError) Unwrap() error { return e.error }

func flushWriter(w io.Writer) error {
	var err error
	switch f := w.(type) {
	case http.ResponseWriter:
		err = http.NewResponseController(f).Flush()
	case interface{ FlushError() error }:
		err = f.FlushError()
	case http.Flusher:
		f.Flush()
	}
	if err == nil || errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return deliveryError{err}
}

func copyHeaders(dst, src http.Header, includeLength bool) {
	for k, vals := range src {
		if !includeLength && strings.EqualFold(k, "Content-Length") {
			continue
		}
		dst[k] = append([]string(nil), vals...)
	}
}

// writeFrame sends one frame in a single Write and flushes it.
func writeFrame(w io.Writer, frame []byte) error {
	n, err := w.Write(frame)
	if err == nil && n != len(frame) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return deliveryError{err}
	}
	return flushWriter(w)
}

// writeSSEEvent writes one event (data split into one data line per line). An event
// name with CR or LF is refused.
func writeSSEEvent(w io.Writer, eventName string, data []byte) error {
	frame, err := sse.AppendEvent(nil, sse.Event{Type: eventName, Data: data})
	if err != nil {
		return err
	}
	return writeFrame(w, frame)
}

func writeJSONSSEEvent(w io.Writer, eventName string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeSSEEvent(w, eventName, b)
}

// callerWire is the shape of the events that the caller of a bridge reads.
func callerWire(bridgeName string) modelapi.StreamWire {
	switch adapters[bridgeName].spec.SourceWire {
	case WireAnthropic:
		return modelapi.StreamMessages
	case WireOpenAIChat:
		return modelapi.StreamOpenAI
	}
	return modelapi.StreamGoogle
}

// writeErrorEvent translates an error event of the upstream: one of the provider, or
// the one with which the gateway ends a stream that broke off. No stop follows it.
func writeErrorEvent(w io.Writer, wire modelapi.StreamWire, data []byte) error {
	var event struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &event)
	code, message := modelapi.StreamErrorCode(data), event.Error.Message
	if code == "" {
		code = "UPSTREAM_STREAM_ERROR"
	}
	if message == "" {
		message = "upstream stream error"
	}
	return writeError(w, wire, code, message)
}

func writeError(w io.Writer, wire modelapi.StreamWire, code, message string) error {
	status := http.StatusBadGateway
	if strings.EqualFold(code, "UPSTREAM_TIMEOUT") {
		status = http.StatusGatewayTimeout
	}
	return writeFrame(w, modelapi.StreamErrorEvent(wire, status, code, message))
}

// carriesError reports an error event of a wire that does not name its events.
func carriesError(data []byte) bool {
	var event struct {
		Error json.RawMessage `json:"error"`
	}
	return json.Unmarshal(data, &event) == nil && !isJSONNull(event.Error)
}

// ── Upstream Anthropic -> Client (GenAI / OpenAI) Stream ──────────────────

type anthropicToClientStream struct {
	w           io.Writer
	bridgeName  string
	clientModel string
	created     int64

	msgID       string
	model       string
	stopReason  string
	usage       anthropicUsage
	hasUsage    bool
	blocks      map[int]*streamBlockState
	toolCallSeq int
	sentRole    bool
	sentFinish  bool
	sawStop     bool
	sawError    bool
}

func newAnthropicToClientStream(w io.Writer, bridgeName, clientModel string, created int64) *anthropicToClientStream {
	return &anthropicToClientStream{
		w:           w,
		bridgeName:  bridgeName,
		clientModel: clientModel,
		created:     created,
		blocks:      map[int]*streamBlockState{},
	}
}

func (s *anthropicToClientStream) finish() error {
	if s.sawError || !s.sawStop || s.sentFinish {
		return nil
	}
	s.sentFinish = true
	if s.bridgeName == GenAIToAnthropic {
		cand := map[string]any{
			"index": 0,
			"content": map[string]any{
				"role":  "model",
				"parts": []any{},
			},
		}
		if s.stopReason != "" {
			cand["finishReason"] = mapStopReasonToGemini(s.stopReason)
		}
		frame := map[string]any{"candidates": []any{cand}}
		if m := s.effectiveModel(); m != "" {
			frame["modelVersion"] = m
		}
		if s.msgID != "" {
			frame["responseId"] = s.msgID
		}
		if s.hasUsage {
			if gm := buildGeminiUsage(&s.usage); len(gm) > 0 {
				frame["usageMetadata"] = gm
			}
		}
		return writeJSONSSEEvent(s.w, "", frame)
	}
	if s.bridgeName == OpenAIChatToAnthropic {
		if s.stopReason != "" {
			fr := mapStopReasonToOpenAI(s.stopReason)
			if err := s.writeOpenAIChunk(map[string]any{}, &fr, nil); err != nil {
				return err
			}
		}
		if s.hasUsage {
			if om := buildOpenAIUsage(&s.usage); len(om) > 0 {
				if err := s.writeOpenAIUsageChunk(om); err != nil {
					return err
				}
			}
		}
		return writeSSEEvent(s.w, "", []byte("[DONE]"))
	}
	return nil
}

func (s *anthropicToClientStream) sawTerminalError() bool { return s.sawError }

type anthropicSSEEnvelope struct {
	Type         string                `json:"type"`
	Index        int                   `json:"index"`
	Message      *anthropicMessageResp `json:"message"`
	ContentBlock *anthropicRespBlock   `json:"content_block"`
	Delta        *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *anthropicUsage `json:"usage"`
}

func (s *anthropicToClientStream) consumeEvent(eventName string, data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || s.sawError {
		return nil
	}
	var env anthropicSSEEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return fmt.Errorf("invalid Anthropic SSE event: %w", err)
	}
	if eventName == "" {
		eventName = env.Type
	}
	if env.Type != "" {
		eventName = env.Type
	}

	switch eventName {
	case "ping":
		return nil
	case "error":
		s.sawError = true
		return writeErrorEvent(s.w, callerWire(s.bridgeName), trimmed)
	case "message_start":
		return s.consumeMessageStart(env.Message)
	case "content_block_start":
		return s.consumeBlockStart(env.Index, env.ContentBlock)
	case "content_block_delta":
		return s.consumeBlockDelta(env.Index, env.Delta)
	case "content_block_stop":
		return s.consumeBlockStop(env.Index)
	case "message_delta":
		if env.Delta != nil && env.Delta.StopReason != "" {
			s.stopReason = env.Delta.StopReason
		}
		if env.Usage != nil {
			s.mergeUsage(env.Usage, true)
		}
		return nil
	case "message_stop":
		s.sawStop = true
		return nil
	}
	return nil
}

func (s *anthropicToClientStream) consumeMessageStart(msg *anthropicMessageResp) error {
	if msg != nil {
		if msg.ID != "" {
			s.msgID = msg.ID
		}
		if msg.Model != "" {
			s.model = msg.Model
		}
		if msg.Usage != nil {
			s.mergeUsage(msg.Usage, false)
		}
	}
	if s.bridgeName == OpenAIChatToAnthropic && !s.sentRole {
		s.sentRole = true
		return s.writeOpenAIChunk(map[string]any{
			"role":    "assistant",
			"content": "",
		}, nil, nil)
	}
	return nil
}

func (s *anthropicToClientStream) consumeBlockStart(index int, cb *anthropicRespBlock) error {
	if cb == nil {
		return nil
	}
	st := &streamBlockState{kind: cb.Type, id: cb.ID, name: cb.Name}
	s.blocks[index] = st
	switch cb.Type {
	case "text":
		if cb.Text != "" {
			return s.emitTextDelta(cb.Text)
		}
	case "thinking":
		if cb.Thinking != "" {
			return s.emitThinkingDelta(cb.Thinking)
		}
	case "tool_use":
		if s.bridgeName == OpenAIChatToAnthropic {
			st.openAIIdx = s.toolCallSeq
			s.toolCallSeq++
			return s.writeOpenAIChunk(map[string]any{
				"tool_calls": []any{
					map[string]any{
						"index": st.openAIIdx,
						"id":    st.id,
						"type":  "function",
						"function": map[string]any{
							"name":      st.name,
							"arguments": "",
						},
					},
				},
			}, nil, nil)
		}
	}
	return nil
}

func (s *anthropicToClientStream) consumeBlockDelta(index int, delta *struct {
	Type        string `json:"type"`
	Text        string `json:"text"`
	Thinking    string `json:"thinking"`
	Signature   string `json:"signature"`
	PartialJSON string `json:"partial_json"`
	StopReason  string `json:"stop_reason"`
}) error {
	if delta == nil {
		return nil
	}
	st := s.blocks[index]
	switch delta.Type {
	case "text_delta":
		return s.emitTextDelta(delta.Text)
	case "thinking_delta":
		return s.emitThinkingDelta(delta.Thinking)
	case "signature_delta":
		if s.bridgeName == GenAIToAnthropic && delta.Signature != "" {
			return s.emitGeminiPart(map[string]any{
				"thought":          true,
				"thoughtSignature": delta.Signature,
			})
		}
	case "input_json_delta":
		if st != nil && st.kind == "tool_use" {
			if s.bridgeName == GenAIToAnthropic {
				if st.inputBuf.Len()+len(delta.PartialJSON) > maxToolInputBytes {
					return fmt.Errorf("tool_use input JSON exceeds maximum size (%d bytes)", maxToolInputBytes)
				}
				st.inputBuf.WriteString(delta.PartialJSON)
			} else if s.bridgeName == OpenAIChatToAnthropic {
				return s.writeOpenAIChunk(map[string]any{
					"tool_calls": []any{
						map[string]any{
							"index": st.openAIIdx,
							"function": map[string]any{
								"arguments": delta.PartialJSON,
							},
						},
					},
				}, nil, nil)
			}
		}
	}
	return nil
}

func (s *anthropicToClientStream) consumeBlockStop(index int) error {
	st := s.blocks[index]
	if st == nil || st.kind != "tool_use" || s.bridgeName != GenAIToAnthropic {
		return nil
	}
	rawArgs := strings.TrimSpace(st.inputBuf.String())
	if rawArgs == "" {
		rawArgs = "{}"
	}
	args, err := decodeToolObject([]byte(rawArgs))
	if err != nil {
		return fmt.Errorf("invalid tool_use input JSON: %w", err)
	}
	fc := map[string]any{
		"name": st.name,
		"args": args,
	}
	if st.id != "" {
		fc["id"] = st.id
	}
	return s.emitGeminiPart(map[string]any{"functionCall": fc})
}

func (s *anthropicToClientStream) mergeUsage(u *anthropicUsage, final bool) {
	if u == nil {
		return
	}
	s.hasUsage = true
	if u.InputTokens != nil {
		s.usage.InputTokens = u.InputTokens
	}
	if u.CacheReadInputTokens != nil {
		s.usage.CacheReadInputTokens = u.CacheReadInputTokens
	}
	if u.CacheCreationInputTokens != nil {
		s.usage.CacheCreationInputTokens = u.CacheCreationInputTokens
	}
	if u.CacheCreation != nil {
		if s.usage.CacheCreation == nil {
			s.usage.CacheCreation = &anthropicCacheCreation{}
		}
		if u.CacheCreation.Ephemeral5mInputTokens != nil {
			s.usage.CacheCreation.Ephemeral5mInputTokens = u.CacheCreation.Ephemeral5mInputTokens
		}
		if u.CacheCreation.Ephemeral1hInputTokens != nil {
			s.usage.CacheCreation.Ephemeral1hInputTokens = u.CacheCreation.Ephemeral1hInputTokens
		}
	}
	if final && u.OutputTokens != nil {
		s.usage.OutputTokens = u.OutputTokens
	}
	if u.OutputTokensDetails != nil && u.OutputTokensDetails.ThinkingTokens != nil {
		if s.usage.OutputTokensDetails == nil {
			s.usage.OutputTokensDetails = &struct {
				ThinkingTokens *int64 `json:"thinking_tokens,omitempty"`
			}{}
		}
		s.usage.OutputTokensDetails.ThinkingTokens = u.OutputTokensDetails.ThinkingTokens
	}
}

func (s *anthropicToClientStream) effectiveModel() string {
	if s.model != "" {
		return s.model
	}
	return s.clientModel
}

func (s *anthropicToClientStream) emitTextDelta(text string) error {
	switch s.bridgeName {
	case GenAIToAnthropic:
		return s.emitGeminiPart(map[string]any{"text": text})
	case OpenAIChatToAnthropic:
		return s.writeOpenAIChunk(map[string]any{"content": text}, nil, nil)
	}
	return nil
}

func (s *anthropicToClientStream) emitThinkingDelta(thinking string) error {
	switch s.bridgeName {
	case GenAIToAnthropic:
		return s.emitGeminiPart(map[string]any{"text": thinking, "thought": true})
	case OpenAIChatToAnthropic:
		return s.writeOpenAIChunk(map[string]any{"reasoning_content": thinking}, nil, nil)
	}
	return nil
}

func (s *anthropicToClientStream) emitGeminiPart(part map[string]any) error {
	frame := map[string]any{
		"candidates": []any{
			map[string]any{
				"index": 0,
				"content": map[string]any{
					"role":  "model",
					"parts": []any{part},
				},
			},
		},
	}
	if m := s.effectiveModel(); m != "" {
		frame["modelVersion"] = m
	}
	if s.msgID != "" {
		frame["responseId"] = s.msgID
	}
	return writeJSONSSEEvent(s.w, "", frame)
}

func (s *anthropicToClientStream) writeOpenAIChunk(delta map[string]any, finishReason *string, usage map[string]any) error {
	id := s.msgID
	if id == "" {
		id = "chatcmpl-bridge"
	}
	var fr any
	if finishReason != nil {
		fr = *finishReason
	}
	chunk := map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": s.created,
		"model":   s.effectiveModel(),
		"choices": []any{
			map[string]any{
				"index":         0,
				"delta":         delta,
				"finish_reason": fr,
			},
		},
		"usage": usage,
	}
	return writeJSONSSEEvent(s.w, "", chunk)
}

func (s *anthropicToClientStream) writeOpenAIUsageChunk(usage map[string]any) error {
	id := s.msgID
	if id == "" {
		id = "chatcmpl-bridge"
	}
	chunk := map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": s.created,
		"model":   s.effectiveModel(),
		"choices": []any{},
		"usage":   usage,
	}
	return writeJSONSSEEvent(s.w, "", chunk)
}

// ── Upstream OpenAI Chat -> Client Anthropic Stream ───────────────────────

type openAIUsagePayload struct {
	PromptTokens        *int64 `json:"prompt_tokens"`
	CompletionTokens    *int64 `json:"completion_tokens"`
	TotalTokens         *int64 `json:"total_tokens"`
	PromptTokensDetails *struct {
		CachedTokens     *int64 `json:"cached_tokens"`
		CacheWriteTokens *int64 `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens *int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

type toolBlockState struct {
	blockIdx int
	id       string
	name     string
	closed   bool
}

type openAIToAnthropicStream struct {
	w               io.Writer
	clientModel     string
	msgID           string
	model           string
	sentStart       bool
	nextBlockIdx    int
	activeBlockOpen bool
	activeBlockIdx  int
	activeBlockKind string
	toolBlocks      map[int]toolBlockState
	toolBlockOrder  []int
	sawToolUse      bool
	toolCallSeq     int
	stopReason      string
	sawFinishReason bool
	usage           *anthropicUsage
	sawDone         bool
	sentTerminal    bool
	sawError        bool
}

func newOpenAIToAnthropicStream(w io.Writer, clientModel string) *openAIToAnthropicStream {
	return &openAIToAnthropicStream{
		w:           w,
		clientModel: clientModel,
		toolBlocks:  map[int]toolBlockState{},
	}
}

func (s *openAIToAnthropicStream) finish() error {
	if s.sawError || s.sentTerminal || (!s.sawDone && !s.sawFinishReason) {
		return nil
	}
	s.sentTerminal = true
	if err := s.ensureStarted(); err != nil {
		return err
	}
	if err := s.closeAllOpenBlocks(); err != nil {
		return err
	}
	sr := s.stopReason
	if sr == "" {
		if s.sawToolUse {
			sr = "tool_use"
		} else {
			sr = "end_turn"
		}
	}
	md := map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason":   sr,
			"stop_sequence": nil,
		},
	}
	if s.usage != nil && s.usage.hasAnyCounter() {
		md["usage"] = s.usage
	}
	if err := writeJSONSSEEvent(s.w, "message_delta", md); err != nil {
		return err
	}
	return writeJSONSSEEvent(s.w, "message_stop", map[string]any{
		"type": "message_stop",
	})
}

func (s *openAIToAnthropicStream) sawTerminalError() bool { return s.sawError }

func (s *openAIToAnthropicStream) effectiveModel() string {
	if s.model != "" {
		return s.model
	}
	return s.clientModel
}

func (s *openAIToAnthropicStream) ensureStarted() error {
	if s.sentStart {
		return nil
	}
	s.sentStart = true
	id := s.msgID
	if id == "" {
		id = "msg_bridge"
	}
	return writeJSONSSEEvent(s.w, "message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            id,
			"type":          "message",
			"role":          "assistant",
			"model":         s.effectiveModel(),
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         map[string]any{},
		},
	})
}

func (s *openAIToAnthropicStream) closeActiveBlock() error {
	if !s.activeBlockOpen {
		return nil
	}
	err := writeJSONSSEEvent(s.w, "content_block_stop", map[string]any{
		"type":  "content_block_stop",
		"index": s.activeBlockIdx,
	})
	s.activeBlockOpen = false
	s.activeBlockKind = ""
	return err
}

func (s *openAIToAnthropicStream) closeToolBlocks() error {
	for _, oaiIdx := range s.toolBlockOrder {
		tb, ok := s.toolBlocks[oaiIdx]
		if !ok || tb.closed {
			continue
		}
		if err := writeJSONSSEEvent(s.w, "content_block_stop", map[string]any{
			"type":  "content_block_stop",
			"index": tb.blockIdx,
		}); err != nil {
			return err
		}
		tb.closed = true
		s.toolBlocks[oaiIdx] = tb
	}
	return nil
}

func (s *openAIToAnthropicStream) closeAllOpenBlocks() error {
	if err := s.closeActiveBlock(); err != nil {
		return err
	}
	return s.closeToolBlocks()
}

func (s *openAIToAnthropicStream) openBlock(kind string, block map[string]any) error {
	if err := s.closeAllOpenBlocks(); err != nil {
		return err
	}
	idx := s.nextBlockIdx
	s.nextBlockIdx++
	s.activeBlockOpen = true
	s.activeBlockIdx = idx
	s.activeBlockKind = kind
	return writeJSONSSEEvent(s.w, "content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         idx,
		"content_block": block,
	})
}

func (s *openAIToAnthropicStream) emitDelta(delta map[string]any) error {
	return writeJSONSSEEvent(s.w, "content_block_delta", map[string]any{
		"type":  "content_block_delta",
		"index": s.activeBlockIdx,
		"delta": delta,
	})
}

type openAIToolCallDelta struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function *struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (s *openAIToAnthropicStream) consumeEvent(_ string, data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || s.sawError {
		return nil
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		s.sawDone = true
		return nil
	}
	if carriesError(trimmed) {
		s.sawError = true
		return writeErrorEvent(s.w, modelapi.StreamMessages, trimmed)
	}

	var chunk struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Index int `json:"index"`
			Delta struct {
				Role             string                `json:"role"`
				Content          string                `json:"content"`
				ReasoningContent string                `json:"reasoning_content"`
				Refusal          string                `json:"refusal"`
				ToolCalls        []openAIToolCallDelta `json:"tool_calls"`
			} `json:"delta"`
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
		Usage *openAIUsagePayload `json:"usage"`
	}
	if err := json.Unmarshal(trimmed, &chunk); err != nil {
		return fmt.Errorf("invalid OpenAI SSE chunk: %w", err)
	}
	if chunk.ID != "" {
		s.msgID = chunk.ID
	}
	if chunk.Model != "" {
		s.model = chunk.Model
	}
	if chunk.Usage != nil {
		u, err := translateOpenAIUsageToAnthropic(chunk.Usage)
		if err != nil {
			return err
		}
		if u != nil && u.hasAnyCounter() {
			s.usage = u
		}
	}
	if err := s.ensureStarted(); err != nil {
		return err
	}
	if len(chunk.Choices) == 0 {
		return nil
	}
	ch := chunk.Choices[0]
	if err := s.emitTextAndReasoning(ch.Delta.ReasoningContent, ch.Delta.Content, ch.Delta.Refusal); err != nil {
		return err
	}
	if err := s.applyToolCallDeltas(ch.Delta.ToolCalls); err != nil {
		return err
	}
	if ch.FinishReason != nil && *ch.FinishReason != "" {
		s.stopReason = mapOpenAIFinishReasonToAnthropic(*ch.FinishReason)
		s.sawFinishReason = true
		if err := s.closeAllOpenBlocks(); err != nil {
			return err
		}
	}
	return nil
}

func (s *openAIToAnthropicStream) emitTextAndReasoning(reasoning, content, refusal string) error {
	if reasoning != "" {
		if !s.activeBlockOpen || s.activeBlockKind != "thinking" {
			if err := s.openBlock("thinking", map[string]any{"type": "thinking", "thinking": "", "signature": ""}); err != nil {
				return err
			}
		}
		if err := s.emitDelta(map[string]any{"type": "thinking_delta", "thinking": reasoning}); err != nil {
			return err
		}
	}
	for _, txt := range []string{content, refusal} {
		if txt == "" {
			continue
		}
		if !s.activeBlockOpen || s.activeBlockKind != "text" {
			if err := s.openBlock("text", map[string]any{"type": "text", "text": ""}); err != nil {
				return err
			}
		}
		if err := s.emitDelta(map[string]any{"type": "text_delta", "text": txt}); err != nil {
			return err
		}
	}
	return nil
}

func (s *openAIToAnthropicStream) applyToolCallDeltas(toolCalls []openAIToolCallDelta) error {
	if len(toolCalls) == 0 {
		return nil
	}
	if err := s.closeActiveBlock(); err != nil {
		return err
	}
	for _, tc := range toolCalls {
		oaiIdx := 0
		if tc.Index != nil {
			oaiIdx = *tc.Index
		}
		tb, exists := s.toolBlocks[oaiIdx]
		if !exists || tb.closed {
			id := tc.ID
			if id == "" {
				id = fmt.Sprintf("toolu_b_%d", s.toolCallSeq)
				s.toolCallSeq++
			}
			name := ""
			if tc.Function != nil {
				name = tc.Function.Name
			}
			blockIdx := s.nextBlockIdx
			s.nextBlockIdx++
			if err := writeJSONSSEEvent(s.w, "content_block_start", map[string]any{
				"type":  "content_block_start",
				"index": blockIdx,
				"content_block": map[string]any{
					"type":  "tool_use",
					"id":    id,
					"name":  name,
					"input": map[string]any{},
				},
			}); err != nil {
				return err
			}
			tb = toolBlockState{blockIdx: blockIdx, id: id, name: name}
			s.toolBlocks[oaiIdx] = tb
			s.toolBlockOrder = append(s.toolBlockOrder, oaiIdx)
			s.sawToolUse = true
		}
		if tc.Function != nil && tc.Function.Arguments != "" {
			if err := writeJSONSSEEvent(s.w, "content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": tb.blockIdx,
				"delta": map[string]any{
					"type":         "input_json_delta",
					"partial_json": tc.Function.Arguments,
				},
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// ── Upstream GenAI -> Client Anthropic Stream ─────────────────────────────

type genAIUsagePayload struct {
	PromptTokenCount        *int64 `json:"promptTokenCount"`
	CachedContentTokenCount *int64 `json:"cachedContentTokenCount"`
	CandidatesTokenCount    *int64 `json:"candidatesTokenCount"`
	ThoughtsTokenCount      *int64 `json:"thoughtsTokenCount"`
	TotalTokenCount         *int64 `json:"totalTokenCount"`
}

type genAIPartPayload struct {
	Text             *string `json:"text"`
	Thought          bool    `json:"thought"`
	ThoughtSignature string  `json:"thoughtSignature"`
	FunctionCall     *struct {
		ID   string          `json:"id"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"functionCall"`
}

type genAICandidatePayload struct {
	Index   int `json:"index"`
	Content *struct {
		Role  string             `json:"role"`
		Parts []genAIPartPayload `json:"parts"`
	} `json:"content"`
	FinishReason string `json:"finishReason"`
}

type genAIResponsePayload struct {
	Candidates    []genAICandidatePayload `json:"candidates"`
	UsageMetadata *genAIUsagePayload      `json:"usageMetadata"`
	ModelVersion  string                  `json:"modelVersion"`
	ResponseID    string                  `json:"responseId"`
}

type genAIToAnthropicStream struct {
	w               io.Writer
	clientModel     string
	msgID           string
	model           string
	sentStart       bool
	nextBlockIdx    int
	activeBlockOpen bool
	activeBlockIdx  int
	activeBlockKind string
	sawToolUse      bool
	toolCallSeq     int
	stopReason      string
	sawFinishReason bool
	usage           *anthropicUsage
	sawStop         bool
	sawError        bool
}

func newGenAIToAnthropicStream(w io.Writer, clientModel string) *genAIToAnthropicStream {
	return &genAIToAnthropicStream{
		w:           w,
		clientModel: clientModel,
	}
}

func (s *genAIToAnthropicStream) finish() error {
	if s.sawError || s.sawStop || !s.sawFinishReason {
		return nil
	}
	s.sawStop = true
	if err := s.closeActiveBlock(); err != nil {
		return err
	}
	sr := s.stopReason
	if sr == "" {
		sr = mapGenAIFinishReasonToAnthropic("STOP", s.sawToolUse)
	}
	md := map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason":   sr,
			"stop_sequence": nil,
		},
	}
	if s.usage != nil && s.usage.hasAnyCounter() {
		md["usage"] = s.usage
	}
	if err := writeJSONSSEEvent(s.w, "message_delta", md); err != nil {
		return err
	}
	return writeJSONSSEEvent(s.w, "message_stop", map[string]any{
		"type": "message_stop",
	})
}

func (s *genAIToAnthropicStream) sawTerminalError() bool { return s.sawError }

func (s *genAIToAnthropicStream) effectiveModel() string {
	if s.model != "" {
		return s.model
	}
	return s.clientModel
}

func (s *genAIToAnthropicStream) closeActiveBlock() error {
	if !s.activeBlockOpen {
		return nil
	}
	err := writeJSONSSEEvent(s.w, "content_block_stop", map[string]any{
		"type":  "content_block_stop",
		"index": s.activeBlockIdx,
	})
	s.activeBlockOpen = false
	s.activeBlockKind = ""
	return err
}

func (s *genAIToAnthropicStream) openBlock(kind string, block map[string]any) error {
	if err := s.closeActiveBlock(); err != nil {
		return err
	}
	idx := s.nextBlockIdx
	s.nextBlockIdx++
	s.activeBlockOpen = true
	s.activeBlockIdx = idx
	s.activeBlockKind = kind
	return writeJSONSSEEvent(s.w, "content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         idx,
		"content_block": block,
	})
}

func (s *genAIToAnthropicStream) emitDelta(delta map[string]any) error {
	return writeJSONSSEEvent(s.w, "content_block_delta", map[string]any{
		"type":  "content_block_delta",
		"index": s.activeBlockIdx,
		"delta": delta,
	})
}

func (s *genAIToAnthropicStream) ensureStarted() error {
	if s.sentStart {
		return nil
	}
	s.sentStart = true
	id := s.msgID
	if id == "" {
		id = "msg_bridge"
	}
	startUsage := map[string]any{}
	if s.usage != nil {
		if s.usage.InputTokens != nil {
			startUsage["input_tokens"] = *s.usage.InputTokens
		}
		if s.usage.CacheReadInputTokens != nil {
			startUsage["cache_read_input_tokens"] = *s.usage.CacheReadInputTokens
		}
	}
	return writeJSONSSEEvent(s.w, "message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            id,
			"type":          "message",
			"role":          "assistant",
			"model":         s.effectiveModel(),
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         startUsage,
		},
	})
}

func (s *genAIToAnthropicStream) consumeEvent(_ string, data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || s.sawError {
		return nil
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		return nil
	}
	if carriesError(trimmed) {
		s.sawError = true
		return writeErrorEvent(s.w, modelapi.StreamMessages, trimmed)
	}

	var chunk genAIResponsePayload
	if err := json.Unmarshal(trimmed, &chunk); err != nil {
		return fmt.Errorf("invalid GenAI SSE chunk: %w", err)
	}
	if chunk.ResponseID != "" {
		s.msgID = chunk.ResponseID
	}
	if chunk.ModelVersion != "" {
		s.model = chunk.ModelVersion
	}
	if chunk.UsageMetadata != nil {
		u, err := translateGenAIUsageToAnthropic(chunk.UsageMetadata)
		if err != nil {
			return err
		}
		if u != nil && u.hasAnyCounter() {
			s.usage = u
		}
	}
	if err := s.ensureStarted(); err != nil {
		return err
	}
	if len(chunk.Candidates) == 0 {
		return nil
	}
	cand := chunk.Candidates[0]
	if cand.Content != nil {
		if err := s.emitCandidateParts(cand.Content.Parts); err != nil {
			return err
		}
	}
	if cand.FinishReason != "" && cand.FinishReason != "FINISH_REASON_UNSPECIFIED" {
		if err := s.closeActiveBlock(); err != nil {
			return err
		}
		s.stopReason = mapGenAIFinishReasonToAnthropic(cand.FinishReason, s.sawToolUse)
		s.sawFinishReason = true
	}
	return nil
}

func (s *genAIToAnthropicStream) emitCandidateParts(parts []genAIPartPayload) error {
	for _, part := range parts {
		switch {
		case part.Thought:
			if !s.activeBlockOpen || s.activeBlockKind != "thinking" {
				if err := s.openBlock("thinking", map[string]any{"type": "thinking", "thinking": "", "signature": ""}); err != nil {
					return err
				}
			}
			if part.Text != nil && *part.Text != "" {
				if err := s.emitDelta(map[string]any{"type": "thinking_delta", "thinking": *part.Text}); err != nil {
					return err
				}
			}
			if part.ThoughtSignature != "" {
				if err := s.emitDelta(map[string]any{"type": "signature_delta", "signature": part.ThoughtSignature}); err != nil {
					return err
				}
			}
		case part.Text != nil:
			if !s.activeBlockOpen || s.activeBlockKind != "text" {
				if err := s.openBlock("text", map[string]any{"type": "text", "text": ""}); err != nil {
					return err
				}
			}
			if *part.Text != "" {
				if err := s.emitDelta(map[string]any{"type": "text_delta", "text": *part.Text}); err != nil {
					return err
				}
			}
		case part.FunctionCall != nil:
			if err := s.emitFunctionCallPart(part.FunctionCall); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *genAIToAnthropicStream) emitFunctionCallPart(fc *struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}) error {
	if err := s.closeActiveBlock(); err != nil {
		return err
	}
	id := fc.ID
	if id == "" {
		id = fmt.Sprintf("toolu_b_%d", s.toolCallSeq)
		s.toolCallSeq++
	}
	argsBytes, err := marshalFunctionCallArgs(fc.Args)
	if err != nil {
		return err
	}
	idx := s.nextBlockIdx
	s.nextBlockIdx++
	s.sawToolUse = true
	if err := writeJSONSSEEvent(s.w, "content_block_start", map[string]any{
		"type":  "content_block_start",
		"index": idx,
		"content_block": map[string]any{
			"type":  "tool_use",
			"id":    id,
			"name":  fc.Name,
			"input": map[string]any{},
		},
	}); err != nil {
		return err
	}
	if err := writeJSONSSEEvent(s.w, "content_block_delta", map[string]any{
		"type":  "content_block_delta",
		"index": idx,
		"delta": map[string]any{
			"type":         "input_json_delta",
			"partial_json": string(argsBytes),
		},
	}); err != nil {
		return err
	}
	return writeJSONSSEEvent(s.w, "content_block_stop", map[string]any{
		"type":  "content_block_stop",
		"index": idx,
	})
}

func decodeToolObject(raw json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || isJSONNull(trimmed) {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, fmt.Errorf("tool input must be a JSON object")
	}
	var trailing any
	if dec.Decode(&trailing) == nil {
		return nil, fmt.Errorf("tool input contains trailing JSON")
	}
	return obj, nil
}

// ── Unary Translators ─────────────────────────────────────────────────────

func translateAnthropicUnaryToGenAI(clientModel string, raw []byte) ([]byte, error) {
	var msg anthropicMessageResp
	if err := json.Unmarshal(raw, &msg); err != nil || msg.Type != "message" {
		return nil, fmt.Errorf("invalid Anthropic message response")
	}
	parts := make([]any, 0, len(msg.Content))
	for _, b := range msg.Content {
		switch b.Type {
		case "text":
			parts = append(parts, map[string]any{"text": b.Text})
		case "thinking":
			p := map[string]any{"text": b.Thinking, "thought": true}
			if b.Signature != "" {
				p["thoughtSignature"] = b.Signature
			}
			parts = append(parts, p)
		case "tool_use":
			args, err := decodeToolObject(b.Input)
			if err != nil {
				return nil, err
			}
			fc := map[string]any{
				"name": b.Name,
				"args": args,
			}
			if b.ID != "" {
				fc["id"] = b.ID
			}
			parts = append(parts, map[string]any{"functionCall": fc})
		}
	}
	cand := map[string]any{
		"index": 0,
		"content": map[string]any{
			"role":  "model",
			"parts": parts,
		},
	}
	if msg.StopReason != "" {
		cand["finishReason"] = mapStopReasonToGemini(msg.StopReason)
	}
	out := map[string]any{
		"candidates": []any{cand},
	}
	if msg.Model != "" {
		out["modelVersion"] = msg.Model
	} else if clientModel != "" {
		out["modelVersion"] = clientModel
	}
	if msg.ID != "" {
		out["responseId"] = msg.ID
	}
	if msg.Usage != nil {
		if gm := buildGeminiUsage(msg.Usage); len(gm) > 0 {
			out["usageMetadata"] = gm
		}
	}
	return json.Marshal(out)
}

func translateAnthropicUnaryToOpenAI(clientModel string, created int64, raw []byte) ([]byte, error) {
	var msg anthropicMessageResp
	if err := json.Unmarshal(raw, &msg); err != nil || msg.Type != "message" {
		return nil, fmt.Errorf("invalid Anthropic message response")
	}
	var textParts []string
	var reasoningParts []string
	var toolCalls []any
	for _, b := range msg.Content {
		switch b.Type {
		case "text":
			textParts = append(textParts, b.Text)
		case "thinking":
			if b.Thinking != "" {
				reasoningParts = append(reasoningParts, b.Thinking)
			}
		case "tool_use":
			argsObj, err := decodeToolObject(b.Input)
			if err != nil {
				return nil, err
			}
			rawArgs, err := json.Marshal(argsObj)
			if err != nil {
				return nil, err
			}
			toolCalls = append(toolCalls, map[string]any{
				"id":   b.ID,
				"type": "function",
				"function": map[string]any{
					"name":      b.Name,
					"arguments": string(rawArgs),
				},
			})
		}
	}
	messageObj := map[string]any{
		"role": "assistant",
	}
	if len(textParts) > 0 || len(toolCalls) == 0 {
		messageObj["content"] = strings.Join(textParts, "")
	} else {
		messageObj["content"] = nil
	}
	if len(reasoningParts) > 0 {
		messageObj["reasoning_content"] = strings.Join(reasoningParts, "")
	}
	if len(toolCalls) > 0 {
		messageObj["tool_calls"] = toolCalls
	}
	var fr any
	if msg.StopReason != "" {
		fr = mapStopReasonToOpenAI(msg.StopReason)
	}
	id := msg.ID
	if id == "" {
		id = "chatcmpl-bridge"
	}
	model := msg.Model
	if model == "" {
		model = clientModel
	}
	out := map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": created,
		"model":   model,
		"choices": []any{
			map[string]any{
				"index":         0,
				"message":       messageObj,
				"finish_reason": fr,
			},
		},
	}
	if msg.Usage != nil {
		if om := buildOpenAIUsage(msg.Usage); len(om) > 0 {
			out["usage"] = om
		}
	}
	return json.Marshal(out)
}

func translateOpenAIUnaryToAnthropic(clientModel string, raw []byte) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return nil, fmt.Errorf("invalid OpenAI Chat Completions response")
	}
	if rawErr := top["error"]; rawErr != nil && !isJSONNull(rawErr) {
		return nil, fmt.Errorf("OpenAI response carried error object")
	}
	var resp struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Index   int `json:"index"`
			Message *struct {
				Role             string  `json:"role"`
				Content          *string `json:"content"`
				ReasoningContent *string `json:"reasoning_content"`
				Refusal          *string `json:"refusal"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function *struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
		Usage *openAIUsagePayload `json:"usage"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || len(resp.Choices) == 0 || resp.Choices[0].Message == nil {
		return nil, fmt.Errorf("invalid OpenAI Chat Completions response")
	}
	ch := resp.Choices[0]
	msg := ch.Message
	content := make([]anthropicRespBlock, 0, len(msg.ToolCalls)+2)
	if msg.ReasoningContent != nil && *msg.ReasoningContent != "" {
		content = append(content, anthropicRespBlock{
			Type:     "thinking",
			Thinking: *msg.ReasoningContent,
		})
	}
	if msg.Content != nil && *msg.Content != "" {
		content = append(content, anthropicRespBlock{
			Type: "text",
			Text: *msg.Content,
		})
	} else if msg.Refusal != nil && *msg.Refusal != "" {
		content = append(content, anthropicRespBlock{
			Type: "text",
			Text: *msg.Refusal,
		})
	} else if msg.Content != nil && len(msg.ToolCalls) == 0 && len(content) == 0 {
		content = append(content, anthropicRespBlock{
			Type: "text",
			Text: "",
		})
	}
	for i, tc := range msg.ToolCalls {
		if tc.Type != "" && tc.Type != "function" {
			return nil, fmt.Errorf("unsupported OpenAI tool call type %q", tc.Type)
		}
		if tc.Function == nil || strings.TrimSpace(tc.Function.Name) == "" {
			return nil, fmt.Errorf("OpenAI tool call missing function.name")
		}
		id := tc.ID
		if id == "" {
			id = fmt.Sprintf("toolu_b_%d", i)
		}
		argsStr := strings.TrimSpace(tc.Function.Arguments)
		if argsStr == "" {
			argsStr = "{}"
		}
		var argsObj map[string]any
		dec := json.NewDecoder(strings.NewReader(argsStr))
		dec.UseNumber()
		if err := dec.Decode(&argsObj); err != nil || argsObj == nil {
			return nil, fmt.Errorf("OpenAI tool call arguments must decode to a JSON object")
		}
		var trailing any
		if dec.Decode(&trailing) == nil {
			return nil, fmt.Errorf("OpenAI tool call arguments contain trailing JSON")
		}
		rawArgs, _ := json.Marshal(argsObj)
		content = append(content, anthropicRespBlock{
			Type:  "tool_use",
			ID:    id,
			Name:  tc.Function.Name,
			Input: rawArgs,
		})
	}

	var stopReason string
	if ch.FinishReason != nil && *ch.FinishReason != "" {
		stopReason = mapOpenAIFinishReasonToAnthropic(*ch.FinishReason)
	}
	var outUsage *anthropicUsage
	if resp.Usage != nil {
		u, err := translateOpenAIUsageToAnthropic(resp.Usage)
		if err != nil {
			return nil, err
		}
		if u != nil && u.hasAnyCounter() {
			outUsage = u
		}
	}
	id := resp.ID
	if id == "" {
		id = "msg_bridge"
	}
	model := resp.Model
	if model == "" {
		model = clientModel
	}
	return json.Marshal(anthropicMessageResp{
		ID:         id,
		Type:       "message",
		Role:       "assistant",
		Model:      model,
		Content:    content,
		StopReason: stopReason,
		Usage:      outUsage,
	})
}

func translateGenAIUnaryToAnthropic(clientModel string, raw []byte) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return nil, fmt.Errorf("invalid GenAI response")
	}
	if rawErr := top["error"]; rawErr != nil && !isJSONNull(rawErr) {
		return nil, fmt.Errorf("GenAI response carried error object")
	}
	var resp genAIResponsePayload
	if err := json.Unmarshal(raw, &resp); err != nil || len(resp.Candidates) == 0 {
		return nil, fmt.Errorf("invalid GenAI response")
	}
	cand := resp.Candidates[0]
	content := make([]anthropicRespBlock, 0)
	sawToolUse := false
	toolIdx := 0
	if cand.Content != nil {
		for _, part := range cand.Content.Parts {
			switch {
			case part.Thought:
				txt := ""
				if part.Text != nil {
					txt = *part.Text
				}
				content = append(content, anthropicRespBlock{
					Type:      "thinking",
					Thinking:  txt,
					Signature: part.ThoughtSignature,
				})
			case part.Text != nil:
				content = append(content, anthropicRespBlock{
					Type: "text",
					Text: *part.Text,
				})
			case part.FunctionCall != nil:
				if strings.TrimSpace(part.FunctionCall.Name) == "" {
					return nil, fmt.Errorf("GenAI functionCall missing name")
				}
				id := part.FunctionCall.ID
				if id == "" {
					id = fmt.Sprintf("toolu_b_%d", toolIdx)
					toolIdx++
				}
				argsBytes, err := marshalFunctionCallArgs(part.FunctionCall.Args)
				if err != nil {
					return nil, err
				}
				sawToolUse = true
				content = append(content, anthropicRespBlock{
					Type:  "tool_use",
					ID:    id,
					Name:  part.FunctionCall.Name,
					Input: argsBytes,
				})
			}
		}
	}

	stopReason := ""
	if cand.FinishReason != "" && cand.FinishReason != "FINISH_REASON_UNSPECIFIED" {
		stopReason = mapGenAIFinishReasonToAnthropic(cand.FinishReason, sawToolUse)
	}
	var outUsage *anthropicUsage
	if resp.UsageMetadata != nil {
		u, err := translateGenAIUsageToAnthropic(resp.UsageMetadata)
		if err != nil {
			return nil, err
		}
		if u != nil && u.hasAnyCounter() {
			outUsage = u
		}
	}
	id := resp.ResponseID
	if id == "" {
		id = "msg_bridge"
	}
	model := resp.ModelVersion
	if model == "" {
		model = clientModel
	}
	return json.Marshal(anthropicMessageResp{
		ID:         id,
		Type:       "message",
		Role:       "assistant",
		Model:      model,
		Content:    content,
		StopReason: stopReason,
		Usage:      outUsage,
	})
}

func marshalFunctionCallArgs(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || isJSONNull(raw) {
		return json.RawMessage(`{}`), nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, fmt.Errorf("functionCall.args must be a JSON object")
	}
	var trailing any
	if dec.Decode(&trailing) == nil {
		return nil, fmt.Errorf("functionCall.args contains trailing JSON")
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return b, nil
}

func translateOpenAIUsageToAnthropic(u *openAIUsagePayload) (*anthropicUsage, error) {
	if u == nil {
		return nil, nil
	}
	out := &anthropicUsage{}
	var cacheRead, cacheWrite *int64
	if u.PromptTokensDetails != nil {
		if u.PromptTokensDetails.CachedTokens != nil {
			if *u.PromptTokensDetails.CachedTokens < 0 {
				return nil, fmt.Errorf("invalid negative cached_tokens")
			}
			v := *u.PromptTokensDetails.CachedTokens
			cacheRead = &v
			out.CacheReadInputTokens = cacheRead
		}
		if u.PromptTokensDetails.CacheWriteTokens != nil {
			if *u.PromptTokensDetails.CacheWriteTokens < 0 {
				return nil, fmt.Errorf("invalid negative cache_write_tokens")
			}
			v := *u.PromptTokensDetails.CacheWriteTokens
			cacheWrite = &v
			out.CacheCreationInputTokens = cacheWrite
		}
	}
	if u.PromptTokens != nil {
		if *u.PromptTokens < 0 {
			return nil, fmt.Errorf("invalid negative prompt_tokens")
		}
		in := *u.PromptTokens
		if cacheRead != nil {
			in -= *cacheRead
		}
		if cacheWrite != nil {
			in -= *cacheWrite
		}
		if in < 0 {
			return nil, fmt.Errorf("cached/write tokens exceed prompt_tokens")
		}
		out.InputTokens = &in
	}
	var reasoning *int64
	if u.CompletionTokensDetails != nil && u.CompletionTokensDetails.ReasoningTokens != nil {
		if *u.CompletionTokensDetails.ReasoningTokens < 0 {
			return nil, fmt.Errorf("invalid negative reasoning_tokens")
		}
		v := *u.CompletionTokensDetails.ReasoningTokens
		reasoning = &v
		out.OutputTokensDetails = &struct {
			ThinkingTokens *int64 `json:"thinking_tokens,omitempty"`
		}{ThinkingTokens: reasoning}
	}
	if u.CompletionTokens != nil {
		if *u.CompletionTokens < 0 {
			return nil, fmt.Errorf("invalid negative completion_tokens")
		}
		if reasoning != nil && *reasoning > *u.CompletionTokens {
			return nil, fmt.Errorf("reasoning_tokens exceeds completion_tokens")
		}
		v := *u.CompletionTokens
		out.OutputTokens = &v
	}
	return out, nil
}

func translateGenAIUsageToAnthropic(u *genAIUsagePayload) (*anthropicUsage, error) {
	if u == nil {
		return nil, nil
	}
	out := &anthropicUsage{}
	var cached *int64
	if u.CachedContentTokenCount != nil {
		if *u.CachedContentTokenCount < 0 {
			return nil, fmt.Errorf("invalid negative cachedContentTokenCount")
		}
		v := *u.CachedContentTokenCount
		cached = &v
		out.CacheReadInputTokens = cached
	}
	if u.PromptTokenCount != nil {
		if *u.PromptTokenCount < 0 {
			return nil, fmt.Errorf("invalid negative promptTokenCount")
		}
		in := *u.PromptTokenCount
		if cached != nil {
			in -= *cached
		}
		if in < 0 {
			return nil, fmt.Errorf("cachedContentTokenCount exceeds promptTokenCount")
		}
		out.InputTokens = &in
	}
	var thoughts *int64
	if u.ThoughtsTokenCount != nil {
		if *u.ThoughtsTokenCount < 0 {
			return nil, fmt.Errorf("invalid negative thoughtsTokenCount")
		}
		v := *u.ThoughtsTokenCount
		thoughts = &v
		out.OutputTokensDetails = &struct {
			ThinkingTokens *int64 `json:"thinking_tokens,omitempty"`
		}{ThinkingTokens: thoughts}
	}
	if u.CandidatesTokenCount != nil {
		if *u.CandidatesTokenCount < 0 {
			return nil, fmt.Errorf("invalid negative candidatesTokenCount")
		}
		totalOut := *u.CandidatesTokenCount
		if thoughts != nil {
			totalOut += *thoughts
		}
		out.OutputTokens = &totalOut
	}
	return out, nil
}

func mapStopReasonToGemini(stop string) string {
	switch stop {
	case "end_turn", "stop_sequence", "pause_turn", "tool_use":
		return "STOP"
	case "max_tokens":
		return "MAX_TOKENS"
	case "refusal":
		return "SAFETY"
	default:
		return "OTHER"
	}
}

func mapStopReasonToOpenAI(stop string) string {
	switch stop {
	case "end_turn", "stop_sequence", "pause_turn":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		return "content_filter"
	default:
		return "stop"
	}
}

func mapOpenAIFinishReasonToAnthropic(finishReason string) string {
	switch finishReason {
	case "stop":
		return "end_turn"
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	case "content_filter":
		return "refusal"
	default:
		return "end_turn"
	}
}

func mapGenAIFinishReasonToAnthropic(finishReason string, hasToolUse bool) string {
	switch finishReason {
	case "STOP":
		if hasToolUse {
			return "tool_use"
		}
		return "end_turn"
	case "MAX_TOKENS":
		return "max_tokens"
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
		return "refusal"
	default:
		return "end_turn"
	}
}

func buildGeminiUsage(u *anthropicUsage) map[string]any {
	if u == nil {
		return nil
	}
	out := map[string]any{}
	cacheCreate := u.effectiveCacheCreationTokens()
	var promptTotal int64
	if u.InputTokens != nil {
		promptTotal = *u.InputTokens
		if u.CacheReadInputTokens != nil {
			promptTotal += *u.CacheReadInputTokens
		}
		if cacheCreate != nil {
			promptTotal += *cacheCreate
		}
		out["promptTokenCount"] = promptTotal
	}
	if u.CacheReadInputTokens != nil && *u.CacheReadInputTokens > 0 {
		out["cachedContentTokenCount"] = *u.CacheReadInputTokens
	}
	var thoughts *int64
	if u.OutputTokensDetails != nil && u.OutputTokensDetails.ThinkingTokens != nil && *u.OutputTokensDetails.ThinkingTokens >= 0 {
		t := *u.OutputTokensDetails.ThinkingTokens
		thoughts = &t
	}
	if u.OutputTokens != nil {
		candidates := *u.OutputTokens
		if thoughts != nil && *thoughts <= *u.OutputTokens {
			candidates -= *thoughts
			out["thoughtsTokenCount"] = *thoughts
		}
		out["candidatesTokenCount"] = candidates
		if u.InputTokens != nil {
			out["totalTokenCount"] = promptTotal + *u.OutputTokens
		}
	} else if thoughts != nil {
		out["thoughtsTokenCount"] = *thoughts
	}
	return out
}

func buildOpenAIUsage(u *anthropicUsage) map[string]any {
	if u == nil {
		return nil
	}
	out := map[string]any{}
	cacheCreate := u.effectiveCacheCreationTokens()
	var promptTotal int64
	if u.InputTokens != nil {
		promptTotal = *u.InputTokens
		if u.CacheReadInputTokens != nil {
			promptTotal += *u.CacheReadInputTokens
		}
		if cacheCreate != nil {
			promptTotal += *cacheCreate
		}
		out["prompt_tokens"] = promptTotal
	}
	ptDetails := map[string]any{}
	if u.CacheReadInputTokens != nil {
		ptDetails["cached_tokens"] = *u.CacheReadInputTokens
	}
	if cacheCreate != nil {
		ptDetails["cache_write_tokens"] = *cacheCreate
	}
	if len(ptDetails) > 0 {
		out["prompt_tokens_details"] = ptDetails
	}
	if u.OutputTokens != nil {
		out["completion_tokens"] = *u.OutputTokens
		if u.InputTokens != nil {
			out["total_tokens"] = promptTotal + *u.OutputTokens
		}
	}
	if u.OutputTokensDetails != nil && u.OutputTokensDetails.ThinkingTokens != nil {
		out["completion_tokens_details"] = map[string]any{
			"reasoning_tokens": *u.OutputTokensDetails.ThinkingTokens,
		}
	}
	return out
}
