package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/pkg/userfederation"
)

func setupCodes(checks []SetupCheck) []string {
	out := make([]string, 0, len(checks))
	for _, c := range checks {
		out = append(out, c.Code+"/"+c.Severity+"/"+c.Subject)
	}
	return out
}

func TestSetupRoleBindingChecks(t *testing.T) {
	sources := []SetupIdentitySource{{Issuer: "https://a.example", PoolID: "pool-a"}, {Issuer: "https://b.example", PoolID: "pool-b"}}
	bindings := []models.RoleBinding{
		{ID: "pinned", Group: "admins", Role: models.RoleAdmin, Provider: "https://a.example", PoolID: "pool-a"},
		{ID: "bare", Group: "admins", Role: models.RoleAdmin},
		{ID: "half", Group: "ops", Role: models.RoleDeployer, Provider: "https://a.example"},
		{ID: "typo", Group: "ops", Role: models.RoleDeployer, Provider: "https://c.example", PoolID: "pool-c"},
	}
	got := roleBindingChecks(SetupIdentity{Sources: sources, PinsRequired: true}, bindings)
	want := []string{"ROLE_BINDING_UNPINNED/error/bare", "ROLE_BINDING_UNPINNED/error/half", "ROLE_BINDING_UNKNOWN_SOURCE/warning/typo"}
	if strings.Join(setupCodes(got), ",") != strings.Join(want, ",") {
		t.Fatalf("checks: %v", setupCodes(got))
	}
	if !strings.Contains(got[0].Fix, "aiplex iam role-bindings apply -f binding.yaml") || !strings.Contains(got[0].Fix, `provider "https://b.example" pool_id "pool-b"`) {
		t.Fatalf("fix does not name the command and the sources: %s", got[0].Fix)
	}
	// One source, no federation: bare bindings match, so nothing is reported.
	if got := roleBindingChecks(SetupIdentity{Sources: sources[:1]}, bindings[:2]); len(got) != 0 {
		t.Fatalf("pins not required: %v", setupCodes(got))
	}
	// Federation can add domains at runtime: an unknown issuer is not provable.
	got = roleBindingChecks(SetupIdentity{Sources: sources, Federation: true, PinsRequired: true}, bindings)
	if len(got) != 2 || !strings.Contains(got[0].Message, "identity federation is on") {
		t.Fatalf("federation: %v", got)
	}
}

func TestSetupIdentitySourceChecks(t *testing.T) {
	if got := identitySourceChecks(true, SetupIdentity{}); len(got) != 0 {
		t.Fatalf("development: %v", got)
	}
	if got := identitySourceChecks(false, SetupIdentity{}); len(got) != 1 || got[0].Severity != SetupSeverityError {
		t.Fatalf("no source: %v", got)
	}
	workload := SetupIdentity{Sources: []SetupIdentitySource{{Issuer: "https://a.example", PoolID: "p"}}}
	if got := identitySourceChecks(false, workload); len(got) != 1 || got[0].Code != SetupIdentitySourceMissing || got[0].Severity != SetupSeverityWarning {
		t.Fatalf("workload only: %v", got)
	}
	workload.Federation = true
	if got := identitySourceChecks(false, workload); len(got) != 0 {
		t.Fatalf("federation may identify people: %v", got)
	}
	if got := identitySourceChecks(false, SetupIdentity{Sources: []SetupIdentitySource{{Issuer: "i", PoolID: "p", Workforce: true}}}); len(got) != 0 {
		t.Fatalf("workforce: %v", got)
	}
}

func TestSetupQuotaModuleChecks(t *testing.T) {
	aps := []AccessPoint{{ID: "plain"}, {ID: "limited", QoS: &AccessPointQoS{Class: "standard"}}}
	got := quotaModuleChecks(false, false, 2, aps)
	if strings.Join(setupCodes(got), ",") != "QUOTAPLEX_OFF_WITH_BUDGETS/error/,QUOTAPLEX_OFF_WITH_QOS/error/limited" {
		t.Fatalf("off: %v", setupCodes(got))
	}
	if !strings.Contains(got[0].Fix, "aiplex quota deployment-file") || !strings.Contains(got[0].Fix, "AIPLEX_MODULES") {
		t.Fatalf("fix: %s", got[0].Fix)
	}
	if got := quotaModuleChecks(true, false, 1, nil); len(got) != 1 || got[0].Code != SetupQuotaTenantMissing {
		t.Fatalf("tenant missing: %v", got)
	}
	if got := quotaModuleChecks(true, true, 3, aps); len(got) != 0 {
		t.Fatalf("on: %v", got)
	}
	if got := quotaModuleChecks(false, false, 0, aps[:1]); len(got) != 0 {
		t.Fatalf("nothing needs quota: %v", got)
	}
}

