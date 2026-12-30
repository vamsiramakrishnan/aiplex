package modelapi

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/vamsiramakrishnan/aiplex/pkg/providerlimits"
)

// Provider IDs for non-Google native surfaces. A Surface without a Provider
// block keeps the Google Cloud surface contract unchanged.
const (
	ProviderOpenAI           = providerlimits.OpenAI
	ProviderAnthropic        = providerlimits.Anthropic
	ProviderAzureOpenAI      = providerlimits.AzureOpenAI
	ProviderBedrock          = providerlimits.Bedrock
	ProviderOpenAICompatible = providerlimits.OpenAICompatible
)

// Client protocol identifiers. The OpenAI/Anthropic ones equal the existing
// clientplex protocol names because the wire format is identical; the
// provider is a separate field. Bedrock formats are genuinely new.
const (
	ProtocolOpenAIChat        = "openai-chat"
	ProtocolOpenAIResponses   = "openai-responses"
	ProtocolAnthropicMessages = "anthropic-messages"
	ProtocolBedrockConverse   = "bedrock-converse"
	ProtocolBedrockInvoke     = "bedrock-invoke"
	// ProtocolOpenAIRealtime is the Realtime API WebSocket protocol
	// (wss://api.openai.com/v1/realtime?model=...).
	ProtocolOpenAIRealtime = "openai-realtime"
)

// EventStream is the AWS binary event-stream response transport
// (application/vnd.amazon.eventstream) used by Bedrock streaming operations.
const EventStream Transport = "aws-eventstream"

// Stream usage policies for Chat Completions, whose streaming usage is only
// reported when the request sets stream_options.include_usage.
const (
	StreamUsageRequire = "require" // reject a streaming request that did not ask for usage
	StreamUsageInject  = "inject"  // add stream_options.include_usage=true (the only body mutation)
	StreamUsageOff     = "off"     // forward unchanged; streaming usage may stay unknown
)

// Bedrock "Mantle" endpoint: the Anthropic Messages API on bedrock-mantle.
// Read from AWS's public documentation on 2026-11-14:
//
//   - https://docs.aws.amazon.com/bedrock/latest/userguide/inference-messages-api.html:
//     base URL https://bedrock-mantle.{region}.api.aws/anthropic/v1/messages;
//     "native access to Claude models using the Anthropic request and response
//     format"; the model id (anthropic.-prefixed) is in the body; "Set
//     anthropic-version: 2023-06-01 as an HTTP header"; authentication is an
//     Amazon Bedrock API key (x-api-key in the examples) or AWS SigV4
//     credentials; streaming is "stream": true (Server-Sent Events).
//   - https://docs.aws.amazon.com/bedrock/latest/userguide/count-tokens.html:
//     "Either a SigV4 signature with service name bedrock-mantle, or an Amazon
//     Bedrock API key passed in the x-api-key header". The SigV4 service name
//     bedrock-mantle is taken from this page: the Messages page says "AWS
//     SigV4 credentials" for bedrock-mantle without naming the service.
//   - https://docs.aws.amazon.com/bedrock/latest/userguide/endpoints.html: the
//     bedrock-mantle.{region}.api.aws endpoints serve the OpenAI-compatible
//     APIs and the Anthropic Messages API; IAM action bedrock-mantle:CreateInference.
//
// A surface that installs it serves only it: its origin is
// https://bedrock-mantle.{provider.region}.api.aws, a different host from
// Bedrock Runtime (Surface.validateProvider).
const (
	BedrockMantleMessagesOperation  = "bedrock-mantle.messages"
	AzureAnthropicMessagesOperation = "azure.anthropic.messages"
	bedrockMantleRef                = "https://docs.aws.amazon.com/bedrock/latest/userguide/inference-messages-api.html"
	azureAnthropicRef               = "https://learn.microsoft.com/en-us/azure/ai-foundry/openai/supported-models"
	// BedrockMantleAnthropicVersion is the documented anthropic-version header.
	BedrockMantleAnthropicVersion = "2023-06-01"
	// AzureAnthropicDefaultVersion is the default anthropic-version header on Azure AI Foundry.
	AzureAnthropicDefaultVersion = "2023-06-01"
	// BedrockMantleAPIKeyHeader is the documented Bedrock API key header.
	BedrockMantleAPIKeyHeader = "x-api-key"
)

