package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// BudgetPreviewSubject is a hypothetical caller. Nothing in it is verified;
// the preview says what would happen if a request carried these facts.
type BudgetPreviewSubject struct {
	Principal   string               `json:"principal,omitempty"`
	Groups      []quotaplex.GroupRef `json:"groups,omitempty"`
	ActorGroups []quotaplex.GroupRef `json:"actor_groups,omitempty"`
	Agent       string               `json:"agent,omitempty"`
	Client      string               `json:"client,omitempty"`
}

// BudgetPreviewRequest asks which budgets a request would draw from.
type BudgetPreviewRequest struct {
	Subject     BudgetPreviewSubject `json:"subject"`
	AccessPoint string               `json:"access_point,omitempty"`
	Plane       string               `json:"plane,omitempty"` // llmplex (default), mcplex, a2aplex or skillsplex
	Provider    string               `json:"provider,omitempty"`
	Surface     string               `json:"surface,omitempty"`
	Model       string               `json:"model,omitempty"`
	// Draft is a budget specification to include as if it were saved. It is
	// validated like a save; nothing is stored.
	Draft *budgets.Budget `json:"draft,omitempty"`
}

// BudgetPreviewResolvedWindow is one concrete resolved window interval for a
// matched budget at the preview evaluation time.
type BudgetPreviewResolvedWindow struct {
	WindowID    string    `json:"window_id,omitempty"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	Unit        string    `json:"unit"`
	Currency    string    `json:"currency,omitempty"`
	Limit       string    `json:"limit"`
}

// BudgetPreviewDraw is one budget the hypothetical request would draw from.
type BudgetPreviewDraw struct {
	ID                string                        `json:"id"`
	DisplayName       string                        `json:"display_name,omitempty"`
	Parent            string                        `json:"parent,omitempty"`
	Direct            bool                          `json:"direct"`
	Reasons           []string                      `json:"reasons,omitempty"`
	ViaChild          string                        `json:"via_child,omitempty"`
	Unit              string                        `json:"unit"`
	Currency          string                        `json:"currency,omitempty"`
	Limit             string                        `json:"limit"`
	Window            budgets.Window                `json:"window"`
	Windows           []budgets.WindowSpec          `json:"windows,omitempty"`
	WindowStart       *time.Time                    `json:"window_start,omitempty"`
	WindowEnd         *time.Time                    `json:"window_end,omitempty"`
	ResolvedWindows   []BudgetPreviewResolvedWindow `json:"resolved_windows,omitempty"`
	Partition         string                        `json:"partition,omitempty"`
	OverrideGroup     string                        `json:"override_group,omitempty"`
	CounterScope      string                        `json:"counter_scope,omitempty"`
	Precedence        int                           `json:"precedence,omitempty"`
	Draft             bool                          `json:"draft,omitempty"`
	IncludeToolCalls  bool                          `json:"include_tool_calls,omitempty"`
	IncludeAgentCalls bool                          `json:"include_agent_calls,omitempty"`
	IncludeSkillCalls bool                          `json:"include_skill_calls,omitempty"`
}

// BudgetPreviewSkipped is a matched budget that does not count this plane.
type BudgetPreviewSkipped struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// BudgetPreviewDraft reports the draft's validation.
type BudgetPreviewDraft struct {
	Valid bool   `json:"valid"`
	Field string `json:"field,omitempty"`
	Error string `json:"error,omitempty"`
}

// BudgetPreview is the dry-run answer.
type BudgetPreview struct {
	Hypothetical   bool                            `json:"hypothetical"`
	Plane          string                          `json:"plane"`
	AccessPoint    string                          `json:"access_point,omitempty"`
	Project        string                          `json:"project,omitempty"`
	Surface        string                          `json:"surface,omitempty"`
	Draws          []BudgetPreviewDraw             `json:"draws"`
	Skipped        []BudgetPreviewSkipped          `json:"skipped"`
	Superseded     []budgets.SupersededBudget      `json:"superseded,omitempty"`
	OverrideGroups []budgets.OverrideGroupOutcome  `json:"override_groups,omitempty"`
	Conflicts      []budgets.OverrideGroupConflict `json:"conflicts,omitempty"`
	Draft          *BudgetPreviewDraft             `json:"draft,omitempty"`
	Notes          []string                        `json:"notes"`
}

func previewDraw(m budgets.Match, draft bool, now time.Time) (BudgetPreviewDraw, []string) {
	b := m.Budget
	ew := b.EffectiveWindows()[0]
	counterScope := b.CounterScope
	if counterScope == "" && b.OverrideGroup != "" {
		counterScope = b.EffectiveCounterScope()
	}
	var resolvedWindows []BudgetPreviewResolvedWindow
	var notes []string
	var primaryStart, primaryEnd *time.Time
	for i, ws := range b.EffectiveWindows() {
		rw, err := budgets.ResolveWindow(ws.Window, now)
		if err != nil {
			notes = append(notes, fmt.Sprintf("budget %q window %q could not be resolved at %s: %v", b.ID, ws.ID, now.Format(time.RFC3339), err))
			continue
		}
		if i == 0 {
			s, e := rw.Start, rw.End
			primaryStart, primaryEnd = &s, &e
		}
		resolvedWindows = append(resolvedWindows, BudgetPreviewResolvedWindow{
			WindowID:    ws.ID,
			WindowStart: rw.Start,
			WindowEnd:   rw.End,
			Unit:        ws.Limit.Unit,
			Currency:    ws.Limit.Currency,
			Limit:       ws.Limit.Amount,
		})
	}
	return BudgetPreviewDraw{
		ID:                b.ID,
		DisplayName:       b.DisplayName,
		Parent:            b.Parent,
		Direct:            m.Direct,
		Reasons:           m.Reasons,
		ViaChild:          m.ViaChild,
		Unit:              b.EffectiveUnit(),
		Currency:          b.EffectiveCurrency(),
		Limit:             ew.Limit.Amount,
		Window:            ew.Window,
		Windows:           b.Windows,
		WindowStart:       primaryStart,
		WindowEnd:         primaryEnd,
		ResolvedWindows:   resolvedWindows,
		Partition:         b.Partition,
		OverrideGroup:     b.OverrideGroup,
		CounterScope:      counterScope,
		Precedence:        b.Precedence,
		Draft:             draft,
		IncludeToolCalls:  b.IncludeToolCalls,
		IncludeAgentCalls: b.IncludeAgentCalls,
		IncludeSkillCalls: b.IncludeSkillCalls,
	}, notes
}

func (h *ConnectedHandler) budgetPreview(w http.ResponseWriter, r *http.Request) {
	if !h.requireBudgetAdministrator(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	req, plane, ok := decodeBudgetPreviewRequest(w, r)
	if !ok {
		return
	}
	all, ok := h.loadBudgetsForPreview(w, r, tenant)
	if !ok {
		return
	}
	out := BudgetPreview{
		Hypothetical: true,
		Plane:        plane,
		Surface:      req.Surface,
		Draws:        []BudgetPreviewDraw{},
		Skipped:      []BudgetPreviewSkipped{},
		Notes:        []string{"The subject is hypothetical; nothing in it is verified. A real request uses the facts of its verified token."},
	}
	if req.Draft != nil {
		var draft *BudgetPreviewDraft
		all, draft = h.applyPreviewDraft(r.Context(), tenant, req.Draft, all)
		out.Draft = draft
	}
	tree, err := budgets.NewTree(all)
	if err != nil {
		Error(w, r, http.StatusConflict, "BUDGETS_INVALID", err.Error())
		return
	}
	facts := previewFactsFromRequest(req)
	if req.AccessPoint != "" && !h.applyPreviewAccessPoint(w, r, tenant, req.AccessPoint, &facts, &out) {
		return
	}
	res := tree.ResolvePreviewForPlane(facts, plane, false)
	populateBudgetPreviewOutcome(&out, res, req.Draft, facts, plane, h.now())
	h.appendBudgetPreviewGuardrailNotes(r.Context(), tenant, plane, req, &out)
	JSON(w, http.StatusOK, out)
}

func decodeBudgetPreviewRequest(w http.ResponseWriter, r *http.Request) (BudgetPreviewRequest, string, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, budgetMaxBody+1))
	if err != nil || len(raw) > budgetMaxBody {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "bounded JSON required")
		return BudgetPreviewRequest{}, "", false
	}
	var req BudgetPreviewRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "invalid preview request: "+err.Error())
		return BudgetPreviewRequest{}, "", false
	}
	plane := req.Plane
	switch plane {
	case "":
		plane = budgets.PlaneModels
	case budgets.PlaneModels, budgets.PlaneTools, budgets.PlaneAgents, budgets.PlaneSkills:
	default:
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "plane must be llmplex, mcplex, a2aplex or skillsplex")
		return BudgetPreviewRequest{}, "", false
	}
	return req, plane, true
}

func (h *ConnectedHandler) loadBudgetsForPreview(w http.ResponseWriter, r *http.Request, tenant string) ([]budgets.Budget, bool) {
	all, err := LoadBudgets(r.Context(), h.Store, tenant)
	if err != nil && !errors.Is(err, errBudgetInvalid) {
		budgetStoreError(w, r, err)
		return nil, false
	}
	if err != nil {
		Error(w, r, http.StatusConflict, "BUDGETS_INVALID", err.Error())
		return nil, false
	}
	return all, true
}

func (h *ConnectedHandler) applyPreviewDraft(ctx context.Context, tenant string, draftSpec *budgets.Budget, all []budgets.Budget) ([]budgets.Budget, *BudgetPreviewDraft) {
	d := &BudgetPreviewDraft{}
	spec, _ := json.Marshal(draftSpec)
	if _, verr := h.validateBudget(ctx, tenant, draftSpec.ID, spec); verr != nil {
		d.Error = verr.Error()
		var fe *budgets.FieldError
		if errors.As(verr, &fe) {
			d.Field = fe.Field
		} else if f, ok := specErrorField(verr); ok {
			d.Field = f
		}
		return all, d
	}
	d.Valid = true
	next := []budgets.Budget{*draftSpec}
	for _, o := range all {
		if o.ID != draftSpec.ID {
			next = append(next, o)
		}
	}
	return next, d
}

func previewFactsFromRequest(req BudgetPreviewRequest) budgets.Facts {
	facts := budgets.Facts{
		Groups:         req.Subject.Groups,
		ActorGroups:    req.Subject.ActorGroups,
		PrincipalID:    req.Subject.Principal,
		ClientID:       req.Subject.Client,
		Provider:       req.Provider,
		SurfaceID:      req.Surface,
		Model:          req.Model,
		CanonicalModel: req.Model,
		ModelProvider:  req.Provider,
	}
	if req.Subject.Agent != "" {
		facts.AgentIDs = []string{req.Subject.Agent}
	}
	return facts
}

func (h *ConnectedHandler) applyPreviewAccessPoint(w http.ResponseWriter, r *http.Request, tenant, apID string, facts *budgets.Facts, out *BudgetPreview) bool {
	_, ap, lerr := h.loadAccessPointRecord(r.Context(), tenant, apID)
	if lerr != nil && !errors.Is(lerr, errAccessPointRecordInvalid) {
		if errors.Is(lerr, resources.ErrNotFound) {
			Error(w, r, http.StatusNotFound, "NOT_FOUND", "access point not found")
		} else {
			Error(w, r, http.StatusServiceUnavailable, "ACCESS_POINT_UNAVAILABLE", "access point configuration is unavailable")
		}
		return false
	}
	facts.AccessPointID, facts.Project = apID, ap.Project
	out.AccessPoint, out.Project = apID, ap.Project
	return true
}

func populateBudgetPreviewOutcome(out *BudgetPreview, res budgets.PreviewResolution, draftSpec *budgets.Budget, facts budgets.Facts, plane string, now time.Time) {
	out.Superseded = res.Superseded
	out.OverrideGroups = res.OverrideGroups
	out.Conflicts = res.Conflicts
	for _, m := range res.Skipped {
		reason := m.Budget.NotApplied(plane)
		if reason == "" {
			reason = "not applicable to plane " + plane
		}
		out.Skipped = append(out.Skipped, BudgetPreviewSkipped{ID: m.ID, Reason: reason})
	}
	totalWindowDraws := 0
	for _, m := range res.Matches {
		isDraft := draftSpec != nil && out.Draft != nil && out.Draft.Valid && m.ID == draftSpec.ID
		totalWindowDraws += len(m.Budget.EffectiveWindows())
		draw, notes := previewDraw(m, isDraft, now)
		out.Draws = append(out.Draws, draw)
		out.Notes = append(out.Notes, notes...)
		if m.Budget.IsCompoundPartition() {
			if _, err := budgetPartitionScopeKey(m.Budget, facts); err != nil {
				out.Notes = append(out.Notes, "a real request missing these facts would be refused with 403 QUOTA_BUDGET_PARTITION_REQUIRED: "+err.Error())
			}
		}
	}
	if totalWindowDraws > quotaplex.MaxDrawsPerDemand {
		out.Notes = append(out.Notes, fmt.Sprintf("a real request would be refused: it draws from more than %d budget windows", quotaplex.MaxDrawsPerDemand))
	}
	for _, c := range res.Conflicts {
		out.Notes = append(out.Notes, "a real request would be refused with 409 QUOTA_BUDGET_AMBIGUOUS: "+c.Message)
	}
}
