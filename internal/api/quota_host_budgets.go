package api

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

var budgetLabelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// BudgetSource supplies a tenant's validated budget tree to the quota host.
type BudgetSource interface {
	Tree(ctx context.Context, tenant string) (*budgets.Tree, error)
}

// budgetCacheTTL bounds how long a replica keeps a tenant's budgets. A write
// on this replica invalidates its own cache at once; other replicas see the
// change within this interval.
const budgetCacheTTL = 5 * time.Second

// budgetStaleGrace is how long a cached tree may be used after a failed
// refresh. Past it the host refuses requests that could draw from a budget.
const budgetStaleGrace = 30 * time.Second

// BudgetCache is the registry-backed BudgetSource. It fails closed: a
// record that does not decode or a tree that does not validate is an error,
// never a partial tree.
type BudgetCache struct {
	Store resources.Store
	TTL   time.Duration
	Now   func() time.Time

	mu      sync.Mutex
	entries map[string]*budgetEntry
}

type budgetEntry struct {
	at   time.Time
	tree *budgets.Tree
}

func (c *BudgetCache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Invalidate replaces the tenant snapshot, including any cold read in flight.
func (c *BudgetCache) Invalidate(tenant string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]*budgetEntry{}
	}
	c.entries[tenant] = &budgetEntry{}
}

// LoadAll reads and validates the tenant's budgets straight from the store.
func LoadBudgets(ctx context.Context, store resources.Store, tenant string) ([]budgets.Budget, error) {
	records, err := store.List(ctx, tenant, budgets.Kind)
	if err != nil {
		return nil, err
	}
	out := make([]budgets.Budget, 0, len(records))
	for _, rec := range records {
		if rec.TenantID != tenant || rec.Kind != budgets.Kind {
			continue
		}
		b, err := budgets.Decode(rec.ID, rec.Spec)
		if err == nil {
			err = b.Validate()
		}
		if err != nil {
			return nil, fmt.Errorf("saved budget %q: %w: %v", rec.ID, errBudgetInvalid, err)
		}
		out = append(out, b)
	}
	return out, nil
}

// Tree returns the tenant's budget tree, refreshing it when older than TTL.
func (c *BudgetCache) Tree(ctx context.Context, tenant string) (*budgets.Tree, error) {
	ttl := c.TTL
	if ttl <= 0 {
		ttl = budgetCacheTTL
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		now := c.now()
		c.mu.Lock()
		entry := c.entries[tenant]
		c.mu.Unlock()
		if entry != nil && entry.tree != nil && now.Sub(entry.at) < ttl {
			return entry.tree, nil
		}

		all, err := LoadBudgets(ctx, c.Store, tenant)
		var tree *budgets.Tree
		if err == nil {
			if tree, err = budgets.NewTree(all); err != nil {
				err = fmt.Errorf("%w: %v", errBudgetInvalid, err)
			}
		}
		checkedAt := c.now()
		c.mu.Lock()
		if c.entries[tenant] != entry {
			// A write invalidated this snapshot, or another reader replaced
			// it. Read the current generation before returning a decision.
			c.mu.Unlock()
			continue
		}
		if err == nil || errors.Is(err, errBudgetInvalid) {
			if c.entries == nil {
				c.entries = map[string]*budgetEntry{}
			}
			// An invalid tree retires the previous verified snapshot. A
			// subsequent store outage cannot make those old limits valid again.
			c.entries[tenant] = &budgetEntry{at: now, tree: tree}
		} else if entry != nil && entry.tree != nil && checkedAt.Sub(entry.at) < ttl+budgetStaleGrace {
			c.mu.Unlock()
			log.Warn().Err(err).Str("tenant", tenant).Msg("budget refresh failed; using the previous tree briefly")
			return entry.tree, nil
		}
		c.mu.Unlock()
		return tree, err
	}
}

// SetBudgets attaches the budget source. Call it before serving.
func (h *QuotaHost) SetBudgets(source BudgetSource) {
	if h != nil {
		h.budgets = source
	}
}

