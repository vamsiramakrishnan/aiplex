package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"unicode"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

const (
	maxSamplingModelBytes = 256
	maxSamplingTokens     = 32768
	maxSamplingRequests   = 8
	maxSamplingMessages   = 128
	maxSamplingStops      = 16
)

// ToolSampling lets a tool server ask for a model completion while one
// tools/call runs. The operator chooses the model and the limits; every field
// is required.
type ToolSampling struct {
	Model       string `json:"model"`
	MaxTokens   int    `json:"max_tokens"`
	MaxRequests int    `json:"max_requests"`
}

func (s ToolSampling) validate() error {
	if s.Model == "" || len(s.Model) > maxSamplingModelBytes || strings.ContainsFunc(s.Model, unicode.IsControl) {
		return fmt.Errorf("sampling model must be 1 to %d bytes without control characters", maxSamplingModelBytes)
	}
	if s.MaxTokens < 1 || s.MaxTokens > maxSamplingTokens {
		return fmt.Errorf("sampling max_tokens must be between 1 and %d", maxSamplingTokens)
	}
	if s.MaxRequests < 1 || s.MaxRequests > maxSamplingRequests {
		return fmt.Errorf("sampling max_requests must be between 1 and %d", maxSamplingRequests)
	}
	return nil
}

// validateToolSampling accepts the sampling block only where a server request
// can be answered: on a per-call isolated session.
func validateToolSampling(c ToolConnection) error {
	if c.Sampling == nil {
		return nil
	}
	if c.Execution == nil || c.Execution.Mode != toolexec.IsolatedSession {
		return fmt.Errorf("sampling requires %s execution", toolexec.IsolatedSession)
	}
	return c.Sampling.validate()
}

// samplingParams is CreateMessageRequestParams of MCP 2025-11-25. The fields
// that are refused are declared so that their refusal is explicit.
type samplingParams struct {
	Messages         []json.RawMessage `json:"messages"`
	MaxTokens        *int64            `json:"maxTokens"`
	SystemPrompt     string            `json:"systemPrompt"`
	Temperature      *float64          `json:"temperature"`
	StopSequences    []string          `json:"stopSequences"`
	ModelPreferences json.RawMessage   `json:"modelPreferences"` // ignored: the operator picks the model
	Metadata         json.RawMessage   `json:"metadata"`         // ignored
	IncludeContext   string            `json:"includeContext"`
	Meta             json.RawMessage   `json:"_meta"` // ignored
	Tools            json.RawMessage   `json:"tools"`
	ToolChoice       json.RawMessage   `json:"toolChoice"`
	Task             json.RawMessage   `json:"task"`
}

type samplingChat struct {
	Model       string                `json:"model"`
	Messages    []samplingChatMessage `json:"messages"`
	MaxTokens   int64                 `json:"max_tokens"`
	Stream      bool                  `json:"stream"`
	Temperature *float64              `json:"temperature,omitempty"`
	Stop        []string              `json:"stop,omitempty"`
}

type samplingChatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"` // a string, or []samplingText
}

type samplingText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// samplingChatRequest turns the params of one sampling/createMessage into a
// chat completion request. Anything it cannot carry over faithfully is refused.
// The model is always the configured one.
func samplingChatRequest(cfg ToolSampling, params json.RawMessage) ([]byte, error) {
	var in samplingParams
	if err := decodeJSONStrictBytes(params, &in); err != nil {
		return nil, fmt.Errorf("invalid sampling params: %w", err)
	}
	if err := in.check(); err != nil {
		return nil, err
	}
	out := samplingChat{
		Model:       cfg.Model,
		MaxTokens:   min(*in.MaxTokens, int64(cfg.MaxTokens)),
		Temperature: in.Temperature,
		Stop:        in.StopSequences,
	}
	if in.SystemPrompt != "" {
		out.Messages = append(out.Messages, samplingChatMessage{Role: "system", Content: in.SystemPrompt})
	}
	for _, raw := range in.Messages {
		message, err := samplingMessage(raw)
		if err != nil {
			return nil, err
		}
		out.Messages = append(out.Messages, message)
	}
	return json.Marshal(out)
}

func (in samplingParams) check() error {
	switch {
	case in.Tools != nil || in.ToolChoice != nil:
		return errors.New("sampling tools are not supported")
	case in.Task != nil:
		return errors.New("sampling tasks are not supported")
	case in.IncludeContext != "" && in.IncludeContext != "none":
		return errors.New("sampling includeContext is not supported")
	case in.MaxTokens == nil || *in.MaxTokens < 1:
		return errors.New("sampling maxTokens must be a positive integer")
	case len(in.StopSequences) > maxSamplingStops:
		return fmt.Errorf("sampling accepts at most %d stopSequences", maxSamplingStops)
	case len(in.Messages) < 1 || len(in.Messages) > maxSamplingMessages:
		return fmt.Errorf("sampling requires 1 to %d messages", maxSamplingMessages)
	}
	return nil
}

func samplingMessage(raw json.RawMessage) (samplingChatMessage, error) {
	var in struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Meta    json.RawMessage `json:"_meta"`
	}
	if err := decodeJSONStrictBytes(raw, &in); err != nil {
		return samplingChatMessage{}, fmt.Errorf("invalid sampling message: %w", err)
	}
	if in.Role != "user" && in.Role != "assistant" {
		return samplingChatMessage{}, errors.New(`sampling message role must be "user" or "assistant"`)
	}
	content, err := samplingContent(in.Content)
	return samplingChatMessage{Role: in.Role, Content: content}, err
}

