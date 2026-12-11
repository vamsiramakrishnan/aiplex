package modelapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Business AI Code API (businessaicode.googleapis.com), which backs Antigravity
// AI developer tools in Gemini Enterprise:
//
//   - https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings:
//     enables AI developer tools on Gemini Enterprise subscriptions, requiring
//     discoveryengine.googleapis.com and businessaicode.googleapis.com,
//     governing Antigravity authorized models and third-party partner models
//     (such as Anthropic Claude Opus 5.5 and Claude Sonnet 5.5 on pay-as-you-go
//     usage above seat quota).
//   - https://docs.cloud.google.com/gemini/enterprise/docs/business-audit-logging
//     and https://docs.cloud.google.com/iam/docs/roles-permissions/businessaicode:
//     serviceName "businessaicode.googleapis.com", exposing
//     google.cloud.businessaicode.{v1alpha,v1beta,v1main}.PredictionService
//     (GenerateContent, StreamGenerateContent, QueryConfig, FetchQuotaStatus,
//     SendTelemetry), {v1alpha,v1beta}.ManagementService (FetchConfig,
//     FetchLicenses, SelfAssignLicense), and {v1alpha,v1beta}.TelemetryService
//     (SendTelemetry), with IAM permissions businessaicode.locations.{generateContent,
//     fetchQuotaStatus,queryConfiguration,selfAssignLicense,sendTelemetry}.
//   - Endpoints: global requests and :fetchLicenses default to
//     https://businessaicode.googleapis.com; regional locations (for example
//     "us" or "eu") default to https://businessaicode.{location}.rep.googleapis.com,
//     while Private Service Connect and sovereign origins are configured via Surface.Origin.
//   - Wire format for GenerateContent / StreamGenerateContent:
//     POST /{version}/projects/{project}/locations/{location}:{generateContent|streamGenerateContent}
//     carrying a flat allowlisted Gemini body ({contents, systemInstruction,
//     tools, toolConfig, generationConfig, labels}) with no "model", "project",
//     or "safetySettings" fields; the model/experience is selected via
//     {"aicode":{"experience":"<id>"}} and seat entitlement via
//     {"entitlement":{"userTier":"<tier>"}}.
const (
	ProtocolBusinessAICode = "google-businessaicode"
	ProviderBusinessAICode = "google-businessaicode"

	businessAICodeSettingsRef = "https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings"
	businessAICodeAuditRef    = "https://docs.cloud.google.com/gemini/enterprise/docs/business-audit-logging"

	BusinessAICodeGenerateOperation            = "businessaicode.generateContent"
	BusinessAICodeStreamGenerateOperation      = "businessaicode.streamGenerateContent"
	BusinessAICodeQueryConfigOperation         = "businessaicode.queryConfig"
	BusinessAICodeGetQueryConfigOperation      = "businessaicode.getQueryConfig"
	BusinessAICodeFetchQuotaStatusOperation    = "businessaicode.fetchQuotaStatus"
	BusinessAICodeGetQuotaStatusOperation      = "businessaicode.getQuotaStatus"
	BusinessAICodeFetchConfigOperation         = "businessaicode.fetchConfig"
	BusinessAICodePostFetchConfigOperation     = "businessaicode.postFetchConfig"
	BusinessAICodeFetchLicensesOperation       = "businessaicode.fetchLicenses"
	BusinessAICodeSelfAssignLicenseOperation   = "businessaicode.selfAssignLicense"
	BusinessAICodeSendTelemetryOperation       = "businessaicode.sendTelemetry"
	BusinessAICodeSendGlobalTelemetryOperation = "businessaicode.sendGlobalTelemetry"

	// User-Agent policies for BusinessAICodeConfig.UserAgentPolicy.
	UserAgentPolicyPassthrough      = "passthrough"
	UserAgentPolicyDefault          = "default"
	UserAgentPolicyOverride         = "override"
	UserAgentPolicyRequireSubstring = "require_substring"

	BusinessAICodeBillingModeIncludedPool = "included_pool"
	BusinessAICodeBillingModePayGo        = "paygo"
	BusinessAICodeBillingModeMixed        = "mixed"

	BillingTierIncludedPool = "included_pool"
	BillingTierPayGo        = "paygo"
	BillingTierUnknown      = "unknown"
)

var businessAICodeTierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// BusinessAICodeConfig configures operator-pinned parameters of a Google Cloud
// Business AI Code API surface.
type BusinessAICodeConfig struct {
	// UserTier pins entitlement.userTier on generation requests (for example
	// "gcp-ge-standard-tier" or "gcp-ge-plus-tier") and injects it when a
	// caller uses the standard GenAI client wire.
	UserTier string `json:"user_tier,omitempty"`
	// AllowedUserTiers bounds caller-supplied entitlement.userTier values when
	// UserTier is not pinned. Generation operations require UserTier or at
	// least one AllowedUserTiers entry.
	AllowedUserTiers []string `json:"allowed_user_tiers,omitempty"`
	// ClientUserAgent supplies an operator-configured User-Agent header value
	// applied according to UserAgentPolicy. When empty, incoming User-Agent
	// headers pass through unchanged after header validation.
	ClientUserAgent string `json:"client_user_agent,omitempty"`
	// UserAgentPolicy selects how ClientUserAgent is applied: "" / "default"
	// (apply when incoming User-Agent is empty, or lacks RequiredUserAgentSubstring
	// when set), "passthrough" (never rewrite), "override" (always set to
	// ClientUserAgent), or "require_substring" (set to ClientUserAgent when
	// incoming User-Agent is empty or lacks RequiredUserAgentSubstring).
	UserAgentPolicy string `json:"user_agent_policy,omitempty"`
	// RequiredUserAgentSubstring names a substring an incoming User-Agent must
	// carry before it is preserved under "default" or "require_substring".
	RequiredUserAgentSubstring string `json:"required_user_agent_substring,omitempty"`
	// AllowOverage indicates pooled requests may spill into PAYG billing
	// silently without HTTP 429; ResolvedBillingTier treats any BAIC surface
	// with overage enabled as "unknown".
	AllowOverage bool `json:"allow_overage,omitempty"`
	// BillingMode declares the operator's commercial configuration on this BAIC
	// surface: "", "included_pool", "paygo", or "mixed".
	BillingMode string `json:"billing_mode,omitempty"`
}

func cloneBusinessAICode(in *BusinessAICodeConfig) *BusinessAICodeConfig {
	if in == nil {
		return nil
	}
	cp := *in
	if len(in.AllowedUserTiers) > 0 {
		cp.AllowedUserTiers = append([]string(nil), in.AllowedUserTiers...)
	} else {
		cp.AllowedUserTiers = nil
	}
	return &cp
}

func validHeaderToken(s string) bool {
	if len(s) > 512 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

func validBusinessAICodeModel(m string) bool {
	if m == "" || len(m) > 256 || strings.TrimSpace(m) != m || strings.Contains(m, "..") || strings.ContainsAny(m, "?#%\\/") {
		return false
	}
	for i := 0; i < len(m); i++ {
		if m[i] <= 0x20 || m[i] >= 0x7f {
			return false
		}
	}
	return true
}

func validJSONArrayField(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) >= 2 && trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']'
}

// IsBusinessAICode reports whether s is a Google Cloud Business AI Code surface.
func (s Surface) IsBusinessAICode() bool {
	return s.Protocol == ProtocolBusinessAICode || s.BusinessAICode != nil
}

func is1PGoogleModel(m string) bool {
	lower := strings.ToLower(strings.TrimSpace(m))
	lower = strings.TrimPrefix(lower, "models/")
	if strings.HasPrefix(lower, "publishers/") {
		return strings.HasPrefix(lower, "publishers/google/")
	}
	for _, prefix := range []string{"gemini", "gemma", "imagen", "veo", "text-embedding", "embedding", "learnlm"} {
		if lower == prefix || strings.HasPrefix(lower, prefix+"-") {
			return true
		}
	}
	return false
}

// HasMixedModelFamilies reports whether s mixes 1P Google models and 3P/other
// models on one surface (where billing attribution is inherently unknown).
func (s Surface) HasMixedModelFamilies() bool {
	var has1P, hasOther bool
	for _, m := range s.Models {
		if strings.TrimSpace(m) == "" {
			continue
		}
		if is1PGoogleModel(m) {
			has1P = true
		} else {
			hasOther = true
		}
		if has1P && hasOther {
			return true
		}
	}
	return false
}

// ResolvedBillingTier returns the static billing tier attributable to s:
// "" on non-BAIC surfaces; otherwise "included_pool" or "paygo" only when
// BillingMode explicitly pins it, AllowOverage is false, Models is non-empty,
// and model families are not mixed; otherwise "unknown".
func (s Surface) ResolvedBillingTier() string {
	if !s.IsBusinessAICode() {
		return ""
	}
	if s.BusinessAICode == nil || s.BusinessAICode.AllowOverage || len(s.Models) == 0 || s.HasMixedModelFamilies() {
		return BillingTierUnknown
	}
	switch s.BusinessAICode.BillingMode {
	case BusinessAICodeBillingModeIncludedPool:
		return BillingTierIncludedPool
	case BusinessAICodeBillingModePayGo:
		return BillingTierPayGo
	default:
		return BillingTierUnknown
	}
}

// BusinessAICodeHost returns the canonical Google Cloud hostname for a
// Business AI Code location ("global" -> "businessaicode.googleapis.com",
// regional -> "businessaicode.<location>.rep.googleapis.com").
func BusinessAICodeHost(location string) string {
	if location == "" || location == "global" {
		return "businessaicode.googleapis.com"
	}
	return "businessaicode." + location + ".rep.googleapis.com"
}

