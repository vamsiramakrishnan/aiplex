// Package budgets defines tenant budgets: a tree of spending limits above the
// per-caller quota controls. A budget is a saved tenant resource; it is
// enforced by QuotaPlex (as quotaplex.BudgetDraw values resolved inside the
// admission transaction), never by a limiter of its own.
//
// This package is pure: it validates specifications, checks trees, matches a
// request's verified facts against budget members and converts a budget into
// the integer draw QuotaPlex counts. It reads no clock except where a caller
// passes one, and it performs no I/O.
package budgets

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// Kind is the tenant resource kind of a budget.
const Kind = "budget"

// Bounds.
const (
	MaxDepth             = 4   // levels in a tree, root included
	MaxPerTenant         = 128 // bounds a tenant tree and, with MaxDepth, the draws one request can accumulate
	MaxWindowsPerBudget  = 8
	MaxMembers           = 256
	MaxSurfaceSelectors  = 128
	MaxModelPrefixes     = 128
	MaxModelPrefixLength = 128
	MaxThresholds        = 8
	MaxHours             = 24 * 31
	MaxMinutes           = MaxHours * 60
	MaxPrecedence        = 10000

	// Lengths of the texts shown to people, in characters (Unicode code
	// points), so every script gets the same allowance and the published
	// maxLength counts what the server counts.
	MaxDisplayNameLength    = 128
	MaxRefusalMessageLength = 512
)

// Units of a limit.
const (
	UnitCost     = "cost"
	UnitTokens   = "tokens"
	UnitRequests = "requests"
)

// Window kinds.
const (
	WindowCalendar = "calendar" // hour, day, week or month in a time zone
	WindowTumbling = "tumbling" // consecutive N-hour or N-minute windows from a fixed UTC anchor
	WindowRolling  = "rolling"  // sliding N-hour or N-minute window with sub-bucketed history
)

// Partition modes.
const (
	PartitionShared              = "shared"
	PartitionPerPrincipal        = "per_principal"
	PartitionPerActor            = "per_actor"
	PartitionPerPrincipalModel   = quotaplex.PartitionPerPrincipalModel
	PartitionPerPrincipalProject = quotaplex.PartitionPerPrincipalProject
)

// Counter scopes for partitioned budgets in an override_group.
const (
	CounterScopeBudget        = "budget"
	CounterScopeOverrideGroup = "override_group"
)

// On-unknown-cost behaviours.
const (
	OnUnknownCostDeny         = "deny"
	OnUnknownCostAllowAndFlag = "allow_and_flag"
)

// Metering basis modes for cost budgets.
const (
	MeteringBasisNet   = "net"
	MeteringBasisGross = "gross"
)

