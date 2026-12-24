package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/roster"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// BudgetKind is the tenant resource kind of a budget.
const BudgetKind = budgets.Kind

const budgetMaxBody = 64 << 10

// MountBudgets mounts /api/v1/budgets. Operators read definitions and
// admins maintain them. Adjusters can read named definitions and maintain
// adjustments. Direct members can read their own budget status.
func (h *ConnectedHandler) MountBudgets(r chi.Router) {
	h.AttachBudgets()
	h.AttachBudgetAdjustments()
	r.Route("/budgets", func(r chi.Router) {
		r.Get("/", h.budgetList)
		r.Post("/preview", h.budgetPreview)
		r.Get("/{id}", h.budgetGet)
		r.Put("/{id}", h.budgetPut)
		r.Delete("/{id}", h.budgetDelete)
		r.Get("/{id}/status", h.budgetStatusHandler)
		h.MountBudgetAdjustments(r, h.budgetAdjustmentCache())
	})
}

func (h *ConnectedHandler) isOperator(r *http.Request) bool {
	return privilegedOrDevelopment(r, h.Development, models.RoleAdmin, models.RoleDeployer)
}

func (h *ConnectedHandler) isAdmin(r *http.Request) bool {
	return privilegedOrDevelopment(r, h.Development, models.RoleAdmin)
}

func (h *ConnectedHandler) budgetEngine(tenant string) *quotaplex.Engine {
	if h.Quota == nil {
		return nil
	}
	return h.Quota.Engines()[tenant]
}

func budgetStoreError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, resources.ErrNotFound):
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "budget not found")
	case errors.Is(err, resources.ErrConflict):
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "resource revision changed")
	default:
		Error(w, r, http.StatusServiceUnavailable, "BUDGETS_UNAVAILABLE", "budgets are unavailable")
	}
}

// budgetFieldError writes a validation failure naming the offending field.
func budgetFieldError(w http.ResponseWriter, r *http.Request, err error) {
	var fe *budgets.FieldError
	if errors.As(err, &fe) {
		JSON(w, http.StatusBadRequest, models.APIError{Code: "INVALID_SPEC", Message: err.Error(), Details: map[string]any{"field": fe.Field}, RequestID: GetRequestID(r.Context())})
		return
	}
	if field, ok := specErrorField(err); ok {
		JSON(w, http.StatusBadRequest, models.APIError{Code: "INVALID_SPEC", Message: err.Error(), Details: map[string]any{"field": field}, RequestID: GetRequestID(r.Context())})
		return
	}
	Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
}

func (h *ConnectedHandler) budgetList(w http.ResponseWriter, r *http.Request) {
	if !h.isOperator(r) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "listing budgets requires the admin or deployer role")
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	if h.resourcePage(w, r, tenant, BudgetKind) {
		return
	}
	records, err := h.Store.List(r.Context(), tenant, BudgetKind)
	if err != nil {
		budgetStoreError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, records)
}

// budgetAdjustmentTenant gates access before any lookup. The target must
// come from the mounted route. Override groups can span several budgets and
// therefore retain the original operator/admin checks.
func (h *ConnectedHandler) budgetAdjustmentTenant(w http.ResponseWriter, r *http.Request, kind, id string) (string, bool) {
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if h.isAdmin(r) || (read && h.isOperator(r)) {
		return h.tenant(w, r)
	}
	access, identity := GetWIFAccess(r.Context()), GetWIFIdentity(r.Context())
	if access == nil || identity == nil {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified role context required")
		return "", false
	}
	if kind == budgets.AdjustmentTargetBudget && identity.ActorID == "" {
		tenant, ok := h.tenant(w, r)
		if !ok {
			return "", false
		}
		if auth.CanAdjustBudget(access, tenant, id) {
			return tenant, true
		}
	}
	Error(w, r, http.StatusForbidden, "FORBIDDEN", "insufficient access to this budget")
	return "", false
}

func (h *ConnectedHandler) budgetGet(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.budgetAdjustmentTenant(w, r, budgets.AdjustmentTargetBudget, idParam(r))
	if !ok {
		return
	}
	rec, err := h.Store.Get(r.Context(), tenant, BudgetKind, idParam(r))
	if err != nil {
		budgetStoreError(w, r, err)
		return
	}
	w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Revision))
	JSON(w, http.StatusOK, rec)
}

// validateBudget checks a specification and everything it depends on: the
// whole tenant tree with the budget in place, referenced access points and
// client registrations, and, when QuotaPlex runs, that the quota policy can
// meter the budget exactly.
func (h *ConnectedHandler) validateBudget(ctx context.Context, tenant, id string, raw []byte) (budgets.Budget, error) {
	b, err := budgets.Decode(id, raw)
	if err != nil {
		return b, err
	}
	if err = b.Validate(); err != nil {
		return b, err
	}
	if err = b.ValidateText(); err != nil {
		return b, err
	}
	if err = b.ValidateMemberSelection(); err != nil {
		return b, err
	}
	if h.Quota == nil || h.budgetEngine(tenant) == nil {
		return b, errBudgetsNeedQuota
	}
	legacyAgents, err := h.existingBudgetAgentSelectors(ctx, tenant, id)
	if err != nil {
		return b, referenceUnavailable(err)
	}
	if err = h.validateBudgetReferences(ctx, tenant, b, legacyAgents); err != nil {
		return b, err
	}
	all, unreadable, err := readBudgets(ctx, h.Store, tenant)
	if err != nil {
		return b, fmt.Errorf("%w: budgets could not be read", errAccessPointUnavailable)
	}
	// Replacing an unreadable budget is a repair, and several may need one.
	// Until the last is repaired no call is admitted, and that last write is
	// checked against all of them.
	repair := slices.ContainsFunc(unreadable, func(u unreadableBudget) bool { return u.ID == id })
	unreadable = slices.DeleteFunc(unreadable, func(u unreadableBudget) bool { return u.ID == id })
	if len(unreadable) > 0 && !repair {
		return b, fmt.Errorf("another saved budget is invalid: %w", unreadable[0])
	}
	merged := []budgets.Budget{b}
	for _, other := range all {
		if other.ID != id {
			merged = append(merged, other)
		}
	}
	if _, err = budgets.NewTree(merged); err != nil {
		if len(unreadable) > 0 {
			return b, fmt.Errorf("%w. Repair another budget first: %w", err, unreadable[0])
		}
		return b, err
	}
	if err = h.checkBudgetMetering(tenant, b); err != nil {
		return b, err
	}
	return b, nil
}

