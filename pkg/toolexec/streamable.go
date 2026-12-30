package toolexec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/sse"
)

// errServerRequest reports a stream that carries a request from the server.
var errServerRequest = errors.New("tool server sent a request")

// checkSSEField refuses SSE fields that MCP streams do not use.
func checkSSEField(name, value []byte) error {
	switch string(name) {
	case "data", "event":
	case "id":
		if bytes.IndexByte(value, 0) >= 0 {
			return fmt.Errorf("invalid SSE identifier")
		}
	case "retry": // A reconnect hint never authorizes replay.
	default:
		return fmt.Errorf("unsupported SSE field")
	}
	return nil
}

// validateStreamResponse accepts a bounded, finite SSE response for one tools/call.
// It does not resume disconnected streams or accept server-initiated RPCs. The
// complete native bytes are released only after the terminal call is acknowledged.
func validateStreamResponse(body []byte, wanted json.RawMessage) error {
	_, err := streamTerminal(body, wanted)
	return err
}

// streamTerminal validates a finite SSE response and returns its terminal
// JSON-RPC response message. Framing is the shared WHATWG decoder, so the
// stream is validated exactly as a conforming client will read it (a lone CR
// ends a line). The body is already bounded by the response limit.
func streamTerminal(body []byte, wanted json.RawMessage) ([]byte, error) {
	if len(body) == 0 {
		return nil, fmt.Errorf("missing tool stream")
	}
	var final []byte
	terminal := false
	decoder := sse.NewDecoder(sse.Options{
		MaxLineBytes:  len(body),
		MaxEventBytes: len(body),
		Field:         checkSSEField,
	}, func(ev sse.Event) error {
		data := ev.Data
		if len(data) == 0 {
			return nil
		}
		if terminal {
			return fmt.Errorf("native data after terminal tool response")
		}
		if ev.Type != "" && ev.Type != "message" {
			return fmt.Errorf("unsupported MCP SSE event")
		}
		if validateJSON(data) != nil {
			return fmt.Errorf("invalid MCP SSE JSON")
		}
		var message map[string]json.RawMessage
		if json.Unmarshal(data, &message) != nil {
			return fmt.Errorf("invalid MCP SSE object")
		}
		_, hasID := message["id"]
		if _, hasMethod := message["method"]; hasID && hasMethod {
			return errServerRequest
		}
		if hasID {
			if ValidateResponse(data, wanted) != nil {
				return fmt.Errorf("tool SSE response does not match call")
			}
			terminal = true
			final = append([]byte(nil), data...)
			return nil
		}
		var version, method string
		_ = json.Unmarshal(message["jsonrpc"], &version)
		_ = json.Unmarshal(message["method"], &method)
		if version != "2.0" || (method != "notifications/progress" && method != "notifications/message") || !strings.HasPrefix(method, "notifications/") {
			return fmt.Errorf("unsupported server notification")
		}
		for key := range message {
			if key != "jsonrpc" && key != "method" && key != "params" {
				return fmt.Errorf("invalid server notification")
			}
		}
		return nil
	})
	err := decoder.Feed(body)
	if err == nil {
		err = decoder.Close()
	}
	if errors.Is(err, sse.ErrIncomplete) {
		return nil, fmt.Errorf("incomplete SSE frame")
	}
	if err != nil {
		return nil, err
	}
	if !terminal {
		return nil, fmt.Errorf("tool SSE stream has no terminal response")
	}
	return final, nil
}

// StreamResponse extracts the validated terminal response of a bounded MCP
// event stream. Callers must cap the body before reading it.
func StreamResponse(body []byte, id json.RawMessage) ([]byte, error) {
	return streamTerminal(body, id)
}
