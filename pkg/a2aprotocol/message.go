package a2aprotocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The A2A 0.3 methods that carry a message.
const (
	MethodMessageSend   = "message/send"
	MethodMessageStream = "message/stream"

	maxMessageIDBytes = 256
)

// The members accepted in a message/* request, in their exact spelling. Any
// other member is refused: an agent whose JSON decoder ignores letter case may
// read "TaskId" or "task_id" as the task ID the caller was not checked for.
var (
	messageParamsMembers = []string{"message", "configuration", "metadata"}
	messageMembers       = []string{"kind", "role", "parts", "messageId", "taskId", "contextId", "metadata", "extensions"}
	// pushNotificationConfig is left out: the agent would call a URL the
	// caller chose, outside policy and the usage ledger.
	messageConfigurationMembers = []string{"acceptedOutputModes", "blocking", "historyLength"}
)

// ErrInvalidResponse marks an agent's answer that cannot be read well enough to
// know which task and context IDs it hands to the caller.
var ErrInvalidResponse = errors.New("invalid a2a json-rpc response")

// Refs are the task and context IDs an answer names.
type Refs struct{ TaskIDs, ContextIDs []string }

// The result members that are read here, in their exact spelling. Another
// spelling is refused: a client whose JSON decoder ignores letter case may read
// it as an ID that nobody bound to the caller.
var resultMembers = []string{"kind", "id", "taskId", "contextId"}

// IsMessage reports whether the request is message/send or message/stream.
func (r Request) IsMessage() bool {
	return r.Method == MethodMessageSend || r.Method == MethodMessageStream
}

// ParseGatewayRequest parses what an access point accepts: the A2A 0.3
// methods message/send and message/stream, and everything ParseRequest does.
// A message with no taskId or contextId leaves that field empty.
func ParseGatewayRequest(body []byte) (Request, error) {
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
	// A missing or non-string method stays "" and ParseRequest refuses it.
	var method string
	if json.Unmarshal(top["method"], &method) != nil {
		method = ""
	}
	switch method {
	case MethodMessageSend, MethodMessageStream:
		return parseMessageRequest(body, top, method)
	case "SendMessage", "SendStreamingMessage", "GetTask", "CancelTask", "ListTasks", "SubscribeToTask":
		return Request{}, fmt.Errorf("%w: A2A 1.0 method %q is not supported; use A2A 0.3 (message/send, message/stream, tasks/get, tasks/cancel)", ErrInvalidRequest, method)
	default:
		return ParseRequest(body)
	}
}

func parseMessageRequest(body []byte, top map[string]json.RawMessage, method string) (Request, error) {
	rawID, err := checkMessageEnvelope(top)
	if err != nil {
		return Request{}, err
	}
	params, err := objectWithMembers(top["params"], "params", messageParamsMembers)
	if err != nil {
		return Request{}, err
	}
	taskID, contextID, err := parseMessage(params["message"])
	if err != nil {
		return Request{}, err
	}
	if raw, ok := params["configuration"]; ok {
		if _, err := objectWithMembers(raw, "params.configuration", messageConfigurationMembers); err != nil {
			return Request{}, err
		}
	}
	sum := sha256.Sum256(body)
	return Request{
		JSONRPC:       "2.0",
		ID:            append(json.RawMessage(nil), rawID...),
		Method:        method,
		TaskID:        taskID,
		ContextID:     contextID,
		Streaming:     method == MethodMessageStream,
		Params:        append(json.RawMessage(nil), top["params"]...),
		Body:          append([]byte(nil), body...),
		PayloadDigest: hex.EncodeToString(sum[:]),
	}, nil
}

// checkMessageEnvelope checks the JSON-RPC members, version and id, and
// returns the id.
func checkMessageEnvelope(top map[string]json.RawMessage) (json.RawMessage, error) {
	for k := range top {
		switch k {
		case "jsonrpc", "id", "method", "params":
		default:
			return nil, fmt.Errorf("%w: unsupported JSON-RPC field %q", ErrInvalidRequest, k)
		}
	}
	var ver string
	if json.Unmarshal(top["jsonrpc"], &ver) != nil || ver != "2.0" {
		return nil, fmt.Errorf("%w: jsonrpc must be \"2.0\"", ErrInvalidRequest)
	}
	rawID, ok := top["id"]
	if !ok {
		return nil, fmt.Errorf("%w: missing id field", ErrInvalidRequest)
	}
	if _, err := rpcID(rawID); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	return rawID, nil
}

// objectWithMembers decodes raw as a JSON object that has no member outside allowed.
func objectWithMembers(raw json.RawMessage, name string, allowed []string) (map[string]json.RawMessage, error) {
	if !isJSONObject(raw) {
		return nil, fmt.Errorf("%w: %s must be a JSON object", ErrInvalidRequest, name)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("%w: %s must be a JSON object", ErrInvalidRequest, name)
	}
	for k := range obj {
		if !slices.Contains(allowed, k) {
			return nil, fmt.Errorf("%w: unsupported member %q of %s", ErrInvalidRequest, k, name)
		}
	}
	return obj, nil
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '{'
}

