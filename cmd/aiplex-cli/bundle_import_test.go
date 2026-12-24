package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// teamBundle is a small tenant. Its access point admits the callers of the
// client registration team-cli, whose destination it is, and its tool
// connection signs people in for the same registration. The budget app comes
// before its parent.
func teamBundle(t *testing.T) tenantConfigBundle {
	t.Helper()
	surface, err := devstack.MockSurfaceSpec(devstack.MockSurface{Surface: "main", Model: "small", Provider: "openai"}, "https://models.example.com")
	if err != nil {
		t.Fatal(err)
	}
	surfaceSpec, err := json.Marshal(surface)
	if err != nil {
		t.Fatal(err)
	}
	registration := func(id string) string {
		return `{"id":"` + id + `","revision":1,"spec":{"id":"` + id + `","profile_id":"codex","mode":"gateway","protocol":"openai-responses","destination_ref":"team",
			"principal_binding":"principal:someone","model_id":"small","auth_mode":"gateway-key","credential_env":"AIPLEX_TOKEN","credential_ref":"aiplex-access-token"}}`
	}
	bundle, err := decodeImportBundle([]byte(`{"schema":"aiplex.export/v2","skipped_sections":["deployment_intents: exported with --include-deployment"],
		"network_profiles":[{"id":"vpc","revision":1,"spec":{"id":"vpc","tenant_id":"acme","kind":"kubernetes-egress","namespace":"aiplex","workload_name":"api",
			"destination_cidrs":["10.0.0.0/8"],"dns_cidrs":["10.0.0.10/32"]}}],
		"oauth_profiles":[{"id":"corp","revision":1,"spec":{"id":"corp","issuer":"https://login.example.com","authorization_endpoint":"https://login.example.com/authorize",
			"token_endpoint":"https://login.example.com/token","client_id":"aiplex","client_secret_ref":"corp-login","redirect_uris":["https://app.example.com/callback"],"pkce_required":true}}],
		"model_surfaces":[{"id":"main","revision":1,"spec":` + string(surfaceSpec) + `}],
		"tool_connections":[{"id":"crm","revision":1,"spec":{"id":"crm","resource_url":"https://tools.example.com/mcp","issuer":"https://login.example.com",
			"client":{"id":"crm","name":"CRM","application_type":"native","redirect_uris":["http://127.0.0.1/callback"]},"client_registration_ref":"team-cli",
			"execution":{"id":"crm","endpoint":"https://tools.example.com/mcp","credential_mode":"delegated-oauth","allowed_tools":["find"],"protocol_version":"2025-06-18","mode":"stateless-json"}}}],
		"agent_connections":[{"id":"helper","revision":1,"spec":{"id":"helper","tenant_id":"acme","provider":"google-agent-runtime","endpoint":"https://agents.example.com",
			"resource_id":"` + devstack.MockAgentResource + `","identity_ref":"agent-token","governance_mode":"invocation","network_profile_ref":"vpc"}}],
		"client_destinations":[{"id":"edge","revision":1,"spec":{"id":"edge","protocols":["openai-responses"],"availability":"configured","endpoint":"https://models.example.com"}}],
		"access_points":[{"id":"team","revision":1,"spec":{"id":"team","display_name":"Team","caller_kinds":["user","client"],"subjects":{"client_registrations":["team-cli"]},
			"models":[{"name":"small","surface_ref":"main","native_model":"small"}],"tools":[{"connection_ref":"crm"}],"agents":[{"name":"helper","connection_ref":"helper"}]}}],
		"client_registrations":[` + registration("dev-cli") + `,` + registration("team-cli") + `],
		"budgets":[{"id":"app","revision":1,"spec":{"id":"app","parent":"org","limit":{"unit":"requests","amount":"10"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},
			"members":{"access_points":["team"]}}},
			{"id":"org","revision":1,"spec":{"id":"org","limit":{"unit":"requests","amount":"100"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},"members":{"client_registrations":["dev-cli"]}}}],
		"model_prices":[{"id":"small","revision":1,"price":{"id":"small","model_id":"small","currency":"USD","scale":6,"meters":{"input_tokens":{"numerator":15,"denominator":100}}}}],
		"contract_discounts":[{"id":"yearly","revision":1,"spec":{"id":"yearly","provider":"openai","effective_from":"2026-01-01T00:00:00Z","discount_pct":"5"}}],
		"licensed_seats":[{"id":"` + usageledger.SeatResourceID("ann") + `","revision":1,"spec":{"principal_id":"ann","active":true,"updated_at":"2026-01-01T00:00:00Z"}}],
		"access_policies":[{"id":"no-large","revision":1,"policy":{"id":"no-large","scope":{"kind":"tenant"},"planes":["model"],"mode":"enforce",
			"rules":[{"id":"r1","effect":"deny","subjects":{"any":true},"targets":{"models":["large*"]}}]}}],
		"hook_policies":[{"id":"no-keys","revision":1,"policy":{"id":"no-keys","scope":{"kind":"tenant"},"planes":["llmplex"],"streaming":"buffer",
			"hooks":[{"id":"h1","type":"redact","phases":["response"],"redact":{"rules":[{"id":"r1","builtin":"aws_access_key_id","action":"deny"}]}}]}}],
		"alert_webhooks":[{"id":"ops","revision":1,"spec":{"id":"ops","display_name":"Ops","enabled":true,"format":"generic","url":"https://alerts.example.com/aiplex","events":["budget.exhausted"],"timeout_ms":5000}}],
		"role_bindings":[{"id":"engineers","revision":1,"group":"engineers","role":"viewer","provider":"https://login.example.com","pool_id":"people","scopes":["mcp:*","a2a:*"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	return bundle
}

// importBundle runs aiplex import and returns its report and what it said on stderr.
func importBundle(t *testing.T, bundle tenantConfigBundle, args ...string) (importReport, string, error) {
	t.Helper()
	raw, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	var out, said bytes.Buffer
	cmd := importCmd()
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetIn(bytes.NewReader(raw))
	cmd.SetOut(&out)
	cmd.SetErr(&said)
	cmd.SetArgs(append([]string{"-f", "-"}, args...))
	err = cmd.ExecuteContext(t.Context())
	var report importReport
	into(t, out.String(), &report)
	return report, said.String(), err
}

// exportBundle runs aiplex export and returns the bundle and what it said on stderr.
func exportBundle(t *testing.T) (tenantConfigBundle, string) {
	t.Helper()
	var out, said bytes.Buffer
	cmd := exportCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&said)
	cmd.SetArgs(nil)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	bundle, err := decodeImportBundle(out.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return bundle, said.String()
}

// outcome is what the report says about one entry.
func (r importReport) outcome(t *testing.T, kind, id string) string {
	t.Helper()
	for _, item := range r.Items {
		if item.Kind == kind && item.ID == id {
			return strings.TrimSuffix(item.Action+": "+item.Detail, ": ")
		}
	}
	t.Fatalf("no %s %s in %+v", kind, id, r.Items)
	return ""
}

func TestImportRestoresATenant(t *testing.T) {
	api := newTenantAPI(t)
	bundle := teamBundle(t)
	report, _, err := importBundle(t, bundle)
	if err != nil || report.Created != 18 || len(report.Items) != 18 {
		t.Fatalf("%v\n%+v", err, report)
	}
	var order []string
	var first aiplex.AccessPoint
	for _, c := range api.writes() {
		id := c.path[strings.LastIndex(c.path, "/")+1:]
		if id == "team" && first.ID == "" {
			into(t, c.body, &first)
		}
		if slices.Contains([]string{"app", "crm", "dev-cli", "helper", "org", "team", "team-cli", "vpc"}, id) {
			order = append(order, id)
		}
	}
	// The access point is saved twice, because team-cli and it refer to each other.
	if want := []string{"vpc", "helper", "team", "dev-cli", "team-cli", "crm", "org", "team", "app"}; !slices.Equal(order, want) {
		t.Errorf("saved %v", order)
	}
	if !admitsNobody(first) || first.Tools != nil || first.Agents != nil {
		t.Errorf("the access point began as %+v", first)
	}

	// Nothing is left to write, and one list per section is enough to see it.
	report, _, err = importBundle(t, bundle)
	if err != nil || report.Unchanged != 18 {
		t.Fatalf("%v\n%+v", err, report)
	}
	listed := map[string]bool{}
	for _, c := range api.calls {
		if c.method != http.MethodGet || listed[c.path] {
			t.Errorf("the second import sent %s %s", c.method, c.path)
		}
		listed[c.path] = true
	}
	if len(listed) != 16 {
		t.Errorf("the second import read %d sections", len(listed))
	}

	exported, _ := exportBundle(t)
	report, said, err := importBundle(t, exported)
	if err != nil || report.Unchanged != 18 || len(report.Items) != 18 {
		t.Fatalf("%v\n%+v", err, report)
	}
	if strings.Count(said, "deployment_intents: ") != 1 {
		t.Errorf("about the deployment intents, which the bundle names:\n%s", said)
	}
}

const firstSavedClosed = ". The access point was first saved so that it admits nobody. If it still does, import again to complete it"

// Until its registration is there, an access point that is open to everybody
// must admit nobody.
func TestInterruptedImportLeavesTheAccessPointClosed(t *testing.T) {
	api := newTenantAPI(t)
	bundle := teamBundle(t)
	bundle.AccessPoints[0].Spec.Subjects = aiplex.AccessPointSubjects{}
	gone := false
	api.answer = func(w http.ResponseWriter, r *http.Request) bool {
		if gone = gone || strings.HasPrefix(r.URL.Path, "/api/v1/clients/registrations/"); gone {
			http.Error(w, `{"code":"UNAVAILABLE","message":"gone"}`, http.StatusServiceUnavailable)
		}
		return gone
	}
	report, _, err := importBundle(t, bundle)
	if got := report.outcome(t, "access-point", "team"); err == nil || got != "failed: aiplex: UNAVAILABLE (503): gone"+firstSavedClosed {
		t.Fatalf("%v\n%s", err, got)
	}
	api.answer = nil
	if status := api.callAs(t, "ann", "team"); status != http.StatusForbidden {
		t.Errorf("a user got %d from the unfinished access point", status)
	}

	api.calls = nil
	report, _, err = importBundle(t, bundle)
	if writes := len(api.writes()); err != nil || report.Created != 6 || report.Unchanged != 12 || writes != report.Created {
		t.Fatalf("%v with %d writes\n%+v", err, writes, report)
	}
	if status := api.callAs(t, "ann", "team"); status != http.StatusOK {
		t.Errorf("a user got %d from the access point", status)
	}
}

// The API can complete an access point although its answer gets lost. The report
// must not say then that it is closed.
func TestImportWithoutAnAnswerAboutTheAccessPoint(t *testing.T) {
	api := newTenantAPI(t)
	bundle := teamBundle(t)
	bundle.AccessPoints[0].Spec.Subjects = aiplex.AccessPointSubjects{}
	writes := 0
	api.answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPut || r.URL.Path != "/api/v1/access-points/team" {
			return false
		}
		if writes++; writes != 2 {
			return false
		}
		api.pass.ServeHTTP(httptest.NewRecorder(), r)
		http.Error(w, `{"code":"BAD_GATEWAY","message":"lost"}`, http.StatusBadGateway)
		return true
	}
	report, _, err := importBundle(t, bundle)
	if got := report.outcome(t, "access-point", "team"); err == nil || got != "failed: aiplex: BAD_GATEWAY (502): lost"+firstSavedClosed {
		t.Errorf("%v\n%s", err, got)
	}
	if status := api.callAs(t, "ann", "team"); status != http.StatusOK {
		t.Errorf("a user got %d from the access point", status)
	}
	if report, _, err := importBundle(t, bundle); err != nil || report.Unchanged != 18 {
		t.Errorf("%v\n%+v", err, report)
	}
}

// An access point in use is not closed, and a registration follows the new
// version that it needs.
func TestImportUpdatesResourcesThatReferToEachOther(t *testing.T) {
	api := newTenantAPI(t)
	bundle := teamBundle(t)
	if _, _, err := importBundle(t, bundle); err != nil {
		t.Fatal(err)
	}
	api.calls = nil
	change := func(spec *json.RawMessage, from, to string) {
		t.Helper()
		changed := strings.Replace(string(*spec), from, to, 1)
		if changed == string(*spec) {
			t.Fatalf("no %s in %s", from, *spec)
		}
		*spec = json.RawMessage(changed)
	}
	change(&bundle.ModelSurfaces[0].Spec, `["small"]`, `["small","medium"]`)
	change(&bundle.ClientRegistrations[1].Spec, `"model_id":"small"`, `"model_id":"medium"`)
	team := &bundle.AccessPoints[0].Spec
	team.Models = append(team.Models, aiplex.AccessPointModel{Name: "medium", SurfaceRef: "main", NativeModel: "medium"})

	report, _, err := importBundle(t, bundle, "--on-conflict", "update", "--yes")
	if err != nil || report.Updated != 3 || report.Unchanged != 15 {
		t.Fatalf("%v\n%+v", err, report)
	}
	var order []string
	for _, c := range api.writes() {
		order = append(order, c.path)
		if strings.Contains(c.body, unfinishedImport) {
			t.Errorf("%s was closed", c.path)
		}
	}
	if want := []string{"/api/v1/llm/surfaces/main", "/api/v1/access-points/team", "/api/v1/clients/registrations/team-cli"}; !slices.Equal(order, want) {
		t.Errorf("saved %v", order)
	}
}

func TestImportDryRunNamesWhatDoesNotResolve(t *testing.T) {
	api := newTenantAPI(t)
	whole := teamBundle(t)
	if report, _, err := importBundle(t, whole, "--dry-run"); err != nil || report.Created != 18 {
		t.Fatalf("%v\n%+v", err, report)
	}
	part := whole
	part.ModelSurfaces, part.AccessPoints = nil, nil
	report, _, err := importBundle(t, part, "--dry-run")
	if err == nil || report.Failed != 3 || report.Created != 13 {
		t.Fatalf("%v\n%+v", err, report)
	}
	const missing = " is neither in the bundle nor in the tenant"
	for _, want := range []struct{ kind, id, outcome string }{
		{"client-registration", "team-cli", `failed: model-surface or client-destination or access-point "team"` + missing},
		{"budget", "app", `failed: access-point "team"` + missing},
		{"budget", "org", "created: would create"}, // its registration has the finding
	} {
		if got := report.outcome(t, want.kind, want.id); got != want.outcome {
			t.Errorf("%s %s\n got %s\nwant %s", want.kind, want.id, got, want.outcome)
		}
	}
	if writes := api.writes(); len(writes) > 0 {
		t.Errorf("a dry run sent %+v", writes)
	}

	// A reference can also mean what the tenant holds.
	surface := tenantConfigBundle{Schema: whole.Schema, ModelSurfaces: whole.ModelSurfaces}
	if _, _, err := importBundle(t, surface); err != nil {
		t.Fatal(err)
	}
	part = whole
	part.ModelSurfaces, part.ClientRegistrations = nil, nil
	report, _, _ = importBundle(t, part, "--dry-run")
	if got, want := report.outcome(t, "access-point", "team"), `failed: client-registration "team-cli"`+missing; got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

func TestImportReportsWhatItCannotSave(t *testing.T) {
	newTenantAPI(t)
	budget := func(id, more string) resources.Record {
		return resources.Record{ID: id, Revision: 1, Spec: json.RawMessage(`{"id":"` + id + `",` + more +
			`"limit":{"unit":"requests","amount":"10"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"}}`)}
	}
	bundle := tenantConfigBundle{Schema: exportBundleSchemaV2, Budgets: []resources.Record{
		budget("circle-a", `"parent":"circle-b",`), budget("circle-b", `"parent":"circle-a",`),
		budget("newer", `"grace":"5",`),
		budget("plain", ""), budget("plain", ""),
	}}
	report, _, err := importBundle(t, bundle)
	if err == nil || report.Created != 1 || report.Failed != 4 {
		t.Fatalf("%v\n%+v", err, report)
	}
	for i, want := range []string{
		`failed aiplex: INVALID_SPEC (400): parent "circle-b" does not exist`,
		`failed aiplex: INVALID_SPEC (400): parent "circle-a" does not exist`,
		`failed this release cannot read it in full: `,
		`created `,
		`failed the bundle holds it twice`,
	} {
		if got := report.Items[i].Action + " " + report.Items[i].Detail; !strings.HasPrefix(got, want) {
			t.Errorf("%s: %s", report.Items[i].ID, got)
		}
	}
}

func TestImportSavesManySeatsWithFewRequests(t *testing.T) {
	api := newTenantAPI(t)
	seat := func(principal, tier string) aiplex.LicensedSeatRecord {
		return aiplex.LicensedSeatRecord{ID: usageledger.SeatResourceID(principal), Revision: 1, Spec: aiplex.LicensedSeat{PrincipalID: principal, LicenseTier: tier, Active: true}}
	}
	held := tenantConfigBundle{Schema: exportBundleSchemaV2, LicensedSeats: []aiplex.LicensedSeatRecord{seat("other", ""), seat("p-0", "basic")}}
	if _, _, err := importBundle(t, held); err != nil {
		t.Fatal(err)
	}
	api.calls = nil
	bundle := tenantConfigBundle{Schema: exportBundleSchemaV2}
	for i := range 2*seatsPerRequest + 1 {
		bundle.LicensedSeats = append(bundle.LicensedSeats, seat(fmt.Sprintf("p-%d", i), ""))
	}
	report, _, err := importBundle(t, bundle)
	if err == nil || report.Created != 2*seatsPerRequest || report.outcome(t, "licensed-seat", usageledger.SeatResourceID("p-0"))[:9] != "conflict:" {
		t.Fatalf("%v\ncreated %d", err, report.Created)
	}
	if writes := api.writes(); len(writes) != 2 {
		t.Errorf("%d requests for %d seats", len(writes), report.Created)
	}
	if exported, _ := exportBundle(t); len(exported.LicensedSeats) != 2*seatsPerRequest+2 {
		t.Errorf("the tenant has %d seats", len(exported.LicensedSeats))
	}

	// The API refuses a request with a seat that is wrong. The others are saved.
	bundle.LicensedSeats = []aiplex.LicensedSeatRecord{seat("q-1", ""), seat("q-2", "two\nlines"), seat("q-3", "")}
	report, _, err = importBundle(t, bundle)
	if err == nil || report.Created != 2 || report.Failed != 1 || !strings.Contains(report.Items[1].Detail, "license_tier") {
		t.Fatalf("%v\n%+v", err, report)
	}

	// An answer with status 200 can name seats that were not saved.
	api.answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet {
			return false
		}
		_, _ = w.Write([]byte(`{"total":3,"created":2,"failed":1,"errors":[{"index":1,"error":"revision conflict"}]}`))
		return true
	}
	bundle.LicensedSeats = []aiplex.LicensedSeatRecord{seat("r-1", ""), seat("r-2", ""), seat("r-3", "")}
	report, _, err = importBundle(t, bundle)
	if err == nil || report.Created != 2 || report.Failed != 1 || report.outcome(t, "licensed-seat", usageledger.SeatResourceID("r-2")) != "failed: revision conflict" {
		t.Fatalf("%v\n%+v", err, report)
	}
}

// A newer server can answer with a budget that this command cannot read in full.
// The export must neither stop nor lose the part that it does not know.
func TestExportKeepsABudgetOfANewerRelease(t *testing.T) {
	api := newTenantAPI(t)
	const spec = `{"id":"b1","grace":"5","limit":{"unit":"requests","amount":"10"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"}}`
	api.answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/v1/budgets/" {
			return false
		}
		_, _ = fmt.Fprintf(w, `{"records":[{"id":"b1","revision":3,"spec":%s}]}`, spec)
		return true
	}
	bundle, _ := exportBundle(t)
	if len(bundle.Budgets) != 1 {
		t.Fatalf("%+v", bundle.Budgets)
	}
	if same, err := canonicalJSONEqual(bundle.Budgets[0].Spec, json.RawMessage(spec)); err != nil || !same {
		t.Errorf("%v\n%s", err, bundle.Budgets[0].Spec)
	}
}

