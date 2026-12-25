package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/flight"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

// BudgetSource supplies a tenant's validated budget tree to the quota host.
type BudgetSource interface {
	Tree(ctx context.Context, tenant string) (*budgets.Tree, error)
}

// budgetCacheTTL bounds how long a replica keeps a tenant's budgets. A write
// on this replica invalidates its own cache at once; other replicas see the
// change within this interval.
const budgetCacheTTL = 5 * time.Second

// budgetReadTimeout ends a read that callers share. No caller can end it,
// because others may wait for the same result.
const budgetReadTimeout = 10 * time.Second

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

// LoadBudgets reads and validates the tenant's budgets straight from the
// store. One unreadable budget fails the whole read: which calls it covers is
// part of what cannot be read.
func LoadBudgets(ctx context.Context, store resources.Store, tenant string) ([]budgets.Budget, error) {
	all, unreadable, err := readBudgets(ctx, store, tenant)
	if err != nil {
		return nil, err
	}
	if len(unreadable) > 0 {
		return nil, unreadable[0]
	}
	return all, nil
}

// unreadableBudget is a saved budget that this release cannot decode or that
// does not validate, such as one with a field from a newer release.
type unreadableBudget struct {
	ID    string
	Cause error
}

func (u unreadableBudget) Error() string {
	return fmt.Sprintf("saved budget %q: %v: %v", u.ID, errBudgetInvalid, u.Cause)
}

func (u unreadableBudget) Unwrap() error { return errBudgetInvalid }

