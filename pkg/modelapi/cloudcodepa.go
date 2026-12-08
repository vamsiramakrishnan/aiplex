package modelapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Google Cloud Code PA API (cloudcode-pa.googleapis.com), which backs Code Assist
// / Gemini CLI / IDE code-completion, generation, onboarding, quota, and metrics
// endpoints over /{version}:{verb} (v1internal, v1alpha, v1beta).
const (
	ProtocolCloudCodePA = "google-cloudcode-pa"
	ProviderCloudCodePA = "google-cloudcode-pa"

	cloudCodePARef = "https://cloudcode-pa.googleapis.com"

	CloudCodePAGenerateOperation          = "cloudcodepa.generateContent"
	CloudCodePAStreamGenerateOperation    = "cloudcodepa.streamGenerateContent"
	CloudCodePACompleteCodeOperation      = "cloudcodepa.completeCode"
	CloudCodePAGenerateCodeOperation      = "cloudcodepa.generateCode"
	CloudCodePACountTokensOperation       = "cloudcodepa.countTokens"
	CloudCodePALoadCodeAssistOperation    = "cloudcodepa.loadCodeAssist"
	CloudCodePAOnboardUserOperation       = "cloudcodepa.onboardUser"
	CloudCodePARetrieveUserQuotaOperation = "cloudcodepa.retrieveUserQuota"
	CloudCodePARecordMetricsOperation     = "cloudcodepa.recordCodeAssistMetrics"
)

// CloudCodePAConfig configures operator-pinned User-Agent handling on a
// Google Cloud Code PA surface.
type CloudCodePAConfig struct {
	ClientUserAgent            string `json:"client_user_agent,omitempty"`
	UserAgentPolicy            string `json:"user_agent_policy,omitempty"`
	RequiredUserAgentSubstring string `json:"required_user_agent_substring,omitempty"`
}

