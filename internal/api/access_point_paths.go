package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

// accessPointFacadePath translates an access point's wire path into the path
// the selected surface's client facade (clientNativePath) accepts. Wire paths
// are the vendor-default ones (/v1/chat/completions, /v1/responses); Azure
// OpenAI and OpenAI-compatible surfaces expose those operations elsewhere, so
// the path is chosen from the surface's installed operations and base path.
// Every other wire/surface pair already shares its wire path with the facade.
func accessPointFacadePath(s modelapi.Surface, wire, native, path string) (string, error) {
	if s.Provider == nil {
		return path, nil
	}
	has := func(id string) bool {
		for _, op := range s.Operations {
			if op.ID == id {
				return true
			}
		}
		return false
	}
	switch s.Provider.ID {
	case modelapi.ProviderAzureOpenAI:
		switch wire {
		case WireOpenAIChat:
			if has("azure.v1.chat-completions") {
				return "/openai/v1/chat/completions", nil
			}
			if has("azure.deployments.chat-completions") {
				return "/openai/deployments/" + native + "/chat/completions", nil
			}
			return "", fmt.Errorf("azure-openai surface %q installs no chat-completions operation", s.ID)
		case WireOpenAICompletions:
			if has("azure.v1.completions") {
				return "/openai/deployments/" + native + "/completions", nil
			}
			return "", fmt.Errorf("azure-openai surface %q installs no completions operation", s.ID)
		case WireOpenAIResponses:
			if has("azure.v1.responses") {
				return "/openai/v1/responses", nil
			}
			return "", fmt.Errorf("azure-openai surface %q installs no responses operation", s.ID)
		case WireOpenAIEmbeddings:
			if has("azure.v1.embeddings") {
				return "/openai/v1/embeddings", nil
			}
			if has("azure.deployments.embeddings") {
				return "/openai/deployments/" + native + "/embeddings", nil
			}
			return "", fmt.Errorf("azure-openai surface %q installs no embeddings operation", s.ID)
		case WireAnthropic:
			if path != "/v1/messages" && path != "/anthropic/v1/messages" {
				return "", fmt.Errorf("azure-openai surface %q does not support %s", s.ID, path)
			}
			if has(modelapi.AzureAnthropicMessagesOperation) {
				return "/anthropic/v1/messages", nil
			}
			return "", fmt.Errorf("azure-openai surface %q installs no anthropic messages operation", s.ID)
		}
	case modelapi.ProviderOpenAICompatible:
		base := s.Provider.BasePath
		if base == "" {
			base = "/v1"
		}
		switch wire {
		case WireOpenAIChat:
			return base + "/chat/completions", nil
		case WireOpenAICompletions:
			return base + "/completions", nil
		}
	}
	return path, nil
}

// accessPointWireSample is a representative client path for a wire, with the
// native model substituted where the path carries it.
func accessPointWireSample(wire, native string) string {
	switch wire {
	case WireGenAI:
		return "/v1beta/models/" + native + ":generateContent"
	case WireBusinessAICode:
		return "/v1beta/projects/probe/locations/global:generateContent"
	case WireCloudCodePA:
		return "/v1internal:generateContent"
	case WireBedrockConverse:
		return "/model/" + native + "/converse"
	case WireBedrockInvoke:
		return "/model/" + native + "/invoke"
	case WireGeminiLive:
		return geminiLivePath
	}
	return strings.SplitN(accessPointWirePath(wire), "?", 2)[0]
}

// accessPointWireServes reports whether the surface's client facade accepts
// the wire for the native model, i.e. the surface installs an operation the
// wire translates to.
func accessPointWireServes(s modelapi.Surface, wire, native string) error {
	_, err := accessPointWireCall(s, wire, native, false)
	return err
}

