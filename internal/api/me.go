package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Tier category labels for self-service /me/budgets views.
const (
	TierCategory1PPool  = "1p_pool"
	TierCategory1PPAYG  = "1p_payg"
	TierCategory3PPAYG  = "3p_payg"
	TierCategoryShared  = "shared"
	TierCategoryUnknown = "unknown"
)

const (
	meTopUpMaxBodyBytes = 64 << 10
	meDefaultListLimit  = 100
	meMaxListLimit      = 500
)

// MeHandlerConfig configures the self-service /api/v1/me handler.
type MeHandlerConfig struct {
	Connected       *ConnectedHandler
	Store           resources.Store
	TopUpStore      *budgets.TopUpRequestStore
	Adjustments     AdjustmentSource
	Ledger          usageledger.Store
	WriteLoss       *usageledger.WriteLossTracker
	Tenant          TenantResolver
	Alerts          alerts.EventSink
	SurveyQuestions []budgets.TopUpSurveyQuestion
	ApproverGroups  []string
	ApproverRoles   []string
	DefaultTopUpURL string
	Development     bool
	Now             func() time.Time
}

// MeHandler serves strictly principal-scoped self-service endpoints under /api/v1/me.
type MeHandler struct {
	connected       *ConnectedHandler
	store           resources.Store
	topUpStore      *budgets.TopUpRequestStore
	adjustments     AdjustmentSource
	ledger          usageledger.Store
	writeLoss       *usageledger.WriteLossTracker
	tenant          TenantResolver
	alerts          alerts.EventSink
	surveyQuestions []budgets.TopUpSurveyQuestion
	approverGroups  []string
	approverRoles   []string
	defaultTopUpURL string
	development     bool
	nowFn           func() time.Time
}

// NewMeHandler constructs a MeHandler with safe defaults inherited from cfg.Connected.
func NewMeHandler(cfg MeHandlerConfig) *MeHandler {
	store := cfg.Store
	if store == nil && cfg.Connected != nil {
		store = cfg.Connected.Store
	}
	topUpStore := cfg.TopUpStore
	if topUpStore == nil && store != nil {
		topUpStore = budgets.NewTopUpRequestStore(store)
	}
	adj := cfg.Adjustments
	if !quotaInterfacePresent(adj) && cfg.Connected != nil {
		adj = cfg.Connected.effectiveAdjustmentSource()
	}
	ledger := cfg.Ledger
	if ledger == nil && cfg.Connected != nil && cfg.Connected.Ledger != nil {
		ledger = cfg.Connected.Ledger.Store()
	}
	tenant := cfg.Tenant
	if tenant == nil && cfg.Connected != nil {
		tenant = cfg.Connected.Tenant
	}
	alertSink := cfg.Alerts
	if !quotaInterfacePresent(alertSink) && cfg.Connected != nil {
		alertSink = cfg.Connected.alertSink()
	}
	dev := cfg.Development || (cfg.Connected != nil && cfg.Connected.Development)
	return &MeHandler{
		connected:       cfg.Connected,
		store:           store,
		topUpStore:      topUpStore,
		adjustments:     adj,
		ledger:          ledger,
		writeLoss:       cfg.WriteLoss,
		tenant:          tenant,
		alerts:          alertSink,
		surveyQuestions: cloneSurveyQuestions(cfg.SurveyQuestions),
		approverGroups:  slices.Clone(cfg.ApproverGroups),
		approverRoles:   slices.Clone(cfg.ApproverRoles),
		defaultTopUpURL: sanitizeSelfServiceTopUpURL(cfg.DefaultTopUpURL),
		development:     dev,
		nowFn:           cfg.Now,
	}
}

func cloneSurveyQuestions(in []budgets.TopUpSurveyQuestion) []budgets.TopUpSurveyQuestion {
	if len(in) == 0 {
		return nil
	}
	out := make([]budgets.TopUpSurveyQuestion, len(in))
	for i, q := range in {
		q.AllowedValues = slices.Clone(q.AllowedValues)
		out[i] = q
	}
	return out
}

// Mount registers the /me self-service routes on r.
func (h *MeHandler) Mount(r chi.Router) {
	r.Route("/me", func(r chi.Router) {
		r.Get("/budgets", h.GetBudgets)
		r.Get("/usage", h.GetUsage)
		r.Get("/top-up-requests", h.ListTopUpRequests)
		r.Post("/top-up-requests", h.CreateTopUpRequest)
	})
}

func (h *MeHandler) currentTime() time.Time {
	if h != nil && h.nowFn != nil {
		return h.nowFn().UTC()
	}
	if h != nil && h.connected != nil {
		return h.connected.now().UTC()
	}
	return time.Now().UTC()
}

func (h *MeHandler) resolveCaller(w http.ResponseWriter, r *http.Request) (string, *models.WIFIdentity, bool) {
	if h == nil || h.tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "ME_UNAVAILABLE", "self-service endpoint is unavailable")
		return "", nil, false
	}
	tenant, err := h.tenant(r)
	if err != nil || tenant == "" {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
		return "", nil, false
	}
	identity := GetWIFIdentity(r.Context())
	if identity != nil && strings.TrimSpace(identity.PrincipalID) != "" {
		return tenant, identity, true
	}
	if h.development {
		return tenant, &models.WIFIdentity{
			PrincipalID: DevLocalPrincipalID,
			DisplayName: "Local Developer",
			IsWorkforce: true,
		}, true
	}
	Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
	return "", nil, false
}