// parseMessage checks params.message and returns its task and context IDs,
// each empty when the member is absent.
func parseMessage(raw json.RawMessage) (taskID, contextID string, err error) {
	msg, err := objectWithMembers(raw, "params.message", messageMembers)
	if err != nil {
		return "", "", err
	}
	if rawKind, ok := msg["kind"]; ok {
		var kind string
		if json.Unmarshal(rawKind, &kind) != nil || kind != "message" {
			return "", "", fmt.Errorf("%w: message.kind must be \"message\"", ErrInvalidRequest)
		}
	}
	var role string
	if json.Unmarshal(msg["role"], &role) != nil || role != "user" {
		return "", "", fmt.Errorf("%w: message.role must be \"user\"", ErrInvalidRequest)
	}
	var messageID string
	if json.Unmarshal(msg["messageId"], &messageID) != nil || messageID == "" || len(messageID) > maxMessageIDBytes {
		return "", "", fmt.Errorf("%w: message.messageId must be a string of 1..%d bytes", ErrInvalidRequest, maxMessageIDBytes)
	}
	if err := checkMessageParts(msg["parts"]); err != nil {
		return "", "", err
	}
	if taskID, err = optionalID(msg, "taskId"); err != nil {
		return "", "", err
	}
	if contextID, err = optionalID(msg, "contextId"); err != nil {
		return "", "", err
	}
	return taskID, contextID, nil
}

// checkMessageParts requires a non-empty array of objects. What a part holds is
// for the agent.
func checkMessageParts(raw json.RawMessage) error {
	var parts []json.RawMessage
	if json.Unmarshal(raw, &parts) != nil || len(parts) == 0 {
		return fmt.Errorf("%w: message.parts must be a non-empty array", ErrInvalidRequest)
	}
	for _, part := range parts {
		if !isJSONObject(part) {
			return fmt.Errorf("%w: each of message.parts must be a JSON object", ErrInvalidRequest)
		}
	}
	return nil
}

func optionalID(msg map[string]json.RawMessage, name string) (string, error) {
	raw, ok := msg[name]
	if !ok {
		return "", nil
	}
	var id string
	if json.Unmarshal(raw, &id) != nil || !ValidTaskID(id) {
		return "", fmt.Errorf("%w: invalid message.%s", ErrInvalidRequest, name)
	}
	return id, nil
}

// ResultRefs reads the task and context IDs of one A2A 0.3 result: a task, a
// message, a status update or an artifact update. Only the result's own members
// are read, not IDs nested in them.
func ResultRefs(result json.RawMessage) (Refs, error) {
	var obj map[string]json.RawMessage
	if !isJSONObject(result) || validateStrictJSON(result) != nil || json.Unmarshal(result, &obj) != nil {
		return Refs{}, fmt.Errorf("%w: result must be a JSON object", ErrInvalidResponse)
	}
	ids, err := resultIDs(obj)
	if err != nil {
		return Refs{}, err
	}
	var kind string
	if json.Unmarshal(obj["kind"], &kind) != nil {
		return Refs{}, fmt.Errorf("%w: result.kind must be a string", ErrInvalidResponse)
	}
	taskID := ids["taskId"]
	var refs Refs
	switch kind {
	case "task":
		if ids["id"] == "" {
			return Refs{}, fmt.Errorf("%w: a task result needs an id", ErrInvalidResponse)
		}
		refs.TaskIDs = []string{ids["id"]}
	case "message", "status-update", "artifact-update":
	default:
		return Refs{}, fmt.Errorf("%w: unsupported result.kind %q", ErrInvalidResponse, kind)
	}
	// A task that also names a taskId has that one bound too.
	if taskID != "" && !slices.Contains(refs.TaskIDs, taskID) {
		refs.TaskIDs = append(refs.TaskIDs, taskID)
	}
	if id := ids["contextId"]; id != "" {
		refs.ContextIDs = []string{id}
	}
	return refs, nil
}

// resultIDs returns the ID members of a result that are present. Each must be a
// valid ID, so an empty string in the map means the member is absent.
func resultIDs(obj map[string]json.RawMessage) (map[string]string, error) {
	for k := range obj {
		for _, name := range resultMembers {
			if k != name && strings.EqualFold(k, name) {
				return nil, fmt.Errorf("%w: result member %q must be spelled %q", ErrInvalidResponse, k, name)
			}
		}
	}
	ids := map[string]string{}
	for _, name := range []string{"id", "taskId", "contextId"} {
		raw, ok := obj[name]
		if !ok {
			continue
		}
		var id string
		if json.Unmarshal(raw, &id) != nil || !ValidTaskID(id) {
			return nil, fmt.Errorf("%w: invalid result.%s", ErrInvalidResponse, name)
		}
		ids[name] = id
	}
	return ids, nil
}

// MessageResponseRefs checks the unary answer to the request with requestID and
// returns the IDs its result names. rpcError is true when the agent answered
// with a well-formed JSON-RPC error, which names none.
func MessageResponseRefs(body []byte, requestID json.RawMessage) (refs Refs, rpcError bool, err error) {
	want, err := rpcID(requestID)
	if err != nil {
		return Refs{}, false, fmt.Errorf("%w: invalid request id: %v", ErrInvalidResponse, err)
	}
	seen := ""
	msg, err := validateA2ASSEEnvelope(body, want, &seen)
	if err != nil {
		return Refs{}, false, fmt.Errorf("%w: %v", ErrInvalidResponse, err)
	}
	rawResult, hasResult := msg["result"]
	rawError, hasError := msg["error"]
	if hasResult == hasError {
		return Refs{}, false, fmt.Errorf("%w: response must contain exactly one of result or error", ErrInvalidResponse)
	}
	if hasError {
		if err := validateA2ASSEError(rawError); err != nil {
			return Refs{}, false, fmt.Errorf("%w: %v", ErrInvalidResponse, err)
		}
		return Refs{}, true, nil
	}
	refs, err = ResultRefs(rawResult)
	return refs, false, err
}