// BedrockMantle reports a Bedrock surface on the bedrock-mantle endpoint.
func (s Surface) BedrockMantle() bool {
	if s.Provider == nil || s.Provider.ID != ProviderBedrock {
		return false
	}
	return s.hasOperation(BedrockMantleMessagesOperation)
}

func (s Surface) hasOperation(id string) bool {
	for _, o := range s.Operations {
		if o.ID == id {
			return true
		}
	}
	return false
}

// BedrockSigningService is the SigV4 service name of a Bedrock surface.
func (s Surface) BedrockSigningService() string {
	if s.BedrockMantle() {
		return "bedrock-mantle"
	}
	return "bedrock"
}

// CredentialScheme names how the upstream credential is presented.
type CredentialScheme string

const (
	SchemeBearer CredentialScheme = "bearer"    // Authorization: Bearer
	SchemeHeader CredentialScheme = "api-key"   // provider-named API key header
	SchemeSigV4  CredentialScheme = "aws-sigv4" // AWS Signature Version 4, service "bedrock" (or "bedrock-mantle")
	SchemeEntra  CredentialScheme = "entra"     // Microsoft Entra bearer token
	SchemeNone   CredentialScheme = "none"      // no upstream credential
)

// Provider is the operator configuration of a non-Google native surface.
// Every field is pinned by the operator; no caller value overrides it.
type Provider struct {
	ID string `json:"id"`
	// BasePath prefixes openai-compatible operation paths (default "/v1"). For
	// anthropic it is a path prefix that precedes every upstream path
	// (/v1/messages becomes <base_path>/v1/messages), for an Anthropic
	// compatible endpoint served under a prefix; clients still call /v1/messages.
	BasePath string `json:"base_path,omitempty"`
	// APIVersion is the pinned Azure api-version query value for
	// deployment-scoped operations.
	APIVersion string `json:"api_version,omitempty"`
	// Region is the Bedrock Runtime signing region; it must match the origin.
	Region string `json:"region,omitempty"`
	// Organization and Project pin OpenAI-Organization / OpenAI-Project.
	Organization string `json:"organization,omitempty"`
	Project      string `json:"project,omitempty"`
	// AnthropicVersion pins the anthropic-version header.
	AnthropicVersion string `json:"anthropic_version,omitempty"`
	// AnthropicBetas is the allowlist of caller anthropic-beta values.
	AnthropicBetas []string `json:"anthropic_betas,omitempty"`
	// StreamUsage applies to Chat Completions streaming (see constants).
	StreamUsage string `json:"stream_usage,omitempty"`
	// LimitHeaderPassthrough forwards the provider's rate-limit headers to the
	// caller. Off by default: they describe the shared upstream credential.
	LimitHeaderPassthrough bool `json:"limit_header_passthrough,omitempty"`
	// UsageSemantics is the operator's declaration of the usage contract of
	// a generic OpenAI-compatible server (openai-compatible provider only).
	// "openai" asserts OpenAI Chat Completions semantics: prompt_tokens
	// includes cached_tokens (prompt_tokens_details) and cache writes,
	// completion_tokens includes reasoning, total = prompt + completion. Only
	// then may a token profile settle compat.chat-completions; without it the
	// operation is request-count. "deepseek" asserts the same semantics plus
	// DeepSeek's context-cache fields (see deepseekCacheCounters).
	UsageSemantics string `json:"usage_semantics,omitempty"`
}

// UsageSemanticsOpenAI declares OpenAI usage semantics on a compatible server.
const UsageSemanticsOpenAI = "openai"

// UsageSemanticsDeepSeek declares DeepSeek's Chat Completions usage on a
// compatible server: OpenAI semantics, with prompt_tokens equal to
// prompt_cache_hit_tokens + prompt_cache_miss_tokens and no separately counted
// cache writes (https://api-docs.deepseek.com/api/create-chat-completion).
const UsageSemanticsDeepSeek = "deepseek"

// TokenUsageSemantics reports whether a declared usage contract lets a token
// profile settle compat.chat-completions.
func TokenUsageSemantics(semantics string) bool {
	return semantics == UsageSemanticsOpenAI || semantics == UsageSemanticsDeepSeek
}

