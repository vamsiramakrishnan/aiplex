package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
)

type mockPolicyServer struct {
	mu       sync.Mutex
	policies map[string]struct {
		rev  uint64
		spec json.RawMessage
	}
	calls []gpCall
}

func startMockPolicyServer(t *testing.T) *mockPolicyServer {
	t.Helper()
	st := &mockPolicyServer{
		policies: map[string]struct {
			rev  uint64
			spec json.RawMessage
		}{},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/modules" {
			_, _ = w.Write([]byte(`[{"name":"llmplex","contract_version":"v1"}]`))
			return
		}
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		st.mu.Lock()
		st.calls = append(st.calls, gpCall{method: r.Method, path: r.URL.Path, body: body.String()})
		st.mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/iam/whoami":
			_, _ = w.Write([]byte(`{"identity":{"provider":"` + gpOperatorIssuer + `","pool_id":"` + gpOperatorPool + `","subject":"op"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/identity/user-providers/okta":
			_, _ = w.Write([]byte(`{"id":"okta","preset":"okta","inputs":{},"disabled":false,"issuer":"` + gpOktaIssuer + `","jwks_url":"https://example.okta.com/oauth2/default/v1/keys","audience":"api://aiplex","subject_claim":"sub","groups_from":"claim","group_claim":"groups","revision":2,"principal_pool":"` + gpOktaPool + `"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/policies/":
			st.mu.Lock()
			var list []map[string]any
			for id, rec := range st.policies {
				list = append(list, map[string]any{"id": id, "revision": rec.rev, "spec": rec.spec})
			}
			st.mu.Unlock()
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/policies/explain":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"allowed":   false,
				"decision":  "deny",
				"class":     "explicit_deny",
				"reason":    "deny_rule_matched",
				"policy_id": "interns-no-opus",
				"rule_id":   "deny-claude-opus",
				"message":   "opus blocked",
				"evaluated": 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/policies/project":
			var req struct {
				Group struct {
					Source string `json:"source"`
					ID     string `json:"id"`
				} `json:"group"`
			}
			_ = json.Unmarshal(body.Bytes(), &req)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"group": req.Group,
				"allowed": []map[string]any{
					{"model": map[string]any{"id": "claude-sonnet-4-5", "alias": "claude-sonnet-4-5"}, "allowed": true},
				},
				"denied": []map[string]any{
					{"model": map[string]any{"id": "claude-opus-4-6", "alias": "claude-opus-4-6"}, "allowed": false, "policy_id": "interns-no-opus", "rule_id": "deny-claude-opus", "reason": "deny_rule_matched"},
				},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/policies/") && strings.HasSuffix(r.URL.Path, "/test"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/policies/"), "/test")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"allowed":   false,
				"decision":  "deny",
				"class":     "explicit_deny",
				"reason":    "deny_rule_matched",
				"policy_id": id,
				"rule_id":   "deny-claude-opus",
				"message":   "opus blocked",
			})
		case strings.HasPrefix(r.URL.Path, "/api/v1/policies/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/policies/")
			st.mu.Lock()
			defer st.mu.Unlock()
			switch r.Method {
			case http.MethodGet:
				rec, ok := st.policies[id]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found"}`))
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "revision": rec.rev, "spec": rec.spec})
			case http.MethodPut:
				rec := st.policies[id]
				rec.rev++
				rec.spec = json.RawMessage(bytes.Clone(body.Bytes()))
				st.policies[id] = rec
				_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "revision": rec.rev, "spec": rec.spec})
			case http.MethodDelete:
				if _, ok := st.policies[id]; !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				delete(st.policies, id)
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_URL", srv.URL)
	t.Setenv("AIPLEX_TOKEN", "test-token")
	return st
}

func runPoliciesCLI(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var errOut string
	var exitCode int
	stdOut, _ := captureStdout(t, func() error {
		_, errOut, exitCode = gpRun(t, args...)
		return nil
	})
	return stdOut, errOut, exitCode
}