func cloneCloudCodePA(in *CloudCodePAConfig) *CloudCodePAConfig {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

// IsCloudCodePA reports whether s is a Google Cloud Code PA surface.
func (s Surface) IsCloudCodePA() bool {
	return s.Protocol == ProtocolCloudCodePA
}

// CloudCodePAOperations returns the Cloud Code PA API operation catalog.
func CloudCodePAOperations() []Operation {
	return []Operation{
		{ID: CloudCodePAGenerateOperation, Method: http.MethodPost, Path: "/{version}:generateContent", Transport: HTTP, Action: Invoke, SourceURL: cloudCodePARef},
		{ID: CloudCodePAStreamGenerateOperation, Method: http.MethodPost, Path: "/{version}:streamGenerateContent", Transport: SSE, Action: Invoke, SourceURL: cloudCodePARef},
		{ID: CloudCodePACompleteCodeOperation, Method: http.MethodPost, Path: "/{version}:completeCode", Transport: HTTP, Action: Invoke, SourceURL: cloudCodePARef},
		{ID: CloudCodePAGenerateCodeOperation, Method: http.MethodPost, Path: "/{version}:generateCode", Transport: HTTP, Action: Invoke, SourceURL: cloudCodePARef},
		{ID: CloudCodePACountTokensOperation, Method: http.MethodPost, Path: "/{version}:countTokens", Transport: HTTP, Action: Read, SourceURL: cloudCodePARef},
		{ID: CloudCodePALoadCodeAssistOperation, Method: http.MethodPost, Path: "/{version}:loadCodeAssist", Transport: HTTP, Action: Read, SourceURL: cloudCodePARef},
		{ID: CloudCodePAOnboardUserOperation, Method: http.MethodPost, Path: "/{version}:onboardUser", Transport: HTTP, Action: Invoke, SourceURL: cloudCodePARef},
		{ID: CloudCodePARetrieveUserQuotaOperation, Method: http.MethodPost, Path: "/{version}:retrieveUserQuota", Transport: HTTP, Action: Read, SourceURL: cloudCodePARef},
		{ID: CloudCodePARecordMetricsOperation, Method: http.MethodPost, Path: "/{version}:recordCodeAssistMetrics", Transport: HTTP, Action: Invoke, SourceURL: cloudCodePARef},
	}
}

func isCloudCodePAOperationID(id string) bool {
	return strings.HasPrefix(id, "cloudcodepa.")
}

func isCloudCodePAGenerationOrCode(op Operation) bool {
	switch op.ID {
	case CloudCodePAGenerateOperation, CloudCodePAStreamGenerateOperation, CloudCodePACompleteCodeOperation, CloudCodePAGenerateCodeOperation:
		return true
	}
	return false
}

// IsCloudCodePAControlOperation reports whether opID is a stateless Cloud Code PA
// token-count, onboarding, quota, or metrics operation rather than a metered
// generation or code-completion operation.
func IsCloudCodePAControlOperation(opID string) bool {
	switch opID {
	case CloudCodePACountTokensOperation,
		CloudCodePALoadCodeAssistOperation,
		CloudCodePAOnboardUserOperation,
		CloudCodePARetrieveUserQuotaOperation,
		CloudCodePARecordMetricsOperation:
		return true
	}
	return false
}

func isCloudCodePAStatelessNoUsage(op Operation) bool {
	return IsCloudCodePAControlOperation(op.ID)
}

func validateUserAgentPolicyConfig(prefix, clientUA, policy, reqSub string) error {
	if clientUA != "" {
		if !validHeaderToken(clientUA) || strings.TrimSpace(clientUA) == "" {
			return fmt.Errorf("invalid %s client_user_agent", prefix)
		}
	}
	if reqSub != "" {
		if !validHeaderToken(reqSub) || strings.TrimSpace(reqSub) == "" {
			return fmt.Errorf("invalid %s required_user_agent_substring", prefix)
		}
	}
	switch policy {
	case "":
		if clientUA == "" && reqSub != "" {
			return fmt.Errorf("%s required_user_agent_substring requires client_user_agent", prefix)
		}
	case UserAgentPolicyPassthrough:
		if reqSub != "" {
			return fmt.Errorf("%s required_user_agent_substring cannot be set with user_agent_policy %q", prefix, UserAgentPolicyPassthrough)
		}
	case UserAgentPolicyDefault:
		if clientUA == "" {
			return fmt.Errorf("%s user_agent_policy %q requires client_user_agent", prefix, UserAgentPolicyDefault)
		}
	case UserAgentPolicyOverride:
		if clientUA == "" {
			return fmt.Errorf("%s user_agent_policy %q requires client_user_agent", prefix, UserAgentPolicyOverride)
		}
		if reqSub != "" {
			return fmt.Errorf("%s required_user_agent_substring cannot be set with user_agent_policy %q", prefix, UserAgentPolicyOverride)
		}
	case UserAgentPolicyRequireSubstring:
		if clientUA == "" {
			return fmt.Errorf("%s user_agent_policy %q requires client_user_agent", prefix, UserAgentPolicyRequireSubstring)
		}
		if reqSub == "" {
			return fmt.Errorf("%s user_agent_policy %q requires required_user_agent_substring", prefix, UserAgentPolicyRequireSubstring)
		}
	default:
		return fmt.Errorf("unsupported %s user_agent_policy %q", prefix, policy)
	}
	return nil
}

func validCloudCodePAAPIVersion(v string) bool {
	switch v {
	case "v1internal", "v1alpha", "v1beta":
		return true
	}
	return false
}

func (s Surface) validateCloudCodePA() error {
	if s.Provider != nil || s.IsBusinessAICode() {
		return fmt.Errorf("cloud_code_pa surface cannot be combined with business_ai_code or provider")
	}
	if s.Protocol != ProtocolCloudCodePA {
		return fmt.Errorf("cloud_code_pa requires protocol %q", ProtocolCloudCodePA)
	}
	if !validSegment(s.ID) || !validSegment(s.Project) {
		return fmt.Errorf("cloud_code_pa surface requires valid id and project")
	}
	if s.Location != "" && !validLocationToken(s.Location) {
		return fmt.Errorf("invalid cloud_code_pa location %q", s.Location)
	}
	if !validCloudCodePAAPIVersion(s.APIVersion) {
		return fmt.Errorf("unsupported cloud_code_pa api_version %q", s.APIVersion)
	}
	if s.Publisher != "" || s.Endpoint != "" {
		return fmt.Errorf("cloud_code_pa surface does not use publisher or endpoint")
	}
	if _, err := validateSurfaceOrigin(s.Origin); err != nil {
		return err
	}
	for _, prefix := range s.DataPrefixes {
		if _, err := normalizeDataURI(prefix); err != nil {
			return fmt.Errorf("invalid Cloud Storage data prefix: %w", err)
		}
	}
	seenModels := map[string]bool{}
	for _, m := range s.Models {
		if !validBusinessAICodeModel(m) || seenModels[m] {
			return fmt.Errorf("invalid or duplicate cloud_code_pa model identifier %q", m)
		}
		seenModels[m] = true
	}
	if len(s.Agents) > 0 {
		return fmt.Errorf("cloud_code_pa surface does not configure agents")
	}
	if s.CloudCodePA != nil {
		if err := validateUserAgentPolicyConfig("cloud_code_pa", s.CloudCodePA.ClientUserAgent, s.CloudCodePA.UserAgentPolicy, s.CloudCodePA.RequiredUserAgentSubstring); err != nil {
			return err
		}
	}
	if len(s.Operations) == 0 {
		return fmt.Errorf("surface has no allowed operations")
	}
	catalog := map[string]Operation{}
	for _, op := range CloudCodePAOperations() {
		catalog[op.ID] = op
	}
	seen := map[string]bool{}
	hasModelOp := false
	for _, o := range s.Operations {
		canonical, ok := catalog[o.ID]
		if !ok || seen[o.ID] {
			return fmt.Errorf("invalid or duplicate cloud_code_pa operation %q", o.ID)
		}
		seen[o.ID] = true
		if o.Method != canonical.Method || o.Path != canonical.Path || o.Transport != canonical.Transport || o.Action != canonical.Action || o.Stateful != canonical.Stateful || o.ResourceKind != canonical.ResourceKind {
			return fmt.Errorf("cloud_code_pa operation %q does not match its canonical contract", o.ID)
		}
		if isCloudCodePAGenerationOrCode(o) {
			hasModelOp = true
		}
	}
	if hasModelOp && len(s.Models) == 0 {
		return fmt.Errorf("cloud_code_pa generation and code operations require allowed models")
	}
	return nil
}

// TranslateGenAIToCloudCodePA converts a standard Google GenAI
// generateContent / streamGenerateContent JSON request body and path-selected
// model into a Cloud Code PA {"model": model, "project": s.Project, "request": {...}}
// envelope with camelCase normalization and strict field allowlisting.
func TranslateGenAIToCloudCodePA(s Surface, model string, body []byte) ([]byte, error) {
	if !s.IsCloudCodePA() {
		return nil, fmt.Errorf("surface %q is not a cloud_code_pa surface", s.ID)
	}
	g := Gateway{surface: s}
	if !g.allowedModel(model) {
		return nil, &providerRequestError{status: http.StatusForbidden, code: "MODEL_NOT_ALLOWED", message: "model is not allowed"}
	}
	if err := validateJSON(body); err != nil {
		return nil, badRequest("invalid native JSON: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		return nil, badRequest("JSON object required")
	}
	for key := range doc {
		for _, reserved := range []string{"model", "project", "request", "user_prompt_id", "userPromptId", "contents", "systemInstruction", "system_instruction", "tools", "toolConfig", "tool_config", "generationConfig", "generation_config", "safetySettings", "safety_settings", "labels", "cachedContent", "cached_content"} {
			if strings.EqualFold(key, reserved) && key != reserved {
				return nil, forbidden("ambiguous security field spelling")
			}
		}
	}
	if rawModel := doc["model"]; rawModel != nil && !bytes.Equal(bytes.TrimSpace(rawModel), []byte("null")) {
		var m string
		if json.Unmarshal(rawModel, &m) != nil || geminiModelName(m) != model {
			return nil, forbidden("body model differs from path model")
		}
	}
	if rawProj := doc["project"]; rawProj != nil && !bytes.Equal(bytes.TrimSpace(rawProj), []byte("null")) {
		var proj string
		if json.Unmarshal(rawProj, &proj) != nil || proj != s.Project {
			return nil, forbidden("body project differs from surface project")
		}
	}
	req := map[string]json.RawMessage{}
	copyPair := func(camel, snake string) error {
		cRaw, hasC := doc[camel]
		sRaw, hasS := doc[snake]
		if hasC && hasS {
			return badRequest("conflicting %s and %s", camel, snake)
		}
		if hasC {
			req[camel] = cRaw
		} else if hasS {
			req[camel] = sRaw
		}
		return nil
	}
	var userPromptID json.RawMessage
	for key := range doc {
		switch key {
		case "contents", "tools", "labels":
			req[key] = doc[key]
		case "systemInstruction", "system_instruction", "toolConfig", "tool_config", "generationConfig", "generation_config":
		case "user_prompt_id":
			if !bytes.Equal(bytes.TrimSpace(doc[key]), []byte("null")) {
				var id string
				if json.Unmarshal(doc[key], &id) != nil || !validHeaderToken(id) || strings.TrimSpace(id) == "" || len(id) > 256 {
					return nil, badRequest("invalid user_prompt_id")
				}
				userPromptID = doc[key]
			}
		case "model", "project", "safetySettings", "safety_settings":
			// Stripped or replaced in envelope below.
		default:
			return nil, badRequest("unsupported cloud_code_pa request field %q", key)
		}
	}
	if err := copyPair("systemInstruction", "system_instruction"); err != nil {
		return nil, err
	}
	if err := copyPair("toolConfig", "tool_config"); err != nil {
		return nil, err
	}
	if err := copyPair("generationConfig", "generation_config"); err != nil {
		return nil, err
	}
	if !validJSONArrayField(req["contents"]) {
		return nil, badRequest("contents is required")
	}
	reqJSON, err := json.Marshal(req)
	if err != nil {
		return nil, badRequest("invalid request body")
	}
	modelJSON, _ := json.Marshal(model)
	projJSON, _ := json.Marshal(s.Project)
	out := map[string]json.RawMessage{
		"model":   modelJSON,
		"project": projJSON,
		"request": reqJSON,
	}
	if userPromptID != nil {
		out["user_prompt_id"] = userPromptID
	}
	return json.Marshal(out)
}

func (g *Gateway) validateCloudCodePABody(op Operation, metadata *Metadata, body []byte) ([]byte, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, badRequest("request body is required")
	}
	if err := validateJSON(body); err != nil {
		return nil, badRequest("invalid native JSON: %v", err)
	}
	if err := g.validateDataURIs(body, metadata); err != nil {
		return nil, forbidden(err.Error())
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		return nil, badRequest("JSON object required")
	}

	switch op.ID {
	case CloudCodePAGenerateOperation, CloudCodePAStreamGenerateOperation:
		return g.validateCloudCodePAGenerateEnvelope(metadata, body, doc)
	case CloudCodePACompleteCodeOperation, CloudCodePAGenerateCodeOperation:
		return g.validateCloudCodePACodeBody(op, metadata, body, doc)
	default:
		return g.validateCloudCodePAControlBody(op, metadata, body, doc)
	}
}

func (g *Gateway) validateCloudCodePAGenerateEnvelope(metadata *Metadata, body []byte, doc map[string]json.RawMessage) ([]byte, error) {
	for key := range doc {
		for _, reserved := range []string{"model", "project", "user_prompt_id", "userPromptId", "request", "contents", "systemInstruction", "system_instruction", "tools", "toolConfig", "tool_config", "generationConfig", "generation_config", "labels", "cachedContent", "cached_content", "safetySettings", "safety_settings"} {
			if strings.EqualFold(key, reserved) && key != reserved {
				return nil, forbidden("ambiguous security field spelling")
			}
		}
	}
	for key := range doc {
		switch key {
		case "model", "project", "user_prompt_id", "request":
		default:
			return nil, badRequest("unsupported cloud_code_pa request field %q", key)
		}
	}
	rawModel := doc["model"]
	if rawModel == nil || bytes.Equal(bytes.TrimSpace(rawModel), []byte("null")) {
		return nil, badRequest("model is required")
	}
	var model string
	if json.Unmarshal(rawModel, &model) != nil || strings.TrimSpace(model) == "" {
		return nil, badRequest("model must be a non-empty string")
	}
	if !g.allowedModel(model) {
		return nil, &providerRequestError{status: http.StatusForbidden, code: "MODEL_NOT_ALLOWED", message: "model is not allowed"}
	}
	if metadata.Model != "" && metadata.Model != model {
		return nil, forbidden("model differs from bound model")
	}
	metadata.Model = model

	needRewrite := false
	if rawProj := doc["project"]; rawProj != nil && !bytes.Equal(bytes.TrimSpace(rawProj), []byte("null")) {
		var proj string
		if json.Unmarshal(rawProj, &proj) != nil || strings.TrimSpace(proj) == "" {
			return nil, badRequest("project must be a non-empty string")
		}
		if proj != g.surface.Project {
			return nil, forbidden("project does not match surface project")
		}
	} else {
		needRewrite = true
	}

	if rawPromptID := doc["user_prompt_id"]; rawPromptID != nil && !bytes.Equal(bytes.TrimSpace(rawPromptID), []byte("null")) {
		var id string
		if json.Unmarshal(rawPromptID, &id) != nil || !validHeaderToken(id) || strings.TrimSpace(id) == "" || len(id) > 256 {
			return nil, badRequest("invalid user_prompt_id")
		}
	}

	rawReq := doc["request"]
	if rawReq == nil || bytes.Equal(bytes.TrimSpace(rawReq), []byte("null")) {
		return nil, badRequest("request object is required")
	}
	var inner map[string]json.RawMessage
	if json.Unmarshal(rawReq, &inner) != nil || inner == nil {
		return nil, badRequest("request must be a JSON object")
	}
	for key := range inner {
		for _, reserved := range []string{"model", "project", "contents", "systemInstruction", "system_instruction", "tools", "toolConfig", "tool_config", "generationConfig", "generation_config", "labels", "cachedContent", "cached_content", "safetySettings", "safety_settings"} {
			if strings.EqualFold(key, reserved) && key != reserved {
				return nil, forbidden("ambiguous security field spelling")
			}
		}
	}

	outInner := map[string]json.RawMessage{}
	copyPair := func(camel, snake string) error {
		cRaw, hasC := inner[camel]
		sRaw, hasS := inner[snake]
		if hasC && hasS {
			return badRequest("conflicting %s and %s", camel, snake)
		}
		if hasC {
			outInner[camel] = cRaw
		} else if hasS {
			outInner[camel] = sRaw
			needRewrite = true
		}
		return nil
	}
	for key := range inner {
		switch key {
		case "contents", "tools", "labels":
			if key == "labels" && !bytes.Equal(bytes.TrimSpace(inner[key]), []byte("null")) {
				var labels map[string]string
				if json.Unmarshal(inner[key], &labels) != nil {
					return nil, badRequest("labels must be a string map")
				}
			}
			outInner[key] = inner[key]
		case "systemInstruction", "system_instruction", "toolConfig", "tool_config", "generationConfig", "generation_config":
		default:
			return nil, badRequest("unsupported cloud_code_pa inner request field %q", key)
		}
	}
	if err := copyPair("systemInstruction", "system_instruction"); err != nil {
		return nil, err
	}
	if err := copyPair("toolConfig", "tool_config"); err != nil {
		return nil, err
	}
	if err := copyPair("generationConfig", "generation_config"); err != nil {
		return nil, err
	}
	if !validJSONArrayField(outInner["contents"]) {
		return nil, badRequest("request.contents is required")
	}
	if !needRewrite {
		return body, nil
	}
	projJSON, _ := json.Marshal(g.surface.Project)
	reqJSON, err := json.Marshal(outInner)
	if err != nil {
		return nil, badRequest("invalid request body")
	}
	out := map[string]json.RawMessage{
		"model":   doc["model"],
		"project": projJSON,
		"request": reqJSON,
	}
	if rawPromptID := doc["user_prompt_id"]; rawPromptID != nil {
		out["user_prompt_id"] = rawPromptID
	}
	normalized, err := json.Marshal(out)
	if err != nil {
		return nil, badRequest("invalid request body")
	}
	return normalized, nil
}

func (g *Gateway) validateCloudCodePACodeBody(op Operation, metadata *Metadata, body []byte, doc map[string]json.RawMessage) ([]byte, error) {
	for key := range doc {
		for _, reserved := range []string{
			"model", "project", "user_prompt_id", "userPromptId",
			"prefix", "suffix", "prompt", "contents",
			"file_path", "filePath", "language",
			"generationConfig", "generation_config",
			"systemInstruction", "system_instruction",
			"tools", "toolConfig", "tool_config", "labels",
			"metadata", "additional_context", "additionalContext",
			"completion_config", "completionConfig",
			"cachedContent", "cached_content", "safetySettings", "safety_settings", "request",
		} {
			if strings.EqualFold(key, reserved) && key != reserved {
				return nil, forbidden("ambiguous security field spelling")
			}
		}
	}

	needRewrite := false
	model := ""
	if rawModel := doc["model"]; rawModel != nil && !bytes.Equal(bytes.TrimSpace(rawModel), []byte("null")) {
		if json.Unmarshal(rawModel, &model) != nil || strings.TrimSpace(model) == "" {
			return nil, badRequest("model must be a non-empty string")
		}
		if !g.allowedModel(model) {
			return nil, &providerRequestError{status: http.StatusForbidden, code: "MODEL_NOT_ALLOWED", message: "model is not allowed"}
		}
		if metadata.Model != "" && metadata.Model != model {
			return nil, forbidden("model differs from bound model")
		}
	} else {
		if len(g.surface.Models) != 1 {
			return nil, badRequest("model is required")
		}
		model = g.surface.Models[0]
		needRewrite = true
	}
	metadata.Model = model

	if rawProj := doc["project"]; rawProj != nil && !bytes.Equal(bytes.TrimSpace(rawProj), []byte("null")) {
		var proj string
		if json.Unmarshal(rawProj, &proj) != nil || strings.TrimSpace(proj) == "" {
			return nil, badRequest("project must be a non-empty string")
		}
		if proj != g.surface.Project {
			return nil, forbidden("project does not match surface project")
		}
	} else {
		needRewrite = true
	}

	out := map[string]json.RawMessage{}
	copyPair := func(camel, snake string, requireObject bool) error {
		cRaw, hasC := doc[camel]
		sRaw, hasS := doc[snake]
		if hasC && hasS {
			return badRequest("conflicting %s and %s", camel, snake)
		}
		raw := cRaw
		if hasS {
			raw = sRaw
			needRewrite = true
		}
		if raw != nil && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) && requireObject {
			var obj map[string]json.RawMessage
			if json.Unmarshal(raw, &obj) != nil || obj == nil {
				return badRequest("%s must be a JSON object", camel)
			}
		}
		if raw != nil {
			out[camel] = raw
		}
		return nil
	}

	hasInput := false
	for key, raw := range doc {
		switch key {
		case "model", "project":
			out[key] = raw
		case "prefix", "suffix", "prompt":
			if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				var s string
				if json.Unmarshal(raw, &s) != nil {
					return nil, badRequest("%s must be a string", key)
				}
				if key == "prefix" || key == "prompt" {
					hasInput = true
				}
			}
			out[key] = raw
		case "language":
			if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				var s string
				if json.Unmarshal(raw, &s) != nil || len(s) > 128 || !validHeaderToken(s) {
					return nil, badRequest("invalid language")
				}
			}
			out[key] = raw
		case "user_prompt_id":
			if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				var s string
				if json.Unmarshal(raw, &s) != nil || !validHeaderToken(s) || strings.TrimSpace(s) == "" || len(s) > 256 {
					return nil, badRequest("invalid user_prompt_id")
				}
			}
			out[key] = raw
		case "file_path", "filePath":
			if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				var s string
				if json.Unmarshal(raw, &s) != nil || len(s) > 4096 || strings.ContainsRune(s, '\x00') {
					return nil, badRequest("invalid %s", key)
				}
			}
			out[key] = raw
		case "contents":
			if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				if !validJSONArrayField(raw) {
					return nil, badRequest("contents must be a JSON array")
				}
				hasInput = true
			}
			out[key] = raw
		case "tools":
			if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) && !validJSONArrayField(raw) {
				return nil, badRequest("tools must be a JSON array")
			}
			out[key] = raw
		case "labels":
			if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				var labels map[string]string
				if json.Unmarshal(raw, &labels) != nil {
					return nil, badRequest("labels must be a string map")
				}
			}
			out[key] = raw
		case "metadata":
			if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				var obj map[string]json.RawMessage
				if json.Unmarshal(raw, &obj) != nil || obj == nil {
					return nil, badRequest("metadata must be a JSON object")
				}
			}
			out[key] = raw
		case "generationConfig", "generation_config", "systemInstruction", "system_instruction", "toolConfig", "tool_config", "completion_config", "completionConfig", "additional_context", "additionalContext":
			// Handled below.
		default:
			return nil, badRequest("unsupported %s field %q", op.ID, key)
		}
	}

	if doc["file_path"] != nil && doc["filePath"] != nil {
		return nil, badRequest("conflicting file_path and filePath")
	}
	if err := copyPair("generationConfig", "generation_config", true); err != nil {
		return nil, err
	}
	if err := copyPair("systemInstruction", "system_instruction", true); err != nil {
		return nil, err
	}
	if err := copyPair("toolConfig", "tool_config", true); err != nil {
		return nil, err
	}
	if err := copyPair("completionConfig", "completion_config", true); err != nil {
		return nil, err
	}
	if err := copyPair("additionalContext", "additional_context", false); err != nil {
		return nil, err
	}
	if !hasInput {
		return nil, badRequest("%s requires prefix, prompt, or contents", op.ID)
	}
	if !needRewrite {
		return body, nil
	}
	modelJSON, _ := json.Marshal(model)
	projJSON, _ := json.Marshal(g.surface.Project)
	out["model"] = modelJSON
	out["project"] = projJSON
	normalized, err := json.Marshal(out)
	if err != nil {
		return nil, badRequest("invalid request body")
	}
	return normalized, nil
}