// checkBudgetMetering refuses a budget the quota policy cannot count exactly.
func (h *ConnectedHandler) checkBudgetMetering(tenant string, b budgets.Budget) error {
	engine := h.budgetEngine(tenant)
	if engine == nil {
		return nil
	}
	meters := engine.PolicyMeters()
	probeScope := ""
	if b.IsPartitioned() {
		var err error
		probeScope, err = b.ScopeKey(budgets.Facts{
			PrincipalID: "probe", AgentIDs: []string{"probe"}, Project: "probe", CanonicalModel: "probe", ModelProvider: "probe",
		})
		if err != nil {
			return err
		}
	}
	unit := b.EffectiveUnit()
	if unit == budgets.UnitCost {
		currency := b.EffectiveCurrency()
		scale, found, err := moneyScale(meters, currency)
		if err != nil {
			return withField("limit/currency", err)
		}
		if !found {
			return withField("limit/currency", fmt.Errorf("the quota policy has no money meter in %s, so a %s cost budget cannot be enforced", currency, currency))
		}
		if _, err = b.Draws(scale, probeScope); err != nil {
			return err
		}
		return nil
	}
	for _, m := range meters {
		if m.Unit == unit {
			_, err := b.Draws(0, probeScope)
			return err
		}
	}
	return withField("limit/unit", fmt.Errorf("the quota policy has no %s meter, so this budget cannot be enforced", unit))
}

func (h *ConnectedHandler) existingBudgetAgentSelectors(ctx context.Context, tenant, id string) (map[string]bool, error) {
	if h == nil || h.Store == nil || id == "" {
		return nil, nil
	}
	rec, err := h.Store.Get(ctx, tenant, budgets.Kind, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var prev budgets.Budget
	if json.Unmarshal(rec.Spec, &prev) != nil || len(prev.Members.Agents) == 0 {
		return nil, nil
	}
	legacy := make(map[string]bool, len(prev.Members.Agents))
	for _, a := range prev.Members.Agents {
		legacy[a] = true
	}
	return legacy, nil
}

func (h *ConnectedHandler) validateBudgetReferences(ctx context.Context, tenant string, b budgets.Budget, legacyAgents map[string]bool) error {
	for i, a := range b.Members.Agents {
		if !auth.IsCanonicalPrincipalID(a) && !legacyAgents[a] {
			return withField(fmt.Sprintf("members/agents/%d", i), fmt.Errorf("agent selector %q must be a canonical principal ID (principal-...); resolve it via GET /api/v1/agents/{id}/identities", a))
		}
	}
	for i, ref := range b.Members.ClientRegistrations {
		record, err := h.Store.Get(ctx, tenant, clientplex.Kind, ref)
		if err != nil && !errors.Is(err, resources.ErrNotFound) {
			return referenceUnavailable(err)
		}
		var registration clientplex.Registration
		if err != nil || json.Unmarshal(record.Spec, &registration) != nil || registration.ID != ref {
			return withField(fmt.Sprintf("members/client_registrations/%d", i), fmt.Errorf("client registration %q does not resolve in this tenant", ref))
		}
	}
	for i, ref := range b.Members.AccessPoints {
		if _, _, err := h.loadAccessPointRecord(ctx, tenant, ref); err != nil {
			if errors.Is(err, resources.ErrNotFound) {
				return withField(fmt.Sprintf("members/access_points/%d", i), fmt.Errorf("access point %q does not resolve in this tenant", ref))
			}
			if !errors.Is(err, errAccessPointRecordInvalid) {
				return referenceUnavailable(err)
			}
		}
	}
	return nil
}

func (h *ConnectedHandler) budgetPut(w http.ResponseWriter, r *http.Request) {
	if !h.requireBudgetAdministrator(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	id := idParam(r)
	expected, err := revision(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", "If-Match must be a revision")
		return
	}
	payload, err := io.ReadAll(io.LimitReader(r.Body, budgetMaxBody+1))
	if err != nil || len(payload) > budgetMaxBody {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "bounded JSON required")
		return
	}
	b, err := h.validateBudget(r.Context(), tenant, id, payload)
	if err != nil {
		if errors.Is(err, errBudgetsNeedQuota) {
			Error(w, r, http.StatusConflict, "QUOTAPLEX_REQUIRED", err.Error())
			return
		}
		if errors.Is(err, errAccessPointUnavailable) {
			Error(w, r, http.StatusServiceUnavailable, "RESOURCE_STORE_UNAVAILABLE", "a referenced resource could not be read")
			return
		}
		budgetFieldError(w, r, err)
		return
	}
	spec, err := json.Marshal(b.Stored())
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
		return
	}
	rec, err := h.Store.Put(r.Context(), resources.Record{TenantID: tenant, Kind: BudgetKind, ID: id, Spec: spec}, expected)
	if err != nil {
		budgetStoreError(w, r, err)
		return
	}
	h.budgetCache().Invalidate(tenant)
	w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Revision))
	JSON(w, http.StatusOK, rec)
}

