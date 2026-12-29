// Package modelapi preserves provider-native model APIs behind explicit,
// capability-aware operation profiles. It does not normalize native protocols
// into chat completions or implement a quota allocator.
package modelapi

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/providerlimits"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
)

type Transport string

const (
	HTTP      Transport = "http"
	SSE       Transport = "sse"
	WebSocket Transport = "websocket"
)

type Action string

const (
	Create Action = "create"
	Read   Action = "read"
	List   Action = "list"
	Update Action = "update"
	Delete Action = "delete"
	Cancel Action = "cancel"
	Invoke Action = "invoke"
)

// Default and maximum bounds for optional per-surface limits.
const (
	DefaultMaxBodyBytes     int64 = 8 << 20
	MaxMaxBodyBytes         int64 = 256 << 20
	DefaultMaxSSEFrameBytes int64 = 1 << 20
	MaxMaxSSEFrameBytes     int64 = 64 << 20
	DefaultMaxStreamSeconds int64 = 1800
	MinMaxStreamSeconds     int64 = 1
	MaxMaxStreamSeconds     int64 = 86400
)

// SurfaceLimits configures optional per-surface request/response body, SSE
// frame, and stream duration bounds. Zero fields preserve gateway defaults.
type SurfaceLimits struct {
	MaxBodyBytes     int64 `json:"max_body_bytes,omitempty"`
	MaxSSEFrameBytes int64 `json:"max_sse_frame_bytes,omitempty"`
	MaxStreamSeconds int64 `json:"max_stream_seconds,omitempty"`
}

// MaxStreamDuration is the time limit of one call: the surface's own, else that of the
// gateway's options, else the default.
func (s Surface) MaxStreamDuration(option time.Duration) time.Duration {
	switch {
	case s.Limits != nil && s.Limits.MaxStreamSeconds > 0:
		return time.Duration(s.Limits.MaxStreamSeconds) * time.Second
	case option != 0:
		return option
	}
	return time.Duration(DefaultMaxStreamSeconds) * time.Second
}

func (l *SurfaceLimits) validate() error {
	if l == nil {
		return nil
	}
	if l.MaxBodyBytes < 0 || l.MaxBodyBytes > MaxMaxBodyBytes {
		return fmt.Errorf("limits.max_body_bytes must be between 1 and %d", MaxMaxBodyBytes)
	}
	if l.MaxSSEFrameBytes < 0 || l.MaxSSEFrameBytes > MaxMaxSSEFrameBytes {
		return fmt.Errorf("limits.max_sse_frame_bytes must be between 1 and %d", MaxMaxSSEFrameBytes)
	}
	if l.MaxStreamSeconds != 0 && (l.MaxStreamSeconds < MinMaxStreamSeconds || l.MaxStreamSeconds > MaxMaxStreamSeconds) {
		return fmt.Errorf("limits.max_stream_seconds must be between %d and %d", MinMaxStreamSeconds, MaxMaxStreamSeconds)
	}
	return nil
}

type Operation struct {
	ID           string    `json:"id"`
	Method       string    `json:"method"`
	Path         string    `json:"path"`
	Transport    Transport `json:"transport"`
	Action       Action    `json:"action"`
	ResourceKind string    `json:"resource_kind,omitempty"`
	Stateful     bool      `json:"stateful,omitempty"`
	SourceURL    string    `json:"source_url"`
}

// Prompt-cache marker injection modes for Anthropic-compatible surfaces.
const (
	PromptCacheInjectionOff  = "off"
	PromptCacheInjectionAuto = "auto"

	// ProtocolAnthropic aliases ProtocolAnthropicMessages alongside
	// ProtocolVertexAnthropic for Anthropic wire-capable surfaces.
	ProtocolAnthropic       = ProtocolAnthropicMessages
	ProtocolVertexAnthropic = "vertex-anthropic"
)

const maxModelCapabilityLimit int64 = 100_000_000