// SetBudgetAdjustments attaches the budget adjustment source. Call it before serving.
func (h *QuotaHost) SetBudgetAdjustments(src AdjustmentSource) {
	if h == nil {
		return
	}
	h.adjustmentsMu.Lock()
	defer h.adjustmentsMu.Unlock()
	if !quotaInterfacePresent(src) {
		h.adjustments = nil
		return
	}
	h.adjustments = src
}

func (h *QuotaHost) budgetAdjustments() AdjustmentSource {
	if h == nil {
		return nil
	}
	h.adjustmentsMu.RLock()
	defer h.adjustmentsMu.RUnlock()
	return h.adjustments
}

func (h *QuotaHost) now() time.Time {
	if h != nil && h.clock != nil {
		return h.clock().UTC()
	}
	return time.Now().UTC()
}

// AttachBudgets connects the handler's budget cache and adjustment cache to the quota host.
func (h *ConnectedHandler) AttachBudgets() {
	if h != nil && h.Quota != nil {
		h.Quota.SetBudgets(h.budgetCache())
	}
	h.AttachBudgetAdjustments()
}

func (h *ConnectedHandler) budgetCache() *BudgetCache {
	h.budgetMu.Lock()
	defer h.budgetMu.Unlock()
	if h.budgetSrc == nil {
		h.budgetSrc = &BudgetCache{Store: h.Store}
	}
	return h.budgetSrc
}

// moneyScale finds the scale of the policy's money meters in a currency. The
// bool is false when the policy has none; the error is set when its money
// meters in the currency disagree on scale (their amounts cannot be summed).
func moneyScale(meters map[string]quotaplex.Meter, currency string) (uint8, bool, error) {
	found, scale := false, uint8(0)
	for _, m := range meters {
		if m.Unit != "money" || m.Currency != currency {
			continue
		}
		if found && m.Scale != scale {
			return 0, true, fmt.Errorf("the quota policy has %s money meters of different scales", currency)
		}
		found, scale = true, m.Scale
	}
	return scale, found, nil
}

// budgetDrawScale is the scale a budget's draw uses under the policy.
func budgetDrawScale(b budgets.Budget, meters map[string]quotaplex.Meter) (uint8, error) {
	if b.EffectiveUnit() != budgets.UnitCost {
		return 0, nil
	}
	currency := b.EffectiveCurrency()
	scale, found, err := moneyScale(meters, currency)
	if err != nil {
		return 0, err
	}
	if !found {
		// No money meter: the engine denies the draw by name. Use the
		// maximum fractional precision across windows so every limit parses.
		var maxFrac uint8
		for _, ws := range b.EffectiveWindows() {
			_, frac, _ := strings.Cut(ws.Limit.Amount, ".")
			if uint8(len(frac)) > maxFrac {
				maxFrac = uint8(len(frac))
			}
		}
		return maxFrac, nil
	}
	return scale, nil
}

// budgetDraws is the outcome of resolving a request's budgets.
type budgetDraws struct {
	Draws   []quotaplex.BudgetDraw
	Matches []budgets.Match
	Skipped []budgets.Match
	Facts   budgets.Facts
	// Plane is the plane of the request the draws were resolved for.
	Plane string
}

// budgetFacts builds the matching facts from verified inputs only: the token's
// principal and groups, the verified actor, the access-point-resolved client
// and the access point's administrator-set project.
func budgetFacts(principal quotaplex.Subject, actor *quotaplex.Subject, identity *models.WIFIdentity, target quotaplex.Target, project string) budgets.Facts {
	return budgetFactsWithModel(principal, actor, identity, target, project, "")
}

func budgetFactsWithModel(principal quotaplex.Subject, actor *quotaplex.Subject, identity *models.WIFIdentity, target quotaplex.Target, project, model string) budgets.Facts {
	f := budgets.Facts{
		Groups:        principal.Membership.Groups,
		PrincipalID:   principal.ID,
		ClientID:      target.ClientID,
		AccessPointID: target.AccessPointID,
		Project:       project,
		Provider:      target.Provider,
		Model:         model,
	}
	if target.Plane == budgets.PlaneModels && target.ResourceID != "" {
		f.SurfaceID = target.ResourceID
	}
	if actor != nil {
		f.AgentIDs = append(f.AgentIDs, actor.ID)
		if len(actor.Membership.Groups) > 0 {
			f.ActorGroups = append([]quotaplex.GroupRef(nil), actor.Membership.Groups...)
		}
	} else if identity != nil && !identity.IsWorkforce {
		// A workload principal acting as itself is an agent.
		f.AgentIDs = append(f.AgentIDs, principal.ID)
	}
	return f
}