func (h *ConnectedHandler) budgetDelete(w http.ResponseWriter, r *http.Request) {
	if !h.requireBudgetAdministrator(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	id := idParam(r)
	expected, err := revision(r)
	if err != nil || expected == 0 {
		Error(w, r, http.StatusPreconditionRequired, "REVISION_REQUIRED", "If-Match revision required")
		return
	}
	records, err := h.Store.List(r.Context(), tenant, BudgetKind)
	if err != nil {
		budgetStoreError(w, r, err)
		return
	}
	for _, other := range records {
		// Not decoded strictly: a budget this release cannot read is a child too.
		var child struct {
			Parent string `json:"parent"`
		}
		if json.Unmarshal(other.Spec, &child) == nil && child.Parent == id {
			Error(w, r, http.StatusConflict, "BUDGET_HAS_CHILDREN", fmt.Sprintf("budget %q is the parent of %q; delete or re-parent its children first", id, other.ID))
			return
		}
	}
	if err = h.Store.Delete(r.Context(), tenant, BudgetKind, id, expected); err != nil {
		budgetStoreError(w, r, err)
		return
	}
	h.budgetCache().Invalidate(tenant)
	w.WriteHeader(http.StatusNoContent)
}

func (h *ConnectedHandler) requireBudgetAdministrator(w http.ResponseWriter, r *http.Request) bool {
	if h.isAdmin(r) {
		return true
	}
	if GetWIFAccess(r.Context()) == nil {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified role context required")
		return false
	}
	Error(w, r, http.StatusForbidden, "FORBIDDEN", "budget changes require the admin role")
	return false
}

// ── status ───────────────────────────────────────────────────────────────

// BudgetWindow is the budget's current window.
type BudgetWindow struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// BudgetThresholdEvent records that consumption reached a threshold.
type BudgetThresholdEvent struct {
	Percent  int       `json:"percent"`
	At       time.Time `json:"at"`
	Consumed string    `json:"consumed"`
}

// BudgetSpender is one principal's use of a budget in its window.
type BudgetSpender struct {
	PrincipalID        string                  `json:"principal_id"`
	Display            string                  `json:"display,omitempty"`
	Requests           int64                   `json:"requests"`
	Tokens             map[string]int64        `json:"tokens,omitempty"`
	Cost               []usageledger.CostTotal `json:"cost,omitempty"`
	UnknownCostRecords int64                   `json:"unknown_cost_records"`
}

// BudgetChild is a child budget's own counters.
type BudgetChild struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	Unit        string `json:"unit"`
	Currency    string `json:"currency,omitempty"`
	Limit       string `json:"limit"`
	Spent       string `json:"spent"`
	Reserved    string `json:"reserved"`
	Remaining   string `json:"remaining"`
}

// BudgetWindowStatus reports one window's counters within a multi-window budget.
type BudgetWindowStatus struct {
	ID        string       `json:"id"`
	Limit     string       `json:"limit"`
	Spent     string       `json:"spent"`
	Reserved  string       `json:"reserved"`
	Remaining string       `json:"remaining"`
	OverLimit bool         `json:"over_limit,omitempty"`
	Window    BudgetWindow `json:"window"`
}

// BudgetStatus is the read model of a budget's counters. Members see the
// top block only (spent, reserved, remaining); operators see all of it.
// BudgetZeroUsageSeat identifies an active licensed-roster principal with no
// ledger requests observed under the budget during the active window.
type BudgetZeroUsageSeat struct {
	PrincipalID string `json:"principal_id"`
	DisplayName string `json:"display_name,omitempty"`
	Email       string `json:"email,omitempty"`
	Department  string `json:"department,omitempty"`
	Tier        string `json:"tier,omitempty"`
}

type BudgetStatus struct {
	ID          string               `json:"id"`
	DisplayName string               `json:"display_name,omitempty"`
	Parent      string               `json:"parent,omitempty"`
	Unit        string               `json:"unit"`
	Currency    string               `json:"currency,omitempty"`
	Limit       string               `json:"limit,omitempty"`
	Spent       string               `json:"spent,omitempty"`
	Reserved    string               `json:"reserved,omitempty"`
	Remaining   string               `json:"remaining,omitempty"`
	OverLimit   bool                 `json:"over_limit,omitempty"`
	Window      BudgetWindow         `json:"window"`
	Windows     []BudgetWindowStatus `json:"windows,omitempty"`
	Partition   string               `json:"partition,omitempty"`
	ScopeKey    string               `json:"scope_key,omitempty"`
	// IncludeToolCalls is set on a cost budget that also counts tool calls,
	// so spent and reserved include them.
	IncludeToolCalls  bool `json:"include_tool_calls,omitempty"`
	IncludeAgentCalls bool `json:"include_agent_calls,omitempty"`
	IncludeSkillCalls bool `json:"include_skill_calls,omitempty"`
	// The fields below are operator-only.
	OverrideGroup           string                 `json:"override_group,omitempty"`
	Precedence              int                    `json:"precedence,omitempty"`
	UnknownCostRequests     *int64                 `json:"unknown_cost_requests,omitempty"`
	EstimatedRequests       *int64                 `json:"estimated_requests,omitempty"` // in Spent, but settled with an estimate
	OnUnknownCost           string                 `json:"on_unknown_cost,omitempty"`
	Thresholds              []int                  `json:"thresholds,omitempty"`
	ThresholdEvents         []BudgetThresholdEvent `json:"threshold_events,omitempty"`
	Children                []BudgetChild          `json:"children,omitempty"`
	TopSpenders             []BudgetSpender        `json:"top_spenders,omitzero"` // empty: nobody has spent; absent: not known, or not asked for
	LicensedRosterID        string                 `json:"licensed_roster_id,omitempty"`
	LicensedSeatsTotal      *int                   `json:"licensed_seats_total,omitempty"`
	ZeroUsageSeatsTotal     *int                   `json:"zero_usage_seats_total,omitempty"`
	ZeroUsageSeatsTruncated bool                   `json:"zero_usage_seats_truncated,omitempty"`
	ZeroUsageSeats          []BudgetZeroUsageSeat  `json:"zero_usage_seats,omitempty"`
	Notes                   []string               `json:"notes,omitempty"`
}

// budgetCounters reads one shared budget's primary window counters in the current window.
func (h *ConnectedHandler) budgetCounters(ctx context.Context, tenant string, b budgets.Budget, now time.Time) (quotaplex.DrawBalance, uint8, error) {
	return h.budgetCountersForScope(ctx, tenant, b, "", now)
}

func (h *ConnectedHandler) budgetCountersForScope(ctx context.Context, tenant string, b budgets.Budget, scopeKey string, now time.Time) (quotaplex.DrawBalance, uint8, error) {
	bals, scale, err := h.budgetAllWindowCounters(ctx, tenant, b, scopeKey, now)
	if err != nil {
		return quotaplex.DrawBalance{}, 0, err
	}
	return bals[0], scale, nil
}

