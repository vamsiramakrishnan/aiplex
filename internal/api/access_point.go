package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// AccessPointKind is the tenant resource kind of an access point: one stable
// URL (/ap/{id}/…) that is the enforcement point for identity, access, QoS
// and quota in front of models, tools and skills.
const AccessPointKind = "access-point"

// Caller kinds are derived from verified identity, never from the request.
const (
	CallerAgent  = "agent"
	CallerUser   = "user"
	CallerClient = "client"
)

// SkillTenantLabel is the instance label that binds a deployed skill server
// to a tenant. Registry instances carry no other tenant fact.
const SkillTenantLabel = "aiplex.tenant"

// AccessPoint is the saved specification. Unknown fields are rejected.
type AccessPoint struct {
	ID                string              `json:"id"`
	DisplayName       string              `json:"display_name,omitempty"`
	CallerKinds       []string            `json:"caller_kinds"`
	Subjects          AccessPointSubjects `json:"subjects"`
	Models            []AccessPointModel  `json:"models,omitempty"`
	Tools             []AccessPointTool   `json:"tools,omitempty"`
	Skills            []AccessPointSkill  `json:"skills,omitempty"`
	Agents            []AccessPointAgent  `json:"agents,omitempty"`
	MemoryNamespaces  []string            `json:"memory_namespaces,omitempty"`
	MinSkillTrustTier string              `json:"min_skill_trust_tier,omitempty"`
	MinAgentTrustTier string              `json:"min_agent_trust_tier,omitempty"`
	SkillRules        []toolpolicy.Rule   `json:"skill_rules,omitempty"`
	AgentRules        []toolpolicy.Rule   `json:"agent_rules,omitempty"`
	QoS               *AccessPointQoS     `json:"qos,omitempty"`
	// Project is a free-form label an administrator sets here. Tenant budgets
	// may select it as a member (members.projects); it is trusted because only
	// an administrator can set it, and it is never read from a request.
	Project string `json:"project,omitempty"`
	// Labels are trusted experiment tags stored on every usage record of an
	// exchange through this access point (see usage_tags.go).
	Labels map[string]string `json:"labels,omitempty"`
	// TelemetryAckVerbs overrides the client background telemetry/metric verbs
	// acknowledged with 200 {} on POST /ap/{id}/{version}:{verb}. Empty uses
	// AccessPointOptions.TelemetryAckVerbs or DefaultTelemetryAckVerbs.
	TelemetryAckVerbs []string `json:"telemetry_ack_verbs,omitempty"`
	// MaxTelemetryBodyBytes bounds client background telemetry payloads; <= 0
	// uses AccessPointOptions.MaxTelemetryBodyBytes or 256 KiB.
	MaxTelemetryBodyBytes int64 `json:"max_telemetry_body_bytes,omitempty"`
	// BrowserPolicy enables explicit per-access-point browser CORS headers.
	// Wildcards and non-loopback http:// origins are rejected at decode time.
	BrowserPolicy *AccessPointBrowserPolicy `json:"browser_policy,omitempty"`
}

// AccessPointBrowserPolicy configures explicit browser CORS allow-listing for
// an access point. AllowedOrigins must be exact https:// origins or literal
// loopback http:// origins (127.0.0.1, localhost, [::1]).
type AccessPointBrowserPolicy struct {
	AllowedOrigins   []string `json:"allowed_origins,omitempty"`
	AllowCredentials bool     `json:"allow_credentials,omitempty"`
	MaxAgeSeconds    int      `json:"max_age_seconds,omitempty"`
}

// AccessPointSubjects narrows who may call. Principals, groups and agents are
// one identity constraint (any of them admits); client_registrations is an
// independent constraint. When both are set a caller must satisfy both.
// An empty subjects block admits every caller of an allowed kind.
//
// A client registration identified only by a public OAuth client id is
// attribution, not a security boundary: any holder of a user token issued to
// that public client presents the same authorized party.
type AccessPointSubjects struct {
	Groups              []quotaplex.GroupRef `json:"groups,omitempty"`
	Principals          []string             `json:"principals,omitempty"`
	Agents              []string             `json:"agents,omitempty"`
	ClientRegistrations []string             `json:"client_registrations,omitempty"`
}

// AccessPointModel maps a client-facing model name to a saved model surface
// (surface_ref and native_model), or to an ordered list of backends with a
// routing block (reliability-and-routing). cache turns on the exact-match
// response cache for the model; it is off unless present.
type AccessPointModel struct {
	Name         string                      `json:"name"`
	SurfaceRef   string                      `json:"surface_ref,omitempty"`
	NativeModel  string                      `json:"native_model,omitempty"`
	Bridge       string                      `json:"bridge,omitempty"`
	Capabilities *modelapi.ModelCapabilities `json:"capabilities,omitempty"`
	Backends     []routing.Backend           `json:"backends,omitempty"`
	Routing      *routing.Routing            `json:"routing,omitempty"`
	Cache        *routing.Cache              `json:"cache,omitempty"`
	// derived marks SurfaceRef/NativeModel filled from Backends[0] when the
	// specification was decoded (see decodeAccessPoint); never serialized.
	derived bool
}

// allBackends lists the model's backends: the backends list, or the single
// surface_ref/native_model pair.
func (m AccessPointModel) allBackends() []routing.Backend {
	if len(m.Backends) > 0 {
		return m.Backends
	}
	return []routing.Backend{{SurfaceRef: m.SurfaceRef, NativeModel: m.NativeModel}}
}

