package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
)

// WarningCodeBAICSharedSAPerPrincipal identifies a configuration where a
// google-businessaicode surface uses a shared/static host credential alongside
// a per_principal seat budget.
const WarningCodeBAICSharedSAPerPrincipal = "BAIC_SHARED_SA_WITH_PER_PRINCIPAL_BUDGET"

// WarningCodeBAICOverageBillingTierUnknown identifies a google-businessaicode
// surface where overage or mixed billing prevents deterministic attribution to
// included_pool vs paygo.
const WarningCodeBAICOverageBillingTierUnknown = "BAIC_OVERAGE_BILLING_TIER_UNKNOWN"

// OperatorWarning describes an actionable configuration guardrail warning for operators.
type OperatorWarning struct {
	Code        string `json:"code"`
	Severity    string `json:"severity"` // "warning"
	SurfaceID   string `json:"surface_id,omitempty"`
	IdentityRef string `json:"identity_ref,omitempty"`
	BudgetID    string `json:"budget_id,omitempty"`
	Message     string `json:"message"`
	Remediation string `json:"remediation,omitempty"`
}

// OverviewDiagnostics holds tenant-wide operator validation warnings.
type OverviewDiagnostics struct {
	Warnings []OperatorWarning `json:"warnings"`
}

type baicAccessPointRef struct {
	id      string
	project string
}

type baicSharedSurface struct {
	surface     modelapi.Surface
	identityRef string
	credKind    string
}

// isSharedServiceAccountIdentity reports whether identityRef resolves to a
// shared or static host credential rather than a delegated per-principal credential.
func isSharedServiceAccountIdentity(rt *connections.Runtime, tenant, identityRef string) (bool, string) {
	if rt == nil || strings.TrimSpace(identityRef) == "" {
		return false, ""
	}
	id, err := rt.Identity(tenant, identityRef)
	if err != nil || id.Type == "" {
		return false, ""
	}
	switch id.Type {
	case "delegated-oauth":
		return false, id.Type
	case "gcp-wif-sts":
		if id.SubjectTokenSource == "inbound_jwt" && id.ServiceAccountEmail == "" {
			return false, id.Type
		}
		return true, id.Type
	case "gcp-adc", "gcp-sa-impersonation", "bearer-env":
		return true, id.Type
	default:
		return true, id.Type
	}
}

func connectionCredentialSharedSA(rt *connections.Runtime, tenant string, conn ModelConnection) (bool, string, string) {
	if conn.IdentityRef != "" {
		shared, idType := isSharedServiceAccountIdentity(rt, tenant, conn.IdentityRef)
		return shared, conn.IdentityRef, idType
	}
	if conn.Auth == nil {
		return false, "", ""
	}
	switch conn.Auth.Type {
	case "", toolcredential.None, toolcredential.OAuthUser, toolcredential.TokenExchange:
		return false, "", conn.Auth.Type
	case toolcredential.GoogleIDToken:
		if conn.Auth.IdentityRef != "" {
			shared, idType := isSharedServiceAccountIdentity(rt, tenant, conn.Auth.IdentityRef)
			return shared, conn.Auth.IdentityRef, idType
		}
		return true, "", conn.Auth.Type
	default:
		return true, "", conn.Auth.Type
	}
}

func (h *ConnectedHandler) businessAICodeSharedSAWarnings(ctx context.Context, tenant string, filterSurfaces []string, extraBudgets ...budgets.Budget) ([]OperatorWarning, error) {
	return h.businessAICodeSharedSAWarningsScoped(ctx, tenant, filterSurfaces, nil, extraBudgets...)
}

