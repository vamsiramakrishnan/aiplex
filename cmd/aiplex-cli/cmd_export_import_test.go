package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/exportbundle"
	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestEnvelopeRoundtripsAcrossCLICommands(t *testing.T) {
	var calls []spCall
	const (
		accessPolicySpec   = `{"id":"interns-no-opus","scope":{"kind":"tenant"},"planes":["model"],"mode":"enforce","rules":[{"id":"r1","effect":"deny","subjects":{"any":true},"targets":{"models":["claude-opus-*"]}}]}`
		accessPolicyGetOut = `{"id":"interns-no-opus","revision":3,"policy":` + accessPolicySpec + `}`
		accessPolicyWire   = `{"id":"interns-no-opus","revision":3,"spec":` + accessPolicySpec + `}`

		hookPolicySpec   = `{"id":"pii-guard","scope":{"kind":"tenant"},"planes":["llmplex"],"streaming":"buffer","hooks":[{"id":"h1","type":"redact","phases":["response"],"redact":{"rules":[{"id":"r1","builtin":"aws_access_key_id","action":"deny"}]}}]}`
		hookPolicyGetOut = `{"id":"pii-guard","revision":2,"policy":` + hookPolicySpec + `}`
		hookPolicyWire   = `{"id":"pii-guard","revision":2,"spec":` + hookPolicySpec + `}`

		priceSpec   = `{"id":"gpt-4o","model_id":"gpt-4o","currency":"USD","scale":6,"meters":{"input_tokens":{"numerator":2500000,"denominator":1000000}}}`
		priceGetOut = `{"id":"gpt-4o","revision":4,"price":` + priceSpec + `}`
		priceWire   = `{"id":"gpt-4o","revision":4,"spec":` + priceSpec + `}`

		resourceRecord     = `{"tenant_id":"t1","kind":"model-surface","id":"openai","revision":5,"spec":{"id":"openai","provider":"openai","base_url":"https://api.openai.com"}}`
		quotaPolicyInspect = `{"policy":{"version":"v1","tenant_id":"t1","id":"p1","revision":1,"meters":{}},"reference":{"digest":"abc"},"active":{"digest":"abc"}}`
	)

	spServer(t, &calls, map[string]string{
		"GET /api/v1/policies/interns-no-opus": accessPolicyWire,
		"PUT /api/v1/policies/interns-no-opus": accessPolicyWire,
		"GET /api/v1/hooks/policies/pii-guard": hookPolicyWire,
		"PUT /api/v1/hooks/policies/pii-guard": hookPolicyWire,
		"GET /api/v1/usage/prices/gpt-4o":      priceWire,
		"PUT /api/v1/usage/prices/gpt-4o":      priceWire,
		"GET /api/v1/llm/surfaces/openai":      resourceRecord,
		"PUT /api/v1/llm/surfaces/openai":      resourceRecord,
		"POST /api/v1/quota/policy/validate":   `{"valid":true}`,
	})

	dir := t.TempDir()
	writeFile := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 1. Access policy wrapped under "policy" (from `aiplex policies get -o json`).
	pFile := writeFile("policy.json", accessPolicyGetOut)
	if _, err := runSP(t, "", policiesCmd(), "apply", "interns-no-opus", "-f", pFile); err != nil {
		t.Fatalf("policies apply wrapped envelope: %v", err)
	}

	// 2. Hook policy wrapped under "policy" (from `aiplex hooks policies get -o json`).
	hFile := writeFile("hook.json", hookPolicyGetOut)
	if _, err := runSP(t, "", hooksCmd(), "policies", "set", "-f", hFile); err != nil {
		t.Fatalf("hooks policies set wrapped envelope: %v", err)
	}

	// 3. Model price wrapped under "price" (from `aiplex usage prices get -o json`).
	prFile := writeFile("price.json", priceGetOut)
	if _, err := runSP(t, "", usageCmd(), "prices", "set", "-f", prFile); err != nil {
		t.Fatalf("usage prices set wrapped envelope: %v", err)
	}

	// 4. Module resource wrapped under "spec" (from `aiplex resources get -o json`).
	rFile := writeFile("surface.json", resourceRecord)
	if _, err := runSP(t, "", resourcesCmd(), "apply", "model-surface", "openai", "-f", rFile); err != nil {
		t.Fatalf("resources apply wrapped envelope: %v", err)
	}
	var putSurfaceBody string
	for _, c := range calls {
		if c.method == "PUT" && c.path == "/api/v1/llm/surfaces/openai" {
			putSurfaceBody = c.body
		}
	}
	if strings.Contains(putSurfaceBody, `"tenant_id"`) || !strings.Contains(putSurfaceBody, `"provider":"openai"`) {
		t.Fatalf("resources apply did not unwrap spec envelope: %s", putSurfaceBody)
	}

	// 5. Quota policy inspection wrapped under "policy" (from `aiplex quota policy -o json`).
	qFile := writeFile("quota-policy.json", quotaPolicyInspect)
	if _, err := runSP(t, "", quotaCmd(), "policy-validate", qFile); err != nil {
		t.Fatalf("quota policy-validate wrapped inspection: %v", err)
	}
}

