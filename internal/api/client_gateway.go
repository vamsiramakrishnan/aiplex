package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

var (
	genaiClientPath               = regexp.MustCompile(`^/v1beta/models/([A-Za-z0-9._@-]+):(generateContent|streamGenerateContent|countTokens|embedContent|batchEmbedContents)$`)
	baicClientLocationPath        = regexp.MustCompile(`^/(v[0-9][A-Za-z0-9._-]{0,31})/projects/([A-Za-z0-9._-]+)/locations/[a-z0-9-]+:(generateContent|streamGenerateContent|queryConfig|fetchQuotaStatus|fetchConfig|selfAssignLicense|sendTelemetry)$`)
	baicClientGlobalPath          = regexp.MustCompile(`^/(v[0-9][A-Za-z0-9._-]{0,31}):(fetchLicenses|sendTelemetry)$`)
	cloudCodePAClientPath         = regexp.MustCompile(`^/(v[0-9][A-Za-z0-9._-]{0,31}):(generateContent|streamGenerateContent|completeCode|generateCode|countTokens|loadCodeAssist|onboardUser|retrieveUserQuota|recordCodeAssistMetrics)$`)
	azureCompletionsDeploymentRef = regexp.MustCompile(`^/openai/deployments/([A-Za-z0-9._:@-]+)/completions$`)
)

type clientPathError struct {
	status  int
	code    string
	message string
}

func (e *clientPathError) Error() string { return e.message }

func classifyBusinessAICodeTranslateError(err error) (int, string) {
	var withStatus interface{ HTTPStatus() int }
	if errors.As(err, &withStatus) {
		st := withStatus.HTTPStatus()
		if st == http.StatusForbidden {
			return http.StatusForbidden, "FORBIDDEN"
		}
		return st, "INVALID_REQUEST"
	}
	msg := err.Error()
	switch msg {
	case "model is not allowed":
		return http.StatusForbidden, "MODEL_NOT_ALLOWED"
	case "business_ai_code entitlement configuration missing",
		"entitlement.userTier is required",
		"invalid entitlement.userTier",
		"entitlement.userTier does not match pinned surface user_tier",
		"entitlement.userTier is not allowed by surface",
		"ambiguous security field spelling",
		"body model differs from path model",
		"body project differs from surface project",
		"aicode.experience differs from path model":
		return http.StatusForbidden, "FORBIDDEN"
	}
	return http.StatusBadRequest, "INVALID_REQUEST"
}

// ClientGateway adapts only documented client wire paths to the configured
// Cloud surface. Authorization, ownership and server credentials stay in the
// native handler; no raw provider URL is exposed as a client gateway base.
func (h *ConnectedHandler) ClientGateway(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	r, release, ok := h.requireExecutionAdmission(w, r, tenant)
	if !ok {
		return
	}
	defer release()
	id := idParam(r)
	rec, e := h.Store.Get(r.Context(), tenant, "model-surface", id)
	if e != nil {
		resourceError(w, r, e)
		return
	}
	var connection ModelConnection
	if e = json.Unmarshal(rec.Spec, &connection); e != nil {
		resourceError(w, r, e)
		return
	}
	if connection.Surface.IsBusinessAICode() && accessPointCallFrom(r.Context()) == nil {
		r = h.captureManagedProcess(r)
	}
	local := strings.TrimPrefix(r.URL.Path, "/api/v1/llm/gateway/"+id)
	limit := effectiveSurfaceMaxBody(connection.Surface, h.maxModelBodyBytes())
	path, body, e := clientNativePathWithLimit(connection.Surface, r, local, limit)
	if e != nil {
		var cerr *clientPathError
		if errors.As(e, &cerr) {
			Error(w, r, cerr.status, cerr.code, cerr.message)
			return
		}
		Error(w, r, 400, "UNSUPPORTED_CLIENT_OPERATION", e.Error())
		return
	}
	ctx := r.Context()
	if connection.Surface.IsBusinessAICode() && genaiClientPath.MatchString(local) {
		ctx = modelapi.WithUnwrapBusinessAICodeResponse(ctx)
	}
	if connection.Surface.IsCloudCodePA() && genaiClientPath.MatchString(local) {
		ctx = modelapi.WithUnwrapCloudCodePAResponse(ctx)
	}
	cloned := r.Clone(ctx)
	copiedURL := *r.URL
	cloned.URL = &copiedURL
	cloned.URL.Path = "/api/v1/llm/native/" + id + path
	cloned.URL.RawPath = ""
	if body != nil {
		cloned.Body = io.NopCloser(bytes.NewReader(body))
		cloned.ContentLength = int64(len(body))
		cloned.Header = cloned.Header.Clone()
		cloned.Header.Del("Content-Length")
	}
	h.NativeModel(w, cloned)
}