// accessPointWireCall returns the method and path of the surface that a
// generation on the wire becomes, for a streamed one if stream is set.
func accessPointWireCall(s modelapi.Surface, wire, native string, stream bool) (surfaceCall, error) {
	if s.IsBusinessAICode() {
		has := func(id string) bool {
			for _, op := range s.Operations {
				if op.ID == id {
					return true
				}
			}
			return false
		}
		hasGen := has(modelapi.BusinessAICodeGenerateOperation)
		hasStream := has(modelapi.BusinessAICodeStreamGenerateOperation)
		switch wire {
		case WireGenAI:
			tier := ""
			if s.BusinessAICode != nil {
				if s.BusinessAICode.UserTier != "" {
					tier = s.BusinessAICode.UserTier
				} else if len(s.BusinessAICode.AllowedUserTiers) > 0 {
					tier = s.BusinessAICode.AllowedUserTiers[0]
				}
			}
			if tier == "" {
				return surfaceCall{}, fmt.Errorf("business_ai_code surface %q requires business_ai_code.user_tier or allowed_user_tiers to serve %s", s.ID, WireGenAI)
			}
			if !hasGen && !hasStream {
				return surfaceCall{}, fmt.Errorf("business_ai_code surface %q installs no generation operation", s.ID)
			}
			sample := "/v1beta/models/" + native + ":generateContent"
			if hasStream && (stream || !hasGen) {
				sample = "/v1beta/models/" + native + ":streamGenerateContent"
			}
			probeDoc := map[string]any{
				"contents": []map[string]any{{"role": "user", "parts": []map[string]any{{"text": "hi"}}}},
			}
			if s.BusinessAICode.UserTier == "" {
				probeDoc["entitlement"] = map[string]string{"userTier": tier}
			}
			probeBody, _ := json.Marshal(probeDoc)
			probe := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(probeBody))
			nativePath, _, err := clientNativePath(s, probe, sample)
			if err != nil {
				return surfaceCall{}, err
			}
			if _, _, ok := s.OperationFor(http.MethodPost, nativePath); !ok {
				return surfaceCall{}, fmt.Errorf("surface %q installs no operation for POST %s", s.ID, nativePath)
			}
			return surfaceCall{http.MethodPost, nativePath}, nil
		case WireBusinessAICode:
			if !hasGen && !hasStream {
				return surfaceCall{}, fmt.Errorf("business_ai_code surface %q installs no generation operation", s.ID)
			}
			if _, err := s.ModelID(native); err != nil {
				return surfaceCall{}, err
			}
			tier := ""
			if s.BusinessAICode != nil {
				if s.BusinessAICode.UserTier != "" {
					tier = s.BusinessAICode.UserTier
				} else if len(s.BusinessAICode.AllowedUserTiers) > 0 {
					tier = s.BusinessAICode.AllowedUserTiers[0]
				}
			}
			if tier == "" {
				return surfaceCall{}, fmt.Errorf("business_ai_code surface %q configures no user_tier or allowed_user_tiers", s.ID)
			}
			ver := s.APIVersion
			if ver == "" {
				ver = "v1beta"
			}
			proj := s.Project
			if proj == "" {
				proj = "probe"
			}
			loc := s.Location
			if loc == "" {
				loc = "global"
			}
			sample := "/" + ver + "/projects/" + proj + "/locations/" + loc + ":generateContent"
			if hasStream && (stream || !hasGen) {
				sample = "/" + ver + "/projects/" + proj + "/locations/" + loc + ":streamGenerateContent"
			}
			probeBody, _ := json.Marshal(map[string]any{
				"contents":    []map[string]any{{"role": "user", "parts": []map[string]any{{"text": "hi"}}}},
				"aicode":      map[string]string{"experience": native},
				"entitlement": map[string]string{"userTier": tier},
			})
			probe := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(probeBody))
			nativePath, _, err := clientNativePath(s, probe, sample)
			if err != nil {
				return surfaceCall{}, err
			}
			if _, _, ok := s.OperationFor(http.MethodPost, nativePath); !ok {
				return surfaceCall{}, fmt.Errorf("surface %q installs no operation for POST %s", s.ID, nativePath)
			}
			return surfaceCall{http.MethodPost, nativePath}, nil
		default:
			return surfaceCall{}, fmt.Errorf("business_ai_code surface %q does not serve %s", s.ID, wire)
		}
	}
	if s.IsCloudCodePA() {
		has := func(id string) bool {
			for _, op := range s.Operations {
				if op.ID == id {
					return true
				}
			}
			return false
		}
		hasGen := has(modelapi.CloudCodePAGenerateOperation)
		hasStream := has(modelapi.CloudCodePAStreamGenerateOperation)
		hasComplete := has(modelapi.CloudCodePACompleteCodeOperation)
		hasGenCode := has(modelapi.CloudCodePAGenerateCodeOperation)
		ver := s.APIVersion
		if ver == "" {
			ver = "v1internal"
		}
		switch wire {
		case WireGenAI:
			if !hasGen && !hasStream {
				return surfaceCall{}, fmt.Errorf("cloudcode_pa surface %q installs no generation operation", s.ID)
			}
			sample := "/v1beta/models/" + native + ":generateContent"
			if hasStream && (stream || !hasGen) {
				sample = "/v1beta/models/" + native + ":streamGenerateContent"
			}
			probeBody, _ := json.Marshal(map[string]any{
				"contents": []map[string]any{{"role": "user", "parts": []map[string]any{{"text": "hi"}}}},
			})
			probe := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(probeBody))
			nativePath, _, err := clientNativePath(s, probe, sample)
			if err != nil {
				return surfaceCall{}, err
			}
			if _, _, ok := s.OperationFor(http.MethodPost, nativePath); !ok {
				return surfaceCall{}, fmt.Errorf("surface %q installs no operation for POST %s", s.ID, nativePath)
			}
			return surfaceCall{http.MethodPost, nativePath}, nil
		case WireCloudCodePA:
			if !hasGen && !hasStream && !hasComplete && !hasGenCode {
				return surfaceCall{}, fmt.Errorf("cloudcode_pa surface %q installs no inference operation", s.ID)
			}
			if _, err := s.ModelID(native); err != nil {
				return surfaceCall{}, err
			}
			var verb string
			var probeDoc map[string]any
			switch {
			case hasGen && !(stream && hasStream):
				verb = "generateContent"
				probeDoc = map[string]any{"model": native, "request": map[string]any{"contents": []map[string]any{{"role": "user", "parts": []map[string]any{{"text": "hi"}}}}}}
			case hasStream:
				verb = "streamGenerateContent"
				probeDoc = map[string]any{"model": native, "request": map[string]any{"contents": []map[string]any{{"role": "user", "parts": []map[string]any{{"text": "hi"}}}}}}
			case hasComplete:
				verb = "completeCode"
				probeDoc = map[string]any{"model": native, "prefix": "hi"}
			default:
				verb = "generateCode"
				probeDoc = map[string]any{"model": native, "prompt": "hi"}
			}
			probeBody, _ := json.Marshal(probeDoc)
			probe := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(probeBody))
			nativePath, _, err := clientNativePath(s, probe, "/"+ver+":"+verb)
			if err != nil {
				return surfaceCall{}, err
			}
			if _, _, ok := s.OperationFor(http.MethodPost, nativePath); !ok {
				return surfaceCall{}, fmt.Errorf("surface %q installs no operation for POST %s", s.ID, nativePath)
			}
			return surfaceCall{http.MethodPost, nativePath}, nil
		default:
			return surfaceCall{}, fmt.Errorf("cloudcode_pa surface %q does not serve %s", s.ID, wire)
		}
	}
	method := http.MethodPost
	if accessPointWebSocket(wire) {
		method = http.MethodGet
	}
	sample, document := accessPointWireSample(wire, native), `{"model":"probe"}`
	if stream {
		sample, document = accessPointStreamSample(sample), `{"model":"probe","stream":true}`
	}
	path, err := accessPointFacadePath(s, wire, native, sample)
	var nativePath string
	if err == nil {
		probe := httptest.NewRequest(method, "/", strings.NewReader(document))
		nativePath, _, err = clientNativePath(s, probe, path)
		nativePath = strings.SplitN(nativePath, "?", 2)[0]
		// A provider surface serves only the operations it installs: the
		// media and completions client paths are well formed for an OpenAI surface
		// that installs chat or responses alone, so check the install.
		if err == nil && s.Provider != nil && (wire == WireOpenAIImages || wire == WireOpenAIAudio || wire == WireOpenAICompletions) {
			if _, _, ok := s.OperationFor(method, nativePath); !ok {
				err = fmt.Errorf("surface %q installs no operation for %s %s", s.ID, method, nativePath)
			}
		}
	}
	return surfaceCall{method, nativePath}, err
}

