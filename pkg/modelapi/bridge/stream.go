package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type anthropicUsage struct {
	InputTokens              *int64 `json:"input_tokens,omitempty"`
	OutputTokens             *int64 `json:"output_tokens,omitempty"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens,omitempty"`
	OutputTokensDetails      *struct {
		ThinkingTokens *int64 `json:"thinking_tokens,omitempty"`
	} `json:"output_tokens_details,omitempty"`
}

func (u *anthropicUsage) hasAnyCounter() bool {
	if u == nil {
		return false
	}
	if u.InputTokens != nil || u.OutputTokens != nil || u.CacheReadInputTokens != nil || u.CacheCreationInputTokens != nil {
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
	lineBuf    bytes.Buffer
	eventType  string
	dataLines  [][]byte
	finished   bool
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
	return &StreamTranslator{
		w:          w,
		bridgeName: bridgeName,
		handler:    a.newStream(w, clientModel, time.Now().Unix()),
	}, nil
}

func newStreamTranslatorWithCreated(w io.Writer, bridgeName, clientModel string, created int64) (*StreamTranslator, error) {
	if w == nil {
		return nil, fmt.Errorf("output writer is required")
	}
	a, ok := lookupAdapter(bridgeName)
	if !ok {
		return nil, fmt.Errorf("unsupported bridge %q", bridgeName)
	}
	return &StreamTranslator{
		w:          w,
		bridgeName: bridgeName,
		handler:    a.newStream(w, clientModel, created),
	}, nil
}

// Write consumes an arbitrary slice of upstream SSE bytes, translating any
// completed SSE events immediately.
func (st *StreamTranslator) Write(p []byte) (int, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := st.consumeBytesLocked(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Flush flushes the underlying writer if it implements http.Flusher.
func (st *StreamTranslator) Flush() {
	st.mu.Lock()
	defer st.mu.Unlock()
	flushWriter(st.w)
}

// Finish dispatches any pending complete SSE frame without trailing newline and
// finalizes the stream translator. It is safe to call multiple times.
func (st *StreamTranslator) Finish() error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.finished {
		return nil
	}
	st.finished = true
	if st.lineBuf.Len() == 0 && len(st.dataLines) > 0 {
		if err := st.dispatchEventLocked(); err != nil {
			return err
		}
	}
	if err := st.handler.finish(); err != nil {
		return err
	}
	flushWriter(st.w)
	return nil
}

// Close implements io.Closer by calling Finish.
func (st *StreamTranslator) Close() error {
	return st.Finish()
}

func (st *StreamTranslator) consumeBytesLocked(p []byte) error {
	for _, b := range p {
		if b != '\n' {
			st.lineBuf.WriteByte(b)
			continue
		}
		line := st.lineBuf.Bytes()
		st.lineBuf.Reset()
		line = bytes.TrimSuffix(line, []byte("\r"))
		if len(line) == 0 {
			if len(st.dataLines) > 0 || st.eventType != "" {
				if err := st.dispatchEventLocked(); err != nil {
					return err
				}
			}
			continue
		}
		if line[0] == ':' {
			continue
		}
		field, val, found := bytes.Cut(line, []byte(":"))
		if !found {
			continue
		}
		val = bytes.TrimPrefix(val, []byte(" "))
		switch string(field) {
		case "event":
			st.eventType = string(val)
		case "data":
			cp := append([]byte(nil), val...)
			st.dataLines = append(st.dataLines, cp)
		}
	}
	return nil
}

func (st *StreamTranslator) dispatchEventLocked() error {
	eventName := st.eventType
	data := bytes.Join(st.dataLines, []byte("\n"))
	st.eventType = ""
	st.dataLines = nil
	return st.handler.consumeEvent(eventName, data)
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
		flushWriter(rw.w)
	}
}

func (rw *ResponseWriter) Write(p []byte) (int, error) {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if !rw.wroteHeader {
		rw.writeHeaderLocked(http.StatusOK)
	}
	if rw.passthrough {
		return rw.w.Write(p)
	}
	if !rw.stream {
		return rw.buf.Write(p)
	}
	if rw.initErr != nil {
		return 0, rw.initErr
	}
	return rw.translator.Write(p)
}

func (rw *ResponseWriter) Flush() {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if rw.passthrough || rw.stream {
		flushWriter(rw.w)
	}
}

// Finish flushes any pending unary or trailing SSE state. It is safe to call
// multiple times.
func (rw *ResponseWriter) Finish() error {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if rw.finished {
		return nil
	}
	rw.finished = true
	if !rw.wroteHeader {
		rw.writeHeaderLocked(http.StatusOK)
	}
	if rw.passthrough {
		return nil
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

func flushWriter(w io.Writer) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func copyHeaders(dst, src http.Header, includeLength bool) {
	for k, vals := range src {
		if !includeLength && strings.EqualFold(k, "Content-Length") {
			continue
		}
		dst[k] = append([]string(nil), vals...)
	}
}

func writeSSEEvent(w io.Writer, eventName string, data []byte) error {
	var frame bytes.Buffer
	if eventName != "" {
		frame.WriteString("event: ")
		frame.WriteString(eventName)
		frame.WriteByte('\n')
	}
	frame.WriteString("data: ")
	frame.Write(data)
	frame.WriteString("\n\n")
	if _, err := w.Write(frame.Bytes()); err != nil {
		return err
	}
	flushWriter(w)
	return nil
}

func writeJSONSSEEvent(w io.Writer, eventName string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeSSEEvent(w, eventName, b)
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

func (s *anthropicToClientStream) finish() error            { return nil }
func (s *anthropicToClientStream) sawTerminalError() bool { return s.sawError }

func (s *anthropicToClientStream) consumeEvent(eventName string, data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	var env struct {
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
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil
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
		return writeSSEEvent(s.w, "", trimmed)

	case "message_start":
		if env.Message != nil {
			if env.Message.ID != "" {
				s.msgID = env.Message.ID
			}
			if env.Message.Model != "" {
				s.model = env.Message.Model
			}
			if env.Message.Usage != nil {
				s.mergeUsage(env.Message.Usage, false)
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

	case "content_block_start":
		if env.ContentBlock == nil {
			return nil
		}
		st := &streamBlockState{
			kind: env.ContentBlock.Type,
			id:   env.ContentBlock.ID,
			name: env.ContentBlock.Name,
		}
		s.blocks[env.Index] = st
		switch env.ContentBlock.Type {
		case "text":
			if env.ContentBlock.Text != "" {
				return s.emitTextDelta(env.ContentBlock.Text)
			}
		case "thinking":
			if env.ContentBlock.Thinking != "" {
				return s.emitThinkingDelta(env.ContentBlock.Thinking)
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

	case "content_block_delta":
		if env.Delta == nil {
			return nil
		}
		st := s.blocks[env.Index]
		switch env.Delta.Type {
		case "text_delta":
			return s.emitTextDelta(env.Delta.Text)
		case "thinking_delta":
			return s.emitThinkingDelta(env.Delta.Thinking)
		case "signature_delta":
			if s.bridgeName == GenAIToAnthropic && env.Delta.Signature != "" {
				return s.emitGeminiPart(map[string]any{
					"thought":          true,
					"thoughtSignature": env.Delta.Signature,
				})
			}
		case "input_json_delta":
			if st != nil && st.kind == "tool_use" {
				if s.bridgeName == GenAIToAnthropic {
					st.inputBuf.WriteString(env.Delta.PartialJSON)
				} else if s.bridgeName == OpenAIChatToAnthropic {
					return s.writeOpenAIChunk(map[string]any{
						"tool_calls": []any{
							map[string]any{
								"index": st.openAIIdx,
								"function": map[string]any{
									"arguments": env.Delta.PartialJSON,
								},
							},
						},
					}, nil, nil)
				}
			}
		}
		return nil

	case "content_block_stop":
		st := s.blocks[env.Index]
		if st != nil && st.kind == "tool_use" && s.bridgeName == GenAIToAnthropic {
			rawArgs := strings.TrimSpace(st.inputBuf.String())
			if rawArgs == "" {
				rawArgs = "{}"
			}
			var args any
			if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
				args = map[string]any{}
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
		return nil

	case "message_delta":
		if env.Delta != nil && env.Delta.StopReason != "" {
			s.stopReason = env.Delta.StopReason
		}
		if env.Usage != nil {
			s.mergeUsage(env.Usage, true)
		}
		if s.bridgeName == OpenAIChatToAnthropic && s.stopReason != "" && !s.sentFinish {
			s.sentFinish = true
			fr := mapStopReasonToOpenAI(s.stopReason)
			return s.writeOpenAIChunk(map[string]any{}, &fr, nil)
		}
		return nil

	case "message_stop":
		s.sawStop = true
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
			frame := map[string]any{
				"candidates": []any{cand},
			}
			if m := s.effectiveModel(); m != "" {
				frame["modelVersion"] = m
			}
			if s.msgID != "" {
				frame["responseId"] = s.msgID
			}
			if s.hasUsage {
				frame["usageMetadata"] = buildGeminiUsage(&s.usage)
			}
			return writeJSONSSEEvent(s.w, "", frame)
		}
		if s.bridgeName == OpenAIChatToAnthropic {
			if !s.sentFinish && s.stopReason != "" {
				s.sentFinish = true
				fr := mapStopReasonToOpenAI(s.stopReason)
				if err := s.writeOpenAIChunk(map[string]any{}, &fr, nil); err != nil {
					return err
				}
			}
			if s.hasUsage {
				if err := s.writeOpenAIUsageChunk(buildOpenAIUsage(&s.usage)); err != nil {
					return err
				}
			}
			return writeSSEEvent(s.w, "", []byte("[DONE]"))
		}
	}
	return nil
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

type openAIToAnthropicStream struct {
	w                io.Writer
	clientModel      string
	msgID            string
	model            string
	sentStart        bool
	nextBlockIdx     int
	activeBlockOpen  bool
	activeBlockIdx   int
	activeBlockKind  string
	activeToolOAIIdx int
	sawToolUse       bool
	toolCallSeq      int
	stopReason       string
	usage            *anthropicUsage
	sawDone          bool
	sawError         bool
}

func newOpenAIToAnthropicStream(w io.Writer, clientModel string) *openAIToAnthropicStream {
	return &openAIToAnthropicStream{
		w:                w,
		clientModel:      clientModel,
		activeToolOAIIdx: -1,
	}
}

func (s *openAIToAnthropicStream) finish() error            { return nil }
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
	s.activeToolOAIIdx = -1
	return err
}

func (s *openAIToAnthropicStream) openBlock(kind string, block map[string]any) error {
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

func (s *openAIToAnthropicStream) emitDelta(delta map[string]any) error {
	return writeJSONSSEEvent(s.w, "content_block_delta", map[string]any{
		"type":  "content_block_delta",
		"index": s.activeBlockIdx,
		"delta": delta,
	})
}

func (s *openAIToAnthropicStream) consumeEvent(_ string, data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || s.sawError {
		return nil
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		if s.sawDone {
			return nil
		}
		s.sawDone = true
		if err := s.ensureStarted(); err != nil {
			return err
		}
		if err := s.closeActiveBlock(); err != nil {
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

	if errFrame, isErr := normalizeSSEErrorFrame(trimmed); isErr {
		s.sawError = true
		return writeSSEEvent(s.w, "error", errFrame)
	}

	var chunk struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Index int `json:"index"`
			Delta struct {
				Role             string `json:"role"`
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Refusal          string `json:"refusal"`
				ToolCalls        []struct {
					Index    *int   `json:"index"`
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function *struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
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
	if ch.Delta.ReasoningContent != "" {
		if !s.activeBlockOpen || s.activeBlockKind != "thinking" {
			if err := s.openBlock("thinking", map[string]any{"type": "thinking", "thinking": "", "signature": ""}); err != nil {
				return err
			}
		}
		if err := s.emitDelta(map[string]any{"type": "thinking_delta", "thinking": ch.Delta.ReasoningContent}); err != nil {
			return err
		}
	}
	if ch.Delta.Content != "" {
		if !s.activeBlockOpen || s.activeBlockKind != "text" {
			if err := s.openBlock("text", map[string]any{"type": "text", "text": ""}); err != nil {
				return err
			}
		}
		if err := s.emitDelta(map[string]any{"type": "text_delta", "text": ch.Delta.Content}); err != nil {
			return err
		}
	}
	if ch.Delta.Refusal != "" {
		if !s.activeBlockOpen || s.activeBlockKind != "text" {
			if err := s.openBlock("text", map[string]any{"type": "text", "text": ""}); err != nil {
				return err
			}
		}
		if err := s.emitDelta(map[string]any{"type": "text_delta", "text": ch.Delta.Refusal}); err != nil {
			return err
		}
	}
	for _, tc := range ch.Delta.ToolCalls {
		oaiIdx := 0
		if tc.Index != nil {
			oaiIdx = *tc.Index
		}
		if !s.activeBlockOpen || s.activeBlockKind != "tool_use" || s.activeToolOAIIdx != oaiIdx {
			id := tc.ID
			if id == "" {
				id = fmt.Sprintf("toolu_b_%d", s.toolCallSeq)
				s.toolCallSeq++
			}
			name := ""
			if tc.Function != nil {
				name = tc.Function.Name
			}
			if err := s.openBlock("tool_use", map[string]any{
				"type":  "tool_use",
				"id":    id,
				"name":  name,
				"input": map[string]any{},
			}); err != nil {
				return err
			}
			s.activeToolOAIIdx = oaiIdx
			s.sawToolUse = true
		}
		if tc.Function != nil && tc.Function.Arguments != "" {
			if err := s.emitDelta(map[string]any{
				"type":         "input_json_delta",
				"partial_json": tc.Function.Arguments,
			}); err != nil {
				return err
			}
		}
	}
	if ch.FinishReason != nil && *ch.FinishReason != "" {
		s.stopReason = mapOpenAIFinishReasonToAnthropic(*ch.FinishReason)
		if err := s.closeActiveBlock(); err != nil {
			return err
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

func (s *genAIToAnthropicStream) finish() error            { return nil }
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

func (s *genAIToAnthropicStream) consumeEvent(_ string, data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || s.sawError {
		return nil
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		return nil
	}
	if errFrame, isErr := normalizeSSEErrorFrame(trimmed); isErr {
		s.sawError = true
		return writeSSEEvent(s.w, "error", errFrame)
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
	if !s.sentStart {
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
		if err := writeJSONSSEEvent(s.w, "message_start", map[string]any{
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
		}); err != nil {
			return err
		}
	}
	if len(chunk.Candidates) == 0 {
		return nil
	}
	cand := chunk.Candidates[0]
	if cand.Content != nil {
		for _, part := range cand.Content.Parts {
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
				if err := s.closeActiveBlock(); err != nil {
					return err
				}
				id := part.FunctionCall.ID
				if id == "" {
					id = fmt.Sprintf("toolu_b_%d", s.toolCallSeq)
					s.toolCallSeq++
				}
				argsBytes, err := marshalFunctionCallArgs(part.FunctionCall.Args)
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
						"name":  part.FunctionCall.Name,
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
				if err := writeJSONSSEEvent(s.w, "content_block_stop", map[string]any{
					"type":  "content_block_stop",
					"index": idx,
				}); err != nil {
					return err
				}
			}
		}
	}
	if cand.FinishReason != "" && cand.FinishReason != "FINISH_REASON_UNSPECIFIED" && !s.sawStop {
		if err := s.closeActiveBlock(); err != nil {
			return err
		}
		sr := mapGenAIFinishReasonToAnthropic(cand.FinishReason, s.sawToolUse)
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
		s.sawStop = true
		return writeJSONSSEEvent(s.w, "message_stop", map[string]any{
			"type": "message_stop",
		})
	}
	return nil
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
			var args any = map[string]any{}
			if len(b.Input) > 0 && !isJSONNull(b.Input) {
				if err := json.Unmarshal(b.Input, &args); err != nil {
					args = map[string]any{}
				}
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
		out["usageMetadata"] = buildGeminiUsage(msg.Usage)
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
			args := "{}"
			if len(b.Input) > 0 && !isJSONNull(b.Input) {
				args = string(b.Input)
			}
			toolCalls = append(toolCalls, map[string]any{
				"id":   b.ID,
				"type": "function",
				"function": map[string]any{
					"name":      b.Name,
					"arguments": args,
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
		out["usage"] = buildOpenAIUsage(msg.Usage)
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

func normalizeSSEErrorFrame(trimmed []byte) ([]byte, bool) {
	var top map[string]json.RawMessage
	if json.Unmarshal(trimmed, &top) != nil || top == nil {
		return nil, false
	}
	rawErr, exists := top["error"]
	if !exists || isJSONNull(rawErr) {
		return nil, false
	}
	var errType string
	if rawType := top["type"]; rawType != nil {
		_ = json.Unmarshal(rawType, &errType)
	}
	if errType == "error" {
		return trimmed, true
	}
	var errObj map[string]json.RawMessage
	errKind := "api_error"
	errMsg := "upstream stream error"
	if json.Unmarshal(rawErr, &errObj) == nil && errObj != nil {
		if rawT := errObj["type"]; rawT != nil {
			var s string
			if json.Unmarshal(rawT, &s) == nil && s != "" {
				errKind = s
			}
		} else if rawS := errObj["status"]; rawS != nil {
			var s string
			if json.Unmarshal(rawS, &s) == nil && s != "" {
				errKind = s
			}
		}
		if rawM := errObj["message"]; rawM != nil {
			var s string
			if json.Unmarshal(rawM, &s) == nil && s != "" {
				errMsg = s
			}
		}
	}
	out, _ := json.Marshal(map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    errKind,
			"message": errMsg,
		},
	})
	return out, true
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
	var inTok, outTok, cacheRead, cacheWrite int64
	if u.InputTokens != nil {
		inTok = *u.InputTokens
	}
	if u.OutputTokens != nil {
		outTok = *u.OutputTokens
	}
	if u.CacheReadInputTokens != nil {
		cacheRead = *u.CacheReadInputTokens
	}
	if u.CacheCreationInputTokens != nil {
		cacheWrite = *u.CacheCreationInputTokens
	}
	promptTotal := inTok + cacheRead + cacheWrite
	candidates := outTok
	var thoughts *int64
	if u.OutputTokensDetails != nil && u.OutputTokensDetails.ThinkingTokens != nil {
		t := *u.OutputTokensDetails.ThinkingTokens
		if t >= 0 && t <= outTok {
			thoughts = &t
			candidates = outTok - t
		}
	}
	out := map[string]any{
		"promptTokenCount":     promptTotal,
		"candidatesTokenCount": candidates,
		"totalTokenCount":      promptTotal + outTok,
	}
	if cacheRead > 0 {
		out["cachedContentTokenCount"] = cacheRead
	}
	if thoughts != nil {
		out["thoughtsTokenCount"] = *thoughts
	}
	return out
}

func buildOpenAIUsage(u *anthropicUsage) map[string]any {
	var inTok, outTok, cacheRead, cacheWrite int64
	if u.InputTokens != nil {
		inTok = *u.InputTokens
	}
	if u.OutputTokens != nil {
		outTok = *u.OutputTokens
	}
	if u.CacheReadInputTokens != nil {
		cacheRead = *u.CacheReadInputTokens
	}
	if u.CacheCreationInputTokens != nil {
		cacheWrite = *u.CacheCreationInputTokens
	}
	promptTotal := inTok + cacheRead + cacheWrite
	out := map[string]any{
		"prompt_tokens":     promptTotal,
		"completion_tokens": outTok,
		"total_tokens":      promptTotal + outTok,
		"prompt_tokens_details": map[string]any{
			"cached_tokens":      cacheRead,
			"cache_write_tokens": cacheWrite,
		},
	}
	if u.OutputTokensDetails != nil && u.OutputTokensDetails.ThinkingTokens != nil {
		out["completion_tokens_details"] = map[string]any{
			"reasoning_tokens": *u.OutputTokensDetails.ThinkingTokens,
		}
	}
	return out
}