func clientNativePath(s modelapi.Surface, r *http.Request, path string) (string, []byte, error) {
	return clientNativePathWithLimit(s, r, path, 8<<20)
}

func clientNativePathWithLimit(s modelapi.Surface, r *http.Request, path string, maxBody int64) (string, []byte, error) {
	if maxBody <= 0 {
		maxBody = 8 << 20
	}
	if strings.ContainsAny(path, "%\\\r\n") || strings.Contains(path, "..") {
		return "", nil, fmt.Errorf("invalid client path")
	}
	if s.IsCloudCodePA() {
		if match := genaiClientPath.FindStringSubmatch(path); match != nil {
			if r.Method != http.MethodPost {
				return "", nil, fmt.Errorf("GenAI operation unsupported by client facade")
			}
			if match[2] != "generateContent" && match[2] != "streamGenerateContent" {
				return "", nil, fmt.Errorf("GenAI operation %s is not supported on cloudcode_pa surfaces", match[2])
			}
			surfVer := s.APIVersion
			if surfVer == "" {
				surfVer = "v1internal"
			}
			nativePath := "/" + surfVer + ":" + match[2]
			if _, _, installed := s.OperationFor(r.Method, nativePath); !installed {
				return "", nil, &clientPathError{status: http.StatusNotFound, code: "UNSUPPORTED_OPERATION", message: "operation is not allowed by this surface"}
			}
			data, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
			if err != nil || int64(len(data)) > maxBody {
				return "", nil, &clientPathError{status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE", message: formatBodyLimitMessage(maxBody)}
			}
			translated, err := modelapi.TranslateGenAIToCloudCodePA(s, match[1], data)
			if err != nil {
				status, code := classifyBusinessAICodeTranslateError(err)
				return "", nil, &clientPathError{status: status, code: code, message: err.Error()}
			}
			return nativePath, translated, nil
		}
		if cm := cloudCodePAClientPath.FindStringSubmatch(path); cm != nil {
			if r.Method != http.MethodPost {
				return "", nil, fmt.Errorf("cloudcode_pa operation unsupported by client facade")
			}
			ver, verb := cm[1], cm[2]
			if ver == "v1main" || (s.APIVersion != "" && ver != s.APIVersion) || (s.APIVersion == "" && ver != "v1internal" && ver != "v1alpha" && ver != "v1beta") {
				return "", nil, &clientPathError{status: http.StatusNotFound, code: "UNSUPPORTED_OPERATION", message: "operation is not allowed by this surface"}
			}
			nativePath := "/" + ver + ":" + verb
			if _, _, installed := s.OperationFor(r.Method, nativePath); !installed {
				return "", nil, &clientPathError{status: http.StatusNotFound, code: "UNSUPPORTED_OPERATION", message: "operation is not allowed by this surface"}
			}
			return nativePath, nil, nil
		}
		return "", nil, fmt.Errorf("cloudcode_pa operation unsupported by client facade")
	}
	if s.Provider != nil && s.Provider.ID != "" {
		if r.Method == http.MethodPost {
			switch s.Provider.ID {
			case modelapi.ProviderOpenAI:
				if path == "/v1/completions" || path == "/completions" {
					if _, _, ok := s.OperationFor(http.MethodPost, "/v1/completions"); ok {
						return "/v1/completions", nil, nil
					}
				}
			case modelapi.ProviderAzureOpenAI:
				if azureCompletionsDeploymentRef.MatchString(path) {
					if _, _, ok := s.OperationFor(http.MethodPost, path); ok {
						return path, nil, nil
					}
				}
			case modelapi.ProviderOpenAICompatible:
				base := s.Provider.BasePath
				if base == "" {
					base = "/v1"
				}
				if path == base+"/completions" || path == "/completions" {
					native := base + "/completions"
					if _, _, ok := s.OperationFor(http.MethodPost, native); ok {
						return native, nil, nil
					}
				}
			}
		}
		return providerClientNativePath(s, r, path)
	}
	base := "/" + s.APIVersion + "/projects/" + s.Project + "/locations/" + s.Location
	if s.IsBusinessAICode() {
		if match := genaiClientPath.FindStringSubmatch(path); match != nil {
			if r.Method != http.MethodPost {
				return "", nil, fmt.Errorf("GenAI operation unsupported by client facade")
			}
			if match[2] != "generateContent" && match[2] != "streamGenerateContent" {
				return "", nil, fmt.Errorf("GenAI operation %s is not supported on business_ai_code surfaces", match[2])
			}
			nativePath := base + ":" + match[2]
			if _, _, installed := s.OperationFor(r.Method, nativePath); !installed {
				return "", nil, &clientPathError{status: http.StatusNotFound, code: "UNSUPPORTED_OPERATION", message: "operation is not allowed by this surface"}
			}
			data, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
			if err != nil || int64(len(data)) > maxBody {
				return "", nil, &clientPathError{status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE", message: formatBodyLimitMessage(maxBody)}
			}
			translated, err := modelapi.TranslateGenAIToBusinessAICode(s, match[1], data)
			if err != nil {
				status, code := classifyBusinessAICodeTranslateError(err)
				return "", nil, &clientPathError{status: status, code: code, message: err.Error()}
			}
			return nativePath, translated, nil
		}
		if locMatch := baicClientLocationPath.FindStringSubmatch(path); locMatch != nil && locMatch[2] != "." {
			ver, verb := locMatch[1], locMatch[3]
			if ver == "v1main" && (verb == "fetchConfig" || verb == "selfAssignLicense") {
				return "", nil, &clientPathError{status: http.StatusNotFound, code: "UNSUPPORTED_OPERATION", message: "operation is not allowed by this surface"}
			}
			nativePath := base + ":" + verb
			if _, _, installed := s.OperationFor(r.Method, nativePath); !installed {
				return "", nil, &clientPathError{status: http.StatusNotFound, code: "UNSUPPORTED_OPERATION", message: "operation is not allowed by this surface"}
			}
			return nativePath, nil, nil
		}
		if globMatch := baicClientGlobalPath.FindStringSubmatch(path); globMatch != nil && globMatch[1] != "v1main" {
			nativePath := "/" + s.APIVersion + ":" + globMatch[2]
			if _, _, installed := s.OperationFor(r.Method, nativePath); !installed {
				return "", nil, &clientPathError{status: http.StatusNotFound, code: "UNSUPPORTED_OPERATION", message: "operation is not allowed by this surface"}
			}
			return nativePath, nil, nil
		}
		return "", nil, fmt.Errorf("business_ai_code operation unsupported by client facade")
	}
	if path == "/ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent" && r.Method == http.MethodGet {
		// Vertex Live: the WebSocket path is fixed; the model is in setup.
		return path, nil, nil
	}
	switch s.Protocol {
	case "google-genai":
		match := genaiClientPath.FindStringSubmatch(path)
		if match == nil || r.Method != "POST" {
			return "", nil, fmt.Errorf("GenAI operation unsupported by client facade")
		}
		return base + "/publishers/" + s.Publisher + "/models/" + match[1] + ":" + match[2], nil, nil
	case "openai-chat":
		if r.Method != "POST" || (path != "/chat/completions" && path != "/v1/chat/completions") || s.Endpoint == "" {
			return "", nil, fmt.Errorf("chat-completions endpoint required")
		}
		return base + "/endpoints/" + s.Endpoint + "/chat/completions", nil, nil
	case "openai-responses":
		path = strings.TrimPrefix(path, "/v1")
		if s.Endpoint == "" || !(path == "/responses" || strings.HasPrefix(path, "/responses/")) {
			return "", nil, fmt.Errorf("Responses endpoint required")
		}
		return base + "/endpoints/" + s.Endpoint + path, nil, nil
	case "vertex-anthropic":
		if r.Method == http.MethodPost && path == "/v1/messages" && (s.Publisher == "" || s.Publisher == "anthropic") {
			if s.APIVersion == "" || s.Project == "" || s.Location == "" {
				return "", nil, fmt.Errorf("Vertex Anthropic surface requires api_version, project and location")
			}
			return translateVertexAnthropicMessagesBody(s, r, base, maxBody)
		}
		// Claude Code's Vertex client supplies the canonical project/model path.
		if !strings.HasPrefix(path, base+"/publishers/anthropic/models/") {
			return "", nil, fmt.Errorf("Vertex path must match configured project/location")
		}
		return path, nil, nil
	case "anthropic-messages":
		if s.Publisher != "anthropic" || r.Method != "POST" || path != "/v1/messages" {
			return "", nil, fmt.Errorf("Anthropic Messages requires an Anthropic Cloud surface")
		}
		if clientOperationReady(s, "anthropic.messages") {
			// An explicitly installed Messages operation keeps its native path,
			// body and headers. Only Vertex operations require a translated body.
			return path, nil, nil
		}
		return translateVertexAnthropicMessagesBody(s, r, base, maxBody)
	default:
		return "", nil, fmt.Errorf("client protocol requires an explicit adapter")
	}
}

func translateVertexAnthropicMessagesBody(s modelapi.Surface, r *http.Request, base string, maxBody int64) (string, []byte, error) {
	data, e := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if e != nil || int64(len(data)) > maxBody {
		return "", nil, &clientPathError{status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE", message: formatBodyLimitMessage(maxBody)}
	}
	if e = modelapi.ValidateJSON(data); e != nil {
		return "", nil, fmt.Errorf("invalid native JSON: %w", e)
	}
	var payload map[string]json.RawMessage
	if e = json.Unmarshal(data, &payload); e != nil {
		return "", nil, e
	}
	var model string
	if e = json.Unmarshal(payload["model"], &model); e != nil || !regexp.MustCompile(`^[A-Za-z0-9._@-]+$`).MatchString(model) {
		return "", nil, fmt.Errorf("model required")
	}
	delete(payload, "model")
	anthropicVer := "vertex-2023-10-16"
	if s.Provider != nil && s.Provider.AnthropicVersion != "" {
		anthropicVer = s.Provider.AnthropicVersion
	}
	encodedVer, err := json.Marshal(anthropicVer)
	if err != nil {
		return "", nil, err
	}
	payload["anthropic_version"] = json.RawMessage(encodedVer)
	method := "rawPredict"
	var stream bool
	if raw := payload["stream"]; raw != nil {
		if e = json.Unmarshal(raw, &stream); e != nil {
			return "", nil, fmt.Errorf("stream must be a boolean")
		}
	}
	if stream {
		method = "streamRawPredict"
	}
	body, e := json.Marshal(payload)
	return base + "/publishers/anthropic/models/" + url.PathEscape(model) + ":" + method, body, e
}
