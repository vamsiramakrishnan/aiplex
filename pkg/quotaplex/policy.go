package quotaplex

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const maxPolicyRules = 32

// ResolveError is a deterministic policy denial, rather than an unavailable
// transaction or malformed input. An admission engine may persist its replay.
type ResolveError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// BudgetID names the tenant budget draw that caused the denial.
	BudgetID string `json:"budget_id,omitempty"`
}

func (e *ResolveError) Error() string         { return e.Code + ": " + e.Message }
func policyDenied(code, message string) error { return &ResolveError{Code: code, Message: message} }

type currencyScaleKey struct {
	currency string
	scale    uint8
}

// CompiledPolicy owns an immutable, validated policy snapshot. Policy returns a
// copy; changing the original input or a returned plan cannot alter this object.
type CompiledPolicy struct {
	policy              Policy
	ref                 PolicyRef
	lineages            map[string]string
	policyRecordKey     string
	budgetLineages      []string
	rateLineages        []string
	concLineages        []string
	hasMoneyRule        bool
	hasPopulationBudget bool
	discountBoundaries  []time.Time
	moneyIdentity       map[currencyScaleKey]string
}

func policyCopy[T any](value T) T {
	raw, _ := json.Marshal(value)
	var out T
	_ = json.Unmarshal(raw, &out)
	return out
}

func policyDigest(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func fastStringArrayDigest(parts []string) (string, bool) {
	if len(parts) == 0 {
		return "", false
	}
	var buf [512]byte
	pos := 0
	buf[pos] = '['
	pos++
	for i, s := range parts {
		if i > 0 {
			if pos >= len(buf) {
				return "", false
			}
			buf[pos] = ','
			pos++
		}
		if pos+2+len(s) >= len(buf) {
			return "", false
		}
		buf[pos] = '"'
		pos++
		for j := 0; j < len(s); j++ {
			b := s[j]
			if b < 0x20 || b >= 0x7f || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' {
				return "", false
			}
			buf[pos] = b
			pos++
		}
		buf[pos] = '"'
		pos++
	}
	if pos >= len(buf) {
		return "", false
	}
	buf[pos] = ']'
	pos++
	sum := sha256.Sum256(buf[:pos])
	var hexBuf [64]byte
	hex.Encode(hexBuf[:], sum[:])
	return string(hexBuf[:]), true
}

func policyKey(parts ...string) string {
	if h, ok := fastStringArrayDigest(parts); ok {
		return h
	}
	return policyDigest(parts)
}

func policyText(value string, optional bool) error {
	if value == "" && optional {
		return nil
	}
	if value == "" || len(value) > 1024 || !utf8.ValidString(value) {
		return fmt.Errorf("bounded nonempty identifier required")
	}
	for _, ch := range value {
		if ch < 0x20 || ch == 0x7f {
			return fmt.Errorf("control characters are not identifiers")
		}
	}
	return nil
}

func policyGroup(group GroupRef) error {
	if policyText(group.Source, false) != nil || policyText(group.ID, false) != nil {
		return fmt.Errorf("source-qualified group required")
	}
	return nil
}

func policyMatchValid(match Match) error {
	for _, value := range []string{match.Plane, match.Provider, match.ResourceID, match.Operation, match.PoolID, match.BillingAccount, match.Region, match.ModelVersion, match.AccessPointID, match.ClientID} {
		if policyText(value, true) != nil || strings.Contains(value, "*") {
			return fmt.Errorf("match selectors require exact bounded values; empty selects all")
		}
	}
	switch match.CallerKind {
	case "", "agent", "user", "client":
	default:
		return fmt.Errorf("caller_kind selector must be agent, user or client")
	}
	return nil
}

func policyMatches(match Match, target Target) bool {
	return (match.Plane == "" || match.Plane == target.Plane) &&
		(match.Provider == "" || match.Provider == target.Provider) &&
		(match.ResourceID == "" || match.ResourceID == target.ResourceID) &&
		(match.Operation == "" || match.Operation == target.Operation) &&
		(match.PoolID == "" || match.PoolID == target.PoolID) &&
		(match.BillingAccount == "" || match.BillingAccount == target.BillingAccount) &&
		(match.Region == "" || match.Region == target.Region) &&
		(match.ModelVersion == "" || match.ModelVersion == target.ModelVersion) &&
		(match.AccessPointID == "" || match.AccessPointID == target.AccessPointID) &&
		(match.CallerKind == "" || match.CallerKind == target.CallerKind) &&
		(match.ClientID == "" || match.ClientID == target.ClientID)
}

// MatchesTarget reports whether a selector applies to a target, using the
// same rule admission uses. Empty selector fields select all values.
func MatchesTarget(match Match, target Target) bool { return policyMatches(match, target) }