func (h *ConnectedHandler) businessAICodeSharedSAWarningsScoped(ctx context.Context, tenant string, filterSurfaces []string, targetAP *AccessPoint, extraBudgets ...budgets.Budget) ([]OperatorWarning, error) {
	out := []OperatorWarning{}
	if h == nil || h.Store == nil || tenant == "" {
		return out, nil
	}
	surfaces, err := h.loadSharedSABusinessAICodeSurfaces(ctx, tenant, filterSurfaces)
	if err != nil {
		return nil, err
	}
	if len(surfaces) == 0 {
		return out, nil
	}
	allBudgets, err := h.loadValidGuardrailBudgets(ctx, tenant, extraBudgets...)
	if err != nil {
		return nil, err
	}
	surfaceAPs, err := h.resolveGuardrailSurfaceAPs(ctx, tenant, targetAP)
	if err != nil {
		return nil, err
	}
	out = collectBAICSharedSAWarnings(surfaces, allBudgets, surfaceAPs)
	return out, nil
}

func (h *ConnectedHandler) resolveGuardrailSurfaceAPs(ctx context.Context, tenant string, targetAP *AccessPoint) (map[string][]baicAccessPointRef, error) {
	if targetAP == nil {
		return h.loadSurfaceAccessPoints(ctx, tenant)
	}
	out := make(map[string][]baicAccessPointRef)
	ref := baicAccessPointRef{id: targetAP.ID, project: targetAP.Project}
	for _, surfID := range accessPointSurfaceIDs(*targetAP) {
		out[surfID] = append(out[surfID], ref)
	}
	return out, nil
}

func collectBAICSharedSAWarnings(surfaces []baicSharedSurface, allBudgets []budgets.Budget, surfaceAPs map[string][]baicAccessPointRef) []OperatorWarning {
	type warningKey struct {
		code, surfaceID, identityRef, budgetID string
	}
	out := []OperatorWarning{}
	seen := make(map[warningKey]bool)
	for _, s := range surfaces {
		aps := surfaceAPs[s.surface.ID]
		for _, b := range allBudgets {
			if !budgetAppliesToBusinessAICodeSurface(b, s.surface, aps) {
				continue
			}
			key := warningKey{
				code:        WarningCodeBAICSharedSAPerPrincipal,
				surfaceID:   s.surface.ID,
				identityRef: s.identityRef,
				budgetID:    b.ID,
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, buildBAICSharedSAWarning(s, b))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		if out[i].SurfaceID != out[j].SurfaceID {
			return out[i].SurfaceID < out[j].SurfaceID
		}
		if out[i].IdentityRef != out[j].IdentityRef {
			return out[i].IdentityRef < out[j].IdentityRef
		}
		return out[i].BudgetID < out[j].BudgetID
	})
	return out
}

func (h *ConnectedHandler) loadSharedSABusinessAICodeSurfaces(ctx context.Context, tenant string, filterSurfaces []string) ([]baicSharedSurface, error) {
	records, err := h.Store.List(ctx, tenant, "model-surface")
	if err != nil {
		return nil, err
	}
	var want map[string]bool
	if len(filterSurfaces) > 0 {
		want = make(map[string]bool, len(filterSurfaces))
		for _, id := range filterSurfaces {
			want[id] = true
		}
	}
	var matched []baicSharedSurface
	for _, rec := range records {
		if rec.TenantID != tenant || rec.Kind != "model-surface" {
			continue
		}
		var conn ModelConnection
		if uerr := json.Unmarshal(rec.Spec, &conn); uerr != nil {
			continue
		}
		if conn.Surface.ID == "" {
			conn.Surface.ID = rec.ID
		}
		if !conn.Surface.IsBusinessAICode() {
			continue
		}
		if want != nil && !want[conn.Surface.ID] {
			continue
		}
		shared, idRef, credKind := connectionCredentialSharedSA(h.Runtime, tenant, conn)
		if !shared {
			continue
		}
		matched = append(matched, baicSharedSurface{
			surface:     conn.Surface,
			identityRef: idRef,
			credKind:    credKind,
		})
	}
	return matched, nil
}

