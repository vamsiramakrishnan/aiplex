// Package toolexec provides bounded MCP tool execution over HTTP.
// OAuth registration, identity acquisition and admission remain host-owned.
package toolexec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const StatelessJSON = "stateless-json"
const StatelessStreamableHTTP = "stateless-streamable-http"

// IsolatedSession initializes a private Streamable HTTP session for each
// authorized list or call, then discards it. No client session is forwarded.
const IsolatedSession = "isolated-session"
const isolatedProtocolVersion = "2025-06-18"

const OperatorBearer = "operator-bearer"
const DelegatedOAuth = "delegated-oauth"

var toolName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
var protocolVersion = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// Connection explicitly selects the transport for a pinned MCP server.
// Session initialization, SSE delivery and delegated OAuth tokens are not
// inferred from an OAuth registration or a stateless endpoint declaration.
type Connection struct {
	ID              string   `json:"id"`
	Endpoint        string   `json:"endpoint"`
	IdentityRef     string   `json:"identity_ref"`
	CredentialMode  string   `json:"credential_mode,omitempty"`
	AllowedTools    []string `json:"allowed_tools"`
	ProtocolVersion string   `json:"protocol_version"`
	Mode            string   `json:"mode"`
	// MaxResponseBytes and MaxDurationSeconds bound every call on the
	// connection (defaults: the gateway's 8 MiB and 5 minutes). A quota
	// binding that meters response bytes or duration reserves them, so it
	// requires them to be set here.
	MaxResponseBytes   int64 `json:"max_response_bytes,omitempty"`
	MaxDurationSeconds int64 `json:"max_duration_seconds,omitempty"`
}

func (c Connection) streamable() bool {
	return c.Mode == StatelessStreamableHTTP || c.Mode == IsolatedSession
}