func (g *Gateway) validateCloudCodePAControlBody(op Operation, metadata *Metadata, body []byte, doc map[string]json.RawMessage) ([]byte, error) {
	for key := range doc {
		for _, reserved := range []string{"project", "cloudaicompanionProject", "cloudaicompanion_project", "model", "request", "cachedContent", "cached_content"} {
			if strings.EqualFold(key, reserved) && key != reserved {
				return nil, forbidden("ambiguous security field spelling")
			}
		}
	}
	if doc["cloudaicompanionProject"] != nil && doc["cloudaicompanion_project"] != nil {
		return nil, badRequest("conflicting cloudaicompanionProject and cloudaicompanion_project")
	}
	checkProj := func(key string, raw json.RawMessage) error {
		if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nil
		}
		var proj string
		if json.Unmarshal(raw, &proj) != nil || strings.TrimSpace(proj) == "" {
			return badRequest("%s must be a non-empty string", key)
		}
		if proj != g.surface.Project && proj != "projects/"+g.surface.Project {
			return forbidden("project does not match surface project")
		}
		return nil
	}
	for _, key := range []string{"project", "cloudaicompanionProject", "cloudaicompanion_project"} {
		if err := checkProj(key, doc[key]); err != nil {
			return nil, err
		}
	}
	if op.ID == CloudCodePACountTokensOperation {
		checkCountModel := func(raw json.RawMessage) error {
			if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				return nil
			}
			var m string
			if json.Unmarshal(raw, &m) != nil || strings.TrimSpace(m) == "" {
				return badRequest("model must be a non-empty string")
			}
			bare := geminiModelName(m)
			if len(g.surface.Models) > 0 && !g.allowedModel(m) && !g.allowedModel(bare) {
				return &providerRequestError{status: http.StatusForbidden, code: "MODEL_NOT_ALLOWED", message: "model is not allowed"}
			}
			if g.allowedModel(m) {
				bare = m
			}
			if metadata.Model != "" && metadata.Model != bare {
				return forbidden("model differs from bound model")
			}
			metadata.Model = bare
			return nil
		}
		if err := checkCountModel(doc["model"]); err != nil {
			return nil, err
		}
		if rawReq := doc["request"]; rawReq != nil && !bytes.Equal(bytes.TrimSpace(rawReq), []byte("null")) {
			var inner map[string]json.RawMessage
			if json.Unmarshal(rawReq, &inner) != nil || inner == nil {
				return nil, badRequest("request must be a JSON object")
			}
			for key := range inner {
				for _, reserved := range []string{"project", "model", "cachedContent", "cached_content"} {
					if strings.EqualFold(key, reserved) && key != reserved {
						return nil, forbidden("ambiguous security field spelling")
					}
				}
			}
			if err := checkProj("request.project", inner["project"]); err != nil {
				return nil, err
			}
			if inner["cachedContent"] != nil || inner["cached_content"] != nil {
				return nil, badRequest("cachedContent is not supported on cloud_code_pa")
			}
			if err := checkCountModel(inner["model"]); err != nil {
				return nil, err
			}
		}
	}
	return body, nil
}