// primary is the first listed backend.
func (m AccessPointModel) primary() routing.Backend { return m.allBackends()[0] }

// routed reports whether the model goes through the router (several
// backends, a routing block or a cache). A plain surface_ref model is served
// exactly as before.
func (m AccessPointModel) routed() bool {
	return len(m.Backends) > 0 || m.Routing != nil || m.Cache != nil
}

// AccessPointTool exposes one saved tool connection. Expose is an optional
// list of tool names or prefixes ending in '*'; omitted exposes every tool
// the connection itself permits.
//
// Rules are policy rules (pkg/toolpolicy) evaluated in addition to the
// connection's own tools.rules: a call must pass both, so an access point can
// only add restrictions.
type AccessPointTool struct {
	ConnectionRef string            `json:"connection_ref"`
	Expose        []string          `json:"expose,omitempty"`
	Rules         []toolpolicy.Rule `json:"rules,omitempty"`
}

type AccessPointSkill struct {
	InstanceRef string `json:"instance_ref"`
}

// AccessPointQoS is rendered into a QuotaPlex policy fragment for review; it
// is never enforced on its own. A request through an access point with a QoS
// block requires an active quota binding and a policy control that matches
// the access point, and fails closed otherwise.
type AccessPointQoS struct {
	Class  string `json:"class"`
	Weight uint32 `json:"weight,omitempty"`
	// Scope selects who shares the rate and concurrency limits: "principal"
	// (the default; each caller principal has its own allowance) or
	// "access_point" (one pool shared by every caller of the access point).
	Scope      string            `json:"scope,omitempty"`
	Limits     *AccessPointLimit `json:"limits,omitempty"`
	BudgetRefs []string          `json:"budget_refs,omitempty"`
}

// QoS limit scopes.
const (
	QoSScopePrincipal   = "principal"
	QoSScopeAccessPoint = "access_point"
)

type AccessPointLimit struct {
	RequestsPerMinute int64 `json:"requests_per_minute,omitempty"`
	TokensPerMinute   int64 `json:"tokens_per_minute,omitempty"`
	Concurrency       int64 `json:"concurrency,omitempty"`
}

// DefaultTelemetryAckVerbs are the client background telemetry/metric verbs
// acknowledged with 200 {} when neither the access point nor operator options
// configure an explicit list.
var DefaultTelemetryAckVerbs = []string{"recordTelemetry", "logMetrics", "reportMetrics", "recordMetrics", "reportClientEvent"}

const (
	DefaultMaxTelemetryBodyBytes int64 = 256 << 10
	MaxAllowedTelemetryBodyBytes int64 = 8 << 20
)

// AccessPointOptions is operator configuration for access-point endpoints.
type AccessPointOptions struct {
	// Skills resolves skill server instances; nil rejects skill references.
	Skills registry.SkillsPlexStore
	// Agents resolves registered OAuth/WIF agents for delegated ceiling enforcement.
	Agents registry.AgentStore
	// AuthorizationServers are advertised in RFC 9728 metadata.
	AuthorizationServers []string
	// AllowedOrigins are browser origins accepted on MCP endpoints in addition
	// to the public URL's own origin. "*" accepts any origin.
	AllowedOrigins []string
	// TelemetryAckVerbs overrides DefaultTelemetryAckVerbs when an access point
	// leaves telemetry_ack_verbs empty.
	TelemetryAckVerbs []string
	// MaxTelemetryBodyBytes overrides DefaultMaxTelemetryBodyBytes when an
	// access point leaves max_telemetry_body_bytes unset.
	MaxTelemetryBodyBytes int64
	// UpstreamBreaker is the circuit breaker of the models with one backend
	// (access_point_breaker.go). The zero value turns it off.
	UpstreamBreaker UpstreamBreakerOptions
	// SharedBreakers passes open circuit breakers, of routed and single-backend
	// models, between replicas. Nil keeps breakers per replica.
	SharedBreakers SharedBreakerStore
}

var (
	accessPointIDPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	telemetryVerbPattern   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	reservedNonAckVerbsMap = map[string]bool{
		"generatecontent":         true,
		"streamgeneratecontent":   true,
		"batchgeneratecontent":    true,
		"generateanswer":          true,
		"bidigeneratecontent":     true,
		"counttokens":             true,
		"computetokens":           true,
		"embedcontent":            true,
		"batchembedcontents":      true,
		"queryconfig":             true,
		"fetchquotastatus":        true,
		"fetchconfig":             true,
		"fetchlicenses":           true,
		"selfassignlicense":       true,
		"sendtelemetry":           true,
		"loadcodeassist":          true,
		"onboarduser":             true,
		"fetchuserquota":          true,
		"retrieveuserquota":       true,
		"predict":                 true,
		"rawpredict":              true,
		"streamrawpredict":        true,
		"directpredict":           true,
		"directrawpredict":        true,
		"streamingpredict":        true,
		"streamingrawpredict":     true,
		"predictlongrunning":      true,
		"fetchpredictoperation":   true,
		"asyncbatchpredict":       true,
		"explain":                 true,
		"cancel":                  true,
		"createcachedcontent":     true,
		"createinteraction":       true,
		"assist":                  true,
		"streamassist":            true,
		"converse":                true,
		"conversestream":          true,
		"completecode":            true,
		"generatecode":            true,
		"recordcodeassistmetrics": true,
	}
	// ':' appears in Bedrock model and inference-profile ids ("...-v1:0").
	accessPointModelPattern = regexp.MustCompile(`^[A-Za-z0-9._@-][A-Za-z0-9._@/:-]{0,255}$`)
	accessPointClassPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	// Connection ids namespace aggregate tool names as {connection}__{tool}.
	accessPointConnectionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
)

