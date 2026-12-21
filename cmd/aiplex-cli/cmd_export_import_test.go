package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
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
			_, _ = w.Write([]byte(`{"records":[{"id":"b1","revision":1,"spec":{"id":"b1","limit":{"unit":"requests","amount":"100"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"}}}],"next_cursor":"","scanned":1}`))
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

	// Target server tracks PUT order and supports idempotent re-run + conflict handling.
	stored := map[string]string{}
	var putOrder []string
	dstSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		key := r.URL.Path
		switch r.Method {
		case http.MethodGet:
			if v, ok := stored[key]; ok {
				_, _ = w.Write([]byte(v))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"NOT_FOUND","message":"not found"}`))
		case http.MethodPut:
			var body json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&body)
			putOrder = append(putOrder, key)
			id := key[strings.LastIndex(key, "/")+1:]
			stored[key] = `{"id":"` + id + `","revision":1,"spec":` + string(body) + `}`
			_, _ = w.Write([]byte(stored[key]))
		}
	}))
	defer dstSrv.Close()
	apiURL = dstSrv.URL

	// Dry-run performs zero PUTs.
	output = "json"
	dryOut, err := runSP(t, "", importCmd(), "-f", bundlePath, "--dry-run")
	if err != nil {
		t.Fatalf("import --dry-run: %v", err)
	}
	if len(putOrder) != 0 || !strings.Contains(dryOut, `"created": 6`) {
		t.Fatalf("expected 0 PUTs and 6 planned creates on dry-run, got puts=%v out=%s", putOrder, dryOut)
	}

	// Real import applies in strict dependency order: network-profile -> surfaces -> access-point -> budget -> policy.
	if impOut, err := runSP(t, "", importCmd(), "-f", bundlePath); err != nil {
		t.Fatalf("import apply: %v\n%s", err, impOut)
	}
	wantOrder := []string{
		"/api/v1/network/profiles/np1",
		"/api/v1/llm/surfaces/s1",
		"/api/v1/llm/surfaces/s2",
		"/api/v1/access-points/ap1",
		"/api/v1/budgets/b1",
		"/api/v1/policies/pol1",
	}
	if strings.Join(putOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("wrong import topological order:\n got: %v\nwant: %v", putOrder, wantOrder)
	}

	// Re-importing identical bundle reports unchanged with zero PUTs.
	putOrder = nil
	reOut, err := runSP(t, "", importCmd(), "-f", bundlePath)
	if err != nil {
		t.Fatalf("idempotent re-import: %v", err)
	}
	if len(putOrder) != 0 || !strings.Contains(reOut, `"unchanged": 6`) {
		t.Fatalf("expected unchanged=6 and 0 PUTs, got puts=%v out=%s", putOrder, reOut)
	}

	// Mutate target surface so it differs -> --on-conflict fail rejects; --on-conflict update --yes updates.
	stored["/api/v1/llm/surfaces/s1"] = `{"id":"s1","revision":9,"spec":{"id":"s1","provider":"anthropic"}}`
	if _, err := runSP(t, "", importCmd(), "-f", bundlePath, "--on-conflict", "fail"); err == nil {
		t.Fatal("expected --on-conflict fail to error on differing existing resource")
	}
	putOrder = nil
	if _, err := runSP(t, "", importCmd(), "-f", bundlePath, "--on-conflict", "update", "--yes"); err != nil {
		t.Fatalf("import --on-conflict update: %v", err)
	}
	if len(putOrder) != 1 || putOrder[0] != "/api/v1/llm/surfaces/s1" {
		t.Fatalf("expected only differing s1 to be updated, got %v", putOrder)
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
	// Table output mode on dry-run with non-empty target prints warning and table.
	output = "table"
	tableDry, err := runSP(t, "", dbCmd(), "migrate", "--from", srcPath, "--to-env", "TEST_MIGRATE_TO_DB", "--dry-run")
	if err != nil || !strings.Contains(tableDry, "Dry-run migration plan") || !strings.Contains(tableDry, "Warning: target database is non-empty") {
		t.Fatalf("db migrate table dry-run: err=%v out=%s", err, tableDry)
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
	} {
		if _, err := runSP(t, "", dbCmd(), args...); err == nil {
			t.Fatalf("expected error for args %v", args)
		}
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
			_, _ = w.Write([]byte(`[{"id":"seat1","revision":1,"spec":{"seat_count":10,"currency":"USD","monthly_cost_micros":1000000}}]`))
		case p == "/api/v1/policies" || p == "/api/v1/policies/":
			_, _ = w.Write([]byte(`[{"id":"pol1","revision":1,"spec":{"id":"pol1","scope":{"kind":"tenant"},"planes":["model"],"mode":"enforce","rules":[{"id":"r1","effect":"deny","subjects":{"any":true},"targets":{"models":["m*"]}}]}}]`))
		case p == "/api/v1/hooks/policies" || p == "/api/v1/hooks/policies/":
			_, _ = w.Write([]byte(`[{"id":"hp1","revision":1,"spec":{"id":"hp1","scope":{"kind":"tenant"},"planes":["llmplex"],"streaming":"buffer","hooks":[{"id":"h1","type":"redact","phases":["response"],"redact":{"rules":[{"id":"r1","builtin":"aws_access_key_id","action":"deny"}]}}]}}]`))
		case p == "/api/v1/alerts/webhooks" || p == "/api/v1/alerts/webhooks/":
			_, _ = w.Write([]byte(`{"webhooks":[{"id":"wh1","revision":1,"spec":{"id":"wh1","url":"https://alerts.example/hook","events":["budget.threshold"]}}]}`))
		case p == "/api/v1/iam/role-bindings" || p == "/api/v1/iam/role-bindings/":
			_, _ = w.Write([]byte(`[{"id":"rb1","revision":1,"group":"eng","role":"viewer","provider":"oidc","pool_id":"p1"}]`))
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

	// Target server supporting GET/PUT/POST for every section.
	stored := map[string]string{}
	dstSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		key := r.URL.Path
		switch r.Method {
		case http.MethodGet:
			if v, ok := stored[key]; ok {
				_, _ = w.Write([]byte(v))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"NOT_FOUND","message":"not found"}`))
		case http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			id, _ := body["id"].(string)
			body["revision"] = 1
			enc, _ := json.Marshal(body)
			stored[key+"/"+id] = string(enc)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(enc)
		case http.MethodPut:
			var body json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&body)
			if strings.HasPrefix(key, "/api/v1/iam/role-bindings/") {
				var m map[string]any
				_ = json.Unmarshal(body, &m)
				m["revision"] = 2
				enc, _ := json.Marshal(m)
				stored[key] = string(enc)
				_, _ = w.Write(enc)
				return
			}
			id := key[strings.LastIndex(key, "/")+1:]
			stored[key] = `{"id":"` + id + `","revision":1,"spec":` + string(body) + `}`
			_, _ = w.Write([]byte(stored[key]))
		}
	}))
	defer dstSrv.Close()
	apiURL = dstSrv.URL

	// Import full bundle in table mode (exercises printImportReport + every section create path).
	output = "table"
	impTable, err := runSP(t, "", importCmd(), "-f", bundlePath)
	if err != nil || !strings.Contains(impTable, "Import complete: created=18") {
		t.Fatalf("full import failed: err=%v out=%s", err, impTable)
	}

	// Re-import in table mode -> all 18 unchanged (exercises every section GET path).
	reTable, err := runSP(t, "", importCmd(), "-f", bundlePath)
	if err != nil || !strings.Contains(reTable, "unchanged=18") {
		t.Fatalf("full re-import failed: err=%v out=%s", err, reTable)
	}

	// Mutate role binding + oauth profile, then test --on-conflict skip, dry-run update, and real update.
	stored["/api/v1/iam/role-bindings/rb1"] = `{"id":"rb1","revision":1,"group":"eng","role":"admin","provider":"oidc","pool_id":"p1"}`
	stored["/api/v1/identity/oauth-profiles/op1"] = `{"id":"op1","revision":1,"spec":{"id":"op1","client_id":"other-cid","client_secret_ref":"sm://p/s"}}`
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