func applyCloudCodePAHeaders(s Surface, out, in http.Header) error {
	if !s.IsCloudCodePA() {
		return nil
	}
	for _, key := range []string{"X-Aicode-Trajectory-Id", "X-Aicode-Request-Id"} {
		vals := in.Values(key)
		if len(vals) == 0 {
			continue
		}
		if len(vals) > 1 || !aicodeHeaderIDPattern.MatchString(vals[0]) {
			return badRequest("invalid %s header", key)
		}
		out.Set(key, vals[0])
	}
	uaVals := in.Values("User-Agent")
	if len(uaVals) > 1 {
		return badRequest("multiple User-Agent headers are not allowed")
	}
	if len(uaVals) == 1 && !validHeaderToken(uaVals[0]) {
		return badRequest("invalid User-Agent header")
	}
	ua := ""
	if len(uaVals) == 1 {
		ua = strings.TrimSpace(uaVals[0])
	}
	var clientUA, policy, reqSub string
	if s.CloudCodePA != nil {
		clientUA = strings.TrimSpace(s.CloudCodePA.ClientUserAgent)
		policy = s.CloudCodePA.UserAgentPolicy
		reqSub = s.CloudCodePA.RequiredUserAgentSubstring
	}
	if clientUA != "" && policy != UserAgentPolicyPassthrough {
		switch policy {
		case UserAgentPolicyOverride:
			out.Set("User-Agent", clientUA)
			return nil
		case UserAgentPolicyRequireSubstring, UserAgentPolicyDefault, "":
			if ua == "" || (reqSub != "" && !strings.Contains(ua, reqSub)) {
				out.Set("User-Agent", clientUA)
				return nil
			}
		}
	}
	if ua != "" {
		out.Set("User-Agent", ua)
	} else {
		out["User-Agent"] = []string{""}
	}
	return nil
}

