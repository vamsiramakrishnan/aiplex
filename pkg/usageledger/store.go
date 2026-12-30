package usageledger

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"github.com/vamsiramakrishnan/aiplex/pkg/pagination"
	"time"
)

const (
	DefaultLimit = 100
	MaxLimit     = 1000
	// DefaultRetention bounds how long records are kept by the bundled stores.
	DefaultRetention = 90 * 24 * time.Hour
)

// Filter selects records within one tenant. Empty fields match everything.
// Since is inclusive and Until exclusive, both on StartedAt. Visibility, when
// non-empty, restricts results to records whose principal_id or actor_id is
// one of its subjects; it is set by the server, never by a query parameter.
type Filter struct {
	Plane       string
	Provider    string
	ResourceID  string
	Operation   string
	ModelID     string
	ToolName    string
	SkillName   string
	ActorID     string
	PrincipalID string
	ClientID    string
	// AccessPointID and CallerKind select access-point exchanges.
	AccessPointID string
	CallerKind    string
	// ResourceDigest selects records targeting an exact resource digest.
	ResourceDigest string
	// RequestID, ClientRequestID, ParentRequestID and TraceID each select the
	// records that carry exactly that value: AIPlex's own request id (the
	// X-Aiplex-Request-Id of a call), the caller's X-Client-Request-Id, a
	// parent request id for nested skill/agent calls, and the W3C trace id.
	// They find the record of one call; they are exact matches, never prefixes,
	// and the visibility rule applies on top of them.
	RequestID       string
	ClientRequestID string
	ParentRequestID string
	TraceID         string
	// BudgetID selects records that drew from that tenant budget.
	BudgetID string
	Status   string
	Source   string
	// Sources, when non-empty, selects records whose Source matches any entry.
	Sources []string
	// ErrorClass selects records with exactly that error_class.
	ErrorClass string
	// CostBasis selects records by cost.basis: settled, estimated or unknown.
	CostBasis string
	// UsageBound selects records by usage_bound: lower_bound, ambiguous or
	// partial, or UsageBoundNone for records whose counters are final (or
	// unknown). Empty matches everything.
	UsageBound string
	// Batch, when non-nil, selects records that are (true) or are not (false)
	// part of a provider batch job. Nil matches everything.
	Batch *bool
	// Harness selects reported records from one harness. Tags selects records
	// whose tags contain every pair.
	Harness string
	Tags    map[string]string
	// HookDecision selects records by hooks.decision (allow, deny,
	// transform, error, skipped), or HookDecisionNone for records no hook
	// ran on. Empty matches everything.
	HookDecision string
	// PolicyID and PolicyRule select records decided by that access policy or rule.
	PolicyID   string
	PolicyRule string
	// BillingTier, WorkflowLoop, and ActorOrigin select records by FinOps
	// dimensions; filtering by "unknown" also matches empty legacy records.
	BillingTier  string
	WorkflowLoop string
	ActorOrigin  string
	Since        time.Time
	Until        time.Time
	Visibility   []string
}

// Matches applies every filter field, including visibility and the window.
func (f Filter) Matches(r Record) bool {
	for _, c := range [][2]string{
		{f.Plane, r.Plane},
		{f.Provider, r.Provider},
		{f.ResourceID, r.ResourceID},
		{f.Operation, r.Operation},
		{f.ModelID, r.ModelID},
		{f.ToolName, r.ToolName},
		{f.SkillName, r.SkillName},
		{f.ResourceDigest, r.ResourceDigest},
		{f.ActorID, r.ActorID},
		{f.PrincipalID, r.PrincipalID},
		{f.ClientID, r.ClientID},
		{f.AccessPointID, r.AccessPointID},
		{f.CallerKind, r.CallerKind},
		{f.RequestID, r.RequestID},
		{f.ClientRequestID, r.ClientRequestID},
		{f.ParentRequestID, r.ParentRequestID},
		{f.TraceID, r.TraceID},
		{f.Status, r.Status},
		{f.Source, r.Source},
		{f.ErrorClass, r.ErrorClass},
		{f.PolicyID, r.PolicyID},
		{f.PolicyRule, r.PolicyRule},
		{f.BillingTier, r.EffectiveBillingTier()},
		{f.WorkflowLoop, r.EffectiveWorkflowLoop()},
		{f.ActorOrigin, r.EffectiveActorOrigin()},
		{f.Harness, r.Harness},
		{f.CostBasis, r.Cost.Basis},
		{f.BillingTier, r.EffectiveBillingTier()},
		{f.WorkflowLoop, r.EffectiveWorkflowLoop()},
		{f.ActorOrigin, r.EffectiveActorOrigin()},
	} {
		if c[0] != "" && c[0] != c[1] {
			return false
		}
	}
	return f.matchesCollectionsAndTime(r)
}

