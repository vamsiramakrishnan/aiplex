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
	if err := validateJSON(body); err != nil {
		return PrimitiveRequest{}, err
	}
	var envelope struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&envelope); err != nil {
		return PrimitiveRequest{}, fmt.Errorf("a single JSON-RPC 2.0 request object is required")
	}
	if envelope.JSONRPC != "2.0" {
		return PrimitiveRequest{}, fmt.Errorf("JSON-RPC 2.0 is required")
	}
	if _, err := rpcID(envelope.ID); err != nil {
		return PrimitiveRequest{}, err
	}

	req := PrimitiveRequest{
		ID:     append(json.RawMessage(nil), envelope.ID...),
		Method: envelope.Method,
		Body:   append([]byte(nil), body...),
	}
	trimmedParams := bytes.TrimSpace(envelope.Params)

	switch envelope.Method {
	case MethodToolsList, MethodResourcesList, MethodResourcesTemplatesList, MethodPromptsList:
		if len(trimmedParams) > 0 && !bytes.Equal(trimmedParams, []byte("null")) {
			if trimmedParams[0] != '{' {
				return PrimitiveRequest{}, fmt.Errorf("%s params must be an object", envelope.Method)
			}
			var params struct {
				Cursor *string         `json:"cursor,omitempty"`
				Meta   json.RawMessage `json:"_meta,omitempty"`
			}
			pdec := json.NewDecoder(bytes.NewReader(trimmedParams))
			pdec.DisallowUnknownFields()
			if err := pdec.Decode(&params); err != nil {
				return PrimitiveRequest{}, fmt.Errorf("invalid %s params", envelope.Method)
			}
			if err := validateOptionalMeta(params.Meta); err != nil {
				return PrimitiveRequest{}, err
			}
			if params.Cursor != nil {
				if err := validateCursor(*params.Cursor); err != nil {
					return PrimitiveRequest{}, err
				}
				req.Cursor = *params.Cursor
				req.HasCursor = true
			}
		}

	case MethodToolsCall:
		if len(trimmedParams) == 0 || trimmedParams[0] != '{' {
			return PrimitiveRequest{}, fmt.Errorf("tools/call params object is required")
		}
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments,omitempty"`
			Meta      json.RawMessage `json:"_meta,omitempty"`
		}
		pdec := json.NewDecoder(bytes.NewReader(trimmedParams))
		pdec.DisallowUnknownFields()
		if err := pdec.Decode(&params); err != nil {
			return PrimitiveRequest{}, fmt.Errorf("invalid tools/call params")
		}
		if !toolName.MatchString(params.Name) {
			return PrimitiveRequest{}, fmt.Errorf("tool name must be a valid bounded identifier")
		}
		if err := validateOptionalMeta(params.Meta); err != nil {
			return PrimitiveRequest{}, err
		}
		args, err := validateOptionalObjectArgs(params.Arguments, "tool arguments")
		if err != nil {
			return PrimitiveRequest{}, err
		}
		req.Name = params.Name
		req.Arguments = args

	case MethodResourcesRead:
		if len(trimmedParams) == 0 || trimmedParams[0] != '{' {
			return PrimitiveRequest{}, fmt.Errorf("resources/read params object is required")
		}
		var params struct {
			URI  string          `json:"uri"`
			Meta json.RawMessage `json:"_meta,omitempty"`
		}
		pdec := json.NewDecoder(bytes.NewReader(trimmedParams))
		pdec.DisallowUnknownFields()
		if err := pdec.Decode(&params); err != nil {
			return PrimitiveRequest{}, fmt.Errorf("invalid resources/read params")
		}
		if err := validateOptionalMeta(params.Meta); err != nil {
			return PrimitiveRequest{}, err
		}
		if err := validateResourceURI(params.URI); err != nil {
			return PrimitiveRequest{}, err
		}
		req.URI = params.URI

	case MethodPromptsGet:
		if len(trimmedParams) == 0 || trimmedParams[0] != '{' {
			return PrimitiveRequest{}, fmt.Errorf("prompts/get params object is required")
		}
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments,omitempty"`
			Meta      json.RawMessage `json:"_meta,omitempty"`
		}
		pdec := json.NewDecoder(bytes.NewReader(trimmedParams))
		pdec.DisallowUnknownFields()
		if err := pdec.Decode(&params); err != nil {
			return PrimitiveRequest{}, fmt.Errorf("invalid prompts/get params")
		}
		if err := validatePromptName(params.Name); err != nil {
			return PrimitiveRequest{}, err
		}
		if err := validateOptionalMeta(params.Meta); err != nil {
			return PrimitiveRequest{}, err
		}
		args, err := validateOptionalObjectArgs(params.Arguments, "prompt arguments")
		if err != nil {
			return PrimitiveRequest{}, err
		}
		req.Name = params.Name
		req.Arguments = args

	default:
		return PrimitiveRequest{}, fmt.Errorf("unsupported MCP method %q", envelope.Method)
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