func sanitizeCloudCodePAQuery(op Operation, rawQuery string) (string, error) {
	if rawQuery == "" {
		return "", nil
	}
	if op.ID != CloudCodePAStreamGenerateOperation || strings.Contains(rawQuery, ";") {
		return "", errors.New("unsupported query parameter")
	}
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			return "", errors.New("unsupported query parameter")
		}
	}
	parsed, err := url.ParseQuery(rawQuery)
	if err != nil || len(parsed) != 1 {
		return "", errors.New("unsupported query parameter")
	}
	vals, ok := parsed["alt"]
	if !ok || len(vals) != 1 || (vals[0] != "sse" && vals[0] != "json") {
		return "", errors.New("unsupported query parameter")
	}
	return "alt=" + vals[0], nil
}

func sanitizeGoogleQueryForSurface(s Surface, op Operation, rawQuery string) (string, error) {
	if s.IsCloudCodePA() {
		return sanitizeCloudCodePAQuery(op, rawQuery)
	}
	return sanitizeGoogleQuery(s, op, rawQuery)
}

type unwrapCloudCodePAKey struct{}

// WithUnwrapCloudCodePAResponse marks a request context so Cloud Code PA
// {"response": {...}} unary, JSON-array, and SSE frames are unwrapped into
// top-level GenerateContentResponse payloads when delivered to a GenAI wire caller.
func WithUnwrapCloudCodePAResponse(ctx context.Context) context.Context {
	return context.WithValue(ctx, unwrapCloudCodePAKey{}, true)
}

func withoutUnwrapCloudCodePAResponse(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	return context.WithValue(ctx, unwrapCloudCodePAKey{}, false)
}

func shouldUnwrapCloudCodePAResponse(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(unwrapCloudCodePAKey{}).(bool)
	return v
}

func shouldUnwrapEnvelopeResponse(ctx context.Context, s Surface) bool {
	return shouldUnwrapBusinessAICodeResponse(ctx, s) || (s.IsCloudCodePA() && shouldUnwrapCloudCodePAResponse(ctx))
}

func withoutUnwrapEnvelopeResponse(ctx context.Context) context.Context {
	return withoutUnwrapCloudCodePAResponse(withoutUnwrapBusinessAICodeResponse(ctx))
}

// UnwrapCloudCodePAJSON unwraps Cloud Code PA {"response": {...}} objects (and
// JSON arrays of them) into top-level GenerateContentResponse JSON.
func UnwrapCloudCodePAJSON(data []byte) []byte {
	return UnwrapBusinessAICodeJSON(data)
}