// ProviderDescriptor is the extension point for one provider: protocols,
// operation catalog, credential schemes and native usage format per operation.
type ProviderDescriptor struct {
	ID                string             `json:"id"`
	Protocols         []string           `json:"protocols"`
	CredentialSchemes []CredentialScheme `json:"credential_schemes"`
	// APIKeyHeader is the header for SchemeHeader credentials.
	APIKeyHeader string      `json:"api_key_header,omitempty"`
	Operations   []Operation `json:"operations"`
	// DefaultStreamUsage applies when Provider.StreamUsage is empty.
	DefaultStreamUsage string `json:"default_stream_usage,omitempty"`
}

// Native usage formats. Each has its own observer in this package.
const (
	FormatOpenAIChat        = "openai-chat"
	FormatOpenAIResponses   = "openai-responses"
	FormatAnthropicMessages = "anthropic-messages"
	FormatBedrockConverse   = "bedrock-converse"
	FormatBedrockInvoke     = "bedrock-invoke" // model-specific body: Messages-shaped usage is advisory
	FormatOpenAIRealtime    = "openai-realtime"
)

type providerOp struct {
	op       Operation
	format   string
	protocol string
}

func providerCatalog() map[string][]providerOp {
	openaiRef := "https://developers.openai.com/api/reference"
	azureRef := "https://learn.microsoft.com/en-us/azure/ai-foundry/openai/api-version-lifecycle"
	bedrockRef := "https://docs.aws.amazon.com/bedrock/latest/APIReference/API_Operations_Amazon_Bedrock_Runtime.html"
	chat := func(id, path, ref string) providerOp {
		return providerOp{Operation{ID: id, Method: "POST", Path: path, Transport: SSE, Action: Invoke, SourceURL: ref}, FormatOpenAIChat, ProtocolOpenAIChat}
	}
	responses := func(id, path, ref string) providerOp {
		return providerOp{Operation{ID: id, Method: "POST", Path: path, Transport: HTTP, Action: Create, ResourceKind: "response", Stateful: true, SourceURL: ref}, FormatOpenAIResponses, ProtocolOpenAIResponses}
	}
	bedrock := func(id, suffix string, transport Transport, format, protocol string) providerOp {
		return providerOp{Operation{ID: id, Method: "POST", Path: "/model/{model}/" + suffix, Transport: transport, Action: Invoke, SourceURL: bedrockRef}, format, protocol}
	}
	catalog := map[string][]providerOp{
		ProviderOpenAI: {
			chat("openai.v1.chat-completions", "/v1/chat/completions", openaiRef+"/resources/chat/subresources/completions/methods/create"),
			responses("openai.v1.responses", "/v1/responses", openaiRef+"/resources/responses/methods/create"),
			// WebSocket sessions: request-count metered, usage advisory.
			{Operation{ID: "openai.v1.responses-websocket", Method: "GET", Path: "/v1/responses", Transport: WebSocket, Action: Invoke, ResourceKind: "response", Stateful: true, SourceURL: "https://developers.openai.com/api/docs/guides/websocket-mode"}, FormatOpenAIResponses, ProtocolOpenAIResponses},
			{Operation{ID: "openai.v1.realtime", Method: "GET", Path: "/v1/realtime", Transport: WebSocket, Action: Invoke, SourceURL: openaiRef + "/resources/realtime/server-events"}, FormatOpenAIRealtime, ProtocolOpenAIRealtime},
		},
		ProviderAnthropic: {
			{AnthropicOperations()[0], FormatAnthropicMessages, ProtocolAnthropicMessages},
		},
		ProviderAzureOpenAI: {
			chat("azure.v1.chat-completions", "/openai/v1/chat/completions", azureRef),
			responses("azure.v1.responses", "/openai/v1/responses", azureRef),
			chat("azure.deployments.chat-completions", "/openai/deployments/{model}/chat/completions", "https://learn.microsoft.com/en-us/azure/ai-foundry/openai/reference"),
			{Operation{ID: AzureAnthropicMessagesOperation, Method: "POST", Path: "/anthropic/v1/messages", Transport: SSE, Action: Invoke, SourceURL: azureAnthropicRef}, FormatAnthropicMessages, ProtocolAnthropicMessages},
		},
		ProviderBedrock: {
			bedrock("bedrock.converse", "converse", HTTP, FormatBedrockConverse, ProtocolBedrockConverse),
			bedrock("bedrock.converse-stream", "converse-stream", EventStream, FormatBedrockConverse, ProtocolBedrockConverse),
			bedrock("bedrock.invoke", "invoke", HTTP, FormatBedrockInvoke, ProtocolBedrockInvoke),
			bedrock("bedrock.invoke-stream", "invoke-with-response-stream", EventStream, FormatBedrockInvoke, ProtocolBedrockInvoke),
			{Operation{ID: BedrockMantleMessagesOperation, Method: "POST", Path: "/anthropic/v1/messages", Transport: SSE, Action: Invoke, SourceURL: bedrockMantleRef}, FormatAnthropicMessages, ProtocolAnthropicMessages},
		},
		ProviderOpenAICompatible: {
			chat("compat.chat-completions", "{base}/chat/completions", openaiRef+"/resources/chat/subresources/completions/methods/create"),
		},
	}
	// Text and utility operations (ops_*.go) append to the catalogs above.
	for provider, ops := range utilityProviderCatalog() {
		catalog[provider] = append(catalog[provider], ops...)
	}
	return withExtendedOperations(catalog)
}

