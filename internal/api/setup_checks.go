package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/pkg/userfederation"
)

// Setup check severities. An error is a setup mistake that refuses calls or
// silently grants nothing; a warning changes what is recorded or enforced; an
// info says what could not be verified.
const (
	SetupSeverityError   = "error"
	SetupSeverityWarning = "warning"
	SetupSeverityInfo    = "info"
)

// Setup check codes. docs/cli.md ("Setup checks") lists each with its fix.
const (
	SetupRoleBindingUnpinned      = "ROLE_BINDING_UNPINNED"
	SetupRoleBindingUnknownSource = "ROLE_BINDING_UNKNOWN_SOURCE"
	SetupQuotaBindingsMissing     = "QUOTA_BINDINGS_MISSING"
	SetupQuotaPlexOffWithBudgets  = "QUOTAPLEX_OFF_WITH_BUDGETS"
	SetupQuotaPlexOffWithQoS      = "QUOTAPLEX_OFF_WITH_QOS"
	SetupQuotaTenantMissing       = "QUOTAPLEX_TENANT_MISSING"
	SetupBudgetNoMembers          = "BUDGET_NO_MEMBERS"
	SetupBudgetUnmatchable        = "BUDGET_UNMATCHABLE"
	SetupBudgetGroupsUnverified   = "BUDGET_GROUPS_UNVERIFIED"
	SetupModelUnpriced            = "MODEL_UNPRICED"
	SetupIdentitySourceMissing    = "IDENTITY_SOURCE_MISSING"
	SetupCheckUnavailable         = "SETUP_CHECK_UNAVAILABLE"
	SetupBillingNotConfigured     = "BILLING_NOT_CONFIGURED"
	SetupSignInNotRenewed         = "SIGN_IN_NOT_RENEWED"
)

// SetupCheck is one setup mistake and the command that fixes it. It never
// carries a secret value: only ids, issuers, pool ids and counts.
type SetupCheck struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Subject  string `json:"subject,omitempty"`
	Message  string `json:"message"`
	Fix      string `json:"fix,omitempty"`
}

// SetupReport is the result of every setup check for one tenant.
type SetupReport struct {
	TenantID string       `json:"tenant_id"`
	Checks   []SetupCheck `json:"checks"`
	Errors   int          `json:"errors"`
	Warnings int          `json:"warnings"`
}

// SetupIdentitySource is one configured static identity source as the setup
// checks see it.
type SetupIdentitySource struct {
	Issuer    string `json:"issuer"`
	PoolID    string `json:"pool_id"`
	Workforce bool   `json:"workforce"`
}

// SetupIdentity describes the deployment's identity configuration at the time
// of the check (federation is attached after construction).
type SetupIdentity struct {
	Sources      []SetupIdentitySource
	Federation   bool
	PinsRequired bool
}

// SetupEnvironment supplies the deployment-wide facts the setup checks need
// that the connected handler does not hold.
type SetupEnvironment struct {
	Identity     func() SetupIdentity
	RoleBindings func(context.Context) ([]models.RoleBinding, error)
	// UserProviders are the tenant's user identity providers; nil skips their checks.
	UserProviders func(ctx context.Context, tenant string) ([]userfederation.Provider, error)
	// Billing is the deployment's billing settings; nil skips the check.
	Billing *BillingSettings
}

// SetupIdentityFrom reads the identity configuration from the validator.
func SetupIdentityFrom(v *auth.WIFValidator) SetupIdentity {
	out := SetupIdentity{Federation: v.FederationEnabled(), PinsRequired: v.RoleBindingPinsRequired()}
	for _, s := range v.StaticSources() {
		out.Sources = append(out.Sources, SetupIdentitySource{Issuer: s.Issuer, PoolID: s.PoolID, Workforce: s.IsWorkforce})
	}
	return out
}

// SetupChecks serves GET /api/v1/setup/checks. Admin only; the tenant comes
// from the verified identity.
func (h *ConnectedHandler) SetupChecks(w http.ResponseWriter, r *http.Request) {
	if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "setup checks require the admin role")
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	JSON(w, http.StatusOK, h.RunSetupChecks(r.Context(), tenant))
}