func (f Filter) matchesCollectionsAndTime(r Record) bool {
	if len(f.Sources) > 0 && !containsString(f.Sources, r.Source) {
		return false
	}
	if f.BudgetID != "" && !containsString(r.BudgetIDs, f.BudgetID) {
		return false
	}
	switch f.UsageBound {
	case "":
	case UsageBoundNone:
		if r.UsageBound != "" {
			return false
		}
	default:
		if r.UsageBound != f.UsageBound {
			return false
		}
	}
	for k, v := range f.Tags {
		if got, ok := r.Tags[k]; !ok || got != v {
			return false
		}
	}
	return f.matchesTimeAndVisibility(r)
}

func (f Filter) matchesTimeAndVisibility(r Record) bool {
	if f.HookDecision != "" && hookDecision(r) != f.HookDecision {
		return false
	}
	if f.Batch != nil && *f.Batch != r.Batch {
		return false
	}
	if !f.Since.IsZero() && r.StartedAt.Before(f.Since) {
		return false
	}
	if !f.Until.IsZero() && !r.StartedAt.Before(f.Until) {
		return false
	}
	if len(f.Visibility) > 0 {
		for _, subject := range f.Visibility {
			if subject != "" && (r.PrincipalID == subject || r.ActorID == subject) {
				return true
			}
		}
		return false
	}
	return true
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

// Query is a filtered page request. Records are ordered newest first by
// (started_at, id); Cursor continues after the last record of a prior page.
type Query struct {
	Filter Filter
	Limit  int
	Cursor string
}

// Page is one page of records. NextCursor is empty on the last page.
type Page = pagination.Page[Record]

// Store persists records. Implementations must scope every operation to the
// tenant argument and must never return another tenant's record.
type Store interface {
	Append(context.Context, Record) error
	Get(ctx context.Context, tenant, id string) (Record, error)
	List(ctx context.Context, tenant string, q Query) (Page, error)
}

// BatchAppender is optionally implemented by a Store that can write several
// records in one transaction.
type BatchAppender interface {
	// AppendBatch has, for each record, the effects of Store.Append. It returns
	// one error per record at the record's index, nil for a stored record. One
	// record's failure does not drop the others; a failure of the transaction
	// itself is returned for every record that was part of it.
	AppendBatch(context.Context, []Record) []error
}

// GroupWriteAdvisor is optionally implemented by a BatchAppender. When
// GroupWrites is false, the Recorder writes each record with Append, so that
// writes run in parallel.
type GroupWriteAdvisor interface {
	GroupWrites() bool
}

// Position is a decoded page cursor.
type Position struct {
	StartedAt time.Time `json:"t"`
	ID        string    `json:"i"`
}

// After reports whether r sorts after the cursor in newest-first order.
func (p Position) After(r Record) bool {
	if r.StartedAt.Equal(p.StartedAt) {
		return r.ID < p.ID
	}
	return r.StartedAt.Before(p.StartedAt)
}

// EncodeCursor returns an opaque cursor for the record.
func EncodeCursor(r Record) string {
	raw, _ := json.Marshal(Position{StartedAt: r.StartedAt.UTC(), ID: r.ID})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeCursor validates an opaque cursor.
func DecodeCursor(cursor string) (Position, error) {
	var p Position
	if len(cursor) > 2048 {
		return p, invalid("cursor is too long")
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || json.Unmarshal(raw, &p) != nil || p.StartedAt.IsZero() || !validText(p.ID, true) {
		return Position{}, invalid("cursor is malformed")
	}
	return p, nil
}

// NormalizeLimit applies the default and maximum page size.
func NormalizeLimit(limit int) (int, error) {
	if limit == 0 {
		return DefaultLimit, nil
	}
	if limit < 1 || limit > MaxLimit {
		return 0, invalid("limit must be between 1 and %d", MaxLimit)
	}
	return limit, nil
}

// Less orders records newest first by (started_at, id).
func Less(a, b Record) bool {
	if a.StartedAt.Equal(b.StartedAt) {
		return a.ID > b.ID
	}
	return a.StartedAt.After(b.StartedAt)
}