func TestSetupQuotaBindingChecks(t *testing.T) {
	plan := QuotaDeploymentPlan{Bindings: []QuotaBinding{
		{ID: "kept", Plane: "llmplex", ResourceID: "genai", OperationID: "models.generateContent"},
		{ID: "new", Plane: "llmplex", ResourceID: "genai", OperationID: "models.generateContent", Model: "m"},
		{ID: "shared", Plane: "a2aplex", ResourceID: "helper", OperationID: "invoke", Provider: "aiplex-agent"},
	}}
	got := quotaBindingChecks(plan, map[string]bool{"kept": true})
	if len(got) != 1 || got[0].Code != SetupQuotaBindingsMissing || !strings.Contains(got[0].Message, "1 operation(s)") || !strings.Contains(got[0].Message, "genai models.generateContent model m") {
		t.Fatalf("missing: %v", got)
	}
	if got := quotaBindingChecks(plan, map[string]bool{"kept": true, "new": true}); len(got) != 0 {
		t.Fatalf("covered: %v", got)
	}
}

func TestSetupBudgetMemberChecks(t *testing.T) {
	sources := []SetupIdentitySource{{Issuer: "https://a.example", PoolID: "pool-a"}}
	good := auth.MembershipSource("https://a.example", "pool-a")
	all := []budgets.Budget{
		{ID: "parent"},
		{ID: "child", Parent: "parent", Members: budgets.Members{Groups: []quotaplex.GroupRef{{Source: good, ID: "eng"}}}},
		{ID: "empty"},
		{ID: "filters-only", Members: budgets.Members{Models: []string{"m"}}},
		{ID: "dead", Members: budgets.Members{AccessPoints: []string{"gone", "ide"}, Groups: []quotaplex.GroupRef{{Source: "source-unknown", ID: "ops"}}}},
	}
	aps := []AccessPoint{{ID: "ide"}}
	got := budgetMemberChecks(all, aps, sources, true)
	want := "BUDGET_NO_MEMBERS/warning/empty,BUDGET_NO_MEMBERS/warning/filters-only,BUDGET_UNMATCHABLE/warning/dead"
	if strings.Join(setupCodes(got), ",") != want {
		t.Fatalf("checks: %v", setupCodes(got))
	}
	if !strings.Contains(got[2].Message, "access point gone") || strings.Contains(got[2].Message, "access point ide") || !strings.Contains(got[2].Message, "group ops") || !strings.Contains(got[2].Fix, good) {
		t.Fatalf("unmatchable: %+v", got[2])
	}
	// Group sources cannot be verified: say so, never guess.
	got = budgetMemberChecks(all, aps, sources, false)
	last := got[len(got)-1]
	if last.Code != SetupBudgetGroupsUnverified || last.Severity != SetupSeverityInfo || !strings.Contains(last.Message, "2 budget group member(s)") {
		t.Fatalf("unverified: %v", setupCodes(got))
	}
	if strings.Contains(got[2].Message, "group ops") {
		t.Fatalf("an unverifiable group was reported as unmatchable: %s", got[2].Message)
	}
}

func TestSetupModelPriceChecks(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	surface := modelapi.Surface{ID: "genai", Protocol: "google-genai", Publisher: "google", Models: []string{"priced", "unpriced"}}
	aps := []AccessPoint{
		{ID: "a", Models: []AccessPointModel{{Name: "p", SurfaceRef: "genai", NativeModel: "priced"}, {Name: "u", SurfaceRef: "genai", NativeModel: "unpriced"}, {Name: "x", SurfaceRef: "missing", NativeModel: "m"}}},
		{ID: "b", Models: []AccessPointModel{{Name: "u", SurfaceRef: "genai", NativeModel: "unpriced"}}},
	}
	prices := []usageledger.Price{{ID: "p", ModelID: "priced", Currency: "USD", Scale: 6, Meters: map[string]usageledger.Rational{"input_tokens": {Numerator: 1, Denominator: 1}}}}
	got := modelPriceChecks(aps, []ModelConnection{{Surface: surface}}, prices, now)
	if len(got) != 1 || got[0].Code != SetupModelUnpriced || got[0].Subject != "google/unpriced" || !strings.Contains(got[0].Message, "access point(s) a, b") {
		t.Fatalf("unpriced: %+v", got)
	}
	if !strings.Contains(got[0].Fix, "aiplex usage prices catalog import --all-for-access-point a") || !strings.Contains(got[0].Fix, "--provider google") {
		t.Fatalf("fix: %s", got[0].Fix)
	}
}

func setupChecksRequest(t *testing.T, f *apFixture) (int, SetupReport) {
	t.Helper()
	r := httptest.NewRequest("GET", "/api/v1/setup/checks", nil)
	ctx := context.WithValue(r.Context(), keyWIFIdentity, f.identity)
	ctx = context.WithValue(ctx, keyWIFAccess, f.access)
	w := httptest.NewRecorder()
	f.h.SetupChecks(w, r.WithContext(ctx))
	var report SetupReport
	if w.Code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
			t.Fatal(err, w.Body.String())
		}
	}
	return w.Code, report
}