func (h *ConnectedHandler) loadValidGuardrailBudgets(ctx context.Context, tenant string, extraBudgets ...budgets.Budget) ([]budgets.Budget, error) {
	records, err := h.Store.List(ctx, tenant, budgets.Kind)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]budgets.Budget, len(records)+len(extraBudgets))
	for _, rec := range records {
		if rec.TenantID != tenant || rec.Kind != budgets.Kind {
			continue
		}
		b, derr := budgets.Decode(rec.ID, rec.Spec)
		if derr != nil || b.Validate() != nil {
			continue
		}
		byID[b.ID] = b
	}
	for _, eb := range extraBudgets {
		if eb.ID == "" || eb.Validate() != nil {
			continue
		}
		byID[eb.ID] = eb
	}
	out := make([]budgets.Budget, 0, len(byID))
	for _, b := range byID {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (h *ConnectedHandler) loadSurfaceAccessPoints(ctx context.Context, tenant string) (map[string][]baicAccessPointRef, error) {
	records, err := h.Store.List(ctx, tenant, AccessPointKind)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]baicAccessPointRef)
	for _, rec := range records {
		if rec.TenantID != tenant || rec.Kind != AccessPointKind {
			continue
		}
		ap, derr := decodeAccessPoint(rec.ID, rec.Spec)
		if derr != nil {
			continue
		}
		ref := baicAccessPointRef{id: ap.ID, project: ap.Project}
		for _, surfID := range accessPointSurfaceIDs(ap) {
			out[surfID] = append(out[surfID], ref)
		}
	}
	return out, nil
}

func accessPointSurfaceIDs(ap AccessPoint) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, m := range ap.Models {
		add(m.SurfaceRef)
		for _, backend := range m.allBackends() {
			add(backend.SurfaceRef)
		}
	}
	sort.Strings(out)
	return out
}

func budgetAppliesToBusinessAICodeSurface(b budgets.Budget, surface modelapi.Surface, surfaceAPs []baicAccessPointRef) bool {
	if b.Validate() != nil || b.EffectivePartition() != budgets.PartitionPerPrincipal {
		return false
	}
	if !b.Applies(budgets.PlaneModels) {
		return false
	}
	if len(b.Members.Providers) > 0 && !slices.Contains(b.Members.Providers, modelapi.ProviderBusinessAICode) {
		return false
	}
	if len(b.Members.Surfaces) > 0 && !slices.Contains(b.Members.Surfaces, surface.ID) {
		return false
	}
	if !hasNonAPIdentitySelector(b.Members) && (len(b.Members.AccessPoints) > 0 || len(b.Members.Projects) > 0) {
		if !anyAccessPointMatches(surfaceAPs, b.Members.AccessPoints) && !anyProjectMatches(surfaceAPs, b.Members.Projects) {
			return false
		}
	}
	if (len(b.Members.Models) > 0 || len(b.Members.ModelPrefixes) > 0) && len(surface.Models) > 0 {
		if !budgetMatchesAnySurfaceModel(b, surface.Models) {
			return false
		}
	}
	return true
}

func hasNonAPIdentitySelector(m budgets.Members) bool {
	return len(m.Groups)+len(m.Principals)+len(m.Agents)+len(m.ClientRegistrations) > 0
}

func anyAccessPointMatches(surfaceAPs []baicAccessPointRef, targets []string) bool {
	for _, ap := range surfaceAPs {
		if slices.Contains(targets, ap.id) {
			return true
		}
	}
	return false
}

func anyProjectMatches(surfaceAPs []baicAccessPointRef, projects []string) bool {
	for _, ap := range surfaceAPs {
		if ap.project != "" && slices.Contains(projects, ap.project) {
			return true
		}
	}
	return false
}

func budgetMatchesAnySurfaceModel(b budgets.Budget, models []string) bool {
	for _, m := range models {
		if m == "" {
			continue
		}
		if slices.Contains(b.Members.Models, m) {
			return true
		}
		for _, prefix := range b.Members.ModelPrefixes {
			if prefix != "" && strings.HasPrefix(m, prefix) {
				return true
			}
		}
	}
	return false
}