func (h *ConnectedHandler) effectiveAdjustmentSource() AdjustmentSource {
	if h == nil {
		return nil
	}
	h.budgetMu.Lock()
	cached := h.adjustmentCache
	h.budgetMu.Unlock()
	if cached != nil {
		return cached
	}
	if h.Quota != nil {
		if src := h.Quota.budgetAdjustments(); src != nil {
			return src
		}
	}
	return h.budgetAdjustmentCache()
}

func (h *ConnectedHandler) budgetAllWindowCounters(ctx context.Context, tenant string, b budgets.Budget, scopeKey string, now time.Time) ([]quotaplex.DrawBalance, uint8, error) {
	return h.budgetAllWindowCountersForModel(ctx, tenant, b, scopeKey, "", now)
}

func (h *ConnectedHandler) budgetAllWindowCountersForModel(ctx context.Context, tenant string, b budgets.Budget, scopeKey, model string, now time.Time) ([]quotaplex.DrawBalance, uint8, error) {
	engine := h.budgetEngine(tenant)
	if engine == nil {
		return nil, 0, errors.New("QuotaPlex is not enabled")
	}
	scale, err := budgetDrawScale(b, engine.PolicyMeters())
	if err != nil {
		return nil, 0, err
	}
	draws, err := b.Draws(scale, scopeKey)
	if err != nil {
		return nil, 0, err
	}
	if b.IsPartitioned() && scopeKey != "" {
		if b.Partition == budgets.PartitionPerPrincipalModel {
			// Draws validated this key. Its model also selects adjustments.
			values, _ := quotaplex.ParseCompoundBudgetScopeKey(b.Partition, scopeKey)
			model = values[2]
		}
		if adjSrc := h.effectiveAdjustmentSource(); adjSrc != nil {
			var adjs []*budgets.Adjustment
			if b.OverrideGroup != "" {
				ogAdj, found, aerr := adjSrc.Get(ctx, tenant, budgets.AdjustmentTargetOverrideGroup, b.OverrideGroup, scopeKey)
				if aerr != nil {
					return nil, 0, aerr
				}
				if found && ogAdj != nil {
					adjs = append(adjs, ogAdj)
				}
			}
			bAdj, found, aerr := adjSrc.Get(ctx, tenant, budgets.AdjustmentTargetBudget, b.ID, scopeKey)
			if aerr != nil {
				return nil, 0, aerr
			}
			if found && bAdj != nil {
				adjs = append(adjs, bAdj)
			}
			if len(adjs) > 0 {
				draws, _, err = budgets.ApplyAdjustments(draws, b, scale, model, now, adjs...)
				if err != nil {
					return nil, 0, err
				}
			}
		}
	}
	bals := make([]quotaplex.DrawBalance, 0, len(draws))
	for _, d := range draws {
		bal, err := engine.DrawBalance(ctx, tenant, d, now)
		if err != nil {
			return nil, 0, err
		}
		bals = append(bals, bal)
	}
	return bals, scale, nil
}

func budgetAmount(b budgets.Budget, v int64, scale uint8) string {
	if v < 0 {
		v = 0
	}
	if b.EffectiveUnit() != budgets.UnitCost {
		scale = 0
	}
	return budgets.FormatAmount(v, scale)
}

func (h *ConnectedHandler) now() time.Time {
	if h != nil && h.clock != nil {
		return h.clock().UTC()
	}
	if h != nil && h.Quota != nil && h.Quota.clock != nil {
		return h.Quota.clock().UTC()
	}
	return time.Now().UTC()
}