func TestExportFailsClosedAndBlocksSecrets(t *testing.T) {
	// Server returns 500 on budgets -> export MUST fail closed (never silently omit).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/budgets") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"STORE_ERROR","message":"db down"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/api/v1/alerts/webhooks") {
			_, _ = w.Write([]byte(`{"webhooks":[]}`))
			return
		}
		if r.URL.Query().Get("limit") != "" {
			_, _ = w.Write([]byte(`{"records":[],"next_cursor":"","scanned":0}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	prevURL, prevTok, prevOut := apiURL, token, output
	apiURL, token, output = srv.URL, "tok", "table"
	t.Cleanup(func() { apiURL, token, output = prevURL, prevTok, prevOut })

	if _, err := runSP(t, "", exportCmd()); err == nil || !strings.Contains(err.Error(), "budgets") {
		t.Fatalf("expected export to fail closed on budgets error, got %v", err)
	}

	// Secret guard rejects raw secret values but permits *_ref references.
	if err := assertNoExportSecrets([]byte(`{"schema":"aiplex.export/v2","oauth_profiles":[{"id":"p1","spec":{"client_secret_ref":"sm://proj/secret"}}]}`)); err != nil {
		t.Fatalf("expected *_ref reference to be permitted, got %v", err)
	}
	if err := assertNoExportSecrets([]byte(`{"schema":"aiplex.export/v2","oauth_profiles":[{"id":"p1","spec":{"client_secret":"raw-secret-value"}}]}`)); err == nil {
		t.Fatal("expected raw client_secret to be rejected by assertNoExportSecrets")
	}
}

func TestExportPaginatesAndImportAppliesInTopologicalOrder(t *testing.T) {
	// Source server with 2 pages of model_surfaces + access_point + budget + access_policy.
	srcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/network/profiles"):
			_, _ = w.Write([]byte(`{"records":[{"tenant_id":"t","kind":"network-profile","id":"np1","revision":1,"spec":{"id":"np1"}}],"next_cursor":"","scanned":1}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/llm/surfaces"):
			if r.URL.Query().Get("cursor") == "" {
				_, _ = w.Write([]byte(`{"records":[{"tenant_id":"t","kind":"model-surface","id":"s1","revision":1,"spec":{"id":"s1","provider":"openai"}}],"next_cursor":"c2","scanned":1}`))
			} else {
				_, _ = w.Write([]byte(`{"records":[{"tenant_id":"t","kind":"model-surface","id":"s2","revision":1,"spec":{"id":"s2","provider":"google"}}],"next_cursor":"","scanned":1}`))
			}
		case strings.HasPrefix(r.URL.Path, "/api/v1/access-points"):
			_, _ = w.Write([]byte(`{"records":[{"id":"ap1","revision":2,"spec":{"id":"ap1","caller_kinds":["user"],"models":[{"name":"m1","surface_ref":"s1","native_model":"m1"}]}}],"next_cursor":"","scanned":1}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/budgets"):
			_, _ = w.Write([]byte(`{"records":[{"id":"b1","revision":1,"spec":{"id":"b1","limit":{"unit":"requests","amount":"100"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},"members":{"access_points":["ap1"]}}}],"next_cursor":"","scanned":1}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/policies"):
			_, _ = w.Write([]byte(`[{"id":"pol1","revision":1,"spec":{"id":"pol1","scope":{"kind":"tenant"},"planes":["model"],"mode":"enforce","rules":[{"id":"r1","effect":"deny","subjects":{"any":true},"targets":{"models":["claude-opus-*"]}}]}}]`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/alerts/webhooks"):
			_, _ = w.Write([]byte(`{"webhooks":[]}`))
		case r.URL.Query().Get("limit") != "":
			_, _ = w.Write([]byte(`{"records":[],"next_cursor":"","scanned":0}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srcSrv.Close()

	prevURL, prevTok, prevOut := apiURL, token, output
	apiURL, token, output = srcSrv.URL, "tok", "json"
	t.Cleanup(func() { apiURL, token, output = prevURL, prevTok, prevOut })

	bundlePath := filepath.Join(t.TempDir(), "export.json")
	if _, err := runSP(t, "", exportCmd(), "--out", bundlePath); err != nil {
		t.Fatalf("export: %v", err)
	}
	rawBundle, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	var bundle tenantConfigBundle
	if err := json.Unmarshal(rawBundle, &bundle); err != nil {
		t.Fatalf("unmarshal export bundle: %v", err)
	}
	if len(bundle.ModelSurfaces) != 2 || bundle.ModelSurfaces[0].ID != "s1" || bundle.ModelSurfaces[1].ID != "s2" {
		t.Fatalf("expected 2 paginated model_surfaces, got %+v", bundle.ModelSurfaces)
	}

	target := newBundleTarget(t)

	// Dry-run performs zero PUTs.
	output = "json"
	dryOut, err := runSP(t, "", importCmd(), "-f", bundlePath, "--dry-run")
	if err != nil {
		t.Fatalf("import --dry-run: %v", err)
	}
	if len(target.saved) != 0 || !strings.Contains(dryOut, `"created": 6`) {
		t.Fatalf("expected 0 PUTs and 6 planned creates on dry-run, got puts=%v out=%s", target.saved, dryOut)
	}

	// Real import saves a resource after those that it refers to.
	if impOut, err := runSP(t, "", importCmd(), "-f", bundlePath); err != nil {
		t.Fatalf("import apply: %v\n%s", err, impOut)
	}
	wantOrder := []string{
		"/api/v1/network/profiles/np1",
		"/api/v1/llm/surfaces/s1",
		"/api/v1/llm/surfaces/s2",
		"/api/v1/policies/pol1",
		"/api/v1/access-points/ap1",
		"/api/v1/budgets/b1",
	}
	if strings.Join(target.saved, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("wrong import topological order:\n got: %v\nwant: %v", target.saved, wantOrder)
	}

	// Re-importing identical bundle reports unchanged with zero PUTs.
	target.saved = nil
	reOut, err := runSP(t, "", importCmd(), "-f", bundlePath)
	if err != nil {
		t.Fatalf("idempotent re-import: %v", err)
	}
	if len(target.saved) != 0 || !strings.Contains(reOut, `"unchanged": 6`) {
		t.Fatalf("expected unchanged=6 and 0 PUTs, got puts=%v out=%s", target.saved, reOut)
	}

	// Mutate target surface so it differs -> --on-conflict fail rejects; --on-conflict update --yes updates.
	target.stored["/api/v1/llm/surfaces/s1"] = `{"id":"s1","revision":9,"spec":{"id":"s1","provider":"anthropic"}}`
	if _, err := runSP(t, "", importCmd(), "-f", bundlePath, "--on-conflict", "fail"); err == nil {
		t.Fatal("expected --on-conflict fail to error on differing existing resource")
	}
	if _, err := runSP(t, "", importCmd(), "-f", bundlePath, "--on-conflict", "update", "--yes"); err != nil {
		t.Fatalf("import --on-conflict update: %v", err)
	}
	if len(target.saved) != 1 || target.saved[0] != "/api/v1/llm/surfaces/s1" {
		t.Fatalf("expected only differing s1 to be updated, got %v", target.saved)
	}
}

func TestDBMigrateCLI(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "src.db")
	dstPath := filepath.Join(dir, "dst.db")

	src, err := sqlstore.Open(t.Context(), sqlstore.DialectSQLite, srcPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.ModuleResources().Put(t.Context(), resources.Record{
		TenantID: "acme", Kind: "access-point", ID: "team", Spec: json.RawMessage(`{"id":"team"}`),
	}, 0); err != nil {
		t.Fatal(err)
	}
	_ = src.Close()

	t.Setenv("TEST_MIGRATE_TO_DB", "sqlite://"+dstPath)
	prevOut := output
	output = "json"
	t.Cleanup(func() { output = prevOut })

	out, err := runSP(t, "", dbCmd(), "migrate", "--from", srcPath, "--to-env", "TEST_MIGRATE_TO_DB", "--dry-run")
	if err != nil || !strings.Contains(out, `"dry_run": true`) {
		t.Fatalf("db migrate --dry-run failed: err=%v out=%s", err, out)
	}
	out, err = runSP(t, "", dbCmd(), "migrate", "--from", srcPath, "--to-env", "TEST_MIGRATE_TO_DB")
	if err != nil || !strings.Contains(out, `"verified": true`) {
		t.Fatalf("db migrate failed: err=%v out=%s", err, out)
	}
	// Second run without --overwrite must fail closed.
	if _, err := runSP(t, "", dbCmd(), "migrate", "--from", srcPath, "--to-env", "TEST_MIGRATE_TO_DB"); err == nil {
		t.Fatal("expected db migrate to refuse non-empty target without --overwrite")
	}
	// A dry run shows the whole plan and then ends like the copy would.
	for _, format := range []struct{ name, last string }{{"json", `"not_copied": [`}, {"table", "Not copied:"}} {
		output = format.name
		out, err := runSP(t, "", dbCmd(), "migrate", "--from", srcPath, "--to-env", "TEST_MIGRATE_TO_DB", "--dry-run")
		if err == nil || explain(nil, nil, err).code != exitConflict || !strings.Contains(out, format.last) {
			t.Errorf("dry run of a refused copy, %s: err=%v out=%s", format.name, err, out)
		}
		out, err = runSP(t, "", dbCmd(), "migrate", "--from", srcPath, "--to-env", "TEST_MIGRATE_TO_DB", "--dry-run", "--overwrite")
		if err != nil || !strings.Contains(out, format.last) || strings.Contains(out, "--overwrite") {
			t.Errorf("dry run of an allowed copy, %s: err=%v out=%s", format.name, err, out)
		}
	}
	// With --overwrite --yes in table mode prints migrated summary + derived tables.
	tableMig, err := runSP(t, "", dbCmd(), "migrate", "--from", srcPath, "--to-env", "TEST_MIGRATE_TO_DB", "--overwrite", "--yes")
	if err != nil || !strings.Contains(tableMig, "Migrated") || !strings.Contains(tableMig, "(derived)") {
		t.Fatalf("db migrate --overwrite --yes table failed: err=%v out=%s", err, tableMig)
	}
	// Validation errors.
	for _, args := range [][]string{
		{"migrate", "--from", srcPath, "--from-env", "TEST_MIGRATE_TO_DB", "--to", dstPath},
		{"migrate", "--to", dstPath},
		{"migrate", "--from", srcPath},
		{"migrate", "--from-env", "UNSET_MIGRATE_ENV_VAR_XYZ", "--to", dstPath},
		{"migrate", "--from", "mysql://bad/db", "--to", dstPath},
		{"migrate", "--from", srcPath, "--to", dstPath, "--scope", "bogus"},
		{"migrate", "--from", srcPath, "--to", dstPath, "--overwrite"}, // non-interactive without --yes
		{"migrate", "--from", srcPath, "--to", srcPath, "--overwrite", "--yes"},
	} {
		if _, err := runSP(t, "", dbCmd(), args...); err == nil || explain(nil, nil, err).code != exitUsage {
			t.Fatalf("args %v: %v", args, err)
		}
	}
}

// A script reads the report from stdout. Progress goes to stderr.
func TestDBMigrateReportsProgressOnStderr(t *testing.T) {
	dir := t.TempDir()
	from := filepath.Join(dir, "src.db")
	src, err := sqlstore.Open(t.Context(), sqlstore.DialectSQLite, from)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ide", "team"} {
		if _, err := src.ModuleResources().Put(t.Context(), resources.Record{TenantID: "acme", Kind: "access-point", ID: id, Spec: json.RawMessage(`{}`)}, 0); err != nil {
			t.Fatal(err)
		}
	}
	_ = src.Close()
	prevOut := output
	output = "json"
	t.Cleanup(func() { output = prevOut })

	run := func(args ...string) (stdout, stderr string, err error) {
		cmd := dbCmd()
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		var out, errs bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errs)
		cmd.SetArgs(append([]string{"migrate", "--from", from, "--to", filepath.Join(dir, "dst.db")}, args...))
		err = cmd.Execute()
		return out.String(), errs.String(), err
	}
	if _, stderr, err := run("--dry-run"); err != nil || stderr != "" {
		t.Fatalf("dry run: %v, %q", err, stderr)
	}
	stdout, stderr, err := run()
	var report sqlstore.MigrateReport
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || !report.Verified {
		t.Fatalf("copy: %v, %s", err, stdout)
	}
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	if lines[0] != "module_resources: copying 2 row(s)" || len(lines) != len(report.Tables)+len(report.DerivedTables)+1 {
		t.Fatalf("progress of %d tables:\n%s", len(report.Tables), stderr)
	}
}

// The exit codes and hints that docs/storage-and-databases.md states.
func TestDBMigrateExplainsRefusals(t *testing.T) {
	report := sqlstore.MigrateReport{UnstorableRows: 3, Unstorable: []sqlstore.UnstorableRow{
		{Table: "audit_events", TenantID: "acme", Key: "2/evt-b", Columns: []string{"path", "summary"}},
		{Table: "execution_runs", Key: "run-1", Columns: []string{"payload_json"}},
	}}
	for _, tc := range []struct {
		err  error
		code int
		hint string
	}{
		{sqlstore.ErrStoreMissing, exitNotFound, "Nothing was created."},
		{sqlstore.ErrStoreUnknown, exitUsage, "The target still holds what it held before."},
		{sqlstore.ErrStoreVersion, exitUsage, "The target still holds what it held before."},
		{sqlstore.ErrSourceEmpty, exitUsage, "The target still holds what it held before."},
		{sqlstore.ErrSameDatabase, exitUsage, "The target still holds what it held before."},
		{sqlstore.ErrTargetNotWritable, exitUsage, "The target still holds what it held before."},
		{sqlstore.ErrUnstorableText, exitUsage, "audit_events, tenant acme, 2/evt-b: path, summary\nexecution_runs, run-1: payload_json\nand 1 more\nThe target still holds what it held before.\nAdd --escape-text to copy these rows with each such byte written as \\x and two hex digits.\nAn audit event with escaped text no longer verifies in the copy."},
		{sqlstore.ErrTargetNotEmpty, exitConflict, "--overwrite --yes"},
		{sqlstore.ErrSourceChanged, exitConflict, "Stop every AIPlex process that uses the source"},
		{sqlstore.ErrStoreBusy, exitConflict, "Stop every AIPlex process that uses the target"},
		{sqlstore.ErrCommitUnconfirmed, exitError, "may or may not be in place"},
		{errors.New("disk full"), exitError, "The target still holds what it held before."},
	} {
		var got *cliError
		if err := explainDBMigrate(report, fmt.Errorf("target x: %w", tc.err)); !errors.As(err, &got) || got.code != tc.code || !strings.Contains(strings.Join(got.hints, "\n"), tc.hint) {
			t.Errorf("%v: %+v, want exit code %d and %q", tc.err, got, tc.code, tc.hint)
		}
	}
}

// Escaped text costs the proof of an audit event. Whoever reads about such rows,
// before or after the copy, has to learn that.
func TestDBMigrateReportsTextThatPostgreSQLCannotStore(t *testing.T) {
	report := sqlstore.MigrateReport{UnstorableRows: 1, Unstorable: []sqlstore.UnstorableRow{
		{Table: "audit_events", TenantID: "acme", Key: "2/evt-b", Columns: []string{"path"}},
	}}
	for _, tc := range []struct {
		dryRun, escape bool
		title          string
	}{
		{true, false, "With text that PostgreSQL cannot store (needs --escape-text)"},
		{true, true, "To be copied with escaped text"},
		{false, true, "Copied with escaped text"},
	} {
		report.DryRun, report.EscapeText = tc.dryRun, tc.escape
		var out bytes.Buffer
		cmd := dbCmd()
		cmd.SetOut(&out)
		printDBMigrateReport(cmd, report)
		if want := tc.title + ", 1 row(s):\n  audit_events, tenant acme, 2/evt-b: path\nAn audit event with escaped text no longer verifies in the copy."; !strings.Contains(out.String(), want) {
			t.Errorf("dry run %v, --escape-text %v: %s\nwant %s", tc.dryRun, tc.escape, out.String(), want)
		}
	}
	// The plan of a dry run has named the rows before the refusal is explained.
	report.DryRun = true
	var refused *cliError
	if err := explainDBMigrate(report, sqlstore.ErrUnstorableText); !errors.As(err, &refused) || refused.code != exitUsage || len(refused.hints) != 1 || !strings.HasPrefix(refused.hints[0], "Add --escape-text") {
		t.Errorf("dry run: %+v", refused)
	}
}

func TestExportImportAllSectionsAndErrorBranches(t *testing.T) {
	// Source server serves every single exported section + returns 404 on licensed-seats when requested to test --skip-unavailable.
	skipSeats404 := false
	srcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		switch {
		case p == "/api/v1/network/profiles" || p == "/api/v1/network/profiles/":
			_, _ = w.Write([]byte(`{"records":[{"tenant_id":"t","kind":"network-profile","id":"np1","revision":1,"spec":{"id":"np1"}}],"next_cursor":""}`))
		case p == "/api/v1/identity/oauth-profiles" || p == "/api/v1/identity/oauth-profiles/":
			_, _ = w.Write([]byte(`[{"tenant_id":"t","kind":"identity-oauth-profile","id":"op1","revision":1,"spec":{"id":"op1","provider":"google","client_id":"cid","client_secret_ref":"sm://p/s"}}]`))
		case p == "/api/v1/llm/surfaces" || p == "/api/v1/llm/surfaces/":
			_, _ = w.Write([]byte(`{"records":[{"tenant_id":"t","kind":"model-surface","id":"ms1","revision":1,"spec":{"id":"ms1","provider":"openai"}}],"next_cursor":""}`))
		case p == "/api/v1/mcp/connections" || p == "/api/v1/mcp/connections/":
			_, _ = w.Write([]byte(`{"records":[{"tenant_id":"t","kind":"tool-connection","id":"tc1","revision":1,"spec":{"id":"tc1"}}],"next_cursor":""}`))
		case p == "/api/v1/a2a/connections" || p == "/api/v1/a2a/connections/":
			_, _ = w.Write([]byte(`{"records":[{"tenant_id":"t","kind":"agent-connection","id":"ac1","revision":1,"spec":{"id":"ac1"}}],"next_cursor":""}`))
		case p == "/api/v1/clients/destinations" || p == "/api/v1/clients/destinations/":
			_, _ = w.Write([]byte(`{"records":[{"tenant_id":"t","kind":"client-destination","id":"cd1","revision":1,"spec":{"id":"cd1"}}],"next_cursor":""}`))
		case p == "/api/v1/iam/native/bindings" || p == "/api/v1/iam/native/bindings/":
			_, _ = w.Write([]byte(`{"records":[{"tenant_id":"t","kind":"agent-binding","id":"ab1","revision":1,"spec":{"id":"ab1"}}],"next_cursor":""}`))
		case p == "/api/v1/clients/registrations" || p == "/api/v1/clients/registrations/":
			_, _ = w.Write([]byte(`[{"tenant_id":"t","kind":"client-registration","id":"cr1","revision":1,"spec":{"id":"cr1","name":"CLI","caller_kinds":["user"]}}]`))
		case p == "/api/v1/network/deployment-intents" || p == "/api/v1/network/deployment-intents/":
			_, _ = w.Write([]byte(`{"records":[{"tenant_id":"t","kind":"deployment-intent","id":"di1","revision":1,"spec":{"id":"di1"}}],"next_cursor":""}`))
		case p == "/api/v1/access-points" || p == "/api/v1/access-points/":
			_, _ = w.Write([]byte(`{"records":[{"id":"ap1","revision":1,"spec":{"id":"ap1","caller_kinds":["user"]}}],"next_cursor":""}`))
		case p == "/api/v1/budgets" || p == "/api/v1/budgets/":
			_, _ = w.Write([]byte(`{"records":[{"id":"b1","revision":1,"spec":{"id":"b1","limit":{"unit":"requests","amount":"100"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"}}}],"next_cursor":""}`))
		case p == "/api/v1/usage/prices" || p == "/api/v1/usage/prices/":
			_, _ = w.Write([]byte(`[{"id":"pr1","revision":1,"spec":{"id":"pr1","model_id":"gpt-4o","currency":"USD","scale":6,"meters":{"input_tokens":{"numerator":1,"denominator":1}}}}]`))
		case p == "/api/v1/usage/discounts" || p == "/api/v1/usage/discounts/":
			_, _ = w.Write([]byte(`[{"id":"disc1","revision":1,"spec":{"id":"disc1","provider":"openai","percent_bps":500}}]`))
		case p == "/api/v1/usage/licensed-seats" || p == "/api/v1/usage/licensed-seats/":
			if skipSeats404 {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"NOT_FOUND","message":"not enabled"}`))
				return
			}
			_, _ = w.Write([]byte(`[{"id":"` + usageledger.SeatResourceID("ann") + `","revision":1,"spec":{"principal_id":"ann","active":true,"updated_at":"2026-01-01T00:00:00Z"}}]`))
		case p == "/api/v1/policies" || p == "/api/v1/policies/":
			_, _ = w.Write([]byte(`[{"id":"pol1","revision":1,"spec":{"id":"pol1","scope":{"kind":"tenant"},"planes":["model"],"mode":"enforce","rules":[{"id":"r1","effect":"deny","subjects":{"any":true},"targets":{"models":["m*"]}}]}}]`))
		case p == "/api/v1/hooks/policies" || p == "/api/v1/hooks/policies/":
			_, _ = w.Write([]byte(`[{"id":"hp1","revision":1,"spec":{"id":"hp1","scope":{"kind":"tenant"},"planes":["llmplex"],"streaming":"buffer","hooks":[{"id":"h1","type":"redact","phases":["response"],"redact":{"rules":[{"id":"r1","builtin":"aws_access_key_id","action":"deny"}]}}]}}]`))
		case p == "/api/v1/alerts/webhooks" || p == "/api/v1/alerts/webhooks/":
			_, _ = w.Write([]byte(`{"webhooks":[{"id":"wh1","revision":1,"spec":{"id":"wh1","url":"https://alerts.example/hook","events":["budget.threshold"]}}]}`))
		case p == "/api/v1/iam/role-bindings" || p == "/api/v1/iam/role-bindings/":
			_, _ = w.Write([]byte(`[{"id":"rb1","revision":1,"group":"eng","role":"viewer","provider":"oidc","pool_id":"p1","scopes":["a2a:*","llm:*"]}]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srcSrv.Close()

	prevURL, prevTok, prevOut := apiURL, token, output
	apiURL, token, output = srcSrv.URL, "tok", "table"
	t.Cleanup(func() { apiURL, token, output = prevURL, prevTok, prevOut })

	// Export YAML to stdout via global -o yaml.
	output = "yaml"
	yamlOut, err := runSP(t, "", exportCmd(), "--include-deployment")
	if err != nil || !strings.Contains(yamlOut, "schema: aiplex.export/v2") {
		t.Fatalf("export -o yaml failed: err=%v out=%s", err, yamlOut)
	}
	output = "json"
	// --skip-unavailable skips 404 licensed-seats.
	skipSeats404 = true
	skippedOut, err := runSP(t, "", exportCmd(), "--skip-unavailable")
	if err != nil || !strings.Contains(skippedOut, `"licensed_seats"`) {
		t.Fatalf("expected skipped_sections to include licensed_seats: err=%v out=%s", err, skippedOut)
	}
	skipSeats404 = false

	// Export full JSON bundle to file (including deployment intents).
	bundlePath := filepath.Join(t.TempDir(), "full.json")
	if _, err := runSP(t, "", exportCmd(), "--include-deployment", "--out", bundlePath); err != nil {
		t.Fatalf("export full bundle: %v", err)
	}

	target := newBundleTarget(t)

	// Import full bundle in table mode (exercises printImportReport + every section create path).
	output = "table"
	impTable, err := runSP(t, "", importCmd(), "-f", bundlePath)
	if err != nil || !strings.Contains(impTable, "Import complete: created=18") {
		t.Fatalf("full import failed: err=%v out=%s", err, impTable)
	}

	// Re-import in table mode -> all 18 unchanged (exercises the list of every section).
	// A binding that a server read from a file keeps the order of its scopes.
	target.stored["/api/v1/iam/role-bindings/rb1"] = `{"id":"rb1","revision":1,"group":"eng","role":"viewer","provider":"oidc","pool_id":"p1","scopes":["llm:*","a2a:*"]}`
	reTable, err := runSP(t, "", importCmd(), "-f", bundlePath)
	if err != nil || !strings.Contains(reTable, "unchanged=18") {
		t.Fatalf("full re-import failed: err=%v out=%s", err, reTable)
	}

	// Mutate role binding + oauth profile, then test --on-conflict skip, dry-run update, and real update.
	target.stored["/api/v1/iam/role-bindings/rb1"] = `{"id":"rb1","revision":1,"group":"eng","role":"admin","provider":"oidc","pool_id":"p1"}`
	target.stored["/api/v1/identity/oauth-profiles/op1"] = `{"id":"op1","revision":1,"spec":{"id":"op1","client_id":"other-cid","client_secret_ref":"sm://p/s"}}`
	skipOut, err := runSP(t, "", importCmd(), "-f", bundlePath, "--on-conflict", "skip")
	if err != nil || !strings.Contains(skipOut, "skipped=2") {
		t.Fatalf("import --on-conflict skip failed: err=%v out=%s", err, skipOut)
	}
	dryUpdOut, err := runSP(t, "", importCmd(), "-f", bundlePath, "--on-conflict", "update", "--dry-run")
	if err != nil || !strings.Contains(dryUpdOut, "Dry-run plan:") || !strings.Contains(dryUpdOut, "updated=2") {
		t.Fatalf("import --on-conflict update --dry-run failed: err=%v out=%s", err, dryUpdOut)
	}
	updOut, err := runSP(t, "", importCmd(), "-f", bundlePath, "--on-conflict", "update", "--yes")
	if err != nil || !strings.Contains(updOut, "updated=2") {
		t.Fatalf("import --on-conflict update --yes failed: err=%v out=%s", err, updOut)
	}

	// Import validation errors.
	badSchema := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(badSchema, []byte(`{"schema":"unknown/v9"}`), 0o600)
	secretFile := filepath.Join(t.TempDir(), "secret.json")
	_ = os.WriteFile(secretFile, []byte(`{"schema":"aiplex.export/v2","oauth_profiles":[{"id":"p","spec":{"client_secret":"raw"}}]}`), 0o600)
	badJSON := filepath.Join(t.TempDir(), "invalid.json")
	_ = os.WriteFile(badJSON, []byte(`{"schema":"aiplex.export/v2","unknown_field":1}`), 0o600)
	for _, args := range [][]string{
		{},
		{"-f", bundlePath, "--on-conflict", "bogus"},
		{"-f", filepath.Join(t.TempDir(), "missing.json")},
		{"-f", badSchema},
		{"-f", secretFile},
		{"-f", badJSON},
		{"-f", bundlePath, "--on-conflict", "update"}, // non-interactive without --yes
	} {
		if _, err := runSP(t, "", importCmd(), args...); err == nil {
			t.Fatalf("expected import error for args %v", args)
		}
	}
}

// bundleTarget is an API that keeps whatever is saved and lists it.
type bundleTarget struct {
	stored map[string]string // by path
	saved  []string          // the paths of the writes
}

func newBundleTarget(t *testing.T) *bundleTarget {
	t.Helper()
	b := &bundleTarget{stored: map[string]string{}}
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	apiURL = srv.URL
	return b
}

func (b *bundleTarget) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	at := strings.TrimSuffix(r.URL.Path, "/")
	if r.Method == http.MethodGet {
		records := []json.RawMessage{}
		for _, saved := range slices.Sorted(maps.Keys(b.stored)) {
			if path.Dir(saved) == at {
				records = append(records, json.RawMessage(b.stored[saved]))
			}
		}
		var list any = records
		if r.URL.Query().Has("limit") {
			list = map[string]any{"records": records}
		} else if strings.HasPrefix(at, "/api/v1/alerts/") {
			list = map[string]any{"webhooks": records}
		}
		_ = json.NewEncoder(w).Encode(list)
		return
	}
	b.saved = append(b.saved, at)
	body, _ := io.ReadAll(r.Body)
	envelope := func(id string, spec []byte) string {
		return `{"id":"` + id + `","revision":1,"spec":` + string(spec) + `}`
	}
	switch {
	case strings.HasPrefix(at, "/api/v1/iam/role-bindings"): // without an envelope
		var binding struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(body, &binding)
		b.stored["/api/v1/iam/role-bindings/"+binding.ID] = string(body)
		_, _ = w.Write(body)
	case at == "/api/v1/usage/licensed-seats":
		var bulk aiplex.BulkLicensedSeatsRequest
		_ = json.Unmarshal(body, &bulk)
		for _, seat := range bulk.Seats {
			spec, _ := json.Marshal(seat)
			id := usageledger.SeatResourceID(seat.PrincipalID)
			b.stored[at+"/"+id] = envelope(id, spec)
		}
		_, _ = w.Write([]byte(`{}`))
	default:
		b.stored[at] = envelope(path.Base(at), body)
		_, _ = w.Write([]byte(b.stored[at]))
	}
}

// emptyTenant answers every list of an export with nothing.
func emptyTenant(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/alerts/webhooks/"):
			http.Error(w, `{"code":"NOT_FOUND","message":"not found"}`, http.StatusNotFound)
		case strings.HasPrefix(r.URL.Path, "/api/v1/alerts/webhooks"):
			_, _ = w.Write([]byte(`{"webhooks":[]}`))
		case r.URL.Query().Get("limit") != "":
			_, _ = w.Write([]byte(`{"records":[],"next_cursor":"","scanned":0}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(srv.Close)
	prevURL, prevTok, prevOut := apiURL, token, output
	apiURL, token, output = srv.URL, "tok", "table"
	t.Cleanup(func() { apiURL, token, output = prevURL, prevTok, prevOut })
}

func TestExportNamesWhatTheBundleHoldsAndWhatNot(t *testing.T) {
	var sections, fields []string
	for _, s := range new(tenantConfigBundle).sections() {
		sections = append(sections, s.name)
	}
	typ := reflect.TypeFor[tenantConfigBundle]()
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name != "schema" && name != "skipped_sections" {
			fields = append(fields, name)
		}
	}
	if !slices.Equal(sections, exportbundle.Sections) || !slices.Equal(fields, exportbundle.Sections) {
		t.Fatalf("inventory %v\nexported  %v\nbundle    %v", exportbundle.Sections, sections, fields)
	}

	emptyTenant(t)
	var out, listing bytes.Buffer
	cmd := exportCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&listing)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var bundle map[string]json.RawMessage
	if err := json.Unmarshal(out.Bytes(), &bundle); err != nil {
		t.Fatal(err)
	}
	var skipped []string
	if err := json.Unmarshal(bundle["skipped_sections"], &skipped); err != nil {
		t.Fatal(err)
	}
	guide, err := os.ReadFile("../../docs/storage-and-databases.md")
	if err != nil {
		t.Fatal(err)
	}
	named := func(name string) {
		t.Helper()
		if !slices.ContainsFunc(skipped, func(s string) bool { return strings.HasPrefix(s, name+": ") }) {
			t.Errorf("the bundle does not say that it lacks %s", name)
		}
	}
	for _, name := range exportbundle.Sections {
		if name == "deployment_intents" {
			named(name)
			if _, ok := bundle[name]; ok {
				t.Errorf("%s was not exported and is in the bundle", name)
			}
		} else if string(bundle[name]) != "[]" {
			t.Errorf("empty section %s is %q", name, bundle[name])
		}
	}
	for _, o := range exportbundle.Omissions {
		named(o.Name)
	}
	for _, name := range append(slices.Clone(exportbundle.Sections), omissionNames()...) {
		if !strings.Contains(listing.String(), "  "+name+": ") {
			t.Errorf("stderr does not list %s", name)
		}
		if !strings.Contains(string(guide), "`"+name+"`") {
			t.Errorf("docs/storage-and-databases.md does not list %s", name)
		}
	}

	// A bundle of 2.2.0 leaves the same kinds out without saying so.
	old := filepath.Join(t.TempDir(), "old.json")
	if err := os.WriteFile(old, []byte(`{"schema":"aiplex.export/v2","skipped_sections":["hook_policies"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	text, err := runSP(t, "", importCmd(), "-f", old, "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append(omissionNames(), "hook_policies", "deployment_intents") {
		if !strings.Contains(text, "\n  "+name) {
			t.Errorf("import does not say that it leaves out %s:\n%s", name, text)
		}
	}
	// One of 2.1.0 also lacks what that release did not know or could not read.
	// It holds the webhooks as the API answered them, in an object.
	v1 := `{"schema":"aiplex.export/v1","budgets":[],"alert_webhooks":{"webhooks":[{"id":"ops","revision":1,` +
		`"spec":{"id":"ops","url":"https://alerts.example/hook","events":["budget.exhausted"]}}]}}`
	if err := os.WriteFile(old, []byte(v1), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, err = runSP(t, "", importCmd(), "-f", old, "--dry-run"); err != nil {
		t.Fatal(err)
	}
	for _, name := range exportbundle.Sections {
		if held := name == "budgets" || name == "alert_webhooks"; strings.Contains(text, "\n  "+name+": missing") == held {
			t.Errorf("bundle of 2.1.0, about %s:\n%s", name, text)
		}
	}
	if !strings.Contains(text, "created=1") {
		t.Errorf("the webhook of a 2.1.0 bundle is not in the plan:\n%s", text)
	}
	for _, bad := range []string{`{"schema":"aiplex.export/v1","unknown":1}`, `{"schema":"aiplex.export/v3"}`, `{}`, `[]`} {
		if _, err := decodeImportBundle([]byte(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// An export names commands for what it leaves out. Each one has to run with a
// value for every placeholder.
func TestCommandsForWhatABundleLacks(t *testing.T) {
	api := newTenantAPI(t)
	guide, err := os.ReadFile("../../docs/storage-and-databases.md")
	if err != nil {
		t.Fatal(err)
	}
	values := strings.NewReplacer("<principal-id>", auth.CanonicalPrincipalID("https://idp.example", "people", "ann"),
		"<budget-id>", "seat", "<client-id>", "tutor", "<name>", "Tutor", "<tenant>", "acme")
	for _, o := range exportbundle.Omissions {
		_, line, ok := strings.Cut(o.Reason, ": aiplex ")
		if !ok || line == "db migrate" { // its addresses are explained in its help
			continue
		}
		if !strings.Contains(string(guide), "`aiplex "+line+"`") {
			t.Errorf("docs/storage-and-databases.md does not name %q for %s", line, o.Name)
		}
		var out bytes.Buffer
		root := newTestRootCmd(t)
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append(strings.Fields(values.Replace(line)), "--url", api.url))
		if err := root.Execute(); err != nil && explain(root, nil, err).code == exitUsage {
			t.Errorf("aiplex %s: %v", line, err)
		}
	}
}

func omissionNames() []string {
	var out []string
	for _, o := range exportbundle.Omissions {
		out = append(out, o.Name)
	}
	return out
}

// Role bindings apply to every tenant. The administrator of another tenant
// than the home tenant exports without them, and only without them.
func TestExportByTheAdministratorOfAnotherTenant(t *testing.T) {
	code := "DEPLOYMENT_SCOPE_REQUIRED"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/iam/role-bindings"):
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"` + code + `","message":"refused"}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/alerts/webhooks"):
			_, _ = w.Write([]byte(`{"webhooks":[]}`))
		case r.URL.Query().Get("limit") != "":
			_, _ = w.Write([]byte(`{"records":[],"next_cursor":"","scanned":0}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()
	prevURL, prevTok, prevOut := apiURL, token, output
	apiURL, token, output = srv.URL, "tok", "json"
	t.Cleanup(func() { apiURL, token, output = prevURL, prevTok, prevOut })

	out, err := runSP(t, "", exportCmd(), "--skip-unavailable")
	if err != nil || !strings.Contains(out, `"role_bindings: applies to every tenant`) || strings.Contains(out, `"role_bindings": [`) {
		t.Fatalf("%v\n%s", err, out)
	}
	code = "ACTION_DENIED"
	if _, err := runSP(t, "", exportCmd(), "--skip-unavailable"); err == nil || !strings.Contains(err.Error(), "role_bindings") {
		t.Fatalf("an unreadable section was left out: %v", err)
	}
}
