package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

const (
	// GenAIToAnthropic translates Google GenAI generateContent/streamGenerateContent
	// requests and responses to and from the Anthropic Messages API.
	GenAIToAnthropic = "genai-to-anthropic"
	// OpenAIChatToAnthropic translates OpenAI Chat Completions requests and
	// responses to and from the Anthropic Messages API.
	OpenAIChatToAnthropic = "openai-chat-to-anthropic"
	// AnthropicToOpenAIChat translates Anthropic Messages API requests and
	// responses to and from OpenAI Chat Completions.
	AnthropicToOpenAIChat = "anthropic-to-openai-chat"
	// AnthropicToGenAI translates Anthropic Messages API requests and
	// responses to and from Google GenAI generateContent/streamGenerateContent.
	AnthropicToGenAI = "anthropic-to-genai"

	// Canonical wire protocol names for BridgeSpec metadata.
	WireGenAI      = "google-genai"
	WireOpenAIChat = "openai-chat-completions"
	WireAnthropic  = "anthropic-messages"

	defaultMaxTokens int64 = 4096
)

// BridgeSpec describes the source and target wire protocols of a supported
// cross-protocol bridge adapter.
type BridgeSpec struct {
	Name       string
	SourceWire string
	TargetWire string
}

type streamHandler interface {
	consumeEvent(eventName string, data []byte) error
	finish() error
	sawTerminalError() bool
}

// TranslateOptions configures optional protocol-translation behaviors.
type TranslateOptions struct {
	PromptCacheInjection string
	// InjectPromptCache enables or disables WS3.1 Anthropic prompt-cache marker
	// injection when PromptCacheInjection is empty. Default via TranslateRequest
	// is true (inject on stable system prefix, final tool, and penultimate
	// cacheable message block); set PromptCacheInjection="off" or use
	// TranslateRequestWithOptions with InjectPromptCache=false to suppress.
	InjectPromptCache bool
}

type bridgeAdapter struct {
	spec                     BridgeSpec
	translateRequestWithOpts func(targetModel string, isStream bool, body []byte, opts TranslateOptions) ([]byte, bool, error)
	translateResponse        func(clientModel string, created int64, body []byte) ([]byte, error)
	newStream                func(w io.Writer, clientModel string, created int64) streamHandler
	bridgeErrorBody          func(message string) []byte
}

var adapters = map[string]bridgeAdapter{
	GenAIToAnthropic: {
		spec: BridgeSpec{
			Name:       GenAIToAnthropic,
			SourceWire: WireGenAI,
			TargetWire: WireAnthropic,
		},
		translateRequestWithOpts: translateGenAIToAnthropicWithOptions,
		translateResponse: func(clientModel string, _ int64, body []byte) ([]byte, error) {
			return translateAnthropicUnaryToGenAI(clientModel, body)
		},
		newStream: func(w io.Writer, clientModel string, created int64) streamHandler {
			return newAnthropicToClientStream(w, GenAIToAnthropic, clientModel, created)
		},
		bridgeErrorBody: marshalFlatBridgeError,
	},
	OpenAIChatToAnthropic: {
		spec: BridgeSpec{
			Name:       OpenAIChatToAnthropic,
			SourceWire: WireOpenAIChat,
			TargetWire: WireAnthropic,
		},
		translateRequestWithOpts: translateOpenAIChatToAnthropicWithOptions,
		translateResponse:        translateAnthropicUnaryToOpenAI,
		newStream: func(w io.Writer, clientModel string, created int64) streamHandler {
			return newAnthropicToClientStream(w, OpenAIChatToAnthropic, clientModel, created)
		},
		bridgeErrorBody: marshalFlatBridgeError,
	},
	AnthropicToOpenAIChat: {
		spec: BridgeSpec{
			Name:       AnthropicToOpenAIChat,
			SourceWire: WireAnthropic,
			TargetWire: WireOpenAIChat,
		},
		translateRequestWithOpts: func(targetModel string, isStream bool, body []byte, _ TranslateOptions) ([]byte, bool, error) {
			return translateAnthropicToOpenAIChat(targetModel, isStream, body)
		},
		translateResponse: func(clientModel string, _ int64, body []byte) ([]byte, error) {
			return translateOpenAIUnaryToAnthropic(clientModel, body)
		},
		newStream: func(w io.Writer, clientModel string, _ int64) streamHandler {
			return newOpenAIToAnthropicStream(w, clientModel)
		},
		bridgeErrorBody: marshalAnthropicBridgeError,
	},
	AnthropicToGenAI: {
		spec: BridgeSpec{
			Name:       AnthropicToGenAI,
			SourceWire: WireAnthropic,
			TargetWire: WireGenAI,
		},
		translateRequestWithOpts: func(targetModel string, isStream bool, body []byte, _ TranslateOptions) ([]byte, bool, error) {
			return translateAnthropicToGenAI(targetModel, isStream, body)
		},
		translateResponse: func(clientModel string, _ int64, body []byte) ([]byte, error) {
			return translateGenAIUnaryToAnthropic(clientModel, body)
		},
		newStream: func(w io.Writer, clientModel string, _ int64) streamHandler {
			return newGenAIToAnthropicStream(w, clientModel)
		},
		bridgeErrorBody: marshalAnthropicBridgeError,
	},
}