func (h *ConnectedHandler) budgetStatusForModelImpl(ctx context.Context, tenant string, tree *budgets.Tree, b budgets.Budget, scopeKey, model string, full, spenders bool) (BudgetStatus, quotaplex.Window, *usageledger.Summary, error) {
	now := h.now()
	bals, scale, err := h.budgetAllWindowCountersForModel(ctx, tenant, b, scopeKey, model, now)
	if err != nil {
		return BudgetStatus{}, quotaplex.Window{}, nil, err
	}
	bal := bals[0]
	unit := b.EffectiveUnit()
	currency := b.EffectiveCurrency()
	st := BudgetStatus{
		ID:                b.ID,
		DisplayName:       b.DisplayName,
		Parent:            b.Parent,
		Unit:              unit,
		Currency:          currency,
		Window:            BudgetWindow{Start: bal.Window.Start, End: bal.Window.End},
		Partition:         b.Partition,
		ScopeKey:          scopeKey,
		IncludeToolCalls:  b.IncludeToolCalls,
		IncludeAgentCalls: b.IncludeAgentCalls,
		IncludeSkillCalls: b.IncludeSkillCalls,
	}
	st.Limit = budgetAmount(b, bal.Limit, scale)
	st.Spent = budgetAmount(b, bal.Consumed, scale)
	st.Reserved = budgetAmount(b, bal.Held, scale)
	st.Remaining = budgetAmount(b, bal.Available, scale)
	st.OverLimit = bal.Available < 0
	if len(b.Windows) > 0 {
		st.Windows = make([]BudgetWindowStatus, 0, len(bals))
		for i, wb := range bals {
			if wb.Available < 0 {
				st.OverLimit = true
			}
			st.Windows = append(st.Windows, BudgetWindowStatus{
				ID:        b.Windows[i].ID,
				Limit:     budgetAmount(b, wb.Limit, scale),
				Spent:     budgetAmount(b, wb.Consumed, scale),
				Reserved:  budgetAmount(b, wb.Held, scale),
				Remaining: budgetAmount(b, wb.Available, scale),
				OverLimit: wb.Available < 0,
				Window:    BudgetWindow{Start: wb.Window.Start, End: wb.Window.End},
			})
		}
	}
	if !full {
		return st, bal.Window, nil, nil
	}
	st.OverrideGroup = b.OverrideGroup
	st.Precedence = b.Precedence
	unknown, estimated, consumed := bal.UnknownCost, bal.Estimated, bal.Consumed
	spendersWin := bal.Window
	for _, wb := range bals[1:] {
		unknown = max(unknown, wb.UnknownCost)
		estimated = max(estimated, wb.Estimated)
		consumed = max(consumed, wb.Consumed)
		if wb.Window.Start.Before(spendersWin.Start) {
			spendersWin.Start = wb.Window.Start
		}
		if wb.Window.End.After(spendersWin.End) {
			spendersWin.End = wb.Window.End
		}
	}
	if unit == budgets.UnitCost {
		st.UnknownCostRequests = &unknown
		st.OnUnknownCost = b.EffectiveOnUnknownCost()
	}
	st.EstimatedRequests = &estimated
	st.Thresholds = b.EffectiveThresholds()
	type crossedKey struct {
		percent int
		at      time.Time
		amount  string
	}
	seenCrossed := map[crossedKey]bool{}
	for _, wb := range bals {
		for _, c := range wb.Crossed {
			amt := budgetAmount(b, c.Consumed, scale)
			k := crossedKey{percent: c.Percent, at: c.At, amount: amt}
			if seenCrossed[k] {
				continue
			}
			seenCrossed[k] = true
			st.ThresholdEvents = append(st.ThresholdEvents, BudgetThresholdEvent{Percent: c.Percent, At: c.At, Consumed: amt})
		}
	}
	sort.Slice(st.ThresholdEvents, func(i, j int) bool {
		if !st.ThresholdEvents[i].At.Equal(st.ThresholdEvents[j].At) {
			return st.ThresholdEvents[i].At.Before(st.ThresholdEvents[j].At)
		}
		return st.ThresholdEvents[i].Percent < st.ThresholdEvents[j].Percent
	})
	for _, childID := range tree.Children(b.ID) {
		child, _ := tree.Get(childID)
		if child.IsPartitioned() {
			st.Notes = append(st.Notes, fmt.Sprintf("child %q is partitioned (%s); query its status with ?scope_key=", childID, child.EffectivePartition()))
			continue
		}
		cb, cs, cerr := h.budgetCounters(ctx, tenant, child, now)
		if cerr != nil {
			st.Notes = append(st.Notes, fmt.Sprintf("child %q counters are unavailable", childID))
			continue
		}
		st.Children = append(st.Children, BudgetChild{ID: child.ID, DisplayName: child.DisplayName, Unit: child.EffectiveUnit(), Currency: child.EffectiveCurrency(), Limit: budgetAmount(child, cb.Limit, cs), Spent: budgetAmount(child, cb.Consumed, cs), Reserved: budgetAmount(child, cb.Held, cs), Remaining: budgetAmount(child, cb.Available, cs)})
	}
	if b.EffectiveOnUnknownCost() == budgets.OnUnknownCostAllowAndFlag && unknown > 0 {
		st.Notes = append(st.Notes, fmt.Sprintf("%d request(s) in this window could not be costed and are not in spent", unknown))
	}
	var fullSummary *usageledger.Summary
	if spenders {
		top, summary, note := h.budgetWindowSummaryAndSpenders(ctx, tenant, b, spendersWin)
		// Whether nobody has spent is for the counters to say. The ledger can lag behind
		// them or miss a record.
		if len(top) == 0 && (unknown > 0 || consumed > 0) {
			top = nil
			note = cmp.Or(note, "top spenders are not known: the usage ledger has no record of what was spent")
		}
		st.TopSpenders = top
		fullSummary = summary
		if note != "" {
			st.Notes = append(st.Notes, note)
		}
	}
	return st, spendersWin, fullSummary, nil
}

const maxBudgetZeroUsageSeatsReturned = 1000

func (h *ConnectedHandler) budgetPartitionWindowForZeroSeats(tenant string, b budgets.Budget, now time.Time) (quotaplex.Window, quotaplex.Window, error) {
	var scale uint8
	if b.EffectiveUnit() == budgets.UnitCost {
		if eng := h.budgetEngine(tenant); eng != nil {
			var err error
			scale, err = budgetDrawScale(b, eng.PolicyMeters())
			if err != nil {
				return quotaplex.Window{}, quotaplex.Window{}, err
			}
		} else {
			scale = 6
		}
	}
	draws, err := b.Draws(scale, "principal:probe")
	if err != nil {
		return quotaplex.Window{}, quotaplex.Window{}, err
	}
	primary, err := quotaplex.ResolveWindow(draws[0].Period, now)
	if err != nil {
		return quotaplex.Window{}, quotaplex.Window{}, err
	}
	wide := primary
	for _, d := range draws[1:] {
		w, err := quotaplex.ResolveWindow(d.Period, now)
		if err != nil {
			return quotaplex.Window{}, quotaplex.Window{}, err
		}
		if w.Start.Before(wide.Start) {
			wide.Start = w.Start
		}
		if w.End.After(wide.End) {
			wide.End = w.End
		}
	}
	return primary, wide, nil
}

func (h *ConnectedHandler) budgetStatusPartitionedZeroSeats(ctx context.Context, tenant string, b budgets.Budget, rosterID string) (BudgetStatus, error) {
	now := h.now()
	primary, wide, err := h.budgetPartitionWindowForZeroSeats(tenant, b, now)
	if err != nil {
		return BudgetStatus{}, err
	}
	st := BudgetStatus{
		ID:                b.ID,
		DisplayName:       b.DisplayName,
		Parent:            b.Parent,
		Unit:              b.EffectiveUnit(),
		Currency:          b.EffectiveCurrency(),
		Window:            BudgetWindow{Start: primary.Start, End: primary.End},
		Partition:         b.Partition,
		IncludeToolCalls:  b.IncludeToolCalls,
		IncludeAgentCalls: b.IncludeAgentCalls,
		IncludeSkillCalls: b.IncludeSkillCalls,
		OverrideGroup:     b.OverrideGroup,
		Precedence:        b.Precedence,
		Thresholds:        b.EffectiveThresholds(),
		Notes:             []string{"partitioned budget counters omitted without ?scope_key=; reporting zero-usage licensed seats across the active window"},
	}
	top, summary, note := h.budgetWindowSummaryAndSpenders(ctx, tenant, b, wide)
	if len(top) > 0 { // without counters, an empty list does not prove that nobody has spent
		st.TopSpenders = top
	}
	if note != "" {
		st.Notes = append(st.Notes, note)
	}
	if err := h.applyBudgetZeroUsageSeats(ctx, tenant, &st, summary, rosterID, now); err != nil {
		return BudgetStatus{}, err
	}
	return st, nil
}