// ModelCapabilities declares optional per-model capability bounds and tier
// hints without substituting zero values for unknown fields.
type ModelCapabilities struct {
	InputTokenLimit   *int64 `json:"input_token_limit,omitempty"`
	OutputTokenLimit  *int64 `json:"output_token_limit,omitempty"`
	ThinkingSupported *bool  `json:"thinking_supported,omitempty"`
	DefaultTier       string `json:"default_tier,omitempty"` // optional bounded label e.g. "primary"|"flash"|"flashLite" (<=64B safe identifier)
}

var defaultTierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Validate checks that any set capability bounds and default_tier are valid.
func (c ModelCapabilities) Validate() error {
	if c.InputTokenLimit != nil && (*c.InputTokenLimit <= 0 || *c.InputTokenLimit > maxModelCapabilityLimit) {
		return fmt.Errorf("input_token_limit must be between 1 and %d", maxModelCapabilityLimit)
	}
	if c.OutputTokenLimit != nil && (*c.OutputTokenLimit <= 0 || *c.OutputTokenLimit > maxModelCapabilityLimit) {
		return fmt.Errorf("output_token_limit must be between 1 and %d", maxModelCapabilityLimit)
	}
	if c.DefaultTier != "" && (len(c.DefaultTier) > 64 || !defaultTierPattern.MatchString(c.DefaultTier)) {
		return fmt.Errorf("invalid default_tier %q", c.DefaultTier)
	}
	return nil
}

// CloneModelCapabilities returns a deep copy of c, or nil when c is nil.
func CloneModelCapabilities(c *ModelCapabilities) *ModelCapabilities {
	if c == nil {
		return nil
	}
	out := cloneModelCapabilitiesValue(*c)
	return &out
}

func cloneModelCapabilitiesValue(c ModelCapabilities) ModelCapabilities {
	out := ModelCapabilities{DefaultTier: c.DefaultTier}
	if c.InputTokenLimit != nil {
		v := *c.InputTokenLimit
		out.InputTokenLimit = &v
	}
	if c.OutputTokenLimit != nil {
		v := *c.OutputTokenLimit
		out.OutputTokenLimit = &v
	}
	if c.ThinkingSupported != nil {
		v := *c.ThinkingSupported
		out.ThinkingSupported = &v
	}
	return out
}

// MergeModelCapabilities returns a deep copy combining base and override where
// non-nil/non-empty override fields take precedence without synthesizing zeros.
func MergeModelCapabilities(base, override *ModelCapabilities) *ModelCapabilities {
	if base == nil && override == nil {
		return nil
	}
	if base == nil {
		return CloneModelCapabilities(override)
	}
	out := CloneModelCapabilities(base)
	if override == nil {
		return out
	}
	if override.InputTokenLimit != nil {
		v := *override.InputTokenLimit
		out.InputTokenLimit = &v
	}
	if override.OutputTokenLimit != nil {
		v := *override.OutputTokenLimit
		out.OutputTokenLimit = &v
	}
	if override.ThinkingSupported != nil {
		v := *override.ThinkingSupported
		out.ThinkingSupported = &v
	}
	if override.DefaultTier != "" {
		out.DefaultTier = override.DefaultTier
	}
	return out
}

