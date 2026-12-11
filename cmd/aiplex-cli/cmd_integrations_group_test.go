package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestMDMExportWithGroupProjection(t *testing.T) {
	var (
		mu          sync.Mutex
		projectBody string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/iam/whoami":
			_, _ = w.Write([]byte(`{"identity":{"provider":"` + gpOperatorIssuer + `","pool_id":"` + gpOperatorPool + `","subject":"op"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/policies/project":
			buf := new(strings.Builder)
			var raw [4096]byte
			n, _ := r.Body.Read(raw[:])
			buf.Write(raw[:n])
			mu.Lock()
			projectBody = buf.String()
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"group": map[string]string{"source": "idp:pool", "id": "interns"},
				"allowed": []map[string]any{
					{"model": map[string]any{"id": "gemini-2.5-flash", "alias": "gemini-2.5-flash"}, "allowed": true},
				},
				"denied": []map[string]any{
					{"model": map[string]any{"id": "gemini-2.5-pro", "alias": "gemini-2.5-pro"}, "allowed": false},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found"}`))
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_URL", srv.URL)
	t.Setenv("AIPLEX_TOKEN", "test-token")

	out, errText, code := gpRun(t,
		"mdm", "export",
		"--target", "files", "--os", "macos",
		"--access-point", "ide",
		"--clients", "antigravity,branchyard",
		"--group", "interns",
		"-o", "json",
	)
	if code != exitOK {
		t.Fatalf("mdm export --group failed: code=%d err=%s out=%s", code, errText, out)
	}
	if !strings.Contains(out, "gemini-2.5-flash") || strings.Contains(out, "gemini-2.5-pro") {
		t.Fatalf("unexpected mdm export output:\n%s", out)
	}
	mu.Lock()
	pb := projectBody
	mu.Unlock()
	if !strings.Contains(pb, `"interns"`) {
		t.Fatalf("expected /api/v1/policies/project call with group interns, got %s", pb)
	}

	// Denied explicit --default-model must fail cleanly before rendering.
	_, errText, code = gpRun(t,
		"mdm", "export",
		"--target", "files", "--os", "macos",
		"--access-point", "ide",
		"--clients", "antigravity",
		"--group", "interns",
		"--default-model", "gemini-2.5-pro",
	)
	if code == exitOK || !strings.Contains(errText, "denied") {
		t.Fatalf("expected error for denied --default-model, got code=%d err=%s", code, errText)
	}

	// Dynamic mode omits models.list while allowing permitted pinned fast-tier model.
	dynOut, errText, code := gpRun(t,
		"mdm", "export",
		"--target", "files", "--os", "macos",
		"--access-point", "ide",
		"--clients", "antigravity",
		"--group", "interns",
		"--model-discovery", "dynamic",
		"--pinned-client-model", "gemini-2.5-flash",
		"-o", "json",
	)
	if code != exitOK {
		t.Fatalf("mdm export dynamic failed: code=%d err=%s", code, errText)
	}
	var bundle struct {
		Artifacts []struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal([]byte(dynOut), &bundle); err != nil {
		t.Fatal(err)
	}
	for _, a := range bundle.Artifacts {
		if a.Path == "managed/antigravity-admin-settings.json" && strings.Contains(a.Content, `"list"`) {
			t.Fatalf("dynamic CLI export must suppress models.list, got:\n%s", a.Content)
		}
	}

	// Denied --pinned-client-model must fail closed in CLI just like RenderMDM.
	_, errText, code = gpRun(t,
		"mdm", "export",
		"--target", "files", "--os", "macos",
		"--access-point", "ide",
		"--clients", "antigravity",
		"--group", "interns",
		"--model-discovery", "dynamic",
		"--pinned-client-model", "gemini-2.5-pro",
	)
	if code == exitOK || !strings.Contains(errText, "denied") {
		t.Fatalf("expected error for denied --pinned-client-model, got code=%d err=%s", code, errText)
	}
}
