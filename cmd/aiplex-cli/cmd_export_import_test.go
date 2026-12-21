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
	// With --overwrite --yes it succeeds.
	if _, err := runSP(t, "", dbCmd(), "migrate", "--from", srcPath, "--to-env", "TEST_MIGRATE_TO_DB", "--overwrite", "--yes"); err != nil {
		t.Fatalf("db migrate --overwrite --yes failed: %v", err)
	}
}
