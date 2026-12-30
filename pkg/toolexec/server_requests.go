package toolexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/sse"
)

// maxServerRequests bounds the requests one tool stream may send.
const maxServerRequests = 8

// maxServerRequestBytes bounds the params of one server request.
const maxServerRequestBytes = 256 << 10

// errReplyRefused deliberately wraps no transport error. A broken reply does not
// mean that the tool server ended the call, which may still run there.
var errReplyRefused = errors.New("tool server did not accept the reply to its request")

// SamplingError is the JSON-RPC error returned to a tool server whose sampling
// request is refused. Message must never carry a secret or a refusal body.
type SamplingError struct {
	Code    int
	Message string
}

// serverRequest is one JSON-RPC request a tool server sent on a call's stream.
type serverRequest struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
}

// relayServerRequests reads a tool call's SSE stream of at most limit bytes. It
// hands each server request to answer as soon as its event is complete, so the
// server can wait for the reply before it ends the stream. It returns the other
// events re-encoded, for validateStreamResponse to judge.
func relayServerRequests(body io.Reader, limit int64, answer func(serverRequest) error) ([]byte, error) {
	relay := &requestRelay{answer: answer, seen: map[string]bool{}}
	decoder := sse.NewDecoder(sse.Options{
		MaxLineBytes:  int(limit),
		MaxEventBytes: int(limit),
		Field:         checkSSEField,
	}, relay.event)
	buffer := make([]byte, 4<<10)
	var read int64
	for {
		n, err := body.Read(buffer)
		if read += int64(n); read > limit {
			return nil, fmt.Errorf("tool SSE stream exceeds the response limit")
		}
		if n > 0 {
			if feedErr := decoder.Feed(buffer[:n]); feedErr != nil {
				return nil, feedErr
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if err := decoder.Close(); err != nil {
		if errors.Is(err, sse.ErrIncomplete) {
			return nil, fmt.Errorf("incomplete SSE frame")
		}
		return nil, err
	}
	return relay.output, nil
}

// requestRelay separates server requests from the rest of one tool stream.
type requestRelay struct {
	answer   func(serverRequest) error
	seen     map[string]bool
	output   []byte
	lastID   string
	terminal bool
}

func (r *requestRelay) event(ev sse.Event) error {
	if len(ev.Data) == 0 {
		return nil
	}
	var message map[string]json.RawMessage
	if validateJSON(ev.Data) == nil && json.Unmarshal(ev.Data, &message) == nil {
		var method string
		rawMethod, hasMethod := message["method"]
		_, hasID := message["id"]
		if hasID && hasMethod && json.Unmarshal(rawMethod, &method) == nil && method != "" {
			return r.request(ev.Type, method, message)
		}
		if hasID && !hasMethod {
			r.terminal = true
		}
	}
	// A client keeps the last event ID until another one arrives, so write it
	// only when it changes. Repeating it would let one long ID multiply the
	// output far past the stream's limit.
	if ev.ID == r.lastID {
		ev.ID = ""
	} else {
		r.lastID = ev.ID
	}
	var err error
	r.output, err = sse.AppendEvent(r.output, ev)
	return err
}

func (r *requestRelay) request(eventType, method string, message map[string]json.RawMessage) error {
	if r.terminal {
		return fmt.Errorf("server request after terminal tool response")
	}
	if eventType != "" && eventType != "message" {
		return fmt.Errorf("unsupported MCP SSE event")
	}
	var version string
	if json.Unmarshal(message["jsonrpc"], &version) != nil || version != "2.0" {
		return fmt.Errorf("invalid server request")
	}
	for key := range message {
		if key != "jsonrpc" && key != "id" && key != "method" && key != "params" {
			return fmt.Errorf("invalid server request")
		}
	}
	id, err := CanonicalRPCID(message["id"])
	if err != nil {
		return fmt.Errorf("invalid server request: %w", err)
	}
	if r.seen[id] {
		return fmt.Errorf("repeated server request ID")
	}
	if len(r.seen) >= maxServerRequests {
		return fmt.Errorf("too many server requests")
	}
	r.seen[id] = true
	return r.answer(serverRequest{ID: message["id"], Method: method, Params: message["params"]})
}

// readToolResponse reads the answer of a tools/call. With Sampling set, it
// answers the requests a successful SSE stream carries while the stream is
// still open and returns the other events. Otherwise it returns the body as it
// is, one byte past the limit at most.
func (g *Gateway) readToolResponse(ctx context.Context, response *http.Response, sessionID string) ([]byte, error) {
	media, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if g.options.Sampling == nil || err != nil || media != "text/event-stream" ||
		response.StatusCode < 200 || response.StatusCode > 299 || !g.upstreamSessionAllowed(sessionID, response.Header) {
		return io.ReadAll(io.LimitReader(response.Body, g.options.MaxResponseBytes+1))
	}
	return relayServerRequests(response.Body, g.options.MaxResponseBytes, func(request serverRequest) error {
		return g.answerServerRequest(ctx, sessionID, request)
	})
}

type serverReplyError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type serverReply struct {
	Version string            `json:"jsonrpc"`
	ID      json.RawMessage   `json:"id"`
	Result  json.RawMessage   `json:"result,omitempty"`
	Error   *serverReplyError `json:"error,omitempty"`
}

// answerServerRequest answers one request of the tool server on the call's own
// session. An error ends the call.
func (g *Gateway) answerServerRequest(ctx context.Context, sessionID string, request serverRequest) error {
	err := g.replyToServer(ctx, sessionID, request)
	if err == nil || ctx.Err() != context.DeadlineExceeded {
		return err
	}
	// The call ran out of time, whichever step noticed it. Replies are sent only
	// inside a successful stream, so the server is still working on its body.
	return &execution.UpstreamError{Phase: execution.PhaseBody, Status: http.StatusOK, TimedOut: true, CallLimit: true,
		Elapsed: g.options.MaxDuration, Err: context.DeadlineExceeded}
}

func (g *Gateway) replyToServer(ctx context.Context, sessionID string, request serverRequest) error {
	if g.options.BeforeDispatch != nil {
		if err := g.options.BeforeDispatch(ctx); err != nil {
			return err
		}
	}
	reply := serverReply{Version: "2.0", ID: request.ID}
	switch {
	case len(request.Params) > maxServerRequestBytes:
		reply.Error = &serverReplyError{Code: -32600, Message: "request too large"}
	case request.Method == "sampling/createMessage":
		result, refusal := g.options.Sampling(ctx, request.Params)
		switch {
		case refusal != nil:
			reply.Error = &serverReplyError{Code: refusal.Code, Message: refusal.Message}
		case len(result) == 0:
			reply.Error = &serverReplyError{Code: -32603, Message: "sampling returned no result"}
		default:
			reply.Result = result
		}
	case request.Method == "ping":
		reply.Result = json.RawMessage(`{}`)
	default:
		reply.Error = &serverReplyError{Code: -32601, Message: "method not supported"}
	}
	body, err := json.Marshal(reply)
	if err != nil {
		return errors.New("reply to the tool server could not be encoded")
	}
	return g.sendServerReply(ctx, sessionID, body)
}

func (g *Gateway) sendServerReply(ctx context.Context, sessionID string, body []byte) error {
	credential, response, failure := g.sendWithSession(ctx, http.MethodPost, body, false, sessionID)
	if failure != nil {
		// A time limit stays a time limit to the caller.
		var upstream *execution.UpstreamError
		if errors.As(failure.err, &upstream) && upstream.TimedOut {
			return upstream
		}
		return errReplyRefused
	}
	defer func() { _ = response.Body.Close() }()
	g.unauthorized(ctx, response, credential)
	if response.StatusCode != http.StatusAccepted || !sameIsolatedSession(response.Header, sessionID) {
		return errReplyRefused
	}
	if data, err := io.ReadAll(io.LimitReader(response.Body, 1)); err != nil || len(data) != 0 {
		return errReplyRefused
	}
	return nil
}