func budgetPartitionScopeKey(b budgets.Budget, facts budgets.Facts) (string, error) {
	switch b.EffectivePartition() {
	case budgets.PartitionShared:
		return "", nil
	case budgets.PartitionPerPrincipal:
		if facts.PrincipalID == "" {
			return "", fmt.Errorf("budget %q is partitioned per_principal and requires a principal identity", b.ID)
		}
		if strings.HasPrefix(facts.PrincipalID, "principal:") {
			return facts.PrincipalID, nil
		}
		return "principal:" + facts.PrincipalID, nil
	case budgets.PartitionPerActor:
		if len(facts.AgentIDs) == 0 || facts.AgentIDs[0] == "" {
			return "", fmt.Errorf("budget %q is partitioned per_actor and requires an agent caller or delegated actor", b.ID)
		}
		if strings.HasPrefix(facts.AgentIDs[0], "actor:") {
			return facts.AgentIDs[0], nil
		}
		return "actor:" + facts.AgentIDs[0], nil
	default:
		return "", fmt.Errorf("budget %q has unsupported partition %q", b.ID, b.Partition)
	}
}

func normalizeBudgetScopeKey(b budgets.Budget, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("partition scope_key is required")
	}
	switch b.EffectivePartition() {
	case budgets.PartitionPerPrincipal:
		if strings.HasPrefix(raw, "actor:") {
			return "", fmt.Errorf("budget %q is partitioned per_principal; scope_key must use principal:<id> or <id>", b.ID)
		}
		if strings.HasPrefix(raw, "principal:") {
			if len(raw) <= len("principal:") {
				return "", fmt.Errorf("principal scope_key requires a non-empty subject")
			}
			return raw, nil
		}
		return "principal:" + raw, nil
	case budgets.PartitionPerActor:
		if strings.HasPrefix(raw, "principal:") {
			return "", fmt.Errorf("budget %q is partitioned per_actor; scope_key must use actor:<id> or <id>", b.ID)
		}
		if strings.HasPrefix(raw, "actor:") {
			if len(raw) <= len("actor:") {
				return "", fmt.Errorf("actor scope_key requires a non-empty actor id")
			}
			return raw, nil
		}
		return "actor:" + raw, nil
	default:
		return "", fmt.Errorf("budget %q is not partitioned", b.ID)
	}
}

