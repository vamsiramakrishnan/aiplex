package models

import (
	"strings"
	"time"
)

// PricingStatus classifies the provenance of a template's list pricing.
const (
	// PricingStatusCatalog indicates input/output prices were resolved from a
	// pinned price catalog entry with source and retrieval date.
	PricingStatusCatalog = "catalog"
	// PricingStatusUnknown indicates no price is available for the template;
	// unknown is never represented as 0.
	PricingStatusUnknown = "unknown"
	// PricingStatusLegacyUnsourced marks a legacy template row that carries
	// numeric pricing without a recorded catalog source.
	PricingStatusLegacyUnsourced = "legacy_unsourced"
)

// Template represents a deployable catalog entry (MCP server, A2A agent, or LLM provider).
type Template struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	Plane       Plane  `json:"plane"`
	Name        string `json:"name"`
	Description string `json:"description"`

	// MCPlex / A2APlex
	Image      string `json:"image,omitempty"`
	Repository string `json:"repository,omitempty"`
	Version    string `json:"version,omitempty"`

	// MCPlex
	Tools []ToolInfo `json:"tools,omitempty"`

	// A2APlex
	TaskTypes []string       `json:"task_types,omitempty"`
	AgentCard map[string]any `json:"agent_card,omitempty"`

	// SkillsPlex
	Skills      []SkillInfo `json:"skills,omitempty"`
	SkillBundle string      `json:"skill_bundle,omitempty"`

	// LLMPlex
	ModelID         string   `json:"model_id,omitempty"`
	Provider        string   `json:"provider,omitempty"`
	Capabilities    []string `json:"capabilities,omitempty"`
	FallbackModelID string   `json:"fallback_model_id,omitempty"`

	// Common
	Category       string          `json:"category"`
	ConfigSchema   map[string]any  `json:"config_schema,omitempty"`
	ResourceLimits *ResourceLimits `json:"resource_limits,omitempty"`
	Verified       bool            `json:"verified"`
	Tags           []string        `json:"tags,omitempty"`
	Pricing        *Pricing        `json:"pricing,omitempty"`
	PricingStatus  string          `json:"pricing_status,omitempty"`
	CreatedAt      time.Time       `json:"created_at,omitempty"`
	UpdatedAt      time.Time       `json:"updated_at,omitempty"`
}

// NormalizePricing ensures every LLM template has an explicit pricing status:
// catalogued rows carry their source, unsourced legacy rows are flagged
// legacy_unsourced, and unknown rows never carry zeroed numeric prices.
func (t *Template) NormalizePricing() {
	if t == nil {
		return
	}
	if t.Pricing == nil {
		if t.Plane == PlaneLLMPlex && strings.TrimSpace(t.PricingStatus) == "" {
			t.PricingStatus = PricingStatusUnknown
		}
		return
	}
	if t.Pricing.Status == PricingStatusUnknown {
		t.Pricing = nil
		t.PricingStatus = PricingStatusUnknown
		return
	}
	if strings.TrimSpace(t.Pricing.Source) == "" {
		t.Pricing.Status = PricingStatusLegacyUnsourced
		t.PricingStatus = PricingStatusLegacyUnsourced
		return
	}
	if strings.TrimSpace(t.Pricing.Status) == "" {
		t.Pricing.Status = PricingStatusCatalog
	}
	t.PricingStatus = t.Pricing.Status
}

// ToolInfo describes a single MCP tool.
type ToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ResourceLimits specifies CPU/memory for a deployment.
type ResourceLimits struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// Pricing holds per-million-token list pricing for LLM providers along with its
// provenance. An unknown price is represented by a nil Pricing pointer and
// Template.PricingStatus == PricingStatusUnknown, never as 0.
type Pricing struct {
	Input       float64 `json:"input"`
	Output      float64 `json:"output"`
	Status      string  `json:"status,omitempty"`
	Source      string  `json:"source,omitempty"`
	RetrievedAt string  `json:"retrieved_at,omitempty"`
	CatalogID   string  `json:"catalog_id,omitempty"`
	SourceURL   string  `json:"source_url,omitempty"`
}