func isReservedNonAckVerb(verb string) bool {
	return reservedNonAckVerbsMap[strings.ToLower(verb)]
}

func accessPointText(value string, max int) bool {
	if value == "" || len(value) > max || !utf8.ValidString(value) || strings.TrimSpace(value) != value {
		return false
	}
	for _, c := range value {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func uniqueTexts(field string, values []string, max int) error {
	if len(values) > 256 {
		return fmt.Errorf("%s is bounded to 256 entries", field)
	}
	seen := map[string]bool{}
	for _, v := range values {
		if !accessPointText(v, max) || seen[v] {
			return fmt.Errorf("%s entries must be unique bounded identifiers", field)
		}
		seen[v] = true
	}
	return nil
}

// accessPointAliasRewritable reports whether the access point can rewrite the
// client-facing model name to the native one for this surface: the model is a
// path segment (GenAI, Bedrock), a connect-time query (Realtime) or a
// top-level JSON string field that is rewritten in place (OpenAI chat,
// responses and embeddings; Anthropic Messages) or the "model" field of a
// multipart form, rewritten while the upload streams through (images and
// audio). Elsewhere (moderations) the body is relayed verbatim, so the
// client-facing name must be the native one.
func accessPointAliasRewritable(s modelapi.Surface) bool {
	switch s.Protocol {
	case clientplex.GenAI, modelapi.ProtocolBusinessAICode, modelapi.ProtocolCloudCodePA:
		return true
	case clientplex.Messages, clientplex.VertexAnthropic, clientplex.OpenAIChat, clientplex.Responses, modelapi.ProtocolOpenAIEmbeddings:
		return true
	case modelapi.ProtocolOpenAIImages, modelapi.ProtocolOpenAIAudio:
		return true
	case modelapi.ProtocolBedrockConverse, modelapi.ProtocolBedrockInvoke, modelapi.ProtocolOpenAIRealtime:
		// The model is the path segment (Bedrock) or connect-time query
		// (Realtime): the access point rewrites it without touching a body.
		return true
	}
	return false
}

func accessPointConnectionNamespaced(id string) error {
	if id == memoryMCPNamespace {
		return fmt.Errorf("tool connection %q conflicts with built-in memory tools", id)
	}
	if !accessPointConnectionPattern.MatchString(id) || strings.Contains(id, "__") || strings.HasSuffix(id, "_") {
		return fmt.Errorf("tool connection %q cannot be namespaced as {connection}__{tool}: ids need [A-Za-z0-9_.-], no '__' and no trailing '_'", id)
	}
	return nil
}

// decodeAccessPoint parses a saved specification strictly.
func decodeAccessPoint(id string, raw []byte) (AccessPoint, error) {
	var ap AccessPoint
	if err := decodeSpec(raw, &ap); err != nil {
		return ap, err
	}
	if ap.ID != id || !accessPointIDPattern.MatchString(id) {
		return ap, withField("id", fmt.Errorf("access point id must match the resource id and [A-Za-z0-9._-]{1,128}"))
	}
	if ap.BrowserPolicy != nil {
		if err := validateBrowserPolicy(*ap.BrowserPolicy); err != nil {
			return ap, err
		}
	}
	for i := range ap.Models {
		if ap.Models[i].Bridge != "" && !bridge.Supported(ap.Models[i].Bridge) {
			return ap, withField(fmt.Sprintf("models/%d/bridge", i), fmt.Errorf("unsupported model bridge %q: allowed values are %s, %s, %s, %s", ap.Models[i].Bridge, bridge.GenAIToAnthropic, bridge.OpenAIChatToAnthropic, bridge.AnthropicToOpenAIChat, bridge.AnthropicToGenAI))
		}
		if ap.Models[i].Capabilities != nil {
			if err := ap.Models[i].Capabilities.Validate(); err != nil {
				return ap, withField(fmt.Sprintf("models/%d/capabilities", i), err)
			}
		}
		// A backends list fills the single-backend fields with its first
		// backend, so readers that describe one surface per model (connect,
		// overview, quota plan) describe the primary backend.
		if m := &ap.Models[i]; len(m.Backends) > 0 && m.SurfaceRef == "" && m.NativeModel == "" {
			m.SurfaceRef, m.NativeModel, m.derived = m.Backends[0].SurfaceRef, m.Backends[0].NativeModel, true
		}
	}
	if len(ap.MemoryNamespaces) > 64 {
		return ap, withField("memory_namespaces", fmt.Errorf("memory_namespaces is bounded to 64 namespaces"))
	}
	seenMemory := make(map[string]bool, len(ap.MemoryNamespaces))
	for i, ns := range ap.MemoryNamespaces {
		if !memplex.ValidNamespaceID(ns) {
			return ap, withField(fmt.Sprintf("memory_namespaces/%d", i), fmt.Errorf("invalid memory namespace id %q", ns))
		}
		if seenMemory[ns] {
			return ap, withField(fmt.Sprintf("memory_namespaces/%d", i), fmt.Errorf("duplicate memory namespace %q", ns))
		}
		seenMemory[ns] = true
	}
	return ap, nil
}

func (ap AccessPoint) exposesMemory(ns string) bool {
	if ns == "" {
		return false
	}
	for _, candidate := range ap.MemoryNamespaces {
		if candidate == ns {
			return true
		}
	}
	return false
}

func validateBrowserPolicy(p AccessPointBrowserPolicy) error {
	if len(p.AllowedOrigins) > 64 {
		return withField("browser_policy/allowed_origins", fmt.Errorf("allowed_origins is bounded to 64 origins"))
	}
	if p.MaxAgeSeconds < 0 || p.MaxAgeSeconds > 86400 {
		return withField("browser_policy/max_age_seconds", fmt.Errorf("max_age_seconds must be between 0 and 86400"))
	}
	seen := make(map[string]bool, len(p.AllowedOrigins))
	for i, raw := range p.AllowedOrigins {
		field := fmt.Sprintf("browser_policy/allowed_origins/%d", i)
		if err := validateBrowserOrigin(raw); err != nil {
			return withField(field, err)
		}
		if seen[raw] {
			return withField(field, fmt.Errorf("duplicate allowed origin %q", raw))
		}
		seen[raw] = true
	}
	return nil
}

func validateBrowserOrigin(raw string) error {
	if !accessPointText(raw, 256) {
		return fmt.Errorf("origin must be bounded printable text")
	}
	if strings.ContainsAny(raw, "*?#@\\ \t") || strings.HasSuffix(raw, "/") {
		return fmt.Errorf("origin %q must be exact scheme://host[:port] with no wildcards, userinfo, query, fragment or path", raw)
	}
	if !strings.HasPrefix(raw, "https://") && !strings.HasPrefix(raw, "http://") {
		return fmt.Errorf("origin %q must use https:// or literal loopback http://", raw)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || u.Host == "" {
		return fmt.Errorf("origin %q must be exact scheme://host[:port]", raw)
	}
	if raw != u.Scheme+"://"+u.Host {
		return fmt.Errorf("origin %q must be canonical scheme://host[:port]", raw)
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, "/\\ \t") {
		return fmt.Errorf("origin %q has invalid host", raw)
	}
	port := u.Port()
	if port != "" {
		n, pErr := strconv.Atoi(port)
		if pErr != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return fmt.Errorf("origin %q has invalid port %q", raw, port)
		}
	} else if strings.Contains(u.Host, ":") && u.Host != "["+host+"]" {
		return fmt.Errorf("origin %q has invalid host/port", raw)
	}
	if u.Scheme == "http" {
		switch host {
		case "127.0.0.1", "localhost":
		case "::1":
			if u.Host != "[::1]" && !strings.HasPrefix(u.Host, "[::1]:") {
				return fmt.Errorf("origin %q http:// loopback must use literal 127.0.0.1, localhost or [::1]", raw)
			}
		default:
			return fmt.Errorf("origin %q uses http:// for non-loopback host %q; only literal 127.0.0.1, localhost or [::1] may use http://", raw, host)
		}
	}
	return nil
}

func validateModelBridgeSurface(s modelapi.Surface, bridgeName, native string) error {
	if bridgeName == "" {
		return nil
	}
	if !bridge.Supported(bridgeName) {
		return fmt.Errorf("unsupported model bridge %q", bridgeName)
	}
	if s.Protocol != clientplex.Messages && s.Protocol != clientplex.VertexAnthropic {
		return fmt.Errorf("bridge %q requires an Anthropic target surface (%s or %s), got protocol %q", bridgeName, clientplex.Messages, clientplex.VertexAnthropic, s.Protocol)
	}
	return accessPointBridgeServes(s, native)
}

// validateAccessPoint checks the specification and resolves every reference
// in the caller's tenant. It runs at save time and again for every request.
func (h *ConnectedHandler) validateAccessPoint(ctx context.Context, tenant, id string, raw []byte) (AccessPoint, error) {
	ap, err := decodeAccessPoint(id, raw)
	if err != nil {
		return ap, err
	}
	if ap.DisplayName != "" && !accessPointText(ap.DisplayName, 256) {
		return ap, withField("display_name", fmt.Errorf("display_name must be bounded printable text"))
	}
	if len(ap.CallerKinds) == 0 || len(ap.CallerKinds) > 3 {
		return ap, withField("caller_kinds", fmt.Errorf("caller_kinds requires one or more of agent, user, client"))
	}
	kinds := map[string]bool{}
	for i, kind := range ap.CallerKinds {
		if (kind != CallerAgent && kind != CallerUser && kind != CallerClient) || kinds[kind] {
			return ap, withField(fmt.Sprintf("caller_kinds/%d", i), fmt.Errorf("caller_kinds entries must be unique values of agent, user, client"))
		}
		kinds[kind] = true
	}
	legacyAgents, err := h.existingAccessPointAgentSelectors(ctx, tenant, id)
	if err != nil {
		return ap, referenceUnavailable(err)
	}
	if err = h.validateAccessPointSubjects(ctx, tenant, ap.Subjects, legacyAgents); err != nil {
		return ap, err
	}
	if len(ap.Models)+len(ap.Tools)+len(ap.Skills)+len(ap.Agents)+len(ap.MemoryNamespaces) == 0 && ap.MinSkillTrustTier == "" && ap.MinAgentTrustTier == "" && len(ap.SkillRules) == 0 && len(ap.AgentRules) == 0 {
		return ap, fmt.Errorf("an access point exposes at least one model, tool connection, skill, agent or memory namespace")
	}
	if ap.MinSkillTrustTier != "" {
		if rank, ok := trust.TierRank(ap.MinSkillTrustTier); !ok || rank < 0 {
			return ap, withField("min_skill_trust_tier", fmt.Errorf("min_skill_trust_tier must be one of unverified, emerging, trusted, verified"))
		}
	}
	if ap.MinAgentTrustTier != "" {
		if rank, ok := trust.TierRank(ap.MinAgentTrustTier); !ok || rank < 0 {
			return ap, withField("min_agent_trust_tier", fmt.Errorf("min_agent_trust_tier must be one of unverified, emerging, trusted, verified"))
		}
	}
	if len(ap.SkillRules) > 0 {
		if _, err = toolpolicy.CompileCached(ap.SkillRules); err != nil {
			return ap, withField("skill_rules", err)
		}
	}
	if len(ap.AgentRules) > 0 {
		if _, err = toolpolicy.CompileCached(ap.AgentRules); err != nil {
			return ap, withField("agent_rules", err)
		}
	}
	if err = h.validateAccessPointModels(ctx, tenant, ap.Models); err != nil {
		return ap, err
	}
	if err = h.validateAccessPointTools(ctx, tenant, ap.Tools); err != nil {
		return ap, err
	}
	if err = h.validateAccessPointSkills(ctx, tenant, ap.Skills); err != nil {
		return ap, err
	}
	if err = h.validateAccessPointAgents(ctx, tenant, ap.Agents); err != nil {
		return ap, err
	}
	if err = h.validateAccessPointQoS(tenant, ap.QoS); err != nil {
		return ap, err
	}
	if ap.Project != "" && !budgets.ValidProject(ap.Project) {
		return ap, withField("project", fmt.Errorf("project must match [A-Za-z0-9][A-Za-z0-9._-]{0,127}"))
	}
	if err = validateAccessPointLabels(ap.Labels); err != nil {
		return ap, withField("labels", err)
	}
	if err = validateTelemetryAckConfig(ap.TelemetryAckVerbs, ap.MaxTelemetryBodyBytes); err != nil {
		return ap, err
	}
	return ap, nil
}

func (h *ConnectedHandler) existingAccessPointAgentSelectors(ctx context.Context, tenant, id string) (map[string]bool, error) {
	if h == nil || h.Store == nil || id == "" {
		return nil, nil
	}
	rec, err := h.Store.Get(ctx, tenant, AccessPointKind, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var prev AccessPoint
	if json.Unmarshal(rec.Spec, &prev) != nil || len(prev.Subjects.Agents) == 0 {
		return nil, nil
	}
	legacy := make(map[string]bool, len(prev.Subjects.Agents))
	for _, a := range prev.Subjects.Agents {
		legacy[a] = true
	}
	return legacy, nil
}

func validateTelemetryAckConfig(verbs []string, maxBytes int64) error {
	if len(verbs) > 32 {
		return withField("telemetry_ack_verbs", fmt.Errorf("telemetry_ack_verbs is bounded to 32 verbs"))
	}
	seen := map[string]bool{}
	for i, v := range verbs {
		if !telemetryVerbPattern.MatchString(v) || seen[v] {
			return withField(fmt.Sprintf("telemetry_ack_verbs/%d", i), fmt.Errorf("telemetry_ack_verbs entries must be unique identifiers matching [A-Za-z][A-Za-z0-9_]{0,63}"))
		}
		if isReservedNonAckVerb(v) {
			return withField(fmt.Sprintf("telemetry_ack_verbs/%d", i), fmt.Errorf("verb %q is a generation or control operation and cannot be configured as a telemetry ack verb", v))
		}
		seen[v] = true
	}
	if maxBytes < 0 || maxBytes > MaxAllowedTelemetryBodyBytes {
		return withField("max_telemetry_body_bytes", fmt.Errorf("max_telemetry_body_bytes must be between 0 and %d", MaxAllowedTelemetryBodyBytes))
	}
	return nil
}

// validateAccessPointLabels bounds the labels an access point stamps on usage
// records.
func validateAccessPointLabels(labels map[string]string) error {
	if len(labels) > usageledger.MaxTags {
		return fmt.Errorf("labels is bounded to %d entries", usageledger.MaxTags)
	}
	for k, v := range labels {
		if !usageledger.ValidTagKey(k) || !usageledger.ValidTagValue(v) || v == usageledger.TagOverflowValue {
			return fmt.Errorf("labels need keys of [a-z][a-z0-9_.-]{0,31} and values of up to %d characters of [A-Za-z0-9_.:/@+() -], other than %q", usageledger.MaxTagValueLength, usageledger.TagOverflowValue)
		}
	}
	return nil
}

func (h *ConnectedHandler) validateAccessPointSubjects(ctx context.Context, tenant string, s AccessPointSubjects, legacyAgents map[string]bool) error {
	if len(s.Groups) > 256 {
		return withField("subjects/groups", fmt.Errorf("subjects.groups is bounded to 256 entries"))
	}
	seen := map[quotaplex.GroupRef]bool{}
	for i, g := range s.Groups {
		if !accessPointText(g.Source, 1024) || !accessPointText(g.ID, 1024) || seen[g] {
			return withField(fmt.Sprintf("subjects/groups/%d", i), fmt.Errorf("subjects.groups entries must be unique source-qualified groups"))
		}
		seen[g] = true
	}
	if err := uniqueTexts("subjects.principals", s.Principals, 1024); err != nil {
		return withField("subjects/principals", err)
	}
	if err := uniqueTexts("subjects.agents", s.Agents, 1024); err != nil {
		return withField("subjects/agents", err)
	}
	for i, a := range s.Agents {
		if !auth.IsCanonicalPrincipalID(a) && !legacyAgents[a] {
			return withField(fmt.Sprintf("subjects/agents/%d", i), fmt.Errorf("agent selector %q must be a canonical principal ID (principal-...); resolve it via GET /api/v1/agents/{id}/identities", a))
		}
	}
	if err := uniqueTexts("subjects.client_registrations", s.ClientRegistrations, 256); err != nil {
		return withField("subjects/client_registrations", err)
	}
	for i, ref := range s.ClientRegistrations {
		record, err := h.Store.Get(ctx, tenant, clientplex.Kind, ref)
		if err != nil && !errors.Is(err, resources.ErrNotFound) {
			return referenceUnavailable(err)
		}
		if err != nil {
			return withField(fmt.Sprintf("subjects/client_registrations/%d", i), fmt.Errorf("client registration %q does not resolve in this tenant", ref))
		}
		var registration clientplex.Registration
		if json.Unmarshal(record.Spec, &registration) != nil || registration.ID != ref {
			return withField(fmt.Sprintf("subjects/client_registrations/%d", i), fmt.Errorf("client registration %q is invalid", ref))
		}
	}
	return nil
}

// accessPointSurface loads a saved model surface for an access point.
func (h *ConnectedHandler) accessPointSurface(ctx context.Context, tenant, ref string) (ModelConnection, error) {
	connection, _, err := h.readAccessPointSurface(ctx, tenant, ref)
	return connection, err
}

// readAccessPointSurface is accessPointSurface that also returns the record it
// read, to hand down to the later steps of the call when err is nil.
func (h *ConnectedHandler) readAccessPointSurface(ctx context.Context, tenant, ref string) (ModelConnection, resources.Record, error) {
	record, err := h.Store.Get(ctx, tenant, "model-surface", ref)
	if err != nil && !errors.Is(err, resources.ErrNotFound) {
		return ModelConnection{}, record, referenceUnavailable(err)
	}
	if err != nil {
		return ModelConnection{}, record, fmt.Errorf("model surface %q does not resolve in this tenant", ref)
	}
	connection, ok := h.validSurface(tenant, record)
	if !ok || connection.Surface.ID != ref {
		return connection, record, fmt.Errorf("model surface %q is invalid", ref)
	}
	return connection, record, nil
}

func (h *ConnectedHandler) validateAccessPointModels(ctx context.Context, tenant string, entries []AccessPointModel) error {
	if len(entries) > 256 {
		return withField("models", fmt.Errorf("models is bounded to 256 entries"))
	}
	names := map[string]bool{}
	for i, m := range entries {
		at := func(field string) string { return fmt.Sprintf("models/%d/%s", i, field) }
		if m.Capabilities != nil {
			if err := m.Capabilities.Validate(); err != nil {
				return withField(at("capabilities"), err)
			}
		}
		if len(m.Backends) > 0 || m.Routing != nil || m.Cache != nil {
			if err := h.validateRoutedModel(ctx, tenant, i, m); err != nil {
				return err
			}
			if names[m.Name] {
				return withField(at("name"), fmt.Errorf("model name %q is not unique", m.Name))
			}
			names[m.Name] = true
			if len(m.Backends) > 0 {
				continue
			}
		}
		if !accessPointModelPattern.MatchString(m.Name) || !accessPointModelPattern.MatchString(m.NativeModel) || strings.Contains(m.Name+m.NativeModel, "..") || m.SurfaceRef == "" {
			field := "surface_ref"
			switch {
			case !accessPointModelPattern.MatchString(m.Name) || strings.Contains(m.Name, ".."):
				field = "name"
			case !accessPointModelPattern.MatchString(m.NativeModel) || strings.Contains(m.NativeModel, ".."):
				field = "native_model"
			}
			return withField(at(field), fmt.Errorf("models entries need name, surface_ref and native_model ([A-Za-z0-9._@/:-], no '..')"))
		}
		if names[m.Name] && !m.routed() {
			return withField(at("name"), fmt.Errorf("model name %q is not unique", m.Name))
		}
		names[m.Name] = true
		connection, err := h.accessPointSurface(ctx, tenant, m.SurfaceRef)
		if err != nil {
			return withField(at("surface_ref"), err)
		}
		if m.Bridge != "" {
			spec, ok := bridge.LookupSpec(m.Bridge)
			if !ok {
				return withField(at("bridge"), fmt.Errorf("unsupported model bridge %q", m.Bridge))
			}
			if err = validateModelBridgeTarget(connection.Surface, spec, m.NativeModel); err != nil {
				return withField(at("bridge"), err)
			}
		} else {
			if len(accessPointWireProtocols(connection.Surface.Protocol)) == 0 {
				return withField(at("surface_ref"), fmt.Errorf("model surface %q protocol %q is not served by any access-point wire protocol", m.SurfaceRef, connection.Surface.Protocol))
			}
			if err = accessPointSurfaceServes(connection.Surface, m.NativeModel); err != nil {
				return withField(at("native_model"), fmt.Errorf("model surface %q cannot serve native model %q: %w", m.SurfaceRef, m.NativeModel, err))
			}
		}
		if _, err = connection.Surface.ModelID(m.NativeModel); err != nil {
			return withField(at("native_model"), fmt.Errorf("model surface %q does not list native model %q", m.SurfaceRef, m.NativeModel))
		}
		if m.Name != m.NativeModel && !accessPointAliasRewritable(connection.Surface) {
			return withField(at("name"), fmt.Errorf("model %q: surface %q relays the request body verbatim, so name must equal native_model", m.Name, m.SurfaceRef))
		}
	}
	return nil
}

// accessPointToolConnection loads a saved, managed tool connection.
func (h *ConnectedHandler) accessPointToolConnection(ctx context.Context, tenant, ref string) (ToolConnection, error) {
	var connection ToolConnection
	record, err := h.Store.Get(ctx, tenant, "tool-connection", ref)
	if err != nil && !errors.Is(err, resources.ErrNotFound) {
		return connection, referenceUnavailable(err)
	}
	if err != nil {
		return connection, fmt.Errorf("tool connection %q does not resolve in this tenant", ref)
	}
	if json.Unmarshal(record.Spec, &connection) != nil || connection.ID != ref || connection.Execution == nil {
		return connection, fmt.Errorf("tool connection %q is not a managed execution connection", ref)
	}
	return connection, nil
}

func (h *ConnectedHandler) validateAccessPointTools(ctx context.Context, tenant string, entries []AccessPointTool) error {
	if len(entries) > 64 {
		return withField("tools", fmt.Errorf("tools is bounded to 64 connections"))
	}
	seen := map[string]bool{}
	for i, t := range entries {
		at := func(field string) string { return fmt.Sprintf("tools/%d/%s", i, field) }
		if err := accessPointConnectionNamespaced(t.ConnectionRef); err != nil {
			return withField(at("connection_ref"), err)
		}
		if seen[t.ConnectionRef] {
			return withField(at("connection_ref"), fmt.Errorf("tool connection %q is listed twice", t.ConnectionRef))
		}
		seen[t.ConnectionRef] = true
		if t.Expose != nil {
			if err := (toolexec.ToolPolicy{Allow: t.Expose}).Validate(); err != nil {
				return withField(at("expose"), fmt.Errorf("tools[%s].expose: %v", t.ConnectionRef, strings.TrimPrefix(err.Error(), "tools.allow ")))
			}
		}
		if len(t.Rules) > 0 {
			if _, err := toolpolicy.CompileCached(t.Rules); err != nil {
				return withField(at("rules"), fmt.Errorf("tools[%s].rules: %v", t.ConnectionRef, err))
			}
		}
		if _, err := h.accessPointToolConnection(ctx, tenant, t.ConnectionRef); err != nil {
			return withField(at("connection_ref"), err)
		}
	}
	return nil
}

func (h *ConnectedHandler) accessPointSkillInstance(ctx context.Context, tenant, ref string) (*models.Instance, error) {
	if h.AccessPoint.Skills == nil {
		return nil, fmt.Errorf("skill references require a configured skill registry")
	}
	instance, err := h.AccessPoint.Skills.GetInstance(ctx, ref)
	if err != nil || instance == nil || instance.ID != ref || instance.Plane != models.PlaneSkillsPlex {
		return nil, fmt.Errorf("skill instance %q does not resolve", ref)
	}
	if instance.Labels[SkillTenantLabel] != tenant {
		return nil, fmt.Errorf("skill instance %q is not labelled %s=%s", ref, SkillTenantLabel, tenant)
	}
	return instance, nil
}

func (h *ConnectedHandler) validateAccessPointSkills(ctx context.Context, tenant string, entries []AccessPointSkill) error {
	if len(entries) > 64 {
		return withField("skills", fmt.Errorf("skills is bounded to 64 instances"))
	}
	seen := map[string]bool{}
	for i, s := range entries {
		field := fmt.Sprintf("skills/%d/instance_ref", i)
		if !accessPointText(s.InstanceRef, 256) || seen[s.InstanceRef] {
			return withField(field, fmt.Errorf("skills entries need unique instance_ref values"))
		}
		seen[s.InstanceRef] = true
		if _, err := h.accessPointSkillInstance(ctx, tenant, s.InstanceRef); err != nil {
			return withField(field, err)
		}
	}
	return nil
}

func (h *ConnectedHandler) validateAccessPointQoS(tenant string, q *AccessPointQoS) error {
	if q == nil {
		return nil
	}
	if !accessPointClassPattern.MatchString(q.Class) {
		return withField("qos/class", fmt.Errorf("qos.class must match [a-z][a-z0-9-]{0,62}"))
	}
	if q.Weight > 1000 {
		return withField("qos/weight", fmt.Errorf("qos.weight is bounded to 1..1000"))
	}
	if q.Scope != "" && q.Scope != QoSScopePrincipal && q.Scope != QoSScopeAccessPoint {
		return withField("qos/scope", fmt.Errorf("qos.scope must be principal or access_point"))
	}
	if q.Limits != nil {
		l := q.Limits
		if l.RequestsPerMinute < 0 || l.TokensPerMinute < 0 || l.Concurrency < 0 || l.RequestsPerMinute > 1<<40 || l.TokensPerMinute > 1<<50 || l.Concurrency > 1<<20 {
			return withField("qos/limits", fmt.Errorf("qos.limits must be positive bounded values"))
		}
		if l.RequestsPerMinute == 0 && l.TokensPerMinute == 0 && l.Concurrency == 0 {
			return withField("qos/limits", fmt.Errorf("qos.limits must set at least one limit or be omitted"))
		}
	}
	if err := uniqueTexts("qos.budget_refs", q.BudgetRefs, 1024); err != nil {
		return withField("qos/budget_refs", err)
	}
	if len(q.BudgetRefs) > 0 {
		policy, ok := h.Quota.tenantPolicy(tenant)
		if !ok {
			return withField("qos/budget_refs", fmt.Errorf("qos.budget_refs require a configured quota policy for this tenant"))
		}
		for i, ref := range q.BudgetRefs {
			found := false
			for _, rule := range policy.Budgets {
				if rule.ID == ref {
					found = true
				}
			}
			if !found {
				return withField(fmt.Sprintf("qos/budget_refs/%d", i), fmt.Errorf("qos.budget_refs %q is not a budget in this tenant's quota policy", ref))
			}
		}
	}
	return nil
}

// tenantPolicy returns the compiled tenant policy of a configured host.
func (h *QuotaHost) tenantPolicy(tenant string) (quotaplex.Policy, bool) {
	if h == nil {
		return quotaplex.Policy{}, false
	}
	t, ok := h.tenants[tenant]
	if !ok || t.policy == nil {
		return quotaplex.Policy{}, false
	}
	return t.policy.Policy(), true
}

// requireAdministrator admits only the admin role, except in explicit local
// development without a verified role context.
func (h *ConnectedHandler) requireAdministrator(w http.ResponseWriter, r *http.Request) bool {
	access := GetWIFAccess(r.Context())
	if access == nil {
		if h.Development {
			return true
		}
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified role context required")
		return false
	}
	if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "access point changes require the admin role")
		return false
	}
	return true
}

// MountAccessPoints mounts the access-point resource API under /api/v1.
// Operators read the revisioned resource; other callers read only the access
// points that admit them (accessPointReads). Writes are admin-only.
func (h *ConnectedHandler) MountAccessPoints(r chi.Router) {
	resource := h.Resources(AccessPointKind)
	write := func(w http.ResponseWriter, r *http.Request) {
		if h.requireAdministrator(w, r) {
			resource(w, r)
		}
	}
	read := h.accessPointReads(resource)
	r.Route("/access-points", func(r chi.Router) {
		r.Get("/", read)
		r.Get("/{id}", read)
		r.Put("/{id}", write)
		r.Delete("/{id}", write)
		r.Post("/{id}/quota-plan", h.AccessPointQuotaPlan)
		r.Get("/{id}/routing", h.AccessPointRouting)
		r.Post("/{id}/simulate", h.SimulateAccessPoint)
		r.Post("/{id}/cache/purge", h.AccessPointCachePurge)
	})
}

// loadAccessPointRecord reads and strictly decodes a saved access point. It
// reads the store every time; the decode of unchanged bytes is cached.
func (h *ConnectedHandler) loadAccessPointRecord(ctx context.Context, tenant, id string) (resources.Record, AccessPoint, error) {
	record, err := h.Store.Get(ctx, tenant, AccessPointKind, id)
	if err != nil {
		return record, AccessPoint{}, err
	}
	if record.TenantID != tenant || record.Kind != AccessPointKind || record.ID != id {
		return record, AccessPoint{}, resources.ErrNotFound
	}
	ap, err := h.apDecoded.decode(tenant, id, record.Spec)
	if err != nil {
		return record, ap, fmt.Errorf("%w: %v", errAccessPointRecordInvalid, err)
	}
	return record, ap, nil
}

// errAccessPointRecordInvalid marks a record that loaded from the store but
// does not decode. Any other loadAccessPointRecord error is a store failure.
var errAccessPointRecordInvalid = errors.New("saved access point is invalid")

// accessPointLoadError writes the response for a failed loadAccessPointRecord:
// 404 for a missing record, 409 for a record that loads but is invalid, and
// 503 for a store failure.
func accessPointLoadError(w http.ResponseWriter, r *http.Request, err error, notFound func(error) bool) {
	switch {
	case notFound(err):
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "access point not found")
	case errors.Is(err, errAccessPointRecordInvalid):
		Error(w, r, http.StatusConflict, "ACCESS_POINT_INVALID", "saved access point is invalid")
	default:
		Error(w, r, http.StatusServiceUnavailable, "ACCESS_POINT_UNAVAILABLE", "access point configuration is unavailable")
	}
}

var errAccessPointUnavailable = errors.New("access point unavailable")

// referenceUnavailable marks a reference lookup that failed in the store, so
// an outage is reported as unavailable rather than as an invalid reference.
func referenceUnavailable(err error) error {
	return fmt.Errorf("%w: referenced resource lookup failed", errAccessPointUnavailable)
}