type surfaceCall struct{ method, path string }

// accessPointStreamSample is the path of a wire that names streaming in the
// path. The other wires name it in the body.
func accessPointStreamSample(sample string) string {
	for plain, streamed := range map[string]string{":generateContent": ":streamGenerateContent", "/converse": "/converse-stream", "/invoke": "/invoke-with-response-stream"} {
		if before, ok := strings.CutSuffix(sample, plain); ok {
			return before + streamed
		}
	}
	return sample
}

func accessPointBridgeServes(s modelapi.Surface, native string) error {
	path, err := accessPointFacadePath(s, WireAnthropic, native, "/v1/messages")
	if err != nil {
		return err
	}
	probeBody, _ := json.Marshal(map[string]any{
		"model":      native,
		"max_tokens": 1,
		"messages":   []map[string]any{{"role": "user", "content": "hi"}},
	})
	probe := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(probeBody))
	nativePath, _, err := clientNativePath(s, probe, path)
	if err != nil {
		return err
	}
	if len(s.Operations) > 0 {
		if _, _, ok := s.OperationFor(http.MethodPost, strings.SplitN(nativePath, "?", 2)[0]); !ok {
			return fmt.Errorf("surface %q installs no operation for POST %s", s.ID, nativePath)
		}
	}
	return nil
}

// accessPointServedWires lists the wires that reach the surface's protocol
// and that its installed operations can serve for the native model. A
// protocol can reach a wire the surface does not install (for example the
// image wire of a chat-only OpenAI-compatible surface); such wires are left
// out, so discovery never advertises an endpoint that refuses every request.
func accessPointServedWires(s modelapi.Surface, native string) []string {
	out := []string{}
	for _, wire := range accessPointWireProtocols(s.Protocol) {
		if accessPointWireServes(s, wire, native) == nil {
			out = append(out, wire)
		}
	}
	return out
}

// accessPointSurfaceServes reports whether at least one wire that reaches the
// surface is accepted by its client facade for the given native model. It is
// the save-time counterpart of the translation done per request, so a model
// that could never be served is rejected when the access point is saved.
func accessPointSurfaceServes(s modelapi.Surface, native string) error {
	var last error
	for _, wire := range accessPointWireProtocols(s.Protocol) {
		err := accessPointWireServes(s, wire, native)
		if err == nil {
			return nil
		}
		last = err
	}
	if last == nil {
		last = fmt.Errorf("no access-point wire protocol reaches protocol %q", s.Protocol)
	}
	return last
}
