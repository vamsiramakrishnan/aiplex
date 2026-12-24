// Package quotaplex implements provider-independent quota and admission controls.
// Inputs must be bound to authenticated host facts; validation is not authentication.
package quotaplex

import (
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
)

const Version = "v1"

type Vector map[string]int64

type Meter struct {
	ID       string `json:"id"`
	Unit     string `json:"unit"` // tokens, requests, calls, milliseconds, bytes, rows, or money
	Currency string `json:"currency,omitempty"`
	Scale    uint8  `json:"scale,omitempty"`
	Billable bool   `json:"billable"`
}

// UnitPrice expresses Numerator fixed-point money units per Denominator raw units.
// A declared zero price is distinct from a missing price.
type UnitPrice struct {
	MeterID      string `json:"meter_id"`
	MoneyMeterID string `json:"money_meter_id"`
	Numerator    int64  `json:"numerator"`
	Denominator  int64  `json:"denominator"`
}

type Period struct {
	Kind         string        `json:"kind"` // fixed, anchored, calendar, rolling
	Start        time.Time     `json:"start,omitempty"`
	End          time.Time     `json:"end,omitempty"`
	Anchor       time.Time     `json:"anchor,omitempty"`
	Duration     time.Duration `json:"duration,omitempty"`
	Granularity  time.Duration `json:"granularity,omitempty"`
	CalendarUnit string        `json:"calendar_unit,omitempty"` // hour, day, week, month
	TimeZone     string        `json:"time_zone,omitempty"`
}

type Window struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type GroupRef struct {
	Source string `json:"source"`
	ID     string `json:"id"`
}

type Membership struct {
	Ref       contracts.SnapshotRef `json:"ref"`
	TenantID  string                `json:"tenant_id"`
	SubjectID string                `json:"subject_id"`
	Groups    []GroupRef            `json:"groups"`
	IssuedAt  time.Time             `json:"issued_at"`
	ExpiresAt time.Time             `json:"expires_at"`
}

type Subject struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"` // human, agent, application
	Membership Membership `json:"membership"`
}

type Target struct {
	Plane          string `json:"plane"`
	Provider       string `json:"provider"`
	ResourceID     string `json:"resource_id"`
	Operation      string `json:"operation"`
	PoolID         string `json:"pool_id,omitempty"`
	BillingAccount string `json:"billing_account,omitempty"`
	Region         string `json:"region,omitempty"`
	ModelVersion   string `json:"model_version,omitempty"`
	// AccessPointID, CallerKind and ClientID are host-derived facts for a
	// request that entered through an access point. They are empty otherwise.
	// ClientID is a registered client registration; a public OAuth client id
	// is attribution, not a security boundary.
	AccessPointID       string `json:"access_point_id,omitempty"`
	CallerKind          string `json:"caller_kind,omitempty"`
	ClientID            string `json:"client_id,omitempty"`
	ConfigurationDigest string `json:"configuration_digest"`
}

type Match struct {
	Plane          string `json:"plane,omitempty"`
	Provider       string `json:"provider,omitempty"`
	ResourceID     string `json:"resource_id,omitempty"`
	Operation      string `json:"operation,omitempty"`
	PoolID         string `json:"pool_id,omitempty"`
	BillingAccount string `json:"billing_account,omitempty"`
	Region         string `json:"region,omitempty"`
	ModelVersion   string `json:"model_version,omitempty"`
	AccessPointID  string `json:"access_point_id,omitempty"`
	CallerKind     string `json:"caller_kind,omitempty"` // agent, user or client
	ClientID       string `json:"client_id,omitempty"`   // registered client registration id
}

type Eligibility struct {
	SubjectRole string    `json:"subject_role"` // principal or actor
	SubjectID   string    `json:"subject_id,omitempty"`
	Group       *GroupRef `json:"group,omitempty"`
}

type Account struct {
	ID         string        `json:"id"`
	Priority   int           `json:"priority"` // higher wins; ties without selection are denied
	TenantWide bool          `json:"tenant_wide,omitempty"`
	Eligible   []Eligibility `json:"eligible,omitempty"`
}

type Scope struct {
	Kind        string    `json:"kind"` // tenant, account, principal, actor, group, resource, pool
	ID          string    `json:"id,omitempty"`
	Group       *GroupRef `json:"group,omitempty"`
	SubjectRole string    `json:"subject_role,omitempty"`
}

// PopulationAllocation is a host-verified, frozen allocation strategy. It is
// never inferred from one request's group list or a live directory count.
type PopulationAllocation struct {
	Ref        contracts.SnapshotRef `json:"ref"`
	Group      GroupRef              `json:"group"`
	Count      int64                 `json:"count"`
	PerMember  int64                 `json:"per_member"`
	ObservedAt time.Time             `json:"observed_at"`
}

