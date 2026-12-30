package aiplex

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestToolSchemaQuarantineRequests(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.EscapedPath()+" "+string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tools":{"echo":{"kind":"modified","expected_digest":"sha256:aa","actual_digest":"sha256:bb","observed_at":"2026-01-02T03:04:05Z"}},"all":true}`))
	}))
	defer srv.Close()
	client := NewClient(srv.URL)

	got, err := client.GetToolSchemaQuarantine(context.Background(), "files")
	if err != nil {
		t.Fatal(err)
	}
	entry := got.Tools["echo"]
	if !got.All || entry.Kind != "modified" || entry.ExpectedDigest != "sha256:aa" || entry.ActualDigest != "sha256:bb" || entry.ObservedAt.IsZero() {
		t.Fatalf("decoded %+v", got)
	}
	if _, err := client.AcceptToolSchema(context.Background(), "files", "echo", "sha256:bb"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /api/v1/mcp/connections/files/schema-quarantine ",
		`POST /api/v1/mcp/connections/files/schema-quarantine/accept {"tool":"echo","digest":"sha256:bb"}`,
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s", strings.Join(seen, "\n"))
	}
}

func TestToolSchemaQuarantineInvalidInputMakesNoRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	}))
	defer srv.Close()
	client := NewClient(srv.URL)
	for _, id := range []string{"", " files", ".."} {
		if _, err := client.GetToolSchemaQuarantine(context.Background(), id); err == nil {
			t.Errorf("get %q: no error", id)
		}
		if _, err := client.AcceptToolSchema(context.Background(), id, "echo", "sha256:bb"); err == nil {
			t.Errorf("accept %q: no error", id)
		}
	}
	if _, err := client.AcceptToolSchema(context.Background(), "files", "", "sha256:bb"); err == nil {
		t.Error("empty tool: no error")
	}
	if _, err := client.AcceptToolSchema(context.Background(), "files", "echo", ""); err == nil {
		t.Error("empty digest: no error")
	}
}
