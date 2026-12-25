package accesspolicy

import (
	"encoding/json"
	"time"
)

// Caller describes the verified actor making a request.
type Caller struct {
	Principal   string     `json:"principal,omitempty"`
	Subject     string     `json:"subject,omitempty"`
	Kind        string     `json:"kind,omitempty"`
	Workload    string     `json:"workload,omitempty"`
	GroupsKnown bool       `json:"groups_known"`
	Groups      []string   `json:"groups,omitempty"`
	GroupRefs   []GroupRef `json:"group_refs,omitempty"`
	Roles       []string   `json:"roles,omitempty"`
	Scopes      []string   `json:"scopes,omitempty"`
	AuthMethod  string     `json:"auth_method,omitempty"`
}

// EffectiveGroupRefs returns all normalized GroupRef memberships from GroupRefs
// and legacy bare Groups entries (deduplicated).
func (c Caller) EffectiveGroupRefs() []GroupRef {
	if !c.GroupsKnown {
		return nil
	}
	if len(c.GroupRefs) == 0 && len(c.Groups) == 0 {
		return nil
	}
	seen := make(map[GroupRef]struct{}, len(c.GroupRefs)+len(c.Groups))
	out := make([]GroupRef, 0, len(c.GroupRefs)+len(c.Groups))
	for _, g := range c.GroupRefs {
		if g.ID == "" {
			continue
		}
		if _, ok := seen[g]; ok {
			continue
		}
		seen[g] = struct{}{}
		out = append(out, g)
	}
	for _, id := range c.Groups {
		if id == "" {
			continue
		}
		g := GroupRef{ID: id}
		if _, ok := seen[g]; ok {
			continue
		}
		// Only append a bare group ID if it wasn't already supplied with a source.
		alreadyHaveID := false
		for existing := range seen {
			if existing.ID == id {
				alreadyHaveID = true
				break
			}
		}
		if alreadyHaveID {
			continue
		}
		seen[g] = struct{}{}
		out = append(out, g)
	}
	return out
}

// EffectiveGroupIDs returns deduplicated bare group IDs when GroupsKnown is true.
func (c Caller) EffectiveGroupIDs() []string {
	refs := c.EffectiveGroupRefs()
	if len(refs) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(refs))
	out := make([]string, 0, len(refs))
	for _, g := range refs {
		if _, ok := seen[g.ID]; ok {
			continue
		}
		seen[g.ID] = struct{}{}
		out = append(out, g.ID)
	}
	return out
}

// AccessPoint describes the access point (when applicable) handling the request.
type AccessPoint struct {
	ID            string            `json:"id,omitempty"`
	GroupProvider string            `json:"group_provider,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
}

// RequestFacts describes transport metadata about the incoming request.
type RequestFacts struct {
	TenantID   string `json:"tenant_id,omitempty"`
	Method     string `json:"method,omitempty"`
	Path       string `json:"path,omitempty"`
	Protocol   string `json:"protocol,omitempty"`
	Operation  string `json:"operation,omitempty"`
	Alias      string `json:"alias,omitempty"`
	ClientKind string `json:"client_kind,omitempty"`
	TraceID    string `json:"trace_id,omitempty"`
}

// ModelFacts describes the resolved target model and upstream surface for model-plane requests.
type ModelFacts struct {
	ID          string            `json:"id,omitempty"`
	Alias       string            `json:"alias,omitempty"`
	NativeModel string            `json:"native_model,omitempty"`
	Provider    string            `json:"provider,omitempty"`
	Protocol    string            `json:"protocol,omitempty"`
	Operation   string            `json:"operation,omitempty"`
	SurfaceID   string            `json:"surface_id,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
}

// BatchFileUpload is the operation that names the models of a batch input file and runs
// none of them. The batch that is made of the file does, so an approval rule that is only
// about a model asks there.
const BatchFileUpload = "openai.v1.files-create"

