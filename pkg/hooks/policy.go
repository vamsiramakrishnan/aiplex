package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
)

// Kind is the tenant resource kind of a hook policy.
const Kind = "hook-policy"

// Planes.
const (
	PlaneModels = "llmplex"
	PlaneTools  = "mcplex"
)

// Phases.
const (
	PhaseRequest  = "request"
	PhaseResponse = "response"
)

// Scope kinds, broadest first.
const (
	ScopeTenant         = "tenant"
	ScopeAccessPoint    = "access_point"
	ScopeModelSurface   = "model_surface"
	ScopeToolConnection = "tool_connection"
)

// Streaming settings for a streamed response when a response hook applies.
const (
	StreamingDeny        = "deny"
	StreamingBuffer      = "buffer"
	StreamingPassthrough = "passthrough_uninspected"
	// StreamingIncremental inspects a stream as it is forwarded, holding back
	// the last Resolved.HoldBack bytes of text. It is deny-only.
	StreamingIncremental = "incremental"
)

// Policy modes. An empty mode is ModeEnforce.
const (
	ModeEnforce = "enforce"
	// ModeShadow resolves a policy's hooks apart from the enforcing ones, so
	// they cannot change how traffic is handled.
	ModeShadow = "shadow"
)

// Bounds of hold_back_bytes, the stream text held back under
// StreamingIncremental.
const (
	DefaultHoldBack = 1024
	MinHoldBack     = 256
	MaxHoldBack     = 8192
)

// Hook types.
const (
	TypeRedact     = "redact"
	TypeSizeLimit  = "size_limit"
	TypeHTTP       = "http"
	TypeModelArmor = "model_armor"
)

// Limits on a policy.
const (
	MaxHooksPerPolicy = 16
	MaxRulesPerHook   = 64
	MaxPatternLength  = 1024
	MaxTimeoutMS      = 30000
	DefaultTimeoutMS  = 2000
	// MaxInspectBytes bounds the text one hook run sees (sum of part bytes).
	MaxInspectBytes = 4 << 20
)

// Policy binds an ordered hook list to a scope. A request collects every
// policy whose scope matches it; broader scopes run first and a narrower
// scope can only add hooks (see Resolve).
type Policy struct {
	Revision    uint64   `json:"-"` // Snapshot revision supplied by the resource store.
	ID          string   `json:"id"`
	Description string   `json:"description,omitempty"`
	Scope       Scope    `json:"scope"`
	Planes      []string `json:"planes,omitempty"`
	// Mode is enforce (default) or shadow.
	Mode string `json:"mode,omitempty"`
	// Streaming applies to a streamed model response when a response-phase
	// hook applies: deny (default), buffer, incremental or
	// passthrough_uninspected.
	Streaming string `json:"streaming,omitempty"`
	// HoldBackBytes is allowed only with streaming incremental (default
	// DefaultHoldBack, from MinHoldBack to MaxHoldBack).
	HoldBackBytes int `json:"hold_back_bytes,omitempty"`
	// NonText decides requests and responses with parts AIPlex cannot
	// inspect (images, audio, files): allow (default, counted in the
	// ledger as uninspected_parts) or deny.
	NonText string `json:"non_text,omitempty"`
	Hooks   []Hook `json:"hooks"`
}

// Scope selects where a policy applies. ID is empty for the tenant scope.
type Scope struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
}

// Hook is one configured hook.
type Hook struct {
	ID     string   `json:"id"`
	Type   string   `json:"type"`
	Phases []string `json:"phases"`
	// TimeoutMS bounds one run of the hook (default 2000, at most 30000).
	TimeoutMS int `json:"timeout_ms,omitempty"`
	// OnUninspectable decides a body the hook cannot inspect (a wire format
	// with no extractor, or a body that does not parse): deny (default) or
	// allow.
	OnUninspectable string `json:"on_uninspectable,omitempty"`
	// Message is the safe public message a caller sees when this hook
	// denies. It must not contain anything secret.
	Message    string            `json:"message,omitempty"`
	Redact     *RedactConfig     `json:"redact,omitempty"`
	SizeLimit  *SizeLimitConfig  `json:"size_limit,omitempty"`
	HTTP       *HTTPConfig       `json:"http,omitempty"`
	ModelArmor *ModelArmorConfig `json:"model_armor,omitempty"`
}