func (h *ConnectedHandler) applyBudgetZeroUsageSeats(ctx context.Context, tenant string, st *BudgetStatus, summary *usageledger.Summary, rosterID string, now time.Time) error {
	seats, err := roster.LoadActiveSeats(ctx, h.Store, tenant, rosterID, now)
	if err != nil {
		return err
	}
	st.LicensedRosterID = rosterID
	totalSeats := len(seats)
	st.LicensedSeatsTotal = &totalSeats
	if h.Ledger == nil || h.Ledger.Store() == nil || summary == nil {
		st.ZeroUsageSeatsTotal = nil
		st.ZeroUsageSeats = nil
		return nil
	}
	if summary.Truncated {
		st.ZeroUsageSeatsTotal = nil
		st.ZeroUsageSeats = nil
		st.Notes = append(st.Notes, "usage summary was truncated; zero-usage licensed seats cannot be determined and were omitted")
		return nil
	}
	used := make(map[string]struct{}, len(summary.Groups))
	for _, g := range summary.Groups {
		if pid := g.Key["principal_id"]; pid != "" {
			used[pid] = struct{}{}
		}
	}
	zero := make([]BudgetZeroUsageSeat, 0)
	for _, seat := range seats {
		if _, ok := used[seat.PrincipalID]; ok {
			continue
		}
		zero = append(zero, BudgetZeroUsageSeat{
			PrincipalID: seat.PrincipalID,
			DisplayName: seat.DisplayName,
			Email:       seat.Email,
			Department:  seat.Department,
			Tier:        seat.Tier,
		})
	}
	zeroTotal := len(zero)
	st.ZeroUsageSeatsTotal = &zeroTotal
	if zeroTotal > maxBudgetZeroUsageSeatsReturned {
		st.ZeroUsageSeatsTruncated = true
		zero = zero[:maxBudgetZeroUsageSeatsReturned]
		st.Notes = append(st.Notes, fmt.Sprintf("zero_usage_seats capped at %d of %d matching principals", maxBudgetZeroUsageSeatsReturned, zeroTotal))
	}
	st.ZeroUsageSeats = zero
	return nil
}

// spenderTokenRank orders token spenders. The ledger's token counters overlap
// (total_tokens covers input and output; cache and reasoning counts can be
// subsets of those), so they are never added together: the rank is the known
// total, or input plus output where no total was recorded. It is an ordering
// over ledger records, not the budget's own count.
func spenderTokenRank(tokens map[string]int64) int64 {
	if total := tokens[usageledger.CounterTotal]; total > 0 {
		return total
	}
	return tokens[usageledger.CounterInput] + tokens[usageledger.CounterOutput]
}

// budgetSpenders ranks principals by their ledger usage under the budget in
// its current window. The ledger is a separate record from the budget's
// counters; see docs/budgets.md for how the two relate.
func (h *ConnectedHandler) budgetSpenders(ctx context.Context, tenant string, b budgets.Budget, w quotaplex.Window) ([]BudgetSpender, string) {
	top, _, note := h.budgetWindowSummaryAndSpenders(ctx, tenant, b, w)
	return top, note
}

func (h *ConnectedHandler) budgetWindowSummaryAndSpenders(ctx context.Context, tenant string, b budgets.Budget, w quotaplex.Window) ([]BudgetSpender, *usageledger.Summary, string) {
	if h.Ledger == nil || h.Ledger.Store() == nil {
		return nil, nil, "top spenders need the usage ledger, which is not configured"
	}
	summary, err := usageledger.Summarize(ctx, h.Ledger.Store(), tenant, usageledger.SummaryQuery{Filter: usageledger.Filter{BudgetID: b.ID, Since: w.Start, Until: w.End, Sources: []string{usageledger.SourceManaged, usageledger.SourceEgressCallout}}, GroupBy: []string{"principal_id"}})
	if err != nil {
		return nil, nil, "top spenders are unavailable: the usage ledger could not be read"
	}
	unit := b.EffectiveUnit()
	currency := b.EffectiveCurrency()
	costRanks := func(g usageledger.SummaryGroup) (*bigRank, *bigRank) {
		settled := newBigRank("0", 0)
		secondary := newBigRank("0", 0)
		for _, c := range g.Cost {
			if c.Currency != currency {
				continue
			}
			val := newBigRank(c.Amount, c.Scale)
			switch c.Basis {
			case usageledger.BasisSettled:
				settled.r.Add(settled.r, val.r)
			case usageledger.BasisReported, usageledger.BasisEstimated:
				secondary.r.Add(secondary.r, val.r)
			}
		}
		return settled, secondary
	}
	rank := func(g usageledger.SummaryGroup) *bigRank {
		switch unit {
		case budgets.UnitTokens:
			return newBigRank(fmt.Sprint(spenderTokenRank(g.Tokens)), 0)
		}
		return newBigRank(fmt.Sprint(g.Requests), 0)
	}
	groups := append([]usageledger.SummaryGroup(nil), summary.Groups...)
	sort.SliceStable(groups, func(i, j int) bool {
		if unit == budgets.UnitCost {
			si, ei := costRanks(groups[i])
			sj, ej := costRanks(groups[j])
			if c := si.cmp(sj); c != 0 {
				return c > 0
			}
			if c := ei.cmp(ej); c != 0 {
				return c > 0
			}
			return groups[i].Key["principal_id"] < groups[j].Key["principal_id"]
		}
		if c := rank(groups[i]).cmp(rank(groups[j])); c != 0 {
			return c > 0
		}
		return groups[i].Key["principal_id"] < groups[j].Key["principal_id"]
	})
	out := []BudgetSpender{}
	for _, g := range groups {
		if len(out) == 10 {
			break
		}
		out = append(out, BudgetSpender{PrincipalID: g.Key["principal_id"], Display: g.Labels["principal_id"], Requests: g.Requests, Tokens: g.Tokens, Cost: g.Cost, UnknownCostRecords: g.UnknownCostRecords})
	}
	note := ""
	if summary.Truncated {
		note = "top spenders cover the newest ledger records only"
	}
	return out, &summary, note
}