// MeActiveTopUp describes an active top-up adjustment currently applied to a caller's budget.
type MeActiveTopUp struct {
	ID        string     `json:"id"`
	Amount    string     `json:"amount"`
	Unit      string     `json:"unit"`
	Currency  string     `json:"currency,omitempty"`
	WindowID  string     `json:"window_id,omitempty"`
	Model     string     `json:"model,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	GrantedBy string     `json:"granted_by,omitempty"`
	CreatedAt time.Time  `json:"created_at,omitempty"`
}

// MeBudgetWindow reports one window's effective counters for a multi-window budget.
// Nil limit/spent/held/remaining values mean unknown and are omitted rather than zero.
type MeBudgetWindow struct {
	ID                string     `json:"id,omitempty"`
	Limit             *string    `json:"limit,omitempty"`
	Spent             *string    `json:"spent,omitempty"`
	Held              *string    `json:"held,omitempty"`
	UnknownHeld       *string    `json:"unknown_held,omitempty"`
	UnknownAttempts   int        `json:"unknown_attempts,omitempty"`
	EstimatedRequests int64      `json:"estimated_requests,omitempty"` // in Spent, but settled with an estimate
	Remaining         *string    `json:"remaining,omitempty"`
	OverLimit         bool       `json:"over_limit,omitempty"`
	WindowStart       *time.Time `json:"window_start,omitempty"`
	WindowEnd         *time.Time `json:"window_end,omitempty"`
}

// MeBudget describes one effective direct budget visible to the authenticated principal.
type MeBudget struct {
	ID                string           `json:"id"`
	DisplayName       string           `json:"display_name,omitempty"`
	TierCategory      string           `json:"tier_category"`
	Partition         string           `json:"partition,omitempty"`
	ScopeKey          string           `json:"scope_key,omitempty"`
	OverrideGroup     string           `json:"override_group,omitempty"`
	Unit              string           `json:"unit"`
	Currency          string           `json:"currency,omitempty"`
	Counters          string           `json:"counters"`
	Limit             *string          `json:"limit,omitempty"`
	Spent             *string          `json:"spent,omitempty"`
	Held              *string          `json:"held,omitempty"`
	UnknownHeld       *string          `json:"unknown_held,omitempty"`
	UnknownAttempts   int              `json:"unknown_attempts,omitempty"`
	EstimatedRequests int64            `json:"estimated_requests,omitempty"` // in Spent, but settled with an estimate
	Remaining         *string          `json:"remaining,omitempty"`
	OverLimit         bool             `json:"over_limit,omitempty"`
	WindowID          string           `json:"window_id,omitempty"`
	WindowStart       *time.Time       `json:"window_start,omitempty"`
	WindowEnd         *time.Time       `json:"window_end,omitempty"`
	Windows           []MeBudgetWindow `json:"windows,omitempty"`
	ActiveTopUps      []MeActiveTopUp  `json:"active_top_ups,omitempty"`
	CanRequestTopUp   bool             `json:"can_request_top_up"`
}

// MeBudgetCategoryRollup aggregates effective budgets by (tier_category, unit, currency)
// while preserving HasUnknown whenever any constituent budget has unknown counters.
type MeBudgetCategoryRollup struct {
	TierCategory string  `json:"tier_category"`
	Unit         string  `json:"unit"`
	Currency     string  `json:"currency,omitempty"`
	BudgetCount  int     `json:"budget_count"`
	Limit        *string `json:"limit,omitempty"`
	Spent        *string `json:"spent,omitempty"`
	Held         *string `json:"held,omitempty"`
	Remaining    *string `json:"remaining,omitempty"`
	HasUnknown   bool    `json:"has_unknown"`
}

// MeBudgetsResponse is returned by GET /api/v1/me/budgets.
type MeBudgetsResponse struct {
	PrincipalID      string                        `json:"principal_id"`
	PrincipalDisplay string                        `json:"principal_display,omitempty"`
	AsOf             time.Time                     `json:"as_of"`
	Budgets          []MeBudget                    `json:"budgets"`
	Summary          []MeBudgetCategoryRollup      `json:"summary"`
	SurveyQuestions  []budgets.TopUpSurveyQuestion `json:"survey_questions,omitempty"`
	TopUpURL         string                        `json:"top_up_url,omitempty"`
	// UnknownIncomplete is set when unknown_held and unknown_attempts are lower
	// bounds because not every open request of the caller could be read.
	UnknownIncomplete bool `json:"unknown_incomplete,omitempty"`
}

// GetBudgets handles GET /api/v1/me/budgets.
func (h *MeHandler) GetBudgets(w http.ResponseWriter, r *http.Request) {
	tenant, identity, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	if h.store == nil {
		Error(w, r, http.StatusServiceUnavailable, "BUDGETS_UNAVAILABLE", "budget store is not configured")
		return
	}
	all, err := LoadBudgets(r.Context(), h.store, tenant)
	var tree *budgets.Tree
	if err == nil {
		tree, err = budgets.NewTree(all)
	}
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "BUDGETS_UNAVAILABLE", "budgets are unavailable")
		return
	}
	facts, baseFact, err := h.meCallerFacts(r.Context(), tenant, identity, all)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "BUDGETS_UNAVAILABLE", "caller membership could not be resolved")
		return
	}
	effective, err := resolveDirectEffectiveBudgets(tree, facts)
	if err != nil {
		Error(w, r, http.StatusConflict, "QUOTA_BUDGET_AMBIGUOUS", err.Error())
		return
	}
	now := h.currentTime()
	items := make([]MeBudget, 0, len(effective))
	windowKeys := make([][]string, 0, len(effective))
	scales := make([]uint8, 0, len(effective))
	heldKeys := make(map[string]struct{})
	for _, b := range effective {
		item, keys, scale := h.buildMeBudgetItem(r.Context(), tenant, b, baseFact, now)
		items = append(items, item)
		windowKeys = append(windowKeys, keys)
		scales = append(scales, scale)
		for _, k := range keys {
			if k != "" {
				heldKeys[k] = struct{}{}
			}
		}
	}
	unknownComplete := true
	if len(heldKeys) > 0 {
		// Something is held, so the counters were read and there is an engine.
		holds, complete, err := h.connected.budgetEngine(tenant).PrincipalUnknownExposure(r.Context(), tenant, identity.PrincipalID, heldKeys)
		unknownComplete = err == nil && complete
		applyMeBudgetUnknownHolds(items, effective, windowKeys, scales, holds)
	}
	resp := MeBudgetsResponse{
		PrincipalID:       identity.PrincipalID,
		PrincipalDisplay:  principalDisplay(identity),
		AsOf:              now,
		Budgets:           items,
		UnknownIncomplete: !unknownComplete,
		Summary:           buildMeBudgetRollups(items),
		SurveyQuestions:   cloneSurveyQuestions(h.surveyQuestions),
		TopUpURL:          h.resolveTopUpURL(r.Context(), tenant),
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, resp)
}

func (h *MeHandler) resolveTopUpURL(ctx context.Context, tenant string) string {
	if h.connected != nil && h.connected.Quota != nil {
		if u := h.connected.Quota.ResolveSelfServiceTopUpURL(ctx, tenant, ""); u != "" {
			return u
		}
	}
	return h.defaultTopUpURL
}

func (h *MeHandler) meCallerFacts(ctx context.Context, tenant string, identity *models.WIFIdentity, all []budgets.Budget) ([]budgets.Facts, budgets.Facts, error) {
	var rawFacts []budgets.Facts
	if h.connected != nil && h.connected.Store != nil {
		var err error
		rawFacts, err = h.connected.callerFacts(ctx, tenant, identity)
		if err != nil {
			return nil, budgets.Facts{}, err
		}
	} else {
		base := budgets.Facts{PrincipalID: identity.PrincipalID}
		source := auth.MembershipSource(identity.Provider, identity.PoolID)
		for _, g := range identityGroups(identity) {
			base.Groups = append(base.Groups, quotaplex.GroupRef{Source: source, ID: g})
		}
		if identity.ActorID != "" {
			base.AgentIDs = append(base.AgentIDs, identity.ActorID)
		} else if !identity.IsWorkforce {
			base.AgentIDs = append(base.AgentIDs, identity.PrincipalID)
		}
		rawFacts = []budgets.Facts{base}
	}
	baseFact := rawFacts[0]
	expanded := append([]budgets.Facts(nil), rawFacts...)
	probes := collectBudgetSelectorProbes(all)
	for _, probe := range probes {
		for _, f := range rawFacts {
			if f.Provider != "" || f.SurfaceID != "" || f.Model != "" {
				continue
			}
			pf := f
			pf.Provider = probe.provider
			pf.SurfaceID = probe.surfaceID
			pf.Model = probe.model
			expanded = append(expanded, pf)
		}
	}
	return expanded, baseFact, nil
}

type budgetSelectorProbe struct {
	provider  string
	surfaceID string
	model     string
}

func collectBudgetSelectorProbes(all []budgets.Budget) []budgetSelectorProbe {
	seen := map[budgetSelectorProbe]bool{}
	var out []budgetSelectorProbe
	for _, b := range all {
		if len(b.Members.Providers) == 0 && len(b.Members.Surfaces) == 0 &&
			len(b.Members.Models) == 0 && len(b.Members.ModelPrefixes) == 0 {
			continue
		}
		p := budgetSelectorProbe{}
		if len(b.Members.Providers) > 0 {
			p.provider = b.Members.Providers[0]
		}
		if len(b.Members.Surfaces) > 0 {
			p.surfaceID = b.Members.Surfaces[0]
		}
		if len(b.Members.Models) > 0 {
			p.model = b.Members.Models[0]
		} else if len(b.Members.ModelPrefixes) > 0 {
			p.model = b.Members.ModelPrefixes[0]
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func resolveDirectEffectiveBudgets(tree *budgets.Tree, facts []budgets.Facts) ([]budgets.Budget, error) {
	byID := map[string]budgets.Budget{}
	for _, f := range facts {
		matches, err := tree.ResolveStrict(f)
		if err != nil {
			return nil, err
		}
		for _, m := range matches {
			if !m.Direct {
				continue
			}
			byID[m.ID] = m.Budget
		}
	}
	out := make([]budgets.Budget, 0, len(byID))
	for _, b := range byID {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (h *MeHandler) buildMeBudgetItem(ctx context.Context, tenant string, b budgets.Budget, baseFact budgets.Facts, now time.Time) (MeBudget, []string, uint8) {
	ew := b.EffectiveWindows()
	var winID string
	if len(b.Windows) > 0 {
		winID = b.Windows[0].ID
	}
	item := MeBudget{
		ID:              b.ID,
		DisplayName:     b.DisplayName,
		TierCategory:    classifyBudgetTierCategory(ctx, h.store, tenant, b),
		Partition:       b.Partition,
		OverrideGroup:   b.OverrideGroup,
		Unit:            b.EffectiveUnit(),
		Currency:        b.EffectiveCurrency(),
		Counters:        "unavailable",
		WindowID:        winID,
		CanRequestTopUp: b.AllowsSelfServiceTopUp() && b.IsPartitioned() && b.EffectivePartition() == budgets.PartitionPerPrincipal,
	}
	scopeKey, scopeErr := b.ScopeKey(baseFact)
	if scopeErr == nil {
		item.ScopeKey = scopeKey
	}
	if b.IsPartitioned() && scopeErr == nil && scopeKey != "" {
		topUps, adjErr := h.activeTopUpsForBudget(ctx, tenant, b, scopeKey, now)
		if adjErr == nil {
			item.ActiveTopUps = topUps
		}
	}
	if scopeErr == nil && h.connected != nil {
		if bals, scale, err := h.budgetWindowBalances(ctx, tenant, b, scopeKey, now); err == nil && len(bals) > 0 {
			populateMeBudgetCounters(&item, b, bals, scale)
			keys := make([]string, len(bals))
			for i, bal := range bals {
				if bal.Held > 0 {
					keys[i] = bal.Key
				}
			}
			return item, keys, scale
		}
	}
	// Counters unavailable: keep spent/held/remaining nil (NEVER 0!), and try to
	// report current window boundaries if deterministically resolvable.
	if len(ew) > 0 {
		if win, err := budgets.ResolveWindow(ew[0].Window, now); err == nil {
			ws, we := win.Start.UTC(), win.End.UTC()
			item.WindowStart = &ws
			item.WindowEnd = &we
		}
	}
	return item, nil, 0
}

func applyMeBudgetUnknownHolds(items []MeBudget, defs []budgets.Budget, windowKeys [][]string, scales []uint8, holds map[string]quotaplex.UnknownBudgetHold) {
	for i := range items {
		keys := windowKeys[i]
		if len(keys) == 0 {
			continue
		}
		if h0, ok := holds[keys[0]]; ok && h0.Attempts > 0 {
			amt := budgetAmount(defs[i], h0.Amount, scales[i])
			items[i].UnknownHeld = &amt
			items[i].UnknownAttempts = h0.Attempts
		}
		for wi := range items[i].Windows {
			if wi >= len(keys) {
				break
			}
			if hw, ok := holds[keys[wi]]; ok && hw.Attempts > 0 {
				amt := budgetAmount(defs[i], hw.Amount, scales[i])
				items[i].Windows[wi].UnknownHeld = &amt
				items[i].Windows[wi].UnknownAttempts = hw.Attempts
			}
		}
	}
}

func (h *MeHandler) budgetWindowBalances(ctx context.Context, tenant string, b budgets.Budget, scopeKey string, now time.Time) ([]quotaplex.DrawBalance, uint8, error) {
	if h.connected == nil {
		return nil, 0, errors.New("QuotaPlex is not enabled")
	}
	engine := h.connected.budgetEngine(tenant)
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
		src := h.adjustments
		if !quotaInterfacePresent(src) {
			src = h.connected.effectiveAdjustmentSource()
		}
		if quotaInterfacePresent(src) {
			adjs, aerr := loadBudgetAdjustmentsForScope(ctx, src, tenant, b, scopeKey)
			if aerr != nil {
				return nil, 0, aerr
			}
			if len(adjs) > 0 {
				draws, _, err = budgets.ApplyAdjustments(draws, b, scale, "", now, adjs...)
				if err != nil {
					return nil, 0, err
				}
			}
		}
	}
	bals := make([]quotaplex.DrawBalance, 0, len(draws))
	for _, d := range draws {
		bal, berr := engine.DrawBalance(ctx, tenant, d, now)
		if berr != nil {
			return nil, 0, berr
		}
		bals = append(bals, bal)
	}
	return bals, scale, nil
}

func loadBudgetAdjustmentsForScope(ctx context.Context, src AdjustmentSource, tenant string, b budgets.Budget, scopeKey string) ([]*budgets.Adjustment, error) {
	var adjs []*budgets.Adjustment
	if b.OverrideGroup != "" {
		ogAdj, found, err := src.Get(ctx, tenant, budgets.AdjustmentTargetOverrideGroup, b.OverrideGroup, scopeKey)
		if err != nil {
			return nil, err
		}
		if found && ogAdj != nil {
			adjs = append(adjs, ogAdj)
		}
	}
	bAdj, found, err := src.Get(ctx, tenant, budgets.AdjustmentTargetBudget, b.ID, scopeKey)
	if err != nil {
		return nil, err
	}
	if found && bAdj != nil {
		adjs = append(adjs, bAdj)
	}
	return adjs, nil
}

func populateMeBudgetCounters(item *MeBudget, b budgets.Budget, bals []quotaplex.DrawBalance, scale uint8) {
	bal := bals[0]
	limitStr := budgetAmount(b, bal.Limit, scale)
	spentStr := budgetAmount(b, bal.Consumed, scale)
	heldStr := budgetAmount(b, bal.Held, scale)
	remStr := budgetAmount(b, bal.Available, scale)
	ws, we := bal.Window.Start.UTC(), bal.Window.End.UTC()

	item.Counters = "available"
	item.Limit = &limitStr
	item.Spent = &spentStr
	item.Held = &heldStr
	item.Remaining = &remStr
	item.OverLimit = bal.Available < 0
	item.EstimatedRequests = bal.Estimated
	item.WindowStart = &ws
	item.WindowEnd = &we

	if len(b.Windows) == 0 {
		return
	}
	item.Windows = make([]MeBudgetWindow, 0, len(bals))
	for i, wb := range bals {
		if wb.Available < 0 {
			item.OverLimit = true
		}
		wl := budgetAmount(b, wb.Limit, scale)
		wsp := budgetAmount(b, wb.Consumed, scale)
		wh := budgetAmount(b, wb.Held, scale)
		wr := budgetAmount(b, wb.Available, scale)
		wStart, wEnd := wb.Window.Start.UTC(), wb.Window.End.UTC()
		item.Windows = append(item.Windows, MeBudgetWindow{
			ID:                b.Windows[i].ID,
			Limit:             &wl,
			Spent:             &wsp,
			Held:              &wh,
			Remaining:         &wr,
			OverLimit:         wb.Available < 0,
			EstimatedRequests: wb.Estimated,
			WindowStart:       &wStart,
			WindowEnd:         &wEnd,
		})
	}
}

func (h *MeHandler) activeTopUpsForBudget(ctx context.Context, tenant string, b budgets.Budget, scopeKey string, now time.Time) ([]MeActiveTopUp, error) {
	src := h.adjustments
	if !quotaInterfacePresent(src) {
		return nil, nil
	}
	var adjs []*budgets.Adjustment
	if b.OverrideGroup != "" {
		ogAdj, found, err := src.Get(ctx, tenant, budgets.AdjustmentTargetOverrideGroup, b.OverrideGroup, scopeKey)
		if err != nil {
			return nil, err
		}
		if found && ogAdj != nil {
			adjs = append(adjs, ogAdj)
		}
	}
	bAdj, found, err := src.Get(ctx, tenant, budgets.AdjustmentTargetBudget, b.ID, scopeKey)
	if err != nil {
		return nil, err
	}
	if found && bAdj != nil {
		adjs = append(adjs, bAdj)
	}
	var out []MeActiveTopUp
	for _, adj := range adjs {
		for _, e := range adj.Entries {
			if e.Mode != budgets.AdjustmentModeTopUp {
				continue
			}
			if e.ExpiresAt != nil && !now.Before(e.ExpiresAt.UTC()) {
				continue
			}
			var expCopy *time.Time
			if e.ExpiresAt != nil {
				t := e.ExpiresAt.UTC()
				expCopy = &t
			}
			out = append(out, MeActiveTopUp{
				ID:        e.ID,
				Amount:    e.Amount,
				Unit:      e.Unit,
				Currency:  e.Currency,
				WindowID:  e.WindowID,
				Model:     e.Model,
				ExpiresAt: expCopy,
				Reason:    e.Reason,
				GrantedBy: e.GrantedBy,
				CreatedAt: e.CreatedAt,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		ti, tj := out[i].ExpiresAt, out[j].ExpiresAt
		if ti != nil && tj != nil && !ti.Equal(*tj) {
			return ti.Before(*tj)
		}
		if (ti != nil) != (tj != nil) {
			return ti != nil
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func classifyBudgetTierCategory(ctx context.Context, store resources.Store, tenant string, b budgets.Budget) string {
	if !b.IsPartitioned() {
		return TierCategoryShared
	}
	var signals []string
	for _, surfID := range b.Members.Surfaces {
		signals = append(signals, classifySurfaceIDTier(ctx, store, tenant, surfID))
	}
	for _, prov := range b.Members.Providers {
		signals = append(signals, classifyProviderTierCategory(prov))
	}
	source := reconcileTierSignals(signals)
	// The same pool endpoint can serve Google and partner models. Explicit
	// model selectors refine its display category without changing billing.
	if len(b.Members.Models)+len(b.Members.ModelPrefixes) == 0 || (len(signals) != 0 && source != TierCategory1PPool) {
		return source
	}
	signals = signals[:0]
	for _, m := range b.Members.Models {
		signals = append(signals, classifyModelTierCategory(m))
	}
	for _, pfx := range b.Members.ModelPrefixes {
		signals = append(signals, classifyModelTierCategory(pfx))
	}
	models := reconcileTierSignals(signals)
	if source == TierCategory1PPool && models == TierCategory1PPAYG {
		return TierCategory1PPool
	}
	return models
}

func classifySurfaceIDTier(ctx context.Context, store resources.Store, tenant, surfaceID string) string {
	if store == nil || tenant == "" || surfaceID == "" {
		return TierCategoryUnknown
	}
	rec, err := store.Get(ctx, tenant, "model-surface", surfaceID)
	if err != nil {
		return TierCategoryUnknown
	}
	var conn ModelConnection
	if json.Unmarshal(rec.Spec, &conn) != nil || conn.Surface.ID != surfaceID {
		return TierCategoryUnknown
	}
	return classifySurfaceTierCategory(conn.Surface)
}

func classifySurfaceTierCategory(surf modelapi.Surface) string {
	if surf.IsBusinessAICode() || surf.IsCloudCodePA() {
		return TierCategory1PPool
	}
	if surf.Provider != nil {
		return classifyProviderTierCategory(surf.Provider.ID)
	}
	if surf.Publisher == "" || strings.EqualFold(surf.Publisher, "google") {
		return TierCategory1PPAYG
	}
	return TierCategory3PPAYG
}

func classifyProviderTierCategory(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case modelapi.ProviderBusinessAICode, modelapi.ProviderCloudCodePA:
		return TierCategory1PPool
	case "google", "vertex", "google-vertex", "gemini", modelapi.ProviderGeminiDeveloper, "google-genai":
		return TierCategory1PPAYG
	case modelapi.ProviderAnthropic, modelapi.ProviderOpenAI, modelapi.ProviderAzureOpenAI,
		modelapi.ProviderBedrock, modelapi.ProviderOpenAICompatible,
		"vertex-anthropic", "cohere", "mistral", "deepseek", "xai", "meta",
		"groq", "together", "fireworks", "perplexity", "openrouter":
		return TierCategory3PPAYG
	default:
		return TierCategoryUnknown
	}
}

func classifyModelTierCategory(model string) string {
	lower := strings.ToLower(strings.TrimSpace(model))
	for _, pfx := range []string{"gemini-", "gemma-", "imagen-", "veo-"} {
		if strings.HasPrefix(lower, pfx) {
			return TierCategory1PPAYG
		}
	}
	for _, pfx := range []string{"claude-", "gpt-", "o1", "o3", "o4", "chatgpt-", "deepseek-", "mistral-", "llama", "grok-", "qwen", "command-"} {
		if strings.HasPrefix(lower, pfx) {
			return TierCategory3PPAYG
		}
	}
	return TierCategoryUnknown
}

func reconcileTierSignals(signals []string) string {
	if len(signals) == 0 {
		return TierCategoryUnknown
	}
	first := signals[0]
	if first == TierCategoryUnknown {
		return TierCategoryUnknown
	}
	for _, s := range signals[1:] {
		if s != first {
			return TierCategoryUnknown
		}
	}
	return first
}

type rollupAccumulator struct {
	tierCategory string
	unit         string
	currency     string
	budgetCount  int
	knownCount   int
	hasUnknown   bool
	scale        int
	limitSum     *big.Rat
	spentSum     *big.Rat
	heldSum      *big.Rat
	remSum       *big.Rat
}

func (a *rollupAccumulator) addMetric(dst **big.Rat, val *string) bool {
	if val == nil || *val == "" {
		return false
	}
	rat, ok := new(big.Rat).SetString(*val)
	if !ok {
		return false
	}
	if *dst == nil {
		*dst = new(big.Rat)
	}
	(*dst).Add(*dst, rat)
	if _, frac, hasDot := strings.Cut(*val, "."); hasDot && len(frac) > a.scale {
		a.scale = len(frac)
	}
	return true
}

func buildMeBudgetRollups(items []MeBudget) []MeBudgetCategoryRollup {
	type rollupKey struct {
		tier     string
		unit     string
		currency string
	}
	groups := map[rollupKey]*rollupAccumulator{}
	for _, item := range items {
		k := rollupKey{tier: item.TierCategory, unit: item.Unit, currency: item.Currency}
		acc := groups[k]
		if acc == nil {
			acc = &rollupAccumulator{tierCategory: item.TierCategory, unit: item.Unit, currency: item.Currency}
			groups[k] = acc
		}
		acc.budgetCount++
		if item.Counters != "available" || item.Limit == nil || item.Spent == nil || item.Held == nil || item.Remaining == nil {
			acc.hasUnknown = true
			continue
		}
		okL := acc.addMetric(&acc.limitSum, item.Limit)
		okS := acc.addMetric(&acc.spentSum, item.Spent)
		okH := acc.addMetric(&acc.heldSum, item.Held)
		okR := acc.addMetric(&acc.remSum, item.Remaining)
		if okL && okS && okH && okR {
			acc.knownCount++
		} else {
			acc.hasUnknown = true
		}
	}
	out := make([]MeBudgetCategoryRollup, 0, len(groups))
	for _, acc := range groups {
		row := MeBudgetCategoryRollup{
			TierCategory: acc.tierCategory,
			Unit:         acc.unit,
			Currency:     acc.currency,
			BudgetCount:  acc.budgetCount,
			HasUnknown:   acc.hasUnknown,
		}
		if acc.knownCount > 0 {
			row.Limit = formatRatPtr(acc.limitSum, acc.scale)
			row.Spent = formatRatPtr(acc.spentSum, acc.scale)
			row.Held = formatRatPtr(acc.heldSum, acc.scale)
			row.Remaining = formatRatPtr(acc.remSum, acc.scale)
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TierCategory != out[j].TierCategory {
			return out[i].TierCategory < out[j].TierCategory
		}
		if out[i].Unit != out[j].Unit {
			return out[i].Unit < out[j].Unit
		}
		return out[i].Currency < out[j].Currency
	})
	return out
}

func formatRatPtr(r *big.Rat, scale int) *string {
	if r == nil {
		return nil
	}
	s := r.FloatString(scale)
	return &s
}

// MeUsageResponse is returned by GET /api/v1/me/usage.
type MeUsageResponse struct {
	PrincipalID      string                          `json:"principal_id"`
	PrincipalDisplay string                          `json:"principal_display,omitempty"`
	Bucket           string                          `json:"bucket"`
	Since            *time.Time                      `json:"since,omitempty"`
	Until            *time.Time                      `json:"until,omitempty"`
	ByModel          []usageledger.SummaryGroup      `json:"by_model"`
	ByBillingTier    []usageledger.SummaryGroup      `json:"by_billing_tier"`
	ByWorkflowLoop   []usageledger.SummaryGroup      `json:"by_workflow_loop"`
	ByWindow         []usageledger.SummaryGroup      `json:"by_window"`
	Totals           usageledger.SummaryGroup        `json:"totals"`
	Completeness     usageledger.SummaryCompleteness `json:"completeness"`
	RecordsScanned   int64                           `json:"records_scanned"`
	Truncated        bool                            `json:"truncated"`
}

// GetUsage handles GET /api/v1/me/usage with strict single-principal visibility.
func (h *MeHandler) GetUsage(w http.ResponseWriter, r *http.Request) {
	tenant, identity, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	if h.ledger == nil {
		Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_UNAVAILABLE", "usage ledger is not configured")
		return
	}
	filter, bucket, mergeSources, status, code, msg := parseMeUsageQuery(r, identity.PrincipalID)
	if status != 0 {
		Error(w, r, status, code, msg)
		return
	}
	// Strictly lock visibility to the verified caller principal regardless of roles.
	filter.Visibility = []string{identity.PrincipalID}

	byModel, err := usageledger.Summarize(r.Context(), h.ledger, tenant, usageledger.SummaryQuery{
		Filter: filter, GroupBy: []string{"model_id"}, MergeSources: mergeSources, WriteLoss: h.writeLoss,
	})
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_ERROR", "usage ledger unavailable")
		return
	}
	byTier, err := usageledger.Summarize(r.Context(), h.ledger, tenant, usageledger.SummaryQuery{
		Filter: filter, GroupBy: []string{"billing_tier"}, MergeSources: mergeSources, WriteLoss: h.writeLoss,
	})
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_ERROR", "usage ledger unavailable")
		return
	}
	byLoop, err := usageledger.Summarize(r.Context(), h.ledger, tenant, usageledger.SummaryQuery{
		Filter: filter, GroupBy: []string{"workflow_loop"}, MergeSources: mergeSources, WriteLoss: h.writeLoss,
	})
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_ERROR", "usage ledger unavailable")
		return
	}
	byWindow, err := usageledger.Summarize(r.Context(), h.ledger, tenant, usageledger.SummaryQuery{
		Filter: filter, Bucket: bucket, MergeSources: mergeSources, WriteLoss: h.writeLoss,
	})
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_ERROR", "usage ledger unavailable")
		return
	}
	totalsSum, err := usageledger.Summarize(r.Context(), h.ledger, tenant, usageledger.SummaryQuery{
		Filter: filter, MergeSources: true, WriteLoss: h.writeLoss,
	})
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_ERROR", "usage ledger unavailable")
		return
	}

	totals := emptySummaryGroup()
	if len(totalsSum.Groups) > 0 {
		totals = totalsSum.Groups[0]
	}
	truncated := byModel.Truncated || byTier.Truncated || byLoop.Truncated || byWindow.Truncated || totalsSum.Truncated
	knownFailures := h.writeLoss.Count(tenant)
	resp := MeUsageResponse{
		PrincipalID:      identity.PrincipalID,
		PrincipalDisplay: principalDisplay(identity),
		Bucket:           bucket,
		ByModel:          nonNilSummaryGroups(byModel.Groups),
		ByBillingTier:    nonNilSummaryGroups(byTier.Groups),
		ByWorkflowLoop:   nonNilSummaryGroups(byLoop.Groups),
		ByWindow:         nonNilSummaryGroups(byWindow.Groups),
		Totals:           totals,
		Completeness: usageledger.SummaryCompleteness{
			Complete:           knownFailures == 0 && !truncated,
			KnownWriteFailures: knownFailures,
		},
		RecordsScanned: totalsSum.RecordsScanned,
		Truncated:      truncated,
	}
	if !filter.Since.IsZero() {
		t := filter.Since.UTC()
		resp.Since = &t
	}
	if !filter.Until.IsZero() {
		t := filter.Until.UTC()
		resp.Until = &t
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, resp)
}

func emptySummaryGroup() usageledger.SummaryGroup {
	return usageledger.SummaryGroup{
		Key:           map[string]string{},
		Tokens:        map[string]int64{},
		TokensUnknown: map[string]int64{},
		Cost:          []usageledger.CostTotal{},
	}
}

func nonNilSummaryGroups(in []usageledger.SummaryGroup) []usageledger.SummaryGroup {
	if in == nil {
		return []usageledger.SummaryGroup{}
	}
	return in
}

func parseMeUsageQuery(r *http.Request, callerPrincipal string) (usageledger.Filter, string, bool, int, string, string) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return usageledger.Filter{}, "", false, http.StatusBadRequest, "INVALID_QUERY", "malformed query string"
	}
	if vals, present := values["principal_id"]; present {
		if len(vals) != 1 || strings.TrimSpace(vals[0]) == "" {
			return usageledger.Filter{}, "", false, http.StatusBadRequest, "INVALID_QUERY", "principal_id must appear once and not be empty"
		}
		if vals[0] != callerPrincipal {
			return usageledger.Filter{}, "", false, http.StatusForbidden, "ME_SCOPE_FORBIDDEN", "cannot query usage for another principal on /me/usage"
		}
	}
	allowed := map[string]bool{
		"principal_id": true, "since": true, "until": true, "bucket": true,
		"model_id": true, "provider": true, "billing_tier": true, "workflow_loop": true,
		"source": true, "merge_sources": true,
	}
	for k, v := range values {
		if !allowed[k] {
			return usageledger.Filter{}, "", false, http.StatusBadRequest, "INVALID_QUERY", "unknown query parameter " + strconv.Quote(k)
		}
		if len(v) != 1 || len(v[0]) > usageledger.MaxTextLength {
			return usageledger.Filter{}, "", false, http.StatusBadRequest, "INVALID_QUERY", "invalid query parameter " + strconv.Quote(k)
		}
	}
	f := usageledger.Filter{
		ModelID:      values.Get("model_id"),
		Provider:     values.Get("provider"),
		BillingTier:  values.Get("billing_tier"),
		WorkflowLoop: values.Get("workflow_loop"),
		Source:       values.Get("source"),
	}
	if err := validateMeUsageEnums(&f, values); err != nil {
		return usageledger.Filter{}, "", false, http.StatusBadRequest, "INVALID_QUERY", err.Error()
	}
	bucket := values.Get("bucket")
	if bucket == "" {
		bucket = usageledger.BucketDay
	}
	if err := usageledger.ValidateBucket(bucket); err != nil {
		return usageledger.Filter{}, "", false, http.StatusBadRequest, "INVALID_QUERY", "bucket must be hour or day"
	}
	mergeSources := f.Source == ""
	if rawMerge := values.Get("merge_sources"); rawMerge != "" {
		switch rawMerge {
		case "true":
			if f.Source != "" {
				return usageledger.Filter{}, "", false, http.StatusBadRequest, "INVALID_QUERY", "merge_sources applies only without a source filter"
			}
			mergeSources = true
		case "false":
			mergeSources = false
		default:
			return usageledger.Filter{}, "", false, http.StatusBadRequest, "INVALID_QUERY", "merge_sources must be true or false"
		}
	}
	return f, bucket, mergeSources, 0, "", ""
}

func validateMeUsageEnums(f *usageledger.Filter, values url.Values) error {
	switch f.BillingTier {
	case "", usageledger.BillingTierIncludedPool, usageledger.BillingTier1PPAYG, usageledger.BillingTier3PPAYG, usageledger.BillingTierUnknown:
	default:
		return errors.New("billing_tier must be included_pool, 1p_payg, 3p_payg or unknown")
	}
	switch f.WorkflowLoop {
	case "", usageledger.WorkflowLoopInner, usageledger.WorkflowLoopOuter, usageledger.WorkflowLoopUnknown:
	default:
		return errors.New("workflow_loop must be inner_loop, outer_loop or unknown")
	}
	switch f.Source {
	case "", usageledger.SourceManaged, usageledger.SourceReported, usageledger.SourceEgressCallout:
	default:
		return errors.New("source must be managed, reported or egress_callout")
	}
	for name, dst := range map[string]*time.Time{"since": &f.Since, "until": &f.Until} {
		if raw := values.Get(name); raw != "" {
			t, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				return errors.New(name + " must be an RFC3339 timestamp")
			}
			*dst = t.UTC()
		}
	}
	if !f.Since.IsZero() && !f.Until.IsZero() && !f.Until.After(f.Since) {
		return errors.New("until must be after since")
	}
	return nil
}

// CreateTopUpRequestBody is the strict request payload for POST /api/v1/me/top-up-requests.
type CreateTopUpRequestBody struct {
	BudgetID        string            `json:"budget_id"`
	WindowID        string            `json:"window_id,omitempty"`
	RequestedAmount string            `json:"requested_amount"`
	Justification   string            `json:"justification"`
	SurveyResponses map[string]string `json:"survey_responses,omitempty"`
}

// ListTopUpRequests handles GET /api/v1/me/top-up-requests.
func (h *MeHandler) ListTopUpRequests(w http.ResponseWriter, r *http.Request) {
	tenant, identity, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	if h.topUpStore == nil {
		Error(w, r, http.StatusServiceUnavailable, "TOP_UP_UNAVAILABLE", "top-up request store is not configured")
		return
	}
	filter, status, code, msg := parseMeTopUpListQuery(r, identity.PrincipalID)
	if status != 0 {
		Error(w, r, status, code, msg)
		return
	}
	items, err := h.topUpStore.List(r.Context(), tenant, filter, h.currentTime())
	if err != nil {
		writeMeTopUpError(w, r, err)
		return
	}
	if items == nil {
		items = []budgets.TopUpRequest{}
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, map[string]any{"top_up_requests": items})
}

func parseMeTopUpListQuery(r *http.Request, callerPrincipal string) (budgets.TopUpFilter, int, string, string) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return budgets.TopUpFilter{}, http.StatusBadRequest, "INVALID_QUERY", "malformed query string"
	}
	if vals, present := values["principal_id"]; present {
		if len(vals) != 1 || strings.TrimSpace(vals[0]) == "" {
			return budgets.TopUpFilter{}, http.StatusBadRequest, "INVALID_QUERY", "principal_id must appear once and not be empty"
		}
		if vals[0] != callerPrincipal {
			return budgets.TopUpFilter{}, http.StatusForbidden, "ME_SCOPE_FORBIDDEN", "cannot query top-up requests for another principal on /me/top-up-requests"
		}
	}
	allowed := map[string]bool{"principal_id": true, "status": true, "budget_id": true, "limit": true}
	for k, v := range values {
		if !allowed[k] {
			return budgets.TopUpFilter{}, http.StatusBadRequest, "INVALID_QUERY", "unknown query parameter " + strconv.Quote(k)
		}
		if len(v) != 1 {
			return budgets.TopUpFilter{}, http.StatusBadRequest, "INVALID_QUERY", "query parameter " + strconv.Quote(k) + " must appear once"
		}
	}
	limit := meDefaultListLimit
	if raw := strings.TrimSpace(values.Get("limit")); raw != "" {
		lim, perr := strconv.Atoi(raw)
		if perr != nil || lim < 1 || lim > meMaxListLimit {
			return budgets.TopUpFilter{}, http.StatusBadRequest, "INVALID_QUERY", fmt.Sprintf("limit must be between 1 and %d", meMaxListLimit)
		}
		limit = lim
	}
	return budgets.TopUpFilter{
		PrincipalID: callerPrincipal,
		Status:      strings.TrimSpace(values.Get("status")),
		BudgetID:    strings.TrimSpace(values.Get("budget_id")),
		Limit:       limit,
	}, 0, "", ""
}

// CreateTopUpRequest handles POST /api/v1/me/top-up-requests.
func (h *MeHandler) CreateTopUpRequest(w http.ResponseWriter, r *http.Request) {
	tenant, identity, ok := h.resolveCaller(w, r)
	if !ok {
		return
	}
	if h.topUpStore == nil || h.store == nil {
		Error(w, r, http.StatusServiceUnavailable, "TOP_UP_UNAVAILABLE", "top-up request store is not configured")
		return
	}
	body, err := decodeCreateTopUpBody(r)
	if err != nil {
		budgetFieldError(w, r, err)
		return
	}
	b, ok := h.resolveDirectMemberBudget(w, r, tenant, identity, body.BudgetID)
	if !ok {
		return
	}
	if !b.AllowsSelfServiceTopUp() {
		budgetFieldError(w, r, withField("budget_id", fmt.Errorf("budget %q does not allow self-service top-up requests", b.ID)))
		return
	}
	if !b.IsPartitioned() || b.EffectivePartition() != budgets.PartitionPerPrincipal {
		budgetFieldError(w, r, withField("budget_id", fmt.Errorf("budget %q must be partitioned per_principal for self-service top-ups", b.ID)))
		return
	}
	if err := budgets.ValidateSurveyResponses(h.surveyQuestions, body.SurveyResponses); err != nil {
		budgetFieldError(w, r, err)
		return
	}
	now := h.currentTime()
	scopeKey := "principal:" + identity.PrincipalID
	winID, winStart, winEnd, scale, err := h.resolveTopUpWindow(tenant, b, scopeKey, strings.TrimSpace(body.WindowID), now)
	if err != nil {
		budgetFieldError(w, r, err)
		return
	}
	reqAmount := strings.TrimSpace(body.RequestedAmount)
	hasEngine := h.connected != nil && h.connected.budgetEngine(tenant) != nil
	if err := validatePositiveBudgetAmountForTarget(b, scale, hasEngine, reqAmount, "requested_amount"); err != nil {
		budgetFieldError(w, r, err)
		return
	}
	candidate := budgets.TopUpRequest{
		TenantID:         tenant,
		BudgetID:         b.ID,
		OverrideGroup:    b.OverrideGroup,
		ScopeKey:         scopeKey,
		PrincipalID:      identity.PrincipalID,
		PrincipalDisplay: principalDisplay(identity),
		WindowID:         winID,
		WindowStart:      winStart,
		WindowEnd:        winEnd,
		Unit:             b.EffectiveUnit(),
		Currency:         b.EffectiveCurrency(),
		RequestedAmount:  reqAmount,
		Justification:    body.Justification,
		SurveyResponses:  body.SurveyResponses,
		ApproverGroups:   slices.Clone(h.approverGroups),
		ApproverRoles:    slices.Clone(h.approverRoles),
		ExpiresAt:        winEnd,
	}
	saved, err := h.topUpStore.Create(r.Context(), candidate, now)
	if err != nil {
		writeMeTopUpError(w, r, err)
		return
	}
	emitBudgetTopUpRequestedAlert(h.alerts, tenant, saved)
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusCreated, saved)
}

func decodeCreateTopUpBody(r *http.Request) (CreateTopUpRequestBody, error) {
	var body CreateTopUpRequestBody
	raw, err := io.ReadAll(io.LimitReader(r.Body, meTopUpMaxBodyBytes+1))
	if err != nil || len(raw) > meTopUpMaxBodyBytes {
		return body, errors.New("bounded JSON payload required")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return body, errors.New("JSON object required")
	}
	if err := modelapi.ValidateJSON(trimmed); err != nil {
		return body, err
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return body, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return body, errors.New("trailing JSON data")
	}
	body.BudgetID = strings.TrimSpace(body.BudgetID)
	if body.BudgetID == "" {
		return body, withField("budget_id", errors.New("budget_id is required"))
	}
	return body, nil
}

func (h *MeHandler) resolveDirectMemberBudget(w http.ResponseWriter, r *http.Request, tenant string, identity *models.WIFIdentity, budgetID string) (budgets.Budget, bool) {
	all, err := LoadBudgets(r.Context(), h.store, tenant)
	var tree *budgets.Tree
	if err == nil {
		tree, err = budgets.NewTree(all)
	}
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "BUDGETS_UNAVAILABLE", "budgets are unavailable")
		return budgets.Budget{}, false
	}
	b, found := tree.Get(budgetID)
	if !found {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "budget not found")
		return budgets.Budget{}, false
	}
	facts, _, err := h.meCallerFacts(r.Context(), tenant, identity, all)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "BUDGETS_UNAVAILABLE", "caller membership could not be resolved")
		return budgets.Budget{}, false
	}
	for _, f := range facts {
		if tree.DirectMember(budgetID, f) {
			return b, true
		}
	}
	// Non-members learn nothing about budgets they do not directly belong to.
	Error(w, r, http.StatusNotFound, "NOT_FOUND", "budget not found")
	return budgets.Budget{}, false
}

func (h *MeHandler) resolveTopUpWindow(tenant string, b budgets.Budget, scopeKey, requestedWindowID string, now time.Time) (string, time.Time, time.Time, uint8, error) {
	var meters map[string]quotaplex.Meter
	if h.connected != nil {
		if eng := h.connected.budgetEngine(tenant); eng != nil {
			meters = eng.PolicyMeters()
		}
	}
	scale, err := adjustmentTargetScale(b, meters)
	if err != nil {
		return "", time.Time{}, time.Time{}, 0, withField("limit/currency", err)
	}
	draws, err := b.Draws(scale, scopeKey)
	if err != nil || len(draws) == 0 {
		return "", time.Time{}, time.Time{}, 0, withField("budget_id", errors.New("budget window could not be resolved"))
	}
	chosen := draws[0]
	if requestedWindowID != "" {
		found := false
		for _, d := range draws {
			if d.WindowID == requestedWindowID {
				chosen = d
				found = true
				break
			}
		}
		if !found {
			return "", time.Time{}, time.Time{}, 0, withField("window_id", fmt.Errorf("budget %q has no window %q", b.ID, requestedWindowID))
		}
	}
	win, err := chosen.Period.Resolve(now)
	if err != nil || !win.End.After(now) {
		return "", time.Time{}, time.Time{}, 0, withField("window_id", errors.New("budget window could not be resolved"))
	}
	if chosen.Period.Kind == "rolling" && chosen.Period.Duration > 0 {
		utcNow := now.UTC()
		return chosen.WindowID, utcNow.Add(-chosen.Period.Duration), utcNow.Add(chosen.Period.Duration), scale, nil
	}
	return chosen.WindowID, win.Start.UTC(), win.End.UTC(), scale, nil
}

func validatePositiveBudgetAmountForTarget(b budgets.Budget, scale uint8, hasEngine bool, amount, field string) error {
	unit := b.EffectiveUnit()
	checkScale := scale
	if unit == budgets.UnitCost {
		if !hasEngine {
			if _, frac, ok := strings.Cut(amount, "."); ok && uint8(len(frac)) > checkScale {
				if len(frac) > 18 {
					return withField(field, fmt.Errorf("%s exceeds maximum cost precision", field))
				}
				checkScale = uint8(len(frac))
			}
		}
	} else {
		checkScale = 0
	}
	parsed, err := budgets.ParseAmount(amount, checkScale)
	if err != nil {
		return withField(field, err)
	}
	if parsed <= 0 {
		return withField(field, fmt.Errorf("%s must be positive", field))
	}
	return nil
}

func writeMeTopUpError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, budgets.ErrDuplicatePendingTopUp):
		Error(w, r, http.StatusConflict, "TOP_UP_DUPLICATE_PENDING", err.Error())
	case errors.Is(err, budgets.ErrTooManyPendingTopUps):
		Error(w, r, http.StatusConflict, "TOP_UP_TOO_MANY_PENDING", err.Error())
	case errors.Is(err, resources.ErrConflict):
		Error(w, r, http.StatusConflict, "TOP_UP_CONFLICT", err.Error())
	case errors.Is(err, budgets.ErrTopUpInvalid):
		budgetFieldError(w, r, err)
	default:
		var fe *budgets.FieldError
		if errors.As(err, &fe) {
			budgetFieldError(w, r, err)
			return
		}
		Error(w, r, http.StatusServiceUnavailable, "TOP_UP_UNAVAILABLE", "top-up request store error")
	}
}

func topUpAlertUnit(req budgets.TopUpRequest) string {
	if req.Unit == budgets.UnitCost && req.Currency != "" {
		return req.Currency
	}
	return req.Unit
}

func emitBudgetTopUpRequestedAlert(sink alerts.EventSink, tenant string, req budgets.TopUpRequest) {
	if sink == nil {
		return
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	if t == "" {
		return
	}
	reqID := sanitizeAlertField(req.ID, 512, false, "unknown")
	bID := sanitizeAlertField(req.BudgetID, 256, false, "unknown")
	princ := sanitizeAlertField(req.PrincipalID, 256, false, "unknown")
	amt := sanitizeAlertField(req.RequestedAmount, 64, false, "")
	cur := sanitizeAlertField(topUpAlertUnit(req), 32, false, "units")
	details := map[string]string{
		"request_id":       reqID,
		"budget_id":        bID,
		"principal_id":     princ,
		"requested_amount": amt,
		"unit":             sanitizeAlertField(req.Unit, 32, false, ""),
	}
	if req.Currency != "" {
		details["currency"] = sanitizeAlertField(req.Currency, 16, false, "")
	}
	enqueueValidatedAlert(sink, alerts.Event{
		Type:         alerts.EventBudgetTopUpRequested,
		TenantID:     t,
		Severity:     "info",
		Title:        "Budget top-up requested",
		Summary:      sanitizeAlertField(fmt.Sprintf("Principal %s requested %s %s top-up for budget %s", princ, amt, cur, bID), 1024, true, "Budget top-up requested"),
		BudgetID:     bID,
		Currency:     cur,
		Limit:        amt,
		ResourceKind: budgets.KindTopUpRequest,
		ResourceID:   reqID,
		Reason:       "top_up_requested",
		Details:      details,
	})
}