func (c Connection) Validate() error {
	if c.Mode == IsolatedSession && c.ProtocolVersion != isolatedProtocolVersion {
		return fmt.Errorf("isolated-session requires MCP protocol version %s", isolatedProtocolVersion)
	}
	_, versionErr := time.Parse("2006-01-02", c.ProtocolVersion)
	credentialValid := (c.CredentialMode == "" || c.CredentialMode == OperatorBearer) && validIdentifier(c.IdentityRef)
	credentialValid = credentialValid || ((c.CredentialMode == DelegatedOAuth || c.CredentialMode == ConnectionAuth) && c.IdentityRef == "")
	if !validIdentifier(c.ID) || !credentialValid || (c.Mode != StatelessJSON && !c.streamable()) || !protocolVersion.MatchString(c.ProtocolVersion) || versionErr != nil || len(c.AllowedTools) == 0 || len(c.AllowedTools) > 1024 {
		return fmt.Errorf("bounded identity, explicit transport mode, protocol version and tools are required")
	}
	if c.MaxResponseBytes < 0 || c.MaxResponseBytes > MaxResponseBytesLimit || c.MaxDurationSeconds < 0 || c.MaxDurationSeconds > MaxDurationSecondsLimit {
		return fmt.Errorf("max_response_bytes must be 1 to %d and max_duration_seconds 1 to %d", MaxResponseBytesLimit, MaxDurationSecondsLimit)
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || len(c.Endpoint) > 8192 || u.Host == "" || u.User != nil || u.Opaque != "" || u.Fragment != "" || u.RawQuery != "" || strings.ContainsAny(c.Endpoint, "\\\x00\r\n") {
		return fmt.Errorf("pinned tool endpoint must be an unambiguous URL without credentials or query")
	}
	if u.Scheme != "https" {
		ip, e := netip.ParseAddr(u.Hostname())
		if u.Scheme != "http" || (u.Hostname() != "localhost" && (e != nil || !ip.IsLoopback())) {
			return fmt.Errorf("HTTPS is required outside explicitly allowed loopback transports")
		}
	}
	seen := map[string]bool{}
	for _, name := range c.AllowedTools {
		if !toolName.MatchString(name) || seen[name] {
			return fmt.Errorf("tool names must be unique bounded identifiers")
		}
		seen[name] = true
	}
	return nil
}

func validIdentifier(value string) bool {
	if value == "" || len(value) > 1024 || !utf8.ValidString(value) {
		return false
	}
	for _, character := range value {
		if character < 0x21 || character == 0x7f {
			return false
		}
	}
	return true
}

type Request struct {
	ID        json.RawMessage
	Name      string
	Arguments json.RawMessage
	Body      []byte
	// PayloadDigest covers the complete native request, including its RPC ID.
	PayloadDigest string
	// SemanticDigest excludes only the RPC correlation ID. It does not grant
	// permission to replay dispatch; hosts still use durable attempt claims.
	SemanticDigest string
}

func copyRequest(request Request) Request {
	request.ID = append(json.RawMessage(nil), request.ID...)
	request.Arguments = append(json.RawMessage(nil), request.Arguments...)
	request.Body = append([]byte(nil), request.Body...)
	return request
}

func hasCaseVariantKey[V any](doc map[string]V, reserved ...string) (string, bool) {
	for key := range doc {
		for _, canonical := range reserved {
			if strings.EqualFold(key, canonical) && key != canonical {
				return key, true
			}
		}
	}
	return "", false
}

func decodeStrictObjectKeys(raw []byte, allowNull bool, allowed ...string) (map[string]json.RawMessage, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (allowNull && bytes.Equal(trimmed, []byte("null"))) {
		if allowNull {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("JSON object is required")
	}
	if trimmed[0] != '{' {
		return nil, false, fmt.Errorf("JSON object is required")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, false, fmt.Errorf("JSON object is required")
	}
	allowedSet := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		allowedSet[key] = true
	}
	for key := range obj {
		if !allowedSet[key] {
			return nil, false, fmt.Errorf("unsupported JSON field %q", key)
		}
	}
	return obj, true, nil
}

func decodeStrictRPCEnvelope(body []byte) (map[string]json.RawMessage, json.RawMessage, string, error) {
	if err := validateJSON(body); err != nil {
		return nil, nil, "", err
	}
	top, _, err := decodeStrictObjectKeys(body, false, "jsonrpc", "id", "method", "params")
	if err != nil {
		return nil, nil, "", fmt.Errorf("a single JSON-RPC 2.0 request object is required")
	}
	var ver, method string
	if json.Unmarshal(top["jsonrpc"], &ver) != nil || ver != "2.0" {
		return nil, nil, "", fmt.Errorf("JSON-RPC 2.0 is required")
	}
	rawID, ok := top["id"]
	if !ok {
		return nil, nil, "", fmt.Errorf("bounded non-null RPC ID is required")
	}
	if _, err := rpcID(rawID); err != nil {
		return nil, nil, "", err
	}
	if rawMethod, ok := top["method"]; !ok || json.Unmarshal(rawMethod, &method) != nil || method == "" {
		return nil, nil, "", fmt.Errorf("JSON-RPC method is required")
	}
	return top, rawID, method, nil
}

func ParseRequest(body []byte, allowed []string) (Request, error) {
	top, rawID, method, err := decodeStrictRPCEnvelope(body)
	if err != nil {
		return Request{}, err
	}
	if method != "tools/call" {
		return Request{}, fmt.Errorf("only JSON-RPC 2.0 tools/call is supported")
	}
	params, _, err := decodeStrictObjectKeys(top["params"], false, "name", "arguments", "_meta")
	if err != nil {
		return Request{}, fmt.Errorf("a single tools/call request is required")
	}
	var name string
	if rawName, ok := params["name"]; !ok || json.Unmarshal(rawName, &name) != nil || !toolName.MatchString(name) {
		return Request{}, fmt.Errorf("only JSON-RPC 2.0 tools/call is supported")
	}
	found := false
	for _, candidate := range allowed {
		if candidate == name {
			found = true
			break
		}
	}
	if !found {
		return Request{}, fmt.Errorf("tool is not allowed by this connection")
	}
	if rawMeta, ok := params["_meta"]; ok {
		if meta := bytes.TrimSpace(rawMeta); len(meta) > 0 && meta[0] != '{' && !bytes.Equal(meta, []byte("null")) {
			return Request{}, fmt.Errorf("params._meta must be an object")
		}
	}
	arguments := json.RawMessage(`{}`)
	if rawArgs, ok := params["arguments"]; ok {
		trimmed := bytes.TrimSpace(rawArgs)
		if len(trimmed) == 0 || trimmed[0] != '{' || bytes.Equal(trimmed, []byte("null")) {
			return Request{}, fmt.Errorf("tool arguments must be an object")
		}
		arguments = rawArgs
	}
	canonical, err := json.Marshal(struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}{name, arguments})
	if err != nil {
		return Request{}, fmt.Errorf("tool arguments cannot be encoded")
	}
	rawDigest, semanticDigest := sha256.Sum256(body), sha256.Sum256(canonical)
	return Request{ID: append(json.RawMessage(nil), rawID...), Name: name, Arguments: append(json.RawMessage(nil), arguments...), Body: append([]byte(nil), body...), PayloadDigest: hex.EncodeToString(rawDigest[:]), SemanticDigest: hex.EncodeToString(semanticDigest[:])}, nil
}