// RunSetupChecks runs every setup check for the tenant. A check that cannot
// read what it needs reports SETUP_CHECK_UNAVAILABLE as an error: an unread
// setup is never reported as a healthy one.
func (h *ConnectedHandler) RunSetupChecks(ctx context.Context, tenant string) SetupReport {
	var checks []SetupCheck
	unavailable := func(check string) {
		checks = append(checks, SetupCheck{Code: SetupCheckUnavailable, Severity: SetupSeverityError, Subject: check,
			Message: "the " + check + " check could not read the saved configuration, so its result is unknown",
			Fix:     "Check that the API reaches its store (aiplex health), then run: aiplex doctor --setup"})
	}
	var identity SetupIdentity
	if h.Setup != nil {
		checks = append(checks, billingChecks(h.Setup.Billing)...)
	}
	if h.Setup != nil && h.Setup.Identity != nil {
		identity = h.Setup.Identity()
		checks = append(checks, identitySourceChecks(h.Development, identity)...)
		if h.Setup.RoleBindings != nil {
			if bindings, err := h.Setup.RoleBindings(ctx); err != nil {
				unavailable("role binding")
			} else {
				checks = append(checks, roleBindingChecks(identity, bindings)...)
			}
		}
	}
	if h.Setup != nil && h.Setup.UserProviders != nil {
		if providers, err := h.Setup.UserProviders(ctx, tenant); err != nil {
			unavailable("user identity provider")
		} else {
			checks = append(checks, signInRenewalChecks(providers)...)
		}
	}
	if h.Store == nil {
		unavailable("saved resource")
		return finishSetupReport(tenant, checks)
	}

	quotaOn := h.Quota != nil
	tenantEngine := h.budgetEngine(tenant) != nil
	all, unreadable, budgetErr := readBudgets(ctx, h.Store, tenant)
	aps, apErr := h.setupAccessPoints(ctx, tenant)
	if budgetErr != nil || apErr != nil {
		unavailable("budget and access point")
	} else {
		checks = append(checks, quotaModuleChecks(quotaOn, tenantEngine, len(all)+len(unreadable), aps)...)
		groupsVerifiable := !identity.Federation && (h.Quota == nil || !quotaInterfacePresent(h.Quota.membership))
		checks = append(checks, budgetMemberChecks(all, aps, identity.Sources, groupsVerifiable)...)
	}
	if quotaOn && tenantEngine {
		plan, _, err := h.planQuotaDeployment(ctx, tenant, quotaPlanConcurrency)
		if err != nil {
			unavailable("quota binding")
		} else {
			current := map[string]bool{}
			for _, b := range h.Quota.bindings {
				current[b.ID] = true
			}
			checks = append(checks, quotaBindingChecks(plan, current)...)
		}
	}
	if apErr == nil {
		saved, _, err := h.savedQuotaResources(ctx, tenant)
		prices, perr := h.ModelPrices(ctx, tenant)
		if err != nil || perr != nil {
			unavailable("model price")
		} else {
			checks = append(checks, modelPriceChecks(aps, saved.Surfaces, prices, h.now().UTC())...)
		}
	}
	return finishSetupReport(tenant, checks)
}

func finishSetupReport(tenant string, checks []SetupCheck) SetupReport {
	if checks == nil {
		checks = []SetupCheck{}
	}
	rank := map[string]int{SetupSeverityError: 0, SetupSeverityWarning: 1, SetupSeverityInfo: 2}
	sort.SliceStable(checks, func(i, j int) bool { return rank[checks[i].Severity] < rank[checks[j].Severity] })
	out := SetupReport{TenantID: tenant, Checks: checks}
	for _, c := range checks {
		switch c.Severity {
		case SetupSeverityError:
			out.Errors++
		case SetupSeverityWarning:
			out.Warnings++
		}
	}
	return out
}

// setupAccessPoints reads the tenant's access points. One that does not
// decode is skipped: access point validation reports it.
func (h *ConnectedHandler) setupAccessPoints(ctx context.Context, tenant string) ([]AccessPoint, error) {
	records, err := h.Store.List(ctx, tenant, AccessPointKind)
	if err != nil {
		return nil, err
	}
	sort.Slice(records, func(i, j int) bool { return records[i].ID < records[j].ID })
	out := make([]AccessPoint, 0, len(records))
	for _, record := range records {
		if ap, err := decodeAccessPoint(record.ID, record.Spec); err == nil {
			out = append(out, ap)
		}
	}
	return out, nil
}

func describeSources(sources []SetupIdentitySource) string {
	if len(sources) == 0 {
		return "none configured"
	}
	parts := make([]string, 0, len(sources))
	for _, s := range sources {
		parts = append(parts, fmt.Sprintf("provider %q pool_id %q", s.Issuer, s.PoolID))
	}
	return strings.Join(parts, "; ")
}