// cachedProviderCatalog is the provider catalog, built once. Its values are
// read-only: callers must not append to or assign into them.
var cachedProviderCatalog = sync.OnceValue(providerCatalog)

// cachedProviderDescriptors holds one descriptor per catalog provider, built
// once from cachedProviderCatalog. Its slices are shared and read-only; only
// ProviderByID, which copies them, may hand a descriptor to a caller.
var cachedProviderDescriptors = sync.OnceValue(func() map[string]ProviderDescriptor {
	catalog := cachedProviderCatalog()
	out := make(map[string]ProviderDescriptor, len(catalog))
	for id, ops := range catalog {
		out[id] = buildProviderDescriptor(id, ops)
	}
	return out
})

// Providers returns every non-Google provider descriptor. Each call owns its slices.
func Providers() []ProviderDescriptor {
	out := []ProviderDescriptor{}
	for _, id := range []string{ProviderOpenAI, ProviderAnthropic, ProviderAzureOpenAI, ProviderBedrock, ProviderOpenAICompatible, ProviderGeminiDeveloper} {
		d, _ := ProviderByID(id)
		out = append(out, d)
	}
	return out
}

// ProviderByID returns one provider descriptor. Each call owns its slices: the
// cached descriptor is copied, so a caller cannot change what the next caller gets.
func ProviderByID(id string) (ProviderDescriptor, bool) {
	d, ok := providerDescriptor(id)
	if !ok {
		return ProviderDescriptor{}, false
	}
	d.Protocols = append([]string(nil), d.Protocols...)
	d.CredentialSchemes = append([]CredentialScheme(nil), d.CredentialSchemes...)
	d.Operations = append([]Operation(nil), d.Operations...)
	return d, true
}

// providerDescriptor returns the shared, read-only descriptor of one provider.
// Internal callers that only read a field may use it; anything handed out must
// go through ProviderByID.
func providerDescriptor(id string) (ProviderDescriptor, bool) {
	d, ok := cachedProviderDescriptors()[id]
	return d, ok
}

func buildProviderDescriptor(id string, ops []providerOp) ProviderDescriptor {
	d := ProviderDescriptor{ID: id}
	seen := map[string]bool{}
	for _, o := range ops {
		d.Operations = append(d.Operations, o.op)
		if !seen[o.protocol] {
			seen[o.protocol] = true
			d.Protocols = append(d.Protocols, o.protocol)
		}
	}
	switch id {
	case ProviderOpenAI:
		d.CredentialSchemes = []CredentialScheme{SchemeBearer}
		d.DefaultStreamUsage = StreamUsageRequire
	case ProviderAnthropic:
		d.CredentialSchemes = []CredentialScheme{SchemeHeader}
		d.APIKeyHeader = "x-api-key"
	case ProviderAzureOpenAI:
		d.CredentialSchemes = []CredentialScheme{SchemeHeader, SchemeEntra}
		d.APIKeyHeader = "api-key"
		d.DefaultStreamUsage = StreamUsageRequire
	case ProviderBedrock:
		d.CredentialSchemes = []CredentialScheme{SchemeSigV4, SchemeBearer}
	case ProviderOpenAICompatible:
		d.CredentialSchemes = []CredentialScheme{SchemeBearer, SchemeNone}
		d.DefaultStreamUsage = StreamUsageOff
	case ProviderGeminiDeveloper:
		// API key in the documented header, never in the URL query.
		d.CredentialSchemes = []CredentialScheme{SchemeHeader}
		d.APIKeyHeader = "x-goog-api-key"
	}
	return d
}