var identifier = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// DecodePolicy decodes and validates a stored or submitted spec. Unknown
// fields at any level are refused.
func DecodePolicy(id string, raw []byte) (Policy, error) {
	var p Policy
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Policy{}, fmt.Errorf("invalid hook policy: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Policy{}, fmt.Errorf("invalid hook policy: trailing data")
	}
	if id != "" && p.ID != id {
		return Policy{}, fmt.Errorf("id must equal the resource id %q", id)
	}
	return p, p.Validate()
}

// Validate checks a policy. Every regex is compiled here, so a pattern that
// does not compile is refused at save time.
func (p Policy) Validate() error {
	if !identifier.MatchString(p.ID) {
		return fmt.Errorf("id must be 1-63 lowercase letters, digits, '.', '_' or '-'")
	}
	if len(p.Description) > 512 {
		return fmt.Errorf("description is longer than 512 bytes")
	}
	switch p.Scope.Kind {
	case ScopeTenant:
		if p.Scope.ID != "" {
			return fmt.Errorf("scope.id must be empty for the tenant scope")
		}
	case ScopeAccessPoint, ScopeModelSurface, ScopeToolConnection:
		if p.Scope.ID == "" || len(p.Scope.ID) > 128 || strings.ContainsAny(p.Scope.ID, " /\r\n\t") {
			return fmt.Errorf("scope.id is required for scope %s", p.Scope.Kind)
		}
	default:
		return fmt.Errorf("scope.kind must be tenant, access_point, model_surface or tool_connection")
	}
	seenPlane := map[string]bool{}
	for _, plane := range p.Planes {
		if (plane != PlaneModels && plane != PlaneTools) || seenPlane[plane] {
			return fmt.Errorf("planes must be distinct values of llmplex and mcplex")
		}
		seenPlane[plane] = true
	}
	if p.Scope.Kind == ScopeModelSurface && seenPlane[PlaneTools] || p.Scope.Kind == ScopeToolConnection && seenPlane[PlaneModels] {
		return fmt.Errorf("planes do not match scope %s", p.Scope.Kind)
	}
	switch p.Mode {
	case "", ModeEnforce, ModeShadow:
	default:
		return fmt.Errorf("mode must be enforce or shadow")
	}
	switch p.Streaming {
	case "", StreamingDeny, StreamingBuffer, StreamingPassthrough, StreamingIncremental:
	default:
		return fmt.Errorf("streaming must be deny, buffer, incremental or passthrough_uninspected")
	}
	switch p.NonText {
	case "", "allow", "deny":
	default:
		return fmt.Errorf("non_text must be allow or deny")
	}
	if len(p.Hooks) == 0 || len(p.Hooks) > MaxHooksPerPolicy {
		return fmt.Errorf("hooks must list 1 to %d hooks", MaxHooksPerPolicy)
	}
	seen := map[string]bool{}
	for i, h := range p.Hooks {
		if err := h.validate(); err != nil {
			return fmt.Errorf("hooks[%d]: %w", i, err)
		}
		if h.Type == TypeModelArmor {
			if p.NonText != "deny" {
				return fmt.Errorf("hooks[%d]: model_armor requires explicit non_text: deny", i)
			}
			if p.Streaming == StreamingPassthrough {
				return fmt.Errorf("hooks[%d]: model_armor cannot use passthrough_uninspected", i)
			}
		}
		if seen[h.ID] {
			return fmt.Errorf("hooks[%d]: duplicate hook id %q", i, h.ID)
		}
		seen[h.ID] = true
	}
	return p.validateIncremental()
}

// validateIncremental checks hold_back_bytes and, under streaming
// incremental, that every response hook can run on a partial stream.
func (p Policy) validateIncremental() error {
	if p.Streaming != StreamingIncremental {
		if p.HoldBackBytes != 0 {
			return fmt.Errorf("hold_back_bytes requires streaming: incremental")
		}
		return nil
	}
	if p.HoldBackBytes != 0 && (p.HoldBackBytes < MinHoldBack || p.HoldBackBytes > MaxHoldBack) {
		return fmt.Errorf("hold_back_bytes must be between %d and %d", MinHoldBack, MaxHoldBack)
	}
	for i, h := range p.Hooks {
		if h.runsIn(PhaseResponse) && !incrementalHook(h) {
			return fmt.Errorf("hooks[%d]: streaming incremental allows only size_limit or deny-only redact response hooks, without on_uninspectable: allow", i)
		}
	}
	return nil
}