type BudgetRule struct {
	ID         string                `json:"id"`
	Scope      Scope                 `json:"scope"`
	Match      Match                 `json:"match"`
	MeterID    string                `json:"meter_id"`
	Limit      int64                 `json:"limit"`
	Period     Period                `json:"period"`
	Population *PopulationAllocation `json:"population,omitempty"`
}

type RateRule struct {
	ID       string        `json:"id"`
	Scope    Scope         `json:"scope"`
	Match    Match         `json:"match"`
	MeterID  string        `json:"meter_id"`
	Rate     int64         `json:"rate"`
	Interval time.Duration `json:"interval"`
	Burst    int64         `json:"burst"`
	Basis    string        `json:"basis"` // admitted
}

type ConcurrencyRule struct {
	ID    string `json:"id"`
	Scope Scope  `json:"scope"`
	Match Match  `json:"match"`
	Limit int64  `json:"limit"`
}

// ContractDiscount represents an effective-dated percentage discount applied to
// a price book at admission time and pinned on the Plan for settlement.
type ContractDiscount struct {
	ID                 string     `json:"id"`
	PercentBasisPoints int64      `json:"percent_basis_points"`
	EffectiveFrom      time.Time  `json:"effective_from"`
	EffectiveUntil     *time.Time `json:"effective_until,omitempty"`
	Note               string     `json:"note,omitempty"`
}

type PriceBook struct {
	ID        string             `json:"id"`
	Revision  uint64             `json:"revision"`
	Match     Match              `json:"match"`
	Prices    []UnitPrice        `json:"prices"`
	Discounts []ContractDiscount `json:"discounts,omitempty"`
}

// LoanRule explicitly permits lending uncommitted allocation between two
// account-scoped budget rules. Throughput sharing belongs to scheduling.
type LoanRule struct {
	ID             string        `json:"id"`
	LenderRuleID   string        `json:"lender_rule_id"`
	BorrowerRuleID string        `json:"borrower_rule_id"`
	MaxAmount      int64         `json:"max_amount"`
	ProtectedFloor int64         `json:"protected_floor"`
	MaxDuration    time.Duration `json:"max_duration"`
}

type Policy struct {
	Version     string            `json:"version"`
	TenantID    string            `json:"tenant_id"`
	ID          string            `json:"id"`
	Revision    uint64            `json:"revision"`
	EffectiveAt time.Time         `json:"effective_at"`
	ExpiresAt   time.Time         `json:"expires_at,omitempty"`
	Meters      map[string]Meter  `json:"meters"`
	PriceBooks  []PriceBook       `json:"price_books,omitempty"`
	Accounts    []Account         `json:"accounts"`
	Budgets     []BudgetRule      `json:"budgets,omitempty"`
	Rates       []RateRule        `json:"rates,omitempty"`
	Concurrency []ConcurrencyRule `json:"concurrency,omitempty"`
	Sharing     []LoanRule        `json:"sharing,omitempty"`

	// Organization unconditionally adds the cell allocation to the admission transaction.
	Organization *OrganizationPolicy `json:"organization,omitempty"`
}

type PolicyRef struct {
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
	Digest   string `json:"digest"`
}

type Demand struct {
	RequireModelVersion bool                     `json:"require_model_version,omitempty"`
	Version             string                   `json:"version"`
	Context             contracts.RequestContext `json:"context"`
	Principal           Subject                  `json:"principal"`
	Actor               *Subject                 `json:"actor,omitempty"`
	LogicalOperationID  string                   `json:"logical_operation_id"`
	AttemptID           string                   `json:"attempt_id"`
	ParentAttemptIDs    []string                 `json:"parent_attempt_ids,omitempty"`
	PayloadDigest       string                   `json:"payload_digest"`
	Target              Target                   `json:"target"`
	FundingAccountID    string                   `json:"funding_account_id,omitempty"`
	Bounds              Vector                   `json:"bounds"` // trusted maximum raw exposure, excluding computed money
	// TokenBoundGroups maps disjoint token meters to a shared ceiling.
	// Each member's bound is also the maximum sum for its entire group.
	// Only the trusted host may assert these constraints on a versioned target.
	TokenBoundGroups map[string]string `json:"token_bound_groups,omitempty"`
	// Budgets are tenant budgets the host resolved from verified facts (see
	// BudgetDraw). The demand draws from every one of them in the same
	// admission transaction as the policy's own controls.
	Budgets     []BudgetDraw `json:"budgets,omitempty"`
	DiscountID  string       `json:"discount_id,omitempty"`
	DiscountNum int64        `json:"discount_num,omitempty"`
	DiscountDen int64        `json:"discount_den,omitempty"`
}