// ProviderOperations returns the native operation catalog of one provider.
func ProviderOperations(id string) []Operation {
	d, _ := ProviderByID(id)
	return d.Operations
}

// SelectProviderOperations selects an explicit subset of one provider catalog.
func SelectProviderOperations(provider string, ids ...string) ([]Operation, error) {
	all := map[string]Operation{}
	for _, o := range ProviderOperations(provider) {
		all[o.ID] = o
	}
	out := []Operation{}
	seen := map[string]bool{}
	for _, id := range ids {
		o, ok := all[id]
		if !ok || seen[id] {
			return nil, fmt.Errorf("unknown or duplicate %s operation %q", provider, id)
		}
		seen[id] = true
		out = append(out, o)
	}
	return out, nil
}

func providerOperation(provider, id string) (providerOp, bool) {
	for _, o := range cachedProviderCatalog()[provider] {
		if o.op.ID == id {
			return o, true
		}
	}
	return providerOp{}, false
}

// UsageFormat returns the native usage format of a provider operation, or "".
func UsageFormat(provider, operationID string) string {
	o, _ := providerOperation(provider, operationID)
	return o.format
}

// OperationProtocol returns the client protocol of a provider operation, or "".
func OperationProtocol(provider, operationID string) string {
	o, _ := providerOperation(provider, operationID)
	return o.protocol
}

// ProviderID is the provider of a surface: the Provider block when present,
// otherwise the Google publisher (or the protocol when no publisher is set).
func (s Surface) ProviderID() string {
	if s.Provider != nil {
		return s.Provider.ID
	}
	if s.IsBusinessAICode() {
		return ProviderBusinessAICode
	}
	if s.IsCloudCodePA() {
		return ProviderCloudCodePA
	}
	if s.Publisher != "" {
		return s.Publisher
	}
	return s.Protocol
}

// EffectiveStreamUsage returns the Chat Completions streaming usage policy.
func (p Provider) EffectiveStreamUsage() string {
	if p.StreamUsage != "" {
		return p.StreamUsage
	}
	d, _ := providerDescriptor(p.ID)
	return d.DefaultStreamUsage
}

var (
	providerModelPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,255}$`)
	bedrockARNPattern         = regexp.MustCompile(`^arn:aws(?:-[a-z0-9]+(?:-[a-z0-9]+)*)?:bedrock:[a-z0-9-]+:(([0-9]{12}|aws):(inference-profile|application-inference-profile)|([0-9]{12}|aws)?:foundation-model)/[A-Za-z0-9._:-]+$`)
	basePathPattern           = regexp.MustCompile(`^(/[A-Za-z0-9][A-Za-z0-9._-]*){1,4}$`)
	headerValuePattern        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	anthropicVersionRegex     = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	azureVersionPattern       = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}(-[A-Za-z0-9._-]+)?$`)
	providerAPIVersionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	awsRegionPattern          = regexp.MustCompile(`^[a-z]{2,6}(?:-[a-z0-9]+)+-[0-9]+$`)
)

func geminiOperationPathForVersion(path, apiVersion string) string {
	if apiVersion == "" || apiVersion == "v1beta" {
		return path
	}
	if strings.HasPrefix(path, "/v1beta/") {
		return "/" + apiVersion + "/" + strings.TrimPrefix(path, "/v1beta/")
	}
	if path == geminiLivePath {
		return strings.Replace(path, ".v1beta.", "."+apiVersion+".", 1)
	}
	return path
}

func validProviderModel(providerID string, pathModels bool, model string) bool {
	if strings.Contains(model, "..") || strings.Contains(model, "//") {
		return false
	}
	if providerID == ProviderBedrock && strings.HasPrefix(model, "arn:") {
		return bedrockARNPattern.MatchString(model) && len(model) <= 256
	}
	return providerModelPattern.MatchString(model) && (!pathModels || !strings.Contains(model, "/"))
}