func lookupAdapter(name string) (bridgeAdapter, bool) {
	a, ok := adapters[name]
	return a, ok
}

// LookupSpec returns the BridgeSpec metadata for a supported bridge name.
func LookupSpec(name string) (BridgeSpec, bool) {
	a, ok := adapters[name]
	if !ok {
		return BridgeSpec{}, false
	}
	return a.spec, true
}

// Specs returns all supported bridge specifications sorted by name.
func Specs() []BridgeSpec {
	out := make([]BridgeSpec, 0, len(adapters))
	for _, a := range adapters {
		out = append(out, a.spec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Supported reports whether name is a supported cross-protocol bridge.
func Supported(name string) bool {
	_, ok := adapters[name]
	return ok
}

// IsPassthroughStatus reports whether an upstream HTTP status code should pass
// through unmodified without response translation (non-2xx: 1xx, 3xx, >= 400).
func IsPassthroughStatus(status int) bool {
	return status >= 400 || status < 200 || (status >= 300 && status < 400)
}

// BridgeErrorBody renders a bridge translation failure payload appropriate for
// the bridge's client wire protocol.
func BridgeErrorBody(bridgeName, message string) []byte {
	if a, ok := lookupAdapter(bridgeName); ok && a.bridgeErrorBody != nil {
		return a.bridgeErrorBody(message)
	}
	return marshalFlatBridgeError(message)
}

// WriteBridgeError writes a JSON bridge translation failure response using the
// client wire shape for bridgeName. The provider has answered: a repeated call
// would run, and cost, a second time.
func WriteBridgeError(w http.ResponseWriter, bridgeName string, status int, message string) {
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Should-Retry", "false")
	errorcode.Set(w.Header(), "UPSTREAM_RESPONSE_INVALID")
	w.WriteHeader(status)
	_, _ = w.Write(BridgeErrorBody(bridgeName, message))
}

func marshalFlatBridgeError(message string) []byte {
	b, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"type":    "bridge_error",
			"message": message,
		},
	})
	return b
}

func marshalAnthropicBridgeError(message string) []byte {
	b, _ := json.Marshal(map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    "bridge_error",
			"message": message,
		},
	})
	return b
}

// TranslateRequest translates a source-wire request body into the target-wire
// JSON payload for targetModel, returning the translated JSON and the
// effective streaming flag. Prompt cache breakpoints are injected by default
// for bridges targeting Anthropic; use TranslateRequestWithOptions to override.
func TranslateRequest(bridgeName, targetModel string, isStream bool, body []byte) ([]byte, bool, error) {
	return TranslateRequestWithOptions(bridgeName, targetModel, isStream, body, TranslateOptions{InjectPromptCache: true})
}

// TranslateRequestWithOptions translates a source-wire request body into the
// target-wire JSON payload using explicit TranslateOptions.
func TranslateRequestWithOptions(bridgeName, targetModel string, isStream bool, body []byte, opts TranslateOptions) ([]byte, bool, error) {
	if strings.TrimSpace(targetModel) == "" {
		return nil, false, fmt.Errorf("target model is required")
	}
	if err := modelapi.ValidateJSON(body); err != nil {
		return nil, false, fmt.Errorf("invalid JSON request: %w", err)
	}
	a, ok := lookupAdapter(bridgeName)
	if !ok {
		return nil, false, fmt.Errorf("unsupported bridge %q", bridgeName)
	}
	switch opts.PromptCacheInjection {
	case "", modelapi.PromptCacheInjectionOff:
	case modelapi.PromptCacheInjectionAuto:
		if a.spec.TargetWire != WireAnthropic {
			return nil, false, fmt.Errorf("prompt_cache_injection %q is only supported when target wire is %s, not %s", opts.PromptCacheInjection, WireAnthropic, a.spec.TargetWire)
		}
	default:
		return nil, false, fmt.Errorf("invalid prompt_cache_injection %q: must be empty, %q, or %q", opts.PromptCacheInjection, modelapi.PromptCacheInjectionOff, modelapi.PromptCacheInjectionAuto)
	}
	return a.translateRequestWithOpts(targetModel, isStream, body, opts)
}