// SurfaceFacts describes the resolved model surface.
type SurfaceFacts struct {
	ID        string `json:"id,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Protocol  string `json:"protocol,omitempty"`
	Origin    string `json:"origin,omitempty"`
	Location  string `json:"location,omitempty"`
	Publisher string `json:"publisher,omitempty"`
}

// Annotations mirrors MCP tool behavioral annotations.
// Nil pointer fields represent unknown / undeclared hints and are never
// flattened to false during policy evaluation.
type Annotations struct {
	ReadOnlyHint    *bool `json:"read_only_hint,omitempty"`
	DestructiveHint *bool `json:"destructive_hint,omitempty"`
	IdempotentHint  *bool `json:"idempotent_hint,omitempty"`
	OpenWorldHint   *bool `json:"open_world_hint,omitempty"`
}

// ToolFacts describes the resolved MCP tool and connection for tool-plane requests.
type ToolFacts struct {
	ConnectionID string      `json:"connection_id,omitempty"`
	Name         string      `json:"name,omitempty"`
	Title        string      `json:"title,omitempty"`
	ToolSet      string      `json:"tool_set,omitempty"`
	Annotations  Annotations `json:"annotations,omitempty"`
}

// TrustFacts describes computed trust telemetry for shared skills or agents.
type TrustFacts struct {
	Available                  bool     `json:"available"`
	Verified                   bool     `json:"verified"`
	Tier                       string   `json:"tier,omitempty"`
	Digest                     string   `json:"digest,omitempty"`
	Attested                   bool     `json:"attested"`
	Quarantined                bool     `json:"quarantined"`
	HasMetrics                 bool     `json:"has_metrics"`
	DeduplicatedUses           int64    `json:"deduplicated_uses"`
	DistinctPrincipals         int64    `json:"distinct_principals"`
	DistinctNonOwnerPrincipals int64    `json:"distinct_non_owner_principals"`
	Score                      *float64 `json:"score,omitempty"`
	TrustScore                 *float64 `json:"trust_score,omitempty"`
	SuccessRate                *float64 `json:"success_rate,omitempty"`
	WilsonLowerBound           *float64 `json:"wilson_lower_bound,omitempty"`
	DistinctGroups             *int64   `json:"distinct_groups,omitempty"`
}

// SkillFacts describes the resolved shared skill for skill-plane requests.
type SkillFacts struct {
	ID         string     `json:"id,omitempty"`
	Name       string     `json:"name,omitempty"`
	Owner      string     `json:"owner,omitempty"`
	TenantID   string     `json:"tenant_id,omitempty"`
	Visibility string     `json:"visibility,omitempty"`
	Scope      string     `json:"scope,omitempty"`
	Tags       []string   `json:"tags,omitempty"`
	Trust      TrustFacts `json:"trust,omitempty"`
}

// AgentFacts describes the resolved A2A agent for agent-plane requests.
type AgentFacts struct {
	ID         string     `json:"id,omitempty"`
	Name       string     `json:"name,omitempty"`
	Owner      string     `json:"owner,omitempty"`
	TenantID   string     `json:"tenant_id,omitempty"`
	Visibility string     `json:"visibility,omitempty"`
	Protocol   string     `json:"protocol,omitempty"`
	Skills     []string   `json:"skills,omitempty"`
	Trust      TrustFacts `json:"trust,omitempty"`
}

// MemoryFacts describes the resolved memory namespace, key, and operation for memory-plane requests.
type MemoryFacts struct {
	Namespace  string   `json:"namespace,omitempty"`
	Key        string   `json:"key,omitempty"`
	Operation  string   `json:"operation,omitempty"`
	Visibility string   `json:"visibility,omitempty"`
	Tags       []string `json:"tags,omitempty"`
}

// EvalInput holds all facts supplied when evaluating an access policy stack.
type EvalInput struct {
	Plane       string          `json:"plane"`
	Now         time.Time       `json:"now,omitempty"`
	Caller      Caller          `json:"caller"`
	AccessPoint AccessPoint     `json:"access_point,omitempty"`
	Request     RequestFacts    `json:"request,omitempty"`
	Model       ModelFacts      `json:"model,omitempty"`
	Surface     SurfaceFacts    `json:"surface,omitempty"`
	Tool        ToolFacts       `json:"tool,omitempty"`
	Args        json.RawMessage `json:"args,omitempty"`
	Skill       SkillFacts      `json:"skill,omitempty"`
	Agent       AgentFacts      `json:"agent,omitempty"`
	Memory      MemoryFacts     `json:"memory,omitempty"`
	Trust       *TrustFacts     `json:"trust,omitempty"`
}

func (in EvalInput) operation() string {
	return firstNonEmpty(in.Model.Operation, in.Request.Operation, in.Memory.Operation)
}

// EffectiveTrust returns the explicit Trust facts or falls back to Skill/Agent trust on those planes.
func (in EvalInput) EffectiveTrust() TrustFacts {
	if in.Trust != nil {
		return *in.Trust
	}
	switch in.Plane {
	case PlaneSkill:
		return in.Skill.Trust
	case PlaneAgent:
		return in.Agent.Trust
	default:
		return TrustFacts{}
	}
}