// callerFacts returns the matching facts for the verified caller: one set
// without an access point and one for each access point that admits it.
// Group membership the identity source did not verify is treated as no
// membership: unknown never makes a caller a member.
func (h *ConnectedHandler) callerFacts(ctx context.Context, tenant string, identity *models.WIFIdentity) ([]budgets.Facts, error) {
	if identity == nil || identity.PrincipalID == "" {
		return nil, errors.New("verified identity required")
	}
	base := budgets.Facts{PrincipalID: identity.PrincipalID}
	if h.Quota != nil && quotaInterfacePresent(h.Quota.membership) {
		now := h.now()
		principal, err := h.Quota.membership.ResolveQuotaSubject(ctx, tenant, identity, "principal", now)
		now = h.now()
		kind := "agent"
		if identity.IsWorkforce {
			kind = "human"
		}
		if err != nil || !quotaResolvedSubjectValid(principal, tenant, identity.PrincipalID, kind, now, h.Quota.maxMembershipAge) {
			return nil, errors.New("authoritative principal membership unavailable")
		}
		base.Groups = append([]quotaplex.GroupRef(nil), principal.Membership.Groups...)
	} else {
		source := auth.MembershipSource(identity.Provider, identity.PoolID)
		for _, g := range identityGroups(identity) {
			base.Groups = append(base.Groups, quotaplex.GroupRef{Source: source, ID: g})
		}
	}
	if identity.ActorID != "" {
		base.AgentIDs = append(base.AgentIDs, identity.ActorID)
	} else if !identity.IsWorkforce {
		base.AgentIDs = append(base.AgentIDs, identity.PrincipalID)
	}
	caller, err := h.resolveAccessPointCaller(ctx, tenant, identity)
	if err != nil {
		return nil, err
	}
	base.ClientID = caller.ClientID
	out := []budgets.Facts{base}
	records, err := h.Store.List(ctx, tenant, AccessPointKind)
	if err != nil {
		return nil, err
	}
	for _, rec := range records {
		ap, err := decodeAccessPoint(rec.ID, rec.Spec)
		if err != nil || !ap.admits(identity, caller) {
			continue
		}
		f := base
		f.AccessPointID, f.Project = ap.ID, ap.Project
		out = append(out, f)
		for _, m := range ap.Models {
			for _, backend := range m.allBackends() {
				conn, cerr := h.accessPointSurface(ctx, tenant, backend.SurfaceRef)
				if cerr != nil {
					continue
				}
				modelID, merr := conn.Surface.ModelID(backend.NativeModel)
				if merr != nil {
					continue
				}
				fm := f
				fm.Provider = conn.Surface.ProviderID()
				fm.Model = modelID
				fm.CanonicalModel, fm.ModelProvider = fm.Model, fm.Provider
				fm.SurfaceID = conn.Surface.ID
				out = append(out, fm)
			}
		}
		for _, a := range ap.Agents {
			conn, cerr := h.accessPointAgentConnection(ctx, tenant, a.ConnectionRef)
			if cerr != nil {
				continue
			}
			fa := f
			fa.Provider = string(conn.Provider)
			out = append(out, fa)
		}
	}
	return out, nil
}

// budgetStatusFlag reads an optional true or false query parameter.
func budgetStatusFlag(w http.ResponseWriter, r *http.Request, name string) (value, ok bool) {
	switch r.URL.Query().Get(name) {
	case "", "false":
		return false, true
	case "true":
		return true, true
	}
	Error(w, r, http.StatusBadRequest, "INVALID_SPEC", name+" must be true or false")
	return false, false
}

func parseBudgetZeroUsageQuery(w http.ResponseWriter, r *http.Request) (bool, string, bool) {
	include, ok := budgetStatusFlag(w, r, "include_zero_usage_seats")
	if !ok {
		return false, "", false
	}
	rosterID := strings.TrimSpace(r.URL.Query().Get("roster_id"))
	if rosterID != "" && !include {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "roster_id applies only when include_zero_usage_seats=true")
		return false, "", false
	}
	if !include {
		return false, "", true
	}
	if rosterID == "" {
		rosterID = roster.DefaultRosterID
	}
	if !roster.ValidRosterID(rosterID) {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "roster_id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
		return false, "", false
	}
	return true, rosterID, true
}

func (h *ConnectedHandler) budgetStatusHandler(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	identity := GetWIFIdentity(r.Context())
	operator := h.isOperator(r)
	if identity == nil && !operator {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return
	}
	requestedScope := r.URL.Query().Get("scope_key")
	includeSpenders, ok := budgetStatusFlag(w, r, "include_top_spenders")
	if !ok {
		return
	}
	includeZeroSeats, rosterID, ok := parseBudgetZeroUsageQuery(w, r)
	if !ok {
		return
	}
	if includeSpenders && !h.isAdmin(r) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "top spenders are usage data and require the admin role")
		return
	}
	if includeZeroSeats && !h.isAdmin(r) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "zero-usage licensed seat reporting requires the admin role")
		return
	}
	model, ok := parseBudgetStatusModelQuery(w, r)
	if !ok {
		return
	}
	id := idParam(r)
	tree, b, ok := h.loadBudgetForStatus(w, r, tenant, id)
	if !ok {
		return
	}
	if !operator {
		if requestedScope != "" {
			if !b.IsCompoundPartition() {
				Error(w, r, http.StatusForbidden, "FORBIDDEN", "inspecting another subject's partition requires the admin or deployer role")
				return
			}
			values, err := quotaplex.ParseCompoundBudgetScopeKey(b.Partition, requestedScope)
			if err != nil {
				Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
				return
			}
			if values[0] != identity.PrincipalID {
				Error(w, r, http.StatusForbidden, "FORBIDDEN", "inspecting another subject's partition requires the admin or deployer role")
				return
			}
		}
		if !h.verifyBudgetStatusMember(w, r, tenant, tree, b, identity, requestedScope) {
			return
		}
	}
	if includeZeroSeats && b.IsCompoundPartition() {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "zero-usage licensed seats require a shared or per_principal budget")
		return
	}
	if includeZeroSeats && b.IsPartitioned() && b.EffectivePartition() == budgets.PartitionPerPrincipal && requestedScope == "" {
		st, err := h.budgetStatusPartitionedZeroSeats(r.Context(), tenant, b, rosterID)
		if err != nil {
			Error(w, r, http.StatusServiceUnavailable, "BUDGET_STATUS_UNAVAILABLE", "budget status or licensed roster is unavailable")
			return
		}
		JSON(w, http.StatusOK, st)
		return
	}
	scopeKey, ok := resolveBudgetStatusScopeKey(w, r, b, identity, requestedScope)
	if !ok {
		return
	}
	if b.Partition == budgets.PartitionPerPrincipalModel {
		values, _ := quotaplex.ParseCompoundBudgetScopeKey(b.Partition, scopeKey)
		if model != "" && model != values[2] {
			Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "model conflicts with the partition scope_key")
			return
		}
	}
	st, _, summary, err := h.budgetStatusForModelImpl(r.Context(), tenant, tree, b, scopeKey, model, operator, includeSpenders || includeZeroSeats)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "BUDGET_STATUS_UNAVAILABLE", "budget counters are unavailable")
		return
	}
	if includeZeroSeats {
		if err := h.applyBudgetZeroUsageSeats(r.Context(), tenant, &st, summary, rosterID, h.now()); err != nil {
			Error(w, r, http.StatusServiceUnavailable, "ROSTER_UNAVAILABLE", "licensed roster storage is unavailable")
			return
		}
	}
	switch {
	case operator && !h.isAdmin(r):
		st.Notes = append(st.Notes, "top spenders are usage data and require the admin role")
	case operator && !includeSpenders && !includeZeroSeats:
		st.Notes = append(st.Notes, "top spenders are not included; they are summed from the usage ledger with include_top_spenders=true (CLI: --top-spenders)")
	}
	JSON(w, http.StatusOK, st)
}