// TranslateResponse translates a target-wire unary JSON response body back
// into the source-wire JSON response format, using clientModel when the
// upstream response omits its model identifier.
func TranslateResponse(bridgeName, clientModel string, body []byte) ([]byte, error) {
	a, ok := lookupAdapter(bridgeName)
	if !ok {
		return nil, fmt.Errorf("unsupported bridge %q", bridgeName)
	}
	if err := modelapi.ValidateJSON(body); err != nil {
		return nil, fmt.Errorf("invalid JSON response: %w", err)
	}
	return a.translateResponse(clientModel, time.Now().Unix(), body)
}

func isJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func checkCaseSpelling(doc map[string]json.RawMessage, reserved ...string) error {
	if key, ambiguous := modelapi.HasCaseVariantKey(doc, reserved...); ambiguous {
		return fmt.Errorf("ambiguous field spelling %q", key)
	}
	return nil
}

func parsePositiveInt(raw json.RawMessage, name string) (int64, error) {
	if isJSONNull(raw) {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var num json.Number
	if err := dec.Decode(&num); err != nil {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	var trailing any
	if dec.Decode(&trailing) == nil {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	s := num.String()
	if strings.ContainsAny(s, ".eE") {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	n, err := num.Int64()
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return n, nil
}

func parseNonNegInt(raw json.RawMessage, name string) (int64, error) {
	if isJSONNull(raw) {
		return 0, fmt.Errorf("%s must be a non-negative integer", name)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var num json.Number
	if err := dec.Decode(&num); err != nil {
		return 0, fmt.Errorf("%s must be a non-negative integer", name)
	}
	var trailing any
	if dec.Decode(&trailing) == nil {
		return 0, fmt.Errorf("%s must be a non-negative integer", name)
	}
	s := num.String()
	if strings.ContainsAny(s, ".eE") {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	n, err := num.Int64()
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer", name)
	}
	return n, nil
}

func parseFloatBound(raw json.RawMessage, name string, minVal, maxVal float64) (float64, error) {
	if isJSONNull(raw) {
		return 0, fmt.Errorf("%s must be a number", name)
	}
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < minVal || v > maxVal {
		return 0, fmt.Errorf("%s must be between %g and %g", name, minVal, maxVal)
	}
	return v, nil
}

func parseString(raw json.RawMessage, name string) (string, error) {
	if isJSONNull(raw) {
		return "", fmt.Errorf("%s must be a string", name)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Errorf("%s must be a string", name)
	}
	return s, nil
}

func parseBool(raw json.RawMessage, name string) (bool, error) {
	if isJSONNull(raw) {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	return b, nil
}

func normalizeJSONSchema(raw json.RawMessage) (any, error) {
	if isJSONNull(raw) {
		return map[string]any{"type": "object", "properties": map[string]any{}}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var trailing any
	if dec.Decode(&trailing) == nil {
		return nil, fmt.Errorf("trailing schema JSON")
	}
	return normalizeSchemaNode(v), nil
}

func normalizeSchemaNode(v any) any {
	switch node := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(node))
		for k, val := range node {
			if k == "type" {
				if s, ok := val.(string); ok {
					switch s {
					case "OBJECT", "STRING", "NUMBER", "INTEGER", "BOOLEAN", "ARRAY":
						out[k] = strings.ToLower(s)
						continue
					}
				}
			}
			out[k] = normalizeSchemaNode(val)
		}
		return out
	case []any:
		out := make([]any, len(node))
		for i, elem := range node {
			out[i] = normalizeSchemaNode(elem)
		}
		return out
	default:
		return v
	}
}

func allowedImageMediaType(mimeType string) bool {
	switch mimeType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}