func buildBAICSharedSAWarning(s baicSharedSurface, b budgets.Budget) OperatorWarning {
	credDesc := s.credKind
	if credDesc == "" {
		credDesc = "shared credential"
	}
	msg := fmt.Sprintf(
		"google-businessaicode surface %q uses shared credential %q (%s) alongside per_principal budget %q: upstream Business AI Code cannot isolate seat quota per human principal behind a shared host credential.",
		s.surface.ID, s.identityRef, credDesc, b.ID,
	)
	if s.identityRef == "" {
		msg = fmt.Sprintf(
			"google-businessaicode surface %q uses a shared static credential (%s) alongside per_principal budget %q: upstream Business AI Code cannot isolate seat quota per human principal behind a shared host credential.",
			s.surface.ID, credDesc, b.ID,
		)
	}
	return OperatorWarning{
		Code:        WarningCodeBAICSharedSAPerPrincipal,
		Severity:    "warning",
		SurfaceID:   s.surface.ID,
		IdentityRef: s.identityRef,
		BudgetID:    b.ID,
		Message:     msg,
		Remediation: "Use a delegated-oauth identity, direct gcp-wif-sts with subject_token_source=inbound_jwt and an empty service_account_email, or native sign-in behind an Envoy ext_proc egress callout.",
	}
}

func formatOperatorWarningNote(w OperatorWarning) string {
	if w.Remediation != "" {
		return fmt.Sprintf("[%s] %s Remediation: %s", w.Code, w.Message, w.Remediation)
	}
	return fmt.Sprintf("[%s] %s", w.Code, w.Message)
}

func appendUniqueNote(dst []string, note string) []string {
	if note == "" || slices.Contains(dst, note) {
		return dst
	}
	return append(dst, note)
}

func (h *ConnectedHandler) appendBudgetPreviewGuardrailNotes(ctx context.Context, tenant, plane string, req BudgetPreviewRequest, out *BudgetPreview) {
	if h == nil || plane != budgets.PlaneModels || out == nil {
		return
	}
	if req.Provider != "" && req.Provider != modelapi.ProviderBusinessAICode {
		return
	}
	var filterSurfaces []string
	var targetAP *AccessPoint
	if req.Surface != "" {
		filterSurfaces = []string{req.Surface}
	}
	if req.AccessPoint != "" {
		_, ap, err := h.loadAccessPointRecord(ctx, tenant, req.AccessPoint)
		if err == nil {
			targetAP = &ap
			if len(filterSurfaces) == 0 {
				filterSurfaces = accessPointSurfaceIDs(ap)
				if len(filterSurfaces) == 0 {
					return
				}
			}
		}
	}
	var extra []budgets.Budget
	if req.Draft != nil && out.Draft != nil && out.Draft.Valid {
		extra = append(extra, *req.Draft)
	}
	warnings, err := h.businessAICodeSharedSAWarningsScoped(ctx, tenant, filterSurfaces, targetAP, extra...)
	if err != nil {
		return
	}
	relevant := make(map[string]bool, len(out.Draws)+1)
	for _, d := range out.Draws {
		relevant[d.ID] = true
	}
	if req.Draft != nil && out.Draft != nil && out.Draft.Valid && req.Draft.ID != "" {
		relevant[req.Draft.ID] = true
	}
	for _, w := range warnings {
		if relevant[w.BudgetID] {
			out.Notes = appendUniqueNote(out.Notes, formatOperatorWarningNote(w))
		}
	}
}

func (h *ConnectedHandler) appendAccessPointOverviewGuardrailNotes(ctx context.Context, tenant string, ap AccessPoint, out *OverviewAccessPoint) {
	if h == nil || out == nil {
		return
	}
	apSurfaces := accessPointSurfaceIDs(ap)
	if len(apSurfaces) == 0 {
		return
	}
	warnings, err := h.businessAICodeGuardrailWarningsScoped(ctx, tenant, apSurfaces, &ap)
	if err != nil {
		return
	}
	for _, w := range warnings {
		out.Notes = appendUniqueNote(out.Notes, formatOperatorWarningNote(w))
	}
}