// roleBindingChecks reports bindings that match nobody: unpinned bindings
// while pins are required, and pinned bindings naming an issuer and pool that
// no static source has while nothing else can add one.
func roleBindingChecks(identity SetupIdentity, bindings []models.RoleBinding) []SetupCheck {
	var out []SetupCheck
	sorted := append([]models.RoleBinding(nil), bindings...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	why := "several identity sources are configured"
	if identity.Federation {
		why = "identity federation is on"
	}
	for _, b := range sorted {
		fix := fmt.Sprintf("Run aiplex iam role-bindings get %[1]s -o yaml > binding.yaml, set provider and pool_id to one of the configured sources (%[2]s), then run aiplex iam role-bindings apply -f binding.yaml", b.ID, describeSources(identity.Sources))
		if identity.PinsRequired && (b.Provider == "" || b.PoolID == "") {
			out = append(out, SetupCheck{Code: SetupRoleBindingUnpinned, Severity: SetupSeverityError, Subject: b.ID,
				Message: fmt.Sprintf("role binding %q (group %q, role %q) does not name both provider and pool_id; because %s it matches nobody and grants nothing", b.ID, b.Group, b.Role, why),
				Fix:     fix})
			continue
		}
		if identity.Federation || b.Provider == "" {
			continue // a federated domain may supply it, or the binding is not pinned
		}
		known := false
		for _, s := range identity.Sources {
			if s.Issuer == b.Provider && (b.PoolID == "" || b.PoolID == s.PoolID) {
				known = true
				break
			}
		}
		if !known {
			out = append(out, SetupCheck{Code: SetupRoleBindingUnknownSource, Severity: SetupSeverityWarning, Subject: b.ID,
				Message: fmt.Sprintf("role binding %q names provider %q and pool_id %q, which no configured identity source has; it matches nobody", b.ID, b.Provider, b.PoolID),
				Fix:     fix})
		}
	}
	return out
}

// billingChecks says which billing settings are absent: without them the
// /api/v1/billing routes (price sync, reconciliation) answer 503.
func billingChecks(settings *BillingSettings) []SetupCheck {
	if settings == nil {
		return nil
	}
	missing := settings.Missing()
	if len(missing) == 0 {
		return nil
	}
	return []SetupCheck{{Code: SetupBillingNotConfigured, Severity: SetupSeverityInfo, Subject: strings.Join(missing, ","),
		Message: fmt.Sprintf("billing is not configured (%s not set): price sync from the billing account and reconciliation with the Cloud Billing export are not available from the API or the Console", strings.Join(missing, ", ")),
		Fix:     "Set AIPLEX_BILLING_ACCOUNT (price sync) and AIPLEX_BILLING_EXPORT_TABLE (reconciliation) on every replica, run the API with a Google identity that can read them, and restart; see docs/price-sync.md"}}
}

// identitySourceChecks reports a production deployment where people cannot
// be identified as people.
func identitySourceChecks(development bool, identity SetupIdentity) []SetupCheck {
	if development {
		return nil // aiplex dev may run without identity sources by design
	}
	if len(identity.Sources) == 0 && !identity.Federation {
		return []SetupCheck{{Code: SetupIdentitySourceMissing, Severity: SetupSeverityError,
			Message: "no identity source is configured, so no caller can be verified",
			Fix:     "Set JWT_ISSUER (with JWT_AUDIENCE and JWT_JWKS_URL) or AIPLEX_IDENTITY_PROVIDERS_FILE on every replica and restart them"}}
	}
	for _, s := range identity.Sources {
		if s.Workforce {
			return nil
		}
	}
	if identity.Federation {
		return nil // a user federation provider may identify people
	}
	return []SetupCheck{{Code: SetupIdentitySourceMissing, Severity: SetupSeverityWarning,
		Message: "no identity source identifies people (workforce) and identity federation is off: every caller is a workload, so access points that admit only users admit nobody",
		Fix:     "If people should sign in, set IDENTITY_WORKFORCE=true for the single issuer, or is_workforce: true on a source in AIPLEX_IDENTITY_PROVIDERS_FILE, on every replica and restart them"}}
}

// signInRenewalChecks finds sign-ins that cannot be renewed: without a refresh
// token, each person signs in again whenever a token runs out, often hourly.
// A scope says what is asked for, not what the provider grants, so this is a
// warning. Google has no such scope: aiplex asks it in its own way.
func signInRenewalChecks(providers []userfederation.Provider) []SetupCheck {
	var out []SetupCheck
	for _, p := range providers {
		if p.Disabled || p.Login == nil || !p.Login.Enabled || p.Preset == userfederation.PresetGoogleWorkspace || slices.Contains(p.Login.Scopes, "offline_access") {
			continue
		}
		out = append(out, SetupCheck{Code: SetupSignInNotRenewed, Severity: SetupSeverityWarning, Subject: p.ID,
			Message: "the sign-in through " + p.ID + " does not ask for a refresh token (offline_access), so people sign in again whenever a token runs out",
			Fix:     "Allow refresh tokens for the login client at the identity provider, then add offline_access to login.scopes: aiplex identity user-providers apply -f provider.json"})
	}
	return out
}

const quotaFileFix = "Run aiplex quota deployment-file --from <current quota file> --out quota.json (leave out --from for a first file), mount quota.json as AIPLEX_QUOTA_FILE on every replica, and restart them"

// quotaModuleChecks reports budgets and access point QoS that need QuotaPlex
// while it is off, or while this tenant has no quota policy.
func quotaModuleChecks(quotaOn, tenantEngine bool, savedBudgets int, aps []AccessPoint) []SetupCheck {
	var qos []string
	for _, ap := range aps {
		if ap.QoS != nil {
			qos = append(qos, ap.ID)
		}
	}
	var out []SetupCheck
	switch {
	case !quotaOn:
		enable := quotaFileFix + " with quotaplex added to AIPLEX_MODULES"
		if savedBudgets > 0 {
			out = append(out, SetupCheck{Code: SetupQuotaPlexOffWithBudgets, Severity: SetupSeverityError,
				Message: fmt.Sprintf("%d budget(s) are saved but the quotaplex module is off: no budget is enforced, and budget changes are refused", savedBudgets),
				Fix:     enable})
		}
		for _, id := range qos {
			out = append(out, SetupCheck{Code: SetupQuotaPlexOffWithQoS, Severity: SetupSeverityError, Subject: id,
				Message: fmt.Sprintf("access point %q sets qos but the quotaplex module is off: every call through it is refused with 503 QUOTA_UNAVAILABLE", id),
				Fix:     enable + ", or remove qos from the access point"})
		}
	case !tenantEngine && (savedBudgets > 0 || len(qos) > 0):
		out = append(out, SetupCheck{Code: SetupQuotaTenantMissing, Severity: SetupSeverityError,
			Message: fmt.Sprintf("QuotaPlex is on but the quota file has no policy for this tenant: %d budget(s) are not enforced and %d access point(s) with qos refuse their calls", savedBudgets, len(qos)),
			Fix:     quotaFileFix})
	}
	return out
}

// quotaBindingChecks reports operations of saved resources that no configured
// binding covers: the plan generates a binding for each of them.
func quotaBindingChecks(plan QuotaDeploymentPlan, current map[string]bool) []SetupCheck {
	var missing []string
	for _, b := range plan.Bindings {
		if current[b.ID] {
			continue
		}
		if b.Plane == "a2aplex" && b.OperationID == "invoke" && b.Provider == "aiplex-agent" {
			continue // counted without a binding (see QuotaHost.bindingFor)
		}
		what := b.Plane + " " + b.ResourceID + " " + b.OperationID
		if b.Model != "" {
			what += " model " + b.Model
		}
		missing = append(missing, what)
	}
	if len(missing) == 0 {
		return nil
	}
	sample := missing
	if len(sample) > 5 {
		sample = append(append([]string(nil), sample[:5]...), fmt.Sprintf("and %d more", len(missing)-5))
	}
	return []SetupCheck{{Code: SetupQuotaBindingsMissing, Severity: SetupSeverityError,
		Message: fmt.Sprintf("%d operation(s) of saved model surfaces, tool connections and agent connections have no quota binding, so their calls are refused with 503 QUOTA_COVERAGE_UNAVAILABLE: %s", len(missing), strings.Join(sample, "; ")),
		Fix:     quotaFileFix}}
}

// budgetMemberChecks reports budgets that can match no call. Only what the
// saved configuration determines is reported; group sources that identity
// federation or a directory resolver could supply are reported as unverified.
func budgetMemberChecks(all []budgets.Budget, aps []AccessPoint, sources []SetupIdentitySource, groupsVerifiable bool) []SetupCheck {
	parents := map[string]bool{}
	for _, b := range all {
		if b.Parent != "" {
			parents[b.Parent] = true
		}
	}
	apIDs := map[string]bool{}
	for _, ap := range aps {
		apIDs[ap.ID] = true
	}
	known := map[string]string{}
	for _, s := range sources {
		known[auth.MembershipSource(s.Issuer, s.PoolID)] = fmt.Sprintf("provider %q pool_id %q", s.Issuer, s.PoolID)
	}
	var sourceList []string
	for src, desc := range known {
		sourceList = append(sourceList, src+" ("+desc+")")
	}
	sort.Strings(sourceList)
	var out []SetupCheck
	unverified := 0
	for _, b := range all {
		update := fmt.Sprintf("Run aiplex budgets get %[1]s -o yaml > budget.yaml, correct members, then run aiplex budgets update %[1]s -f budget.yaml", b.ID)
		if b.Members.Empty() && !parents[b.ID] {
			out = append(out, SetupCheck{Code: SetupBudgetNoMembers, Severity: SetupSeverityWarning, Subject: b.ID,
				Message: fmt.Sprintf("budget %q names no group, principal, agent, client registration, access point or project, and no budget has it as parent: it matches no call", b.ID),
				Fix:     update})
			continue
		}
		var dead []string
		for _, id := range b.Members.AccessPoints {
			if !apIDs[id] {
				dead = append(dead, "access point "+id)
			}
		}
		for _, g := range b.Members.Groups {
			if !groupsVerifiable {
				unverified++
				continue
			}
			if _, ok := known[g.Source]; !ok {
				dead = append(dead, fmt.Sprintf("group %s (source %s)", g.ID, g.Source))
			}
		}
		if len(dead) == 0 {
			continue
		}
		fix := update
		if len(sourceList) > 0 {
			fix += ". Group sources of the configured identity sources: " + strings.Join(sourceList, "; ")
		}
		out = append(out, SetupCheck{Code: SetupBudgetUnmatchable, Severity: SetupSeverityWarning, Subject: b.ID,
			Message: fmt.Sprintf("budget %q names members that cannot match: %s", b.ID, strings.Join(dead, ", ")),
			Fix:     fix})
	}
	if unverified > 0 {
		out = append(out, SetupCheck{Code: SetupBudgetGroupsUnverified, Severity: SetupSeverityInfo,
			Message: fmt.Sprintf("%d budget group member(s) cannot be verified: identity federation or a directory membership resolver can supply group sources at runtime", unverified)})
	}
	return out
}

// modelPriceChecks reports access point models whose surface model has no
// saved price for a standard request now: their cost is recorded as unknown.
func modelPriceChecks(aps []AccessPoint, surfaces []ModelConnection, prices []usageledger.Price, now time.Time) []SetupCheck {
	bySurface := make(map[string]ModelConnection, len(surfaces))
	for _, c := range surfaces {
		bySurface[c.Surface.ID] = c
	}
	type unpriced struct {
		provider, model string
		aps             []string
	}
	found := map[string]*unpriced{}
	var keys []string
	for _, ap := range aps {
		for _, m := range ap.Models {
			for _, b := range m.allBackends() {
				c, ok := bySurface[b.SurfaceRef]
				if !ok {
					continue // a missing surface is reported by access point validation
				}
				modelID, err := c.Surface.ModelID(b.NativeModel)
				if err != nil {
					continue
				}
				provider := routingPriceProvider(c.Surface)
				if _, ok := usageledger.MatchPrice(prices, usageledger.Record{Plane: usageledger.PlaneLLM, Provider: provider, ModelID: modelID, ResourceID: b.SurfaceRef, StartedAt: now, FinishedAt: now}); ok {
					continue
				}
				key := provider + "\x00" + modelID
				item := found[key]
				if item == nil {
					item = &unpriced{provider: provider, model: modelID}
					found[key] = item
					keys = append(keys, key)
				}
				if len(item.aps) == 0 || item.aps[len(item.aps)-1] != ap.ID {
					item.aps = append(item.aps, ap.ID)
				}
			}
		}
	}
	sort.Strings(keys)
	out := make([]SetupCheck, 0, len(keys))
	for _, key := range keys {
		item := found[key]
		out = append(out, SetupCheck{Code: SetupModelUnpriced, Severity: SetupSeverityWarning, Subject: item.provider + "/" + item.model,
			Message: fmt.Sprintf("model %q (provider %q), served by access point(s) %s, has no saved model price: its cost is recorded as unknown, and a cost budget that applies refuses its calls unless on_unknown_cost is allow_and_flag", item.model, item.provider, strings.Join(item.aps, ", ")),
			Fix:     fmt.Sprintf("Run aiplex usage prices catalog import --all-for-access-point %s, or aiplex usage prices set %s --provider %s --input-per-mtok <price> --output-per-mtok <price>", item.aps[0], item.model, item.provider)})
	}
	return out
}