func (s Surface) validateProvider() error {
	p := s.Provider
	d, ok := providerDescriptor(p.ID)
	if !ok {
		return fmt.Errorf("unsupported model provider %q", p.ID)
	}
	if !validSegment(s.ID) {
		return fmt.Errorf("surface requires a valid id")
	}
	if p.UsageSemantics != "" && (p.ID != ProviderOpenAICompatible || !TokenUsageSemantics(p.UsageSemantics)) {
		return fmt.Errorf("usage_semantics applies only to the openai-compatible provider and must be %q or %q", UsageSemanticsOpenAI, UsageSemanticsDeepSeek)
	}
	protocolOK := false
	for _, protocol := range d.Protocols {
		if s.Protocol == protocol {
			protocolOK = true
		}
	}
	if !protocolOK {
		return fmt.Errorf("protocol %q is not served by provider %s", s.Protocol, p.ID)
	}
	if s.APIVersion != "" || s.Project != "" || s.Location != "" || s.Publisher != "" || s.Endpoint != "" || len(s.DataPrefixes) > 0 || len(s.Agents) > 0 {
		return fmt.Errorf("Google surface fields do not apply to provider %s", p.ID)
	}
	if _, e := validateSurfaceOrigin(s.Origin); e != nil {
		return fmt.Errorf("surface origin must be a configured HTTP(S) origin; use provider.base_path for a path prefix: %w", e)
	}
	if p.ID == ProviderBedrock {
		if !awsRegionPattern.MatchString(p.Region) {
			return fmt.Errorf("bedrock requires a valid signing region")
		}
		if s.BedrockMantle() {
			// The Mantle host serves no Bedrock Runtime operation.
			for _, o := range s.Operations {
				if o.ID != BedrockMantleMessagesOperation {
					return fmt.Errorf("a bedrock-mantle surface serves only %s; use a separate surface for %s", BedrockMantleMessagesOperation, o.ID)
				}
			}
			if s.Protocol != ProtocolAnthropicMessages {
				return fmt.Errorf("a bedrock-mantle surface uses protocol %s", ProtocolAnthropicMessages)
			}
		} else if s.Protocol == ProtocolAnthropicMessages {
			return fmt.Errorf("protocol %s on bedrock requires the %s operation", ProtocolAnthropicMessages, BedrockMantleMessagesOperation)
		}
	}
	if p.Region != "" && p.ID != ProviderBedrock {
		return fmt.Errorf("provider.region applies only to bedrock")
	}
	if p.BasePath != "" && !basePathPattern.MatchString(p.BasePath) {
		return fmt.Errorf("provider.base_path must be an absolute path of plain segments such as /v1 (no query, fragment, dot segments or trailing slash)")
	}
	if (p.Organization != "" || p.Project != "") && p.ID != ProviderOpenAI {
		return fmt.Errorf("provider.organization/project apply only to openai")
	}
	for _, value := range []string{p.Organization, p.Project} {
		if value != "" && !headerValuePattern.MatchString(value) {
			return fmt.Errorf("invalid pinned OpenAI organization/project")
		}
	}
	if p.APIVersion != "" {
		if !providerAPIVersionPattern.MatchString(p.APIVersion) || strings.Contains(p.APIVersion, "..") {
			return fmt.Errorf("invalid provider.api_version %q", p.APIVersion)
		}
		if p.ID == ProviderGeminiDeveloper && !validAPIVersionToken(p.APIVersion) {
			return fmt.Errorf("unsupported gemini-developer provider.api_version %q", p.APIVersion)
		}
	}
	if len(s.Operations) == 0 {
		return fmt.Errorf("surface has no allowed operations")
	}
	seen := map[string]bool{}
	for _, o := range s.Operations {
		canonical, ok := providerOperation(p.ID, o.ID)
		if !ok || seen[o.ID] {
			return fmt.Errorf("operation %q is not a %s catalog operation", o.ID, p.ID)
		}
		expectedOp := canonical.op
		if p.ID == ProviderGeminiDeveloper && p.APIVersion != "" {
			versioned := expectedOp
			versioned.Path = geminiOperationPathForVersion(versioned.Path, p.APIVersion)
			if o != expectedOp && o != versioned {
				return fmt.Errorf("operation %q is not a %s catalog operation", o.ID, p.ID)
			}
		} else if o != expectedOp {
			return fmt.Errorf("operation %q is not a %s catalog operation", o.ID, p.ID)
		}
		seen[o.ID] = true
		if azureDeploymentOperation(o.ID) && !azureVersionPattern.MatchString(p.APIVersion) {
			return fmt.Errorf("deployment-scoped Azure operations require a pinned provider.api_version")
		}
	}
	validateBetas := func() error {
		seenBeta := map[string]bool{}
		for _, beta := range p.AnthropicBetas {
			if !headerValuePattern.MatchString(beta) || seenBeta[beta] {
				return fmt.Errorf("invalid or duplicate anthropic beta")
			}
			seenBeta[beta] = true
		}
		return nil
	}
	switch {
	case p.ID == ProviderAnthropic:
		if !anthropicVersionRegex.MatchString(p.AnthropicVersion) {
			return fmt.Errorf("anthropic requires a pinned anthropic_version such as 2023-06-01")
		}
		if err := validateBetas(); err != nil {
			return err
		}
	case p.ID == ProviderAzureOpenAI && seen[AzureAnthropicMessagesOperation]:
		if p.AnthropicVersion != "" && !anthropicVersionRegex.MatchString(p.AnthropicVersion) {
			return fmt.Errorf("azure anthropic_version must be YYYY-MM-DD")
		}
		if err := validateBetas(); err != nil {
			return err
		}
	case s.BedrockMantle():
		if p.AnthropicVersion != "" && !anthropicVersionRegex.MatchString(p.AnthropicVersion) {
			return fmt.Errorf("bedrock-mantle anthropic_version must be YYYY-MM-DD")
		}
		if err := validateBetas(); err != nil {
			return err
		}
	default:
		if p.AnthropicVersion != "" || len(p.AnthropicBetas) > 0 {
			return fmt.Errorf("anthropic settings apply only to anthropic, azure-openai anthropic.messages, and bedrock-mantle")
		}
	}
	switch p.StreamUsage {
	case "":
	case StreamUsageRequire, StreamUsageInject, StreamUsageOff:
		if d.DefaultStreamUsage == "" {
			return fmt.Errorf("stream_usage applies only to Chat Completions providers")
		}
	default:
		return fmt.Errorf("stream_usage must be require, inject or off")
	}
	if len(s.Models) == 0 {
		return fmt.Errorf("provider surface requires allowed models")
	}
	pathModels := false
	for _, o := range s.Operations {
		pathModels = pathModels || strings.Contains(o.Path, "{model}")
	}
	seenModel := map[string]bool{}
	for _, m := range s.Models {
		if !validProviderModel(p.ID, pathModels, m) || seenModel[m] {
			return fmt.Errorf("invalid or duplicate model identifier %q", m)
		}
		seenModel[m] = true
	}
	return nil
}