// incrementalHook reports whether a response hook can run on a partial
// stream: it can only deny, and it never lets uninspectable content through.
func incrementalHook(h Hook) bool {
	if h.OnUninspectable == "allow" {
		return false
	}
	switch h.Type {
	case TypeSizeLimit:
		return true
	case TypeRedact:
		if h.Redact == nil {
			return false
		}
		for _, r := range h.Redact.Rules {
			if r.Action != ActionDeny {
				return false
			}
		}
		return true
	}
	return false
}

// holdBack is the policy's own hold-back, or 0 without streaming incremental.
func (p Policy) holdBack() int {
	if p.Streaming != StreamingIncremental {
		return 0
	}
	if p.HoldBackBytes == 0 {
		return DefaultHoldBack
	}
	return p.HoldBackBytes
}

func (h Hook) validate() error {
	if !identifier.MatchString(h.ID) {
		return fmt.Errorf("id must be 1-63 lowercase letters, digits, '.', '_' or '-'")
	}
	if len(h.Phases) == 0 {
		return fmt.Errorf("phases is required (request, response or both)")
	}
	seen := map[string]bool{}
	for _, phase := range h.Phases {
		if (phase != PhaseRequest && phase != PhaseResponse) || seen[phase] {
			return fmt.Errorf("phases must be distinct values of request and response")
		}
		seen[phase] = true
	}
	if h.TimeoutMS < 0 || h.TimeoutMS > MaxTimeoutMS {
		return fmt.Errorf("timeout_ms must be between 1 and %d", MaxTimeoutMS)
	}
	switch h.OnUninspectable {
	case "", "deny", "allow":
	default:
		return fmt.Errorf("on_uninspectable must be deny or allow")
	}
	if len(h.Message) > 256 || !printable(h.Message) {
		return fmt.Errorf("message must be printable text of at most 256 bytes")
	}
	configs := 0
	for _, set := range []bool{h.Redact != nil, h.SizeLimit != nil, h.HTTP != nil, h.ModelArmor != nil} {
		if set {
			configs++
		}
	}
	if configs > 1 {
		return fmt.Errorf("exactly one of redact, size_limit, http or model_armor may be set")
	}
	switch h.Type {
	case TypeRedact:
		if h.Redact == nil {
			return fmt.Errorf("type redact requires a redact block")
		}
		_, err := compileRedact(*h.Redact)
		return err
	case TypeSizeLimit:
		if h.SizeLimit == nil {
			return fmt.Errorf("type size_limit requires a size_limit block")
		}
		return h.SizeLimit.validate()
	case TypeHTTP:
		if h.HTTP == nil {
			return fmt.Errorf("type http requires an http block")
		}
		return h.HTTP.validate()
	case TypeModelArmor:
		if h.ModelArmor == nil {
			return fmt.Errorf("type model_armor requires a model_armor block")
		}
		if h.OnUninspectable == "allow" {
			return fmt.Errorf("model_armor cannot allow uninspectable content")
		}
		return h.ModelArmor.validate()
	}
	return fmt.Errorf("unknown hook type %q (redact, size_limit, http or model_armor)", h.Type)
}

