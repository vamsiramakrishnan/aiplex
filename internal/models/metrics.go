package models

import (
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// MetricPoint is a single data point for dashboard charts.
type MetricPoint struct {
	Timestamp time.Time `json:"timestamp"`
	Value     float64   `json:"value"`
}

// DashboardStats provides the unified overview for the Console dashboard.
type DashboardStats struct {
	// Counts
	TotalInstances   int `json:"total_instances"`
	RunningInstances int `json:"running_instances"`
	RegisteredAgents int `json:"registered_agents"`
	ActivePlanes     int `json:"active_planes"`

	// Per-plane
	MCPlexInstances     int `json:"mcplex_instances"`
	A2APlexInstances    int `json:"a2aplex_instances"`
	LLMPlexInstances    int `json:"llmplex_instances"`
	SkillsPlexInstances int `json:"skillsplex_instances"`

	// Usage (last 24h), from the usage ledger. A null value is unknown, never
	// zero: daily_cost / daily_cost_usd are null when no priced record is present
	// and daily_tokens when no record reported tokens. If the ledger cannot be read
	// the dashboard handler answers 503 STATS_UNAVAILABLE rather than a body,
	// so no usage figure is ever reported for an unreadable source.
	//
	// Legacy float USD total kept for backward compatibility; prefer DailyCost for exact per-currency, per-basis totals.
	DailyCostUSD        *float64                `json:"daily_cost_usd"`
	DailyCost           []usageledger.CostTotal `json:"daily_cost"`
	DailyTokens         *int64                  `json:"daily_tokens"`
	DailyRequests       *int64                  `json:"daily_requests"`
	DailyUsageTruncated bool                    `json:"daily_usage_truncated,omitempty"`
	// DailyUnknownCostRecords and DailyUnknownUsageRecords count the records
	// the totals above could not include (no price, or no token usage).
	DailyUnknownCostRecords  int64 `json:"daily_unknown_cost_records"`
	DailyUnknownUsageRecords int64 `json:"daily_unknown_usage_records"`
	// UsageSource is "ledger", or "legacy-store" (no ledger configured).
	UsageSource string `json:"usage_source"`

	// Activity
	ToolCalls                *int64 `json:"tool_calls_24h"`
	DelegationsRecordedTotal int64  `json:"delegations_recorded_total"`
	// Legacy all-time count kept for backward compatibility; prefer DelegationsRecordedTotal.
	A2ADelegations int64 `json:"a2a_delegations_24h"`
	PolicyDenials  int64 `json:"policy_denials_24h"`
}

// PolicyDenial records a single OPA/authz denial event.
type PolicyDenial struct {
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Plane     string    `json:"plane"`
	AgentID   string    `json:"agent_id"`
	UserID    string    `json:"user_id"`
	Action    string    `json:"action"` // e.g. "tools/call:search" or "llm:model:gpt-4.1"
	Scope     string    `json:"scope"`  // the scope that was missing
	Reason    string    `json:"reason"` // "scope_missing", "budget_exceeded", "rate_limited"
	RequestID string    `json:"request_id"`
	// TraceID is the W3C trace id of the refused request (32 lower-case hex),
	// when the reporter had a valid traceparent.
	TraceID string `json:"trace_id,omitempty"`
	// ExpiresAt is when a store drops the record (Firestore TTL field
	// expires_at). Not part of the API response.
	ExpiresAt time.Time `json:"-" firestore:"expires_at,omitempty"`
}