type BudgetLimit struct {
	Key        string  `json:"key"`
	LineageKey string  `json:"lineage_key"`
	Shape      string  `json:"shape"`
	RuleID     string  `json:"rule_id"`
	MeterID    string  `json:"meter_id"`
	Window     Window  `json:"window"`
	Period     *Period `json:"period,omitempty"`
	Limit      int64   `json:"limit"`
	Demand     int64   `json:"demand"`
	// BudgetID, WindowID, MeterIDs, MeteringBasis, UnknownCost and Thresholds are set for
	// a tenant budget draw (BudgetDraw). MeterIDs are summed; a flagged limit
	// holds and consumes nothing and only counts the request as unknown cost.
	BudgetID      string   `json:"budget_id,omitempty"`
	WindowID      string   `json:"window_id,omitempty"`
	MeterIDs      []string `json:"meter_ids,omitempty"`
	MeteringBasis string   `json:"metering_basis,omitempty"`
	UnknownCost   bool     `json:"unknown_cost,omitempty"`
	Thresholds    []int    `json:"thresholds,omitempty"`
}

func (b BudgetLimit) isRolling() bool {
	return b.Period != nil && b.Period.Kind == "rolling"
}

type RateLimit struct {
	Key        string        `json:"key"`
	LineageKey string        `json:"lineage_key"`
	Shape      string        `json:"shape"`
	RuleID     string        `json:"rule_id"`
	MeterID    string        `json:"meter_id"`
	Rate       int64         `json:"rate"`
	Interval   time.Duration `json:"interval"`
	Burst      int64         `json:"burst"`
	Demand     int64         `json:"demand"`
}

type ConcurrencyLimit struct {
	Key        string `json:"key"`
	LineageKey string `json:"lineage_key"`
	Shape      string `json:"shape"`
	RuleID     string `json:"rule_id"`
	Limit      int64  `json:"limit"`
	Demand     int64  `json:"demand"`
	// OwnerAttemptID identifies the root attempt whose permit this child
	// shares. Its durable reference survives either attempt finishing first.
	// Empty means this attempt acquired its own permit.
	OwnerAttemptID string `json:"owner_attempt_id,omitempty"`
}

type Plan struct {
	Policy            PolicyRef          `json:"policy"`
	PayerID           string             `json:"payer_id"`
	Bounds            Vector             `json:"bounds"`
	Meters            map[string]Meter   `json:"meters"`
	Prices            []UnitPrice        `json:"prices,omitempty"`
	PriceBookID       string             `json:"price_book_id,omitempty"`
	PriceBookRevision uint64             `json:"price_book_revision,omitempty"`
	Discount          *ContractDiscount  `json:"discount,omitempty"`
	Budgets           []BudgetLimit      `json:"budgets,omitempty"`
	Rates             []RateLimit        `json:"rates,omitempty"`
	Concurrency       []ConcurrencyLimit `json:"concurrency,omitempty"`
	DiscountID        string             `json:"discount_id,omitempty"`
	DiscountNum       int64              `json:"discount_num,omitempty"`
	DiscountDen       int64              `json:"discount_den,omitempty"`
}

// BudgetShortfall captures the exact comparison that denied a tenant draw.
// Amounts use the draw's unit and scale. The zero value means no snapshot,
// including on replay of a denial recorded before this field was introduced.
type BudgetShortfall struct {
	WindowID    string `json:"window_id,omitempty"`
	Available   int64  `json:"available"`
	Reservation int64  `json:"reservation"`
	// Held is reserved for other calls: those that run, and those that ended
	// without a final usage report.
	Held int64 `json:"held,omitempty"`
}

type Decision struct {
	TenantID   string        `json:"tenant_id"`
	AttemptID  string        `json:"attempt_id"`
	Allowed    bool          `json:"allowed"`
	State      string        `json:"state"`
	Reason     string        `json:"reason"`
	Policy     PolicyRef     `json:"policy"`
	PayerID    string        `json:"payer_id,omitempty"`
	RetryAfter time.Duration `json:"retry_after,omitempty"`
	Overrun    bool          `json:"overrun,omitempty"`
	// BudgetID names the tenant budget (BudgetDraw) that caused a denial.
	BudgetID  string          `json:"budget_id,omitempty"`
	Shortfall BudgetShortfall `json:"shortfall,omitzero"`
}

type DispatchClaim struct {
	TenantID  string `json:"tenant_id"`
	AttemptID string `json:"attempt_id"`
	Fence     uint64 `json:"fence"`
}

// Settlement must originate from a host-authorized terminal usage producer.
// Successful=false does not erase consumption; client disconnect is not terminal.
type Settlement struct {
	ModelVersion       string        `json:"model_version,omitempty"`
	TenantID           string        `json:"tenant_id"`
	AttemptID          string        `json:"attempt_id"`
	EventID            string        `json:"event_id"`
	Claim              DispatchClaim `json:"claim"`
	Usage              Vector        `json:"usage"`
	ProviderResourceID string        `json:"provider_resource_id,omitempty"`
	// Unpriced settles every money meter at zero instead of pricing the
	// usage: no provider ran (an answer served from the AIPlex response
	// cache), so no provider price applies, while request-count meters and
	// budgets still count the request.
	Unpriced bool `json:"unpriced,omitempty"`
}