type Surface struct {
	ID                string                       `json:"id"`
	Protocol          string                       `json:"protocol"`
	Origin            string                       `json:"origin"`
	APIVersion        string                       `json:"api_version"`
	Project           string                       `json:"project"`
	Location          string                       `json:"location"`
	Publisher         string                       `json:"publisher,omitempty"`
	DataPrefixes      []string                     `json:"data_prefixes,omitempty"`
	Models            []string                     `json:"models"`
	ModelLabels       map[string]map[string]string `json:"model_labels,omitempty"`
	ModelCapabilities map[string]ModelCapabilities `json:"model_capabilities,omitempty"`
	Agents            []string                     `json:"agents,omitempty"`
	Endpoint          string                       `json:"endpoint,omitempty"`
	Operations        []Operation                  `json:"operations"`
	// PromptCacheInjection selects opt-in Anthropic prompt-cache marker
	// injection ("off" | "auto") when this surface is targeted via a bridge.
	PromptCacheInjection string `json:"prompt_cache_injection,omitempty"`
	// Consumption pins a Google Cloud Vertex AI surface to Provisioned
	// Throughput ("dedicated") or pay-as-you-go ("shared"). Empty sends no
	// choice, and Google uses Provisioned Throughput first, then
	// pay-as-you-go for the overflow. See ConsumptionDedicated.
	Consumption string `json:"consumption,omitempty"`
	// Provider selects a non-Google native provider. Nil keeps the Google
	// Cloud surface contract (project/location/version/publisher) unchanged.
	Provider *Provider `json:"provider,omitempty"`
	// WebSocket configures how session operations (live.connect,
	// openai.v1.realtime, openai.v1.responses-websocket) are metered and
	// bounded. Nil keeps the defaults (see WebSocketSessions).
	WebSocket *WebSocketSessions `json:"websocket,omitempty"`
	// BusinessAICode configures operator-pinned entitlement and User-Agent
	// settings for Google Cloud Business AI Code surfaces.
	BusinessAICode *BusinessAICodeConfig `json:"business_ai_code,omitempty"`
	// CloudCodePA configures operator-pinned User-Agent settings for Google
	// Cloud Code PA surfaces.
	CloudCodePA *CloudCodePAConfig `json:"cloud_code_pa,omitempty"`
	// Limits configures optional per-surface request/response body, SSE frame,
	// and stream duration bounds.
	Limits *SurfaceLimits `json:"limits,omitempty"`
	// BillingLabels set to false stops AIPlex stamping its aiplex_* billing
	// labels on this Google Cloud surface's calls (billing_labels.go). Nil
	// means on. It is refused on surfaces that never carry them.
	BillingLabels *bool `json:"billing_labels,omitempty"`
}