// ValidateResponse establishes only that the dispatched RPC completed. It does
// not infer successful business work from a result or error payload.
func ValidateResponse(body []byte, requestID json.RawMessage) error {
	if err := validateJSON(body); err != nil {
		return err
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil || envelope == nil {
		return fmt.Errorf("response is not JSON-RPC 2.0")
	}
	if _, ambiguous := hasCaseVariantKey(envelope, "jsonrpc", "id", "result", "error", "method", "params"); ambiguous {
		return fmt.Errorf("response contains ambiguous JSON-RPC field")
	}
	var ver string
	if rawVer, ok := envelope["jsonrpc"]; !ok || json.Unmarshal(rawVer, &ver) != nil || ver != "2.0" {
		return fmt.Errorf("response is not JSON-RPC 2.0")
	}
	if _, hasMethod := envelope["method"]; hasMethod {
		return fmt.Errorf("response cannot contain request members")
	}
	if _, hasParams := envelope["params"]; hasParams {
		return fmt.Errorf("response cannot contain request members")
	}
	want, err := rpcID(requestID)
	if err != nil {
		return err
	}
	got, err := rpcID(envelope["id"])
	if err != nil || got != want {
		return fmt.Errorf("response RPC ID does not identify this request")
	}
	_, hasResult := envelope["result"]
	rawError, hasError := envelope["error"]
	if hasResult == hasError {
		return fmt.Errorf("response must contain exactly one result or error")
	}
	if hasError {
		return validateRPCErrorObject(rawError)
	}
	return nil
}

func validateRPCErrorObject(rawError json.RawMessage) error {
	trimmedErr := bytes.TrimSpace(rawError)
	if len(trimmedErr) == 0 || trimmedErr[0] != '{' {
		return fmt.Errorf("invalid JSON-RPC error")
	}
	var errObj map[string]json.RawMessage
	if json.Unmarshal(trimmedErr, &errObj) != nil || errObj == nil {
		return fmt.Errorf("invalid JSON-RPC error")
	}
	if _, ambiguous := hasCaseVariantKey(errObj, "code", "message"); ambiguous {
		return fmt.Errorf("invalid JSON-RPC error")
	}
	var code *int64
	var message *string
	if json.Unmarshal(errObj["code"], &code) != nil || json.Unmarshal(errObj["message"], &message) != nil || code == nil || message == nil {
		return fmt.Errorf("invalid JSON-RPC error")
	}
	return nil
}

// CanonicalRPCID returns the typed canonical JSON-RPC correlation ID or an error.
func CanonicalRPCID(raw json.RawMessage) (string, error) { return rpcID(raw) }

// ValidateStrictJSON validates strict JSON structure with depth and duplicate-key checks.
func ValidateStrictJSON(body []byte) error { return validateJSON(body) }

func rpcID(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > 4096 {
		return "", fmt.Errorf("bounded non-null RPC ID is required")
	}
	var id any
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	if err := decoder.Decode(&id); err != nil {
		return "", fmt.Errorf("invalid RPC ID")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return "", fmt.Errorf("invalid RPC ID")
	}
	switch value := id.(type) {
	case string:
		if value == "" || len(value) > 1024 {
			return "", fmt.Errorf("string RPC ID must be 1..1024 bytes")
		}
		return "string:" + value, nil
	case json.Number:
		number, err := strconv.ParseInt(string(value), 10, 64)
		if err != nil {
			return "", fmt.Errorf("integer RPC ID is required")
		}
		return "number:" + strconv.FormatInt(number, 10), nil
	default:
		return "", fmt.Errorf("string or integer RPC ID is required")
	}
}

// Reject ambiguity recursively before interpreting names or forwarding bytes.
func validateJSON(body []byte) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || !utf8.Valid(body) || trimmed[0] != '{' {
		return fmt.Errorf("one JSON object is required")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value func(int) error
	value = func(depth int) error {
		if depth > 64 {
			return fmt.Errorf("JSON nesting exceeds its bound")
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delimiter, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delimiter {
		case '{':
			seen := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				lower := strings.ToLower(name)
				if !ok || seen[lower] {
					return fmt.Errorf("duplicate JSON field")
				}
				seen[lower] = true
				if err = value(depth + 1); err != nil {
					return err
				}
			}
			end, err := decoder.Token()
			if err != nil || end != json.Delim('}') {
				return fmt.Errorf("invalid JSON object")
			}
		case '[':
			for decoder.More() {
				if err = value(depth + 1); err != nil {
					return err
				}
			}
			end, err := decoder.Token()
			if err != nil || end != json.Delim(']') {
				return fmt.Errorf("invalid JSON array")
			}
		default:
			return fmt.Errorf("invalid JSON delimiter")
		}
		return nil
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("trailing JSON data")
	}
	return nil
}