func cloneProvider(p *Provider) *Provider {
	if p == nil {
		return nil
	}
	copy := *p
	copy.AnthropicBetas = append([]string(nil), p.AnthropicBetas...)
	return &copy
}

// Credential presents the server-owned upstream credential on one request.
// Implementations must only ever be bound to the surface origin.
type Credential interface {
	Authenticate(context.Context, *http.Request) error
}

// CredentialFunc adapts a function to Credential.
type CredentialFunc func(context.Context, *http.Request) error

func (f CredentialFunc) Authenticate(ctx context.Context, r *http.Request) error { return f(ctx, r) }

// BearerCredential presents a token source as Authorization: Bearer.
func BearerCredential(source TokenSource) Credential {
	return CredentialFunc(func(ctx context.Context, r *http.Request) error {
		if source == nil {
			return fmt.Errorf("token source unavailable")
		}
		token, err := source.Token(ctx)
		if err != nil || strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n") {
			return fmt.Errorf("upstream identity unavailable")
		}
		r.Header.Set("Authorization", "Bearer "+token)
		return nil
	})
}

// NoCredential sends no upstream credential (operator-declared local models).
func NoCredential() Credential {
	return CredentialFunc(func(context.Context, *http.Request) error { return nil })
}

func azureDeploymentOperation(id string) bool {
	return id == "azure.deployments.chat-completions" || id == "azure.deployments.embeddings" || id == azureCompletionsOperation
}

// upstreamOrigin is the surface origin plus the provider's path prefix: for
// every provider except openai-compatible (which expands {base} in the route
// path itself), base_path precedes every upstream path while clients still call
// the native operation path.
func (g *Gateway) upstreamOrigin() string {
	origin := strings.TrimSuffix(g.surface.Origin, "/")
	if g.surface.Provider != nil && g.surface.Provider.ID != ProviderOpenAICompatible {
		origin += g.surface.Provider.BasePath
	}
	return origin
}