var (
	segmentPattern         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]*$`)
	locationTokenPattern   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	apiVersionTokenPattern = regexp.MustCompile(`^v[0-9][A-Za-z0-9._-]{0,31}$`)
	originHostLabelPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

func validSegment(s string) bool       { return segmentPattern.MatchString(s) && s != "." && s != ".." }
func validLocationToken(s string) bool { return locationTokenPattern.MatchString(s) }
func validAPIVersionToken(s string) bool {
	return apiVersionTokenPattern.MatchString(s) && !strings.Contains(s, "..")
}

var (
	disallowedSurfacePrefixes = []netip.Prefix{
		// Cloud metadata IPs & CIDRs.
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("100.100.100.200/32"),
		netip.MustParsePrefix("168.63.129.16/32"),
		netip.MustParsePrefix("fd00:ec2::254/128"),
		netip.MustParsePrefix("fd20:ce::254/128"),
		// Special-purpose reserved IPv4 ranges.
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("240.0.0.0/4"),
	}
	nat64WellKnownPrefix = netip.MustParsePrefix("64:ff9b::/96")
)

func unwrapSurfaceIPv4(addr netip.Addr) netip.Addr {
	unmapped := addr.Unmap()
	if !unmapped.Is6() {
		return unmapped
	}
	if nat64WellKnownPrefix.Contains(unmapped) {
		b := unmapped.As16()
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
	}
	if unmapped != netip.IPv6Loopback() && unmapped != netip.IPv6Unspecified() {
		b := unmapped.As16()
		if [12]byte(b[:12]) == ([12]byte{}) {
			return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		}
	}
	return unmapped
}

func disallowedSurfaceAddr(addr netip.Addr) bool {
	for _, candidate := range []netip.Addr{addr.Unmap(), unwrapSurfaceIPv4(addr)} {
		if !candidate.IsValid() || candidate.IsUnspecified() || candidate.IsMulticast() || candidate.IsLinkLocalUnicast() || candidate.IsLinkLocalMulticast() {
			return true
		}
		for _, pfx := range disallowedSurfacePrefixes {
			if pfx.Contains(candidate) {
				return true
			}
		}
	}
	return false
}

// validateSurfaceOrigin checks that raw is a structurally clean HTTPS origin
// (https://host[:port] with no path, query, fragment, userinfo, trailing dot,
// trailing colon, wildcard, or link-local/metadata IP), or plain HTTP strictly
// on a literal loopback host (127.0.0.0/8, ::1, localhost) for local dev/tests.
func validateSurfaceOrigin(raw string) (*url.URL, error) {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, " \t\r\n\\") {
		return nil, fmt.Errorf("surface origin must be a configured HTTP(S) origin")
	}
	origin, err := url.Parse(raw)
	if err != nil || origin.Host == "" || origin.User != nil || origin.Opaque != "" || origin.RawQuery != "" || origin.Fragment != "" || (origin.Path != "" && origin.Path != "/") || (origin.Scheme != "https" && origin.Scheme != "http") || strings.Contains(origin.Host, "%") {
		return nil, fmt.Errorf("surface origin must be a configured HTTP(S) origin")
	}
	if !strings.HasPrefix(raw, origin.Scheme+"://") {
		return nil, fmt.Errorf("surface origin scheme must be lowercase")
	}
	if strings.HasSuffix(origin.Host, ":") {
		return nil, fmt.Errorf("surface origin has an empty port")
	}
	if port := origin.Port(); port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 || port[0] == '0' {
			return nil, fmt.Errorf("surface origin has an invalid port %q", port)
		}
	}
	host := origin.Hostname()
	if host == "" || strings.HasSuffix(host, ".") || strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
		return nil, fmt.Errorf("surface origin has an invalid hostname")
	}
	addr, addrErr := netip.ParseAddr(host)
	if addrErr == nil {
		if disallowedSurfaceAddr(addr) {
			return nil, fmt.Errorf("surface origin IP address is not allowed")
		}
	} else {
		if strings.ContainsAny(origin.Host, "[]") {
			return nil, fmt.Errorf("surface origin has an invalid IP literal")
		}
		lowerHost := strings.ToLower(host)
		switch lowerHost {
		case "metadata.google.internal", "metadata.goog", "metadata":
			return nil, fmt.Errorf("surface origin hostname is not allowed")
		}
		if strings.HasSuffix(lowerHost, ".localhost") {
			return nil, fmt.Errorf("surface origin hostname is not allowed")
		}
		for _, label := range strings.Split(host, ".") {
			if !originHostLabelPattern.MatchString(label) {
				return nil, fmt.Errorf("surface origin has an invalid hostname")
			}
		}
	}
	if origin.Scheme == "http" {
		if !strings.EqualFold(host, "localhost") && (addrErr != nil || !addr.Unmap().IsLoopback()) {
			return nil, fmt.Errorf("surface origin requires HTTPS; plain http is accepted only on a loopback host")
		}
	}
	return origin, nil
}

func (s Surface) Validate() error {
	if e := s.Limits.validate(); e != nil {
		return e
	}
	if s.BillingLabels != nil && (s.Provider != nil || s.IsBusinessAICode() || s.IsCloudCodePA()) {
		return fmt.Errorf("billing_labels applies only to Google Cloud (Vertex AI) surfaces")
	}
	if e := s.WebSocket.validate(); e != nil {
		return e
	}
	if e := s.validateSecondsMetering(); e != nil {
		return e
	}
	if s.WebSocket.tokenMetering() {
		for _, o := range s.Operations {
			if o.ID == openAILiveOperation {
				// Live voice is billed by session seconds; no token path can
				// observe them. It keeps session (request-count) metering.
				return fmt.Errorf("websocket.metering %q is not supported for %s (billed by session seconds); use %q", SessionMeteringToken, openAILiveOperation, SessionMeteringSession)
			}
			if o.ID == geminiLiveOperation {
				// Allowance windows settle on snapshot deltas, which needs
				// cumulative snapshots; the Developer API does not document them.
				return fmt.Errorf("websocket.metering %q is not supported for %s (usage snapshots are not documented as cumulative); use %q", SessionMeteringToken, geminiLiveOperation, SessionMeteringSession)
			}
		}
	}
	if e := validateModelLabels(s.ModelLabels); e != nil {
		return e
	}
	if e := validateModelCapabilities(s.ModelCapabilities); e != nil {
		return e
	}
	if e := s.validatePromptCacheInjection(); e != nil {
		return e
	}
	if e := s.validateConsumption(); e != nil {
		return e
	}
	if s.IsCloudCodePA() && (s.IsBusinessAICode() || s.Provider != nil) {
		return fmt.Errorf("cloud_code_pa surface cannot be combined with business_ai_code or provider")
	}
	if s.CloudCodePA != nil && !s.IsCloudCodePA() {
		return fmt.Errorf("cloud_code_pa configuration requires protocol %q", ProtocolCloudCodePA)
	}
	if s.IsCloudCodePA() {
		return s.validateCloudCodePA()
	}
	if s.IsBusinessAICode() {
		return s.validateBusinessAICode()
	}
	if s.Provider != nil {
		return s.validateProvider()
	}
	if !validSegment(s.ID) || s.Protocol == "" || !validSegment(s.Project) || !validLocationToken(s.Location) {
		return fmt.Errorf("surface requires valid id, protocol, project and location")
	}
	if !validAPIVersionToken(s.APIVersion) {
		return fmt.Errorf("unsupported model API version %q", s.APIVersion)
	}
	if _, e := validateSurfaceOrigin(s.Origin); e != nil {
		return e
	}
	if s.Publisher != "" && !validSegment(s.Publisher) {
		return fmt.Errorf("invalid publisher")
	}
	if s.Endpoint != "" && !validSegment(s.Endpoint) {
		return fmt.Errorf("invalid endpoint")
	}
	for _, prefix := range s.DataPrefixes {
		if _, e := normalizeDataURI(prefix); e != nil {
			return fmt.Errorf("invalid Cloud Storage data prefix: %w", e)
		}
	}
	seen := map[string]bool{}
	for _, m := range append(append([]string{}, s.Models...), s.Agents...) {
		if m == "" || strings.ContainsAny(m, "?#%\\\r\n") || strings.Contains(m, "..") || strings.HasPrefix(m, "/") {
			return fmt.Errorf("invalid model/agent identifier %q", m)
		}
	}
	if len(s.Operations) == 0 {
		return fmt.Errorf("surface has no allowed operations")
	}
	for _, o := range s.Operations {
		if !validSegment(o.ID) || seen[o.ID] {
			return fmt.Errorf("invalid or duplicate operation %q", o.ID)
		}
		seen[o.ID] = true
		if o.Method != "GET" && o.Method != "POST" && o.Method != "PATCH" && o.Method != "DELETE" {
			return fmt.Errorf("invalid operation method")
		}
		if o.Transport != HTTP && o.Transport != SSE && o.Transport != WebSocket {
			return fmt.Errorf("unsupported transport")
		}
		if o.Stateful && o.ResourceKind == "" {
			return fmt.Errorf("stateful operation requires resource kind")
		}
		if !strings.HasPrefix(o.Path, "/") || strings.ContainsAny(o.Path, "?#%\\\r\n ") || strings.Contains(o.Path, "..") || strings.Contains(o.Path, "//") {
			return fmt.Errorf("invalid operation path")
		}
		for _, part := range placeholderPattern.FindAllString(o.Path, -1) {
			switch part {
			case "{version}", "{project}", "{location}", "{publisher}", "{model}", "{endpoint}", "{id}":
			default:
				return fmt.Errorf("unknown operation placeholder %s", part)
			}
		}
		if strings.Contains(o.Path, "{publisher}") && s.Publisher == "" {
			return fmt.Errorf("operation requires publisher")
		}
		if strings.Contains(o.Path, "{endpoint}") && s.Endpoint == "" {
			return fmt.Errorf("operation requires endpoint")
		}
		if strings.Contains(o.Path, "{model}") && len(s.Models) == 0 {
			return fmt.Errorf("operation requires allowed models")
		}
	}
	return nil
}

var placeholderPattern = regexp.MustCompile(`\{[^{}]+\}`)

// GoogleOperations returns native operation contracts; a Surface selects an
// explicit subset. Availability remains model/region/account-specific.
func GoogleOperations() []Operation {
	ref := "https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/rest"
	base := "/{version}/projects/{project}/locations/{location}"
	model := base + "/publishers/{publisher}/models/{model}"
	ops := []Operation{}
	add := func(id, method, path string, transport Transport, action Action, kind string, stateful bool) {
		ops = append(ops, Operation{id, method, path, transport, action, kind, stateful, ref})
	}
	for _, method := range []string{"generateContent", "streamGenerateContent", "embedContent", "countTokens", "computeTokens", "predict", "rawPredict", "streamRawPredict", "predictLongRunning", "fetchPredictOperation"} {
		t := HTTP
		if method == "streamGenerateContent" || method == "streamRawPredict" {
			t = SSE
		}
		add("models."+method, "POST", model+":"+method, t, Invoke, "", false)
	}
	for i := range ops {
		if ops[i].ID == "models.predictLongRunning" {
			ops[i].Stateful = true
			ops[i].ResourceKind = "prediction-operation"
			ops[i].Action = Create
		}
		if ops[i].ID == "models.fetchPredictOperation" {
			ops[i].Stateful = true
			ops[i].ResourceKind = "prediction-operation"
			ops[i].Action = Read
		}
	}
	add("openai.chat-completions", "POST", base+"/endpoints/{endpoint}/chat/completions", SSE, Invoke, "", false)
	for _, method := range []string{"generateContent", "streamGenerateContent", "countTokens", "computeTokens", "predict", "rawPredict", "streamRawPredict"} {
		transport := HTTP
		if strings.HasPrefix(method, "stream") {
			transport = SSE
		}
		add("endpoints."+method, "POST", base+"/endpoints/{endpoint}:"+method, transport, Invoke, "", false)
	}
	for _, response := range []struct {
		id, method, path string
		action           Action
	}{{"create", "POST", "", Create}, {"get", "GET", "/{id}", Read}, {"delete", "DELETE", "/{id}", Delete}} {
		add("response."+response.id, response.method, base+"/endpoints/{endpoint}/responses"+response.path, HTTP, response.action, "response", true)
		ops[len(ops)-1].SourceURL = "https://docs.cloud.google.com/gemini-enterprise-agent-platform/models/partner-models/grok/responses"
	}

	for _, resource := range []struct {
		kind, path            string
		patch, delete, cancel bool
	}{{"interaction", "interactions", false, true, true}, {"cache", "cachedContents", true, true, false}, {"batch", "batchPredictionJobs", false, true, true}, {"tuning", "tuningJobs", false, false, true}, {"operation", "operations", false, true, true}} {
		prefix := base + "/" + resource.path
		if resource.kind != "operation" {
			add(resource.kind+".create", "POST", prefix, HTTP, Create, resource.kind, true)
			add(resource.kind+".list", "GET", prefix, HTTP, List, resource.kind, true)
		}
		add(resource.kind+".get", "GET", prefix+"/{id}", HTTP, Read, resource.kind, true)
		if resource.patch {
			add(resource.kind+".update", "PATCH", prefix+"/{id}", HTTP, Update, resource.kind, true)
		}
		if resource.delete {
			add(resource.kind+".delete", "DELETE", prefix+"/{id}", HTTP, Delete, resource.kind, true)
		}
		if resource.cancel {
			suffix := ":cancel"
			if resource.kind == "interaction" {
				suffix = "/cancel"
			}
			add(resource.kind+".cancel", "POST", prefix+"/{id}"+suffix, HTTP, Cancel, resource.kind, true)
		}
	}
	add("live.connect", "GET", "/ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent", WebSocket, Invoke, "live-session", true)
	return ops
}

func SelectOperations(ids ...string) ([]Operation, error) {
	all := map[string]Operation{}
	for _, o := range Operations() {
		all[o.ID] = o
	}
	out := make([]Operation, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		o, ok := all[id]
		if !ok || seen[id] {
			return nil, fmt.Errorf("unknown or duplicate operation %q", id)
		}
		seen[id] = true
		out = append(out, o)
	}
	return out, nil
}

// Registry snapshots surface configuration so callers cannot change an active
// allowlist by mutating slices after registration.
type Registry struct{ surfaces map[string]Surface }

func NewRegistry(surfaces ...Surface) (*Registry, error) {
	r := &Registry{surfaces: map[string]Surface{}}
	for _, s := range surfaces {
		if e := s.Validate(); e != nil {
			return nil, e
		}
		if _, ok := r.surfaces[s.ID]; ok {
			return nil, fmt.Errorf("duplicate surface")
		}
		r.surfaces[s.ID] = cloneSurface(s)
	}
	return r, nil
}
func (r *Registry) Get(id string) (Surface, bool) {
	s, ok := r.surfaces[id]
	return cloneSurface(s), ok
}
func (r *Registry) List() []Surface {
	out := []Surface{}
	for _, s := range r.surfaces {
		out = append(out, cloneSurface(s))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
func cloneSurface(s Surface) Surface {
	s.DataPrefixes = append([]string(nil), s.DataPrefixes...)
	s.Models = append([]string(nil), s.Models...)
	s.ModelLabels = cloneModelLabels(s.ModelLabels)
	s.ModelCapabilities = cloneModelCapabilitiesMap(s.ModelCapabilities)
	s.Agents = append([]string(nil), s.Agents...)
	s.Operations = append([]Operation(nil), s.Operations...)
	s.Provider = cloneProvider(s.Provider)
	s.BusinessAICode = cloneBusinessAICode(s.BusinessAICode)
	s.CloudCodePA = cloneCloudCodePA(s.CloudCodePA)
	if s.WebSocket != nil {
		copy := *s.WebSocket
		s.WebSocket = &copy
	}
	if s.Limits != nil {
		copy := *s.Limits
		s.Limits = &copy
	}
	if s.BillingLabels != nil {
		v := *s.BillingLabels
		s.BillingLabels = &v
	}
	return s
}

func cloneModelCapabilitiesMap(in map[string]ModelCapabilities) map[string]ModelCapabilities {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]ModelCapabilities, len(in))
	for model, cap := range in {
		out[model] = cloneModelCapabilitiesValue(cap)
	}
	return out
}

func cloneModelLabels(in map[string]map[string]string) map[string]map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]map[string]string, len(in))
	for model, labels := range in {
		if labels == nil {
			continue
		}
		mCopy := make(map[string]string, len(labels))
		for k, v := range labels {
			mCopy[k] = v
		}
		out[model] = mCopy
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func validModelKey(model string) bool {
	return model != "" && len(model) <= 256 && !strings.ContainsAny(model, "?#%\\\r\n") && !strings.Contains(model, "..") && !strings.HasPrefix(model, "/") && isPrintableUTF8(model)
}

func validateModelCapabilities(all map[string]ModelCapabilities) error {
	if len(all) > 256 {
		return fmt.Errorf("surface model_capabilities exceeds max 256 entries")
	}
	for model, cap := range all {
		if !validModelKey(model) {
			return fmt.Errorf("invalid model_capabilities key %q", model)
		}
		if err := cap.Validate(); err != nil {
			return fmt.Errorf("invalid model_capabilities[%q]: %w", model, err)
		}
	}
	return nil
}

func (s Surface) validatePromptCacheInjection() error {
	switch s.PromptCacheInjection {
	case "", PromptCacheInjectionOff:
		return nil
	case PromptCacheInjectionAuto:
		if s.Protocol != ProtocolAnthropic && s.Protocol != ProtocolVertexAnthropic {
			return fmt.Errorf("surface prompt_cache_injection %q is only supported for %s or %s protocols, not %q", s.PromptCacheInjection, ProtocolAnthropic, ProtocolVertexAnthropic, s.Protocol)
		}
		return nil
	default:
		return fmt.Errorf("invalid surface prompt_cache_injection %q: must be %q or %q", s.PromptCacheInjection, PromptCacheInjectionOff, PromptCacheInjectionAuto)
	}
}

func validateModelLabels(all map[string]map[string]string) error {
	if len(all) > 128 {
		return fmt.Errorf("surface model_labels exceeds max 128 entries")
	}
	for model, labels := range all {
		if !validModelKey(model) {
			return fmt.Errorf("invalid model_labels key %q", model)
		}
		if len(labels) == 0 || len(labels) > 32 {
			return fmt.Errorf("model_labels[%q] must have 1..32 labels", model)
		}
		for k, v := range labels {
			if k == "" || len(k) > 64 || strings.ContainsAny(k, " \t\r\n") || !isPrintableUTF8(k) {
				return fmt.Errorf("invalid model_labels[%q] label key %q", model, k)
			}
			if v == "" || len(v) > 256 || !isPrintableUTF8(v) {
				return fmt.Errorf("invalid model_labels[%q][%q] label value", model, k)
			}
		}
	}
	return nil
}

func isPrintableUTF8(s string) bool {
	for _, r := range s {
		if r == 0xFFFD || r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
	}
	return true
}

// LabelsForModel returns a shallow clone of configured ModelLabels matching nativeModel
// or its normalized ModelID, or nil when no labels apply.
func (s Surface) LabelsForModel(nativeModel string) map[string]string {
	if len(s.ModelLabels) == 0 || nativeModel == "" {
		return nil
	}
	raw := s.ModelLabels[nativeModel]
	if len(raw) == 0 {
		if id, err := s.ModelID(nativeModel); err == nil && id != nativeModel {
			raw = s.ModelLabels[id]
		}
	}
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		out[k] = v
	}
	return out
}

// CapabilitiesForModel returns a deep-cloned ModelCapabilities matching
// nativeModel or its normalized ModelID, or nil when none apply.
func (s Surface) CapabilitiesForModel(nativeModel string) *ModelCapabilities {
	if len(s.ModelCapabilities) == 0 || nativeModel == "" {
		return nil
	}
	if cap, ok := s.ModelCapabilities[nativeModel]; ok {
		return CloneModelCapabilities(&cap)
	}
	if id, err := s.ModelID(nativeModel); err == nil && id != nativeModel {
		if cap, ok := s.ModelCapabilities[id]; ok {
			return CloneModelCapabilities(&cap)
		}
	}
	return nil
}

// EffectiveProvider returns the surface's canonical provider identifier.
func (s Surface) EffectiveProvider() string {
	if s.Provider != nil && s.Provider.ID != "" {
		return s.Provider.ID
	}
	if s.IsBusinessAICode() {
		return ProviderBusinessAICode
	}
	if s.IsCloudCodePA() {
		return ProviderCloudCodePA
	}
	return "google"
}

// ModelID gives policy engines a profile-normalized model ID while retaining
// the exact native spelling in request metadata and the unchanged payload.
func (s Surface) ModelID(native string) (string, error) {
	g := Gateway{surface: s}
	if !g.allowedModel(native) {
		return "", fmt.Errorf("model is not allowed by surface")
	}
	return g.normalizeModel(native), nil
}

// Connection binds a provider-native surface to host-owned credentials and
// optional provisioning intent. Secrets are always referenced, never inline.
type Connection struct {
	Surface           Surface `json:"surface"`
	IdentityRef       string  `json:"identity_ref"`
	NetworkProfileRef string  `json:"network_profile_ref,omitempty"`
	BillingProject    string  `json:"billing_project,omitempty"`
	// Auth selects a tenant-scoped secret-reference credential for provider
	// surfaces, using the same reference scheme as tool connections.
	Auth *toolcredential.Auth `json:"auth,omitempty"`
	// CapacityPolicy opts a provider surface into advisory enforcement of
	// provider limit signals. Nil is off.
	CapacityPolicy *providerlimits.Policy `json:"capacity_policy,omitempty"`
}