func TestPoliciesCLI_CRUDDenyAllowExplainProjectTest(t *testing.T) {
	st := startMockPolicyServer(t)

	// 1. deny-model with --group and --group-provider okta
	out, errText, code := runPoliciesCLI(t,
		"policies", "deny-model", "interns-no-opus",
		"--group", "interns", "--group-provider", "okta",
		"--model", "claude-opus-*", "--label", "tier=frontier",
	)
	if code != exitOK {
		t.Fatalf("deny-model failed: code=%d err=%s out=%s", code, errText, out)
	}
	wantSrc := auth.MembershipSource(gpOktaIssuer, gpOktaPool)
	if !strings.Contains(out, "Created access policy interns-no-opus") || !strings.Contains(out, "user identity provider okta") {
		t.Fatalf("unexpected deny-model output:\n%s", out)
	}
	st.mu.Lock()
	callsCopy := append([]gpCall(nil), st.calls...)
	st.mu.Unlock()
	lastPut := gpLast(t, callsCopy, http.MethodPut, "/api/v1/policies/interns-no-opus")
	var putBody map[string]any
	if err := json.Unmarshal([]byte(lastPut.body), &putBody); err != nil {
		t.Fatal(err)
	}
	rules := putBody["rules"].([]any)
	r0 := rules[0].(map[string]any)
	groups := r0["subjects"].(map[string]any)["groups"].([]any)
	g0 := groups[0].(map[string]any)
	if g0["source"] != wantSrc || g0["id"] != "interns" {
		t.Fatalf("expected okta source %q id interns, got %+v", wantSrc, g0)
	}
	if _, hasLabels := r0["targets"].(map[string]any)["model_labels"]; !hasLabels {
		t.Fatalf("expected model_labels in PUT body, got %s", lastPut.body)
	}

	// 2. allow-model creates default_effect=deny allowlist policy cleanly
	out, errText, code = runPoliciesCLI(t,
		"policies", "allow-model", "eng-frontier",
		"--group", "eng", "--model", "claude-opus-4-6", "-o", "json",
	)
	if code != exitOK {
		t.Fatalf("allow-model failed: code=%d err=%s", code, errText)
	}
	var savedRec map[string]any
	if err := json.Unmarshal([]byte(out), &savedRec); err != nil {
		t.Fatalf("-o json invalid: %v\n%s", err, out)
	}
	st.mu.Lock()
	callsCopy = append([]gpCall(nil), st.calls...)
	st.mu.Unlock()
	allowPut := gpLast(t, callsCopy, http.MethodPut, "/api/v1/policies/eng-frontier")
	var allowBody map[string]any
	_ = json.Unmarshal([]byte(allowPut.body), &allowBody)
	if allowBody["default_effect"] != "deny" {
		t.Fatalf("allow-model should set default_effect=deny, got %s", allowPut.body)
	}

	// 3. apply from YAML file
	specFile := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(specFile, []byte("scope:\n  kind: tenant\nplanes: [model]\nmode: enforce\nrules:\n  - id: r1\n    planes: [model]\n    effect: deny\n    subjects:\n      any: true\n    targets:\n      models: [gpt-4o]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errText, code = runPoliciesCLI(t, "policies", "apply", "applied-pol", "-f", specFile)
	if code != exitOK || !strings.Contains(out, "Created access policy applied-pol") {
		t.Fatalf("apply failed: code=%d err=%s out=%s", code, errText, out)
	}

	// 4. list, get, explain, project (summary, claude-gateway, antigravity), test, delete
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"policies", "list"}, "interns-no-opus"},
		{[]string{"policies", "get", "interns-no-opus"}, "Access policy interns-no-opus"},
		{[]string{"policies", "explain", "--model", "claude-opus-4-6", "--group", "interns"}, "Decision: deny"},
		{[]string{"policies", "project", "--access-point", "ide", "--group", "interns"}, "claude-sonnet-4-5"},
		{[]string{"policies", "project", "--access-point", "ide", "--group", "interns", "--format", "claude-gateway"}, "claude-sonnet-4-5"},
		{[]string{"policies", "project", "--access-point", "ide", "--group", "interns", "--format", "antigravity"}, "default=claude-sonnet-4-5"},
		{[]string{"policies", "test", "interns-no-opus", "--model", "claude-opus-4-6", "--group", "interns"}, "Decision: deny"},
		{[]string{"policies", "delete", "interns-no-opus", "--yes"}, "Deleted access policy interns-no-opus"},
	} {
		o, e, c := runPoliciesCLI(t, tc.args...)
		if c != exitOK || !strings.Contains(o, tc.want) {
			t.Fatalf("%v: code=%d err=%s want=%q out:\n%s", tc.args, c, e, tc.want, o)
		}
	}

	// 5. --group-provider without --group must fail before HTTP call
	st.mu.Lock()
	before := len(st.calls)
	st.mu.Unlock()
	if _, e, c := runPoliciesCLI(t, "policies", "deny-model", "x", "--any", "--model", "gpt-4o", "--group-provider", "okta"); c != exitUsage || !strings.Contains(e, "--group-provider applies to") {
		t.Fatalf("expected deny-model usage error, got code=%d err=%s", c, e)
	}
	if _, e, c := runPoliciesCLI(t, "policies", "project", "--access-point", "ide", "--group-provider", "okta"); c != exitUsage || !strings.Contains(e, "--group-provider applies to") {
		t.Fatalf("expected project usage error, got code=%d err=%s", c, e)
	}
	st.mu.Lock()
	after := len(st.calls)
	st.mu.Unlock()
	if after != before {
		t.Fatalf("expected no HTTP calls on invalid flags (%d -> %d)", before, after)
	}
}

