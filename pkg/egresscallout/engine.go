package egresscallout

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

var (
	accessPointIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	dnsLabelPattern      = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	modelTokenPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,255}$`)

	// Business AI Code paths:
	//   /{version}/projects/{project}/locations/{location}:{verb}
	//   /{version}:{verb} (global fetchLicenses, sendTelemetry)
	baicLocationPathRe = regexp.MustCompile(`^/(v[0-9][A-Za-z0-9._-]{0,31})/projects/([A-Za-z0-9][A-Za-z0-9._-]{0,127})/locations/([a-z0-9][a-z0-9-]{0,62}):([A-Za-z0-9_]+)$`)
	baicGlobalPathRe   = regexp.MustCompile(`^/(v[0-9][A-Za-z0-9._-]{0,31}):([A-Za-z0-9_]+)$`)

	// Cloud Code PA paths: /{version}:{verb} (e.g. /v1internal:generateContent)
	ccpaPathRe = regexp.MustCompile(`^/(v[0-9][A-Za-z0-9._-]{0,31}):([A-Za-z0-9_]+)$`)

	// GenAI / Vertex paths:
	//   /{version}/projects/{project}/locations/{location}/publishers/{publisher}/models/{model}:{verb}
	//   /{version}/projects/{project}/locations/{location}/models/{model}:{verb}
	//   /{version}/models/{model}:{verb}
	vertexPubModelPathRe = regexp.MustCompile(`^/(v[0-9][A-Za-z0-9._-]{0,31})/projects/([A-Za-z0-9][A-Za-z0-9._-]{0,127})/locations/([a-z0-9][a-z0-9-]{0,62})/publishers/([A-Za-z0-9][A-Za-z0-9._-]{0,127})/models/([A-Za-z0-9._@-]+):([A-Za-z0-9_]+)$`)
	vertexModelPathRe    = regexp.MustCompile(`^/(v[0-9][A-Za-z0-9._-]{0,31})/projects/([A-Za-z0-9][A-Za-z0-9._-]{0,127})/locations/([a-z0-9][a-z0-9-]{0,62})/models/([A-Za-z0-9._@-]+):([A-Za-z0-9_]+)$`)
	shortGenAIPathRe     = regexp.MustCompile(`^/(v[0-9][A-Za-z0-9._-]{0,31})/models/([A-Za-z0-9._@-]+):([A-Za-z0-9_]+)$`)

	// Vertex Anthropic rawPredict paths:
	vertexRawPredictRe = regexp.MustCompile(`^/(v[0-9][A-Za-z0-9._-]{0,31})(?:/projects/([A-Za-z0-9][A-Za-z0-9._-]{0,127})/locations/([a-z0-9][a-z0-9-]{0,62})(?:/publishers/([A-Za-z0-9][A-Za-z0-9._-]{0,127}))?)?/models/([A-Za-z0-9._@-]+):(rawPredict|streamRawPredict)$`)

	// Azure OpenAI deployment paths:
	azureDeploymentsPathRe = regexp.MustCompile(`^/openai/deployments/([A-Za-z0-9][A-Za-z0-9._-]{0,127})/(chat/completions|completions|embeddings)$`)
)

// ValidateEvaluateRequest validates req, normalizes DestinationHost to lowercase,
// and returns the normalized request copy.
func ValidateEvaluateRequest(req EvaluateRequest) (EvaluateRequest, error) {
	if req.ProxyID == "" || len(req.ProxyID) > MaxProxyIDBytes || !isBoundedNoControlNoSpace(req.ProxyID) ||
		strings.Contains(req.ProxyID, "..") || strings.ContainsAny(req.ProxyID, "?#\\") {
		return EvaluateRequest{}, fmt.Errorf("%w: invalid proxy_id", ErrInvalidRequest)
	}
	host, err := normalizeDestinationHost(req.DestinationHost)
	if err != nil {
		return EvaluateRequest{}, err
	}
	req.DestinationHost = host

	if err := validateDestinationPath(req.DestinationPath); err != nil {
		return EvaluateRequest{}, err
	}
	if !ValidMethod(req.Method) {
		return EvaluateRequest{}, fmt.Errorf("%w: unsupported method %q", ErrInvalidRequest, req.Method)
	}
	if !ValidWireFormat(req.WireFormat) {
		return EvaluateRequest{}, fmt.Errorf("%w: unsupported wire_format %q", ErrInvalidRequest, req.WireFormat)
	}
	if req.AccessPointID != "" && !accessPointIDPattern.MatchString(req.AccessPointID) {
		return EvaluateRequest{}, fmt.Errorf("%w: invalid access_point_id", ErrInvalidRequest)
	}
	if req.Model != "" && !validModelIdentifier(req.Model) {
		return EvaluateRequest{}, fmt.Errorf("%w: invalid model hint", ErrInvalidRequest)
	}
	if len(req.Body) > MaxBodyBytes {
		return EvaluateRequest{}, fmt.Errorf("%w: body exceeds max %d bytes", ErrInvalidRequest, MaxBodyBytes)
	}
	return req, nil
}

// ExtractTarget validates req and extracts the canonical provider, model,
// operation, streaming flag, and control-op classification. Inference requests
// with missing/malformed bodies or missing models fail closed, as do any model
// mismatches between the hint, URL path, and request body.
func ExtractTarget(req EvaluateRequest) (ExtractedTarget, error) {
	norm, err := ValidateEvaluateRequest(req)
	if err != nil {
		return ExtractedTarget{}, err
	}

	pathPart, _, _ := strings.Cut(norm.DestinationPath, "?")
	trimmedBody := bytes.TrimSpace(norm.Body)
	hasBody := len(trimmedBody) > 0 && !bytes.Equal(trimmedBody, []byte("null"))

	if norm.Method == http.MethodGet && hasBody {
		return ExtractedTarget{}, fmt.Errorf("%w: GET request must not carry a body", ErrInvalidRequest)
	}

	var doc map[string]json.RawMessage
	if hasBody {
		if err := modelapi.ValidateJSON(trimmedBody); err != nil {
			return ExtractedTarget{}, fmt.Errorf("%w: invalid JSON body: %v", ErrInvalidRequest, err)
		}
		if trimmedBody[0] != '{' {
			return ExtractedTarget{}, fmt.Errorf("%w: JSON object body required", ErrInvalidRequest)
		}
		if err := json.Unmarshal(trimmedBody, &doc); err != nil || doc == nil {
			return ExtractedTarget{}, fmt.Errorf("%w: JSON object body required", ErrInvalidRequest)
		}
	}

	switch norm.WireFormat {
	case WireBusinessAICode:
		return extractBusinessAICode(norm.DestinationHost, pathPart, norm.Method, norm.Model, doc, hasBody)
	case WireCloudCodePA:
		return extractCloudCodePA(norm.DestinationHost, pathPart, norm.Method, norm.Model, doc, hasBody)
	case WireGenAI:
		return extractGenAI(norm.DestinationHost, pathPart, norm.Method, norm.Model, doc, hasBody)
	case WireAnthropic:
		return extractAnthropic(norm.DestinationHost, pathPart, norm.Method, norm.Model, doc, hasBody)
	case WireOpenAI:
		return extractOpenAI(norm.DestinationHost, pathPart, norm.Method, norm.Model, doc, hasBody)
	case WireAntigravityWeb:
		return extractAntigravityWeb(norm.DestinationHost, pathPart, norm.Method, norm.Model, doc, hasBody)
	default:
		return ExtractedTarget{}, fmt.Errorf("%w: unsupported wire_format %q", ErrInvalidRequest, norm.WireFormat)
	}
}

func normalizeDestinationHost(raw string) (string, error) {
	if raw == "" || len(raw) > MaxDestinationHostBytes || !isBoundedNoControlNoSpace(raw) {
		return "", fmt.Errorf("%w: invalid destination_host", ErrInvalidRequest)
	}
	if strings.ContainsAny(raw, "@/\\?#%") {
		return "", fmt.Errorf("%w: destination_host must not contain scheme, userinfo, path, or query", ErrInvalidRequest)
	}
	candidate := raw
	bracketed := false
	if strings.HasPrefix(candidate, "[") || strings.HasSuffix(candidate, "]") {
		if !(strings.HasPrefix(candidate, "[") && strings.HasSuffix(candidate, "]")) {
			return "", fmt.Errorf("%w: malformed IPv6 destination_host", ErrInvalidRequest)
		}
		candidate = candidate[1 : len(candidate)-1]
		bracketed = true
	}
	if addr, err := netip.ParseAddr(candidate); err == nil {
		if addr.Zone() != "" {
			return "", fmt.Errorf("%w: destination_host IP literal must not carry a zone", ErrInvalidRequest)
		}
		if bracketed && !addr.Is6() {
			return "", fmt.Errorf("%w: bracketed destination_host must be an IPv6 literal", ErrInvalidRequest)
		}
		return strings.ToLower(addr.String()), nil
	}
	if bracketed || strings.Contains(raw, ":") {
		return "", fmt.Errorf("%w: destination_host must be a valid DNS hostname or IP literal without port or scheme", ErrInvalidRequest)
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, ".") || strings.HasSuffix(lower, ".") || strings.Contains(lower, "..") {
		return "", fmt.Errorf("%w: invalid destination_host DNS name", ErrInvalidRequest)
	}
	labels := strings.Split(lower, ".")
	for _, label := range labels {
		if !dnsLabelPattern.MatchString(label) {
			return "", fmt.Errorf("%w: invalid destination_host DNS label", ErrInvalidRequest)
		}
	}
	last := labels[len(labels)-1]
	if isAllASCIIDigits(last) {
		return "", fmt.Errorf("%w: invalid destination_host", ErrInvalidRequest)
	}
	return lower, nil
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validateDestinationPath(raw string) error {
	if raw == "" || len(raw) > MaxDestinationPathBytes || !strings.HasPrefix(raw, "/") || !utf8.ValidString(raw) {
		return fmt.Errorf("%w: destination_path must start with '/' and be bounded", ErrInvalidRequest)
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return fmt.Errorf("%w: destination_path contains control characters or spaces", ErrInvalidRequest)
		}
	}
	if strings.ContainsAny(raw, "\\#") || strings.Contains(raw, "..") {
		return fmt.Errorf("%w: destination_path contains forbidden characters or '..'", ErrInvalidRequest)
	}
	lower := strings.ToLower(raw)
	for _, encoded := range []string{"%2f", "%5c", "%2e", "%00", "%25"} {
		if strings.Contains(lower, encoded) {
			return fmt.Errorf("%w: destination_path contains forbidden percent-encoded sequence", ErrInvalidRequest)
		}
	}
	pathPart, _, _ := strings.Cut(raw, "?")
	if strings.Contains(pathPart, "%") ||
		strings.Contains(pathPart, "//") ||
		strings.Contains(pathPart, "/./") ||
		strings.HasSuffix(pathPart, "/.") {
		return fmt.Errorf("%w: destination_path contains ambiguous segments or percent encoding", ErrInvalidRequest)
	}
	return nil
}

func validModelIdentifier(m string) bool {
	if len(m) > MaxModelBytes || !isBoundedNoControlNoSpace(m) {
		return false
	}
	if strings.Contains(m, "..") || strings.Contains(m, "//") || strings.ContainsAny(m, "?#%\\") {
		return false
	}
	return modelTokenPattern.MatchString(m)
}

func isBusinessAICodeHost(host string) bool {
	return host == "businessaicode.googleapis.com" ||
		(strings.HasPrefix(host, "businessaicode.") && strings.HasSuffix(host, ".rep.googleapis.com") && len(host) > len("businessaicode..rep.googleapis.com"))
}

func isCloudCodePAHost(host string) bool {
	return host == "cloudcode-pa.googleapis.com" ||
		strings.HasSuffix(host, "-cloudcode-pa.googleapis.com")
}

func isGenAIDeveloperHost(host string) bool {
	return host == "generativelanguage.googleapis.com"
}

func isVertexAIHost(host string) bool {
	return host == "aiplatform.googleapis.com" ||
		strings.HasSuffix(host, "-aiplatform.googleapis.com")
}

func checkAmbiguousKeys(doc map[string]json.RawMessage, reserved ...string) error {
	if key, ambiguous := modelapi.HasCaseVariantKey(doc, reserved...); ambiguous {
		return fmt.Errorf("%w: ambiguous field spelling %q", ErrInvalidRequest, key)
	}
	return nil
}

func parseOptionalStringField(doc map[string]json.RawMessage, key string) (string, bool, error) {
	if doc == nil {
		return "", false, nil
	}
	raw, ok := doc[key]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", false, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil || !validModelIdentifier(s) {
		return "", false, fmt.Errorf("%w: invalid %s field", ErrInvalidRequest, key)
	}
	return s, true, nil
}

func parseOptionalStreamFlag(doc map[string]json.RawMessage) (bool, bool, error) {
	if doc == nil {
		return false, false, nil
	}
	raw, ok := doc["stream"]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return false, false, nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, false, fmt.Errorf("%w: stream must be a boolean", ErrInvalidRequest)
	}
	return b, true, nil
}

func stripGenAIModelPrefix(m string) string {
	m = strings.TrimPrefix(m, "models/")
	if idx := strings.Index(m, "/models/"); idx >= 0 && strings.HasPrefix(m, "projects/") {
		m = m[idx+len("/models/"):]
	} else if idx := strings.Index(m, "/models/"); idx >= 0 && strings.HasPrefix(m, "publishers/") {
		m = m[idx+len("/models/"):]
	}
	return m
}

func extractBusinessAICode(host, pathPart, method, hintModel string, doc map[string]json.RawMessage, hasBody bool) (ExtractedTarget, error) {
	if isCloudCodePAHost(host) || isGenAIDeveloperHost(host) {
		return ExtractedTarget{}, fmt.Errorf("%w: destination_host %q does not match businessaicode", ErrInvalidRequest, host)
	}
	var verb string
	isGlobal := false
	if m := baicLocationPathRe.FindStringSubmatch(pathPart); m != nil {
		verb = m[4]
	} else if m := baicGlobalPathRe.FindStringSubmatch(pathPart); m != nil {
		verb = m[2]
		isGlobal = true
	} else {
		return ExtractedTarget{}, fmt.Errorf("%w: unrecognized businessaicode path %q", ErrInvalidRequest, pathPart)
	}

	if isGlobal {
		switch verb {
		case "fetchLicenses":
			if method != http.MethodGet {
				return ExtractedTarget{}, fmt.Errorf("%w: fetchLicenses requires GET", ErrInvalidRequest)
			}
			return ExtractedTarget{
				Provider:   modelapi.ProviderBusinessAICode,
				Operation:  modelapi.BusinessAICodeFetchLicensesOperation,
				ControlOp:  true,
				WireFormat: WireBusinessAICode,
			}, nil
		case "sendTelemetry":
			if method != http.MethodPost {
				return ExtractedTarget{}, fmt.Errorf("%w: sendTelemetry requires POST", ErrInvalidRequest)
			}
			return ExtractedTarget{
				Provider:   modelapi.ProviderBusinessAICode,
				Operation:  modelapi.BusinessAICodeSendGlobalTelemetryOperation,
				ControlOp:  true,
				WireFormat: WireBusinessAICode,
			}, nil
		default:
			return ExtractedTarget{}, fmt.Errorf("%w: unsupported global businessaicode operation %q", ErrInvalidRequest, verb)
		}
	}

	switch verb {
	case "generateContent", "streamGenerateContent":
		if method != http.MethodPost {
			return ExtractedTarget{}, fmt.Errorf("%w: %s requires POST", ErrInvalidRequest, verb)
		}
		if !hasBody {
			return ExtractedTarget{}, fmt.Errorf("%w: %s requires a JSON request body", ErrInvalidRequest, verb)
		}
		if err := checkAmbiguousKeys(doc, "aicode", "model", "entitlement", "stream"); err != nil {
			return ExtractedTarget{}, err
		}
		rawAICode, ok := doc["aicode"]
		if !ok || bytes.Equal(bytes.TrimSpace(rawAICode), []byte("null")) {
			return ExtractedTarget{}, fmt.Errorf("%w: aicode.experience is required", ErrInvalidRequest)
		}
		var aiObj map[string]json.RawMessage
		if json.Unmarshal(rawAICode, &aiObj) != nil || aiObj == nil {
			return ExtractedTarget{}, fmt.Errorf("%w: aicode must be a JSON object", ErrInvalidRequest)
		}
		if err := checkAmbiguousKeys(aiObj, "experience"); err != nil {
			return ExtractedTarget{}, err
		}
		exp, hasExp, err := parseOptionalStringField(aiObj, "experience")
		if err != nil || !hasExp {
			return ExtractedTarget{}, fmt.Errorf("%w: aicode.experience must be a valid non-empty string", ErrInvalidRequest)
		}
		if bodyModel, hasModel, err := parseOptionalStringField(doc, "model"); err != nil {
			return ExtractedTarget{}, err
		} else if hasModel && stripGenAIModelPrefix(bodyModel) != exp {
			return ExtractedTarget{}, fmt.Errorf("%w: body model differs from aicode.experience", ErrInvalidRequest)
		}
		if hintModel != "" && stripGenAIModelPrefix(hintModel) != exp {
			return ExtractedTarget{}, fmt.Errorf("%w: hint model differs from aicode.experience", ErrInvalidRequest)
		}
		op := modelapi.BusinessAICodeGenerateOperation
		streaming := verb == "streamGenerateContent"
		if streaming {
			op = modelapi.BusinessAICodeStreamGenerateOperation
		}
		if sFlag, hasStream, err := parseOptionalStreamFlag(doc); err != nil {
			return ExtractedTarget{}, err
		} else if hasStream && sFlag {
			streaming = true
		}
		return ExtractedTarget{
			Provider:   modelapi.ProviderBusinessAICode,
			Model:      exp,
			Operation:  op,
			Streaming:  streaming,
			ControlOp:  false,
			WireFormat: WireBusinessAICode,
		}, nil

	case "queryConfig":
		op := modelapi.BusinessAICodeQueryConfigOperation
		if method == http.MethodGet {
			op = modelapi.BusinessAICodeGetQueryConfigOperation
		} else if method != http.MethodPost {
			return ExtractedTarget{}, fmt.Errorf("%w: queryConfig requires GET or POST", ErrInvalidRequest)
		}
		return ExtractedTarget{Provider: modelapi.ProviderBusinessAICode, Operation: op, ControlOp: true, WireFormat: WireBusinessAICode}, nil

	case "fetchQuotaStatus":
		op := modelapi.BusinessAICodeFetchQuotaStatusOperation
		if method == http.MethodGet {
			op = modelapi.BusinessAICodeGetQuotaStatusOperation
		} else if method != http.MethodPost {
			return ExtractedTarget{}, fmt.Errorf("%w: fetchQuotaStatus requires GET or POST", ErrInvalidRequest)
		}
		return ExtractedTarget{Provider: modelapi.ProviderBusinessAICode, Operation: op, ControlOp: true, WireFormat: WireBusinessAICode}, nil

	case "fetchConfig":
		op := modelapi.BusinessAICodeFetchConfigOperation
		if method == http.MethodPost {
			op = modelapi.BusinessAICodePostFetchConfigOperation
		} else if method != http.MethodGet {
			return ExtractedTarget{}, fmt.Errorf("%w: fetchConfig requires GET or POST", ErrInvalidRequest)
		}
		return ExtractedTarget{Provider: modelapi.ProviderBusinessAICode, Operation: op, ControlOp: true, WireFormat: WireBusinessAICode}, nil

	case "selfAssignLicense":
		if method != http.MethodPost {
			return ExtractedTarget{}, fmt.Errorf("%w: selfAssignLicense requires POST", ErrInvalidRequest)
		}
		return ExtractedTarget{Provider: modelapi.ProviderBusinessAICode, Operation: modelapi.BusinessAICodeSelfAssignLicenseOperation, ControlOp: true, WireFormat: WireBusinessAICode}, nil

	case "sendTelemetry":
		if method != http.MethodPost {
			return ExtractedTarget{}, fmt.Errorf("%w: sendTelemetry requires POST", ErrInvalidRequest)
		}
		return ExtractedTarget{Provider: modelapi.ProviderBusinessAICode, Operation: modelapi.BusinessAICodeSendTelemetryOperation, ControlOp: true, WireFormat: WireBusinessAICode}, nil

	default:
		return ExtractedTarget{}, fmt.Errorf("%w: unsupported businessaicode operation %q", ErrInvalidRequest, verb)
	}
}

func extractCloudCodePA(host, pathPart, method, hintModel string, doc map[string]json.RawMessage, hasBody bool) (ExtractedTarget, error) {
	if isBusinessAICodeHost(host) || isGenAIDeveloperHost(host) {
		return ExtractedTarget{}, fmt.Errorf("%w: destination_host %q does not match cloudcode-pa", ErrInvalidRequest, host)
	}
	if method != http.MethodPost {
		return ExtractedTarget{}, fmt.Errorf("%w: cloudcode-pa requires POST", ErrInvalidRequest)
	}
	m := ccpaPathRe.FindStringSubmatch(pathPart)
	if m == nil {
		return ExtractedTarget{}, fmt.Errorf("%w: unrecognized cloudcode-pa path %q", ErrInvalidRequest, pathPart)
	}
	verb := m[2]
	if hasBody {
		if err := checkAmbiguousKeys(doc, "model", "request", "stream"); err != nil {
			return ExtractedTarget{}, err
		}
	}

	readInnerModel := func() (string, bool, error) {
		if doc == nil {
			return "", false, nil
		}
		rawReq, ok := doc["request"]
		if !ok || bytes.Equal(bytes.TrimSpace(rawReq), []byte("null")) {
			return "", false, nil
		}
		var inner map[string]json.RawMessage
		if json.Unmarshal(rawReq, &inner) != nil || inner == nil {
			return "", false, fmt.Errorf("%w: request must be a JSON object", ErrInvalidRequest)
		}
		if err := checkAmbiguousKeys(inner, "model"); err != nil {
			return "", false, err
		}
		return parseOptionalStringField(inner, "model")
	}

	switch verb {
	case "generateContent", "streamGenerateContent", "generateCode":
		if !hasBody {
			return ExtractedTarget{}, fmt.Errorf("%w: %s requires a JSON request body", ErrInvalidRequest, verb)
		}
		model, hasModel, err := parseOptionalStringField(doc, "model")
		if err != nil {
			return ExtractedTarget{}, err
		}
		if !hasModel {
			return ExtractedTarget{}, fmt.Errorf("%w: top-level model is required", ErrInvalidRequest)
		}
		if innerModel, hasInner, err := readInnerModel(); err != nil {
			return ExtractedTarget{}, err
		} else if hasInner && stripGenAIModelPrefix(innerModel) != stripGenAIModelPrefix(model) {
			return ExtractedTarget{}, fmt.Errorf("%w: inner request.model differs from top-level model", ErrInvalidRequest)
		}
		if hintModel != "" && stripGenAIModelPrefix(hintModel) != stripGenAIModelPrefix(model) {
			return ExtractedTarget{}, fmt.Errorf("%w: hint model differs from body model", ErrInvalidRequest)
		}
		op := modelapi.CloudCodePAGenerateOperation
		streaming := verb == "streamGenerateContent"
		if streaming {
			op = modelapi.CloudCodePAStreamGenerateOperation
		} else if verb == "generateCode" {
			op = modelapi.CloudCodePAGenerateCodeOperation
		}
		if sFlag, hasStream, err := parseOptionalStreamFlag(doc); err != nil {
			return ExtractedTarget{}, err
		} else if hasStream && sFlag {
			streaming = true
		}
		return ExtractedTarget{
			Provider:   modelapi.ProviderCloudCodePA,
			Model:      model,
			Operation:  op,
			Streaming:  streaming,
			ControlOp:  false,
			WireFormat: WireCloudCodePA,
		}, nil

	case "completeCode":
		if !hasBody {
			return ExtractedTarget{}, fmt.Errorf("%w: completeCode requires a JSON request body", ErrInvalidRequest)
		}
		model, hasModel, err := parseOptionalStringField(doc, "model")
		if err != nil {
			return ExtractedTarget{}, err
		}
		if hasModel && hintModel != "" && stripGenAIModelPrefix(hintModel) != stripGenAIModelPrefix(model) {
			return ExtractedTarget{}, fmt.Errorf("%w: hint model differs from body model", ErrInvalidRequest)
		}
		controlOp := !hasModel
		if !hasModel {
			model = hintModel
		}
		return ExtractedTarget{
			Provider:   modelapi.ProviderCloudCodePA,
			Model:      model,
			Operation:  modelapi.CloudCodePACompleteCodeOperation,
			Streaming:  false,
			ControlOp:  controlOp,
			WireFormat: WireCloudCodePA,
		}, nil

	case "loadCodeAssist", "onboardUser", "retrieveUserQuota", "recordCodeAssistMetrics", "countTokens":
		model, hasModel, err := parseOptionalStringField(doc, "model")
		if err != nil {
			return ExtractedTarget{}, err
		}
		if innerModel, hasInner, err := readInnerModel(); err != nil {
			return ExtractedTarget{}, err
		} else if hasInner {
			if hasModel && stripGenAIModelPrefix(innerModel) != stripGenAIModelPrefix(model) {
				return ExtractedTarget{}, fmt.Errorf("%w: inner request.model differs from top-level model", ErrInvalidRequest)
			}
			if !hasModel {
				model = innerModel
				hasModel = true
			}
		}
		if hasModel && hintModel != "" && stripGenAIModelPrefix(hintModel) != stripGenAIModelPrefix(model) {
			return ExtractedTarget{}, fmt.Errorf("%w: hint model differs from body model", ErrInvalidRequest)
		}
		op := "cloudcodepa." + verb
		return ExtractedTarget{
			Provider:   modelapi.ProviderCloudCodePA,
			Model:      model,
			Operation:  op,
			Streaming:  false,
			ControlOp:  true,
			WireFormat: WireCloudCodePA,
		}, nil

	default:
		return ExtractedTarget{}, fmt.Errorf("%w: unsupported cloudcode-pa operation %q", ErrInvalidRequest, verb)
	}
}

func extractGenAI(host, pathPart, method, hintModel string, doc map[string]json.RawMessage, hasBody bool) (ExtractedTarget, error) {
	if isBusinessAICodeHost(host) || isCloudCodePAHost(host) {
		return ExtractedTarget{}, fmt.Errorf("%w: destination_host %q does not match genai", ErrInvalidRequest, host)
	}
	if method != http.MethodPost {
		return ExtractedTarget{}, fmt.Errorf("%w: genai operation requires POST", ErrInvalidRequest)
	}
	var provider, pathModel, verb string
	isVertex := false
	switch {
	case vertexPubModelPathRe.MatchString(pathPart):
		m := vertexPubModelPathRe.FindStringSubmatch(pathPart)
		isVertex = true
		pub := m[4]
		pathModel = m[5]
		verb = m[6]
		if pub == "anthropic" {
			provider = modelapi.ProviderAnthropic
		} else {
			provider = pub
		}
	case vertexModelPathRe.MatchString(pathPart):
		m := vertexModelPathRe.FindStringSubmatch(pathPart)
		isVertex = true
		provider = "google"
		pathModel = m[4]
		verb = m[5]
	case shortGenAIPathRe.MatchString(pathPart):
		m := shortGenAIPathRe.FindStringSubmatch(pathPart)
		pathModel = m[2]
		verb = m[3]
		if isVertexAIHost(host) {
			provider = "google"
		} else {
			provider = modelapi.ProviderGeminiDeveloper
		}
	default:
		return ExtractedTarget{}, fmt.Errorf("%w: unrecognized genai path %q", ErrInvalidRequest, pathPart)
	}

	if !validModelIdentifier(pathModel) {
		return ExtractedTarget{}, fmt.Errorf("%w: invalid path model %q", ErrInvalidRequest, pathModel)
	}
	if hintModel != "" && stripGenAIModelPrefix(hintModel) != pathModel {
		return ExtractedTarget{}, fmt.Errorf("%w: hint model differs from path model", ErrInvalidRequest)
	}

	isControl := false
	streaming := false
	op := "models." + verb
	if !isVertex {
		op = "gemini.models." + verb
	}

	switch verb {
	case "generateContent", "embedContent", "batchEmbedContents", "batchGenerateContent", "predict", "predictLongRunning", "rawPredict":
	case "streamGenerateContent", "streamRawPredict":
		streaming = true
	case "countTokens", "computeTokens":
		isControl = true
	default:
		return ExtractedTarget{}, fmt.Errorf("%w: unsupported genai operation %q", ErrInvalidRequest, verb)
	}

	if !isControl && !hasBody {
		return ExtractedTarget{}, fmt.Errorf("%w: %s requires a JSON request body", ErrInvalidRequest, verb)
	}

	if hasBody {
		if err := checkAmbiguousKeys(doc, "model", "stream"); err != nil {
			return ExtractedTarget{}, err
		}
		if bodyModel, hasModel, err := parseOptionalStringField(doc, "model"); err != nil {
			return ExtractedTarget{}, err
		} else if hasModel && stripGenAIModelPrefix(bodyModel) != pathModel {
			return ExtractedTarget{}, fmt.Errorf("%w: body model differs from path model", ErrInvalidRequest)
		}
		if verb == "batchEmbedContents" {
			if rawReqs, ok := doc["requests"]; ok && !bytes.Equal(bytes.TrimSpace(rawReqs), []byte("null")) {
				var items []map[string]json.RawMessage
				if json.Unmarshal(rawReqs, &items) != nil || len(items) == 0 {
					return ExtractedTarget{}, fmt.Errorf("%w: requests must be a non-empty array", ErrInvalidRequest)
				}
				for _, item := range items {
					if err := checkAmbiguousKeys(item, "model"); err != nil {
						return ExtractedTarget{}, err
					}
					if itemModel, hasItemModel, err := parseOptionalStringField(item, "model"); err != nil {
						return ExtractedTarget{}, err
					} else if hasItemModel && stripGenAIModelPrefix(itemModel) != pathModel {
						return ExtractedTarget{}, fmt.Errorf("%w: batch item model differs from path model", ErrInvalidRequest)
					}
				}
			}
		}
		if sFlag, hasStream, err := parseOptionalStreamFlag(doc); err != nil {
			return ExtractedTarget{}, err
		} else if hasStream && sFlag {
			streaming = true
		}
	}

	return ExtractedTarget{
		Provider:   provider,
		Model:      pathModel,
		Operation:  op,
		Streaming:  streaming,
		ControlOp:  isControl,
		WireFormat: WireGenAI,
	}, nil
}

func extractAnthropic(host, pathPart, method, hintModel string, doc map[string]json.RawMessage, hasBody bool) (ExtractedTarget, error) {
	if isBusinessAICodeHost(host) || isCloudCodePAHost(host) || isGenAIDeveloperHost(host) {
		return ExtractedTarget{}, fmt.Errorf("%w: destination_host %q does not match anthropic", ErrInvalidRequest, host)
	}
	if method != http.MethodPost {
		return ExtractedTarget{}, fmt.Errorf("%w: anthropic requires POST", ErrInvalidRequest)
	}

	var pathModel, op string
	streaming := false
	isControl := false

	switch {
	case pathPart == "/v1/messages" || pathPart == "/anthropic/v1/messages":
		op = "anthropic.messages"
	case pathPart == "/v1/messages/count_tokens" || pathPart == "/anthropic/v1/messages/count_tokens":
		op = "anthropic.messages.count_tokens"
		isControl = true
	case pathPart == "/rawPredict":
		op = "models.rawPredict"
	case pathPart == "/streamRawPredict":
		op = "models.streamRawPredict"
		streaming = true
	default:
		m := vertexRawPredictRe.FindStringSubmatch(pathPart)
		if m == nil {
			return ExtractedTarget{}, fmt.Errorf("%w: unrecognized anthropic path %q", ErrInvalidRequest, pathPart)
		}
		pathModel = m[5]
		if !validModelIdentifier(pathModel) {
			return ExtractedTarget{}, fmt.Errorf("%w: invalid path model %q", ErrInvalidRequest, pathModel)
		}
		op = "models." + m[6]
		if m[6] == "streamRawPredict" {
			streaming = true
		}
	}

	if !hasBody {
		return ExtractedTarget{}, fmt.Errorf("%w: %s requires a JSON request body", ErrInvalidRequest, op)
	}
	if err := checkAmbiguousKeys(doc, "model", "stream"); err != nil {
		return ExtractedTarget{}, err
	}
	bodyModel, hasBodyModel, err := parseOptionalStringField(doc, "model")
	if err != nil {
		return ExtractedTarget{}, err
	}
	model := pathModel
	if hasBodyModel {
		if pathModel != "" && bodyModel != pathModel {
			return ExtractedTarget{}, fmt.Errorf("%w: body model differs from path model", ErrInvalidRequest)
		}
		model = bodyModel
	}
	if model == "" {
		return ExtractedTarget{}, fmt.Errorf("%w: model is required", ErrInvalidRequest)
	}
	if hintModel != "" && hintModel != model {
		return ExtractedTarget{}, fmt.Errorf("%w: hint model differs from extracted model", ErrInvalidRequest)
	}
	if sFlag, hasStream, err := parseOptionalStreamFlag(doc); err != nil {
		return ExtractedTarget{}, err
	} else if hasStream && sFlag {
		streaming = true
	}

	return ExtractedTarget{
		Provider:   modelapi.ProviderAnthropic,
		Model:      model,
		Operation:  op,
		Streaming:  streaming,
		ControlOp:  isControl,
		WireFormat: WireAnthropic,
	}, nil
}

func extractOpenAI(host, pathPart, method, hintModel string, doc map[string]json.RawMessage, hasBody bool) (ExtractedTarget, error) {
	if isBusinessAICodeHost(host) || isCloudCodePAHost(host) || isGenAIDeveloperHost(host) {
		return ExtractedTarget{}, fmt.Errorf("%w: destination_host %q does not match openai", ErrInvalidRequest, host)
	}
	if method != http.MethodPost {
		return ExtractedTarget{}, fmt.Errorf("%w: openai requires POST", ErrInvalidRequest)
	}

	var op, pathModel string
	canStream := false
	switch pathPart {
	case "/v1/chat/completions", "/openai/v1/chat/completions":
		op = "openai.v1.chat-completions"
		canStream = true
	case "/v1/responses", "/openai/v1/responses":
		op = "openai.v1.responses"
		canStream = true
	case "/v1/completions", "/openai/v1/completions":
		op = "openai.v1.completions"
		canStream = true
	case "/v1/embeddings", "/openai/v1/embeddings":
		op = "openai.v1.embeddings"
		canStream = false
	default:
		m := azureDeploymentsPathRe.FindStringSubmatch(pathPart)
		if m == nil {
			return ExtractedTarget{}, fmt.Errorf("%w: unrecognized openai path %q", ErrInvalidRequest, pathPart)
		}
		pathModel = m[1]
		switch m[2] {
		case "chat/completions":
			op = "azure.deployments.chat-completions"
			canStream = true
		case "completions":
			op = "azure.v1.completions"
			canStream = true
		case "embeddings":
			op = "azure.deployments.embeddings"
			canStream = false
		}
	}

	if !hasBody {
		return ExtractedTarget{}, fmt.Errorf("%w: %s requires a JSON request body", ErrInvalidRequest, op)
	}
	if err := checkAmbiguousKeys(doc, "model", "stream"); err != nil {
		return ExtractedTarget{}, err
	}
	bodyModel, hasBodyModel, err := parseOptionalStringField(doc, "model")
	if err != nil {
		return ExtractedTarget{}, err
	}
	model := pathModel
	if hasBodyModel {
		if pathModel != "" && bodyModel != pathModel {
			return ExtractedTarget{}, fmt.Errorf("%w: body model differs from deployment path model", ErrInvalidRequest)
		}
		model = bodyModel
	}
	if model == "" {
		return ExtractedTarget{}, fmt.Errorf("%w: model is required", ErrInvalidRequest)
	}
	if hintModel != "" && hintModel != model {
		return ExtractedTarget{}, fmt.Errorf("%w: hint model differs from extracted model", ErrInvalidRequest)
	}

	streaming := false
	if sFlag, hasStream, err := parseOptionalStreamFlag(doc); err != nil {
		return ExtractedTarget{}, err
	} else if hasStream && sFlag {
		if !canStream {
			return ExtractedTarget{}, fmt.Errorf("%w: %s does not support streaming", ErrInvalidRequest, op)
		}
		streaming = true
	}

	return ExtractedTarget{
		Provider:   modelapi.ProviderOpenAI,
		Model:      model,
		Operation:  op,
		Streaming:  streaming,
		ControlOp:  false,
		WireFormat: WireOpenAI,
	}, nil
}

func isGlobalBusinessAICodePath(pathPart string) bool {
	m := baicGlobalPathRe.FindStringSubmatch(pathPart)
	if m == nil {
		return false
	}
	return m[2] == "fetchLicenses" || m[2] == "sendTelemetry"
}

func extractAntigravityWeb(host, pathPart, method, hintModel string, doc map[string]json.RawMessage, hasBody bool) (ExtractedTarget, error) {
	var target ExtractedTarget
	var err error

	switch {
	case isBusinessAICodeHost(host) || baicLocationPathRe.MatchString(pathPart) || (!isCloudCodePAHost(host) && isGlobalBusinessAICodePath(pathPart)):
		target, err = extractBusinessAICode(host, pathPart, method, hintModel, doc, hasBody)
	case isCloudCodePAHost(host) || strings.HasPrefix(pathPart, "/v1internal:"):
		target, err = extractCloudCodePA(host, pathPart, method, hintModel, doc, hasBody)
	case isGenAIDeveloperHost(host) || isVertexAIHost(host) ||
		vertexPubModelPathRe.MatchString(pathPart) ||
		vertexModelPathRe.MatchString(pathPart) ||
		shortGenAIPathRe.MatchString(pathPart):
		target, err = extractGenAI(host, pathPart, method, hintModel, doc, hasBody)
	default:
		return ExtractedTarget{}, fmt.Errorf("%w: unrecognized antigravity-web host %q or path %q", ErrInvalidRequest, host, pathPart)
	}
	if err != nil {
		return ExtractedTarget{}, err
	}
	target.WireFormat = WireAntigravityWeb
	return target, nil
}

// ExtractUsageFromResponse parses provider JSON response usageMetadata / usage
// safely without guessing zeroes when fields are absent. Returns (nil, false)
// when usage is missing, empty, or malformed.
func ExtractUsageFromResponse(wireFormat string, raw json.RawMessage) (*ObservedUsage, bool) {
	u, valid := parseUsageFrame(wireFormat, raw)
	return u, valid && u.Known()
}

// A valid frame may contain only content. Keep it distinct from a corrupt
// frame so SSE consumers cannot settle using a stale, lower usage snapshot.
func parseUsageFrame(wireFormat string, raw json.RawMessage) (*ObservedUsage, bool) {
	if !ValidWireFormat(wireFormat) {
		return nil, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > MaxBodyBytes || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	if err := modelapi.ValidateJSON(trimmed); err != nil {
		return nil, false
	}

	if trimmed[0] == '[' {
		var elements []json.RawMessage
		if err := json.Unmarshal(trimmed, &elements); err != nil || len(elements) == 0 {
			return nil, false
		}
		var latest *ObservedUsage
		for _, elem := range elements {
			elemTrimmed := bytes.TrimSpace(elem)
			if len(elemTrimmed) == 0 || elemTrimmed[0] != '{' {
				return nil, false
			}
			u, present, err := extractUsageObject(wireFormat, elemTrimmed)
			if err != nil {
				return nil, false
			}
			// A later snapshot cannot clear evidence of an unsupported charge.
			if isBAICWire(wireFormat) && latest.hasCacheWrite() {
				return nil, false
			}
			if present || isBAICWire(wireFormat) {
				latest = u
			}
		}
		return latest, true
	}

	if trimmed[0] != '{' {
		return nil, false
	}
	u, _, err := extractUsageObject(wireFormat, trimmed)
	return u, err == nil
}

func extractUsageObject(wireFormat string, raw []byte) (*ObservedUsage, bool, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil || root == nil {
		return nil, false, fmt.Errorf("invalid JSON object")
	}

	var eventType string
	if rawType := root["type"]; rawType != nil && !bytes.Equal(bytes.TrimSpace(rawType), []byte("null")) {
		_ = json.Unmarshal(rawType, &eventType)
	}

	object := root
	for _, key := range []string{"interaction", "response", "message"} {
		if nested := root[key]; nested != nil && !bytes.Equal(bytes.TrimSpace(nested), []byte("null")) {
			var m map[string]json.RawMessage
			if json.Unmarshal(nested, &m) == nil && m != nil {
				object = m
			}
		}
	}

	usage := map[string]json.RawMessage{}
	foundUsageObj := false
	for _, parent := range []map[string]json.RawMessage{object, root} {
		for _, key := range []string{"usage", "usageMetadata"} {
			rawUsage := parent[key]
			if rawUsage == nil || bytes.Equal(bytes.TrimSpace(rawUsage), []byte("null")) {
				continue
			}
			var current map[string]json.RawMessage
			if json.Unmarshal(rawUsage, &current) != nil || current == nil {
				return nil, false, fmt.Errorf("invalid usage object")
			}
			foundUsageObj = true
			for field, value := range current {
				if prior, exists := usage[field]; exists && !bytes.Equal(bytes.TrimSpace(prior), bytes.TrimSpace(value)) {
					return nil, false, fmt.Errorf("conflicting usage fields")
				}
				usage[field] = value
			}
		}
	}
	if !foundUsageObj || len(usage) == 0 {
		return nil, false, nil
	}

	if wireFormat == WireAnthropic && eventType == "message_start" {
		// Anthropic message_start.output_tokens is a placeholder, never usage.
		delete(usage, "output_tokens")
	}

	counters := map[string]int64{}
	setCounter := func(name string, rawVal json.RawMessage) error {
		trimmed := bytes.TrimSpace(rawVal)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return nil
		}
		var num json.Number
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&num); err != nil {
			return fmt.Errorf("invalid usage counter %s", name)
		}
		n, err := num.Int64()
		if err != nil || n < 0 || n > 1<<53 {
			return fmt.Errorf("invalid usage counter %s", name)
		}
		if prior, exists := counters[name]; exists && prior != n {
			return fmt.Errorf("conflicting usage counter %s", name)
		}
		counters[name] = n
		return nil
	}

	mappings := map[string]string{
		"input_tokens":                "input_tokens",
		"total_input_tokens":          "input_tokens",
		"totalInputTokens":            "input_tokens",
		"promptTokenCount":            "input_tokens",
		"prompt_tokens":               "input_tokens",
		"output_tokens":               "output_tokens",
		"total_output_tokens":         "output_tokens",
		"totalOutputTokens":           "output_tokens",
		"candidatesTokenCount":        "output_tokens",
		"completion_tokens":           "output_tokens",
		"cache_read_input_tokens":     "cached_tokens",
		"total_cached_tokens":         "cached_tokens",
		"totalCachedTokens":           "cached_tokens",
		"cachedContentTokenCount":     "cached_tokens",
		"cache_creation_input_tokens": "cache_write_tokens",
		"total_thought_tokens":        "thought_tokens",
		"totalThoughtTokens":          "thought_tokens",
		"thoughtsTokenCount":          "thought_tokens",
		"total_tokens":                "total_tokens",
		"totalTokens":                 "total_tokens",
		"totalTokenCount":             "total_tokens",
	}

	if isBAICWire(wireFormat) {
		for _, field := range []string{"cache_write_tokens", "cache_creation_tokens", "cache_write_token_count", "cache_write_input_tokens"} {
			mappings[field] = "cache_write_tokens"
		}
		for _, field := range []string{"toolUsePromptTokenCount", "tool_use_prompt_token_count", "tool_use_prompt_tokens", "tool_use_tokens", "totalToolUseTokens", "total_tool_use_tokens"} {
			mappings[field] = "tool_use_prompt_tokens"
		}
		// A billed tool can incur a separate charge even with no tool prompts.
		for _, field := range []string{"billedToolCalls", "billed_tool_calls"} {
			if raw := usage[field]; raw != nil {
				var calls []json.RawMessage
				if json.Unmarshal(raw, &calls) != nil || len(calls) > 0 {
					return nil, false, fmt.Errorf("unsupported Business AI Code billed tool usage")
				}
			}
		}
	}
	for nativeKey, targetKey := range mappings {
		if rawVal := usage[nativeKey]; rawVal != nil {
			if err := setCounter(targetKey, rawVal); err != nil {
				return nil, false, err
			}
		}
	}
	// Native token tariffs cannot price tool prompts, even when the
	// provider omits those tokens from the total.
	if counters["tool_use_prompt_tokens"] != 0 {
		return nil, false, fmt.Errorf("unsupported Business AI Code tool prompt usage")
	}
	delete(counters, "tool_use_prompt_tokens")

	for _, detailKey := range []string{"input_tokens_details", "prompt_tokens_details"} {
		if rawDetail := usage[detailKey]; rawDetail != nil && !bytes.Equal(bytes.TrimSpace(rawDetail), []byte("null")) {
			var detail map[string]json.RawMessage
			if json.Unmarshal(rawDetail, &detail) != nil || detail == nil {
				return nil, false, fmt.Errorf("invalid input usage details")
			}
			if rawCached := detail["cached_tokens"]; rawCached != nil {
				if err := setCounter("cached_tokens", rawCached); err != nil {
					return nil, false, err
				}
			}
			if rawWrite := detail["cache_write_tokens"]; rawWrite != nil {
				if err := setCounter("cache_write_tokens", rawWrite); err != nil {
					return nil, false, err
				}
			}
		}
	}

	for _, detailKey := range []string{"output_tokens_details", "completion_tokens_details"} {
		if rawDetail := usage[detailKey]; rawDetail != nil && !bytes.Equal(bytes.TrimSpace(rawDetail), []byte("null")) {
			var detail map[string]json.RawMessage
			if json.Unmarshal(rawDetail, &detail) != nil || detail == nil {
				return nil, false, fmt.Errorf("invalid output usage details")
			}
			for _, field := range []string{"reasoning_tokens", "thinking_tokens"} {
				if rawThought := detail[field]; rawThought != nil {
					if err := setCounter("thought_tokens", rawThought); err != nil {
						return nil, false, err
					}
				}
			}
		}
	}

	if wireFormat == WireAnthropic {
		if rawCC := usage["cache_creation"]; rawCC != nil && !bytes.Equal(bytes.TrimSpace(rawCC), []byte("null")) {
			var cc map[string]json.RawMessage
			if json.Unmarshal(rawCC, &cc) != nil || cc == nil {
				return nil, false, fmt.Errorf("invalid cache_creation breakdown")
			}
			var sum int64
			hasBucket := false
			for key, val := range cc {
				switch key {
				case "ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens":
					if bytes.Equal(bytes.TrimSpace(val), []byte("null")) {
						continue
					}
					var n int64
					if json.Unmarshal(val, &n) != nil || n < 0 || n > 1<<53 {
						return nil, false, fmt.Errorf("invalid cache_creation bucket")
					}
					sum += n
					hasBucket = true
				default:
					return nil, false, fmt.Errorf("unrecognized cache_creation bucket %q", key)
				}
			}
			if hasBucket {
				if existing, ok := counters["cache_write_tokens"]; ok && existing != sum {
					return nil, false, fmt.Errorf("cache_creation breakdown conflicts with cache_creation_input_tokens")
				}
				counters["cache_write_tokens"] = sum
			}
		}
		if rawInput, ok := counters["input_tokens"]; ok {
			totalInput := rawInput + counters["cached_tokens"] + counters["cache_write_tokens"]
			counters["input_tokens"] = totalInput
		}
	}

	if len(counters) == 0 {
		return nil, false, nil
	}

	ptrOf := func(name string) *int64 {
		v, ok := counters[name]
		if !ok {
			return nil
		}
		return &v
	}

	out := &ObservedUsage{
		InputTokens:      ptrOf("input_tokens"),
		OutputTokens:     ptrOf("output_tokens"),
		CachedTokens:     ptrOf("cached_tokens"),
		CacheWriteTokens: ptrOf("cache_write_tokens"),
		ThoughtTokens:    ptrOf("thought_tokens"),
		TotalTokens:      ptrOf("total_tokens"),
		UsageUnknown:     false,
	}
	if err := out.validateWire(wireFormat); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// Apply the same rules to a single response, a merged stream and the
// counters supplied by a trusted processor at settlement.
func (u *ObservedUsage) validateWire(wireFormat string) error {
	if u == nil {
		return nil
	}
	if err := u.Validate(); err != nil {
		return err
	}
	switch wireFormat {
	case WireGenAI, WireBusinessAICode, WireCloudCodePA, WireAntigravityWeb:
		// Gemini reports thoughts separately from candidates. Either may
		// be larger. Other components (e.g. tool prompts) can add to total.
		var minimum int64
		for _, count := range []*int64{u.InputTokens, u.OutputTokens, u.ThoughtTokens} {
			if count != nil {
				minimum += *count
			}
		}
		if u.TotalTokens != nil && minimum > *u.TotalTokens {
			return fmt.Errorf("reported Google token components exceed total tokens")
		}
	case WireOpenAI, WireAnthropic:
		if u.OutputTokens != nil && u.ThoughtTokens != nil && *u.ThoughtTokens > *u.OutputTokens {
			return fmt.Errorf("reasoning tokens exceed completion tokens")
		}
	}
	return nil
}

// ReservationStoreOption configures a ReservationStore.
type ReservationStoreOption func(*ReservationStore)

// WithMaxEntries bounds the maximum number of active reservations in memory.
func WithMaxEntries(n int) ReservationStoreOption {
	return func(s *ReservationStore) {
		if n > 0 {
			s.maxEntries = n
		}
	}
}

// WithTTL sets the reservation expiration lifetime.
func WithTTL(d time.Duration) ReservationStoreOption {
	return func(s *ReservationStore) {
		if d > 0 {
			s.ttl = d
		}
	}
}

// WithClock overrides the clock used for reservation creation, TTL checks, and settlement.
func WithClock(clock func() time.Time) ReservationStoreOption {
	return func(s *ReservationStore) {
		if clock != nil {
			s.clock = clock
		}
	}
}

// ReservationStore is a bounded, thread-safe, ownership-enforcing in-memory
// reservation store with TTL expiration and single-use atomic settlement.
type ReservationStore struct {
	mu         sync.Mutex
	items      map[string]*Reservation
	maxEntries int
	ttl        time.Duration
	clock      func() time.Time
}

// NewReservationStore constructs a bounded ReservationStore with defaults
// MaxReservations (16384) and DefaultReservationTTL (15m).
func NewReservationStore(opts ...ReservationStoreOption) *ReservationStore {
	s := &ReservationStore{
		items:      make(map[string]*Reservation),
		maxEntries: MaxReservations,
		ttl:        DefaultReservationTTL,
		clock:      time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// NewReservationID returns a cryptographically random reservation identifier.
func NewReservationID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return "egres_" + hex.EncodeToString(b[:])
}

// Put stores a reservation bound to TenantID and PrincipalID. When the store
// is at capacity, expired entries are purged first; if still full, Put fails
// closed with ErrStoreFull.
func (s *ReservationStore) Put(res Reservation) (Reservation, error) {
	if s == nil {
		return Reservation{}, fmt.Errorf("%w: nil reservation store", ErrInvalidRequest)
	}
	if res.TenantID == "" || res.PrincipalID == "" || res.ProxyID == "" {
		return Reservation{}, fmt.Errorf("%w: reservation requires tenant_id, principal_id, and proxy_id", ErrInvalidRequest)
	}
	if res.ReservationID == "" {
		res.ReservationID = NewReservationID()
	} else if len(res.ReservationID) > MaxReservationIDBytes || !isBoundedNoControlNoSpace(res.ReservationID) {
		return Reservation{}, fmt.Errorf("%w: invalid reservation_id", ErrInvalidRequest)
	}

	now := s.clock().UTC()
	if res.CreatedAt.IsZero() {
		res.CreatedAt = now
	}
	if res.ExpiresAt.IsZero() {
		res.ExpiresAt = res.CreatedAt.Add(s.ttl)
	}
	if !res.ExpiresAt.After(res.CreatedAt) {
		return Reservation{}, fmt.Errorf("%w: reservation expires_at must follow created_at", ErrInvalidRequest)
	}
	res.Settled = false
	res.SettledAt = time.Time{}
	res.Settling = false
	res.SettlingToken = ""
	res.SettlingUntil = time.Time{}
	res.QuotaSettled = false
	res.LedgerRecordID = ""
	res.ResponseHookDecision = ""

	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.items) >= s.maxEntries {
		for id, entry := range s.items {
			if !now.Before(entry.ExpiresAt) {
				delete(s.items, id)
			}
		}
		if len(s.items) >= s.maxEntries {
			return Reservation{}, ErrStoreFull
		}
	}
	if _, exists := s.items[res.ReservationID]; exists {
		return Reservation{}, fmt.Errorf("%w: duplicate reservation_id", ErrInvalidRequest)
	}

	stored := res.Clone()
	s.items[res.ReservationID] = &stored
	return stored.Clone(), nil
}

// Claim atomically verifies ownership (exact TenantID and PrincipalID),
// single-use settlement, and TTL expiration, marking the reservation settled on
// success. Cross-tenant claims fail closed with ErrReservationNotFound; same-tenant
// wrong-principal claims fail closed with ErrReservationForbidden.
func (s *ReservationStore) Claim(tenantID, principalID, reservationID string) (Reservation, error) {
	if s == nil || reservationID == "" {
		return Reservation{}, ErrReservationNotFound
	}
	if tenantID == "" || principalID == "" {
		return Reservation{}, ErrReservationForbidden
	}

	now := s.clock().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := s.items[reservationID]
	if !ok {
		return Reservation{}, ErrReservationNotFound
	}
	if entry.TenantID != tenantID {
		return Reservation{}, ErrReservationNotFound
	}
	if entry.PrincipalID != principalID {
		return Reservation{}, ErrReservationForbidden
	}
	if entry.Settled || (entry.Settling && now.Before(entry.SettlingUntil)) {
		return Reservation{}, ErrAlreadySettled
	}
	if !now.Before(entry.ExpiresAt) {
		return Reservation{}, ErrReservationExpired
	}

	entry.Settling = false
	entry.SettlingToken = ""
	entry.SettlingUntil = time.Time{}
	entry.Settled = true
	entry.SettledAt = now
	return entry.Clone(), nil
}

// Get returns a copy of a reservation only when owned by exact (tenantID, principalID).
func (s *ReservationStore) Get(tenantID, principalID, reservationID string) (Reservation, error) {
	if s == nil || reservationID == "" {
		return Reservation{}, ErrReservationNotFound
	}
	if tenantID == "" || principalID == "" {
		return Reservation{}, ErrReservationForbidden
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := s.items[reservationID]
	if !ok {
		return Reservation{}, ErrReservationNotFound
	}
	if entry.TenantID != tenantID {
		return Reservation{}, ErrReservationNotFound
	}
	if entry.PrincipalID != principalID {
		return Reservation{}, ErrReservationForbidden
	}
	return entry.Clone(), nil
}

// BeginSettle acquires an exclusive settling lease without permanently marking
// the reservation settled so transient failures can be retried safely.
func (s *ReservationStore) BeginSettle(tenantID, principalID, reservationID string, leaseTTL time.Duration) (Reservation, string, error) {
	if s == nil || reservationID == "" {
		return Reservation{}, "", ErrReservationNotFound
	}
	if tenantID == "" || principalID == "" {
		return Reservation{}, "", ErrReservationForbidden
	}
	if leaseTTL <= 0 {
		leaseTTL = defaultSettleLeaseTTL
	}
	token, err := newSettleToken()
	if err != nil {
		return Reservation{}, "", err
	}
	now := s.clock().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := s.items[reservationID]
	if !ok {
		return Reservation{}, "", ErrReservationNotFound
	}
	if entry.TenantID != tenantID {
		return Reservation{}, "", ErrReservationNotFound
	}
	if entry.PrincipalID != principalID {
		return Reservation{}, "", ErrReservationForbidden
	}
	if entry.Settled || (entry.Settling && now.Before(entry.SettlingUntil)) {
		return Reservation{}, "", ErrAlreadySettled
	}
	if !entry.QuotaSettled && entry.LedgerRecordID == "" && !now.Before(entry.ExpiresAt) {
		return Reservation{}, "", ErrReservationExpired
	}

	entry.Settling = true
	entry.SettlingToken = token
	entry.SettlingUntil = now.Add(leaseTTL)
	return entry.Clone(), token, nil
}

// CompleteSettle commits permanent single-use settlement for an active lease.
func (s *ReservationStore) CompleteSettle(tenantID, principalID, reservationID, leaseToken string, final Reservation) error {
	if s == nil || reservationID == "" {
		return ErrReservationNotFound
	}
	if tenantID == "" || principalID == "" {
		return ErrReservationForbidden
	}
	now := s.clock().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := s.items[reservationID]
	if !ok {
		return ErrReservationNotFound
	}
	if entry.TenantID != tenantID {
		return ErrReservationNotFound
	}
	if entry.PrincipalID != principalID {
		return ErrReservationForbidden
	}
	if entry.Settled {
		return ErrAlreadySettled
	}
	if !entry.Settling || entry.SettlingToken != leaseToken {
		return ErrAlreadySettled
	}
	entry.Settling = false
	entry.SettlingToken = ""
	entry.SettlingUntil = time.Time{}
	entry.QuotaSettled = final.QuotaSettled
	entry.LedgerRecordID = final.LedgerRecordID
	entry.ResponseHookDecision = final.ResponseHookDecision
	entry.Settled = true
	entry.SettledAt = now
	return nil
}

// AbortSettleLease releases an active settling lease while preserving partial
// settlement progress so retries do not duplicate quota side effects.
func (s *ReservationStore) AbortSettleLease(tenantID, principalID, reservationID, leaseToken string, progress Reservation) error {
	if s == nil || reservationID == "" {
		return ErrReservationNotFound
	}
	if tenantID == "" || principalID == "" {
		return ErrReservationForbidden
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := s.items[reservationID]
	if !ok || entry.TenantID != tenantID || entry.PrincipalID != principalID {
		return nil
	}
	if entry.Settled || !entry.Settling || entry.SettlingToken != leaseToken {
		return nil
	}
	entry.Settling = false
	entry.SettlingToken = ""
	entry.SettlingUntil = time.Time{}
	entry.QuotaSettled = progress.QuotaSettled
	entry.LedgerRecordID = progress.LedgerRecordID
	entry.ResponseHookDecision = progress.ResponseHookDecision
	return nil
}

// Len returns the current number of entries held in the store.
func (s *ReservationStore) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}

// PutContext stores res while respecting ctx cancellation without breaking
// the legacy Put(Reservation) signature on ReservationStore.
func (s *ReservationStore) PutContext(ctx context.Context, res Reservation) (Reservation, error) {
	if err := ctx.Err(); err != nil {
		return Reservation{}, err
	}
	return s.Put(res)
}

// ClaimContext atomically verifies ownership, TTL, and single-use settlement
// while respecting ctx cancellation.
func (s *ReservationStore) ClaimContext(ctx context.Context, id, tenant, principal string) (Reservation, error) {
	if err := ctx.Err(); err != nil {
		return Reservation{}, err
	}
	return s.Claim(tenant, principal, id)
}

// Backend adapts s to ReservationBackend while preserving ReservationStore's
// existing method signatures.
func (s *ReservationStore) Backend() ReservationBackend {
	return &reservationStoreAdapter{store: s}
}

// ReservationBackend persists ownership-bound egress callout reservations
// with single-use atomic settlement.
type ReservationBackend interface {
	Put(ctx context.Context, res Reservation) (Reservation, error)
	Claim(ctx context.Context, id, tenant, principal string) (Reservation, error)
}

// SettleLeaseBackend extends ReservationBackend with short-lived settling leases
// so usage validation, hook inspection, quota settlement, and ledger writes can
// finish before permanently marking a reservation settled.
type SettleLeaseBackend interface {
	ReservationBackend
	Get(ctx context.Context, tenantID, principalID, reservationID string) (Reservation, error)
	BeginSettle(ctx context.Context, id, tenant, principal string, leaseTTL time.Duration) (Reservation, string, error)
	CompleteSettle(ctx context.Context, id, tenant, principal, leaseToken string, final Reservation) error
	AbortSettleLease(ctx context.Context, id, tenant, principal, leaseToken string, progress Reservation) error
}

type reservationStoreAdapter struct {
	store *ReservationStore
}

var (
	_ ReservationBackend = (*reservationStoreAdapter)(nil)
	_ SettleLeaseBackend = (*reservationStoreAdapter)(nil)
)

func (a *reservationStoreAdapter) Put(ctx context.Context, res Reservation) (Reservation, error) {
	if err := ctx.Err(); err != nil {
		return Reservation{}, err
	}
	if a == nil || a.store == nil {
		return Reservation{}, fmt.Errorf("%w: nil reservation store", ErrInvalidRequest)
	}
	return a.store.PutContext(ctx, res)
}

func (a *reservationStoreAdapter) Claim(ctx context.Context, id, tenant, principal string) (Reservation, error) {
	if err := ctx.Err(); err != nil {
		return Reservation{}, err
	}
	if a == nil || a.store == nil {
		return Reservation{}, ErrReservationNotFound
	}
	return a.store.ClaimContext(ctx, id, tenant, principal)
}

func (a *reservationStoreAdapter) Get(ctx context.Context, tenantID, principalID, reservationID string) (Reservation, error) {
	if err := ctx.Err(); err != nil {
		return Reservation{}, err
	}
	if a == nil || a.store == nil {
		return Reservation{}, ErrReservationNotFound
	}
	return a.store.Get(tenantID, principalID, reservationID)
}

func (a *reservationStoreAdapter) BeginSettle(ctx context.Context, id, tenant, principal string, leaseTTL time.Duration) (Reservation, string, error) {
	if err := ctx.Err(); err != nil {
		return Reservation{}, "", err
	}
	if a == nil || a.store == nil {
		return Reservation{}, "", ErrReservationNotFound
	}
	return a.store.BeginSettle(tenant, principal, id, leaseTTL)
}

func (a *reservationStoreAdapter) CompleteSettle(ctx context.Context, id, tenant, principal, leaseToken string, final Reservation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a == nil || a.store == nil {
		return ErrReservationNotFound
	}
	return a.store.CompleteSettle(tenant, principal, id, leaseToken, final)
}

func (a *reservationStoreAdapter) AbortSettleLease(ctx context.Context, id, tenant, principal, leaseToken string, progress Reservation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a == nil || a.store == nil {
		return ErrReservationNotFound
	}
	return a.store.AbortSettleLease(tenant, principal, id, leaseToken, progress)
}

// ResourceReservationStoreOption configures a ResourceReservationStore.
type ResourceReservationStoreOption func(*ResourceReservationStore)

// WithResourceReservationTTL sets the reservation expiration lifetime.
func WithResourceReservationTTL(d time.Duration) ResourceReservationStoreOption {
	return func(s *ResourceReservationStore) {
		if d > 0 {
			s.ttl = d
		}
	}
}

// WithResourceReservationClock overrides the clock used for reservation creation,
// TTL checks, and settlement.
func WithResourceReservationClock(clock func() time.Time) ResourceReservationStoreOption {
	return func(s *ResourceReservationStore) {
		if clock != nil {
			s.clock = clock
		}
	}
}

const (
	defaultSettleLeaseTTL     = 30 * time.Second
	defaultResourceCleanupCap = 64
)

func newSettleToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate settle lease token: %w", err)
	}
	return "stl_" + hex.EncodeToString(b[:]), nil
}

// ResourceReservationStore persists egress callout reservations in a
// resources.Store keyed by (tenant, KindReservation, reservation_id), using CAS
// creation (expected=0) and revision-checked CAS updates on Claim so at most
// one replica can settle a reservation.
type ResourceReservationStore struct {
	store       resources.Store
	ttl         time.Duration
	clock       func() time.Time
	mu          sync.Mutex
	lastCleanup map[string]time.Time
}

var (
	_ ReservationBackend = (*ResourceReservationStore)(nil)
	_ SettleLeaseBackend = (*ResourceReservationStore)(nil)
)

// NewResourceReservationStore creates a durable ReservationBackend backed by
// store with DefaultReservationTTL (15m) unless overridden via options.
func NewResourceReservationStore(store resources.Store, opts ...ResourceReservationStoreOption) *ResourceReservationStore {
	s := &ResourceReservationStore{
		store:       store,
		ttl:         DefaultReservationTTL,
		clock:       time.Now,
		lastCleanup: make(map[string]time.Time),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func (s *ResourceReservationStore) now() time.Time {
	if s != nil && s.clock != nil {
		return s.clock().UTC()
	}
	return time.Now().UTC()
}

func (s *ResourceReservationStore) ttlDuration() time.Duration {
	if s == nil || s.ttl <= 0 {
		return DefaultReservationTTL
	}
	return s.ttl
}

// CleanupExpired deletes up to limit expired reservation records for tenant using
// CAS revision checks, preventing unbounded store growth.
func (s *ResourceReservationStore) CleanupExpired(ctx context.Context, tenant string, limit int) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if s == nil || s.store == nil {
		return 0, fmt.Errorf("egress reservation store unavailable")
	}
	if tenant == "" {
		return 0, ErrReservationForbidden
	}
	if limit <= 0 {
		limit = defaultResourceCleanupCap
	}
	recs, err := s.store.List(ctx, tenant, KindReservation)
	if err != nil {
		return 0, err
	}
	now := s.now()
	deleted := 0
	for _, rec := range recs {
		if deleted >= limit {
			break
		}
		entry, derr := decodeReservationRecord(rec.Spec)
		if derr != nil || !s.reservationExpiredForCleanup(entry, now) {
			continue
		}
		if err := s.store.Delete(ctx, tenant, KindReservation, rec.ID, rec.Revision); err != nil {
			if errors.Is(err, resources.ErrNotFound) || errors.Is(err, resources.ErrConflict) {
				continue
			}
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}

func (s *ResourceReservationStore) reservationExpiredForCleanup(entry Reservation, now time.Time) bool {
	if !entry.Settled {
		if entry.Settling && now.Before(entry.SettlingUntil) {
			return false
		}
		if entry.QuotaSettled || entry.LedgerRecordID != "" {
			return !now.Before(entry.ExpiresAt.Add(s.ttlDuration()))
		}
		return !now.Before(entry.ExpiresAt)
	}
	if now.Before(entry.ExpiresAt) {
		return false
	}
	if entry.SettledAt.IsZero() {
		return true
	}
	return !now.Before(entry.SettledAt.Add(s.ttlDuration()))
}

func (s *ResourceReservationStore) maybeCleanupExpired(ctx context.Context, tenant string, now time.Time) {
	if s == nil || s.store == nil || tenant == "" {
		return
	}
	interval := min(s.ttlDuration(), time.Minute)
	s.mu.Lock()
	if s.lastCleanup == nil {
		s.lastCleanup = make(map[string]time.Time)
	}
	last, seen := s.lastCleanup[tenant]
	if seen && now.Before(last.Add(interval)) {
		s.mu.Unlock()
		return
	}
	s.lastCleanup[tenant] = now
	s.mu.Unlock()

	if _, err := s.CleanupExpired(ctx, tenant, defaultResourceCleanupCap); err != nil {
		slog.Debug("egress reservation cleanup failed", "tenant_id", tenant, "error", err)
	}
}

// Put persists a new unsettled reservation bound to res.TenantID and
// res.PrincipalID using CAS creation (expected=0).
func (s *ResourceReservationStore) Put(ctx context.Context, res Reservation) (Reservation, error) {
	if err := ctx.Err(); err != nil {
		return Reservation{}, err
	}
	if s == nil || s.store == nil {
		return Reservation{}, fmt.Errorf("%w: nil resource reservation store", ErrInvalidRequest)
	}
	if res.TenantID == "" || res.PrincipalID == "" || res.ProxyID == "" {
		return Reservation{}, fmt.Errorf("%w: reservation requires tenant_id, principal_id, and proxy_id", ErrInvalidRequest)
	}
	if len(res.TenantID) > 512 {
		return Reservation{}, fmt.Errorf("%w: tenant_id exceeds bounds", ErrInvalidRequest)
	}
	if res.ReservationID == "" {
		res.ReservationID = NewReservationID()
	} else if len(res.ReservationID) > MaxReservationIDBytes || !isBoundedNoControlNoSpace(res.ReservationID) {
		return Reservation{}, fmt.Errorf("%w: invalid reservation_id", ErrInvalidRequest)
	}

	now := s.now()
	s.maybeCleanupExpired(ctx, res.TenantID, now)

	if res.CreatedAt.IsZero() {
		res.CreatedAt = now
	} else {
		res.CreatedAt = res.CreatedAt.UTC()
	}
	if res.ExpiresAt.IsZero() {
		res.ExpiresAt = res.CreatedAt.Add(s.ttlDuration())
	} else {
		res.ExpiresAt = res.ExpiresAt.UTC()
	}
	if !res.ExpiresAt.After(res.CreatedAt) {
		return Reservation{}, fmt.Errorf("%w: reservation expires_at must follow created_at", ErrInvalidRequest)
	}
	res.Settled = false
	res.SettledAt = time.Time{}
	res.Settling = false
	res.SettlingToken = ""
	res.SettlingUntil = time.Time{}
	res.QuotaSettled = false
	res.LedgerRecordID = ""
	res.ResponseHookDecision = ""

	stored := res.Clone()
	raw, err := json.Marshal(stored)
	if err != nil {
		return Reservation{}, fmt.Errorf("%w: failed to encode reservation: %v", ErrInvalidRequest, err)
	}
	rec := resources.Record{
		TenantID: stored.TenantID,
		Kind:     KindReservation,
		ID:       stored.ReservationID,
		Spec:     raw,
	}
	if _, err := s.store.Put(ctx, rec, 0); err != nil {
		if errors.Is(err, resources.ErrConflict) {
			return Reservation{}, fmt.Errorf("%w: duplicate reservation_id", ErrInvalidRequest)
		}
		return Reservation{}, err
	}
	return stored.Clone(), nil
}

// Claim atomically verifies ownership (exact tenant and principal),
// single-use settlement, and TTL expiration using CAS Put(..., rec.Revision).
// At most one concurrent caller wins; losers receive ErrAlreadySettled.
func (s *ResourceReservationStore) Claim(ctx context.Context, id, tenant, principal string) (Reservation, error) {
	rec, entry, err := s.loadOwnedRecord(ctx, id, tenant, principal)
	if err != nil {
		return Reservation{}, err
	}
	now := s.now()
	if entry.Settled || (entry.Settling && now.Before(entry.SettlingUntil)) {
		return Reservation{}, ErrAlreadySettled
	}
	if !now.Before(entry.ExpiresAt) {
		return Reservation{}, ErrReservationExpired
	}

	updated := entry.Clone()
	updated.Settling = false
	updated.SettlingToken = ""
	updated.SettlingUntil = time.Time{}
	updated.Settled = true
	updated.SettledAt = now
	if err := s.putCAS(ctx, tenant, id, rec.Revision, updated); err != nil {
		return Reservation{}, err
	}
	return updated.Clone(), nil
}

// BeginSettle acquires an exclusive settling lease via CAS Put without marking
// Settled=true permanently so pre-settlement checks and transient failures are retryable.
func (s *ResourceReservationStore) BeginSettle(ctx context.Context, id, tenant, principal string, leaseTTL time.Duration) (Reservation, string, error) {
	rec, entry, err := s.loadOwnedRecord(ctx, id, tenant, principal)
	if err != nil {
		return Reservation{}, "", err
	}
	if leaseTTL <= 0 {
		leaseTTL = defaultSettleLeaseTTL
	}
	now := s.now()
	if entry.Settled || (entry.Settling && now.Before(entry.SettlingUntil)) {
		return Reservation{}, "", ErrAlreadySettled
	}
	if !entry.QuotaSettled && entry.LedgerRecordID == "" && !now.Before(entry.ExpiresAt) {
		return Reservation{}, "", ErrReservationExpired
	}
	token, err := newSettleToken()
	if err != nil {
		return Reservation{}, "", err
	}
	updated := entry.Clone()
	updated.Settling = true
	updated.SettlingToken = token
	updated.SettlingUntil = now.Add(leaseTTL)
	if err := s.putCAS(ctx, tenant, id, rec.Revision, updated); err != nil {
		return Reservation{}, "", err
	}
	return updated.Clone(), token, nil
}

// CompleteSettle commits permanent single-use settlement for an active lease.
func (s *ResourceReservationStore) CompleteSettle(ctx context.Context, id, tenant, principal, leaseToken string, final Reservation) error {
	rec, entry, err := s.loadOwnedRecord(ctx, id, tenant, principal)
	if err != nil {
		return err
	}
	if entry.Settled || !entry.Settling || entry.SettlingToken != leaseToken {
		return ErrAlreadySettled
	}
	updated := entry.Clone()
	updated.Settling = false
	updated.SettlingToken = ""
	updated.SettlingUntil = time.Time{}
	updated.QuotaSettled = final.QuotaSettled
	updated.LedgerRecordID = final.LedgerRecordID
	updated.ResponseHookDecision = final.ResponseHookDecision
	updated.Settled = true
	updated.SettledAt = s.now()
	return s.putCAS(ctx, tenant, id, rec.Revision, updated)
}

// AbortSettleLease releases an active settling lease while saving partial
// settlement progress so retries do not duplicate quota settlement.
func (s *ResourceReservationStore) AbortSettleLease(ctx context.Context, id, tenant, principal, leaseToken string, progress Reservation) error {
	rec, entry, err := s.loadOwnedRecord(ctx, id, tenant, principal)
	if err != nil {
		if errors.Is(err, ErrReservationNotFound) || errors.Is(err, ErrReservationForbidden) {
			return nil
		}
		return err
	}
	if entry.Settled || !entry.Settling || entry.SettlingToken != leaseToken {
		return nil
	}
	updated := entry.Clone()
	updated.Settling = false
	updated.SettlingToken = ""
	updated.SettlingUntil = time.Time{}
	updated.QuotaSettled = progress.QuotaSettled
	updated.LedgerRecordID = progress.LedgerRecordID
	updated.ResponseHookDecision = progress.ResponseHookDecision
	err = s.putCAS(ctx, tenant, id, rec.Revision, updated)
	if errors.Is(err, ErrAlreadySettled) {
		return nil
	}
	return err
}

func (s *ResourceReservationStore) loadOwnedRecord(ctx context.Context, id, tenant, principal string) (resources.Record, Reservation, error) {
	if err := ctx.Err(); err != nil {
		return resources.Record{}, Reservation{}, err
	}
	if s == nil || s.store == nil {
		return resources.Record{}, Reservation{}, fmt.Errorf("egress reservation store unavailable")
	}
	if id == "" || len(id) > MaxReservationIDBytes || !isBoundedNoControlNoSpace(id) {
		return resources.Record{}, Reservation{}, ErrReservationNotFound
	}
	if tenant == "" || principal == "" {
		return resources.Record{}, Reservation{}, ErrReservationForbidden
	}
	rec, err := s.store.Get(ctx, tenant, KindReservation, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return resources.Record{}, Reservation{}, ErrReservationNotFound
		}
		return resources.Record{}, Reservation{}, err
	}
	entry, err := decodeReservationRecord(rec.Spec)
	if err != nil {
		return resources.Record{}, Reservation{}, err
	}
	if entry.ReservationID != id || entry.TenantID != tenant {
		return resources.Record{}, Reservation{}, ErrReservationNotFound
	}
	if entry.PrincipalID != principal {
		return resources.Record{}, Reservation{}, ErrReservationForbidden
	}
	return rec, entry, nil
}

func (s *ResourceReservationStore) putCAS(ctx context.Context, tenant, id string, revision uint64, updated Reservation) error {
	raw, err := json.Marshal(updated)
	if err != nil {
		return err
	}
	if _, err := s.store.Put(ctx, resources.Record{
		TenantID: tenant,
		Kind:     KindReservation,
		ID:       id,
		Spec:     raw,
	}, revision); err != nil {
		if errors.Is(err, resources.ErrConflict) {
			return ErrAlreadySettled
		}
		return err
	}
	return nil
}

// Get returns a copy of a reservation only when owned by exact (tenantID, principalID).
func (s *ResourceReservationStore) Get(ctx context.Context, tenantID, principalID, reservationID string) (Reservation, error) {
	if err := ctx.Err(); err != nil {
		return Reservation{}, err
	}
	if s == nil || s.store == nil {
		return Reservation{}, fmt.Errorf("egress reservation store unavailable")
	}
	if reservationID == "" || len(reservationID) > MaxReservationIDBytes || !isBoundedNoControlNoSpace(reservationID) {
		return Reservation{}, ErrReservationNotFound
	}
	if tenantID == "" || principalID == "" {
		return Reservation{}, ErrReservationForbidden
	}
	rec, err := s.store.Get(ctx, tenantID, KindReservation, reservationID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return Reservation{}, ErrReservationNotFound
		}
		return Reservation{}, err
	}
	entry, err := decodeReservationRecord(rec.Spec)
	if err != nil {
		return Reservation{}, err
	}
	if entry.ReservationID != reservationID || entry.TenantID != tenantID {
		return Reservation{}, ErrReservationNotFound
	}
	if entry.PrincipalID != principalID {
		return Reservation{}, ErrReservationForbidden
	}
	return entry.Clone(), nil
}

func decodeReservationRecord(raw []byte) (Reservation, error) {
	if len(raw) == 0 || len(raw) > MaxEnvelopeBytes {
		return Reservation{}, fmt.Errorf("corrupt egress reservation record")
	}
	var entry Reservation
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&entry); err != nil || dec.Decode(new(any)) != io.EOF {
		return Reservation{}, fmt.Errorf("corrupt egress reservation record")
	}
	if entry.ReservationID == "" || entry.TenantID == "" || entry.PrincipalID == "" || entry.CreatedAt.IsZero() || entry.ExpiresAt.IsZero() {
		return Reservation{}, fmt.Errorf("corrupt egress reservation record")
	}
	return entry, nil
}

// PolicyOutcome is returned by EngineOptions.PolicyEvaluator.
type PolicyOutcome struct {
	Allowed          bool
	Code             string
	Message          string
	PolicyID         string
	PolicyRule       string
	ApprovalID       string
	ElevationID      string
	WWWAuthenticate  string
	AuditPolicyRules []string
	SurfaceID        string
	Tags             map[string]string
	APLabels         map[string]string
	BillingTier      string
}

// HookOutcome is returned by request/response hook callbacks.
type HookOutcome struct {
	Allowed         bool
	Decision        string
	Code            string
	Message         string
	TransformedBody json.RawMessage
	TransformedText string
}

// QuotaReservation is returned by EngineOptions.QuotaReserver.
type QuotaReservation struct {
	Allowed             bool
	Code                string
	Message             string
	QuotaAttemptID      string
	QuotaReservationID  string
	QuotaClaimFence     uint64
	QuotaClaimToken     string
	BudgetIDs           []string
	CostBasisHint       string
	RetryAfterSeconds   int64  `json:"retry_after_seconds,omitempty"`
	UsageUnknownHint    bool   `json:"usage_unknown_hint,omitempty"`
	SelfServiceTopUpURL string `json:"self_service_top_up_url,omitempty"`
	BudgetID            string `json:"budget_id,omitempty"`
	Remaining           string `json:"remaining,omitempty"`
	Reservation         string `json:"reservation,omitempty"`
}

// EngineOptions wires policy, hook, quota, and ledger callbacks into Engine.
type EngineOptions struct {
	ReservationBackend    ReservationBackend
	PolicyEvaluator       func(ctx context.Context, id Identity, target ExtractedTarget, req EvaluateRequest) (PolicyOutcome, error)
	RequestHookEvaluator  func(ctx context.Context, id Identity, target ExtractedTarget, req EvaluateRequest) (HookOutcome, error)
	ResponseHookEvaluator func(ctx context.Context, res Reservation, req SettleRequest) (HookOutcome, error)
	QuotaReserver         func(ctx context.Context, id Identity, target ExtractedTarget, req EvaluateRequest) (QuotaReservation, error)
	QuotaAborter          func(ctx context.Context, res Reservation) error
	QuotaSettler          func(ctx context.Context, res Reservation, req SettleRequest, usage *ObservedUsage, unknownExposure bool) error
	LedgerRecorder        func(ctx context.Context, res Reservation, req SettleRequest, usage *ObservedUsage, unknownExposure bool) (string, error)
}

// Engine coordinates fail-closed target extraction, policy/hook/quota admission,
// reservation binding, and single-use settlement.
type Engine struct {
	store   *ReservationStore
	backend ReservationBackend
	opts    EngineOptions
}

// NewEngine constructs an Engine backed by store (a default store is created if
// nil, unless opts.ReservationBackend is provided).
func NewEngine(store *ReservationStore, opts EngineOptions) *Engine {
	if opts.ReservationBackend != nil {
		var memStore *ReservationStore
		if store != nil {
			memStore = store
		} else if adapter, ok := opts.ReservationBackend.(*reservationStoreAdapter); ok {
			memStore = adapter.store
		}
		return &Engine{store: memStore, backend: opts.ReservationBackend, opts: opts}
	}
	if store == nil {
		store = NewReservationStore()
	}
	backend := store.Backend()
	opts.ReservationBackend = backend
	return &Engine{store: store, backend: backend, opts: opts}
}

// NewEngineWithBackend constructs an Engine backed by backend (falling back to
// opts.ReservationBackend or a default in-memory ReservationStore when nil).
func NewEngineWithBackend(backend ReservationBackend, opts EngineOptions) *Engine {
	if backend == nil {
		backend = opts.ReservationBackend
	}
	if backend == nil {
		store := NewReservationStore()
		return NewEngine(store, opts)
	}
	var memStore *ReservationStore
	if adapter, ok := backend.(*reservationStoreAdapter); ok {
		memStore = adapter.store
	}
	opts.ReservationBackend = backend
	return &Engine{store: memStore, backend: backend, opts: opts}
}

// Store returns the underlying in-memory ReservationStore, if configured.
func (e *Engine) Store() *ReservationStore {
	if e == nil {
		return nil
	}
	return e.store
}

// Backend returns the underlying ReservationBackend.
func (e *Engine) Backend() ReservationBackend {
	if e == nil {
		return nil
	}
	return e.backend
}

// Evaluate validates req, extracts the target, checks verified identity,
// policy, request hooks, and quota reservation, and stores an ownership-bound
// reservation before returning DecisionAllow.
func (e *Engine) Evaluate(ctx context.Context, id Identity, req EvaluateRequest) (EvaluateResponse, error) {
	if e == nil || e.backend == nil {
		return EvaluateResponse{Decision: DecisionDeny, Code: "ENGINE_UNAVAILABLE", Message: "egress callout engine unavailable"}, fmt.Errorf("nil egress callout engine")
	}
	if id.TenantID == "" || id.PrincipalID == "" {
		return EvaluateResponse{Decision: DecisionDeny, Code: "UNAUTHENTICATED", Message: "verified tenant and principal identity required"}, ErrReservationForbidden
	}
	norm, err := ValidateEvaluateRequest(req)
	if err != nil {
		return EvaluateResponse{Decision: DecisionDeny, Code: "INVALID_REQUEST", Message: err.Error()}, err
	}
	if id.AccessPointID != "" && norm.AccessPointID != "" && id.AccessPointID != norm.AccessPointID {
		return EvaluateResponse{Decision: DecisionDeny, Code: "ACCESS_POINT_MISMATCH", Message: "access point does not match verified context"}, fmt.Errorf("%w: access_point_id mismatch", ErrInvalidRequest)
	}
	target, err := ExtractTarget(norm)
	if err != nil {
		return EvaluateResponse{Decision: DecisionDeny, Code: "INVALID_REQUEST", Message: err.Error()}, err
	}

	res := Reservation{
		TenantID:         id.TenantID,
		PrincipalID:      id.PrincipalID,
		PrincipalDisplay: id.PrincipalDisplay,
		ActorID:          id.ActorID,
		ActorDisplay:     id.ActorDisplay,
		CallerKind:       id.CallerKind,
		ClientID:         id.ClientID,
		AccessPointID:    norm.AccessPointID,
		ProxyID:          norm.ProxyID,
		Target:           target,
		DestinationHost:  norm.DestinationHost,
		DestinationPath:  norm.DestinationPath,
		Method:           norm.Method,
		RequestID:        id.RequestID,
		TraceID:          id.TraceID,
		SpanID:           id.SpanID,
	}
	if res.AccessPointID == "" {
		res.AccessPointID = id.AccessPointID
	}

	if resp := e.evaluatePolicyStep(ctx, id, target, norm, &res); resp != nil {
		return resp.resp, resp.err
	}
	transformedBody, hookDeny := e.evaluateRequestHookStep(ctx, id, target, norm, &res)
	if hookDeny != nil {
		return hookDeny.resp, hookDeny.err
	}
	// Price the actual forwarded experience. A transform may redact content,
	// but it must not switch a model after authorization.
	if len(transformedBody) != 0 && target.Provider == modelapi.ProviderBusinessAICode {
		norm.Body = transformedBody
		forwarded, err := ExtractTarget(norm)
		if err != nil || forwarded != target {
			return EvaluateResponse{Decision: DecisionDeny, Code: "HOOK_TRANSFORM_INVALID", Message: "Business AI Code target changed after authorization"}, nil
		}
	}
	if resp := e.evaluateQuotaStep(ctx, id, target, norm, &res); resp != nil {
		return resp.resp, resp.err
	}

	if norm.RequireBAICTokenBudget && target.IsBAICGeneration() && res.CostBasisHint != BAICPrincipalTokenTariff {
		e.abortQuota(ctx, res)
		return EvaluateResponse{Decision: DecisionDeny, Code: "BAIC_TOKEN_BUDGET_REQUIRED", Message: "enable QuotaPlex with native tariffs and a required per-principal USD budget"}, nil
	}
	stored, err := e.backend.Put(ctx, res)
	if err != nil {
		e.abortQuota(ctx, res)
		return EvaluateResponse{
			Decision:         DecisionDeny,
			Code:             "RESERVATION_UNAVAILABLE",
			Message:          "unable to record egress reservation",
			PolicyID:         res.PolicyID,
			PolicyRule:       res.PolicyRule,
			AuditPolicyRules: append([]string(nil), res.AuditPolicyRules...),
			HookDecision:     res.RequestHookDecision,
			ObservedModel:    target.Model,
			ObservedProvider: target.Provider,
		}, err
	}

	return EvaluateResponse{
		Decision:         DecisionAllow,
		ReservationID:    stored.ReservationID,
		BAICTokenBudget:  stored.CostBasisHint == BAICPrincipalTokenTariff,
		PolicyID:         stored.PolicyID,
		PolicyRule:       stored.PolicyRule,
		AuditPolicyRules: append([]string(nil), stored.AuditPolicyRules...),
		HookDecision:     stored.RequestHookDecision,
		BudgetIDs:        append([]string(nil), stored.BudgetIDs...),
		ObservedModel:    target.Model,
		ObservedProvider: target.Provider,
		UsageUnknownHint: stored.UsageUnknownHint,
		TransformedBody:  transformedBody,
	}, nil
}

type evaluateDenyResult struct {
	resp EvaluateResponse
	err  error
}

func (e *Engine) evaluatePolicyStep(ctx context.Context, id Identity, target ExtractedTarget, norm EvaluateRequest, res *Reservation) *evaluateDenyResult {
	if e.opts.PolicyEvaluator == nil {
		return nil
	}
	po, err := e.opts.PolicyEvaluator(ctx, id, target, norm)
	if err != nil {
		return &evaluateDenyResult{resp: EvaluateResponse{
			Decision: DecisionDeny, Code: "POLICY_UNAVAILABLE", Message: "access policy evaluation failed",
			ObservedModel: target.Model, ObservedProvider: target.Provider,
		}, err: err}
	}
	res.PolicyID = po.PolicyID
	res.PolicyRule = po.PolicyRule
	res.ApprovalID = po.ApprovalID
	res.SurfaceID = po.SurfaceID
	res.BillingTier = po.BillingTier
	if res.BillingTier == "" && (target.WireFormat == WireBusinessAICode || target.Provider == modelapi.ProviderBusinessAICode) {
		res.BillingTier = modelapi.BillingTierUnknown
	}
	res.AuditPolicyRules = append([]string(nil), po.AuditPolicyRules...)
	if po.Tags != nil {
		res.Tags = maps.Clone(po.Tags)
	}
	if po.APLabels != nil {
		res.APLabels = maps.Clone(po.APLabels)
	}
	if !po.Allowed {
		code := po.Code
		if code == "" {
			code = "POLICY_DENIED"
		}
		msg := po.Message
		if msg == "" {
			msg = "egress request denied by access policy"
		}
		return &evaluateDenyResult{resp: EvaluateResponse{
			Decision: DecisionDeny, Code: code, Message: msg,
			PolicyID: po.PolicyID, PolicyRule: po.PolicyRule,
			AuditPolicyRules: append([]string(nil), po.AuditPolicyRules...),
			ObservedModel:    target.Model, ObservedProvider: target.Provider,
			ElevationID: po.ElevationID, WWWAuthenticate: po.WWWAuthenticate,
		}}
	}
	return nil
}

func (e *Engine) evaluateRequestHookStep(ctx context.Context, id Identity, target ExtractedTarget, norm EvaluateRequest, res *Reservation) (json.RawMessage, *evaluateDenyResult) {
	if e.opts.RequestHookEvaluator == nil {
		return nil, nil
	}
	ho, err := e.opts.RequestHookEvaluator(ctx, id, target, norm)
	if err != nil {
		return nil, &evaluateDenyResult{resp: EvaluateResponse{
			Decision: DecisionDeny, Code: "HOOK_UNAVAILABLE", Message: "request content hook evaluation failed",
			PolicyID: res.PolicyID, PolicyRule: res.PolicyRule,
			AuditPolicyRules: append([]string(nil), res.AuditPolicyRules...),
			ObservedModel:    target.Model, ObservedProvider: target.Provider,
		}, err: err}
	}
	res.RequestHookDecision = ho.Decision
	if !ho.Allowed {
		code := ho.Code
		if code == "" {
			code = "HOOK_DENIED"
		}
		msg := ho.Message
		if msg == "" {
			msg = "egress request refused by content hook"
		}
		return nil, &evaluateDenyResult{resp: EvaluateResponse{
			Decision: DecisionDeny, Code: code, Message: msg,
			PolicyID: res.PolicyID, PolicyRule: res.PolicyRule,
			AuditPolicyRules: append([]string(nil), res.AuditPolicyRules...),
			HookDecision:     ho.Decision, ObservedModel: target.Model, ObservedProvider: target.Provider,
		}}
	}
	if ho.Decision == "transform" {
		trimmed := bytes.TrimSpace(ho.TransformedBody)
		if len(trimmed) == 0 || modelapi.ValidateJSON(trimmed) != nil {
			res.RequestHookDecision = "deny"
			return nil, &evaluateDenyResult{resp: EvaluateResponse{
				Decision: DecisionDeny, Code: "HOOK_TRANSFORM_INVALID", Message: "request content hook transform returned invalid or empty JSON body",
				PolicyID: res.PolicyID, PolicyRule: res.PolicyRule,
				AuditPolicyRules: append([]string(nil), res.AuditPolicyRules...),
				HookDecision:     "deny", ObservedModel: target.Model, ObservedProvider: target.Provider,
			}}
		}
		return json.RawMessage(bytes.Clone(trimmed)), nil
	}
	return nil, nil
}

func (e *Engine) evaluateQuotaStep(ctx context.Context, id Identity, target ExtractedTarget, norm EvaluateRequest, res *Reservation) *evaluateDenyResult {
	if e.opts.QuotaReserver == nil {
		return nil
	}
	qr, err := e.opts.QuotaReserver(ctx, id, target, norm)
	if err != nil {
		return &evaluateDenyResult{resp: EvaluateResponse{
			Decision: DecisionDeny, Code: "QUOTA_UNAVAILABLE", Message: "quota admission unavailable",
			PolicyID: res.PolicyID, PolicyRule: res.PolicyRule,
			AuditPolicyRules: append([]string(nil), res.AuditPolicyRules...),
			HookDecision:     res.RequestHookDecision, ObservedModel: target.Model, ObservedProvider: target.Provider,
		}, err: err}
	}
	res.QuotaAttemptID = qr.QuotaAttemptID
	res.QuotaReservationID = qr.QuotaReservationID
	res.QuotaClaimFence = qr.QuotaClaimFence
	res.QuotaClaimToken = qr.QuotaClaimToken
	res.BudgetIDs = append([]string(nil), qr.BudgetIDs...)
	res.CostBasisHint = qr.CostBasisHint
	res.UsageUnknownHint = qr.UsageUnknownHint
	if !qr.Allowed {
		code := qr.Code
		if code == "" {
			code = "QUOTA_EXCEEDED"
		}
		msg := qr.Message
		if msg == "" {
			msg = "egress request denied by quota control"
		}
		return &evaluateDenyResult{resp: EvaluateResponse{
			Decision: DecisionDeny, Code: code, Message: msg,
			PolicyID: res.PolicyID, PolicyRule: res.PolicyRule,
			AuditPolicyRules: append([]string(nil), res.AuditPolicyRules...),
			HookDecision:     res.RequestHookDecision, BudgetIDs: append([]string(nil), qr.BudgetIDs...),
			RetryAfterSeconds: qr.RetryAfterSeconds, ObservedModel: target.Model, ObservedProvider: target.Provider,
			UsageUnknownHint: qr.UsageUnknownHint, SelfServiceTopUpURL: qr.SelfServiceTopUpURL,
			BudgetID: qr.BudgetID, Remaining: qr.Remaining, Reservation: qr.Reservation,
		}}
	}
	return nil
}

// Settle claims an ownership-bound reservation via a settling lease, validates
// and merges observed vs response usage before permanently marking settled,
// supports safe retries after transient quota/ledger failures, and settles quota
// as unknownExposure=true on usage conflicts.
func (e *Engine) Settle(ctx context.Context, id Identity, req SettleRequest) (SettleResponse, error) {
	if e == nil || e.backend == nil {
		return SettleResponse{Code: "ENGINE_UNAVAILABLE", Message: "egress callout engine unavailable"}, fmt.Errorf("nil egress callout engine")
	}
	if id.TenantID == "" || id.PrincipalID == "" {
		return SettleResponse{Code: "UNAUTHENTICATED", Message: "verified tenant and principal identity required"}, ErrReservationForbidden
	}
	if err := req.Validate(); err != nil {
		return SettleResponse{Code: "INVALID_REQUEST", Message: err.Error()}, err
	}
	if leaseBackend, ok := e.backend.(SettleLeaseBackend); ok {
		return e.settleWithLease(ctx, leaseBackend, id, req)
	}
	return e.settleDirect(ctx, id, req)
}

func settleBackendError(err error) (SettleResponse, error) {
	code := "RESERVATION_UNAVAILABLE"
	switch {
	case errors.Is(err, ErrReservationNotFound):
		code = "RESERVATION_NOT_FOUND"
	case errors.Is(err, ErrReservationForbidden):
		code = "RESERVATION_FORBIDDEN"
	case errors.Is(err, ErrReservationExpired):
		code = "RESERVATION_EXPIRED"
	case errors.Is(err, ErrAlreadySettled):
		code = "RESERVATION_ALREADY_SETTLED"
	}
	return SettleResponse{Code: code, Message: err.Error()}, err
}

func resolveSettleUsage(res Reservation, req SettleRequest) (*ObservedUsage, bool, bool) {
	hasRespBody := len(bytes.TrimSpace(req.ResponseBody)) > 0 && !bytes.Equal(bytes.TrimSpace(req.ResponseBody), []byte("null"))
	var extracted *ObservedUsage
	var hasExtracted bool
	switch {
	case hasRespBody:
		extracted, hasExtracted = ExtractUsageFromResponse(res.Target.WireFormat, req.ResponseBody)
	case req.ResponseText != "" && isSSEResponse(req.ResponseContentType, req.ResponseText):
		extracted, hasExtracted = extractUsageFromSSE(res.Target.WireFormat, []byte(req.ResponseText))
	}
	if req.ObservedUsage != nil && req.ObservedUsage.Known() && hasExtracted && usagesConflict(req.ObservedUsage, extracted) {
		return nil, true, true
	}
	usage := mergeObservedUsage(req.ObservedUsage, extracted, hasExtracted)
	if usage.validateWire(res.Target.WireFormat) != nil {
		return nil, true, true
	}
	unknownExposure := false
	switch {
	case req.Aborted:
		unknownExposure = true
	case req.HTTPStatus >= 500 || req.HTTPStatus == 0:
		unknownExposure = true
	case req.HTTPStatus >= 200 && req.HTTPStatus < 300 && !res.Target.ControlOp:
		if usage == nil || usage.UsageUnknown || !usage.Known() {
			unknownExposure = true
		}
	}
	if res.CostBasisHint == BAICPrincipalTokenTariff {
		// A refusal alone cannot establish zero billed usage. When the
		// processor supplies both sources, neither can erase uncertainty
		// or add a cache discount missing from the terminal response.
		if req.ObservedUsage != nil && req.ObservedUsage.UsageUnknown {
			unknownExposure = true
		}
		if hasRespBody || req.ResponseText != "" {
			if !extracted.CompleteBAICTokens() {
				unknownExposure = true
			} else {
				usage.CachedTokens = extracted.CachedTokens
			}
		}
		unknownExposure = unknownExposure || !usage.CompleteBAICTokens()
	}
	return usage, unknownExposure, false
}

func isSSEResponse(contentType, text string) bool {
	if contentType != "" {
		if mediaType, _, err := mime.ParseMediaType(contentType); err == nil && mediaType != "" {
			return mediaType == "text/event-stream"
		}
		return strings.EqualFold(strings.TrimSpace(contentType), "text/event-stream")
	}
	return strings.Contains(text, "data:")
}

func extractUsageFromSSE(wireFormat string, raw []byte) (*ObservedUsage, bool) {
	acc := NewSSEUsageAccumulator(wireFormat)
	acc.Feed(raw)
	usage, complete := acc.Finish(true)
	if usage == nil || !usage.Known() {
		return nil, false
	}
	if !complete {
		usage.UsageUnknown = true
	}
	return usage, true
}

func mergeLatestSSEUsage(dst, latest *ObservedUsage) *ObservedUsage {
	if latest == nil {
		return dst
	}
	if dst == nil {
		return latest.Clone()
	}
	update := func(target **int64, next *int64) {
		if next != nil {
			v := *next
			*target = &v
		}
	}
	update(&dst.InputTokens, latest.InputTokens)
	update(&dst.OutputTokens, latest.OutputTokens)
	update(&dst.CachedTokens, latest.CachedTokens)
	update(&dst.CacheWriteTokens, latest.CacheWriteTokens)
	update(&dst.ThoughtTokens, latest.ThoughtTokens)
	update(&dst.TotalTokens, latest.TotalTokens)
	if !latest.UsageUnknown {
		dst.UsageUnknown = false
	}
	return dst
}

func mergeObservedUsage(obs, ext *ObservedUsage, hasExtracted bool) *ObservedUsage {
	if !hasExtracted || ext == nil {
		return obs.Clone()
	}
	if obs == nil {
		return ext.Clone()
	}
	merged := obs.Clone()
	fill := func(dst **int64, src *int64) {
		if *dst == nil && src != nil {
			v := *src
			*dst = &v
		}
	}
	fill(&merged.InputTokens, ext.InputTokens)
	fill(&merged.OutputTokens, ext.OutputTokens)
	fill(&merged.CachedTokens, ext.CachedTokens)
	fill(&merged.CacheWriteTokens, ext.CacheWriteTokens)
	fill(&merged.ThoughtTokens, ext.ThoughtTokens)
	fill(&merged.TotalTokens, ext.TotalTokens)
	if !obs.Known() {
		merged.UsageUnknown = ext.UsageUnknown
	}
	return merged
}

type settleHookState struct {
	decision        string
	denied          bool
	code            string
	message         string
	transformedBody json.RawMessage
	transformedText string
}

func buildSettleSuccessResponse(res Reservation, sh settleHookState, unknownExposure bool) SettleResponse {
	if sh.denied {
		return SettleResponse{
			Settled:         true,
			Decision:        DecisionDeny,
			LedgerRecordID:  res.LedgerRecordID,
			HookDecision:    sh.decision,
			UnknownExposure: unknownExposure,
			Code:            sh.code,
			Message:         sh.message,
		}
	}
	return SettleResponse{
		Settled:         true,
		Decision:        DecisionAllow,
		LedgerRecordID:  res.LedgerRecordID,
		HookDecision:    sh.decision,
		UnknownExposure: unknownExposure,
		TransformedBody: sh.transformedBody,
		TransformedText: sh.transformedText,
	}
}

func (e *Engine) settleWithLease(ctx context.Context, leaseBackend SettleLeaseBackend, id Identity, req SettleRequest) (SettleResponse, error) {
	res, leaseToken, err := leaseBackend.BeginSettle(ctx, req.ReservationID, id.TenantID, id.PrincipalID, defaultSettleLeaseTTL)
	if err != nil {
		return settleBackendError(err)
	}
	usage, unknownExposure, conflict := resolveSettleUsage(res, req)
	if conflict {
		if e.opts.QuotaSettler != nil && !res.QuotaSettled {
			if qerr := e.opts.QuotaSettler(ctx, res, req, nil, true); qerr != nil {
				e.abortSettleLease(ctx, leaseBackend, req.ReservationID, id.TenantID, id.PrincipalID, leaseToken, res)
				return SettleResponse{
					Settled:         false,
					UnknownExposure: true,
					Code:            "QUOTA_SETTLE_FAILED",
					Message:         qerr.Error(),
				}, qerr
			}
			res.QuotaSettled = true
		}
		e.abortSettleLease(ctx, leaseBackend, req.ReservationID, id.TenantID, id.PrincipalID, leaseToken, res)
		return SettleResponse{
			Settled:         false,
			UnknownExposure: true,
			Code:            "USAGE_CONFLICT",
			Message:         "observed_usage conflicts with response_body usage",
		}, fmt.Errorf("%w: observed_usage conflicts with response_body usage", ErrInvalidRequest)
	}

	sh, resp, err := e.executeSettleCallbacks(ctx, &res, req, usage, unknownExposure)
	if err != nil {
		e.abortSettleLease(ctx, leaseBackend, req.ReservationID, id.TenantID, id.PrincipalID, leaseToken, res)
		return resp, err
	}

	if err := leaseBackend.CompleteSettle(ctx, req.ReservationID, id.TenantID, id.PrincipalID, leaseToken, res); err != nil {
		e.abortSettleLease(ctx, leaseBackend, req.ReservationID, id.TenantID, id.PrincipalID, leaseToken, res)
		return settleBackendError(err)
	}

	return buildSettleSuccessResponse(res, sh, unknownExposure), nil
}

func (e *Engine) settleDirect(ctx context.Context, id Identity, req SettleRequest) (SettleResponse, error) {
	res, err := e.backend.Claim(ctx, req.ReservationID, id.TenantID, id.PrincipalID)
	if err != nil {
		return settleBackendError(err)
	}
	usage, unknownExposure, conflict := resolveSettleUsage(res, req)
	if conflict {
		if e.opts.QuotaSettler != nil && !res.QuotaSettled {
			if qerr := e.opts.QuotaSettler(ctx, res, req, nil, true); qerr != nil {
				return SettleResponse{
					Settled:         false,
					UnknownExposure: true,
					Code:            "QUOTA_SETTLE_FAILED",
					Message:         qerr.Error(),
				}, qerr
			}
		}
		return SettleResponse{
			Settled:         false,
			UnknownExposure: true,
			Code:            "USAGE_CONFLICT",
			Message:         "observed_usage conflicts with response_body usage",
		}, fmt.Errorf("%w: observed_usage conflicts with response_body usage", ErrInvalidRequest)
	}
	sh, resp, err := e.executeSettleCallbacks(ctx, &res, req, usage, unknownExposure)
	if err != nil {
		return resp, err
	}
	return buildSettleSuccessResponse(res, sh, unknownExposure), nil
}

func (e *Engine) evaluateSettleResponseHook(ctx context.Context, res *Reservation, req SettleRequest) settleHookState {
	hookDecision := res.ResponseHookDecision
	if hookDecision == "" {
		hookDecision = res.RequestHookDecision
	}
	sh := settleHookState{decision: hookDecision}
	if res.ResponseHookDecision == "deny" {
		sh.denied = true
		sh.code = "HOOK_DENIED"
		sh.message = "egress response refused by content hook"
	}
	if e.opts.ResponseHookEvaluator == nil || (res.ResponseHookDecision != "" && res.ResponseHookDecision != "error" && res.ResponseHookDecision != "transform") {
		return sh
	}
	ho, herr := e.opts.ResponseHookEvaluator(ctx, *res, req)
	if herr != nil {
		res.ResponseHookDecision = "error"
		sh.decision = "error"
		sh.denied = true
		sh.code = ho.Code
		if sh.code == "" {
			sh.code = "HOOK_UNAVAILABLE"
		}
		sh.message = ho.Message
		if sh.message == "" {
			sh.message = "response content hook evaluation failed"
		}
		return sh
	}
	if ho.Decision != "" {
		hookDecision = ho.Decision
	}
	sh.decision = hookDecision
	res.ResponseHookDecision = hookDecision
	if !ho.Allowed {
		sh.denied = true
		sh.code = ho.Code
		if sh.code == "" {
			sh.code = "HOOK_DENIED"
		}
		sh.message = ho.Message
		if sh.message == "" {
			sh.message = "egress response refused by content hook"
		}
		return sh
	}
	if hookDecision == "transform" {
		trimmed := bytes.TrimSpace(ho.TransformedBody)
		hasBody := len(trimmed) > 0
		hasText := ho.TransformedText != ""
		if (!hasBody && !hasText) || (hasBody && modelapi.ValidateJSON(trimmed) != nil) {
			sh.denied = true
			sh.decision = "deny"
			res.ResponseHookDecision = "deny"
			sh.code = "HOOK_TRANSFORM_INVALID"
			sh.message = "response content hook transform returned invalid or empty body"
			return sh
		}
		if hasBody {
			sh.transformedBody = json.RawMessage(bytes.Clone(trimmed))
		}
		sh.transformedText = ho.TransformedText
	}
	return sh
}

func (e *Engine) executeSettleCallbacks(ctx context.Context, res *Reservation, req SettleRequest, usage *ObservedUsage, unknownExposure bool) (settleHookState, SettleResponse, error) {
	sh := e.evaluateSettleResponseHook(ctx, res, req)

	if e.opts.QuotaSettler != nil && !res.QuotaSettled {
		if err := e.opts.QuotaSettler(ctx, *res, req, usage, unknownExposure); err != nil {
			return sh, SettleResponse{
				Settled:         false,
				HookDecision:    sh.decision,
				UnknownExposure: unknownExposure,
				Code:            "QUOTA_SETTLE_FAILED",
				Message:         err.Error(),
			}, err
		}
		res.QuotaSettled = true
	}

	if e.opts.LedgerRecorder != nil && res.LedgerRecordID == "" {
		ledgerID, err := e.opts.LedgerRecorder(ctx, *res, req, usage, unknownExposure)
		if err != nil {
			return sh, SettleResponse{
				Settled:         false,
				HookDecision:    sh.decision,
				UnknownExposure: unknownExposure,
				Code:            "LEDGER_WRITE_FAILED",
				Message:         err.Error(),
			}, err
		}
		res.LedgerRecordID = ledgerID
	}
	return sh, SettleResponse{}, nil
}

func (e *Engine) abortSettleLease(ctx context.Context, leaseBackend SettleLeaseBackend, id, tenant, principal, leaseToken string, progress Reservation) {
	abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := leaseBackend.AbortSettleLease(abortCtx, id, tenant, principal, leaseToken, progress); err != nil {
		slog.Warn("egress callout abort settle lease failed",
			"reservation_id", id,
			"tenant_id", tenant,
			"error", err,
		)
	}
}

func usagesConflict(a, b *ObservedUsage) bool {
	if a == nil || b == nil {
		return false
	}
	diff := func(x, y *int64) bool {
		return x != nil && y != nil && *x != *y
	}
	return diff(a.InputTokens, b.InputTokens) ||
		diff(a.OutputTokens, b.OutputTokens) ||
		diff(a.CachedTokens, b.CachedTokens) ||
		diff(a.CacheWriteTokens, b.CacheWriteTokens) ||
		diff(a.ThoughtTokens, b.ThoughtTokens) ||
		diff(a.TotalTokens, b.TotalTokens)
}

func (e *Engine) abortQuota(ctx context.Context, res Reservation) {
	if e.opts.QuotaAborter == nil || res.QuotaAttemptID == "" {
		return
	}
	abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := e.opts.QuotaAborter(abortCtx, res); err != nil {
		slog.Error("egress callout quota abort failed",
			"reservation_id", res.ReservationID,
			"quota_attempt_id", res.QuotaAttemptID,
			"error", err,
		)
	}
}
