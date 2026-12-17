package upstream

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// streamRequested reports whether a JSON request body asks for a stream.
func streamRequested(body []byte) bool {
	var req struct {
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal(body, &req)
	return req.Stream
}

// either answers with stream when the request body sets "stream": true.
func either(whole, stream Reply) Responder {
	return func(_ *http.Request, body []byte) Reply {
		if streamRequested(body) {
			return stream
		}
		return whole
	}
}

func errorType(status int) string {
	switch {
	case status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case status == http.StatusUnauthorized:
		return "authentication_error"
	case status == http.StatusForbidden:
		return "permission_error"
	case status >= 500:
		return "server_error"
	default:
		return "invalid_request_error"
	}
}

// NewOpenAI fakes the OpenAI API:
//
//	POST /v1/chat/completions  openai/chat.json, or openai/chat.sse when "stream": true
//	POST /v1/responses         openai/responses.json, or openai/responses.sse
//
// Injected errors use OpenAI's {"error":{"message","type","code"}} shape.
func NewOpenAI() *Fake {
	f := &Fake{ErrorBody: func(status int) []byte {
		b, _ := json.Marshal(map[string]any{"error": map[string]any{
			"message": fmt.Sprintf("injected fault %d", status), "type": errorType(status), "param": nil, "code": nil}})
		return b
	}}
	f.Handle("POST /v1/chat/completions", either(FixtureReply("openai/chat.json"), FixtureReply("openai/chat.sse")))
	f.Handle("POST /v1/responses", either(FixtureReply("openai/responses.json"), FixtureReply("openai/responses.sse")))
	return f
}

// NewAnthropic fakes the Anthropic Messages API:
//
//	POST /v1/messages  anthropic/messages.json, or anthropic/messages.sse when "stream": true
//
// Injected errors use {"type":"error","error":{"type","message"}}; 529 and
// 503 are overloaded_error as Anthropic reports them.
func NewAnthropic() *Fake {
	f := &Fake{ErrorBody: func(status int) []byte {
		kind := errorType(status)
		if status == 529 || status == http.StatusServiceUnavailable {
			kind = "overloaded_error"
		} else if kind == "server_error" {
			kind = "api_error"
		}
		b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": fmt.Sprintf("injected fault %d", status)}})
		return b
	}}
	f.Handle("POST /v1/messages", either(FixtureReply("anthropic/messages.json"), FixtureReply("anthropic/messages.sse")))
	return f
}

// NewGemini fakes the Gemini Developer API and Vertex AI generateContent:
//
//	POST /v1beta/models/{model}:generateContent        google/gemini-generate.json
//	POST /v1beta/models/{model}:streamGenerateContent  google/gemini-generate.sse with ?alt=sse,
//	                                                   google/gemini-generate.stream.json without
//	POST /v1/projects/{p}/locations/{l}/publishers/google/models/{model}:{method}
//	                                                   the google/vertex-generate fixtures
//
// Injected errors use Google's {"error":{"code","message","status"}} shape.
func NewGemini() *Fake {
	f := &Fake{ErrorBody: func(status int) []byte {
		b, _ := json.Marshal(map[string]any{"error": map[string]any{
			"code": status, "message": fmt.Sprintf("injected fault %d", status), "status": googleStatus(status)}})
		return b
	}}
	f.Handle("POST /v1beta/models/{action}", generate("gemini"))
	f.Handle("POST /v1/projects/{project}/locations/{location}/publishers/google/models/{action}", generate("vertex"))
	return f
}

func generate(prefix string) Responder {
	whole := FixtureReply("google/" + prefix + "-generate.json")
	sse := FixtureReply("google/" + prefix + "-generate.sse")
	array := FixtureReply("google/" + prefix + "-generate.stream.json")
	return func(r *http.Request, _ []byte) Reply {
		action := r.PathValue("action")
		_, method, _ := strings.Cut(action, ":")
		switch method {
		case "generateContent":
			return whole
		case "streamGenerateContent":
			if r.URL.Query().Get("alt") == "sse" {
				return sse
			}
			return array
		}
		b, _ := json.Marshal(map[string]any{"error": map[string]any{"code": 404, "message": "fake upstream has no method " + action, "status": "NOT_FOUND"}})
		return Reply{Status: http.StatusNotFound, Body: b}
	}
}

func googleStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	default:
		return "INTERNAL"
	}
}
