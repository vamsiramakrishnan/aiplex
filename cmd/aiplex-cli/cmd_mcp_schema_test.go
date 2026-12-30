package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// schemaStub answers every request with body and records what it was asked.
func schemaStub(t *testing.T, body string) *[]string {
	t.Helper()
	seen := &[]string{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		*seen = append(*seen, r.Method+" "+r.URL.Path+" "+string(raw))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_URL", ts.URL)
	t.Setenv("AIPLEX_TOKEN", "")
	old := output
	output = "table"
	t.Cleanup(func() { output = old })
	return seen
}

func TestMCPConnectionsSchemaPrintsFullDigestsAndAll(t *testing.T) {
	digest := "sha256:" + strings.Repeat("b", 64)
	schemaStub(t, `{"tools":{"ec\u001bho":{"kind":"unpinned","expected_digest":"","actual_digest":"`+digest+`"}},"all":true}`)
	t.Setenv("COLUMNS", "40")
	out, errText, err := runCLI(t, "mcp", "connections", "schema", "files")
	if err != nil {
		t.Fatal(err, errText)
	}
	for _, want := range []string{"All: every tool", "ec?ho", "unpinned", "Expected: -", digest} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("control character printed: %q", out)
	}
}

func TestMCPConnectionsAcceptSchema(t *testing.T) {
	seen := schemaStub(t, `{"tools":{},"all":false}`)

	if _, errText, err := runCLI(t, "mcp", "connections", "accept-schema", "files", "echo", "--yes"); err == nil || !strings.Contains(errText, "digest") {
		t.Fatalf("without --digest: %v %s", err, errText)
	}
	if _, _, err := runCLI(t, "mcp", "connections", "accept-schema", "files", "echo", "--digest", "sha256:bb"); err == nil {
		t.Fatal("without --yes and without a terminal: no error")
	}
	if len(*seen) != 0 {
		t.Fatalf("requests before confirmation: %v", *seen)
	}

	out, errText, err := runCLI(t, "mcp", "connections", "accept-schema", "files", "echo", "--digest", "sha256:bb", "--yes")
	if err != nil {
		t.Fatal(err, errText)
	}
	want := `POST /api/v1/mcp/connections/files/schema-quarantine/accept {"tool":"echo","digest":"sha256:bb"}`
	if len(*seen) != 1 || (*seen)[0] != want {
		t.Fatalf("requests %v", *seen)
	}
	if !strings.Contains(out, "No quarantined tools") {
		t.Fatalf("output %q", out)
	}
}