// samplingContent maps one text block to a string and an array of text blocks
// to content parts in the same order.
func samplingContent(raw json.RawMessage) (any, error) {
	if len(raw) == 0 || raw[0] != '[' {
		block, err := samplingBlock(raw)
		return block.Text, err
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(raw, &blocks); err != nil || len(blocks) == 0 {
		return nil, errors.New("sampling message content is empty or invalid")
	}
	parts := make([]samplingText, 0, len(blocks))
	for _, b := range blocks {
		part, err := samplingBlock(b)
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
	}
	return parts, nil
}

func samplingBlock(raw json.RawMessage) (samplingText, error) {
	var in struct {
		Type        string          `json:"type"`
		Text        *string         `json:"text"`
		Annotations json.RawMessage `json:"annotations"`
		Meta        json.RawMessage `json:"_meta"`
	}
	if err := decodeJSONStrictBytes(raw, &in); err != nil || in.Type != "text" || in.Text == nil {
		return samplingText{}, errors.New("sampling supports text content only")
	}
	return samplingText{Type: "text", Text: *in.Text}, nil
}

// samplingResult turns a chat completion into a CreateMessageResult. An answer
// that is not one complete piece of text is refused.
func samplingResult(body []byte) (json.RawMessage, error) {
	var in struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   *string           `json:"content"`
				ToolCalls []json.RawMessage `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, errors.New("model answer is not a chat completion")
	}
	if in.Model == "" || len(in.Choices) == 0 {
		return nil, errors.New("model answer has no model or no choice")
	}
	choice := in.Choices[0]
	if choice.Message.Content == nil || len(choice.Message.ToolCalls) > 0 {
		return nil, errors.New("model answer is not text")
	}
	stop := map[string]string{"stop": "endTurn", "length": "maxTokens"}[choice.FinishReason]
	if stop == "" {
		return nil, errors.New("model answer did not finish normally")
	}
	return json.Marshal(struct {
		Role       string       `json:"role"`
		Content    samplingText `json:"content"`
		Model      string       `json:"model"`
		StopReason string       `json:"stopReason"`
	}{"assistant", samplingText{Type: "text", Text: *choice.Message.Content}, in.Model, stop})
}

// installSampling lets the tool server of one tools/call ask for a completion.
// It applies only to a call admitted by an access point: the model call goes
// back through that access point's gate as the same verified caller, so its
// policy, quota and usage are those of a direct call. Code mode and verified
// tasks get no sampling.
func (h *ConnectedHandler) installSampling(r *http.Request, connection ToolConnection, opts *toolexec.Options) {
	call := accessPointCallFrom(r.Context())
	if connection.Sampling == nil || connection.Execution == nil || connection.Execution.Mode != toolexec.IsolatedSession ||
		call == nil || call.ID == "" || call.admission == nil || call.codeMode != nil || mcpTaskDispatchFrom(r.Context()) != nil {
		return
	}
	cfg, apID, parentID := *connection.Sampling, call.ID, GetRequestID(r.Context())
	var asked atomic.Int64
	opts.Sampling = func(ctx context.Context, params json.RawMessage) (json.RawMessage, *toolexec.SamplingError) {
		if asked.Add(1) > int64(cfg.MaxRequests) {
			return nil, &toolexec.SamplingError{Code: -1, Message: "sampling limit reached"}
		}
		body, err := samplingChatRequest(cfg, params)
		if err != nil {
			return nil, &toolexec.SamplingError{Code: -32602, Message: err.Error()}
		}
		out := &bufferedResponse{header: http.Header{}}
		h.AccessPointModel(WireOpenAIChat)(out, samplingModelRequest(ctx, r, apID, parentID, body))
		if out.status != http.StatusOK {
			code := out.header.Get(errorcode.Header)
			if code == "" {
				code = "UPSTREAM_MODEL_ERROR"
			}
			// The refusal body stays here: the tool server gets the code only.
			return nil, &toolexec.SamplingError{Code: -32603, Message: "sampling model call refused: " + code}
		}
		result, err := samplingResult(out.body.Bytes())
		if err != nil {
			return nil, &toolexec.SamplingError{Code: -32603, Message: "sampling model answer unusable"}
		}
		return result, nil
	}
}

// samplingModelRequest is the chat completion request of one sampling call, as
// a child of the tool call. It carries the caller's verified context and
// headers, without those that belong to the tool exchange. The access point
// gate mints its own call for it.
func samplingModelRequest(ctx context.Context, r *http.Request, apID, parentID string, body []byte) *http.Request {
	ctx, _ = newChildRequestContext(ctx, parentID)
	route := chi.NewRouteContext()
	route.URLParams.Add("apid", apID)
	inner := r.Clone(context.WithValue(ctx, chi.RouteCtxKey, route))
	inner.Method = http.MethodPost
	inner.URL.Path = "/ap/" + apID + "/v1/chat/completions"
	inner.URL.RawPath, inner.URL.RawQuery, inner.RequestURI = "", "", ""
	inner.Body = io.NopCloser(bytes.NewReader(body))
	inner.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	inner.ContentLength = int64(len(body))
	for _, name := range []string{"Content-Length", "Mcp-Session-Id", "MCP-Protocol-Version", "Last-Event-ID", "Accept", "Idempotency-Key", "X-Aiplex-Operation-Id", "X-Client-Request-Id"} {
		inner.Header.Del(name)
	}
	inner.Header.Set("Content-Type", "application/json")
	return inner
}