// A server can hold an OAuth profile that it refuses to use, such as one with a
// loopback endpoint from development mode. It must not be missing without a word,
// and an import can replace it.
func TestExportHoldsAnOAuthProfileThatTheServerRefuses(t *testing.T) {
	newTenantAPI(t)
	store, err := sqlstore.Open(t.Context(), sqlstore.DialectSQLite, os.Getenv("AIPLEX_SQLITE_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	unusable := resources.Record{TenantID: "acme", Kind: identityplex.KindOAuthProfile, ID: "corp", Spec: json.RawMessage(`{"id":"corp","client_id":"old","pkce_required":false}`)}
	if _, err := store.ModuleResources().Put(t.Context(), unusable, 0); err != nil {
		t.Fatal(err)
	}

	exported, _ := exportBundle(t)
	if len(exported.OAuthProfiles) != 1 || exported.OAuthProfiles[0].Spec.ClientID != "old" {
		t.Errorf("the bundle holds %+v", exported.OAuthProfiles)
	}
	bundle := tenantConfigBundle{Schema: exportBundleSchemaV2, OAuthProfiles: teamBundle(t).OAuthProfiles}
	if report, _, err := importBundle(t, bundle, "--dry-run"); err == nil || !strings.HasPrefix(report.outcome(t, "oauth-profile", "corp"), "conflict:") {
		t.Errorf("dry run: %v\n%+v", err, report)
	}
	if report, _, err := importBundle(t, bundle, "--on-conflict", "update", "--yes"); err != nil || report.Updated != 1 {
		t.Errorf("%v\n%+v", err, report)
	}
}

func TestExportLeavesOutWebhooksWithACredentialInTheURL(t *testing.T) {
	newTenantAPI(t)
	webhook := func(id, format, url string) aiplex.AlertWebhookRecord {
		return aiplex.AlertWebhookRecord{ID: id, Revision: 1, Spec: aiplex.AlertWebhookSpec{ID: id, Enabled: true, Format: format, URL: url, Events: []string{"budget.exhausted"}}}
	}
	// A bundle of 2.2.0 holds them.
	report, said, err := importBundle(t, tenantConfigBundle{Schema: exportBundleSchemaV2, AlertWebhooks: []aiplex.AlertWebhookRecord{
		webhook("chat", "slack", "https://hooks.slack.com/services/T0/B0/key-1"),
		webhook("pager", "pagerduty", "https://events.pagerduty.com/integration/key-2/enqueue"),
		webhook("plain", "generic", "https://alerts.example.com/aiplex"),
		webhook("query", "generic", "https://alerts.example.com/aiplex?token=key-3"),
	}})
	if err != nil || report.Created != 4 {
		t.Fatalf("%v\n%+v", err, report)
	}
	bundle, listing := exportBundle(t)
	if len(bundle.AlertWebhooks) != 1 || bundle.AlertWebhooks[0].ID != "plain" {
		t.Errorf("the bundle holds %+v", bundle.AlertWebhooks)
	}
	for _, id := range []string{"chat", "pager", "query"} {
		want := "alert_webhooks/" + id + ": its URL can hold a credential. Create it again with: aiplex alerts apply " + id + " -f <file>"
		if !slices.Contains(bundle.SkippedSections, want) || !strings.Contains(listing, want) {
			t.Errorf("not said about %s:\n%s", id, listing)
		}
	}
	raw, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw)+said+listing, "key-") {
		t.Errorf("a credential is in the bundle or on stderr:\n%s\n%s\n%s", raw, said, listing)
	}
}