// BusinessAICodeOperations returns the documented Business AI Code API
// operation catalog across PredictionService, ManagementService, and
// TelemetryService. Operators select an explicit subset per surface; omitting
// businessaicode.selfAssignLicense blocks seat self-assignment at the gateway.
func BusinessAICodeOperations() []Operation {
	locBase := "/{version}/projects/{project}/locations/{location}"
	return []Operation{
		{ID: BusinessAICodeGenerateOperation, Method: http.MethodPost, Path: locBase + ":generateContent", Transport: HTTP, Action: Invoke, SourceURL: businessAICodeSettingsRef},
		{ID: BusinessAICodeStreamGenerateOperation, Method: http.MethodPost, Path: locBase + ":streamGenerateContent", Transport: SSE, Action: Invoke, SourceURL: businessAICodeSettingsRef},
		{ID: BusinessAICodeQueryConfigOperation, Method: http.MethodPost, Path: locBase + ":queryConfig", Transport: HTTP, Action: Read, SourceURL: businessAICodeAuditRef},
		{ID: BusinessAICodeGetQueryConfigOperation, Method: http.MethodGet, Path: locBase + ":queryConfig", Transport: HTTP, Action: Read, SourceURL: businessAICodeAuditRef},
		{ID: BusinessAICodeFetchQuotaStatusOperation, Method: http.MethodPost, Path: locBase + ":fetchQuotaStatus", Transport: HTTP, Action: Read, SourceURL: businessAICodeAuditRef},
		{ID: BusinessAICodeGetQuotaStatusOperation, Method: http.MethodGet, Path: locBase + ":fetchQuotaStatus", Transport: HTTP, Action: Read, SourceURL: businessAICodeAuditRef},
		{ID: BusinessAICodeFetchConfigOperation, Method: http.MethodGet, Path: locBase + ":fetchConfig", Transport: HTTP, Action: Read, SourceURL: businessAICodeAuditRef},
		{ID: BusinessAICodePostFetchConfigOperation, Method: http.MethodPost, Path: locBase + ":fetchConfig", Transport: HTTP, Action: Read, SourceURL: businessAICodeAuditRef},
		{ID: BusinessAICodeFetchLicensesOperation, Method: http.MethodGet, Path: "/{version}:fetchLicenses", Transport: HTTP, Action: Read, SourceURL: businessAICodeAuditRef},
		{ID: BusinessAICodeSelfAssignLicenseOperation, Method: http.MethodPost, Path: locBase + ":selfAssignLicense", Transport: HTTP, Action: Invoke, SourceURL: businessAICodeAuditRef},
		{ID: BusinessAICodeSendTelemetryOperation, Method: http.MethodPost, Path: locBase + ":sendTelemetry", Transport: HTTP, Action: Invoke, SourceURL: businessAICodeAuditRef},
		{ID: BusinessAICodeSendGlobalTelemetryOperation, Method: http.MethodPost, Path: "/{version}:sendTelemetry", Transport: HTTP, Action: Invoke, SourceURL: businessAICodeAuditRef},
	}
}

func isBusinessAICodeOperationID(id string) bool {
	return strings.HasPrefix(id, "businessaicode.")
}

func isBusinessAICodeGeneration(op Operation) bool {
	return op.ID == BusinessAICodeGenerateOperation || op.ID == BusinessAICodeStreamGenerateOperation
}

func isBusinessAICodeStatelessNoUsage(op Operation) bool {
	return isBusinessAICodeOperationID(op.ID) && !isBusinessAICodeGeneration(op)
}

func isBusinessAICodeManagementOnly(id string) bool {
	switch id {
	case BusinessAICodeFetchConfigOperation, BusinessAICodePostFetchConfigOperation, BusinessAICodeFetchLicensesOperation, BusinessAICodeSelfAssignLicenseOperation, BusinessAICodeSendGlobalTelemetryOperation:
		return true
	}
	return false
}