// readBudgets returns the unreadable budgets apart. Only what repairs or
// reports them may go on without them.
func readBudgets(ctx context.Context, store resources.Store, tenant string) (all []budgets.Budget, unreadable []unreadableBudget, err error) {
	records, err := store.List(ctx, tenant, budgets.Kind)
	if err != nil {
		return nil, nil, err
	}
	all = make([]budgets.Budget, 0, len(records))
	for _, rec := range records {
		if rec.TenantID != tenant || rec.Kind != budgets.Kind {
			continue
		}
		b, err := budgets.Decode(rec.ID, rec.Spec)
		if err == nil {
			err = b.Validate()
		}
		if err != nil {
			unreadable = append(unreadable, unreadableBudget{ID: rec.ID, Cause: err})
			continue
		}
		all = append(all, b)
	}
	return all, unreadable, nil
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
	resolved bool // every match and its adjustments were read
	Draws    []quotaplex.BudgetDraw
	Matches  []budgets.Match
	Skipped  []budgets.Match
	Facts    budgets.Facts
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

func normalizeBudgetScopeKey(b budgets.Budget, raw string) (string, error) {
	if b.IsCompoundPartition() {
		if _, err := quotaplex.ParseCompoundBudgetScopeKey(b.Partition, raw); err != nil {
			return "", err
		}
		return raw, nil
	}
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
		out.resolved = true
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
	meters := tenant.controls.Meters
	adjSrc := h.budgetAdjustments()
	if tenant.baic.Mode != "" && facts.Provider == modelapi.ProviderBusinessAICode {
		if cache, ok := adjSrc.(*AdjustmentCache); ok {
			adjSrc = directAdjustmentSource{cache}
		}
	}
	now := h.now()
	for _, m := range matches {
		scopeKey, err := m.Budget.ScopeKey(facts)
		if err != nil {
			if m.Budget.IsCompoundPartition() {
				return out, quotaStatus(403, "QUOTA_BUDGET_PARTITION_REQUIRED", err.Error())
			}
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
		// Only partitioned budgets accept adjustments.
		if m.Budget.IsPartitioned() && adjSrc != nil && scopeKey != "" {
			adjs, err := loadBudgetAdjustmentsForScope(ctx, adjSrc, tenantID, m.Budget, scopeKey)
			if err != nil {
				log.Error().Err(err).Str("tenant", tenantID).Str("budget_id", m.ID).Str("override_group", m.Budget.OverrideGroup).Msg("budget adjustments unavailable")
				return out, quotaStatus(503, "QUOTA_BUDGETS_UNAVAILABLE", "tenant budget adjustments cannot be verified")
			}
			if len(adjs) > 0 {
				model := facts.Model
				if m.Budget.Partition == budgets.PartitionPerPrincipalModel {
					model = facts.CanonicalModel
				}
				adjusted, _, aerr := budgets.ApplyAdjustments(draws, m.Budget, scale, model, now, adjs...)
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
	out.resolved = true
	return out, nil
}

// budgetAdmissionError renders a denial that a tenant budget caused. A caller
// that is a direct member of the budget learns its name and remaining
// allowance; a caller that reaches it only through a child budget learns the
// child's name and what the operator wrote for callers; anything else gets the
// generic quota message.
func (h *QuotaHost) budgetAdmissionError(ctx context.Context, tenantID string, denied *quotaplex.AdmissionDenied, bd budgetDraws) error {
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
		if denied.Decision.Reason == quotaplex.ReasonBudgetExhausted {
			h.attachBudgetExhaustedTopUp(ctx, tenantID, false, "", base)
		}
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
			base.Message = withRefusalMessage(match.Budget, fmt.Sprintf(`a budget above "%s" cannot cover this request`, child))
			if match.Budget.AllowsSelfServiceTopUp() {
				h.attachBudgetExhaustedTopUp(ctx, tenantID, false, "", base)
			}
		default:
			base.Message = fmt.Sprintf(`a budget above "%s" cannot account for this request`, child)
		}
		return base
	}
	name := fmt.Sprintf(`"%s" (%s)`, match.Budget.Name(), match.ID) // not %q, which escapes the joiners of many scripts
	switch denied.Decision.Reason {
	case quotaplex.ReasonBudgetExhausted:
		base.Message = fmt.Sprintf("budget %s cannot cover this request", name)
		if d, ok := bd.deniedDraw(denied.Decision); ok {
			sf := denied.Decision.Shortfall
			remaining := drawAmountText(d, sf.Available)
			reservation := drawAmountText(d, sf.Reservation)
			if d.WindowID != "" {
				name += " (" + d.WindowID + ")"
			}
			if sf.Available > 0 || sf.Held > 0 {
				base.Message = fmt.Sprintf("budget %s has %s remaining, below this call's maximum reservation of %s", name, remaining, reservation)
			} else {
				base.Message = fmt.Sprintf("budget %s is exhausted; remaining %s", name, remaining)
			}
			if sf.Held > 0 {
				base.Message += fmt.Sprintf("; %s is reserved for calls that are not settled", drawAmountText(d, sf.Held))
			}
			if base.Headers == nil {
				base.Headers = map[string]string{}
			}
			base.Headers["X-Aiplex-Reservation"] = reservation
			base.Headers["X-Aiplex-Remaining"] = remaining
		}
		if denied.Decision.RetryAfter > 0 {
			rounded := denied.Decision.RetryAfter.Round(time.Second)
			if rounded < time.Second {
				rounded = time.Second
			}
			base.Message += fmt.Sprintf("; the window resets in %s", rounded)
		}
		base.Message = withRefusalMessage(match.Budget, base.Message)
		if match.Budget.IsCompoundPartition() || !match.Budget.AllowsSelfServiceTopUp() {
			if base.Headers == nil {
				base.Headers = map[string]string{}
			}
			base.Headers["X-Aiplex-Budget-ID"] = match.ID
		} else {
			h.attachBudgetExhaustedTopUp(ctx, tenantID, true, match.ID, base)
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

// withRefusalMessage puts the operator's text for callers, if the budget has
// one, in front of what AIPlex says about the refusal.
func withRefusalMessage(b budgets.Budget, detail string) string {
	if b.RefusalMessage == "" {
		return detail
	}
	return b.RefusalMessage + " (" + detail + ")"
}

// deniedDraw uses the window selected by admission. Never reconstruct a
// historic decision from a later balance, even on replay after a reset.
func (bd budgetDraws) deniedDraw(dec quotaplex.Decision) (quotaplex.BudgetDraw, bool) {
	if dec.Shortfall.Available < dec.Shortfall.Reservation {
		for _, d := range bd.Draws {
			if d.ID == dec.BudgetID && d.WindowID == dec.Shortfall.WindowID {
				return d, true
			}
		}
	}
	return quotaplex.BudgetDraw{}, false
}

func drawAmountText(d quotaplex.BudgetDraw, amount int64) string {
	unit := d.Unit
	if unit == quotaplex.DrawCost {
		unit = d.Currency
	}
	return budgets.FormatAmount(max(amount, 0), d.Scale) + " " + unit
}

// errBudgetInvalid marks saved budgets that do not validate; the cache never
// serves a previous tree past one.
var errBudgetInvalid = errors.New("invalid")

const contractDiscountCacheTTL = 5 * time.Second

type quotaHostExtras struct {
	mu               sync.RWMutex
	discountCache    *contractDiscountCache
	topUpTenantStore resources.Store
	defaultTopUpURL  string
}

var (
	quotaHostExtrasMu  sync.Mutex
	quotaHostExtrasMap = map[weak.Pointer[QuotaHost]]*quotaHostExtras{}
)

func (h *QuotaHost) extras() *quotaHostExtras {
	if h == nil {
		return nil
	}
	wp := weak.Make(h)
	quotaHostExtrasMu.Lock()
	defer quotaHostExtrasMu.Unlock()
	if ex, ok := quotaHostExtrasMap[wp]; ok {
		return ex
	}
	ex := &quotaHostExtras{}
	quotaHostExtrasMap[wp] = ex
	runtime.AddCleanup(h, func(key weak.Pointer[QuotaHost]) {
		quotaHostExtrasMu.Lock()
		delete(quotaHostExtrasMap, key)
		quotaHostExtrasMu.Unlock()
	}, wp)
	return ex
}

func (h *QuotaHost) existingExtras() *quotaHostExtras {
	if h == nil {
		return nil
	}
	wp := weak.Make(h)
	quotaHostExtrasMu.Lock()
	defer quotaHostExtrasMu.Unlock()
	return quotaHostExtrasMap[wp]
}

type contractDiscountEntry struct {
	loadedAt    time.Time
	hasVersion  bool
	kindVersion uint64
	discounts   []pricecatalog.ContractDiscount
}

type contractDiscountCache struct {
	store   resources.Store
	mu      sync.RWMutex
	entries map[string]contractDiscountEntry
	gen     map[string]uint64
	reads   flight.Group[[]pricecatalog.ContractDiscount]
}

func newContractDiscountCache(store resources.Store) *contractDiscountCache {
	if store == nil {
		return nil
	}
	return &contractDiscountCache{
		store:   store,
		entries: map[string]contractDiscountEntry{},
		gen:     map[string]uint64{},
	}
}

func (c *contractDiscountCache) currentGen(tenant string) uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.gen[tenant]
}

func (c *contractDiscountCache) invalidate(tenant string) {
	c.mu.Lock()
	c.gen[tenant]++
	delete(c.entries, tenant)
	c.mu.Unlock()
	c.reads.Forget(tenant)
}

func (c *contractDiscountCache) get(ctx context.Context, tenant string) ([]pricecatalog.ContractDiscount, error) {
	if strings.TrimSpace(tenant) == "" {
		return nil, errors.New("contract discount tenant is required")
	}
	cached := func() ([]pricecatalog.ContractDiscount, bool) { return c.cached(tenant) }
	load := func(ctx context.Context) ([]pricecatalog.ContractDiscount, error) { return c.loadTenant(ctx, tenant) }
	return c.reads.Do(ctx, tenant, budgetReadTimeout, cached, load)
}

func (c *contractDiscountCache) cached(tenant string) ([]pricecatalog.ContractDiscount, bool) {
	c.mu.RLock()
	entry, ok := c.entries[tenant]
	c.mu.RUnlock()
	if !ok || time.Since(entry.loadedAt) >= contractDiscountCacheTTL {
		return nil, false
	}
	if entry.hasVersion {
		if vs, isVS := c.store.(resources.VersionedStore); isVS {
			if ver := vs.KindVersion(tenant, pricecatalog.KindContractDiscount); ver != entry.kindVersion {
				return nil, false
			}
		}
	}
	return entry.discounts, true
}

func (c *contractDiscountCache) loadTenant(ctx context.Context, tenant string) ([]pricecatalog.ContractDiscount, error) {
	startGen := c.currentGen(tenant)
	var ver uint64
	vs, isVS := c.store.(resources.VersionedStore)
	if isVS {
		ver = vs.KindVersion(tenant, pricecatalog.KindContractDiscount)
	}
	recs, err := c.store.List(ctx, tenant, pricecatalog.KindContractDiscount)
	if err != nil {
		return nil, fmt.Errorf("list contract discounts: %w", err)
	}
	discounts := make([]pricecatalog.ContractDiscount, 0, len(recs))
	for _, rec := range recs {
		if rec.TenantID != tenant || rec.Kind != pricecatalog.KindContractDiscount {
			continue
		}
		d, err := pricecatalog.DecodeContractDiscount(rec.ID, rec.Spec)
		if err != nil {
			return nil, fmt.Errorf("decode contract discount %q: %w", rec.ID, err)
		}
		discounts = append(discounts, d)
	}
	c.mu.Lock()
	if c.gen[tenant] == startGen {
		c.entries[tenant] = contractDiscountEntry{
			loadedAt:    time.Now(),
			hasVersion:  isVS,
			kindVersion: ver,
			discounts:   discounts,
		}
	}
	c.mu.Unlock()
	return discounts, nil
}

// SetContractDiscountsStore configures the contract discount resource store and
// resets any cached tenant discount tables on this QuotaHost.
func (h *QuotaHost) SetContractDiscountsStore(store resources.Store) {
	ex := h.extras()
	if ex == nil {
		return
	}
	ex.mu.Lock()
	ex.discountCache = newContractDiscountCache(store)
	ex.mu.Unlock()
}

// InvalidateContractDiscounts clears the cached contract discounts for tenant.
func (h *QuotaHost) InvalidateContractDiscounts(tenant string) {
	ex := h.existingExtras()
	if ex == nil {
		return
	}
	ex.mu.RLock()
	dc := ex.discountCache
	ex.mu.RUnlock()
	if dc != nil {
		dc.invalidate(tenant)
	}
}

// ResolveContractDiscount returns the single winning active contract discount
// for (tenant, provider, surfaceID, modelID) at the given instant, failing
// closed on store errors, corrupt discount records, or tied precedence.
func (h *QuotaHost) ResolveContractDiscount(ctx context.Context, tenant, provider, surfaceID, modelID string, at time.Time) (*pricecatalog.ContractDiscount, error) {
	ex := h.existingExtras()
	if ex == nil {
		return nil, nil
	}
	ex.mu.RLock()
	dc := ex.discountCache
	ex.mu.RUnlock()
	if dc == nil {
		return nil, nil
	}
	discounts, err := dc.get(ctx, tenant)
	if err != nil {
		return nil, err
	}
	if at.IsZero() {
		at = h.now()
	}
	matched, err := pricecatalog.ResolveContractDiscount(discounts, provider, surfaceID, modelID, at)
	if err != nil || matched == nil {
		return nil, err
	}
	cp := *matched
	return &cp, nil
}

func (h *QuotaHost) applyContractDiscount(ctx context.Context, tenant, provider, surfaceID, modelID string, at time.Time, demand *quotaplex.Demand) error {
	discount, err := h.ResolveContractDiscount(ctx, tenant, provider, surfaceID, modelID, at)
	if err != nil {
		if errors.Is(err, pricecatalog.ErrAmbiguousDiscount) {
			return quotaStatus(409, "QUOTA_DISCOUNT_AMBIGUOUS", "contract discounts tie on precedence for this request")
		}
		log.Error().Err(err).Str("tenant", tenant).Msg("contract discounts unavailable")
		return quotaStatus(503, "QUOTA_DISCOUNTS_UNAVAILABLE", "contract discounts are temporarily unavailable")
	}
	if discount == nil {
		return nil
	}
	num, den, err := pricecatalog.DiscountMultiplier(*discount)
	if err != nil {
		return quotaStatus(503, "QUOTA_DISCOUNTS_UNAVAILABLE", "contract discounts are temporarily unavailable")
	}
	demand.DiscountID = discount.ID
	demand.DiscountNum = num
	demand.DiscountDen = den
	return nil
}

// SetSelfServiceTopUpURL configures per-tenant lookup (tenants.Kind) and a safe
// fallback URL used to annotate 429 budget-exhausted responses.
func (h *QuotaHost) SetSelfServiceTopUpURL(tenantStore resources.Store, defaultURL string) {
	ex := h.extras()
	if ex == nil {
		return
	}
	safeDefault := sanitizeSelfServiceTopUpURL(defaultURL)
	ex.mu.Lock()
	ex.topUpTenantStore = tenantStore
	ex.defaultTopUpURL = safeDefault
	ex.mu.Unlock()
}

// ResolveSelfServiceTopUpURL resolves the validated self-service top-up URL for
// tenant and, when budgetID is non-empty, appends request_topup=1 and budget_id.
func (h *QuotaHost) ResolveSelfServiceTopUpURL(ctx context.Context, tenant, budgetID string) string {
	ex := h.existingExtras()
	if ex == nil {
		return ""
	}
	ex.mu.RLock()
	tenantStore := ex.topUpTenantStore
	defaultURL := ex.defaultTopUpURL
	ex.mu.RUnlock()

	candidate := ""
	if tenantStore != nil && strings.TrimSpace(tenant) != "" {
		rec, err := tenantStore.Get(ctx, tenants.PlatformNamespace, tenants.Kind, tenant)
		if err == nil {
			var spec struct {
				ID                  string `json:"id"`
				SelfServiceTopUpURL string `json:"self_service_topup_url"`
			}
			if decErr := json.Unmarshal(rec.Spec, &spec); decErr == nil && (spec.ID == "" || spec.ID == tenant) {
				if raw := strings.TrimSpace(spec.SelfServiceTopUpURL); raw != "" {
					safe := sanitizeSelfServiceTopUpURL(raw)
					if safe == "" {
						return ""
					}
					candidate = safe
				}
			}
		}
	}
	if candidate == "" {
		candidate = defaultURL
	}
	if candidate == "" {
		return ""
	}
	u, err := url.Parse(candidate)
	if err != nil {
		return ""
	}
	if budgetID != "" {
		q := u.Query()
		q.Set("request_topup", "1")
		q.Set("budget_id", budgetID)
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func sanitizeSelfServiceTopUpURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' || r == '<' || r == '>' || r == '"' || r == '\\' || r == '`' {
			return ""
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil {
		return ""
	}
	if u.Scheme != "" {
		if !strings.EqualFold(u.Scheme, "https") && !strings.EqualFold(u.Scheme, "http") {
			return ""
		}
		if u.Host == "" {
			return ""
		}
		return s
	}
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || u.Host != "" {
		return ""
	}
	return s
}

func (h *QuotaHost) attachBudgetExhaustedTopUp(ctx context.Context, tenantID string, direct bool, matchID string, base *execution.StatusError) {
	if base == nil {
		return
	}
	budgetID := ""
	if direct && matchID != "" {
		budgetID = matchID
		if base.Headers == nil {
			base.Headers = map[string]string{}
		}
		base.Headers["X-Aiplex-Budget-ID"] = matchID
	}
	topUpURL := h.ResolveSelfServiceTopUpURL(ctx, tenantID, budgetID)
	if topUpURL == "" {
		return
	}
	if base.Headers == nil {
		base.Headers = map[string]string{}
	}
	base.Headers["X-Aiplex-Top-Up-URL"] = topUpURL
	base.Headers["Link"] = fmt.Sprintf(`<%s>; rel="quota-topup"`, topUpURL)
	base.Message += "; request a top-up at " + topUpURL
}