var (
	idPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
	amountPattern   = regexp.MustCompile(`^(0|[1-9][0-9]{0,30})(\.[0-9]{1,18})?$`)
	labelPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// WindowSpec defines one named interval and limit within a multi-window budget.
type WindowSpec struct {
	ID     string `json:"id"`
	Limit  Limit  `json:"limit"`
	Window Window `json:"window"`
}

// Budget is the saved specification.
type Budget struct {
	ID          string       `json:"id"`
	DisplayName string       `json:"display_name,omitempty"`
	Parent      string       `json:"parent,omitempty"`
	Limit       Limit        `json:"limit,omitzero"`
	Window      Window       `json:"window,omitzero"`
	Windows     []WindowSpec `json:"windows,omitempty"`
	Members     Members      `json:"members,omitzero"`
	// Partition controls counter isolation. Partitioned budgets cannot be
	// parents of child budgets.
	Partition string `json:"partition,omitempty"`
	// OverrideGroup and Precedence allow a matched partitioned budget with a
	// higher precedence to supersede lower-precedence defaults in the same
	// override_group.
	OverrideGroup string `json:"override_group,omitempty"`
	// CounterScope selects whether counters are isolated per budget ("budget",
	// default) or shared across tiers in the same override_group ("override_group").
	CounterScope string `json:"counter_scope,omitempty"`
	Precedence   int    `json:"precedence,omitempty"`
	// OnUnknownCost applies to cost budgets: deny (default) refuses a request
	// whose cost cannot be computed; allow_and_flag admits it and counts it as
	// unknown cost.
	OnUnknownCost string `json:"on_unknown_cost,omitempty"`
	// MeteringBasis controls whether a cost budget meters net or gross spend.
	MeteringBasis string `json:"metering_basis,omitempty"`
	// IncludeToolCalls makes a cost budget also count managed tool calls
	// (the mcplex plane) at the price the quota policy's price book gives
	// them. Off by default: without it a cost budget counts model calls only,
	// as budgets saved before the field existed do. It is refused on request
	// budgets (they already count every plane) and token budgets (tool calls
	// have no token meters). It is not part of the draw's shape, so turning it
	// on or off keeps the budget's counter.
	IncludeToolCalls bool `json:"include_tool_calls,omitempty"`
	// IncludeAgentCalls makes a cost or tokens budget also count agent-to-agent
	// calls (the a2aplex plane). Refused on requests budgets since request
	// budgets already count every plane.
	IncludeAgentCalls bool `json:"include_agent_calls,omitempty"`
	// IncludeSkillCalls makes a cost or tokens budget also count managed skill
	// calls (the skillsplex plane). Refused on requests budgets since request
	// budgets already count every plane.
	IncludeSkillCalls bool `json:"include_skill_calls,omitempty"`
	// Thresholds are percentages of the limit that are recorded as events when
	// consumption crosses them. Default 50, 80, 100.
	Thresholds []int `json:"thresholds,omitempty"`
	// SelfServiceTopUp controls whether a refusal by this budget, once it is
	// exhausted, advertises the self-service top-up URL, and whether callers
	// can submit self-service top-up requests for it. nil means yes; false
	// suits an emergency block.
	SelfServiceTopUp *bool `json:"self_service_topup,omitempty"`
	// RefusalMessage is the operator's own text for callers, put in front of a
	// refusal by this budget once it is exhausted. Callers who reach the budget
	// only through a child budget read it too: the operator wrote it for the
	// people the budget stops. Its id, name and amounts stay withheld from them.
	RefusalMessage string `json:"refusal_message,omitempty"`
}

// AllowsSelfServiceTopUp reports whether self-service top-up links and
// requests are allowed for this budget.
func (b Budget) AllowsSelfServiceTopUp() bool {
	if b.SelfServiceTopUp != nil {
		return *b.SelfServiceTopUp
	}
	return true
}

// Stored returns the budget as it is saved, without self_service_topup when
// that is true, its default. A release that does not know a field refuses the
// record, and with it every call of the tenant, so a field is saved only while
// it changes something.
func (b Budget) Stored() Budget {
	if b.AllowsSelfServiceTopUp() {
		b.SelfServiceTopUp = nil
	}
	return b
}

// Limit is what the budget caps. Amount is an exact decimal string: an
// integer for tokens and requests, a decimal in Currency for cost.
type Limit struct {
	Unit     string `json:"unit"`
	Currency string `json:"currency,omitempty"`
	Amount   string `json:"amount"`
}

// Window is the budget period.
type Window struct {
	Kind       string `json:"kind"`
	Unit       string `json:"unit,omitempty"`         // calendar: hour, day, week, or month
	TimeZone   string `json:"time_zone,omitempty"`    // calendar: IANA zone
	Hours      int    `json:"hours,omitempty"`        // tumbling/rolling: window length in hours
	Minutes    int    `json:"minutes,omitempty"`      // tumbling/rolling: window length in minutes (mutually exclusive with Hours)
	Anchor     string `json:"anchor,omitempty"`       // tumbling: RFC3339 UTC timestamp ("Z") anchoring consecutive windows
	DayOfMonth int    `json:"day_of_month,omitempty"` // calendar+month: 1..28, defaults to 1
	Weekday    string `json:"weekday,omitempty"`      // calendar+week: monday..sunday, defaults to monday
	ResetHour  *int   `json:"reset_hour,omitempty"`   // calendar+day/week/month: 0..23, defaults to 0
}

// Members select who draws from the budget. A request draws when an identity
// or entry-point selector matches AND optional provider/surface/model filters
// match. Every selector is a verified fact or trusted configuration.
type Members struct {
	// Groups are source-qualified groups from the verified token.
	Groups []quotaplex.GroupRef `json:"groups,omitempty"`
	// Principals are canonical principal ids.
	Principals []string `json:"principals,omitempty"`
	// Agents are agent ids: the verified actor of a delegated token, or a
	// workload principal acting as itself.
	Agents []string `json:"agents,omitempty"`
	// ClientRegistrations are ClientPlex registration ids equal to the
	// verified authorized party.
	ClientRegistrations []string `json:"client_registrations,omitempty"`
	// AccessPoints are access point ids the request entered through.
	AccessPoints []string `json:"access_points,omitempty"`
	// Projects are labels set on an access point by its administrator
	// (access point `project`). A label is never read from a request header,
	// query or body.
	Projects []string `json:"projects,omitempty"`
	// Providers restricts matches to requests targeting one of these providers.
	Providers []string `json:"providers,omitempty"`
	// Surfaces restricts matches to requests targeting one of these configured model-surface IDs.
	Surfaces []string `json:"surfaces,omitempty"`
	// Models restricts matches to requests targeting one of these models.
	Models []string `json:"models,omitempty"`
	// ModelPrefixes restricts matches to models starting with one of these case-sensitive prefixes.
	ModelPrefixes []string `json:"model_prefixes,omitempty"`
}

// SelectorCount counts identity and entry-point selectors, excluding target filters.
func (m Members) SelectorCount() int {
	return len(m.Groups) + len(m.Principals) + len(m.Agents) + len(m.ClientRegistrations) + len(m.AccessPoints) + len(m.Projects)
}

// Empty reports whether no identity/entry-point selector is set.
func (m Members) Empty() bool {
	return m.SelectorCount() == 0
}

// FiltersOnly reports whether target filters have no members to narrow.
func (m Members) FiltersOnly() bool {
	return m.Empty() && len(m.Providers)+len(m.Surfaces)+len(m.Models)+len(m.ModelPrefixes) > 0
}

// FieldError names the specification field a validation error is about.
type FieldError struct {
	Field string
	Err   error
}

func (e *FieldError) Error() string { return e.Err.Error() }
func (e *FieldError) Unwrap() error { return e.Err }

func fieldErr(field, format string, args ...any) error {
	return &FieldError{Field: field, Err: fmt.Errorf(format, args...)}
}

// Decode parses a saved specification strictly (unknown fields refused) and
// checks that its id equals the resource id.
func Decode(id string, raw []byte) (Budget, error) {
	var b Budget
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		return b, fmt.Errorf("invalid budget specification: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return b, fmt.Errorf("invalid budget specification: trailing data")
	}
	if b.ID != id {
		return b, fieldErr("id", "id %q must equal the resource id %q", b.ID, id)
	}
	return b, nil
}

func text(v string, max int) bool {
	if v == "" || len(v) > max || !utf8.ValidString(v) || strings.TrimSpace(v) != v {
		return false
	}
	for _, c := range v {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func uniqueTexts(field string, values []string, pattern *regexp.Regexp, max int) error {
	if len(values) > MaxMembers {
		return fieldErr(field, "%s is bounded to %d entries", field, MaxMembers)
	}
	seen := map[string]bool{}
	for i, v := range values {
		ok := text(v, max)
		if pattern != nil {
			ok = pattern.MatchString(v)
		}
		if !ok || seen[v] {
			return fieldErr(fmt.Sprintf("%s/%d", field, i), "%s entries must be unique bounded identifiers", field)
		}
		seen[v] = true
	}
	return nil
}

func validateLimit(fieldPrefix string, l Limit) error {
	switch l.Unit {
	case UnitCost:
		if !currencyPattern.MatchString(l.Currency) {
			return fieldErr(fieldPrefix+"/currency", "a cost limit needs a three-letter upper-case currency")
		}
	case UnitTokens, UnitRequests:
		if l.Currency != "" {
			return fieldErr(fieldPrefix+"/currency", "currency applies only to cost limits")
		}
	default:
		return fieldErr(fieldPrefix+"/unit", "limit.unit must be cost, tokens or requests")
	}
	if !amountPattern.MatchString(l.Amount) {
		return fieldErr(fieldPrefix+"/amount", "limit.amount must be an exact non-negative decimal string such as \"250.00\"")
	}
	if l.Unit != UnitCost && strings.Contains(l.Amount, ".") {
		return fieldErr(fieldPrefix+"/amount", "a %s limit must be a whole number", l.Unit)
	}
	return nil
}

// EffectiveWindows returns all configured windows uniformly. For a single-window
// budget it returns a one-element slice containing the top-level Limit and Window.
func (b Budget) EffectiveWindows() []WindowSpec {
	if len(b.Windows) > 0 {
		out := make([]WindowSpec, len(b.Windows))
		copy(out, b.Windows)
		return out
	}
	return []WindowSpec{{Limit: b.Limit, Window: b.Window}}
}

// PrimaryUnit returns the unit shared across all windows of the budget.
func (b Budget) PrimaryUnit() string {
	if len(b.Windows) > 0 {
		return b.Windows[0].Limit.Unit
	}
	return b.Limit.Unit
}

// PrimaryCurrency returns the currency shared across all windows of the budget.
func (b Budget) PrimaryCurrency() string {
	if len(b.Windows) > 0 {
		return b.Windows[0].Limit.Currency
	}
	return b.Limit.Currency
}

// EffectiveUnit returns the budget's unit regardless of single/multi-window form.
func (b Budget) EffectiveUnit() string { return b.PrimaryUnit() }

// EffectiveCurrency returns the budget's currency regardless of single/multi-window form.
func (b Budget) EffectiveCurrency() string { return b.PrimaryCurrency() }

// ValidProject checks access point labels before they become budget dimensions.
func ValidProject(project string) bool { return labelPattern.MatchString(project) }

// ScopeKey derives the counter identity after membership selection. Unresolved
// dimensions must never fall back to the shared counter.
func (b Budget) ScopeKey(facts Facts) (string, error) {
	switch b.EffectivePartition() {
	case PartitionShared:
		return "", nil
	case PartitionPerPrincipal:
		if facts.PrincipalID == "" {
			return "", fmt.Errorf("budget %q is partitioned per_principal and requires a principal identity", b.ID)
		}
		if strings.HasPrefix(facts.PrincipalID, "principal:") {
			return facts.PrincipalID, nil
		}
		return "principal:" + facts.PrincipalID, nil
	case PartitionPerActor:
		if len(facts.AgentIDs) == 0 || facts.AgentIDs[0] == "" {
			return "", fmt.Errorf("budget %q is partitioned per_actor and requires an agent caller or delegated actor", b.ID)
		}
		if strings.HasPrefix(facts.AgentIDs[0], "actor:") {
			return facts.AgentIDs[0], nil
		}
		return "actor:" + facts.AgentIDs[0], nil
	case PartitionPerPrincipalModel:
		key, err := quotaplex.CompoundBudgetScopeKey(b.Partition, facts.PrincipalID, facts.ModelProvider, facts.CanonicalModel)
		if err != nil {
			return "", fmt.Errorf("budget %q requires a verified principal and canonical provider model: %w", b.ID, err)
		}
		return key, nil
	case PartitionPerPrincipalProject:
		if !ValidProject(facts.Project) {
			return "", fmt.Errorf("budget %q requires a configured access point project", b.ID)
		}
		key, err := quotaplex.CompoundBudgetScopeKey(b.Partition, facts.PrincipalID, facts.Project)
		if err != nil {
			return "", fmt.Errorf("budget %q requires a verified principal and a configured access point project: %w", b.ID, err)
		}
		return key, nil
	default:
		return "", fmt.Errorf("budget %q has unsupported partition %q", b.ID, b.Partition)
	}
}

// EffectivePartition returns the normalized partition mode (default "shared").
func (b Budget) EffectivePartition() string {
	if b.Partition == "" {
		return PartitionShared
	}
	return b.Partition
}

// IsPartitioned reports whether the budget uses partition-specific counters.
func (b Budget) IsPartitioned() bool {
	return b.Partition == PartitionPerPrincipal || b.Partition == PartitionPerActor || b.IsCompoundPartition()
}

// IsCompoundPartition reports whether the counter also depends on the route.
func (b Budget) IsCompoundPartition() bool {
	return b.Partition == PartitionPerPrincipalModel || b.Partition == PartitionPerPrincipalProject
}

// EffectiveCounterScope returns the normalized counter scope ("budget" or "override_group").
func (b Budget) EffectiveCounterScope() string {
	if b.CounterScope == CounterScopeOverrideGroup {
		return CounterScopeOverrideGroup
	}
	return CounterScopeBudget
}

// ValidateMemberSelection checks a proposed write. A partitioned budget cannot
// have children, so filters alone can never draw. Keep this out of Validate:
// a previously saved inert budget must not prevent the whole tree from loading.
func (b Budget) ValidateMemberSelection() error {
	if b.IsPartitioned() && b.Members.FiltersOnly() {
		return fieldErr("members", "partitioned budget matches no requests: provider, surface and model filters only narrow membership. Add a group, principal, agent, client registration, access point or project")
	}
	return nil
}

// ValidateText checks the texts of a proposed write that people read. Keep it
// out of Validate for the same reason: no text changes what a budget enforces,
// so one saved under other limits must not stop the tenant's budgets.
func (b Budget) ValidateText() error {
	for _, t := range []struct {
		field, value string
		max          int
	}{
		{"display_name", b.DisplayName, MaxDisplayNameLength},
		{"refusal_message", b.RefusalMessage, MaxRefusalMessageLength},
	} {
		if !utf8.ValidString(t.value) || utf8.RuneCountInString(t.value) > t.max ||
			strings.TrimSpace(t.value) != t.value || strings.ContainsFunc(t.value, breaksLine) {
			return fieldErr(t.field, "%s must be at most %d characters on one line, without control characters or surrounding space", t.field, t.max)
		}
	}
	return nil
}

func breaksLine(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Zl, unicode.Zp) }

// ValidID reports whether id is a canonical budget identifier.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// Validate checks one specification on its own.
func (b Budget) Validate() error {
	if !ValidID(b.ID) {
		return fieldErr("id", "id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
	}
	if b.Parent != "" && (!idPattern.MatchString(b.Parent) || b.Parent == b.ID) {
		return fieldErr("parent", "parent must be another budget id")
	}
	if err := validateBudgetWindows(b); err != nil {
		return err
	}
	if err := validateBudgetPartitioning(b); err != nil {
		return err
	}
	if err := validateMembers(b.Members); err != nil {
		return err
	}
	return validateBudgetPlaneAndThresholds(b)
}

func validateBudgetWindows(b Budget) error {
	hasTopLevel := b.Limit != (Limit{}) || !windowIsZero(b.Window)
	if len(b.Windows) == 0 {
		if err := validateLimit("limit", b.Limit); err != nil {
			return err
		}
		_, err := windowToPeriod(b.Window, "window", true)
		return err
	}
	if hasTopLevel {
		return fieldErr("windows", "windows cannot be combined with top-level limit or window")
	}
	if len(b.Windows) > MaxWindowsPerBudget {
		return fieldErr("windows", "at most %d windows per budget", MaxWindowsPerBudget)
	}
	seenWinIDs := map[string]bool{}
	baseUnit := b.Windows[0].Limit.Unit
	baseCurrency := b.Windows[0].Limit.Currency
	for i, ws := range b.Windows {
		if !idPattern.MatchString(ws.ID) || seenWinIDs[ws.ID] {
			return fieldErr(fmt.Sprintf("windows/%d/id", i), "window id must be unique and match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
		}
		seenWinIDs[ws.ID] = true
		if err := validateLimit(fmt.Sprintf("windows/%d/limit", i), ws.Limit); err != nil {
			return err
		}
		if ws.Limit.Unit != baseUnit || ws.Limit.Currency != baseCurrency {
			return fieldErr(fmt.Sprintf("windows/%d/limit", i), "all windows on one budget must share the same unit and currency")
		}
		if _, err := windowToPeriod(ws.Window, fmt.Sprintf("windows/%d/window", i), true); err != nil {
			return err
		}
	}
	return nil
}

func validateBudgetPartitioning(b Budget) error {
	switch b.Partition {
	case "", PartitionShared, PartitionPerPrincipal, PartitionPerActor, PartitionPerPrincipalProject:
	case PartitionPerPrincipalModel:
		if b.IncludeToolCalls || b.IncludeAgentCalls || b.IncludeSkillCalls {
			return fieldErr("partition", "per_principal_model applies only to model calls")
		}
	default:
		return fieldErr("partition", "partition must be shared, per_principal, per_actor, per_principal_model or per_principal_project")
	}
	if !b.IsPartitioned() {
		if b.OverrideGroup != "" {
			return fieldErr("override_group", "override_group requires a partitioned budget")
		}
		if b.Precedence != 0 {
			return fieldErr("precedence", "precedence requires a partitioned budget")
		}
	} else {
		if b.OverrideGroup != "" && !idPattern.MatchString(b.OverrideGroup) {
			return fieldErr("override_group", "override_group must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
		}
		if b.Precedence < 0 || b.Precedence > MaxPrecedence {
			return fieldErr("precedence", "precedence must be between 0 and %d", MaxPrecedence)
		}
	}
	switch b.CounterScope {
	case "", CounterScopeBudget:
		return nil
	case CounterScopeOverrideGroup:
		if !b.IsPartitioned() || b.OverrideGroup == "" {
			return fieldErr("counter_scope", "counter_scope %q requires a partitioned budget and a non-empty override_group", CounterScopeOverrideGroup)
		}
		return nil
	default:
		return fieldErr("counter_scope", "counter_scope must be budget or override_group")
	}
}

func validateMembers(m Members) error {
	if len(m.Groups) > MaxMembers {
		return fieldErr("members/groups", "members.groups is bounded to %d entries", MaxMembers)
	}
	seenGroup := map[quotaplex.GroupRef]bool{}
	for i, g := range m.Groups {
		if !text(g.Source, 1024) || !text(g.ID, 1024) || seenGroup[g] {
			return fieldErr(fmt.Sprintf("members/groups/%d", i), "members.groups entries must be unique source-qualified groups")
		}
		seenGroup[g] = true
	}
	for _, f := range []struct {
		name string
		v    []string
		re   *regexp.Regexp
		max  int
	}{
		{"members/principals", m.Principals, nil, 1024},
		{"members/agents", m.Agents, nil, 1024},
		{"members/client_registrations", m.ClientRegistrations, nil, 256},
		{"members/access_points", m.AccessPoints, idPattern, 128},
		{"members/projects", m.Projects, labelPattern, 128},
		{"members/providers", m.Providers, nil, 128},
		{"members/models", m.Models, nil, 256},
	} {
		if err := uniqueTexts(f.name, f.v, f.re, f.max); err != nil {
			return err
		}
	}
	if err := validateSurfaceSelectors(m.Surfaces); err != nil {
		return err
	}
	return validateModelPrefixes(m.ModelPrefixes)
}

func validateSurfaceSelectors(surfaces []string) error {
	if len(surfaces) > MaxSurfaceSelectors {
		return fieldErr("members/surfaces", "members.surfaces is bounded to %d entries", MaxSurfaceSelectors)
	}
	seen := make(map[string]bool, len(surfaces))
	for i, s := range surfaces {
		if !idPattern.MatchString(s) || seen[s] {
			return fieldErr(fmt.Sprintf("members/surfaces/%d", i), "members.surfaces entries must be unique bounded identifiers")
		}
		seen[s] = true
	}
	return nil
}

func validateModelPrefixes(prefixes []string) error {
	if len(prefixes) > MaxModelPrefixes {
		return fieldErr("members/model_prefixes", "members.model_prefixes is bounded to %d entries", MaxModelPrefixes)
	}
	seen := make(map[string]bool, len(prefixes))
	for i, p := range prefixes {
		if !validModelPrefix(p) || seen[p] {
			return fieldErr(fmt.Sprintf("members/model_prefixes/%d", i), "members.model_prefixes entries must be unique bounded printable ASCII prefixes without wildcard or regex metacharacters")
		}
		seen[p] = true
	}
	return nil
}

func validModelPrefix(p string) bool {
	if len(p) == 0 || len(p) > MaxModelPrefixLength {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c < 0x21 || c > 0x7e {
			return false
		}
		switch c {
		case '*', '?', '[', ']', '(', ')', '{', '}', '^', '$', '\\', '|', '+':
			return false
		}
	}
	return true
}

func (b Budget) hasCostUnit() bool {
	if b.Limit.Unit == UnitCost {
		return true
	}
	for _, ws := range b.Windows {
		if ws.Limit.Unit == UnitCost {
			return true
		}
	}
	return false
}

func validateBudgetPlaneAndThresholds(b Budget) error {
	unit := b.EffectiveUnit()
	switch b.OnUnknownCost {
	case "":
	case OnUnknownCostDeny, OnUnknownCostAllowAndFlag:
		if unit != UnitCost {
			return fieldErr("on_unknown_cost", "on_unknown_cost applies only to cost limits")
		}
	default:
		return fieldErr("on_unknown_cost", "on_unknown_cost must be deny or allow_and_flag")
	}
	switch b.MeteringBasis {
	case "":
	case MeteringBasisNet, MeteringBasisGross:
		if !b.hasCostUnit() {
			return fieldErr("metering_basis", "metering_basis applies only to cost limits")
		}
	default:
		return fieldErr("metering_basis", "metering_basis must be net or gross")
	}
	if b.IncludeToolCalls {
		switch unit {
		case UnitRequests:
			return fieldErr("include_tool_calls", "include_tool_calls applies only to cost limits: a requests budget already counts tool calls, as it counts every plane")
		case UnitTokens:
			return fieldErr("include_tool_calls", "include_tool_calls applies only to cost limits: tool calls have no token meters, so a tokens budget cannot count them")
		}
	}
	if b.IncludeAgentCalls && unit == UnitRequests {
		return fieldErr("include_agent_calls", "include_agent_calls applies only to cost and tokens limits: a requests budget already counts agent calls, as it counts every plane")
	}
	if b.IncludeSkillCalls && unit == UnitRequests {
		return fieldErr("include_skill_calls", "include_skill_calls applies only to cost and tokens limits: a requests budget already counts skill calls, as it counts every plane")
	}
	if len(b.Thresholds) > MaxThresholds {
		return fieldErr("thresholds", "at most %d thresholds", MaxThresholds)
	}
	seen := map[int]bool{}
	for i, t := range b.Thresholds {
		if t < 1 || t > 100 || seen[t] {
			return fieldErr(fmt.Sprintf("thresholds/%d", i), "thresholds are unique percentages from 1 to 100")
		}
		seen[t] = true
	}
	return nil
}

func windowIsZero(w Window) bool {
	return w.Kind == "" && w.Unit == "" && w.TimeZone == "" && w.Hours == 0 && w.Minutes == 0 && w.Anchor == "" && w.DayOfMonth == 0 && w.Weekday == "" && w.ResetHour == nil
}

// EffectiveThresholds returns the configured thresholds or the default set.
func (b Budget) EffectiveThresholds() []int {
	if len(b.Thresholds) == 0 {
		return []int{50, 80, 100}
	}
	out := append([]int(nil), b.Thresholds...)
	sort.Ints(out)
	return out
}

// EffectiveOnUnknownCost returns the behaviour for a cost budget.
func (b Budget) EffectiveOnUnknownCost() string {
	if b.EffectiveUnit() != UnitCost {
		return ""
	}
	if b.OnUnknownCost == "" {
		return OnUnknownCostDeny
	}
	return b.OnUnknownCost
}

// Name is the display name or, without one, the id.
func (b Budget) Name() string {
	if b.DisplayName != "" {
		return b.DisplayName
	}
	return b.ID
}

var anchorDay = [3]int{2024, 1, 1} // a Monday and the first of a month

var weekdayByName = map[string]time.Weekday{
	"sunday":    time.Sunday,
	"monday":    time.Monday,
	"tuesday":   time.Tuesday,
	"wednesday": time.Wednesday,
	"thursday":  time.Thursday,
	"friday":    time.Friday,
	"saturday":  time.Saturday,
}

var (
	budgetLocationCache sync.Map
	budgetLocationCount atomic.Int64
)

func loadBudgetLocation(zone string) (*time.Location, error) {
	if cached, ok := budgetLocationCache.Load(zone); ok {
		return cached.(*time.Location), nil
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, err
	}
	if budgetLocationCount.Load() < 1024 {
		if _, loaded := budgetLocationCache.LoadOrStore(zone, loc); !loaded {
			budgetLocationCount.Add(1)
		}
	}
	return loc, nil
}

// ResolveWindow resolves a Window specification into concrete half-open [Start, End)
// UTC boundaries containing at.
func ResolveWindow(w Window, at time.Time) (quotaplex.Window, error) {
	p, err := windowToPeriod(w, "window", false)
	if err != nil {
		return quotaplex.Window{}, err
	}
	return p.Resolve(at)
}

func windowToPeriod(w Window, prefix string, checkDST bool) (quotaplex.Period, error) {
	switch w.Kind {
	case WindowCalendar:
		return calendarWindowToPeriod(w, prefix, checkDST)
	case WindowTumbling, WindowRolling:
		return tumblingOrRollingToPeriod(w, prefix)
	default:
		return quotaplex.Period{}, fieldErr(prefix+"/kind", "window.kind must be calendar, tumbling or rolling")
	}
}

func calendarWindowToPeriod(w Window, prefix string, checkDST bool) (quotaplex.Period, error) {
	if w.Anchor != "" {
		return quotaplex.Period{}, fieldErr(prefix+"/anchor", "anchor applies only to tumbling windows")
	}
	if w.Hours != 0 {
		return quotaplex.Period{}, fieldErr(prefix+"/hours", "hours applies only to tumbling or rolling windows")
	}
	if w.Minutes != 0 {
		return quotaplex.Period{}, fieldErr(prefix+"/minutes", "minutes applies only to tumbling or rolling windows")
	}
	switch w.Unit {
	case "hour", "day", "week", "month":
	default:
		return quotaplex.Period{}, fieldErr(prefix+"/unit", "a calendar window unit is hour, day, week or month")
	}
	if w.TimeZone == "" || w.TimeZone == "Local" {
		return quotaplex.Period{}, fieldErr(prefix+"/time_zone", "a calendar window needs an explicit IANA time_zone")
	}
	loc, err := loadBudgetLocation(w.TimeZone)
	if err != nil {
		return quotaplex.Period{}, fieldErr(prefix+"/time_zone", "unknown time zone %q", w.TimeZone)
	}
	resetHour, day, err := calendarScheduleFields(w, prefix)
	if err != nil {
		return quotaplex.Period{}, err
	}
	anchor := time.Date(anchorDay[0], time.Month(anchorDay[1]), day, resetHour, 0, 0, 0, loc)
	p := quotaplex.Period{Kind: "calendar", Anchor: anchor.UTC(), CalendarUnit: w.Unit, TimeZone: w.TimeZone}
	if err := p.Validate(); err != nil {
		return quotaplex.Period{}, fieldErr(prefix, "calendar window is not usable in %s: %v", w.TimeZone, err)
	}
	if checkDST {
		if err := validateCalendarDSTTransitions(p, w.Unit, day, resetHour, loc); err != nil {
			if w.Unit == "hour" {
				return quotaplex.Period{}, fieldErr(prefix+"/time_zone", "hourly calendar window hits a DST transition in %s (use UTC, a non-DST time_zone, or a tumbling/rolling 1h window): %v", w.TimeZone, err)
			}
			return quotaplex.Period{}, fieldErr(prefix+"/reset_hour", "calendar window with reset_hour %d hits a DST transition in %s: %v", resetHour, w.TimeZone, err)
		}
	}
	return p, nil
}

func calendarScheduleFields(w Window, prefix string) (resetHour int, day int, err error) {
	day = anchorDay[2]
	if w.ResetHour != nil {
		if w.Unit == "hour" {
			return 0, 0, fieldErr(prefix+"/reset_hour", "reset_hour does not apply to hourly calendar windows")
		}
		if *w.ResetHour < 0 || *w.ResetHour > 23 {
			return 0, 0, fieldErr(prefix+"/reset_hour", "reset_hour must be 0 to 23")
		}
		resetHour = *w.ResetHour
	}
	if w.DayOfMonth != 0 {
		if w.Unit != "month" {
			return 0, 0, fieldErr(prefix+"/day_of_month", "day_of_month applies only to monthly calendar windows")
		}
		if w.DayOfMonth < 1 || w.DayOfMonth > 28 {
			return 0, 0, fieldErr(prefix+"/day_of_month", "day_of_month must be 1 to 28")
		}
		day = w.DayOfMonth
	}
	if w.Weekday != "" {
		if w.Unit != "week" {
			return 0, 0, fieldErr(prefix+"/weekday", "weekday applies only to weekly calendar windows")
		}
		wd, ok := weekdayByName[w.Weekday]
		if !ok {
			return 0, 0, fieldErr(prefix+"/weekday", "weekday must be monday..sunday")
		}
		day += (int(wd) - int(time.Monday) + 7) % 7
	}
	return resetHour, day, nil
}

func tumblingOrRollingToPeriod(w Window, prefix string) (quotaplex.Period, error) {
	if w.Kind == WindowRolling && w.Anchor != "" {
		return quotaplex.Period{}, fieldErr(prefix+"/anchor", "anchor applies only to tumbling windows")
	}
	if w.Unit != "" || w.TimeZone != "" || w.DayOfMonth != 0 || w.Weekday != "" || w.ResetHour != nil {
		return quotaplex.Period{}, fieldErr(prefix, "a %s window has only hours or minutes", w.Kind)
	}
	if w.Hours != 0 && w.Minutes != 0 {
		return quotaplex.Period{}, fieldErr(prefix, "hours and minutes are mutually exclusive")
	}
	var dur time.Duration
	switch {
	case w.Hours != 0:
		if w.Hours < 1 || w.Hours > MaxHours {
			return quotaplex.Period{}, fieldErr(prefix+"/hours", "hours must be 1 to %d", MaxHours)
		}
		dur = time.Duration(w.Hours) * time.Hour
	case w.Minutes != 0:
		if w.Minutes < 1 || w.Minutes > MaxMinutes {
			return quotaplex.Period{}, fieldErr(prefix+"/minutes", "minutes must be 1 to %d", MaxMinutes)
		}
		dur = time.Duration(w.Minutes) * time.Minute
	default:
		return quotaplex.Period{}, fieldErr(prefix+"/hours", "hours or minutes must be positive")
	}
	if w.Kind == WindowRolling {
		p := quotaplex.Period{Kind: "rolling", Duration: dur}
		if err := p.Validate(); err != nil {
			return quotaplex.Period{}, fieldErr(prefix, "rolling window invalid: %v", err)
		}
		return p, nil
	}
	anchor := time.Date(anchorDay[0], time.Month(anchorDay[1]), anchorDay[2], 0, 0, 0, 0, time.UTC)
	if w.Anchor != "" {
		parsed, err := parseTumblingAnchor(w.Anchor)
		if err != nil {
			return quotaplex.Period{}, fieldErr(prefix+"/anchor", "%v", err)
		}
		anchor = parsed
	}
	p := quotaplex.Period{Kind: "anchored", Anchor: anchor, Duration: dur}
	if err := p.Validate(); err != nil {
		return quotaplex.Period{}, fieldErr(prefix+"/anchor", "tumbling window anchor invalid: %v", err)
	}
	return p, nil
}

func parseTumblingAnchor(raw string) (time.Time, error) {
	if raw == "" || len(raw) > 64 {
		return time.Time{}, fmt.Errorf("tumbling window anchor must be a non-empty RFC3339 UTC timestamp up to 64 bytes")
	}
	if strings.TrimSpace(raw) != raw {
		return time.Time{}, fmt.Errorf("tumbling window anchor must not contain leading or trailing whitespace")
	}
	if !strings.HasSuffix(raw, "Z") {
		return time.Time{}, fmt.Errorf("tumbling window anchor must be a UTC RFC3339 timestamp ending in Z")
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("tumbling window anchor must be a valid RFC3339 UTC timestamp: %w", err)
	}
	if parsed.Year() < 1 || parsed.Year() > 9999 {
		return time.Time{}, fmt.Errorf("tumbling window anchor year must be between 0001 and 9999")
	}
	return parsed.UTC(), nil
}

type dstCacheKey struct {
	unit      string
	day       int
	resetHour int
	zone      string
}

var (
	dstTransitionCache sync.Map
	dstTransitionCount atomic.Int64
)

func validateCalendarDSTTransitions(p quotaplex.Period, unit string, day, resetHour int, loc *time.Location) error {
	if loc == nil || loc.String() == "UTC" {
		return nil
	}
	key := dstCacheKey{unit: unit, day: day, resetHour: resetHour, zone: loc.String()}
	if cached, ok := dstTransitionCache.Load(key); ok {
		if cached == nil {
			return nil
		}
		return cached.(error)
	}
	err := computeCalendarDSTTransitions(p, unit, day, resetHour, loc)
	if dstTransitionCount.Load() < 1024 {
		var val any = err
		if _, loaded := dstTransitionCache.LoadOrStore(key, val); !loaded {
			dstTransitionCount.Add(1)
		}
	}
	return err
}

func computeCalendarDSTTransitions(p quotaplex.Period, unit string, day, resetHour int, loc *time.Location) error {
	for refYear := 2024; refYear <= 2027; refYear++ {
		switch unit {
		case "hour":
			base := time.Date(refYear, time.January, 1, 0, 30, 0, 0, time.UTC)
			_, prevOff := base.In(loc).Zone()
			for cur := base.Add(6 * time.Hour); cur.Year() == refYear; cur = cur.Add(6 * time.Hour) {
				_, off := cur.In(loc).Zone()
				if off != prevOff {
					for step := cur.Add(-6 * time.Hour); !step.After(cur.Add(6 * time.Hour)); step = step.Add(time.Hour) {
						if _, err := p.Resolve(step); err != nil {
							return err
						}
					}
					prevOff = off
				}
			}
		case "month":
			for month := time.January; month <= time.December; month++ {
				probe := time.Date(refYear, month, day, resetHour, 0, 0, 0, loc)
				if probe.In(loc).Hour() != resetHour || probe.In(loc).Day() != day {
					return fmt.Errorf("nonexistent local reset time on %04d-%02d-%02d", refYear, month, day)
				}
				if _, err := p.Resolve(probe); err != nil {
					return err
				}
			}
		case "week":
			start := time.Date(refYear, time.January, 1, 12, 0, 0, 0, time.UTC)
			targetWD := time.Date(anchorDay[0], time.Month(anchorDay[1]), day, 12, 0, 0, 0, time.UTC).Weekday()
			for start.Weekday() != targetWD {
				start = start.AddDate(0, 0, 1)
			}
			for i := 0; i < 53; i++ {
				d := start.AddDate(0, 0, i*7)
				if d.Year() != refYear {
					break
				}
				probe := time.Date(d.Year(), d.Month(), d.Day(), resetHour, 0, 0, 0, loc)
				if probe.In(loc).Hour() != resetHour || probe.In(loc).Day() != d.Day() {
					return fmt.Errorf("nonexistent local reset time on %s", d.Format("2006-01-02"))
				}
				if _, err := p.Resolve(probe); err != nil {
					return err
				}
			}
		case "day":
			for d := time.Date(refYear, time.January, 1, 12, 0, 0, 0, time.UTC); d.Year() == refYear; d = d.AddDate(0, 0, 1) {
				probe := time.Date(d.Year(), d.Month(), d.Day(), resetHour, 0, 0, 0, loc)
				if probe.In(loc).Hour() != resetHour || probe.In(loc).Day() != d.Day() {
					return fmt.Errorf("nonexistent local reset time on %s", d.Format("2006-01-02"))
				}
				if _, err := p.Resolve(probe); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Period converts the top-level window to the QuotaPlex period.
func (b Budget) Period() (quotaplex.Period, error) {
	if len(b.Windows) > 0 {
		return windowToPeriod(b.Windows[0].Window, "windows/0/window", false)
	}
	return windowToPeriod(b.Window, "window", false)
}

// ParseAmount converts the exact decimal amount into integer minor units at
// the given scale (cost) or a whole count (scale 0). It refuses an amount with
// more fractional digits than the scale and anything above the int64 range.
func ParseAmount(amount string, scale uint8) (int64, error) {
	if !amountPattern.MatchString(amount) {
		return 0, fmt.Errorf("amount %q is not an exact decimal", amount)
	}
	whole, frac, _ := strings.Cut(amount, ".")
	if len(frac) > int(scale) {
		return 0, fmt.Errorf("amount %q has more decimal places than the meter's scale of %d", amount, scale)
	}
	frac += strings.Repeat("0", int(scale)-len(frac))
	n, ok := new(big.Int).SetString(whole+frac, 10)
	if !ok || !n.IsInt64() {
		return 0, fmt.Errorf("amount %q is too large", amount)
	}
	return n.Int64(), nil
}

// FormatAmount renders integer minor units as an exact decimal string.
func FormatAmount(v int64, scale uint8) string {
	neg := v < 0
	n := new(big.Int).SetInt64(v)
	n.Abs(n)
	s := n.String()
	if scale > 0 {
		if len(s) <= int(scale) {
			s = strings.Repeat("0", int(scale)-len(s)+1) + s
		}
		s = s[:len(s)-int(scale)] + "." + s[len(s)-int(scale):]
	}
	if neg {
		s = "-" + s
	}
	return s
}

func (b Budget) windowDraw(ws WindowSpec, idx int, scale uint8, scopeKey string, multi bool) (quotaplex.BudgetDraw, error) {
	switch b.CounterScope {
	case "", CounterScopeBudget:
	case CounterScopeOverrideGroup:
		if !b.IsPartitioned() || b.OverrideGroup == "" {
			return quotaplex.BudgetDraw{}, fieldErr("counter_scope", "counter_scope %q requires a partitioned budget and a non-empty override_group", CounterScopeOverrideGroup)
		}
	default:
		return quotaplex.BudgetDraw{}, fieldErr("counter_scope", "counter_scope must be budget or override_group")
	}
	prefix := "window"
	limitPrefix := "limit/amount"
	if multi {
		prefix = fmt.Sprintf("windows/%d/window", idx)
		limitPrefix = fmt.Sprintf("windows/%d/limit/amount", idx)
	}
	period, err := windowToPeriod(ws.Window, prefix, false)
	if err != nil {
		return quotaplex.BudgetDraw{}, err
	}
	partition := ""
	if p := b.EffectivePartition(); p != PartitionShared {
		partition = p
	}
	d := quotaplex.BudgetDraw{
		ID:            b.ID,
		ScopeKey:      scopeKey,
		Partition:     partition,
		Unit:          ws.Limit.Unit,
		Period:        period,
		MeteringBasis: b.MeteringBasis,
		Thresholds:    b.EffectiveThresholds(),
	}
	if b.CounterScope == CounterScopeOverrideGroup {
		d.CounterID = "override-group:" + b.OverrideGroup
	}
	if multi {
		d.WindowID = ws.ID
	}
	switch ws.Limit.Unit {
	case UnitCost:
		d.Currency, d.Scale, d.OnUnknownCost = ws.Limit.Currency, scale, b.EffectiveOnUnknownCost()
		d.Limit, err = ParseAmount(ws.Limit.Amount, scale)
	default:
		d.Limit, err = ParseAmount(ws.Limit.Amount, 0)
	}
	if err != nil {
		return quotaplex.BudgetDraw{}, fieldErr(limitPrefix, "%v", err)
	}
	return d, nil
}

// Draw converts a single-window shared budget to the integer draw QuotaPlex
// counts. scale is the scale of the policy's money meter for a cost budget
// (ignored otherwise).
func (b Budget) Draw(scale uint8) (quotaplex.BudgetDraw, error) {
	if len(b.Windows) > 0 {
		return quotaplex.BudgetDraw{}, fieldErr("windows", "multi-window budget requires Draws()")
	}
	return b.windowDraw(WindowSpec{Limit: b.Limit, Window: b.Window}, 0, scale, "", false)
}

// Draws converts every configured window of the budget to QuotaPlex BudgetDraw
// values. When the budget is partitioned, scopeKey identifies the partition
// counter (and is required). For shared budgets, scopeKey is ignored unless
// explicitly passed.
func (b Budget) Draws(scale uint8, scopeKey string) ([]quotaplex.BudgetDraw, error) {
	if b.IsPartitioned() {
		if !text(scopeKey, 1024) {
			return nil, fieldErr("partition", "partitioned budget %q requires a non-empty scopeKey", b.ID)
		}
		if b.IsCompoundPartition() {
			if _, err := quotaplex.ParseCompoundBudgetScopeKey(b.Partition, scopeKey); err != nil {
				return nil, fieldErr("partition", "%v", err)
			}
		}
	} else {
		scopeKey = ""
	}
	windows := b.EffectiveWindows()
	multi := len(b.Windows) > 0
	out := make([]quotaplex.BudgetDraw, 0, len(windows))
	for i, ws := range windows {
		d, err := b.windowDraw(ws, i, scale, scopeKey, multi)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// Tree is a validated set of budgets.
type Tree struct {
	byID     map[string]Budget
	children map[string][]string
}

// NewTree validates a tenant's budgets together: parents must exist, there
// must be no cycle, partitioned budgets cannot have children, the depth is
// bounded, a cost budget's currency must equal that of its nearest cost
// ancestors (no cross-currency roll-up), and override_group members sharing
// counter_scope "override_group" must agree on partition, unit, currency,
// and window structure.
func NewTree(all []Budget) (*Tree, error) {
	if len(all) > MaxPerTenant {
		return nil, fmt.Errorf("a tenant has at most %d budgets", MaxPerTenant)
	}
	t := &Tree{byID: map[string]Budget{}, children: map[string][]string{}}
	for _, b := range all {
		if _, dup := t.byID[b.ID]; dup {
			return nil, fieldErr("id", "duplicate budget %q", b.ID)
		}
		t.byID[b.ID] = b
	}
	for _, b := range all {
		if b.Parent == "" {
			continue
		}
		parent, ok := t.byID[b.Parent]
		if !ok {
			return nil, fieldErr("parent", "parent %q does not exist", b.Parent)
		}
		if parent.IsPartitioned() {
			return nil, fieldErr("parent", "partitioned budget %q cannot be parent of %q", parent.ID, b.ID)
		}
		t.children[b.Parent] = append(t.children[b.Parent], b.ID)
	}
	for id := range t.children {
		sort.Strings(t.children[id])
	}
	overrideGroupMembers := map[string][]Budget{}
	for _, b := range all {
		depth, seen := 0, map[string]bool{}
		for cur := b; ; {
			depth++
			if seen[cur.ID] {
				return nil, fieldErr("parent", "budget %q is in a cycle", b.ID)
			}
			seen[cur.ID] = true
			if cur.Parent == "" {
				break
			}
			cur = t.byID[cur.Parent]
		}
		if depth > MaxDepth {
			return nil, fieldErr("parent", "budget %q is %d levels deep; the limit is %d", b.ID, depth, MaxDepth)
		}
		if b.EffectiveUnit() == UnitCost {
			curCurrency := b.EffectiveCurrency()
			for cur := b; cur.Parent != ""; {
				cur = t.byID[cur.Parent]
				if cur.EffectiveUnit() == UnitCost && cur.EffectiveCurrency() != curCurrency {
					return nil, fieldErr("limit/currency", "cost budget %q is %s but its ancestor %q is %s: budgets do not roll up across currencies", b.ID, curCurrency, cur.ID, cur.EffectiveCurrency())
				}
			}
		}
		switch b.CounterScope {
		case "", CounterScopeBudget:
		case CounterScopeOverrideGroup:
			if !b.IsPartitioned() || b.OverrideGroup == "" {
				return nil, fieldErr("counter_scope", "budget %q uses counter_scope %q without partitioned override_group", b.ID, CounterScopeOverrideGroup)
			}
			overrideGroupMembers[b.OverrideGroup] = append(overrideGroupMembers[b.OverrideGroup], b)
		default:
			return nil, fieldErr("counter_scope", "budget %q has invalid counter_scope %q", b.ID, b.CounterScope)
		}
	}
	if err := validateOverrideGroupCounterScopes(overrideGroupMembers); err != nil {
		return nil, err
	}
	return t, nil
}

func validateOverrideGroupCounterScopes(overrideGroupMembers map[string][]Budget) error {
	if len(overrideGroupMembers) == 0 {
		return nil
	}
	groups := make([]string, 0, len(overrideGroupMembers))
	for grp := range overrideGroupMembers {
		groups = append(groups, grp)
	}
	sort.Strings(groups)
	for _, grp := range groups {
		members := overrideGroupMembers[grp]
		sort.Slice(members, func(i, j int) bool { return members[i].ID < members[j].ID })
		first := members[0]
		for _, m := range members[1:] {
			if m.EffectivePartition() != first.EffectivePartition() {
				return fieldErr("partition", "override_group %q budgets with counter_scope %q must share partition (%q is %s, %q is %s)", grp, CounterScopeOverrideGroup, first.ID, first.EffectivePartition(), m.ID, m.EffectivePartition())
			}
			if m.EffectiveUnit() != first.EffectiveUnit() {
				return fieldErr("limit/unit", "override_group %q budgets with counter_scope %q must share unit (%q is %s, %q is %s)", grp, CounterScopeOverrideGroup, first.ID, first.EffectiveUnit(), m.ID, m.EffectiveUnit())
			}
			if m.EffectiveCurrency() != first.EffectiveCurrency() {
				return fieldErr("limit/currency", "override_group %q budgets with counter_scope %q must share currency (%q is %s, %q is %s)", grp, CounterScopeOverrideGroup, first.ID, first.EffectiveCurrency(), m.ID, m.EffectiveCurrency())
			}
			if err := checkOverrideGroupWindowsMatch(grp, first, m); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkOverrideGroupWindowsMatch(grp string, a, b Budget) error {
	multiA, multiB := len(a.Windows) > 0, len(b.Windows) > 0
	if multiA != multiB {
		return fieldErr("windows", "override_group %q budgets with counter_scope %q must match single/multi-window form (%q vs %q)", grp, CounterScopeOverrideGroup, a.ID, b.ID)
	}
	aw, bw := a.EffectiveWindows(), b.EffectiveWindows()
	if len(aw) != len(bw) {
		return fieldErr("windows", "override_group %q budgets with counter_scope %q must have matching windows (%q vs %q)", grp, CounterScopeOverrideGroup, a.ID, b.ID)
	}
	if !multiA {
		if !windowsHaveSameShape(a.Window, b.Window) {
			return fieldErr("window", "override_group %q budgets with counter_scope %q must have matching window shape (%q vs %q)", grp, CounterScopeOverrideGroup, a.ID, b.ID)
		}
		return nil
	}
	byID := make(map[string]Window, len(aw))
	for _, ws := range aw {
		byID[ws.ID] = ws.Window
	}
	for _, ws := range bw {
		wa, ok := byID[ws.ID]
		if !ok {
			return fieldErr("windows", "override_group %q budgets with counter_scope %q must share window ids (%q missing %q)", grp, CounterScopeOverrideGroup, a.ID, ws.ID)
		}
		if !windowsHaveSameShape(wa, ws.Window) {
			return fieldErr("windows", "override_group %q budgets with counter_scope %q must have matching window %q (%q vs %q)", grp, CounterScopeOverrideGroup, ws.ID, a.ID, b.ID)
		}
	}
	return nil
}

func windowsHaveSameShape(wa, wb Window) bool {
	if windowIsZero(wa) && windowIsZero(wb) {
		return true
	}
	pa, errA := windowToPeriod(wa, "window", false)
	pb, errB := windowToPeriod(wb, "window", false)
	if errA != nil || errB != nil {
		if errA == nil || errB == nil {
			return false
		}
		ra, rb := 0, 0
		if wa.ResetHour != nil {
			ra = *wa.ResetHour
		}
		if wb.ResetHour != nil {
			rb = *wb.ResetHour
		}
		wa.ResetHour, wb.ResetHour = nil, nil
		return wa == wb && ra == rb
	}
	return pa.Kind == pb.Kind &&
		pa.Start.Equal(pb.Start) &&
		pa.End.Equal(pb.End) &&
		pa.Anchor.Equal(pb.Anchor) &&
		pa.Duration == pb.Duration &&
		pa.Granularity == pb.Granularity &&
		pa.CalendarUnit == pb.CalendarUnit &&
		pa.TimeZone == pb.TimeZone
}

// Get returns a budget by id.
func (t *Tree) Get(id string) (Budget, bool) { b, ok := t.byID[id]; return b, ok }

// All returns every budget ordered by id.
func (t *Tree) All() []Budget {
	out := make([]Budget, 0, len(t.byID))
	for _, b := range t.byID {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Children returns the ids of a budget's children.
func (t *Tree) Children(id string) []string { return append([]string(nil), t.children[id]...) }

// Ancestors returns the parent chain of a budget, nearest first.
func (t *Tree) Ancestors(id string) []Budget {
	var out []Budget
	for cur, ok := t.byID[id]; ok && cur.Parent != ""; {
		cur, ok = t.byID[cur.Parent]
		if ok {
			out = append(out, cur)
		}
	}
	return out
}

// Facts are the verified or trusted properties of one request. None of them
// comes from a header, query or body the caller controls.
type Facts struct {
	Groups         []quotaplex.GroupRef // verified principal token groups; unknown membership never reaches here
	ActorGroups    []quotaplex.GroupRef // verified actor token groups
	PrincipalID    string
	AgentIDs       []string
	ClientID       string
	AccessPointID  string
	Project        string // the access point's configured project label
	Provider       string
	SurfaceID      string // verified model-surface id
	Model          string
	Models         []string // those of a batch on several, which has no Model; one match counts it
	CanonicalModel string   // server-resolved model on a verified surface
	ModelProvider  string   // provider of the server-resolved model
}

// Match is one budget a request draws from and why.
type Match struct {
	Budget Budget `json:"-"`
	ID     string `json:"id"`
	// Direct is true when the request matches the budget's own members; false
	// when it draws only because a descendant budget matched.
	Direct bool `json:"direct"`
	// Reasons name the selectors that matched (kind and value) for a direct
	// match; ViaChild names the matching descendant otherwise.
	Reasons  []string `json:"reasons,omitempty"`
	ViaChild string   `json:"via_child,omitempty"`
}

// SupersededBudget records a matched budget that was overridden by a higher-precedence
// member of the same override_group during preview resolution.
type SupersededBudget struct {
	ID               string   `json:"id"`
	DisplayName      string   `json:"display_name,omitempty"`
	OverrideGroup    string   `json:"override_group"`
	Precedence       int      `json:"precedence"`
	WinnerID         string   `json:"winner_id"`
	WinnerPrecedence int      `json:"winner_precedence"`
	Reasons          []string `json:"reasons,omitempty"`
}

// OverrideGroupConflict describes an equal-precedence tie inside an override_group.
type OverrideGroupConflict struct {
	OverrideGroup string   `json:"override_group"`
	Precedence    int      `json:"precedence"`
	BudgetIDs     []string `json:"budget_ids"`
	Message       string   `json:"message"`
}

// OverrideGroupOutcome summarizes precedence resolution for one matched override_group.
type OverrideGroupOutcome struct {
	OverrideGroup    string                 `json:"override_group"`
	WinnerID         string                 `json:"winner_id,omitempty"`
	WinnerPrecedence int                    `json:"winner_precedence,omitempty"`
	Superseded       []SupersededBudget     `json:"superseded,omitempty"`
	Conflict         *OverrideGroupConflict `json:"conflict,omitempty"`
}

// PreviewResolution is the full non-throwing resolution outcome used by preview endpoints.
type PreviewResolution struct {
	Matches        []Match
	Skipped        []Match
	Superseded     []SupersededBudget
	OverrideGroups []OverrideGroupOutcome
	Conflicts      []OverrideGroupConflict
}

func hasString(list []string, v string) bool {
	if v == "" {
		return false
	}
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func longestMatchingPrefix(prefixes []string, model string) string {
	best := ""
	for _, p := range prefixes {
		if strings.HasPrefix(model, p) && len(p) > len(best) {
			best = p
		}
	}
	return best
}

// Reasons lists the selectors of b that match the facts.
func (b Budget) Reasons(f Facts) []string {
	out := b.identityReasons(f)
	if len(out) == 0 {
		return nil
	}
	model, provider := f.Model, f.Provider
	canonical := b.Partition == PartitionPerPrincipalModel
	if canonical {
		model, provider = f.CanonicalModel, f.ModelProvider
	}
	if len(b.Members.Providers) > 0 {
		switch {
		case canonical && provider == "":
			out = append(out, "provider_unresolved")
		case !hasString(b.Members.Providers, provider):
			return nil
		default:
			out = append(out, "provider:"+provider)
		}
	}
	if len(b.Members.Surfaces) > 0 {
		if !hasString(b.Members.Surfaces, f.SurfaceID) {
			return nil
		}
		out = append(out, "surface:"+f.SurfaceID)
	}
	if len(b.Members.Models) > 0 || len(b.Members.ModelPrefixes) > 0 {
		if canonical && model == "" {
			// A missing canonical value cannot rule out the cap. Admission
			// will require the missing dimension before reserving a draw.
			return append(out, "model_unresolved")
		}
		reason, ok := b.matchModelReason(append([]string{model}, f.Models...))
		if !ok {
			return nil
		}
		out = append(out, reason)
	}
	return out
}

func (b Budget) identityReasons(f Facts) []string {
	var out []string
	seenGroup := map[quotaplex.GroupRef]bool{}
	for _, g := range b.Members.Groups {
		if containsGroupRef(f.Groups, g) || containsGroupRef(f.ActorGroups, g) {
			if !seenGroup[g] {
				out = append(out, "group:"+g.ID)
				seenGroup[g] = true
			}
		}
	}
	if hasString(b.Members.Principals, f.PrincipalID) {
		out = append(out, "principal:"+f.PrincipalID)
	}
	for _, a := range f.AgentIDs {
		if hasString(b.Members.Agents, a) {
			out = append(out, "agent:"+a)
		}
	}
	if hasString(b.Members.ClientRegistrations, f.ClientID) {
		out = append(out, "client:"+f.ClientID)
	}
	if hasString(b.Members.AccessPoints, f.AccessPointID) {
		out = append(out, "access_point:"+f.AccessPointID)
	}
	if hasString(b.Members.Projects, f.Project) {
		out = append(out, "project:"+f.Project)
	}
	return out
}

func containsGroupRef(list []quotaplex.GroupRef, target quotaplex.GroupRef) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func (b Budget) matchModelReason(models []string) (string, bool) {
	for _, model := range models {
		if hasString(b.Members.Models, model) {
			return "model:" + model, true
		}
		if prefix := longestMatchingPrefix(b.Members.ModelPrefixes, model); prefix != "" {
			return "model_prefix:" + prefix, true
		}
	}
	return "", false
}

func (t *Tree) resolve(f Facts, strict bool) ([]Match, error) {
	matches, _, err := t.resolveForPlane(f, strict, "", false, false)
	return matches, err
}

func (t *Tree) collectDirectMatches(f Facts, plane string, deployment, filterPlane bool) (map[string]*Match, map[string]*Match) {
	directMatches := map[string]*Match{}
	skippedMatches := map[string]*Match{}
	for _, b := range t.byID {
		if reasons := b.Reasons(f); len(reasons) > 0 {
			sort.Strings(reasons)
			m := &Match{Budget: b, ID: b.ID, Direct: true, Reasons: reasons}
			if filterPlane && (!b.Applies(plane) || (deployment && !b.AppliesToDeploymentAction())) {
				skippedMatches[b.ID] = m
				continue
			}
			directMatches[b.ID] = m
		}
	}
	return directMatches, skippedMatches
}

func sortedMatchIDs(m map[string]*Match) []string {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func resolveOverrideGroupWinners(directMatches map[string]*Match, directIDs []string, strict bool) (map[string]string, error) {
	winners := map[string]string{}
	ties := map[string]int{}
	for _, id := range directIDs {
		m := directMatches[id]
		if !m.Budget.IsPartitioned() || m.Budget.OverrideGroup == "" {
			continue
		}
		grp := m.Budget.OverrideGroup
		winID, exists := winners[grp]
		if !exists {
			winners[grp] = id
			ties[grp] = 1
			continue
		}
		winPrec := directMatches[winID].Budget.Precedence
		if m.Budget.Precedence > winPrec {
			winners[grp] = id
			ties[grp] = 1
		} else if m.Budget.Precedence == winPrec {
			ties[grp]++
		}
	}
	if strict {
		var tiedGroups []string
		for grp, count := range ties {
			if count > 1 {
				tiedGroups = append(tiedGroups, grp)
			}
		}
		if len(tiedGroups) > 0 {
			sort.Strings(tiedGroups)
			return nil, fmt.Errorf("ambiguous override_group %q: equal precedence %d", tiedGroups[0], directMatches[winners[tiedGroups[0]]].Budget.Precedence)
		}
	}
	return winners, nil
}

func (t *Tree) expandMatchAncestors(matches, skippedMatches map[string]*Match, survivingDirect []string, plane string, deployment, filterPlane bool) {
	for _, id := range survivingDirect {
		for _, anc := range t.Ancestors(id) {
			if filterPlane && (!anc.Applies(plane) || (deployment && !anc.AppliesToDeploymentAction())) {
				if sm, ok := skippedMatches[anc.ID]; ok {
					if !sm.Direct && sm.ViaChild == "" {
						sm.ViaChild = id
					}
					continue
				}
				skippedMatches[anc.ID] = &Match{Budget: anc, ID: anc.ID, ViaChild: id}
				continue
			}
			if m, ok := matches[anc.ID]; ok {
				if !m.Direct && m.ViaChild == "" {
					m.ViaChild = id
				}
				continue
			}
			matches[anc.ID] = &Match{Budget: anc, ID: anc.ID, ViaChild: id}
		}
	}
}

func (t *Tree) sortBudgetMatches(m map[string]*Match) []Match {
	out := make([]Match, 0, len(m))
	for _, v := range m {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool {
		if di, dj := len(t.Ancestors(out[i].ID)), len(t.Ancestors(out[j].ID)); di != dj {
			return di > dj
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (t *Tree) resolveForPlane(f Facts, strict bool, plane string, deployment, filterPlane bool) ([]Match, []Match, error) {
	directMatches, skippedMatches := t.collectDirectMatches(f, plane, deployment, filterPlane)
	directIDs := sortedMatchIDs(directMatches)
	winners, err := resolveOverrideGroupWinners(directMatches, directIDs, strict)
	if err != nil {
		return nil, nil, err
	}
	matches := map[string]*Match{}
	survivingDirect := make([]string, 0, len(directIDs))
	for _, id := range directIDs {
		m := directMatches[id]
		if m.Budget.IsPartitioned() && m.Budget.OverrideGroup != "" && winners[m.Budget.OverrideGroup] != id {
			continue
		}
		matches[id] = m
		survivingDirect = append(survivingDirect, id)
	}
	t.expandMatchAncestors(matches, skippedMatches, survivingDirect, plane, deployment, filterPlane)
	return t.sortBudgetMatches(matches), t.sortBudgetMatches(skippedMatches), nil
}

// ResolvePreviewForPlane resolves matching budgets on plane without failing on
// equal-precedence override_group ties. Instead it records superseded tiers,
// per-override_group outcomes, and conflict diagnostics while still resolving
// all non-conflicting budgets and their ancestors.
func (t *Tree) ResolvePreviewForPlane(facts Facts, plane string, deployment bool) PreviewResolution {
	directMatches, skippedMatches := t.collectDirectMatches(facts, plane, deployment, true)
	directIDs := sortedMatchIDs(directMatches)
	excluded, superseded, outcomes, conflicts := resolvePreviewOverrideGroups(directMatches, directIDs)
	matches := map[string]*Match{}
	survivingDirect := make([]string, 0, len(directIDs))
	for _, id := range directIDs {
		if excluded[id] {
			continue
		}
		matches[id] = directMatches[id]
		survivingDirect = append(survivingDirect, id)
	}
	t.expandMatchAncestors(matches, skippedMatches, survivingDirect, plane, deployment, true)
	return PreviewResolution{
		Matches:        t.sortBudgetMatches(matches),
		Skipped:        t.sortBudgetMatches(skippedMatches),
		Superseded:     superseded,
		OverrideGroups: outcomes,
		Conflicts:      conflicts,
	}
}

func resolvePreviewOverrideGroups(directMatches map[string]*Match, directIDs []string) (map[string]bool, []SupersededBudget, []OverrideGroupOutcome, []OverrideGroupConflict) {
	byGroup := map[string][]*Match{}
	for _, id := range directIDs {
		m := directMatches[id]
		if m.Budget.IsPartitioned() && m.Budget.OverrideGroup != "" {
			byGroup[m.Budget.OverrideGroup] = append(byGroup[m.Budget.OverrideGroup], m)
		}
	}
	if len(byGroup) == 0 {
		return nil, nil, nil, nil
	}
	groups := make([]string, 0, len(byGroup))
	for grp := range byGroup {
		groups = append(groups, grp)
	}
	sort.Strings(groups)
	excluded := map[string]bool{}
	var allSuperseded []SupersededBudget
	outcomes := make([]OverrideGroupOutcome, 0, len(groups))
	var conflicts []OverrideGroupConflict
	for _, grp := range groups {
		outcome := resolveOnePreviewOverrideGroup(grp, byGroup[grp], excluded)
		outcomes = append(outcomes, outcome)
		allSuperseded = append(allSuperseded, outcome.Superseded...)
		if outcome.Conflict != nil {
			conflicts = append(conflicts, *outcome.Conflict)
		}
	}
	return excluded, allSuperseded, outcomes, conflicts
}

func resolveOnePreviewOverrideGroup(grp string, members []*Match, excluded map[string]bool) OverrideGroupOutcome {
	maxPrec := members[0].Budget.Precedence
	for _, m := range members[1:] {
		if m.Budget.Precedence > maxPrec {
			maxPrec = m.Budget.Precedence
		}
	}
	var topIDs []string
	for _, m := range members {
		if m.Budget.Precedence == maxPrec {
			topIDs = append(topIDs, m.ID)
		}
	}
	sort.Strings(topIDs)
	if len(topIDs) > 1 {
		for _, m := range members {
			excluded[m.ID] = true
		}
		conflict := OverrideGroupConflict{
			OverrideGroup: grp,
			Precedence:    maxPrec,
			BudgetIDs:     topIDs,
			Message:       fmt.Sprintf("ambiguous override_group %q: equal precedence %d between budgets %s", grp, maxPrec, strings.Join(topIDs, ", ")),
		}
		return OverrideGroupOutcome{OverrideGroup: grp, Conflict: &conflict}
	}
	winnerID := topIDs[0]
	var superseded []SupersededBudget
	for _, m := range members {
		if m.ID == winnerID {
			continue
		}
		excluded[m.ID] = true
		superseded = append(superseded, SupersededBudget{
			ID:               m.ID,
			DisplayName:      m.Budget.DisplayName,
			OverrideGroup:    grp,
			Precedence:       m.Budget.Precedence,
			WinnerID:         winnerID,
			WinnerPrecedence: maxPrec,
			Reasons:          append([]string(nil), m.Reasons...),
		})
	}
	sort.Slice(superseded, func(i, j int) bool {
		if superseded[i].Precedence != superseded[j].Precedence {
			return superseded[i].Precedence > superseded[j].Precedence
		}
		return superseded[i].ID < superseded[j].ID
	})
	return OverrideGroupOutcome{
		OverrideGroup:    grp,
		WinnerID:         winnerID,
		WinnerPrecedence: maxPrec,
		Superseded:       superseded,
	}
}

// Resolve returns every budget the request draws from: each budget whose own
// members match (after OverrideGroup precedence filtering), and every ancestor
// of those. The result is ordered leaf-most first, then by id, so it is
// deterministic.
func (t *Tree) Resolve(f Facts) []Match {
	out, _ := t.resolve(f, false)
	return out
}

// ResolveStrict behaves like Resolve, but fails closed with an error when two
// or more directly matched partitioned budgets share an OverrideGroup with
// equal highest Precedence.
func (t *Tree) ResolveStrict(f Facts) ([]Match, error) {
	return t.resolve(f, true)
}

// ResolveStrictForPlane filters out budgets that do not apply to plane (or to
// deployment actions when deployment is true) into skipped BEFORE running
// OverrideGroup precedence competition, then expands ancestors of winning
// budgets into matches (when applicable) or skipped (when not applicable).
func (t *Tree) ResolveStrictForPlane(facts Facts, plane string, deployment bool) (matches []Match, skipped []Match, err error) {
	return t.resolveForPlane(facts, true, plane, deployment, true)
}

// Applies reports whether the budget can be drawn by a request on the plane:
// request budgets count every plane; token budgets count model traffic (and
// agent/skill calls when IncludeAgentCalls/IncludeSkillCalls is set); cost
// budgets count model traffic, tool calls (mcplex) when IncludeToolCalls is
// set, agent calls (a2aplex) when IncludeAgentCalls is set, and skill calls
// (skillsplex) when IncludeSkillCalls is set.
func (b Budget) Applies(plane string) bool {
	if b.Partition == PartitionPerPrincipalModel {
		return plane == PlaneModels
	}
	unit := b.EffectiveUnit()
	switch {
	case unit == UnitRequests:
		return true
	case plane == PlaneModels:
		return true
	case plane == PlaneTools:
		return unit == UnitCost && b.IncludeToolCalls
	case plane == PlaneAgents:
		return (unit == UnitCost || unit == UnitTokens) && b.IncludeAgentCalls
	case plane == PlaneSkills:
		return (unit == UnitCost || unit == UnitTokens) && b.IncludeSkillCalls
	}
	return false
}

// AppliesToDeploymentAction reports whether the budget counts a managed
// deployment action. Deployment actions run on the tool plane, but only
// request budgets (which count every plane) count them: include_tool_calls
// is about tool calls and never charges, or refuses, a deployment.
func (b Budget) AppliesToDeploymentAction() bool {
	return b.Partition != PartitionPerPrincipalModel && b.EffectiveUnit() == UnitRequests
}

// Planes a budget may count beyond requests.
const (
	PlaneModels = "llmplex"
	PlaneTools  = "mcplex"
	PlaneAgents = "a2aplex"
	PlaneSkills = "skillsplex"
)

// NotApplied explains why the budget does not count a request on the plane,
// or returns "" when it does.
func (b Budget) NotApplied(plane string) string {
	unit := b.EffectiveUnit()
	switch {
	case b.Applies(plane):
		return ""
	case b.Partition == PartitionPerPrincipalModel:
		return "per_principal_model budgets count model calls only"
	case plane == PlaneTools && unit == UnitCost:
		return "this cost budget counts model traffic only; set include_tool_calls to count tool calls"
	case plane == PlaneAgents && (unit == UnitCost || unit == UnitTokens):
		return fmt.Sprintf("this %s budget does not count agent calls; set include_agent_calls to count agent calls", unit)
	case plane == PlaneSkills && (unit == UnitCost || unit == UnitTokens):
		return fmt.Sprintf("this %s budget does not count skill calls; set include_skill_calls to count skill calls", unit)
	case unit == UnitCost && b.IncludeToolCalls:
		return fmt.Sprintf("cost budgets count model and tool traffic only; this request is on %s", plane)
	}
	return fmt.Sprintf("%s budgets count model traffic only; this request is on %s", unit, plane)
}

// Contains reports whether the facts make the caller a member of the budget
// or of any budget below it.
func (t *Tree) Contains(id string, f Facts) bool {
	for _, m := range t.Resolve(f) {
		if m.ID == id {
			return true
		}
	}
	return false
}

// DirectMember reports whether the caller matches the budget's own members.
func (t *Tree) DirectMember(id string, f Facts) bool {
	b, ok := t.byID[id]
	return ok && len(b.Reasons(f)) > 0
}