func TestPoliciesCLI_ExplainAndTestMemoryPlaneFlags(t *testing.T) {
	st := startMockPolicyServer(t)

	out, errText, code := runPoliciesCLI(t,
		"policies", "explain",
		"--plane", "memory",
		"--memory-namespace", "ns-secrets",
		"--memory-key", "api_key",
		"--memory-action", "memory.put",
		"--principal", "alice",
		"--access-point", "ide",
	)
	if code != exitOK {
		t.Fatalf("policies explain --plane memory failed: code=%d err=%s out=%s", code, errText, out)
	}

	out, errText, code = runPoliciesCLI(t,
		"policies", "test", "mem-pol",
		"--plane", "memory",
		"--memory-namespace", "ns-secrets",
		"--memory-key", "api_key",
		"--memory-action", "memory.get",
		"--principal", "alice",
	)
	if code != exitOK {
		t.Fatalf("policies test --plane memory failed: code=%d err=%s out=%s", code, errText, out)
	}

	st.mu.Lock()
	callsCopy := append([]gpCall(nil), st.calls...)
	st.mu.Unlock()

	explainCall := gpLast(t, callsCopy, http.MethodPost, "/api/v1/policies/explain")
	var explainReq struct {
		Input struct {
			Plane  string `json:"plane"`
			Memory struct {
				Namespace string `json:"namespace"`
				Key       string `json:"key"`
				Operation string `json:"operation"`
			} `json:"memory"`
		} `json:"input"`
	}
	if err := json.Unmarshal([]byte(explainReqJSON(explainCall.body)), &explainReq); err != nil {
		t.Fatal(err)
	}
	if explainReq.Input.Plane != "memory" ||
		explainReq.Input.Memory.Namespace != "ns-secrets" ||
		explainReq.Input.Memory.Key != "api_key" ||
		explainReq.Input.Memory.Operation != "memory.put" {
		t.Fatalf("unexpected explain memory payload: %+v (%s)", explainReq, explainCall.body)
	}

	testCall := gpLast(t, callsCopy, http.MethodPost, "/api/v1/policies/mem-pol/test")
	var testReq struct {
		Input struct {
			Plane  string `json:"plane"`
			Memory struct {
				Namespace string `json:"namespace"`
				Key       string `json:"key"`
				Operation string `json:"operation"`
			} `json:"memory"`
		} `json:"input"`
	}
	if err := json.Unmarshal([]byte(explainReqJSON(testCall.body)), &testReq); err != nil {
		t.Fatal(err)
	}
	if testReq.Input.Plane != "memory" ||
		testReq.Input.Memory.Namespace != "ns-secrets" ||
		testReq.Input.Memory.Key != "api_key" ||
		testReq.Input.Memory.Operation != "memory.get" {
		t.Fatalf("unexpected test memory payload: %+v (%s)", testReq, testCall.body)
	}
}

func explainReqJSON(s string) string {
	return s
}
