package alerts

import "slices"

// Severities, least severe first.
const (
	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// EventType describes one alert a webhook can subscribe to. The table below is
// the only list of event types: validation, the API, the CLI, the Console and
// docs/alerts.md all use it.
type EventType struct {
	Type       string   `json:"type"`
	Severities []string `json:"severities"`
	// Description says when the alert is sent.
	Description string `json:"description"`
	// Details names the keys an event of this type can carry in details.
	Details []string `json:"details,omitempty"`
}

var eventTypes = []EventType{
	{Type: EventBudgetThreshold50, Severities: []string{SeverityInfo}, Description: "A budget passed one of its thresholds from 50% to 79%.", Details: []string{"scope_key", "window_id"}},
	{Type: EventBudgetThreshold80, Severities: []string{SeverityWarning}, Description: "A budget passed one of its thresholds from 80% to 99%.", Details: []string{"scope_key", "window_id"}},
	{Type: EventBudgetThreshold100, Severities: []string{SeverityCritical}, Description: "A budget reached its limit.", Details: []string{"scope_key", "window_id"}},
	{Type: EventBudgetExhausted, Severities: []string{SeverityCritical}, Description: "A budget refused a request."},
	{Type: EventBudgetTopUpRequested, Severities: []string{SeverityInfo}, Description: "Someone asked for a budget top-up.", Details: []string{"budget_id", "currency", "principal_id", "request_id", "requested_amount", "unit"}},
	{Type: EventBudgetTopUpDecided, Severities: []string{SeverityInfo, SeverityWarning}, Description: "A top-up request was approved or rejected.", Details: []string{"adjustment_entry_id", "adjustment_id", "approved_amount", "budget_id", "decided_by", "principal_id", "request_id", "status"}},
	{Type: EventUnknownExposure, Severities: []string{SeverityWarning}, Description: "Quota attempts have had an unknown outcome for longer than the warning age. Repeats every hour while it lasts.", Details: []string{"attempts", "exposure", "exposure_complete", "oldest_age", "threshold", "undated_attempts", "unreadable_attempts"}},
	{Type: EventQuotaBindingExposure, Severities: []string{SeverityWarning, SeverityCritical}, Description: "A quota binding was quarantined, or now reserves the full provider limits.", Details: []string{"binding_id", "reason", "state"}},
	{Type: EventProviderLimitExpiry, Severities: []string{SeverityWarning, SeverityCritical}, Description: "Provider limit evidence expires within seven days, or has expired.", Details: []string{"binding_id", "expires_at", "state"}},
	{Type: EventPolicyDenial, Severities: []string{SeverityWarning}, Description: "A policy refused a request."},
	{Type: EventTrustQuarantined, Severities: []string{SeverityWarning, SeverityCritical}, Description: "A resource was quarantined, or a request to a quarantined agent was refused.", Details: []string{"digest"}},
	{Type: EventToolSchemaDrift, Severities: []string{SeverityWarning}, Description: "A tool's schema differs from the pinned one.", Details: []string{"drift_kind", "tool_name"}},
	{Type: EventApprovalRequired, Severities: []string{SeverityWarning}, Description: "A request waits for a step-up approval.", Details: []string{"canonical_uri", "elevation_id", "policy_id", "principal_id", "rule_id"}},
	{Type: EventApprovalDecided, Severities: []string{SeverityInfo, SeverityWarning}, Description: "A step-up approval was approved, denied or revoked.", Details: []string{"canonical_uri", "decided_by", "elevation_id", "status"}},
}

// Catalog lists what an operator can choose from when configuring a webhook.
type Catalog struct {
	// Events holds the names of EventTypes. Release 2.2 and earlier sent only these.
	Events     []string    `json:"events"`
	EventTypes []EventType `json:"event_types,omitempty"`
	Formats    []string    `json:"formats"`
}

// EventCatalog returns the event types in display order and the formats.
func EventCatalog() Catalog {
	return Catalog{Events: AllEventTypes(), EventTypes: slices.Clone(eventTypes), Formats: []string{FormatGeneric, FormatSlack, FormatPagerDuty}}
}

// AllEventTypes returns the names of the subscribable event types.
func AllEventTypes() []string {
	names := make([]string, len(eventTypes))
	for i, t := range eventTypes {
		names[i] = t.Type
	}
	return names
}

// ValidEventType reports whether a webhook can subscribe to eventType.
func ValidEventType(eventType string) bool {
	return slices.ContainsFunc(eventTypes, func(t EventType) bool { return t.Type == eventType })
}

func severityRank(severity string) int {
	return slices.Index([]string{SeverityInfo, SeverityWarning, SeverityCritical}, severity)
}
