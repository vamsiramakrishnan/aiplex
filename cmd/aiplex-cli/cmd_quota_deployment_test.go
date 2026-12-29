package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const quotaPlanBinding = `{"id":"llm-genai-models-generateContent","tenant_id":"acme","plane":"llmplex","resource_id":"genai","operation_id":"models.generateContent","profile":"request-count","provider":"google","meters":{"requests":"requests"}}`

func quotaPlanBody(valid bool, digest string) string {
	validation := `{"valid":true,"validator":"engine","reference":{"id":"team","revision":4,"digest":"sha256:new"}}`
	if !valid {
		validation = `{"valid":false,"validator":"host","error":"quota binding names an unknown funding account"}`
	}
	return `{"tenant_id":"acme","policy":{"version":"v1","tenant_id":"acme","id":"team","revision":4},"expected_digest":"` + digest +
		`","max_membership_age":600000000000,"bindings":[` + quotaPlanBinding + `],"generated":1,"kept":0,"dropped":["retired"],"validation":` + validation +
		`,"warnings":["surface genai lists no models: only calls that name no model are covered"]}`
}

func TestQuotaDeploymentFileWritesAFreshFile(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/quota/deployment-plan": quotaPlanBody(true, "")})
	path := filepath.Join(t.TempDir(), "quota.json")
	out, err := runSP(t, "", quotaCmd(), "deployment-file", "--out", path, "--concurrency", "16")
	if err != nil {
		t.Fatal(err, out)
	}
	if len(calls) != 1 || calls[0].query != "concurrency=16" {
		t.Fatalf("%+v", calls)
	}
	for _, want := range []string{"Warning: surface genai lists no models", "Policy team revision 4 (sha256:new). Bindings: 1 generated, 0 kept, 1 dropped for removed resources (retired).", "AIPLEX_QUOTA_FILE on every replica"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	var doc struct {
		Version string `json:"version"`
		Host    struct {
			MaxMembershipAge int64 `json:"max_membership_age"`
			Tenants          []map[string]json.RawMessage
			Bindings         []map[string]any
		} `json:"host"`
	}
	raw, _ := os.ReadFile(path)
	if err = json.Unmarshal(raw, &doc); err != nil || doc.Version != "v1" || doc.Host.MaxMembershipAge != 600000000000 || len(doc.Host.Tenants) != 1 || len(doc.Host.Bindings) != 1 {
		t.Fatalf("%v %s", err, raw)
	}
	if string(doc.Host.Tenants[0]["activate"]) != "true" || doc.Host.Tenants[0]["expected_digest"] != nil {
		t.Fatalf("a first policy has no expected digest: %s", raw)
	}
}

func TestQuotaDeploymentFileKeepsTheRestOfTheCurrentFile(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/quota/deployment-plan": quotaPlanBody(true, "sha256:active")})
	dir := t.TempDir()
	current := `{"version":"v1","actors":[{"principal_id":"svc"}],"recovery_interval":"10s","host":{"max_membership_age":300000000000,
"tenants":[{"policy":{"tenant_id":"other","id":"o"},"activate":true},{"policy":{"tenant_id":"acme","id":"team","revision":3},"expected_digest":"sha256:older","business_ai_code":{"x":1}}],
"bindings":[{"id":"o1","tenant_id":"other"},{"id":"stale","tenant_id":"acme"}]}}`
	from, path := filepath.Join(dir, "current.json"), filepath.Join(dir, "next.json")
	if err := os.WriteFile(from, []byte(current), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runSP(t, "", quotaCmd(), "deployment-file", "--from", from, "--out", path); err != nil {
		t.Fatal(err, out)
	}
	raw, _ := os.ReadFile(path)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	host := doc["host"].(map[string]any)
	tenants, bindings := host["tenants"].([]any), host["bindings"].([]any)
	acme := tenants[1].(map[string]any)
	if doc["recovery_interval"] != "10s" || doc["actors"] == nil || host["max_membership_age"] != float64(300000000000) {
		t.Fatalf("other sections not kept: %s", raw)
	}
	if len(tenants) != 2 || tenants[0].(map[string]any)["policy"].(map[string]any)["tenant_id"] != "other" || acme["expected_digest"] != "sha256:active" || acme["business_ai_code"] == nil || acme["policy"].(map[string]any)["revision"] != float64(4) {
		t.Fatalf("tenants: %s", raw)
	}
	if len(bindings) != 2 || bindings[0].(map[string]any)["id"] != "o1" || bindings[1].(map[string]any)["id"] != "llm-genai-models-generateContent" {
		t.Fatalf("bindings: %s", raw)
	}
}

func TestQuotaDeploymentFileWritesNothingThatDoesNotValidate(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/quota/deployment-plan": quotaPlanBody(false, "")})
	path := filepath.Join(t.TempDir(), "quota.json")
	out, err := runSP(t, "", quotaCmd(), "deployment-file", "--out", path)
	if err == nil || !strings.Contains(err.Error(), "unknown funding account; nothing written") {
		t.Fatal(err, out)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("a file was written for a deployment that does not validate")
	}
}