func (h *ConnectedHandler) appendQuotaPlanGuardrailWarnings(ctx context.Context, tenant string, ap AccessPoint, plan *AccessPointQuotaPlan) {
	if h == nil || plan == nil {
		return
	}
	apSurfaces := accessPointSurfaceIDs(ap)
	if len(apSurfaces) == 0 {
		return
	}
	warnings, err := h.businessAICodeGuardrailWarningsScoped(ctx, tenant, apSurfaces, &ap)
	if err != nil {
		return
	}
	for _, w := range warnings {
		plan.Warnings = appendUniqueNote(plan.Warnings, formatOperatorWarningNote(w))
	}
}

func (h *ConnectedHandler) businessAICodeGuardrailWarnings(ctx context.Context, tenant string, filterSurfaces []string, extraBudgets ...budgets.Budget) ([]OperatorWarning, error) {
	return h.businessAICodeGuardrailWarningsScoped(ctx, tenant, filterSurfaces, nil, extraBudgets...)
}

func (h *ConnectedHandler) businessAICodeGuardrailWarningsScoped(ctx context.Context, tenant string, filterSurfaces []string, targetAP *AccessPoint, extraBudgets ...budgets.Budget) ([]OperatorWarning, error) {
	shared, err := h.businessAICodeSharedSAWarningsScoped(ctx, tenant, filterSurfaces, targetAP, extraBudgets...)
	if err != nil {
		return nil, err
	}
	overage, err := h.businessAICodeOverageWarnings(ctx, tenant, filterSurfaces)
	if err != nil {
		return nil, err
	}
	if len(overage) == 0 {
		return shared, nil
	}
	out := make([]OperatorWarning, 0, len(shared)+len(overage))
	out = append(out, shared...)
	out = append(out, overage...)
	return out, nil
}

func (h *ConnectedHandler) businessAICodeOverageWarnings(ctx context.Context, tenant string, filterSurfaces []string) ([]OperatorWarning, error) {
	if h == nil || h.Store == nil || tenant == "" {
		return nil, nil
	}
	records, err := h.Store.List(ctx, tenant, "model-surface")
	if err != nil {
		return nil, err
	}
	var want map[string]bool
	if len(filterSurfaces) > 0 {
		want = make(map[string]bool, len(filterSurfaces))
		for _, id := range filterSurfaces {
			want[id] = true
		}
	}
	var out []OperatorWarning
	for _, rec := range records {
		if rec.TenantID != tenant || rec.Kind != "model-surface" {
			continue
		}
		var conn ModelConnection
		if json.Unmarshal(rec.Spec, &conn) != nil {
			continue
		}
		if conn.Surface.ID == "" {
			conn.Surface.ID = rec.ID
		}
		if !conn.Surface.IsBusinessAICode() {
			continue
		}
		if want != nil && !want[conn.Surface.ID] {
			continue
		}
		overage := conn.Surface.BusinessAICode != nil && (conn.Surface.BusinessAICode.AllowOverage || conn.Surface.BusinessAICode.BillingMode == modelapi.BusinessAICodeBillingModeMixed)
		mixedFamilies := conn.Surface.HasMixedModelFamilies()
		if !overage && !mixedFamilies {
			continue
		}
		out = append(out, OperatorWarning{
			Code:        WarningCodeBAICOverageBillingTierUnknown,
			Severity:    "warning",
			SurfaceID:   conn.Surface.ID,
			IdentityRef: conn.IdentityRef,
			Message: fmt.Sprintf(
				"google-businessaicode surface %q may spill into pay-as-you-go billing or serves mixed model families; runtime billing_tier is recorded as %q.",
				conn.Surface.ID, modelapi.BillingTierUnknown,
			),
			Remediation: "Separate included-pool Gemini and PAYG/3P models onto distinct surfaces without allow_overage to obtain deterministic billing_tier attribution.",
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].SurfaceID < out[j].SurfaceID
	})
	return out, nil
}