func policyScopeValid(scope Scope, tenant string, accounts map[string]Account) error {
	if policyText(scope.ID, true) != nil {
		return fmt.Errorf("invalid scope identifier")
	}
	switch scope.Kind {
	case "group":
		if scope.Group == nil || policyGroup(*scope.Group) != nil || scope.ID != "" || (scope.SubjectRole != "principal" && scope.SubjectRole != "actor") {
			return fmt.Errorf("group scope requires a qualified group and principal/actor role")
		}
		return nil
	case "tenant", "account", "principal", "actor", "resource", "pool":
		if scope.Group != nil || scope.SubjectRole != "" {
			return fmt.Errorf("group fields are valid only for group scopes")
		}
		if scope.Kind == "tenant" && scope.ID != "" && scope.ID != tenant {
			return fmt.Errorf("scope crosses policy tenant")
		}
		if scope.Kind == "account" && scope.ID != "" {
			if _, ok := accounts[scope.ID]; !ok {
				return fmt.Errorf("unknown scoped account")
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported scope kind %q", scope.Kind)
	}
}

func policyPopulation(rule BudgetRule, accounts map[string]Account) (int64, error) {
	if rule.Population == nil {
		return rule.Limit, nil
	}
	population := rule.Population
	if rule.Limit != 0 || policyGroup(population.Group) != nil || policyText(population.Ref.ID, false) != nil || policyText(population.Ref.Version, false) != nil || population.ObservedAt.IsZero() || population.Count < 0 || population.PerMember < 0 {
		return 0, fmt.Errorf("population strategy requires a frozen qualified snapshot and no fixed limit")
	}
	bound := false
	switch rule.Scope.Kind {
	case "group":
		bound = rule.Scope.Group != nil && *rule.Scope.Group == population.Group
	case "account":
		if rule.Scope.ID != "" {
			for _, eligibility := range accounts[rule.Scope.ID].Eligible {
				if eligibility.Group != nil && *eligibility.Group == population.Group {
					bound = true
				}
			}
		}
	}
	if !bound {
		return 0, fmt.Errorf("population snapshot must identify the allocation's group or group-backed account")
	}
	if population.PerMember != 0 && population.Count > int64(^uint64(0)>>1)/population.PerMember {
		return 0, ErrQuantityOverflow
	}
	return population.Count * population.PerMember, nil
}

func policyLineage(policyID, kind, ruleID string) string { return policyKey(policyID, kind, ruleID) }

func budgetShape(rule BudgetRule, meter Meter) string {
	var populationGroup *GroupRef
	if rule.Population != nil {
		populationGroup = &rule.Population.Group
	}
	return policyDigest(struct {
		Scope           Scope
		Match           Match
		Meter           Meter
		Period          Period
		PopulationGroup *GroupRef
	}{rule.Scope, rule.Match, meter, rule.Period, populationGroup})
}

func rateShape(rule RateRule, meter Meter) string {
	return policyDigest(struct {
		Scope    Scope
		Match    Match
		Meter    Meter
		Rate     int64
		Interval time.Duration
		Burst    int64
		Basis    string
	}{rule.Scope, rule.Match, meter, rule.Rate, rule.Interval, rule.Burst, rule.Basis})
}

func concurrencyShape(rule ConcurrencyRule) string {
	return policyDigest(struct {
		Scope Scope
		Match Match
	}{rule.Scope, rule.Match})
}

// Compile validates one complete policy before any admission can touch state.
// Structural lineage fingerprints prevent a later revision from changing the
// interpretation of saved capacity under the same policy/rule identity.
func Compile(input Policy) (*CompiledPolicy, error) {
	policy, accounts, err := decodeAndValidateAccounts(input)
	if err != nil {
		return nil, err
	}
	if err := validatePolicyPriceBooks(policy); err != nil {
		return nil, err
	}
	return compilePolicyBody(policy, accounts)
}

func decodeAndValidateAccounts(input Policy) (Policy, map[string]Account, error) {
	if input.Version != Version || policyText(input.TenantID, false) != nil || policyText(input.ID, false) != nil || input.Revision == 0 || input.EffectiveAt.IsZero() || (!input.ExpiresAt.IsZero() && !input.ExpiresAt.After(input.EffectiveAt)) {
		return Policy{}, nil, fmt.Errorf("versioned tenant policy and valid effective interval required")
	}
	if reservedNamespace(input.TenantID) {
		return Policy{}, nil, fmt.Errorf("tenant ID is reserved for records that belong to no tenant")
	}
	if p := input.Organization; p != nil {
		if err := p.validate(); err != nil {
			return Policy{}, nil, err
		}
	}
	if len(input.Meters) == 0 || len(input.Meters) > 64 || len(input.Accounts) == 0 || len(input.Accounts) > 64 || len(input.PriceBooks) > 64 || len(input.Budgets)+len(input.Rates)+len(input.Concurrency) == 0 || len(input.Budgets)+len(input.Rates)+len(input.Concurrency)+len(input.Sharing) > maxPolicyRules {
		return Policy{}, nil, fmt.Errorf("bounded meters, accounts and 1..%d control rules required", maxPolicyRules)
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return Policy{}, nil, fmt.Errorf("policy cannot be serialized: %w", err)
	}
	if len(raw) > MaxRecordBytes {
		return Policy{}, nil, fmt.Errorf("policy snapshot exceeds storage bound: %w", ErrTransactionLimit)
	}
	var policy Policy
	if err := json.Unmarshal(raw, &policy); err != nil {
		return Policy{}, nil, fmt.Errorf("policy cannot be decoded: %w", err)
	}
	if err := validatePolicyMeters(policy.Meters); err != nil {
		return Policy{}, nil, err
	}
	accounts, err := validatePolicyAccounts(policy.Accounts)
	if err != nil {
		return Policy{}, nil, err
	}
	return policy, accounts, nil
}

func validatePolicyMeters(meters map[string]Meter) error {
	for id, meter := range meters {
		if id != meter.ID || policyText(id, false) != nil {
			return fmt.Errorf("meter key and identity disagree")
		}
		if err := ValidateMeter(meter); err != nil {
			return err
		}
	}
	return nil
}

func validatePolicyAccounts(in []Account) (map[string]Account, error) {
	accounts := make(map[string]Account, len(in))
	for _, account := range in {
		if policyText(account.ID, false) != nil {
			return nil, fmt.Errorf("invalid account")
		}
		if _, exists := accounts[account.ID]; exists {
			return nil, fmt.Errorf("duplicate account")
		}
		if (account.TenantWide && len(account.Eligible) != 0) || (!account.TenantWide && len(account.Eligible) == 0) || len(account.Eligible) > 128 {
			return nil, fmt.Errorf("account requires explicit tenant-wide access or bounded eligibility")
		}
		seen := map[string]bool{}
		for _, eligibility := range account.Eligible {
			if eligibility.SubjectRole != "principal" && eligibility.SubjectRole != "actor" {
				return nil, fmt.Errorf("account eligibility requires an explicit subject role")
			}
			if (eligibility.SubjectID == "") == (eligibility.Group == nil) || policyText(eligibility.SubjectID, true) != nil || (eligibility.Group != nil && policyGroup(*eligibility.Group) != nil) {
				return nil, fmt.Errorf("eligibility selects one subject or source-qualified group")
			}
			key := policyDigest(eligibility)
			if seen[key] {
				return nil, fmt.Errorf("duplicate account eligibility")
			}
			seen[key] = true
		}
		accounts[account.ID] = account
	}
	return accounts, nil
}

func validatePolicyPriceBooks(policy Policy) error {
	books := map[string]bool{}
	for bi := range policy.PriceBooks {
		book := &policy.PriceBooks[bi]
		if policyText(book.ID, false) != nil || books[book.ID] || book.Revision == 0 || len(book.Prices) == 0 || len(book.Prices) > 128 {
			return fmt.Errorf("bounded uniquely versioned price book required")
		}
		if err := policyMatchValid(book.Match); err != nil {
			return err
		}
		if err := ValidatePrices(policy.Meters, book.Prices); err != nil {
			return err
		}
		if err := validateAndNormalizeContractDiscounts(book.Discounts); err != nil {
			return err
		}
		books[book.ID] = true
	}
	return nil
}

func compilePolicyBody(policy Policy, accounts map[string]Account) (*CompiledPolicy, error) {
	compiled := &CompiledPolicy{policy: policy, lineages: map[string]string{}}
	// Meter identity is immutable even when the raw meter appears only in a
	// price book rather than directly in a budget or rate rule.
	for id, meter := range policy.Meters {
		compiled.lineages[policyLineage(policy.ID, "meter", id)] = policyDigest(meter)
	}
	seen, err := compileControlRules(compiled, accounts)
	if err != nil {
		return nil, err
	}
	if err := compileSharingLoans(compiled, seen); err != nil {
		return nil, err
	}
	if len(compiled.lineages)+len(policy.PriceBooks)+2 > MaxPolicyActivationRecords {
		return nil, fmt.Errorf("policy activation exceeds transaction record bound: %w", ErrTransactionLimit)
	}
	return finalizeCompiledPolicy(compiled)
}

func compileControlRules(compiled *CompiledPolicy, accounts map[string]Account) (map[string]bool, error) {
	policy := compiled.policy
	seen := map[string]bool{}
	validateRule := func(kind, id string, scope Scope, match Match) error {
		if policyText(id, false) != nil || seen[kind+"\x00"+id] {
			return fmt.Errorf("invalid or duplicate %s rule", kind)
		}
		seen[kind+"\x00"+id] = true
		if err := policyScopeValid(scope, policy.TenantID, accounts); err != nil {
			return err
		}
		return policyMatchValid(match)
	}
	for _, rule := range policy.Budgets {
		if err := validateRule("budget", rule.ID, rule.Scope, rule.Match); err != nil {
			return nil, err
		}
		meter, ok := policy.Meters[rule.MeterID]
		if !ok || rule.Limit < 0 {
			return nil, fmt.Errorf("budget requires a known meter and nonnegative limit")
		}
		if err := rule.Period.Validate(); err != nil {
			return nil, err
		}
		if _, err := policyPopulation(rule, accounts); err != nil {
			return nil, err
		}
		compiled.lineages[policyLineage(policy.ID, "budget", rule.ID)] = budgetShape(rule, meter)
	}
	for _, rule := range policy.Rates {
		if err := validateRule("rate", rule.ID, rule.Scope, rule.Match); err != nil {
			return nil, err
		}
		meter, ok := policy.Meters[rule.MeterID]
		if !ok || rule.Rate <= 0 || rule.Interval <= 0 || rule.Burst <= 0 || rule.Basis != "admitted" {
			return nil, fmt.Errorf("rate requires a known meter, positive rate/interval/burst and admitted basis")
		}
		compiled.lineages[policyLineage(policy.ID, "rate", rule.ID)] = rateShape(rule, meter)
	}
	for _, rule := range policy.Concurrency {
		if err := validateRule("concurrency", rule.ID, rule.Scope, rule.Match); err != nil {
			return nil, err
		}
		if rule.Limit < 0 {
			return nil, fmt.Errorf("concurrency limit must be nonnegative")
		}
		compiled.lineages[policyLineage(policy.ID, "concurrency", rule.ID)] = concurrencyShape(rule)
	}
	return seen, nil
}

func compileSharingLoans(compiled *CompiledPolicy, seen map[string]bool) error {
	policy := compiled.policy
	budgetRules := map[string]BudgetRule{}
	for _, rule := range policy.Budgets {
		budgetRules[rule.ID] = rule
	}
	for _, loan := range policy.Sharing {
		if policyText(loan.ID, false) != nil || seen["loan\x00"+loan.ID] || loan.MaxAmount <= 0 || loan.ProtectedFloor < 0 || loan.MaxDuration <= 0 {
			return fmt.Errorf("sharing requires a unique identity, positive bounded quantity/duration and nonnegative protected floor")
		}
		seen["loan\x00"+loan.ID] = true
		lender, lenderOK := budgetRules[loan.LenderRuleID]
		borrower, borrowerOK := budgetRules[loan.BorrowerRuleID]
		if !lenderOK || !borrowerOK || lender.ID == borrower.ID || lender.Scope.Kind != "account" || borrower.Scope.Kind != "account" || lender.Scope.ID == "" || borrower.Scope.ID == "" || lender.Scope.ID == borrower.Scope.ID || lender.MeterID != borrower.MeterID || lender.Match != borrower.Match {
			return fmt.Errorf("sharing requires distinct explicit accounts, known budget rules and identical meter/target selectors")
		}
		if lender.Period.Kind == "rolling" || borrower.Period.Kind == "rolling" {
			return fmt.Errorf("sharing requires fixed, interval, or calendar budget windows; rolling budgets cannot lend or borrow")
		}
		compiled.lineages[policyLineage(policy.ID, "loan", loan.ID)] = policyDigest(struct {
			Rule             LoanRule
			Lender, Borrower string
		}{loan, budgetShape(lender, policy.Meters[lender.MeterID]), budgetShape(borrower, policy.Meters[borrower.MeterID])})
	}
	return nil
}

func finalizeCompiledPolicy(compiled *CompiledPolicy) (*CompiledPolicy, error) {
	policy := compiled.policy
	// The input's declaration order must not affect its digest or admission plan.
	sort.Slice(compiled.policy.Accounts, func(i, j int) bool { return compiled.policy.Accounts[i].ID < compiled.policy.Accounts[j].ID })
	for i := range compiled.policy.Accounts {
		sort.Slice(compiled.policy.Accounts[i].Eligible, func(a, b int) bool {
			return policyDigest(compiled.policy.Accounts[i].Eligible[a]) < policyDigest(compiled.policy.Accounts[i].Eligible[b])
		})
	}
	sort.Slice(compiled.policy.PriceBooks, func(i, j int) bool { return compiled.policy.PriceBooks[i].ID < compiled.policy.PriceBooks[j].ID })
	for i := range compiled.policy.PriceBooks {
		sort.Slice(compiled.policy.PriceBooks[i].Prices, func(a, b int) bool {
			x, y := compiled.policy.PriceBooks[i].Prices[a], compiled.policy.PriceBooks[i].Prices[b]
			if x.MeterID == y.MeterID {
				return x.MoneyMeterID < y.MoneyMeterID
			}
			return x.MeterID < y.MeterID
		})
		sort.Slice(compiled.policy.PriceBooks[i].Discounts, func(a, b int) bool {
			x, y := compiled.policy.PriceBooks[i].Discounts[a], compiled.policy.PriceBooks[i].Discounts[b]
			if x.EffectiveFrom.Equal(y.EffectiveFrom) {
				return x.ID < y.ID
			}
			return x.EffectiveFrom.Before(y.EffectiveFrom)
		})
	}
	sort.Slice(compiled.policy.Budgets, func(i, j int) bool { return compiled.policy.Budgets[i].ID < compiled.policy.Budgets[j].ID })
	sort.Slice(compiled.policy.Rates, func(i, j int) bool { return compiled.policy.Rates[i].ID < compiled.policy.Rates[j].ID })
	sort.Slice(compiled.policy.Concurrency, func(i, j int) bool { return compiled.policy.Concurrency[i].ID < compiled.policy.Concurrency[j].ID })
	sort.Slice(compiled.policy.Sharing, func(i, j int) bool { return compiled.policy.Sharing[i].ID < compiled.policy.Sharing[j].ID })
	compiled.ref = PolicyRef{ID: policy.ID, Revision: policy.Revision, Digest: policyDigest(compiled.policy)}
	compiled.buildIndexes()
	// Activation persists this envelope, not the bare policy. Validate the
	// actual serialized shape so near-limit documents fail before a transaction.
	if _, err := EncodeStoreValue(struct {
		Reference PolicyRef `json:"reference"`
		Policy    Policy    `json:"policy"`
	}{compiled.ref, compiled.policy}); err != nil {
		return nil, fmt.Errorf("policy activation envelope exceeds storage bound: %w", err)
	}
	return compiled, nil
}

func (c *CompiledPolicy) buildIndexes() {
	c.policyRecordKey = quotaHash(c.policy.ID, c.policy.Revision)
	for _, book := range c.policy.PriceBooks {
		for _, d := range book.Discounts {
			c.discountBoundaries = append(c.discountBoundaries, d.EffectiveFrom)
			if d.EffectiveUntil != nil {
				c.discountBoundaries = append(c.discountBoundaries, *d.EffectiveUntil)
			}
		}
	}
	slices.SortFunc(c.discountBoundaries, time.Time.Compare)
	c.budgetLineages = make([]string, len(c.policy.Budgets))
	for i, rule := range c.policy.Budgets {
		c.budgetLineages[i] = policyLineage(c.policy.ID, "budget", rule.ID)
		if c.policy.Meters[rule.MeterID].Unit == "money" {
			c.hasMoneyRule = true
		}
		if rule.Population != nil {
			c.hasPopulationBudget = true
		}
	}
	c.rateLineages = make([]string, len(c.policy.Rates))
	for i, rule := range c.policy.Rates {
		c.rateLineages[i] = policyLineage(c.policy.ID, "rate", rule.ID)
		if c.policy.Meters[rule.MeterID].Unit == "money" {
			c.hasMoneyRule = true
		}
	}
	c.concLineages = make([]string, len(c.policy.Concurrency))
	for i, rule := range c.policy.Concurrency {
		c.concLineages[i] = policyLineage(c.policy.ID, "concurrency", rule.ID)
	}
	c.moneyIdentity = make(map[currencyScaleKey]string)
	for id, m := range c.policy.Meters {
		if m.Unit != "money" {
			continue
		}
		k := currencyScaleKey{currency: m.Currency, scale: m.Scale}
		if prev, exists := c.moneyIdentity[k]; !exists || id < prev {
			c.moneyIdentity[k] = id
		}
	}
}

func (c *CompiledPolicy) Reference() PolicyRef { return c.ref }
func (c *CompiledPolicy) Policy() Policy       { return policyCopy(c.policy) }
func (c *CompiledPolicy) Lineages() map[string]string {
	out := make(map[string]string, len(c.lineages))
	for key, shape := range c.lineages {
		out[key] = shape
	}
	return out
}

func policyMembershipStatic(subject Subject, tenant string) error {
	if policyText(subject.ID, false) != nil || (subject.Kind != "human" && subject.Kind != "agent" && subject.Kind != "application") {
		return fmt.Errorf("typed subject required")
	}
	membership := subject.Membership
	if membership.TenantID != tenant || membership.SubjectID != subject.ID || policyText(membership.Ref.ID, false) != nil || policyText(membership.Ref.Version, false) != nil || membership.IssuedAt.IsZero() || !membership.ExpiresAt.After(membership.IssuedAt) || len(membership.Groups) > 1024 {
		return fmt.Errorf("membership identity or snapshot is invalid")
	}
	if len(membership.Groups) == 0 {
		return nil
	}
	if len(membership.Groups) == 1 {
		return policyGroup(membership.Groups[0])
	}
	seen := make(map[GroupRef]bool, len(membership.Groups))
	for _, group := range membership.Groups {
		if err := policyGroup(group); err != nil {
			return err
		}
		if seen[group] {
			return fmt.Errorf("duplicate membership group")
		}
		seen[group] = true
	}
	return nil
}

func isCanonicalSHA256Hex(digest string) bool {
	if len(digest) != sha256.Size*2 {
		return false
	}
	for i := 0; i < len(digest); i++ {
		c := digest[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validateDemandTextAndDigests(demand Demand) error {
	for _, value := range [10]string{demand.Context.TenantID, demand.Context.RequestID, demand.Context.PrincipalID, demand.Context.ResourceID, demand.LogicalOperationID, demand.AttemptID, demand.Target.Plane, demand.Target.Provider, demand.Target.ResourceID, demand.Target.Operation} {
		if err := policyText(value, false); err != nil {
			return err
		}
	}
	for _, value := range [11]string{demand.Context.ActorID, demand.Context.ApplicationID, demand.Context.Purpose, demand.Target.PoolID, demand.Target.BillingAccount, demand.Target.Region, demand.Target.ModelVersion, demand.Target.AccessPointID, demand.Target.ClientID, demand.FundingAccountID, demand.DiscountID} {
		if err := policyText(value, true); err != nil {
			return err
		}
	}
	if !isCanonicalSHA256Hex(demand.PayloadDigest) || !isCanonicalSHA256Hex(demand.Target.ConfigurationDigest) {
		return fmt.Errorf("payload and configuration digests must be canonical SHA-256 hex digests")
	}
	return nil
}

func validateDemandActor(demand Demand) error {
	if demand.Actor == nil {
		if demand.Context.ActorID != "" {
			return fmt.Errorf("trusted actor snapshot is missing")
		}
		return nil
	}
	if demand.Context.ActorID != demand.Actor.ID || demand.Actor.Kind != "agent" {
		return fmt.Errorf("agent actor does not bind the trusted context")
	}
	return policyMembershipStatic(*demand.Actor, demand.Context.TenantID)
}

func validateDemandParentAttempts(demand Demand) error {
	if len(demand.ParentAttemptIDs) > 8 {
		return fmt.Errorf("too many parent attempt identifiers")
	}
	if len(demand.ParentAttemptIDs) == 0 {
		return nil
	}
	seenParents := make(map[string]bool, len(demand.ParentAttemptIDs))
	for _, pid := range demand.ParentAttemptIDs {
		if pid == "" || policyText(pid, true) != nil || pid == demand.AttemptID || seenParents[pid] {
			return fmt.Errorf("invalid parent attempt identifier")
		}
		seenParents[pid] = true
	}
	return nil
}

func validateDemandSubjectsAndParents(demand Demand) error {
	if err := policyMembershipStatic(demand.Principal, demand.Context.TenantID); err != nil {
		return err
	}
	if demand.Context.MembershipSnapshotRef == nil || *demand.Context.MembershipSnapshotRef != demand.Principal.Membership.Ref {
		return fmt.Errorf("principal membership reference does not bind the trusted context")
	}
	if err := validateDemandActor(demand); err != nil {
		return err
	}
	if err := validateDemandParentAttempts(demand); err != nil {
		return err
	}
	return nil
}

// ValidateDemand checks immutable envelope shape without using the clock or
// active policy, so a replay can be located before freshness is re-evaluated.
func ValidateDemand(demand Demand) error {
	if demand.Version != Version {
		return fmt.Errorf("unsupported quota demand version")
	}
	if err := demand.Context.Validate(); err != nil {
		return err
	}
	if err := validateDemandTextAndDigests(demand); err != nil {
		return err
	}
	if demand.Principal.ID != demand.Context.PrincipalID || demand.Target.ResourceID != demand.Context.ResourceID {
		return fmt.Errorf("quota demand does not bind the trusted principal/resource")
	}
	if demand.RequireModelVersion && demand.Target.ModelVersion == "" {
		return fmt.Errorf("required model-version evidence needs a pinned target version")
	}
	switch demand.Target.CallerKind {
	case "", "agent", "user", "client":
	default:
		return fmt.Errorf("caller kind must be agent, user or client")
	}
	if (demand.Target.AccessPointID == "") != (demand.Target.CallerKind == "") {
		return fmt.Errorf("access point and caller kind are bound together")
	}
	if demand.DiscountNum != 0 || demand.DiscountDen != 0 {
		if demand.DiscountDen <= 0 || demand.DiscountNum < 0 || demand.DiscountNum > demand.DiscountDen {
			return fmt.Errorf("quota demand discount multiplier must satisfy 0 <= num <= den and den > 0")
		}
	}
	if err := validateDemandSubjectsAndParents(demand); err != nil {
		return err
	}
	if len(demand.Bounds) == 0 || len(demand.Bounds) > 64 {
		return fmt.Errorf("bounded meter exposure required")
	}
	if len(demand.TokenBoundGroups) > 0 {
		if !demand.RequireModelVersion || len(demand.TokenBoundGroups) > len(demand.Bounds) {
			return fmt.Errorf("shared token bounds require a pinned model and bounded meters")
		}
		ceilings := make(map[string]int64)
		for meter, group := range demand.TokenBoundGroups {
			ceiling := demand.Bounds[meter]
			if ceiling <= 0 || policyText(group, false) != nil || (ceilings[group] != 0 && ceilings[group] != ceiling) {
				return fmt.Errorf("shared token bounds require an equal positive ceiling for each group member")
			}
			ceilings[group] = ceiling
		}
	}
	if err := validateDraws(demand.Budgets); err != nil {
		return err
	}
	return ValidateVector(demand.Bounds)
}

func policyContainsGroup(subject *Subject, group GroupRef) bool {
	if subject == nil {
		return false
	}
	for _, member := range subject.Membership.Groups {
		if member == group {
			return true
		}
	}
	return false
}

func policySubject(demand Demand, role string) *Subject {
	if role == "principal" {
		return &demand.Principal
	}
	return demand.Actor
}

func policyEligible(account Account, demand Demand) bool {
	if account.TenantWide {
		return true
	}
	for _, eligibility := range account.Eligible {
		subject := policySubject(demand, eligibility.SubjectRole)
		if subject != nil && ((eligibility.SubjectID != "" && eligibility.SubjectID == subject.ID) || (eligibility.Group != nil && policyContainsGroup(subject, *eligibility.Group))) {
			return true
		}
	}
	return false
}

func policyScopeValue(scope Scope, demand Demand, payer string) (string, bool, error) {
	var value string
	switch scope.Kind {
	case "tenant":
		value = demand.Context.TenantID
	case "account":
		value = payer
	case "principal":
		value = demand.Principal.ID
	case "actor":
		if demand.Actor == nil {
			return "", false, nil
		}
		value = demand.Actor.ID
	case "resource":
		value = policyKey(demand.Target.Provider, demand.Target.ResourceID)
	case "pool":
		if demand.Target.PoolID == "" {
			return "", false, policyDenied(ReasonUnsupportedTarget, "a capacity pool is required by the matched policy")
		}
		value = demand.Target.PoolID
	case "group":
		if !policyContainsGroup(policySubject(demand, scope.SubjectRole), *scope.Group) {
			return "", false, nil
		}
		return policyKey(scope.Group.Source, scope.Group.ID), true, nil
	}
	compare := value
	if scope.Kind == "resource" {
		compare = demand.Target.ResourceID
	}
	if scope.ID != "" && scope.ID != compare {
		return "", false, nil
	}
	return value, true, nil
}

func policyMeterDemand(meter string, bounds Vector, meters map[string]Meter) (int64, error) {
	quantity, ok := bounds[meter]
	if !ok {
		return 0, policyDenied(ReasonUnsupportedMeter, "matched meter has no bounded exposure: "+meter)
	}
	if (meters[meter].Unit == "requests" || meters[meter].Unit == "calls") && quantity == 0 {
		return 0, policyDenied(ReasonUnsupportedMeter, "requests/calls require a positive attempt bound")
	}
	return quantity, nil
}

// Resolve compiles trusted facts into all simultaneous constraints. It does not
// read balances, choose another payer after dispatch, or perform provider calls.
func (c *CompiledPolicy) Resolve(demand Demand, now time.Time) (Plan, error) {
	if err := ValidateDemand(demand); err != nil {
		return Plan{}, err
	}
	return c.resolveValidated(demand, now)
}

func (c *CompiledPolicy) resolveValidated(demand Demand, now time.Time) (Plan, error) {
	if err := c.checkResolveFreshness(demand, now); err != nil {
		return Plan{}, err
	}
	payer, err := c.selectFundingAccount(demand)
	if err != nil {
		return Plan{}, err
	}
	if err := c.checkBoundsMeters(demand.Bounds); err != nil {
		return Plan{}, err
	}
	for id := range demand.TokenBoundGroups {
		m := c.policy.Meters[id]
		if m.Unit != "tokens" || !m.Billable {
			return Plan{}, policyDenied(ReasonUnsupportedMeter, "shared token bounds require billable token meters")
		}
	}
	plan := Plan{
		Policy:      c.ref,
		PayerID:     payer.ID,
		Bounds:      CloneVector(demand.Bounds),
		Meters:      maps.Clone(c.policy.Meters),
		DiscountID:  demand.DiscountID,
		DiscountNum: demand.DiscountNum,
		DiscountDen: demand.DiscountDen,
	}
	selected, grossMoney, err := c.resolvePriceBook(demand, payer.ID, &plan, now)
	if err != nil {
		return Plan{}, err
	}
	if err := c.resolvePolicyBudgets(demand, payer.ID, &plan, now); err != nil {
		return Plan{}, err
	}
	if err := c.resolveDraws(demand, &plan, selected, grossMoney, now); err != nil {
		return Plan{}, err
	}
	if err := c.resolveRatesAndConcurrency(demand, payer.ID, &plan); err != nil {
		return Plan{}, err
	}
	if len(plan.Budgets)+len(plan.Rates)+len(plan.Concurrency) == 0 {
		return Plan{}, policyDenied(ReasonNoMatchingControls, "protected demand matches no quota control")
	}
	return plan, nil
}

func (c *CompiledPolicy) checkResolveFreshness(demand Demand, now time.Time) error {
	policy := &c.policy
	if demand.Context.TenantID != policy.TenantID {
		return policyDenied(ReasonTenantMismatch, "demand crosses policy tenant")
	}
	if now.Before(policy.EffectiveAt) || (!policy.ExpiresAt.IsZero() && !now.Before(policy.ExpiresAt)) {
		return policyDenied(ReasonPolicyNotEffective, "policy is not effective at admission")
	}
	if !membershipValidAt(demand.Principal.Membership, now) {
		return policyDenied(ReasonMembershipInvalid, "subject membership is stale or not yet valid")
	}
	if demand.Actor != nil && !membershipValidAt(demand.Actor.Membership, now) {
		return policyDenied(ReasonMembershipInvalid, "subject membership is stale or not yet valid")
	}
	return nil
}

func (c *CompiledPolicy) selectFundingAccount(demand Demand) (*Account, error) {
	var payer *Account
	ambiguous := false
	for i := range c.policy.Accounts {
		account := &c.policy.Accounts[i]
		if !policyEligible(*account, demand) {
			continue
		}
		if demand.FundingAccountID != "" {
			if account.ID == demand.FundingAccountID {
				return account, nil
			}
			continue
		}
		if payer == nil || account.Priority > payer.Priority {
			payer = account
			ambiguous = false
		} else if account.Priority == payer.Priority {
			ambiguous = true
		}
	}
	if payer == nil {
		return nil, policyDenied(ReasonFundingUnavailable, "no eligible funding account")
	}
	if ambiguous {
		return nil, policyDenied(ReasonFundingAmbiguous, "equal funding priorities require an explicit eligible selection")
	}
	return payer, nil
}

func (c *CompiledPolicy) checkBoundsMeters(bounds Vector) error {
	for id, quantity := range bounds {
		meter, ok := c.policy.Meters[id]
		if !ok || meter.Unit == "money" {
			return policyDenied(ReasonUnsupportedMeter, "bounds require known raw meters: "+id)
		}
		if (meter.Unit == "requests" || meter.Unit == "calls") && quantity == 0 {
			return policyDenied(ReasonUnsupportedMeter, "requests/calls require a positive attempt bound")
		}
	}
	return nil
}

func (c *CompiledPolicy) resolvePriceBook(demand Demand, payerID string, plan *Plan, now time.Time) (*PriceBook, Vector, error) {
	var selected *PriceBook
	for i := range c.policy.PriceBooks {
		book := &c.policy.PriceBooks[i]
		if !policyMatches(book.Match, demand.Target) {
			continue
		}
		if selected != nil {
			return nil, nil, policyDenied(ReasonPriceBookAmbiguous, "more than one price book matches the native target")
		}
		selected = book
	}
	moneyMeters, err := c.matchedMoneyMeters(demand, payerID)
	if err != nil {
		return nil, nil, err
	}
	if len(moneyMeters) > 0 && selected == nil {
		return nil, nil, policyDenied(ReasonUnpricedMeter, "money controls require a matching versioned price book")
	}
	if selected == nil {
		return nil, nil, nil
	}
	if err := c.checkPriceBookCoverage(selected, moneyMeters, demand.Bounds); err != nil {
		return nil, nil, err
	}
	if plan.DiscountDen == 0 {
		if active := activeContractDiscount(selected.Discounts, now); active != nil {
			plan.Discount = active
			plan.DiscountID = active.ID
			plan.DiscountNum = 10000 - active.PercentBasisPoints
			plan.DiscountDen = 10000
		}
	}
	netMoney, grossMoney, err := priceUsageGrossAndNet(demand.Bounds, selected.Prices, c.policy.Meters, plan.DiscountNum, plan.DiscountDen, demand.TokenBoundGroups)
	if err != nil {
		// A known price larger than the ledger can represent must never use
		// the opt-in exception for missing prices.
		if errors.Is(err, ErrQuantityOverflow) {
			return nil, nil, policyDenied(ReasonQuantityOverflow, err.Error())
		}
		tolerant, firstDeny := drawsPriceTolerance(demand.Budgets)
		if len(moneyMeters) > 0 || !(tolerant || firstDeny != "") {
			return nil, nil, policyDenied(ReasonUnpricedMeter, err.Error())
		}
		if !tolerant {
			return nil, nil, drawDenied(ReasonUnpricedMeter, err.Error(), firstDeny)
		}
		return nil, nil, nil
	}
	for meter, quantity := range netMoney {
		plan.Bounds[meter] = quantity
	}
	plan.Prices = slices.Clone(selected.Prices)
	plan.PriceBookID = selected.ID
	plan.PriceBookRevision = selected.Revision
	return selected, grossMoney, nil
}

func (c *CompiledPolicy) matchedMoneyMeters(demand Demand, payerID string) (map[string]bool, error) {
	if !c.hasMoneyRule {
		return nil, nil
	}
	var moneyMeters map[string]bool
	for _, rule := range c.policy.Budgets {
		if c.policy.Meters[rule.MeterID].Unit != "money" || !policyMatches(rule.Match, demand.Target) {
			continue
		}
		_, applies, err := policyScopeValue(rule.Scope, demand, payerID)
		if err != nil {
			return nil, err
		}
		if applies {
			if moneyMeters == nil {
				moneyMeters = map[string]bool{}
			}
			moneyMeters[rule.MeterID] = true
		}
	}
	for _, rule := range c.policy.Rates {
		if c.policy.Meters[rule.MeterID].Unit != "money" || !policyMatches(rule.Match, demand.Target) {
			continue
		}
		_, applies, err := policyScopeValue(rule.Scope, demand, payerID)
		if err != nil {
			return nil, err
		}
		if applies {
			if moneyMeters == nil {
				moneyMeters = map[string]bool{}
			}
			moneyMeters[rule.MeterID] = true
		}
	}
	return moneyMeters, nil
}

func (c *CompiledPolicy) checkPriceBookCoverage(selected *PriceBook, moneyMeters map[string]bool, bounds Vector) error {
	if len(moneyMeters) == 0 {
		for _, price := range selected.Prices {
			if _, known := bounds[price.MeterID]; !known {
				return policyDenied(ReasonUnsupportedMeter, "price input has no bounded exposure: "+price.MeterID)
			}
		}
		return nil
	}
	coverage := make(map[string]map[string]bool, len(moneyMeters))
	for _, price := range selected.Prices {
		if _, known := bounds[price.MeterID]; !known {
			return policyDenied(ReasonUnsupportedMeter, "price input has no bounded exposure: "+price.MeterID)
		}
		if coverage[price.MoneyMeterID] == nil {
			coverage[price.MoneyMeterID] = map[string]bool{}
		}
		coverage[price.MoneyMeterID][price.MeterID] = true
	}
	for money := range moneyMeters {
		if coverage[money] == nil {
			return policyDenied(ReasonUnpricedMeter, "price book does not price the required currency/money meter")
		}
		for raw := range bounds {
			if c.policy.Meters[raw].Billable && !coverage[money][raw] {
				return policyDenied(ReasonUnpricedMeter, "billable meter is missing an explicit price: "+raw)
			}
		}
	}
	return nil
}

func (c *CompiledPolicy) resolvePolicyBudgets(demand Demand, payerID string, plan *Plan, now time.Time) error {
	for i, rule := range c.policy.Budgets {
		if !policyMatches(rule.Match, demand.Target) {
			continue
		}
		scope, applies, err := policyScopeValue(rule.Scope, demand, payerID)
		if err != nil {
			return err
		}
		if !applies {
			continue
		}
		quantity, err := policyMeterDemand(rule.MeterID, plan.Bounds, c.policy.Meters)
		if err != nil {
			return err
		}
		window, err := rule.Period.Resolve(now)
		if err != nil {
			return policyDenied(ReasonPeriodInactive, err.Error())
		}
		limit := rule.Limit
		if rule.Population != nil {
			limit = rule.Population.Count * rule.Population.PerMember
			if rule.Population.ObservedAt.After(now) {
				return policyDenied(ReasonPopulationInvalid, "allocation population snapshot is not yet valid")
			}
		}
		lineage := c.ruleLineage(i, "budget", rule.ID)
		var key string
		var rollingPeriod *Period
		if rule.Period.Kind == "rolling" {
			key = policyKey(lineage, scope, "rolling")
			p := rule.Period
			rollingPeriod = &p
		} else {
			key = policyKey(lineage, scope, window.Start.UTC().Format(time.RFC3339Nano), window.End.UTC().Format(time.RFC3339Nano))
		}
		plan.Budgets = append(plan.Budgets, BudgetLimit{Key: key, LineageKey: lineage, Shape: c.lineages[lineage], RuleID: rule.ID, MeterID: rule.MeterID, Window: window, Period: rollingPeriod, Limit: limit, Demand: quantity})
	}
	return nil
}

func (c *CompiledPolicy) resolveRatesAndConcurrency(demand Demand, payerID string, plan *Plan) error {
	for i, rule := range c.policy.Rates {
		if !policyMatches(rule.Match, demand.Target) {
			continue
		}
		scope, applies, err := policyScopeValue(rule.Scope, demand, payerID)
		if err != nil {
			return err
		}
		if !applies {
			continue
		}
		quantity, err := policyMeterDemand(rule.MeterID, plan.Bounds, c.policy.Meters)
		if err != nil {
			return err
		}
		lineage := c.ruleLineage(i, "rate", rule.ID)
		plan.Rates = append(plan.Rates, RateLimit{Key: policyKey(lineage, scope), LineageKey: lineage, Shape: c.lineages[lineage], RuleID: rule.ID, MeterID: rule.MeterID, Rate: rule.Rate, Interval: rule.Interval, Burst: rule.Burst, Demand: quantity})
	}
	for i, rule := range c.policy.Concurrency {
		if !policyMatches(rule.Match, demand.Target) {
			continue
		}
		scope, applies, err := policyScopeValue(rule.Scope, demand, payerID)
		if err != nil {
			return err
		}
		if !applies {
			continue
		}
		lineage := c.ruleLineage(i, "concurrency", rule.ID)
		plan.Concurrency = append(plan.Concurrency, ConcurrencyLimit{Key: policyKey(lineage, scope), LineageKey: lineage, Shape: c.lineages[lineage], RuleID: rule.ID, Limit: rule.Limit, Demand: 1})
	}
	return nil
}

func (c *CompiledPolicy) ruleLineage(index int, kind, ruleID string) string {
	switch kind {
	case "budget":
		if index < len(c.budgetLineages) {
			return c.budgetLineages[index]
		}
	case "rate":
		if index < len(c.rateLineages) {
			return c.rateLineages[index]
		}
	case "concurrency":
		if index < len(c.concLineages) {
			return c.concLineages[index]
		}
	}
	return policyLineage(c.policy.ID, kind, ruleID)
}

func (c *CompiledPolicy) preResolveValidAt(demand Demand, plan Plan, resolveErr error, resolveNow, txNow time.Time) bool {
	if txNow.Equal(resolveNow) {
		return true
	}
	if resolveErr != nil || c.hasPopulationBudget {
		return false
	}
	// A transaction retry can cross a discount start or expiry even if the
	// budget window and policy head remain unchanged. Reprice only when a
	// boundary separates the two samples, including a backwards clock step.
	if bounds := c.discountBoundaries; len(bounds) > 0 && demand.DiscountDen == 0 {
		lo, hi := resolveNow, txNow
		if hi.Before(lo) {
			lo, hi = hi, lo
		}
		i := sort.Search(len(bounds), func(i int) bool { return bounds[i].After(lo) })
		if i < len(bounds) && !hi.Before(bounds[i]) {
			return false
		}
	}
	if err := c.checkResolveFreshness(demand, txNow); err != nil {
		return false
	}
	for i := range plan.Budgets {
		b := &plan.Budgets[i]
		if b.isRolling() {
			gran, _, err := rollingGranularity(*b.Period)
			if err != nil || txNow.Before(b.Window.End.Add(-gran)) || !txNow.Before(b.Window.End) {
				return false
			}
			continue
		}
		if txNow.Before(b.Window.Start) || !txNow.Before(b.Window.End) {
			return false
		}
	}
	return true
}

func validateAndNormalizeContractDiscounts(discounts []ContractDiscount) error {
	if len(discounts) > 64 {
		return fmt.Errorf("price book takes at most 64 contract discounts")
	}
	seenIDs := map[string]bool{}
	for i := range discounts {
		d := &discounts[i]
		if policyText(d.ID, false) != nil || seenIDs[d.ID] {
			return fmt.Errorf("contract discount requires a unique bounded identity")
		}
		seenIDs[d.ID] = true
		if d.PercentBasisPoints < 1 || d.PercentBasisPoints > 10000 {
			return fmt.Errorf("contract discount percent_basis_points must be between 1 and 10000")
		}
		if d.EffectiveFrom.IsZero() || !validAccountingTime(d.EffectiveFrom.UTC()) {
			return fmt.Errorf("contract discount requires a valid UTC effective_from")
		}
		d.EffectiveFrom = d.EffectiveFrom.UTC()
		if d.EffectiveUntil != nil {
			u := d.EffectiveUntil.UTC()
			if !validAccountingTime(u) || !u.After(d.EffectiveFrom) {
				return fmt.Errorf("contract discount effective_until must be after effective_from")
			}
			d.EffectiveUntil = &u
		}
		if policyText(d.Note, true) != nil {
			return fmt.Errorf("contract discount note must be bounded printable text")
		}
		for j := 0; j < i; j++ {
			prev := discounts[j]
			overlaps := (d.EffectiveUntil == nil || prev.EffectiveFrom.Before(*d.EffectiveUntil)) &&
				(prev.EffectiveUntil == nil || d.EffectiveFrom.Before(*prev.EffectiveUntil))
			if overlaps {
				return fmt.Errorf("contract discount windows %q and %q overlap", prev.ID, d.ID)
			}
		}
	}
	return nil
}

func activeContractDiscount(discounts []ContractDiscount, now time.Time) *ContractDiscount {
	if len(discounts) == 0 || now.IsZero() {
		return nil
	}
	at := now.UTC()
	for _, d := range discounts {
		from := d.EffectiveFrom.UTC()
		if at.Before(from) {
			continue
		}
		if d.EffectiveUntil != nil && !at.Before(d.EffectiveUntil.UTC()) {
			continue
		}
		out := ContractDiscount{
			ID:                 d.ID,
			PercentBasisPoints: d.PercentBasisPoints,
			EffectiveFrom:      from,
			Note:               d.Note,
		}
		if d.EffectiveUntil != nil {
			u := d.EffectiveUntil.UTC()
			out.EffectiveUntil = &u
		}
		return &out
	}
	return nil
}
