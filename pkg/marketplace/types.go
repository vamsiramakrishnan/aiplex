// Package marketplace provides a tenant-scoped, fail-closed unified catalog
// and authoritative usage analytics across AIPlex skills, tools, and agents.
//
// Catalog entries strictly sanitize credentials, secret references, and
// identity references. Analytics metrics separate authoritative managed
// sources (SourceManaged and SourceEgressCallout) from advisory client-reported
// telemetry (SourceReported), and keep unknown rates, latencies, and costs as
// nil rather than manufacturing zeros.
package marketplace

import (
	"context"
	"errors"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Marketplace asset planes.
const (
	PlaneSkill  = accesspolicy.PlaneSkill // "skill"
	PlaneTool   = accesspolicy.PlaneTool  // "tool"
	PlaneAgent  = accesspolicy.PlaneAgent // "agent"
	PlaneModel  = accesspolicy.PlaneModel // "model"
	PlaneMemory = "memory"                // matches accesspolicy.PlaneMemory
)

// Control-plane resource kinds exposed by the marketplace catalog.
const (
	KindModelSurface       = "model-surface"
	KindToolConnection     = "tool-connection"
	KindToolConnectionACL  = "tool-connection-acl"
	KindAgentConnectionACL = "agent-connection-acl"
	KindMemoryNamespace    = "memory-namespace"
)

// Pagination bounds for catalog and analytics queries.
const (
	DefaultLimit = 50
	MaxLimit     = 200
)

var (
	// ErrInvalidQuery indicates malformed or unsupported filter/pagination inputs.
	ErrInvalidQuery = errors.New("marketplace: invalid query")
	// ErrLedgerUnavailable indicates analytics was invoked without a configured usage ledger.
	ErrLedgerUnavailable = errors.New("marketplace: usage ledger unavailable")
)

// ValidPlane reports whether plane is a supported marketplace plane.
func ValidPlane(plane string) bool {
	switch plane {
	case PlaneSkill, PlaneTool, PlaneAgent, PlaneModel, PlaneMemory:
		return true
	default:
		return false
	}
}

// PolicyChecker evaluates whether a catalog asset is admitted by policy.
// Returning an error or allowed=false excludes the asset unless explicitly
// overridden by an operator with IncludeUnadmitted (errors always fail closed).
type PolicyChecker func(ctx context.Context, plane, id, kind string) (allowed bool, err error)

// CatalogQuery filters, authorizes, and paginates marketplace assets in a tenant.
type CatalogQuery struct {
	TenantID          string
	Caller            sharing.Caller
	IsOperator        bool
	Plane             string
	Query             string
	Tag               string
	MinTrustTier      string
	Visibility        string
	IncludeUnadmitted bool
	PolicyFilter      PolicyChecker `json:"-"`
	Limit             int
	Offset            int
}

// CatalogEntry represents one sanitized, tenant-scoped asset across skills,
// tools, and agents. Unknown trust metrics stay nil rather than zero.
type CatalogEntry struct {
	ID                     string             `json:"id"`
	Plane                  string             `json:"plane"`
	ResourceKind           string             `json:"resource_kind"`
	Name                   string             `json:"name"`
	Description            string             `json:"description,omitempty"`
	LatestVersion          string             `json:"latest_version,omitempty"`
	LatestDigest           string             `json:"latest_digest,omitempty"`
	Owner                  sharing.Owner      `json:"owner"`
	Visibility             sharing.Visibility `json:"visibility"`
	Tags                   map[string]string  `json:"tags,omitempty"`
	TrustTier              string             `json:"trust_tier"`
	TrustScore             *float64           `json:"trust_score,omitempty"`
	SampleCount            *int64             `json:"sample_count,omitempty"`
	DistinctPrincipals     *int64             `json:"distinct_principals,omitempty"`
	DistinctWorkforceUsers *int64             `json:"distinct_workforce_users,omitempty"`
	DistinctGroups         *int64             `json:"distinct_groups,omitempty"`
	Capabilities           []string           `json:"capabilities,omitempty"`
}

// CatalogPage is one bounded page of sorted CatalogEntry results.
type CatalogPage struct {
	Entries []CatalogEntry `json:"entries"`
	Total   int            `json:"total"`
	Limit   int            `json:"limit"`
	Offset  int            `json:"offset"`
}

// AnalyticsQuery selects authoritative usage metrics over [Since, Until).
type AnalyticsQuery struct {
	TenantID        string
	Plane           string
	ResourceID      string
	Since           time.Time
	Until           time.Time
	IncludeReported bool
	Limit           int
}

// SkillActivationAnalytics summarizes reported skill activations, plugin
// lifecycle signals, and read-time trace corroboration against authoritative
// managed gateway exchanges (populated only on skill rows when IncludeReported=true).
// Because multiple skills can co-activate in a single trace, attributed managed
// LLM totals may overlap across skills and must not be summed as tenant spend.
type SkillActivationAnalytics struct {
	ReportedActivations        int64                   `json:"reported_activations"`
	CorroboratedActivations    int64                   `json:"corroborated_activations"`
	CorroboratedTraces         int64                   `json:"corroborated_traces"`
	CorroboratedPrincipals     int64                   `json:"corroborated_principals"`
	TriggerExplicit            int64                   `json:"trigger_explicit"`
	TriggerProactive           int64                   `json:"trigger_proactive"`
	TriggerNested              int64                   `json:"trigger_nested"`
	TriggerUnknown             int64                   `json:"trigger_unknown"`
	CorroboratedExplicit       int64                   `json:"corroborated_explicit"`
	CorroboratedProactive      int64                   `json:"corroborated_proactive"`
	CorroboratedNested         int64                   `json:"corroborated_nested"`
	CorroboratedTriggerUnknown int64                   `json:"corroborated_trigger_unknown"`
	PluginInstalledCount       int64                   `json:"plugin_installed_count,omitempty"`
	PluginLoadedCount          int64                   `json:"plugin_loaded_count,omitempty"`
	RedactedCount              int64                   `json:"redacted_count,omitempty"`
	ManagedLLMRecords          int64                   `json:"managed_llm_records,omitempty"`
	ManagedTokens              map[string]int64        `json:"managed_tokens,omitempty"`
	ManagedTokensUnknown       map[string]int64        `json:"managed_tokens_unknown,omitempty"`
	ManagedCacheHitRatio       *float64                `json:"managed_cache_hit_ratio,omitempty"`
	ManagedUncachedInputTokens *int64                  `json:"managed_uncached_input_tokens,omitempty"`
	ManagedCost                []usageledger.CostTotal `json:"managed_cost,omitempty"`
	ManagedUnknownCostRecords  int64                   `json:"managed_unknown_cost_records,omitempty"`
}

// AnalyticsRow summarizes authoritative usage for one (plane, kind, id, version, digest).
// Unknown rates, latencies, and mixed or partially unknown costs remain nil.
type AnalyticsRow struct {
	Plane                    string                    `json:"plane"`
	ResourceKind             string                    `json:"resource_kind"`
	ResourceID               string                    `json:"resource_id"`
	Version                  string                    `json:"version,omitempty"`
	Digest                   string                    `json:"digest,omitempty"`
	Invocations              int64                     `json:"invocations"`
	OKCount                  int64                     `json:"ok_count"`
	ErrorCount               int64                     `json:"error_count"`
	DeniedCount              int64                     `json:"denied_count"`
	ReportedCount            *int64                    `json:"reported_count,omitempty"`
	ReportedUniquePrincipals *int64                    `json:"reported_unique_principals,omitempty"`
	SuccessRate              *float64                  `json:"success_rate,omitempty"`
	UniquePrincipals         int64                     `json:"unique_principals"`
	UniqueGroups             int64                     `json:"unique_groups"`
	LatencyP50MS             *int64                    `json:"latency_p50_ms,omitempty"`
	LatencyP95MS             *int64                    `json:"latency_p95_ms,omitempty"`
	Currency                 string                    `json:"currency,omitempty"`
	TotalCostMinor           *string                   `json:"total_cost_minor,omitempty"`
	KnownCostMinor           *string                   `json:"known_cost_minor,omitempty"`
	Cost                     []usageledger.CostTotal   `json:"cost,omitempty"`
	UnknownCostCount         int64                     `json:"unknown_cost_count"`
	Activations              *SkillActivationAnalytics `json:"activations,omitempty"`
}

// VersionDelta compares consecutive observed versions of a multi-version skill or agent.
type VersionDelta struct {
	AssetID          string   `json:"asset_id"`
	Plane            string   `json:"plane"`
	FromVersion      string   `json:"from_version"`
	FromDigest       string   `json:"from_digest"`
	ToVersion        string   `json:"to_version"`
	ToDigest         string   `json:"to_digest"`
	FromSuccessRate  *float64 `json:"from_success_rate,omitempty"`
	ToSuccessRate    *float64 `json:"to_success_rate,omitempty"`
	SuccessRateDelta *float64 `json:"success_rate_delta,omitempty"`
	FromP95MS        *int64   `json:"from_p95_ms,omitempty"`
	ToP95MS          *int64   `json:"to_p95_ms,omitempty"`
	Notes            string   `json:"notes,omitempty"`
}

// AnalyticsReport is the output of AnalyticsService.Report.
type AnalyticsReport struct {
	Rows      []AnalyticsRow `json:"rows"`
	Deltas    []VersionDelta `json:"deltas"`
	Truncated bool           `json:"truncated"`
}