// resolveBudgets turns the request's verified facts into draws. With no
// budget source, or no budget the request matches, it returns none. Which
// budgets count the plane is Budget.Applies: a cost budget draws from a tool
// call only when it sets include_tool_calls, and from an agent call only when
// it sets include_agent_calls, so a budget that has not opted in is skipped
// before OverrideGroup precedence competition. The draw itself does not depend
// on the plane: QuotaPlex sums the money meters the matching price book gives
// the call, and denies the draw when there is no such price.
//
// A deployment action (deployment true) draws only from request budgets: a
// cost budget's include_tool_calls never charges or refuses a deployment.
func (h *QuotaHost) resolveBudgets(ctx context.Context, tenantID string, tenant quotaTenant, facts budgets.Facts, plane string, deployment bool) (budgetDraws, error) {
	out := budgetDraws{Facts: facts, Plane: plane}
	if h.budgets == nil {
		return out, nil
	}
	tree, err := h.budgets.Tree(ctx, tenantID)
	if err != nil {
		log.Error().Err(err).Str("tenant", tenantID).Msg("budgets unavailable")
		return out, quotaStatus(503, "QUOTA_BUDGETS_UNAVAILABLE", "tenant budgets cannot be verified")
	}
	matches, skipped, err := tree.ResolveStrictForPlane(facts, plane, deployment)
	if err != nil {
		return out, quotaStatus(409, "QUOTA_BUDGET_AMBIGUOUS", err.Error())
	}
	out.Skipped = append(out.Skipped, skipped...)
	meters := tenant.policy.Policy().Meters
	adjSrc := h.budgetAdjustments()
	now := h.now()
	for _, m := range matches {
		scopeKey, err := budgetPartitionScopeKey(m.Budget, facts)
		if err != nil {
			return out, quotaStatus(403, "QUOTA_BUDGET_ACTOR_REQUIRED", err.Error())
		}
		scale, err := budgetDrawScale(m.Budget, meters)
		if err != nil {
			return out, quotaStatus(503, "QUOTA_BUDGET_UNUSABLE", "a budget cannot be enforced under the quota policy")
		}
		draws, err := m.Budget.Draws(scale, scopeKey)
		if err != nil {
			return out, quotaStatus(503, "QUOTA_BUDGET_UNUSABLE", "a budget cannot be enforced under the quota policy")
		}
		// Only partitioned budgets accept per-principal / per-actor adjustments;
		// unpartitioned parent budgets keep their configured limits untouched.
		if m.Budget.IsPartitioned() && adjSrc != nil && scopeKey != "" {
			var adjs []*budgets.Adjustment
			if m.Budget.OverrideGroup != "" {
				grpAdj, found, gerr := adjSrc.Get(ctx, tenantID, budgets.AdjustmentTargetOverrideGroup, m.Budget.OverrideGroup, scopeKey)
				if gerr != nil {
					log.Error().Err(gerr).Str("tenant", tenantID).Str("override_group", m.Budget.OverrideGroup).Msg("budget override_group adjustments unavailable")
					return out, quotaStatus(503, "QUOTA_BUDGETS_UNAVAILABLE", "tenant budget adjustments cannot be verified")
				}
				if found && grpAdj != nil {
					adjs = append(adjs, grpAdj)
				}
			}
			budAdj, found, berr := adjSrc.Get(ctx, tenantID, budgets.AdjustmentTargetBudget, m.ID, scopeKey)
			if berr != nil {
				log.Error().Err(berr).Str("tenant", tenantID).Str("budget_id", m.ID).Msg("budget adjustments unavailable")
				return out, quotaStatus(503, "QUOTA_BUDGETS_UNAVAILABLE", "tenant budget adjustments cannot be verified")
			}
			if found && budAdj != nil {
				adjs = append(adjs, budAdj)
			}
			if len(adjs) > 0 {
				adjusted, _, aerr := budgets.ApplyAdjustments(draws, m.Budget, scale, facts.Model, now, adjs...)
				if aerr != nil {
					log.Error().Err(aerr).Str("tenant", tenantID).Str("budget_id", m.ID).Msg("budget adjustments invalid")
					return out, quotaStatus(503, "QUOTA_BUDGETS_UNAVAILABLE", "tenant budget adjustments cannot be verified")
				}
				draws = adjusted
			}
		}
		out.Draws = append(out.Draws, draws...)
		out.Matches = append(out.Matches, m)
	}
	maxDraws := quotaplex.MaxDrawsPerDemand
	if h.MaxBudgetDraws > 0 {
		maxDraws = h.MaxBudgetDraws
	}
	if len(out.Draws) > maxDraws {
		return out, quotaStatus(403, "QUOTA_BUDGET_TOO_MANY", "the caller belongs to too many budget windows")
	}
	sort.Slice(out.Draws, func(i, j int) bool {
		if out.Draws[i].ID != out.Draws[j].ID {
			return out.Draws[i].ID < out.Draws[j].ID
		}
		if out.Draws[i].WindowID != out.Draws[j].WindowID {
			return out.Draws[i].WindowID < out.Draws[j].WindowID
		}
		return out.Draws[i].ScopeKey < out.Draws[j].ScopeKey
	})
	return out, nil
}

