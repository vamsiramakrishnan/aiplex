package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

func TestSafe_LLMSurfacesApplyAllRegionalAndBusinessAICodeFieldsAndCatalogIDs(t *testing.T) {
	allOps := modelapi.BusinessAICodeOperations()
	var opIDs []string
	for _, op := range allOps {
		if op.ID != modelapi.BusinessAICodeFetchLicensesOperation && op.ID != modelapi.BusinessAICodeSendGlobalTelemetryOperation { // regional us excludes global-only ops
			opIDs = append(opIDs, "    - "+op.ID)
		}
	}
	yamlSpec := `surface:
  id: agy-us-regional
  protocol: google-businessaicode
  origin: https://businessaicode.us.rep.googleapis.com
  api_version: v1beta
  project: corp-ge-prod
  location: us
  models:
    - gemini-2.5-pro
    - claude-sonnet-4-5
  operations:
` + strings.Join(opIDs, "\n") + `
  business_ai_code:
    user_tier: gcp-ge-plus-tier
    allowed_user_tiers:
      - gcp-ge-standard-tier
      - gcp-ge-plus-tier
    client_user_agent: "antigravity/cli/1.2.15 (aidev_client; auth_method=gcp)"
identity_ref: gcp-wif-sts
billing_project: corp-billing-proj
`
	var stored []byte
	opsRaw, _ := json.Marshal(modelapi.Operations())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/llm/operations":
			_, _ = w.Write(opsRaw)
		case r.Method == "GET" && r.URL.Path == "/api/v1/llm/surfaces/agy-us-regional":
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"not found"}}`))
		case r.Method == "PUT" && r.URL.Path == "/api/v1/llm/surfaces/agy-us-regional":
			stored, _ = io.ReadAll(r.Body)
			_, _ = w.Write([]byte(`{"tenant_id":"t","kind":"model-surface","id":"agy-us-regional","revision":1,"spec":` + string(stored) + `}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	f := filepath.Join(t.TempDir(), "baic-us.yaml")
	if err := os.WriteFile(f, []byte(yamlSpec), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runLLMX(t, server, "table", "llm", "surfaces", "apply", "-f", f); err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	var conn modelapi.Connection
	if err := json.Unmarshal(stored, &conn); err != nil {
		t.Fatalf("unmarshal stored spec: %v", err)
	}
	if err := conn.Surface.Validate(); err != nil {
		t.Fatalf("stored surface invalid: %v", err)
	}
	if conn.BillingProject != "corp-billing-proj" || conn.IdentityRef != "gcp-wif-sts" ||
		conn.Surface.Location != "us" || conn.Surface.Origin != "https://businessaicode.us.rep.googleapis.com" ||
		conn.Surface.BusinessAICode == nil || conn.Surface.BusinessAICode.ClientUserAgent != "antigravity/cli/1.2.15 (aidev_client; auth_method=gcp)" ||
		len(conn.Surface.Operations) != 10 {
		t.Fatalf("field lost in CLI apply: %+v", conn)
	}
}