func (s Surface) validateBusinessAICode() error {
	if s.Provider != nil {
		return fmt.Errorf("business_ai_code surface is a Google Cloud surface and cannot set provider")
	}
	if s.Protocol != ProtocolBusinessAICode {
		return fmt.Errorf("business_ai_code requires protocol %q", ProtocolBusinessAICode)
	}
	if !validSegment(s.ID) || !validSegment(s.Project) || !validLocationToken(s.Location) {
		return fmt.Errorf("business_ai_code surface requires valid id, project, and location")
	}
	if !validAPIVersionToken(s.APIVersion) {
		return fmt.Errorf("unsupported business_ai_code api_version %q", s.APIVersion)
	}
	if s.Publisher != "" || s.Endpoint != "" {
		return fmt.Errorf("business_ai_code surface does not use publisher or endpoint")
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
			return fmt.Errorf("invalid or duplicate business_ai_code model/experience identifier %q", m)
		}
		seenModels[m] = true
	}
	if len(s.Agents) > 0 {
		return fmt.Errorf("business_ai_code surface does not configure agents")
	}
	if s.BusinessAICode != nil {
		if s.BusinessAICode.UserTier != "" && !businessAICodeTierPattern.MatchString(s.BusinessAICode.UserTier) {
			return fmt.Errorf("invalid business_ai_code user_tier %q", s.BusinessAICode.UserTier)
		}
		seenTiers := map[string]bool{}
		for _, tier := range s.BusinessAICode.AllowedUserTiers {
			if !businessAICodeTierPattern.MatchString(tier) || seenTiers[tier] {
				return fmt.Errorf("invalid or duplicate business_ai_code allowed_user_tiers entry %q", tier)
			}
			seenTiers[tier] = true
		}
		if s.BusinessAICode.UserTier != "" && len(seenTiers) > 0 && !seenTiers[s.BusinessAICode.UserTier] {
			return fmt.Errorf("business_ai_code user_tier %q must be included in allowed_user_tiers when both are set", s.BusinessAICode.UserTier)
		}
		if ua := s.BusinessAICode.ClientUserAgent; ua != "" {
			if !validHeaderToken(ua) || strings.TrimSpace(ua) == "" {
				return fmt.Errorf("invalid business_ai_code client_user_agent")
			}
		}
		if sub := s.BusinessAICode.RequiredUserAgentSubstring; sub != "" {
			if !validHeaderToken(sub) || strings.TrimSpace(sub) == "" {
				return fmt.Errorf("invalid business_ai_code required_user_agent_substring")
			}
		}
		switch s.BusinessAICode.UserAgentPolicy {
		case "":
			if s.BusinessAICode.ClientUserAgent == "" && s.BusinessAICode.RequiredUserAgentSubstring != "" {
				return fmt.Errorf("business_ai_code required_user_agent_substring requires client_user_agent")
			}
		case UserAgentPolicyPassthrough:
			if s.BusinessAICode.RequiredUserAgentSubstring != "" {
				return fmt.Errorf("business_ai_code required_user_agent_substring cannot be set with user_agent_policy %q", UserAgentPolicyPassthrough)
			}
		case UserAgentPolicyDefault:
			if s.BusinessAICode.ClientUserAgent == "" {
				return fmt.Errorf("business_ai_code user_agent_policy %q requires client_user_agent", UserAgentPolicyDefault)
			}
		case UserAgentPolicyOverride:
			if s.BusinessAICode.ClientUserAgent == "" {
				return fmt.Errorf("business_ai_code user_agent_policy %q requires client_user_agent", UserAgentPolicyOverride)
			}
			if s.BusinessAICode.RequiredUserAgentSubstring != "" {
				return fmt.Errorf("business_ai_code required_user_agent_substring cannot be set with user_agent_policy %q", UserAgentPolicyOverride)
			}
		case UserAgentPolicyRequireSubstring:
			if s.BusinessAICode.ClientUserAgent == "" {
				return fmt.Errorf("business_ai_code user_agent_policy %q requires client_user_agent", UserAgentPolicyRequireSubstring)
			}
			if s.BusinessAICode.RequiredUserAgentSubstring == "" {
				return fmt.Errorf("business_ai_code user_agent_policy %q requires required_user_agent_substring", UserAgentPolicyRequireSubstring)
			}
		default:
			return fmt.Errorf("unsupported business_ai_code user_agent_policy %q", s.BusinessAICode.UserAgentPolicy)
		}
		switch s.BusinessAICode.BillingMode {
		case "", BusinessAICodeBillingModeIncludedPool, BusinessAICodeBillingModePayGo, BusinessAICodeBillingModeMixed:
		default:
			return fmt.Errorf("unsupported business_ai_code billing_mode %q", s.BusinessAICode.BillingMode)
		}
	}
	if len(s.Operations) == 0 {
		return fmt.Errorf("surface has no allowed operations")
	}
	catalog := map[string]Operation{}
	for _, op := range BusinessAICodeOperations() {
		catalog[op.ID] = op
	}
	seen := map[string]bool{}
	hasGen := false
	hasFetchLicenses := false
	hasSendGlobalTelemetry := false
	for _, o := range s.Operations {
		canonical, ok := catalog[o.ID]
		if !ok || seen[o.ID] {
			return fmt.Errorf("invalid or duplicate business_ai_code operation %q", o.ID)
		}
		seen[o.ID] = true
		if o.Method != canonical.Method || o.Path != canonical.Path || o.Transport != canonical.Transport || o.Action != canonical.Action || o.Stateful != canonical.Stateful || o.ResourceKind != canonical.ResourceKind {
			return fmt.Errorf("business_ai_code operation %q does not match its canonical contract", o.ID)
		}
		if s.APIVersion == "v1main" && isBusinessAICodeManagementOnly(o.ID) {
			return fmt.Errorf("operation %s is not available on api_version v1main", o.ID)
		}
		if isBusinessAICodeGeneration(o) {
			hasGen = true
		}
		if o.ID == BusinessAICodeFetchLicensesOperation {
			hasFetchLicenses = true
		}
		if o.ID == BusinessAICodeSendGlobalTelemetryOperation {
			hasSendGlobalTelemetry = true
		}
	}
	if hasGen {
		if len(s.Models) == 0 {
			return fmt.Errorf("business_ai_code generation operations require allowed models")
		}
		if s.BusinessAICode == nil || (s.BusinessAICode.UserTier == "" && len(s.BusinessAICode.AllowedUserTiers) == 0) {
			return fmt.Errorf("business_ai_code generation operations require business_ai_code.user_tier or allowed_user_tiers")
		}
	}
	if (hasFetchLicenses || hasSendGlobalTelemetry) && s.Location != "global" {
		return fmt.Errorf("global business_ai_code operations (fetchLicenses, sendGlobalTelemetry) are served only on location \"global\"")
	}
	return nil
}