func printable(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func (h Hook) timeoutMS() int {
	if h.TimeoutMS == 0 {
		return DefaultTimeoutMS
	}
	return h.TimeoutMS
}

func (h Hook) runsIn(phase string) bool {
	for _, p := range h.Phases {
		if p == phase {
			return true
		}
	}
	return false
}

// Target is what one exchange is: the scopes it falls under.
type Target struct {
	Plane         string
	AccessPointID string
	ModelSurface  string
	// ModelSurfaces adds further model surfaces: a routed access-point model
	// resolves the policies of every one of its backends together, so the
	// request hooks run once with the union (scopes add, never remove).
	ModelSurfaces  []string
	ToolConnection string
}

// Resolved is the effective configuration for one exchange.
type Resolved struct {
	Hooks []ResolvedHook
	// Streaming and NonText are the most restrictive settings of every
	// matching policy, so a narrower scope cannot loosen a broader one.
	Streaming string
	NonText   string
	// HoldBack is the largest hold-back of the incremental policies; 0 unless
	// Streaming is incremental.
	HoldBack int
	// Shadow holds the hooks of shadow policies, in the same order as Hooks.
	// Their policies' settings are not merged into the fields above.
	Shadow []ResolvedHook
}

// ResolvedHook is a hook with the policy it came from.
type ResolvedHook struct {
	PolicyRevision uint64
	PolicyID       string
	Hook
	// nonText is the owning policy's NonText; set only for shadow hooks.
	nonText          string
	compiledRedact   []compiledRule
	redactCompileErr error
	redactCompiled   bool
}

func resolveHook(p Policy, h Hook) ResolvedHook {
	rh := ResolvedHook{PolicyID: p.ID, PolicyRevision: p.Revision, Hook: h}
	if h.Type == TypeRedact && h.Redact != nil {
		rh.compiledRedact, rh.redactCompileErr = compileRedact(*h.Redact)
		rh.redactCompiled = true
	}
	return rh
}

// Name is the hook's ledger identifier: policy/hook.
func (h ResolvedHook) Name() string { return h.PolicyID + "/" + h.ID }

func scopeRank(kind string) int {
	switch kind {
	case ScopeTenant:
		return 0
	case ScopeAccessPoint:
		return 1
	}
	return 2
}

// Resolve selects the policies that apply to target. Tenant policies run
// first, then access point, then model surface or tool connection; within a
// scope, policies run in id order. A narrower scope adds hooks; it cannot
// remove or weaken a broader one. Shadow policies go to Resolved.Shadow only.
func Resolve(policies []Policy, target Target) Resolved {
	matched := []Policy{}
	for _, p := range policies {
		if !p.applies(target) {
			continue
		}
		matched = append(matched, p)
	}
	sort.SliceStable(matched, func(i, j int) bool {
		ri, rj := scopeRank(matched[i].Scope.Kind), scopeRank(matched[j].Scope.Kind)
		if ri != rj {
			return ri < rj
		}
		return matched[i].ID < matched[j].ID
	})
	out := Resolved{Streaming: StreamingPassthrough, NonText: "allow"}
	if len(matched) == 0 {
		return out
	}
	strict := map[string]int{StreamingPassthrough: 0, StreamingIncremental: 1, StreamingBuffer: 2, StreamingDeny: 3}
	hold := 0
	for _, p := range matched {
		if p.Mode == ModeShadow {
			for _, h := range p.Hooks {
				rh := resolveHook(p, h)
				rh.nonText = p.NonText
				out.Shadow = append(out.Shadow, rh)
			}
			continue
		}
		hold = max(hold, p.holdBack())
		streaming := p.Streaming
		if streaming == "" {
			streaming = StreamingDeny
		}
		if strict[streaming] > strict[out.Streaming] {
			out.Streaming = streaming
		}
		if p.NonText == "deny" {
			out.NonText = "deny"
		}
		for _, h := range p.Hooks {
			out.Hooks = append(out.Hooks, resolveHook(p, h))
		}
	}
	if out.Streaming == StreamingIncremental {
		out.HoldBack = hold
	}
	return out
}

// Resolved returns the policy's own hooks and settings, ignoring its scope
// and planes (a dry run).
func (p Policy) Resolved() Resolved {
	out := Resolved{Streaming: p.Streaming, NonText: p.NonText, HoldBack: p.holdBack()}
	if out.Streaming == "" {
		out.Streaming = StreamingDeny
	}
	if out.NonText == "" {
		out.NonText = "allow"
	}
	for _, h := range p.Hooks {
		out.Hooks = append(out.Hooks, resolveHook(p, h))
	}
	return out
}

func (p Policy) applies(t Target) bool {
	if len(p.Planes) > 0 {
		found := false
		for _, plane := range p.Planes {
			found = found || plane == t.Plane
		}
		if !found {
			return false
		}
	}
	switch p.Scope.Kind {
	case ScopeTenant:
		return true
	case ScopeAccessPoint:
		return t.AccessPointID != "" && p.Scope.ID == t.AccessPointID
	case ScopeModelSurface:
		if t.Plane != PlaneModels {
			return false
		}
		for _, s := range t.ModelSurfaces {
			if p.Scope.ID == s {
				return true
			}
		}
		return p.Scope.ID == t.ModelSurface
	case ScopeToolConnection:
		return t.Plane == PlaneTools && p.Scope.ID == t.ToolConnection
	}
	return false
}

// HasPhase reports whether any hook runs in phase.
func (r Resolved) HasPhase(phase string) bool {
	for _, h := range r.Hooks {
		if h.runsIn(phase) {
			return true
		}
	}
	return false
}

// HasHook reports whether a particular adapter runs in this phase.
func (r Resolved) HasHook(kind, phase string) bool {
	for _, h := range r.Hooks {
		if h.Type == kind && h.runsIn(phase) {
			return true
		}
	}
	return false
}

// ShadowHasPhase reports whether any shadow hook runs in phase.
func (r Resolved) ShadowHasPhase(phase string) bool {
	for _, h := range r.Shadow {
		if h.runsIn(phase) {
			return true
		}
	}
	return false
}
