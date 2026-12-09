package toolexec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	MethodToolsList              = "tools/list"
	MethodToolsCall              = "tools/call"
	MethodResourcesList          = "resources/list"
	MethodResourcesRead          = "resources/read"
	MethodResourcesTemplatesList = "resources/templates/list"
	MethodPromptsList            = "prompts/list"
	MethodPromptsGet             = "prompts/get"

	MaxPrimitiveBodyBytes = 1 << 20
	MaxResourceURIBytes   = 2048
)

var (
	promptName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	uriScheme  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]{0,63}$`)
)

// PrimitiveRequest is a validated JSON-RPC 2.0 request for a governed MCP
// primitive method (tools/list, tools/call, resources/list, resources/read,
// resources/templates/list, prompts/list, prompts/get).
type PrimitiveRequest struct {
	ID             json.RawMessage
	Method         string
	Name           string
	Arguments      json.RawMessage
	URI            string
	Cursor         string
	HasCursor      bool
	Body           []byte
	PayloadDigest  string
	SemanticDigest string
}

func copyPrimitiveRequest(request PrimitiveRequest) PrimitiveRequest {
	request.ID = append(json.RawMessage(nil), request.ID...)
	request.Arguments = append(json.RawMessage(nil), request.Arguments...)
	request.Body = append([]byte(nil), request.Body...)
	return request
}

// ParsePrimitiveRequest strictly parses and validates one JSON-RPC 2.0
// governed primitive request up to MaxPrimitiveBodyBytes. It rejects batch
// arrays, duplicate JSON keys, notifications, unapproved methods, and invalid
// resource URIs or prompt names.
func ParsePrimitiveRequest(body []byte) (PrimitiveRequest, error) {
	return parsePrimitiveRequest(body, MaxPrimitiveBodyBytes)
}

func parsePrimitiveRequest(body []byte, maxBytes int64) (PrimitiveRequest, error) {
	if maxBytes > 0 && int64(len(body)) > maxBytes {
		return PrimitiveRequest{}, fmt.Errorf("primitive request body exceeds %d bytes", maxBytes)
	}
	top, rawID, method, err := decodeStrictRPCEnvelope(body)
	if err != nil {
		return PrimitiveRequest{}, err
	}
	req := PrimitiveRequest{
		ID:     append(json.RawMessage(nil), rawID...),
		Method: method,
		Body:   append([]byte(nil), body...),
	}
	if err := parsePrimitiveParams(&req, top["params"]); err != nil {
		return PrimitiveRequest{}, err
	}
	canonical, err := json.Marshal(struct {
		Method    string          `json:"method"`
		Name      string          `json:"name,omitempty"`
		URI       string          `json:"uri,omitempty"`
		Arguments json.RawMessage `json:"arguments,omitempty"`
		Cursor    string          `json:"cursor,omitempty"`
		HasCursor bool            `json:"has_cursor,omitempty"`
	}{
		Method:    req.Method,
		Name:      req.Name,
		URI:       req.URI,
		Arguments: req.Arguments,
		Cursor:    req.Cursor,
		HasCursor: req.HasCursor,
	})
	if err != nil {
		return PrimitiveRequest{}, fmt.Errorf("primitive request cannot be encoded")
	}
	rawDigest, semanticDigest := sha256.Sum256(body), sha256.Sum256(canonical)
	req.PayloadDigest = hex.EncodeToString(rawDigest[:])
	req.SemanticDigest = hex.EncodeToString(semanticDigest[:])
	return req, nil
}

func parsePrimitiveParams(req *PrimitiveRequest, rawParams json.RawMessage) error {
	switch req.Method {
	case MethodToolsList, MethodResourcesList, MethodResourcesTemplatesList, MethodPromptsList:
		return parsePrimitiveListParams(req, rawParams)
	case MethodToolsCall:
		return parseNamedPrimitiveParams(req, rawParams, "invalid tools/call params", "tool arguments", func(name string) error {
			if !toolName.MatchString(name) {
				return fmt.Errorf("tool name must be a valid bounded identifier")
			}
			return nil
		})
	case MethodResourcesRead:
		params, _, err := decodeStrictObjectKeys(rawParams, false, "uri", "_meta")
		if err != nil {
			return fmt.Errorf("invalid resources/read params")
		}
		uri, err := decodeRequiredString(params["uri"], "invalid resources/read params")
		if err != nil {
			return err
		}
		if err := validateOptionalMeta(params["_meta"]); err != nil {
			return err
		}
		if err := validateResourceURI(uri); err != nil {
			return err
		}
		req.URI = uri
		return nil
	case MethodPromptsGet:
		return parseNamedPrimitiveParams(req, rawParams, "invalid prompts/get params", "prompt arguments", validatePromptName)
	default:
		return fmt.Errorf("unsupported MCP method %q", req.Method)
	}
}

func parsePrimitiveListParams(req *PrimitiveRequest, rawParams json.RawMessage) error {
	params, present, err := decodeStrictObjectKeys(rawParams, true, "cursor", "_meta")
	if err != nil {
		return fmt.Errorf("invalid %s params", req.Method)
	}
	if !present {
		return nil
	}
	if err := validateOptionalMeta(params["_meta"]); err != nil {
		return err
	}
	rawCursor, ok := params["cursor"]
	if !ok {
		return nil
	}
	var cursor *string
	if json.Unmarshal(rawCursor, &cursor) != nil {
		return fmt.Errorf("invalid %s params", req.Method)
	}
	if cursor != nil {
		if err := validateCursor(*cursor); err != nil {
			return err
		}
		req.Cursor = *cursor
		req.HasCursor = true
	}
	return nil
}

func parseNamedPrimitiveParams(req *PrimitiveRequest, rawParams json.RawMessage, invalidMsg, argsLabel string, checkName func(string) error) error {
	params, _, err := decodeStrictObjectKeys(rawParams, false, "name", "arguments", "_meta")
	if err != nil {
		return fmt.Errorf("%s", invalidMsg)
	}
	name, err := decodeRequiredString(params["name"], invalidMsg)
	if err != nil {
		return err
	}
	if err := checkName(name); err != nil {
		return err
	}
	if err := validateOptionalMeta(params["_meta"]); err != nil {
		return err
	}
	args, err := validateOptionalObjectArgs(params["arguments"], argsLabel)
	if err != nil {
		return err
	}
	req.Name = name
	req.Arguments = args
	return nil
}

func decodeRequiredString(raw json.RawMessage, invalidMsg string) (string, error) {
	var value *string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil || value == nil {
		return "", fmt.Errorf("%s", invalidMsg)
	}
	return *value, nil
}

func validateOptionalMeta(raw json.RawMessage) error {
	if meta := bytes.TrimSpace(raw); len(meta) > 0 && meta[0] != '{' && !bytes.Equal(meta, []byte("null")) {
		return fmt.Errorf("params._meta must be an object")
	}
	return nil
}

func validateOptionalObjectArgs(raw json.RawMessage, label string) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && (trimmed[0] != '{' || bytes.Equal(trimmed, []byte("null"))) {
		return nil, fmt.Errorf("%s must be an object", label)
	}
	if len(trimmed) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return append(json.RawMessage(nil), raw...), nil
}

func validateCursor(cursor string) error {
	if len(cursor) > 4096 || !utf8.ValidString(cursor) {
		return fmt.Errorf("list cursor is invalid or too long")
	}
	for _, r := range cursor {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("list cursor contains control characters")
		}
	}
	return nil
}

func validatePromptName(name string) error {
	if !promptName.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("prompt name must be a bounded safe identifier")
	}
	return nil
}

func validateResourceURI(raw string) error {
	if raw == "" || len(raw) > MaxResourceURIBytes || !utf8.ValidString(raw) {
		return fmt.Errorf("resource URI must be non-empty valid UTF-8 up to %d bytes", MaxResourceURIBytes)
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f {
			return fmt.Errorf("resource URI cannot contain control characters or whitespace")
		}
	}
	if strings.ContainsRune(raw, '\\') {
		return fmt.Errorf("resource URI cannot contain backslashes")
	}
	u, err := url.Parse(raw)
	if err != nil || !uriScheme.MatchString(u.Scheme) {
		return fmt.Errorf("resource URI requires a valid RFC 3986 scheme")
	}
	if strings.EqualFold(u.Scheme, "javascript") || strings.EqualFold(u.Scheme, "vbscript") {
		return fmt.Errorf("resource URI scheme %q is not permitted", u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("resource URI cannot contain embedded credentials")
	}
	if u.Host == "" && u.Path == "" && u.Opaque == "" {
		return fmt.Errorf("resource URI requires a resource target")
	}
	return nil
}