func TestRepro_LLMSurfaces_BrokenGoogleCatalogCommandHintAndCapacitySubcommand(t *testing.T) {
	opsRaw, _ := json.Marshal(modelapi.Operations())
	capSpec := `{"surface":{"id":"baic-cap","protocol":"google-businessaicode","origin":"https://businessaicode.googleapis.com","api_version":"v1beta","project":"p","location":"global","models":["gemini-2.5-pro"],"operations":[{"id":"businessaicode.generateContent","method":"POST","path":"/{version}/projects/{project}/locations/{location}:generateContent","transport":"http","action":"invoke","source_url":"https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings"}],"business_ai_code":{"user_tier":"gcp-ge-standard-tier"}},"identity_ref":"wif","capacity_policy":{"cooldown_enabled":true}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/llm/operations":
			if p := r.URL.Query().Get("provider"); p != "" {
				w.WriteHeader(404)
				_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"unknown model provider"}`))
				return
			}
			_, _ = w.Write(opsRaw)
		case r.Method == "GET" && r.URL.Path == "/api/v1/llm/surfaces/baic-cap":
			_, _ = w.Write([]byte(`{"tenant_id":"t","kind":"model-surface","id":"baic-cap","revision":1,"spec":` + capSpec + `}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	var failures []string

	// 1. Shorthand operation "generate-content" must list valid Business AI Code operation IDs without a broken trailing-space hint,
	// and `aiplex llm providers google-businessaicode` must list businessaicode.* operations.
	f := filepath.Join(t.TempDir(), "shorthand.yaml")
	_ = os.WriteFile(f, []byte(`surface:
  id: baic-short
  protocol: google-businessaicode
  origin: https://businessaicode.googleapis.com
  api_version: v1beta
  project: p
  location: global
  models: [gemini-2.5-pro]
  operations: [generate-content]
  business_ai_code: {user_tier: gcp-ge-standard-tier}
identity_ref: wif
`), 0o600)
	_, err := runLLMX(t, server, "table", "llm", "surfaces", "apply", "-f", f)
	if err == nil {
		failures = append(failures, "expected unknown operation error for shorthand generate-content")
	} else {
		if strings.HasSuffix(err.Error(), "aiplex llm providers ") {
			failures = append(failures, "llmxExpandOperationIDs emitted broken trailing-space command hint: "+err.Error())
		}
		if !strings.Contains(err.Error(), modelapi.BusinessAICodeGenerateOperation) {
			failures = append(failures, "llmxExpandOperationIDs error missing valid Business AI Code operation IDs: "+err.Error())
		}
	}

	provOut, provErr := runLLMX(t, server, "table", "llm", "providers", "google-businessaicode")
	if provErr != nil {
		failures = append(failures, "`aiplex llm providers google-businessaicode` failed instead of listing Business AI Code operations: "+provErr.Error())
	} else if !strings.Contains(provOut, modelapi.BusinessAICodeGenerateOperation) {
		failures = append(failures, "`aiplex llm providers google-businessaicode` output missing businessaicode.generateContent:\n"+provOut)
	}

	// Native google-genai surface also lists DefaultOperations() IDs directly instead of trailing space.
	fGen := filepath.Join(t.TempDir(), "genai-short.yaml")
	_ = os.WriteFile(fGen, []byte(`surface:
  id: vtx-short
  protocol: google-genai
  origin: https://aiplatform.googleapis.com
  api_version: v1
  project: p
  location: global
  models: [gemini-2.5-pro]
  operations: [generate-content]
identity_ref: wif
`), 0o600)
	if _, gErr := runLLMX(t, server, "table", "llm", "surfaces", "apply", "-f", fGen); gErr == nil || strings.HasSuffix(gErr.Error(), "aiplex llm providers ") || !strings.Contains(gErr.Error(), "valid IDs:") {
		failures = append(failures, "google-genai operation error missing valid IDs or had trailing space: "+sprintErr(gErr))
	}

	// 2. `aiplex llm surfaces get <id>` must suggest `aiplex llm capacity <id>`, not `aiplex llm surfaces capacity <id>`.
	getOut, err := runLLMX(t, server, "table", "llm", "surfaces", "get", "baic-cap")
	if err != nil {
		t.Fatalf("surfaces get: %v", err)
	}
	if strings.Contains(getOut, "aiplex llm surfaces capacity ") || !strings.Contains(getOut, "aiplex llm capacity baic-cap") {
		failures = append(failures, "llmxRenderSurface printed wrong capacity command: "+getOut)
	}

	if len(failures) > 0 {
		t.Fatalf("CLI llm surfaces UX/catalog failures:\n- %s", strings.Join(failures, "\n- "))
	}
}

func sprintErr(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

func TestRepro_LLMSurfacesReadSpec_YAMLDateCoercionAndDroppedGetRevision(t *testing.T) {
	var failures []string

	// 1. Unquoted YYYY-MM-DD in YAML (`anthropic_version: 2023-06-01`) must stay "2023-06-01", not RFC3339 timestamp "2023-06-01T00:00:00Z".
	spec, err := llmxReadSpec(strings.NewReader(`surface:
  id: ant-prod
  protocol: anthropic-messages
  origin: https://api.anthropic.com
  models: [claude-sonnet-4-5]
  provider:
    id: anthropic
    anthropic_version: 2023-06-01
auth:
  type: api_key
  in: header
  name: x-api-key
  secret_ref: ant-key
`))
	if err != nil {
		t.Fatalf("llmxReadSpec: %v", err)
	}
	if spec.Surface.Provider == nil || spec.Surface.Provider.AnthropicVersion != "2023-06-01" {
		got := "<nil>"
		if spec.Surface.Provider != nil {
			got = spec.Surface.Provider.AnthropicVersion
		}
		failures = append(failures, "unquoted YAML date anthropic_version: 2023-06-01 coerced to "+got)
	}

	// 2. `get -o json` record wrapper carries `"revision": 2`; applying it when server is now at revision 5 must enforce If-Match: 2 and fail on conflict!
	var putIfMatch string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/llm/surfaces/agy":
			_, _ = w.Write([]byte(`{"tenant_id":"t","kind":"model-surface","id":"agy","revision":5,"spec":{"surface":{"id":"agy","protocol":"google-businessaicode","origin":"https://businessaicode.googleapis.com"}}}`))
		case r.Method == "PUT" && r.URL.Path == "/api/v1/llm/surfaces/agy":
			putIfMatch = r.Header.Get("If-Match")
			if putIfMatch != "5" {
				w.WriteHeader(409)
				_, _ = w.Write([]byte(`{"code":"REVISION_CONFLICT","message":"revision changed"}`))
				return
			}
			body, _ := io.ReadAll(r.Body)
			_, _ = w.Write([]byte(`{"tenant_id":"t","kind":"model-surface","id":"agy","revision":6,"spec":` + string(body) + `}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	staleRecordFile := filepath.Join(t.TempDir(), "stale-record.json")
	_ = os.WriteFile(staleRecordFile, []byte(`{"id":"agy","revision":2,"spec":{"surface":{"id":"agy","protocol":"google-businessaicode","origin":"https://businessaicode.googleapis.com","api_version":"v1beta","project":"p","location":"global","models":["gemini-2.5-pro"],"business_ai_code":{"user_tier":"gcp-ge-standard-tier"}},"identity_ref":"wif"}}`), 0o600)
	if _, err := runLLMX(t, server, "table", "llm", "surfaces", "apply", "-f", staleRecordFile); err == nil {
		failures = append(failures, "apply -f on stale `get -o json` wrapper (revision 2) silently fetched and overwrote server revision 5 (If-Match="+putIfMatch+") instead of checking revision 2")
	} else if putIfMatch != "2" {
		failures = append(failures, "expected If-Match=2 from wrapper revision, got "+putIfMatch)
	}

	if len(failures) > 0 {
		t.Fatalf("llmxReadSpec / llmxApply failures:\n- %s", strings.Join(failures, "\n- "))
	}
}

func TestLLMSurfacesReadSpec_DuplicateYAMLKeysRejectedMergeOverridesAllowed(t *testing.T) {
	duplicates := []struct {
		name string
		key  string
		yaml string
	}{
		{
			name: "duplicate identity_ref",
			key:  "identity_ref",
			yaml: `surface:
  id: baic-dup-id
  protocol: google-businessaicode
  origin: https://businessaicode.googleapis.com
  api_version: v1beta
  project: p
  location: global
  models: [gemini-2.5-pro]
  business_ai_code:
    user_tier: gcp-ge-standard-tier
identity_ref: wif-one
identity_ref: wif-two
`,
		},
		{
			name: "duplicate models",
			key:  "models",
			yaml: `surface:
  id: baic-dup-models
  protocol: google-businessaicode
  origin: https://businessaicode.googleapis.com
  api_version: v1beta
  project: p
  location: global
  models: [gemini-2.5-pro]
  models: [claude-sonnet-4-5]
  business_ai_code:
    user_tier: gcp-ge-standard-tier
identity_ref: wif
`,
		},
		{
			name: "duplicate user_tier",
			key:  "user_tier",
			yaml: `surface:
  id: baic-dup-tier
  protocol: google-businessaicode
  origin: https://businessaicode.googleapis.com
  api_version: v1beta
  project: p
  location: global
  models: [gemini-2.5-pro]
  business_ai_code:
    user_tier: gcp-ge-standard-tier
    user_tier: gcp-ge-plus-tier
identity_ref: wif
`,
		},
	}
	for _, tc := range duplicates {
		t.Run(tc.name, func(t *testing.T) {
			_, err := llmxReadSpec(strings.NewReader(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), `duplicate YAML mapping key "`+tc.key+`"`) {
				t.Fatalf("expected duplicate YAML mapping key %q error, got %v", tc.key, err)
			}
		})
	}

	// YAML !!merge (`<<:`) entries must still be overridable by explicit keys.
	mergedSpec, err := llmxReadSpec(strings.NewReader(`x-defaults: &defaults
  identity_ref: wif-default
  billing_project: proj-default
x-baic-defaults: &baic_defaults
  user_tier: gcp-ge-standard-tier
  client_user_agent: "antigravity/cli/1.5.4 (aidev_client; auth_method=gcp)"
x-surface-defaults: &surface_defaults
  protocol: google-businessaicode
  origin: https://businessaicode.googleapis.com
  api_version: v1beta
  project: p
  location: global
  models: [gemini-2.5-flash]

surface:
  <<: *surface_defaults
  id: baic-merged
  models: [gemini-2.5-pro]
  business_ai_code:
    <<: *baic_defaults
    user_tier: gcp-ge-plus-tier
<<: *defaults
identity_ref: wif-override
`))
	if err != nil {
		t.Fatalf("expected <<: merge override to succeed, got %v", err)
	}
	if mergedSpec.IdentityRef != "wif-override" || mergedSpec.BillingProject != "proj-default" {
		t.Fatalf("unexpected top-level merge result: %+v", mergedSpec)
	}
	if len(mergedSpec.Surface.Models) != 1 || mergedSpec.Surface.Models[0] != "gemini-2.5-pro" {
		t.Fatalf("unexpected surface.models merge override: %+v", mergedSpec.Surface.Models)
	}
	if mergedSpec.Surface.BusinessAICode == nil || mergedSpec.Surface.BusinessAICode.UserTier != "gcp-ge-plus-tier" || mergedSpec.Surface.BusinessAICode.ClientUserAgent == "" {
		t.Fatalf("unexpected business_ai_code merge override: %+v", mergedSpec.Surface.BusinessAICode)
	}
}