func parseBudgetStatusModelQuery(w http.ResponseWriter, r *http.Request) (string, bool) {
	model := strings.TrimSpace(r.URL.Query().Get("model"))
	if model == "" {
		return "", true
	}
	if len(model) > 256 || !utf8.ValidString(model) {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "model filter is invalid")
		return "", false
	}
	for _, ch := range model {
		if ch < 0x20 || ch == 0x7f {
			Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "model filter is invalid")
			return "", false
		}
	}
	return model, true
}

func (h *ConnectedHandler) loadBudgetForStatus(w http.ResponseWriter, r *http.Request, tenant, id string) (*budgets.Tree, budgets.Budget, bool) {
	all, err := LoadBudgets(r.Context(), h.Store, tenant)
	var tree *budgets.Tree
	if err == nil {
		tree, err = budgets.NewTree(all)
	}
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "BUDGETS_UNAVAILABLE", "budgets are unavailable")
		return nil, budgets.Budget{}, false
	}
	b, found := tree.Get(id)
	if !found {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "budget not found")
		return nil, budgets.Budget{}, false
	}
	return tree, b, true
}

func (h *ConnectedHandler) verifyBudgetStatusMember(w http.ResponseWriter, r *http.Request, tenant string, tree *budgets.Tree, b budgets.Budget, identity *models.WIFIdentity, requestedScope string) bool {
	facts, err := h.callerFacts(r.Context(), tenant, identity)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "BUDGETS_UNAVAILABLE", "budgets are unavailable")
		return false
	}
	for _, f := range facts {
		if !tree.DirectMember(b.ID, f) {
			continue
		}
		if b.IsCompoundPartition() && requestedScope != "" {
			key, err := b.ScopeKey(f)
			if err != nil || key != requestedScope {
				continue
			}
		}
		return true
	}
	// The same answer as a missing budget: non-members learn nothing.
	Error(w, r, http.StatusNotFound, "NOT_FOUND", "budget not found")
	return false
}

func resolveBudgetStatusScopeKey(w http.ResponseWriter, r *http.Request, b budgets.Budget, identity *models.WIFIdentity, requestedScope string) (string, bool) {
	if !b.IsPartitioned() {
		if requestedScope != "" {
			Error(w, r, http.StatusBadRequest, "INVALID_SPEC", fmt.Sprintf("budget %q is not partitioned", b.ID))
			return "", false
		}
		return "", true
	}
	if requestedScope != "" {
		scopeKey, err := normalizeBudgetScopeKey(b, requestedScope)
		if err != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
			return "", false
		}
		return scopeKey, true
	}
	if b.IsCompoundPartition() {
		Error(w, r, http.StatusBadRequest, "PARTITION_SCOPE_REQUIRED", fmt.Sprintf("budget %q is partitioned %s; pass a compound scope_key", b.ID, b.EffectivePartition()))
		return "", false
	}
	if identity == nil {
		Error(w, r, http.StatusBadRequest, "PARTITION_SCOPE_REQUIRED", fmt.Sprintf("budget %q is partitioned %s; pass ?scope_key=<subject> to inspect one partition's counters", b.ID, b.EffectivePartition()))
		return "", false
	}
	callerF := budgets.Facts{PrincipalID: identity.PrincipalID}
	if identity.ActorID != "" {
		callerF.AgentIDs = []string{identity.ActorID}
	} else if !identity.IsWorkforce {
		callerF.AgentIDs = []string{identity.PrincipalID}
	}
	scopeKey, err := b.ScopeKey(callerF)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "PARTITION_SCOPE_REQUIRED", err.Error())
		return "", false
	}
	return scopeKey, true
}

// errBudgetsNeedQuota is returned when a budget would be saved without an
// enforcer. A budget that cannot be enforced must not look active.
var errBudgetsNeedQuota = errors.New("budgets are enforced by QuotaPlex, which is not enabled for this tenant; enable the quotaplex module first")

type bigRank struct{ r *big.Rat }

func newBigRank(amount string, scale uint8) *bigRank {
	n, ok := new(big.Int).SetString(amount, 10)
	if !ok {
		n = new(big.Int)
	}
	r := new(big.Rat).SetInt(n)
	div := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)
	return &bigRank{r: r.Quo(r, new(big.Rat).SetInt(div))}
}

func (a *bigRank) cmp(b *bigRank) int { return a.r.Cmp(b.r) }
