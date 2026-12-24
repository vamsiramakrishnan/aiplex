package api

import (
	"context"
	"fmt"
	"sort"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
)

// OverviewBudget is a tenant budget that applies to a subject or an access
// point, with its remaining allowance. The overview is an operator view, so
// the counters are the operator's.
type OverviewBudget struct {
	ID          string   `json:"id"`
	DisplayName string   `json:"display_name,omitempty"`
	Parent      string   `json:"parent,omitempty"`
	Direct      bool     `json:"direct"`
	MatchedBy   []string `json:"matched_by,omitempty"`
	ViaChild    string   `json:"via_child,omitempty"`
	// ViaAccessPoints names the access points through which the budget applies
	// (members.access_points or members.projects); empty when the subject
	// itself matches.
	ViaAccessPoints []string `json:"via_access_points,omitempty"`
	Unit            string   `json:"unit"`
	Currency        string   `json:"currency,omitempty"`
	Limit           string   `json:"limit"`
	// Counters is "available" or "unavailable". Spent, Reserved, Remaining and
	// Window are absent when unavailable, never zero.
	Counters  string               `json:"counters"`
	Spent     string               `json:"spent,omitempty"`
	Reserved  string               `json:"reserved,omitempty"`
	Remaining string               `json:"remaining,omitempty"`
	Window    *BudgetWindow        `json:"window,omitempty"`
	Windows   []BudgetWindowStatus `json:"windows,omitempty"`
	Partition string               `json:"partition,omitempty"`
}

// OverviewBudgets lists the budgets that apply.
type OverviewBudgets struct {
	Applicable []OverviewBudget `json:"applicable"`
	Note       string           `json:"note,omitempty"`
}

type budgetVariant struct {
	facts budgets.Facts
	viaAP string
}

// budgetsFor resolves the budgets of every variant (a subject's own facts and
// one per access point that admits it) and reads their counters.
func (h *OverviewHandler) budgetsFor(ctx context.Context, tenant string, variants []budgetVariant, note string) OverviewBudgets {
	out := OverviewBudgets{Applicable: []OverviewBudget{}, Note: note}
	c := h.Connected
	if c == nil || c.Store == nil {
		out.Note = "budgets are unavailable"
		return out
	}
	all, err := LoadBudgets(ctx, c.Store, tenant)
	var tree *budgets.Tree
	if err == nil {
		tree, err = budgets.NewTree(all)
	}
	if err != nil {
		out.Note = "budgets are unavailable: the saved budgets could not be read or do not validate"
		return out
	}
	byID := map[string]*OverviewBudget{}
	now := h.now()
	var ambiguityNote string
	for _, v := range variants {
		resolved, rerr := tree.ResolveStrict(v.facts)
		if rerr != nil {
			if ambiguityNote == "" {
				ambiguityNote = "budget override conflict: " + rerr.Error()
			}
			continue
		}
		for _, m := range resolved {
			item := byID[m.ID]
			if item == nil {
				b := m.Budget
				ew := b.EffectiveWindows()[0]
				item = &OverviewBudget{ID: b.ID, DisplayName: b.DisplayName, Parent: b.Parent, Unit: b.EffectiveUnit(), Currency: b.EffectiveCurrency(), Limit: ew.Limit.Amount, Partition: b.Partition, Counters: "unavailable"}
				if scopeKey, serr := b.ScopeKey(v.facts); serr == nil {
					if bals, scale, cerr := c.budgetAllWindowCounters(ctx, tenant, b, scopeKey, now); cerr == nil && len(bals) > 0 {
						bal := bals[0]
						item.Counters = "available"
						item.Limit = budgetAmount(b, bal.Limit, scale)
						item.Spent, item.Reserved, item.Remaining = budgetAmount(b, bal.Consumed, scale), budgetAmount(b, bal.Held, scale), budgetAmount(b, bal.Available, scale)
						item.Window = &BudgetWindow{Start: bal.Window.Start, End: bal.Window.End}
						if len(b.Windows) > 0 {
							item.Windows = make([]BudgetWindowStatus, 0, len(bals))
							for i, wb := range bals {
								item.Windows = append(item.Windows, BudgetWindowStatus{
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
					}
				}
				byID[m.ID] = item
			}
			item.Direct = item.Direct || m.Direct
			if v.viaAP == "" {
				item.MatchedBy = appendUnique(item.MatchedBy, m.Reasons...)
				if m.ViaChild != "" && item.ViaChild == "" {
					item.ViaChild = m.ViaChild
				}
			} else {
				item.ViaAccessPoints = appendUnique(item.ViaAccessPoints, v.viaAP)
				if m.Direct {
					item.MatchedBy = appendUnique(item.MatchedBy, m.Reasons...)
				} else if item.ViaChild == "" {
					item.ViaChild = m.ViaChild
				}
			}
		}
	}
	if ambiguityNote != "" {
		if out.Note != "" {
			out.Note = ambiguityNote + " " + out.Note
		} else {
			out.Note = ambiguityNote
		}
	}
	for _, item := range byID {
		sort.Strings(item.MatchedBy)
		sort.Strings(item.ViaAccessPoints)
		out.Applicable = append(out.Applicable, *item)
	}
	sort.Slice(out.Applicable, func(i, j int) bool { return out.Applicable[i].ID < out.Applicable[j].ID })
	return out
}

func appendUnique(list []string, values ...string) []string {
	for _, v := range values {
		found := false
		for _, have := range list {
			if have == v {
				found = true
			}
		}
		if !found {
			list = append(list, v)
		}
	}
	return list
}

const (
	overviewBudgetSubjectNote = "Budgets that select by group apply per request from the token's verified groups, which this view cannot know; use `aiplex budgets preview` with a subject's groups."
	overviewBudgetAPNote      = "Only budgets that select this access point or its project are listed; budgets that select callers by group, principal, agent or client apply per request."
)

// WarningCodeBudgetsUnreadable identifies saved budgets that this release
// cannot use. While there is one, every call that budgets apply to is refused.
const WarningCodeBudgetsUnreadable = "BUDGETS_UNREADABLE"

// unreadableBudgetWarnings reports why calls end in QUOTA_BUDGETS_UNAVAILABLE
// while the store itself answers.
func (h *ConnectedHandler) unreadableBudgetWarnings(ctx context.Context, tenant string) ([]OperatorWarning, error) {
	all, unreadable, err := readBudgets(ctx, h.Store, tenant)
	if err != nil {
		return nil, err
	}
	const effect = ". Until it is repaired, calls are refused with 503 QUOTA_BUDGETS_UNAVAILABLE"
	var out []OperatorWarning
	for _, u := range unreadable {
		out = append(out, OperatorWarning{
			Code: WarningCodeBudgetsUnreadable, Severity: "warning", BudgetID: u.ID,
			Message:     fmt.Sprintf("this release cannot read the saved budget %q: %v", u.ID, u.Cause) + effect,
			Remediation: fmt.Sprintf("Run the API release that saved the budget. Or print it with aiplex budgets get %[1]s -o yaml, and replace it with aiplex budgets update %[1]s -f <budget.yaml>", u.ID),
		})
	}
	if len(unreadable) == 0 {
		if _, err := budgets.NewTree(all); err != nil {
			out = append(out, OperatorWarning{
				Code: WarningCodeBudgetsUnreadable, Severity: "warning",
				Message:     "the saved budgets do not fit together: " + err.Error() + effect,
				Remediation: "Correct or delete the named budget with aiplex budgets update or aiplex budgets delete",
			})
		}
	}
	return out, nil
}
