package a2aprotocol

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/sse"
)

const (
	MethodTasksSend          = "tasks/send"
	MethodTasksSendSubscribe = "tasks/sendSubscribe"
	MethodTasksGet           = "tasks/get"
	MethodTasksCancel        = "tasks/cancel"

	MaxRequestBytes          = 8 << 20 // 8 MiB
	MaxJSONDepth             = 64
	DefaultMaxStreamBytes    = 8 << 20 // 8 MiB
	DefaultMaxStreamEvents   = 4096
	DefaultMaxStreamDuration = 5 * time.Minute

	maxConsecutiveEmptyReads = 100
)

var (
	ErrInvalidRequest         = errors.New("invalid a2a json-rpc request")
	ErrStreamInvalid          = errors.New("invalid a2a sse stream")
	ErrStreamBytesExceeded    = errors.New("a2a sse stream exceeded max bytes")
	ErrStreamEventsExceeded   = errors.New("a2a sse stream exceeded max events")
	ErrStreamDurationExceeded = errors.New("a2a sse stream exceeded max duration")

	taskIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// ValidTaskID reports whether id matches the bounded A2A task identifier syntax
// and is not a path dot-segment.
func ValidTaskID(id string) bool {
	return id != "." && id != ".." && taskIDPattern.MatchString(id)
}

// Request represents a validated, non-batch A2A JSON-RPC 2.0 request.
type Request struct {
	JSONRPC       string          `json:"jsonrpc"`
	ID            json.RawMessage `json:"id"`
	Method        string          `json:"method"`
	TaskID        string          `json:"task_id"`
	ContextID     string          `json:"context_id,omitempty"`
	Streaming     bool            `json:"streaming"`
	Params        json.RawMessage `json:"params"`
	Body          []byte          `json:"-"`
	PayloadDigest string          `json:"-"`
}

// ParseRequest strictly validates and parses one A2A JSON-RPC 2.0 request.
// It rejects batch arrays, duplicate or escaped object keys at any depth,
// trailing JSON tokens, unknown methods, missing jsonrpc: "2.0" or id,
// missing/invalid params.id, params.id in other letter case, and oversized
// payloads (> 8 MiB).
func ParseRequest(body []byte) (Request, error) {
	if len(body) == 0 {
		return Request{}, fmt.Errorf("%w: empty request body", ErrInvalidRequest)
	}
	if len(body) > MaxRequestBytes {
		return Request{}, fmt.Errorf("%w: payload exceeds %d bytes", ErrInvalidRequest, MaxRequestBytes)
	}
	if err := validateStrictJSON(body); err != nil {
		return Request{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return Request{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	for k := range top {
		switch k {
		case "jsonrpc", "id", "method", "params":
		default:
			return Request{}, fmt.Errorf("%w: unsupported JSON-RPC field %q", ErrInvalidRequest, k)
		}
	}

	rawVer, ok := top["jsonrpc"]
	if !ok {
		return Request{}, fmt.Errorf("%w: missing jsonrpc field", ErrInvalidRequest)
	}
	var ver string
	if err := json.Unmarshal(rawVer, &ver); err != nil || ver != "2.0" {
		return Request{}, fmt.Errorf("%w: jsonrpc must be \"2.0\"", ErrInvalidRequest)
	}

	rawID, ok := top["id"]
	if !ok {
		return Request{}, fmt.Errorf("%w: missing id field", ErrInvalidRequest)
	}
	if _, err := rpcID(rawID); err != nil {
		return Request{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}

	rawMethod, ok := top["method"]
	if !ok {
		return Request{}, fmt.Errorf("%w: missing method field", ErrInvalidRequest)
	}
	var method string
	if err := json.Unmarshal(rawMethod, &method); err != nil {
		return Request{}, fmt.Errorf("%w: method must be a string", ErrInvalidRequest)
	}
	switch method {
	case MethodTasksSend, MethodTasksSendSubscribe, MethodTasksGet, MethodTasksCancel:
	default:
		return Request{}, fmt.Errorf("%w: unsupported A2A method %q", ErrInvalidRequest, method)
	}

	rawParams, ok := top["params"]
	if !ok {
		return Request{}, fmt.Errorf("%w: missing params field", ErrInvalidRequest)
	}
	trimmedParams := bytes.TrimSpace(rawParams)
	if len(trimmedParams) == 0 || trimmedParams[0] != '{' {
		return Request{}, fmt.Errorf("%w: params must be a JSON object", ErrInvalidRequest)
	}
	var params map[string]json.RawMessage
	if err := json.Unmarshal(trimmedParams, &params); err != nil {
		return Request{}, fmt.Errorf("%w: params must be a JSON object", ErrInvalidRequest)
	}
	for name := range params {
		if name != "id" && strings.EqualFold(name, "id") {
			// An agent may read this as the task ID. The JSON decoder of Go ignores letter case.
			return Request{}, fmt.Errorf("%w: unsupported member %q of params; the task ID is \"id\" in lower case", ErrInvalidRequest, name)
		}
	}
	rawTaskID, ok := params["id"]
	if !ok {
		return Request{}, fmt.Errorf("%w: missing params.id", ErrInvalidRequest)
	}
	var taskID string
	if err := json.Unmarshal(rawTaskID, &taskID); err != nil || !ValidTaskID(taskID) {
		return Request{}, fmt.Errorf("%w: invalid params.id", ErrInvalidRequest)
	}

	sum := sha256.Sum256(body)
	return Request{
		JSONRPC:       ver,
		ID:            append(json.RawMessage(nil), rawID...),
		Method:        method,
		TaskID:        taskID,
		Streaming:     method == MethodTasksSendSubscribe,
		Params:        append(json.RawMessage(nil), rawParams...),
		Body:          append([]byte(nil), body...),
		PayloadDigest: hex.EncodeToString(sum[:]),
	}, nil
}

// StreamOptions configures bounded finite SSE validation for tasks/sendSubscribe.
type StreamOptions struct {
	MaxBytes    int64
	MaxEvents   int
	MaxDuration time.Duration
	RequestID   json.RawMessage
	Now         func() time.Time
	// Messages applies the A2A 0.3 message/stream end rules: a message ends
	// the stream, and so does a task in input-required without a final flag.
	Messages bool
	// OnResult, when set, sees the result of every event that carries one, in
	// stream order, before the event is accepted. An error it returns ends the
	// validation and is returned unchanged.
	OnResult func(json.RawMessage) error
}

// ValidateTaskStream validates a bounded, finite A2A SSE stream from r without
// silent hangs, enforcing maxBytes, maxEvents, and maxDuration.
func ValidateTaskStream(r io.Reader, maxBytes int64, maxEvents int, maxDuration time.Duration) error {
	return ValidateTaskStreamContext(context.Background(), r, StreamOptions{
		MaxBytes:    maxBytes,
		MaxEvents:   maxEvents,
		MaxDuration: maxDuration,
	})
}

// ValidateTaskStreamContext is ValidateTaskStream with context cancellation,
// optional RPC ID matching, and an optional clock for deterministic tests.
func ValidateTaskStreamContext(ctx context.Context, r io.Reader, opts StreamOptions) error {
	if r == nil {
		return fmt.Errorf("%w: nil stream reader", ErrStreamInvalid)
	}
	if opts.MaxBytes <= 0 || opts.MaxEvents <= 0 || opts.MaxDuration <= 0 {
		return fmt.Errorf("%w: stream bounds must all be positive", ErrStreamInvalid)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var wantID string
	if len(opts.RequestID) > 0 {
		id, err := rpcID(opts.RequestID)
		if err != nil {
			return fmt.Errorf("%w: invalid expected request id: %v", ErrStreamInvalid, err)
		}
		wantID = id
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	start := nowFn()

	streamCtx, cancel := context.WithTimeout(ctx, opts.MaxDuration)
	defer cancel()

	if deadliner, ok := r.(interface{ SetReadDeadline(time.Time) error }); ok {
		_ = deadliner.SetReadDeadline(time.Now().Add(opts.MaxDuration))
	}

	chunks := startSSEChunkReader(streamCtx, r, opts.MaxBytes)

	var (
		totalBytes int64
		eventCount int
		seenID     string
		terminal   bool
	)
	// The total byte budget bounds every line and event too.
	bound := int(min(opts.MaxBytes, int64(math.MaxInt32)))
	decoder := sse.NewDecoder(sse.Options{MaxLineBytes: bound, MaxEventBytes: bound, Field: checkA2ASSEField}, func(ev sse.Event) error {
		return validateA2ASSEEvent(ev, wantID, &seenID, &terminal, &eventCount, opts.MaxEvents, opts.Messages, opts.OnResult)
	})

	for {
		if nowFn().Sub(start) > opts.MaxDuration {
			return ErrStreamDurationExceeded
		}
		select {
		case <-streamCtx.Done():
			if errors.Is(streamCtx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("%w: %v", ErrStreamDurationExceeded, streamCtx.Err())
			}
			return streamCtx.Err()
		default:
		}

		select {
		case <-streamCtx.Done():
			if errors.Is(streamCtx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("%w: %v", ErrStreamDurationExceeded, streamCtx.Err())
			}
			return streamCtx.Err()
		case rc := <-chunks:
			if nowFn().Sub(start) > opts.MaxDuration {
				return ErrStreamDurationExceeded
			}
			if len(rc.data) > 0 {
				totalBytes += int64(len(rc.data))
				if totalBytes > opts.MaxBytes {
					return fmt.Errorf("%w: read %d bytes (limit %d)", ErrStreamBytesExceeded, totalBytes, opts.MaxBytes)
				}
				if err := decoder.Feed(rc.data); err != nil {
					return err
				}
			}
			if rc.err != nil {
				if !errors.Is(rc.err, io.EOF) {
					return rc.err
				}
				if err := decoder.Close(); errors.Is(err, sse.ErrIncomplete) {
					return fmt.Errorf("%w: incomplete SSE frame", ErrStreamInvalid)
				} else if err != nil {
					return err
				}
				if eventCount == 0 || !terminal {
					return fmt.Errorf("%w: SSE stream ended without a terminal event", ErrStreamInvalid)
				}
				return nil
			}
		}
	}
}

type sseReadChunk struct {
	data []byte
	err  error
}

func startSSEChunkReader(ctx context.Context, r io.Reader, maxBytes int64) <-chan sseReadChunk {
	chunks := make(chan sseReadChunk, 1)
	go func() {
		bufSize := int64(32 * 1024)
		if maxBytes+1 < bufSize {
			bufSize = maxBytes + 1
		}
		buf := make([]byte, bufSize)
		emptyReads := 0
		for {
			n, err := r.Read(buf)
			if n == 0 && err == nil {
				emptyReads++
				if emptyReads > maxConsecutiveEmptyReads {
					err = fmt.Errorf("%w: reader made no progress", ErrStreamInvalid)
				} else {
					continue
				}
			} else {
				emptyReads = 0
			}
			var copied []byte
			if n > 0 {
				copied = append([]byte(nil), buf[:n]...)
			}
			select {
			case chunks <- sseReadChunk{data: copied, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return chunks
}

// checkA2ASSEField refuses fields an A2A stream does not use.
func checkA2ASSEField(name, value []byte) error {
	switch string(name) {
	case "data", "event":
	case "id":
		if bytes.IndexByte(value, 0) >= 0 {
			return fmt.Errorf("%w: invalid SSE id field", ErrStreamInvalid)
		}
	case "retry":
		if bytes.IndexByte(value, 0) >= 0 {
			return fmt.Errorf("%w: invalid SSE retry field", ErrStreamInvalid)
		}
	default:
		return fmt.Errorf("%w: unsupported SSE field %q", ErrStreamInvalid, string(name))
	}
	return nil
}

// validateA2ASSEEvent checks one dispatched event. An event with empty data
// is not counted.
func validateA2ASSEEvent(ev sse.Event, wantID string, seenID *string, terminal *bool, eventCount *int, maxEvents int, messages bool, onResult func(json.RawMessage) error) error {
	if len(ev.Data) == 0 {
		return nil
	}
	*eventCount++
	if *eventCount > maxEvents {
		return fmt.Errorf("%w: received %d events (limit %d)", ErrStreamEventsExceeded, *eventCount, maxEvents)
	}
	if *terminal {
		return fmt.Errorf("%w: event received after terminal response", ErrStreamInvalid)
	}
	if ev.Type != "" && ev.Type != "message" {
		return fmt.Errorf("%w: unsupported SSE event type %q", ErrStreamInvalid, ev.Type)
	}
	isTerminal, err := validateA2ASSEData(ev.Data, wantID, seenID, messages, onResult)
	if err != nil {
		return err
	}
	if isTerminal {
		*terminal = true
	}
	return nil
}

func validateA2ASSEData(data []byte, wantID string, seenID *string, messages bool, onResult func(json.RawMessage) error) (bool, error) {
	msg, err := validateA2ASSEEnvelope(data, wantID, seenID)
	if err != nil {
		return false, err
	}
	rawResult, hasResult := msg["result"]
	rawError, hasError := msg["error"]
	if hasResult == hasError {
		return false, fmt.Errorf("%w: response must contain exactly one of result or error", ErrStreamInvalid)
	}
	if hasError {
		return true, validateA2ASSEError(rawError)
	}
	if onResult != nil {
		if err := onResult(rawResult); err != nil {
			return false, err
		}
	}
	return a2aSSEResultIsTerminal(rawResult, messages)
}

// validateA2ASSEEnvelope checks the JSON-RPC members, version and id of one
// stream event and records the id the stream is bound to.
func validateA2ASSEEnvelope(data []byte, wantID string, seenID *string) (map[string]json.RawMessage, error) {
	if err := validateStrictJSON(data); err != nil {
		return nil, fmt.Errorf("%w: invalid JSON payload: %v", ErrStreamInvalid, err)
	}
	var msg map[string]json.RawMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return nil, fmt.Errorf("%w: invalid JSON object", ErrStreamInvalid)
	}
	for k := range msg {
		switch k {
		case "jsonrpc", "id", "result", "error":
		default:
			return nil, fmt.Errorf("%w: unexpected JSON-RPC response member %q", ErrStreamInvalid, k)
		}
	}
	rawVer, ok := msg["jsonrpc"]
	if !ok {
		return nil, fmt.Errorf("%w: missing jsonrpc field", ErrStreamInvalid)
	}
	var ver string
	if json.Unmarshal(rawVer, &ver) != nil || ver != "2.0" {
		return nil, fmt.Errorf("%w: jsonrpc must be \"2.0\"", ErrStreamInvalid)
	}
	rawID, ok := msg["id"]
	if !ok {
		return nil, fmt.Errorf("%w: missing JSON-RPC id", ErrStreamInvalid)
	}
	gotID, err := rpcID(rawID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStreamInvalid, err)
	}
	if wantID != "" && gotID != wantID {
		return nil, fmt.Errorf("%w: response id mismatch", ErrStreamInvalid)
	}
	if *seenID != "" && gotID != *seenID {
		return nil, fmt.Errorf("%w: inconsistent response id within stream", ErrStreamInvalid)
	}
	*seenID = gotID
	return msg, nil
}

// validateA2ASSEError checks that a JSON-RPC error carries a code and message.
func validateA2ASSEError(rawError json.RawMessage) error {
	trimmedErr := bytes.TrimSpace(rawError)
	if len(trimmedErr) == 0 || trimmedErr[0] != '{' {
		return fmt.Errorf("%w: JSON-RPC error must be an object", ErrStreamInvalid)
	}
	var errObj map[string]json.RawMessage
	if json.Unmarshal(trimmedErr, &errObj) != nil {
		return fmt.Errorf("%w: invalid JSON-RPC error", ErrStreamInvalid)
	}
	rawCode, hasCode := errObj["code"]
	rawMsg, hasMsg := errObj["message"]
	if !hasCode || !hasMsg {
		return fmt.Errorf("%w: JSON-RPC error requires code and message", ErrStreamInvalid)
	}
	var codeVal int64
	var msgVal string
	if json.Unmarshal(rawCode, &codeVal) != nil || json.Unmarshal(rawMsg, &msgVal) != nil {
		return fmt.Errorf("%w: invalid JSON-RPC error code or message", ErrStreamInvalid)
	}
	return nil
}

// a2aSSEResultIsTerminal reports whether a result ends the stream: a true final
// flag ends it, and without a final flag a terminal task state does. With
// messages set, an A2A 0.3 message ends it too, and so does input-required on
// an A2A 0.3 task without a final flag.
func a2aSSEResultIsTerminal(rawResult json.RawMessage, messages bool) (bool, error) {
	trimmedResult := bytes.TrimSpace(rawResult)
	if len(trimmedResult) == 0 || trimmedResult[0] != '{' {
		return false, fmt.Errorf("%w: result must be a JSON object", ErrStreamInvalid)
	}
	var resMap map[string]json.RawMessage
	if json.Unmarshal(trimmedResult, &resMap) != nil {
		return false, fmt.Errorf("%w: invalid result object", ErrStreamInvalid)
	}

	var explicitFinal *bool
	if rawFinal, ok := resMap["final"]; ok {
		var f bool
		if err := json.Unmarshal(rawFinal, &f); err != nil {
			return false, fmt.Errorf("%w: result.final must be a boolean", ErrStreamInvalid)
		}
		explicitFinal = &f
		if f {
			return true, nil
		}
	}

	// A result without a readable kind is judged by final and state alone.
	var kind string
	if !messages || json.Unmarshal(resMap["kind"], &kind) != nil {
		kind = ""
	}
	if kind == "message" {
		return true, nil
	}

	rawStatus, ok := resMap["status"]
	if !ok {
		return false, nil
	}
	trimmedStatus := bytes.TrimSpace(rawStatus)
	if len(trimmedStatus) == 0 || trimmedStatus[0] != '{' {
		return false, fmt.Errorf("%w: result.status must be an object", ErrStreamInvalid)
	}
	var statusMap map[string]json.RawMessage
	if json.Unmarshal(trimmedStatus, &statusMap) != nil {
		return false, fmt.Errorf("%w: invalid result.status object", ErrStreamInvalid)
	}
	rawState, ok := statusMap["state"]
	if !ok {
		return false, nil
	}
	var state string
	if json.Unmarshal(rawState, &state) != nil {
		return false, fmt.Errorf("%w: result.status.state must be a string", ErrStreamInvalid)
	}
	if explicitFinal == nil {
		switch state {
		case "completed", "failed", "canceled", "rejected":
			return true, nil
		case "input-required":
			return kind == "task", nil
		}
	}
	return false, nil
}

// CanonicalRPCID returns the typed canonical JSON-RPC correlation ID or an error.
func CanonicalRPCID(raw json.RawMessage) (string, error) { return rpcID(raw) }

func rpcID(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > 4096 {
		return "", fmt.Errorf("bounded non-null RPC id is required")
	}
	var id any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&id); err != nil {
		return "", fmt.Errorf("invalid RPC id")
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", fmt.Errorf("invalid RPC id")
	}
	switch v := id.(type) {
	case string:
		if v == "" || len(v) > 1024 {
			return "", fmt.Errorf("string RPC id must be 1..1024 bytes")
		}
		return "string:" + v, nil
	case json.Number:
		n, err := strconv.ParseInt(string(v), 10, 64)
		if err != nil {
			return "", fmt.Errorf("numeric RPC id must be an int64")
		}
		return "number:" + strconv.FormatInt(n, 10), nil
	default:
		return "", fmt.Errorf("string or integer RPC id is required")
	}
}

// ValidateStrictJSON validates strict RFC 8259 JSON with bounded depth and no
// duplicate or escaped object keys.
func ValidateStrictJSON(body []byte) error { return validateStrictJSON(body) }

// validateStrictJSON validates RFC 8259 JSON with:
// - top-level JSON object required (rejects batch arrays and scalars)
// - no trailing tokens
// - max nesting depth <= MaxJSONDepth
// - no duplicate object keys at any depth
// - no backslash/unicode escape sequences in any object key at any depth
func validateStrictJSON(body []byte) error {
	if !utf8.Valid(body) {
		return fmt.Errorf("invalid UTF-8")
	}
	p := &strictJSONScanner{data: body}
	p.skipWS()
	if p.pos >= len(p.data) || p.data[p.pos] != '{' {
		return fmt.Errorf("single JSON object required")
	}
	if err := p.parseObject(1); err != nil {
		return err
	}
	p.skipWS()
	if p.pos != len(p.data) {
		return fmt.Errorf("trailing JSON data")
	}
	return nil
}

type strictJSONScanner struct {
	data []byte
	pos  int
}

func (p *strictJSONScanner) skipWS() {
	for p.pos < len(p.data) {
		switch p.data[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

func (p *strictJSONScanner) parseValue(depth int) error {
	p.skipWS()
	if p.pos >= len(p.data) {
		return fmt.Errorf("unexpected end of JSON")
	}
	switch p.data[p.pos] {
	case '{':
		return p.parseObject(depth)
	case '[':
		return p.parseArray(depth)
	case '"':
		return p.parseValueString()
	case 't':
		return p.expectLiteral("true")
	case 'f':
		return p.expectLiteral("false")
	case 'n':
		return p.expectLiteral("null")
	default:
		return p.parseNumber()
	}
}

func (p *strictJSONScanner) parseObject(depth int) error {
	if depth > MaxJSONDepth {
		return fmt.Errorf("JSON nesting exceeds depth %d", MaxJSONDepth)
	}
	if p.pos >= len(p.data) || p.data[p.pos] != '{' {
		return fmt.Errorf("expected '{'")
	}
	p.pos++
	p.skipWS()
	if p.pos < len(p.data) && p.data[p.pos] == '}' {
		p.pos++
		return nil
	}
	seen := make(map[string]struct{})
	for {
		p.skipWS()
		key, err := p.parseKeyString()
		if err != nil {
			return err
		}
		if _, dup := seen[key]; dup {
			return fmt.Errorf("duplicate JSON key %q", key)
		}
		seen[key] = struct{}{}
		p.skipWS()
		if p.pos >= len(p.data) || p.data[p.pos] != ':' {
			return fmt.Errorf("expected ':' after object key")
		}
		p.pos++
		if err := p.parseValue(depth + 1); err != nil {
			return err
		}
		p.skipWS()
		if p.pos >= len(p.data) {
			return fmt.Errorf("unterminated JSON object")
		}
		switch p.data[p.pos] {
		case ',':
			p.pos++
		case '}':
			p.pos++
			return nil
		default:
			return fmt.Errorf("expected ',' or '}' in JSON object")
		}
	}
}

func (p *strictJSONScanner) parseArray(depth int) error {
	if depth > MaxJSONDepth {
		return fmt.Errorf("JSON nesting exceeds depth %d", MaxJSONDepth)
	}
	if p.pos >= len(p.data) || p.data[p.pos] != '[' {
		return fmt.Errorf("expected '['")
	}
	p.pos++
	p.skipWS()
	if p.pos < len(p.data) && p.data[p.pos] == ']' {
		p.pos++
		return nil
	}
	for {
		if err := p.parseValue(depth + 1); err != nil {
			return err
		}
		p.skipWS()
		if p.pos >= len(p.data) {
			return fmt.Errorf("unterminated JSON array")
		}
		switch p.data[p.pos] {
		case ',':
			p.pos++
		case ']':
			p.pos++
			return nil
		default:
			return fmt.Errorf("expected ',' or ']' in JSON array")
		}
	}
}

func (p *strictJSONScanner) parseKeyString() (string, error) {
	if p.pos >= len(p.data) || p.data[p.pos] != '"' {
		return "", fmt.Errorf("expected JSON string key")
	}
	p.pos++
	start := p.pos
	for p.pos < len(p.data) {
		b := p.data[p.pos]
		if b == '\\' {
			return "", fmt.Errorf("escaped JSON object keys are not allowed")
		}
		if b < 0x20 {
			return "", fmt.Errorf("control character in JSON key")
		}
		if b == '"' {
			key := string(p.data[start:p.pos])
			p.pos++
			return key, nil
		}
		p.pos++
	}
	return "", fmt.Errorf("unterminated JSON key string")
}

func (p *strictJSONScanner) parseValueString() error {
	if p.pos >= len(p.data) || p.data[p.pos] != '"' {
		return fmt.Errorf("expected JSON string")
	}
	p.pos++
	for p.pos < len(p.data) {
		b := p.data[p.pos]
		if b == '"' {
			p.pos++
			return nil
		}
		if b < 0x20 {
			return fmt.Errorf("unescaped control character in JSON string")
		}
		if b == '\\' {
			p.pos++
			if p.pos >= len(p.data) {
				return fmt.Errorf("unterminated escape in JSON string")
			}
			esc := p.data[p.pos]
			p.pos++
			switch esc {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				u1, err := p.parseHex4()
				if err != nil {
					return err
				}
				if u1 >= 0xD800 && u1 <= 0xDBFF {
					if p.pos+6 > len(p.data) || p.data[p.pos] != '\\' || p.data[p.pos+1] != 'u' {
						return fmt.Errorf("unpaired high surrogate in JSON string")
					}
					p.pos += 2
					u2, err := p.parseHex4()
					if err != nil {
						return err
					}
					if u2 < 0xDC00 || u2 > 0xDFFF {
						return fmt.Errorf("invalid low surrogate in JSON string")
					}
				} else if u1 >= 0xDC00 && u1 <= 0xDFFF {
					return fmt.Errorf("unpaired low surrogate in JSON string")
				}
			default:
				return fmt.Errorf("invalid escape sequence in JSON string")
			}
			continue
		}
		p.pos++
	}
	return fmt.Errorf("unterminated JSON string")
}

func (p *strictJSONScanner) parseHex4() (uint16, error) {
	if p.pos+4 > len(p.data) {
		return 0, fmt.Errorf("truncated unicode escape")
	}
	var v uint16
	for i := 0; i < 4; i++ {
		c := p.data[p.pos+i]
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint16(c - '0')
		case c >= 'a' && c <= 'f':
			v |= uint16(c - 'a' + 10)
		case c >= 'A' && c <= 'F':
			v |= uint16(c - 'A' + 10)
		default:
			return 0, fmt.Errorf("invalid hex digit in unicode escape")
		}
	}
	p.pos += 4
	return v, nil
}

func (p *strictJSONScanner) expectLiteral(lit string) error {
	if p.pos+len(lit) > len(p.data) || string(p.data[p.pos:p.pos+len(lit)]) != lit {
		return fmt.Errorf("invalid JSON literal")
	}
	p.pos += len(lit)
	return nil
}

func (p *strictJSONScanner) parseNumber() error {
	start := p.pos
	if p.pos < len(p.data) && p.data[p.pos] == '-' {
		p.pos++
	}
	if p.pos >= len(p.data) {
		return fmt.Errorf("invalid JSON number")
	}
	if p.data[p.pos] == '0' {
		p.pos++
		if p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			return fmt.Errorf("leading zero in JSON number")
		}
	} else if p.data[p.pos] >= '1' && p.data[p.pos] <= '9' {
		for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			p.pos++
		}
	} else {
		return fmt.Errorf("invalid JSON token")
	}
	if p.pos < len(p.data) && p.data[p.pos] == '.' {
		p.pos++
		if p.pos >= len(p.data) || p.data[p.pos] < '0' || p.data[p.pos] > '9' {
			return fmt.Errorf("invalid JSON fraction")
		}
		for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			p.pos++
		}
	}
	if p.pos < len(p.data) && (p.data[p.pos] == 'e' || p.data[p.pos] == 'E') {
		p.pos++
		if p.pos < len(p.data) && (p.data[p.pos] == '+' || p.data[p.pos] == '-') {
			p.pos++
		}
		if p.pos >= len(p.data) || p.data[p.pos] < '0' || p.data[p.pos] > '9' {
			return fmt.Errorf("invalid JSON exponent")
		}
		for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			p.pos++
		}
	}
	if p.pos == start {
		return fmt.Errorf("invalid JSON token")
	}
	return nil
}