func (s Surface) resolveBusinessAICodeTier(candidate string) (string, error) {
	if s.BusinessAICode == nil {
		return "", errors.New("business_ai_code entitlement configuration missing")
	}
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		if s.BusinessAICode.UserTier != "" {
			return s.BusinessAICode.UserTier, nil
		}
		return "", errors.New("entitlement.userTier is required")
	}
	if !businessAICodeTierPattern.MatchString(candidate) {
		return "", errors.New("invalid entitlement.userTier")
	}
	if s.BusinessAICode.UserTier != "" {
		if candidate != s.BusinessAICode.UserTier {
			return "", errors.New("entitlement.userTier does not match pinned surface user_tier")
		}
		return candidate, nil
	}
	for _, allowed := range s.BusinessAICode.AllowedUserTiers {
		if candidate == allowed {
			return candidate, nil
		}
	}
	return "", errors.New("entitlement.userTier is not allowed by surface")
}

// TranslateGenAIToBusinessAICode converts a standard Google GenAI
// generateContent / streamGenerateContent JSON request body and path-selected
// experience into a flat, field-allowlisted Business AI Code payload with
// aicode.experience and entitlement.userTier populated.
//
// Any caller-supplied inline "model" must match experience; "model", "project",
// and "safetySettings" / "safety_settings" are dropped because businessaicode
// rejects unknown top-level fields with 400. Any other unrecognized top-level
// field is rejected fail-closed so unvalidated exposure features never slip
// past admission.
func TranslateGenAIToBusinessAICode(s Surface, experience string, body []byte) ([]byte, error) {
	if !s.IsBusinessAICode() {
		return nil, fmt.Errorf("surface %q is not a business_ai_code surface", s.ID)
	}
	g := Gateway{surface: s}
	if !g.allowedModel(experience) {
		return nil, &providerRequestError{status: http.StatusForbidden, code: "MODEL_NOT_ALLOWED", message: "model is not allowed"}
	}
	if err := validateJSON(body); err != nil {
		return nil, badRequest("invalid native JSON: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		return nil, badRequest("JSON object required")
	}
	if err := rejectCaseVariants(doc, businessAICodeReservedKeys...); err != nil {
		return nil, err
	}
	if rawModel := doc["model"]; rawModel != nil && !bytes.Equal(bytes.TrimSpace(rawModel), []byte("null")) {
		var m string
		if json.Unmarshal(rawModel, &m) != nil || geminiModelName(m) != experience {
			return nil, forbidden("body model differs from path model")
		}
	}
	callerTier := ""
	if rawEnt := doc["entitlement"]; rawEnt != nil && !bytes.Equal(bytes.TrimSpace(rawEnt), []byte("null")) {
		parsedTier, err := parseBusinessAICodeEntitlement(rawEnt)
		if err != nil {
			return nil, badRequest("%s", err.Error())
		}
		callerTier = parsedTier
	}
	tier, err := s.resolveBusinessAICodeTier(callerTier)
	if err != nil {
		return nil, forbidden(err.Error())
	}
	if rawAICode := doc["aicode"]; rawAICode != nil && !bytes.Equal(bytes.TrimSpace(rawAICode), []byte("null")) {
		parsedExp, err := parseBusinessAICodeExperience(rawAICode)
		if err != nil {
			return nil, badRequest("%s", err.Error())
		}
		if parsedExp != experience {
			return nil, forbidden("aicode.experience differs from path model")
		}
	}
	out := map[string]json.RawMessage{}
	copyPair := func(camel, snake string) error {
		cRaw, hasC := doc[camel]
		sRaw, hasS := doc[snake]
		if hasC && hasS {
			return badRequest("conflicting %s and %s", camel, snake)
		}
		if hasC {
			out[camel] = cRaw
		} else if hasS {
			out[camel] = sRaw
		}
		return nil
	}
	for key := range doc {
		switch key {
		case "contents", "tools", "labels":
			out[key] = doc[key]
		case "systemInstruction", "system_instruction", "toolConfig", "tool_config", "generationConfig", "generation_config":
			// Handled via copyPair below.
		case "model", "project", "safetySettings", "safety_settings", "aicode", "entitlement":
			// Stripped or replaced cleanly below.
		default:
			return nil, badRequest("unsupported business_ai_code request field %q", key)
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
	if !validJSONArrayField(out["contents"]) {
		return nil, badRequest("contents is required")
	}
	expJSON, _ := json.Marshal(map[string]string{"experience": experience})
	entJSON, _ := json.Marshal(map[string]string{"userTier": tier})
	out["aicode"] = expJSON
	out["entitlement"] = entJSON
	return json.Marshal(out)
}

func parseBusinessAICodeExperience(raw json.RawMessage) (string, error) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil || len(obj) != 1 || obj["experience"] == nil {
		return "", errors.New("aicode must be an object containing only experience")
	}
	var exp string
	if json.Unmarshal(obj["experience"], &exp) != nil || strings.TrimSpace(exp) == "" || exp != strings.TrimSpace(exp) {
		return "", errors.New("aicode.experience must be a non-empty string")
	}
	return exp, nil
}

func parseBusinessAICodeEntitlement(raw json.RawMessage) (string, error) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil || len(obj) != 1 || obj["userTier"] == nil {
		return "", errors.New("entitlement must be an object containing only userTier")
	}
	var tier string
	if json.Unmarshal(obj["userTier"], &tier) != nil || strings.TrimSpace(tier) == "" || tier != strings.TrimSpace(tier) {
		return "", errors.New("entitlement.userTier must be a non-empty string")
	}
	return tier, nil
}

// validateBusinessAICodeBody validates and normalizes a native Business AI Code
// request body before authorization and quota preparation.
func (g *Gateway) validateBusinessAICodeBody(op Operation, metadata *Metadata, body []byte) ([]byte, error) {
	if op.ID == BusinessAICodeSelfAssignLicenseOperation {
		if len(bytes.TrimSpace(body)) == 0 {
			tier, err := g.surface.resolveBusinessAICodeTier("")
			if err != nil {
				return nil, forbidden(err.Error())
			}
			return json.Marshal(map[string]string{"userTier": tier})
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
		candidateTier := ""
		for key, raw := range doc {
			switch key {
			case "userTier":
				if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
					continue
				}
				var ut string
				if json.Unmarshal(raw, &ut) != nil || strings.TrimSpace(ut) == "" || ut != strings.TrimSpace(ut) {
					return nil, badRequest("userTier must be a non-empty string")
				}
				if candidateTier != "" && candidateTier != ut {
					return nil, badRequest("conflicting userTier and entitlement.userTier")
				}
				candidateTier = ut
			case "entitlement":
				if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
					continue
				}
				et, err := parseBusinessAICodeEntitlement(raw)
				if err != nil {
					return nil, badRequest("%s", err.Error())
				}
				if candidateTier != "" && candidateTier != et {
					return nil, badRequest("conflicting userTier and entitlement.userTier")
				}
				candidateTier = et
			default:
				return nil, badRequest("unsupported selfAssignLicense field %q", key)
			}
		}
		tier, err := g.surface.resolveBusinessAICodeTier(candidateTier)
		if err != nil {
			return nil, forbidden(err.Error())
		}
		return json.Marshal(map[string]string{"userTier": tier})
	}
	if !isBusinessAICodeGeneration(op) {
		if op.Method == http.MethodGet {
			if len(bytes.TrimSpace(body)) != 0 {
				return nil, badRequest("GET operation does not accept a request body")
			}
			return body, nil
		}
		if len(bytes.TrimSpace(body)) == 0 {
			return body, nil
		}
		if err := validateJSON(body); err != nil {
			return nil, badRequest("invalid native JSON: %v", err)
		}
		if err := g.validateDataURIs(body, metadata); err != nil {
			return nil, forbidden(err.Error())
		}
		return body, nil
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, badRequest("generation request body is required")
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
	if err := rejectCaseVariants(doc, businessAICodeReservedKeys...); err != nil {
		return nil, err
	}
	rawAICode := doc["aicode"]
	if rawAICode == nil {
		return nil, badRequest("aicode.experience is required")
	}
	exp, err := parseBusinessAICodeExperience(rawAICode)
	if err != nil {
		return nil, badRequest("%s", err.Error())
	}
	if !g.allowedModel(exp) {
		return nil, &providerRequestError{status: http.StatusForbidden, code: "MODEL_NOT_ALLOWED", message: "model is not allowed"}
	}
	if metadata.Model != "" && metadata.Model != exp {
		return nil, forbidden("aicode.experience differs from bound model")
	}
	metadata.Model = exp

	candidateTier := ""
	needRewrite := false
	if rawEnt := doc["entitlement"]; rawEnt != nil && !bytes.Equal(bytes.TrimSpace(rawEnt), []byte("null")) {
		t, err := parseBusinessAICodeEntitlement(rawEnt)
		if err != nil {
			return nil, badRequest("%s", err.Error())
		}
		candidateTier = t
	} else {
		needRewrite = true
	}
	tier, err := g.surface.resolveBusinessAICodeTier(candidateTier)
	if err != nil {
		return nil, forbidden(err.Error())
	}

	out := map[string]json.RawMessage{}
	copyPair := func(camel, snake string) error {
		cRaw, hasC := doc[camel]
		sRaw, hasS := doc[snake]
		if hasC && hasS {
			return badRequest("conflicting %s and %s", camel, snake)
		}
		if hasC {
			out[camel] = cRaw
		} else if hasS {
			out[camel] = sRaw
			needRewrite = true
		}
		return nil
	}
	for key := range doc {
		switch key {
		case "contents", "tools", "labels", "aicode", "entitlement":
			out[key] = doc[key]
		case "systemInstruction", "system_instruction", "toolConfig", "tool_config", "generationConfig", "generation_config":
		default:
			// Notably rejects "model", "project", "safetySettings", "cachedContent".
			return nil, badRequest("unsupported business_ai_code request field %q", key)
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
	if !validJSONArrayField(out["contents"]) {
		return nil, badRequest("contents is required")
	}
	if !needRewrite {
		return body, nil
	}
	entJSON, _ := json.Marshal(map[string]string{"userTier": tier})
	out["entitlement"] = entJSON
	normalized, err := json.Marshal(out)
	if err != nil {
		return nil, badRequest("invalid request body")
	}
	return normalized, nil
}

var (
	aicodeHeaderIDPattern      = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,256}$`)
	businessAICodeReservedKeys = []string{
		"model", "project", "aicode", "entitlement", "contents",
		"systemInstruction", "system_instruction",
		"tools", "toolConfig", "tool_config",
		"generationConfig", "generation_config",
		"safetySettings", "safety_settings",
		"labels", "cachedContent", "cached_content",
	}
)

func applyBusinessAICodeHeaders(s Surface, out, in http.Header) error {
	if !s.IsBusinessAICode() {
		return nil
	}
	var cfg codeAssistHeaderConfig
	if s.BusinessAICode != nil {
		cfg = codeAssistHeaderConfig{
			ClientUserAgent:            s.BusinessAICode.ClientUserAgent,
			UserAgentPolicy:            s.BusinessAICode.UserAgentPolicy,
			RequiredUserAgentSubstring: s.BusinessAICode.RequiredUserAgentSubstring,
		}
	}
	return applyCodeAssistHeaders(cfg, out, in)
}

func stripCredentialQueryParams(query url.Values) {
	for k := range query {
		switch strings.ToLower(k) {
		case "key", "access_token", "oauth_token", "api_key", "x-api-key":
			query.Del(k)
		}
	}
}

func sanitizeGoogleQuery(s Surface, op Operation, rawQuery string) (string, error) {
	if s.IsBusinessAICode() {
		if rawQuery == "" {
			return "", nil
		}
		if op.ID != BusinessAICodeStreamGenerateOperation || strings.Contains(rawQuery, ";") {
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
	query := (&url.URL{RawQuery: rawQuery}).Query()
	stripCredentialQueryParams(query)
	return query.Encode(), nil
}

type unwrapBusinessAICodeKey struct{}

// WithUnwrapBusinessAICodeResponse marks a request context so Business AI Code
// {"response": {...}} unary, JSON-array, and SSE frames are unwrapped into
// top-level GenerateContentResponse payloads when delivered to a GenAI wire caller.
func WithUnwrapBusinessAICodeResponse(ctx context.Context) context.Context {
	return context.WithValue(ctx, unwrapBusinessAICodeKey{}, true)
}

func withoutUnwrapBusinessAICodeResponse(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	return context.WithValue(ctx, unwrapBusinessAICodeKey{}, false)
}

func shouldUnwrapBusinessAICodeResponse(ctx context.Context, s Surface) bool {
	if ctx == nil || !s.IsBusinessAICode() {
		return false
	}
	v, _ := ctx.Value(unwrapBusinessAICodeKey{}).(bool)
	return v
}

func unwrapBusinessAICodeObject(data []byte) ([]byte, bool) {
	var outer map[string]json.RawMessage
	if err := json.Unmarshal(data, &outer); err != nil || outer == nil {
		return data, false
	}
	if _, hasCandidates := outer["candidates"]; hasCandidates {
		return data, false
	}
	rawResp, ok := outer["response"]
	if !ok {
		return data, false
	}
	trimmedResp := bytes.TrimSpace(rawResp)
	if len(trimmedResp) == 0 || trimmedResp[0] != '{' {
		return data, false
	}
	var inner map[string]json.RawMessage
	if err := json.Unmarshal(rawResp, &inner); err != nil || inner == nil {
		return data, false
	}
	for _, k := range []string{"modelVersion", "responseId", "traceId"} {
		if v, ok := outer[k]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			if _, exists := inner[k]; !exists {
				inner[k] = v
			}
		}
	}
	out, err := json.Marshal(inner)
	if err != nil {
		return data, false
	}
	return out, true
}

// UnwrapBusinessAICodeJSON unwraps Business AI Code {"response": {...}} objects
// (and JSON arrays of them) into top-level GenerateContentResponse JSON,
// preserving outer modelVersion/responseId/traceId when absent inside response.
func UnwrapBusinessAICodeJSON(data []byte) []byte {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return data
	}
	switch trimmed[0] {
	case '{':
		if out, changed := unwrapBusinessAICodeObject(data); changed {
			return out
		}
		return data
	case '[':
		var elems []json.RawMessage
		if err := json.Unmarshal(data, &elems); err != nil {
			return data
		}
		anyChanged := false
		for i, elem := range elems {
			if out, changed := unwrapBusinessAICodeObject(elem); changed {
				elems[i] = out
				anyChanged = true
			}
		}
		if !anyChanged {
			return data
		}
		out, err := json.Marshal(elems)
		if err != nil {
			return data
		}
		return out
	default:
		return data
	}
}

func unwrapBusinessAICodeSSEEvent(raw []byte) []byte {
	var data []byte
	found := false
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		if bytes.HasPrefix(line, []byte("data:")) {
			part := bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" "))
			if found {
				data = append(data, '\n')
			}
			data = append(data, part...)
			found = true
		}
	}
	if !found || len(data) == 0 || bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		return raw
	}
	unwrapped := UnwrapBusinessAICodeJSON(data)
	if bytes.Equal(unwrapped, data) {
		return raw
	}
	eol := []byte("\n")
	if bytes.Contains(raw, []byte("\r\n")) {
		eol = []byte("\r\n")
	}
	trimmedRaw := raw
	hasTerminator := false
	if bytes.HasSuffix(trimmedRaw, []byte("\r\n\r\n")) {
		trimmedRaw = trimmedRaw[:len(trimmedRaw)-4]
		hasTerminator = true
	} else if bytes.HasSuffix(trimmedRaw, []byte("\n\n")) {
		trimmedRaw = trimmedRaw[:len(trimmedRaw)-2]
		hasTerminator = true
	} else if bytes.Equal(trimmedRaw, []byte("\r\n")) || bytes.Equal(trimmedRaw, []byte("\n")) {
		return raw
	} else {
		trimmedRaw = bytes.TrimSuffix(bytes.TrimSuffix(trimmedRaw, []byte("\n")), []byte("\r"))
	}
	var out bytes.Buffer
	wroteData := false
	for _, line := range bytes.Split(trimmedRaw, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		if bytes.HasPrefix(line, []byte("data:")) {
			if !wroteData {
				for _, dl := range bytes.Split(unwrapped, []byte("\n")) {
					out.WriteString("data: ")
					out.Write(dl)
					out.Write(eol)
				}
				wroteData = true
			}
			continue
		}
		out.Write(line)
		out.Write(eol)
	}
	if hasTerminator {
		out.Write(eol)
	}
	return out.Bytes()
}

func unwrapBusinessAICodeSSEStream(body []byte) []byte {
	if len(body) == 0 {
		return body
	}
	var out bytes.Buffer
	start := 0
	at := 0
	for at < len(body) {
		end := bytes.IndexByte(body[at:], '\n')
		if end < 0 {
			break
		}
		end += at
		line := bytes.TrimSuffix(body[at:end], []byte("\r"))
		next := end + 1
		if len(line) == 0 {
			out.Write(unwrapBusinessAICodeSSEEvent(body[start:next]))
			start = next
		}
		at = next
	}
	if start < len(body) {
		out.Write(unwrapBusinessAICodeSSEEvent(body[start:]))
	}
	return out.Bytes()
}

// CanonicalSurface returns a deep-cloned, canonicalized copy of s (normalizing
// empty slices to nil) suitable for deterministic equality checks.
func CanonicalSurface(s Surface) Surface {
	return cloneSurface(s)
}

// IsBusinessAICodeControlOperation reports whether op is a stateless Business
// AI Code management, configuration, license, quota-status, or telemetry
// operation rather than a token-metered generation operation.
func IsBusinessAICodeControlOperation(op Operation) bool {
	return strings.HasPrefix(op.ID, "businessaicode.") && !isBusinessAICodeGeneration(op)
}