func TestSetupChecksEndpoint(t *testing.T) {
	f := newAPFixture(t)
	f.access.Roles = []models.IAMRole{models.RoleDeployer}
	if code, _ := setupChecksRequest(t, f); code != 403 {
		t.Fatalf("non-admin: %d", code)
	}
	f.access.Roles = []models.IAMRole{models.RoleAdmin}
	ap := apSpec()
	ap.ID, ap.QoS = "limited", &AccessPointQoS{Class: "standard"}
	f.put(AccessPointKind, "limited", ap)
	f.h.Setup = &SetupEnvironment{
		Identity: func() SetupIdentity {
			return SetupIdentity{PinsRequired: true, Sources: []SetupIdentitySource{{Issuer: "i", PoolID: "p", Workforce: true}, {Issuer: "j", PoolID: "q"}}}
		},
		RoleBindings: func(context.Context) ([]models.RoleBinding, error) {
			return []models.RoleBinding{{ID: "bare", Group: "admins", Role: models.RoleAdmin}}, nil
		},
	}
	code, report := setupChecksRequest(t, f)
	codes := strings.Join(setupCodes(report.Checks), ",")
	if code != 200 || report.TenantID != "tenant" || report.Errors < 2 || !strings.Contains(codes, "ROLE_BINDING_UNPINNED/error/bare") || !strings.Contains(codes, "QUOTAPLEX_OFF_WITH_QOS/error/limited") || !strings.Contains(codes, "MODEL_UNPRICED/warning/") {
		t.Fatalf("report: %d %+v", code, report)
	}
	if report.Checks[0].Severity != SetupSeverityError {
		t.Fatalf("errors are listed first: %v", codes)
	}

	// A store that cannot be read is an error, not a clean report.
	f.h.Setup.RoleBindings = func(context.Context) ([]models.RoleBinding, error) { return nil, errors.New("down") }
	if _, report := setupChecksRequest(t, f); !strings.Contains(strings.Join(setupCodes(report.Checks), ","), "SETUP_CHECK_UNAVAILABLE/error/role binding") {
		t.Fatalf("unavailable: %v", setupCodes(report.Checks))
	}
}

func TestSetupChecksReportOperationsWithoutQuotaBindings(t *testing.T) {
	f := newAPFixture(t)
	f.access.Roles = []models.IAMRole{models.RoleAdmin}
	policy := quotaplex.Policy{Version: quotaplex.Version, TenantID: "tenant", ID: "team-policy", Revision: 1, EffectiveAt: apQuotaNow.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}, "calls": {ID: "calls", Unit: "calls"}},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "team-active", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}}}
	bindings := []QuotaBinding{{ID: "github-search", TenantID: "tenant", Plane: "mcplex", ResourceID: "github", OperationID: "tools/call:search", Profile: "request-count", FundingAccountID: "team", Provider: "mcp", Meters: map[string]string{"requests": "requests", "tool_calls": "calls"}}}
	quota, err := NewQuotaHost(context.Background(), QuotaHostConfig{Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}}, Bindings: bindings, MaxMembershipAge: 10 * time.Minute}, quotaplex.NewMemoryStore(), func() time.Time { return apQuotaNow }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = quota
	_, report := setupChecksRequest(t, f)
	var found *SetupCheck
	for i := range report.Checks {
		if report.Checks[i].Code == SetupQuotaBindingsMissing {
			found = &report.Checks[i]
		}
	}
	if found == nil || found.Severity != SetupSeverityError || strings.Contains(found.Message, "tools/call:search;") || !strings.Contains(found.Message, "QUOTA_COVERAGE_UNAVAILABLE") || !strings.Contains(found.Fix, "aiplex quota deployment-file") {
		t.Fatalf("missing bindings: %+v", report.Checks)
	}
}

func TestSetupChecksFindSignInsThatCannotBeRenewed(t *testing.T) {
	login := func(scopes ...string) *userfederation.LoginConfig {
		return &userfederation.LoginConfig{Enabled: true, Scopes: scopes}
	}
	got := signInRenewalChecks([]userfederation.Provider{
		{ID: "okta", Preset: "oidc", Login: login("openid", "email")},
		{ID: "entra", Preset: "oidc", Login: login("openid", "offline_access")},
		{ID: "google", Preset: userfederation.PresetGoogleWorkspace, Login: login("openid")},
		{ID: "off", Preset: "oidc", Login: &userfederation.LoginConfig{}},
		{ID: "disabled", Preset: "oidc", Disabled: true, Login: login()},
		{ID: "workloads", Preset: "oidc"},
	})
	if len(got) != 1 || got[0].Code != SetupSignInNotRenewed || got[0].Subject != "okta" || got[0].Severity != SetupSeverityWarning {
		t.Fatalf("%+v", got)
	}
}