// budgetAdmissionError renders a denial that a tenant budget caused. A caller
// that is a direct member of the budget learns its name and remaining
// allowance; a caller that reaches it only through a child budget learns only
// the child's name; anything else gets the generic quota message.
func (h *QuotaHost) budgetAdmissionError(ctx context.Context, tenant quotaTenant, tenantID string, denied *quotaplex.AdmissionDenied, bd budgetDraws) error {
	base := quotaAdmissionError(denied).(*execution.StatusError)
	id := denied.Decision.BudgetID
	if id == "" {
		return base
	}
	var match *budgets.Match
	for i := range bd.Matches {
		if bd.Matches[i].ID == id {
			match = &bd.Matches[i]
		}
	}
	if match == nil {
		return base
	}
	switch denied.Decision.Reason {
	case quotaplex.ReasonUnpricedMeter, quotaplex.ReasonBudgetCostUnknown:
		base.Status, base.Code = 403, "QUOTA_BUDGET_COST_UNKNOWN"
	case quotaplex.ReasonUnsupportedMeter:
		base.Status, base.Code = 403, "QUOTA_BUDGET_UNSUPPORTED_OPERATION"
	}
	if !match.Direct {
		child := match.ViaChild
		for _, m := range bd.Matches {
			if m.ID == child {
				child = m.Budget.Name()
			}
		}
		switch denied.Decision.Reason {
		case quotaplex.ReasonBudgetExhausted:
			base.Message = fmt.Sprintf("a budget above %q is exhausted", child)
		default:
			base.Message = fmt.Sprintf("a budget above %q cannot account for this request", child)
		}
		return base
	}
	name := fmt.Sprintf("%q (%s)", match.Budget.Name(), match.ID)
	switch denied.Decision.Reason {
	case quotaplex.ReasonBudgetExhausted:
		base.Message = fmt.Sprintf("budget %s is exhausted", name)
		if remaining, ok := h.budgetRemaining(ctx, tenant, tenantID, match.Budget, bd); ok {
			base.Message += "; remaining " + remaining
		}
		if denied.Decision.RetryAfter > 0 {
			rounded := denied.Decision.RetryAfter.Round(time.Second)
			if rounded < time.Second {
				rounded = time.Second
			}
			base.Message += fmt.Sprintf("; the window resets in %s", rounded)
		}
	case quotaplex.ReasonUnpricedMeter, quotaplex.ReasonBudgetCostUnknown:
		what := "this model has"
		switch bd.Plane {
		case budgets.PlaneTools:
			what = "this tool call has"
		case budgets.PlaneAgents:
			what = "this agent call has"
		case budgets.PlaneSkills:
			what = "this skill call has"
		}
		base.Message = fmt.Sprintf("budget %s is a cost budget and %s no price, so the request cannot be costed", name, what)
	case "unsupported_meter":
		base.Message = fmt.Sprintf("budget %s counts %s, which this operation cannot meter", name, match.Budget.EffectiveUnit())
	}
	return base
}

func (h *QuotaHost) budgetRemaining(ctx context.Context, tenant quotaTenant, tenantID string, b budgets.Budget, bd budgetDraws) (string, bool) {
	now := h.now()
	var bestAvail int64
	var bestScale uint8
	var bestWindowID string
	found := false
	for _, d := range bd.Draws {
		if d.ID != b.ID {
			continue
		}
		bal, err := tenant.engine.DrawBalance(ctx, tenantID, d, now)
		if err != nil {
			return "", false
		}
		if !found || bal.Available < bestAvail {
			found = true
			bestAvail = bal.Available
			bestScale = d.Scale
			bestWindowID = d.WindowID
		}
	}
	if !found {
		return "", false
	}
	txt := budgetAmountText(b, bestAvail, bestScale)
	if bestWindowID != "" {
		txt += " (" + bestWindowID + ")"
	}
	return txt, true
}

func budgetAmountText(b budgets.Budget, v int64, scale uint8) string {
	if v < 0 {
		v = 0
	}
	if b.EffectiveUnit() == budgets.UnitCost {
		return budgets.FormatAmount(v, scale) + " " + b.EffectiveCurrency()
	}
	return budgets.FormatAmount(v, 0) + " " + b.EffectiveUnit()
}

// errBudgetInvalid marks saved budgets that do not validate; the cache never
// serves a previous tree past one.
var errBudgetInvalid = errors.New("invalid")
