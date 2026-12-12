package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const anvilMethod = `{"operationId":"payments.payments.get","effect":"read","mcpTool":"payments_get_payment","confirmationRequired":false,"humanApproval":false,"idempotencyKeyRequired":false}`

func TestAnvilRejectsAmbiguousOrGatedMetadata(t *testing.T) {
	for _, method := range []string{
		anvilMethod + "," + anvilMethod,
		anvilMethod + "," + strings.Replace(anvilMethod, "payments_get_payment", "different", 1),
		anvilMethod + "," + strings.Replace(anvilMethod, "payments.payments.get", "other", 1),
		strings.Replace(anvilMethod, `"effect"`, `"effect":"mutation","effect"`, 1),
		strings.Replace(anvilMethod, "read", "mutation", 1),
		strings.Replace(anvilMethod, "read", "unknown", 1),
		strings.Replace(anvilMethod, "confirmationRequired", "other", 1),
		strings.Replace(anvilMethod, "false", "null", 1),
		strings.Replace(anvilMethod, `"humanApproval":false`, `"humanApproval":true`, 1),
		strings.Replace(anvilMethod, `"idempotencyKeyRequired":false`, `"idempotencyKeyRequired":true`, 1),
		strings.Replace(anvilMethod, "payments_get_payment", "*", 1),
	} {
		if _, err := anvilReads([]byte(`{"schemaVersion":1,"methods":[` + method + `]}`)); err == nil {
			t.Errorf("unexpected eligible operation for %s", method)
		}
	}
}

func TestAnvilPreviewIsOfflineAndApplyCreatesOnly(t *testing.T) {
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.URL.Path != "/api/v1/mcp/connections/payments" || r.Header.Get("If-Match") != "0" {
			t.Errorf("unexpected request %s %s %s", r.Method, r.URL, r.Header.Get("If-Match"))
		}
		writes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"revision":1,"id":"payments"}`))
	}))
	defer server.Close()
	t.Setenv("AIPLEX_URL", server.URL)
	file := filepath.Join(t.TempDir(), "manifest.json")
	payload := `{"schemaVersion":1,"service":{"baseUrl":"https://never.invalid"},"auth":{"secret":"never-echo"},"methods":[` + anvilMethod + `,{"operationId":"refund","mcpTool":"refund","effect":"mutation"}]}`
	if err := os.WriteFile(file, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		out, detail, err := runCLI(t, append([]string{"mcp", "anvil", "payments", "--manifest", file, "-o", "json"}, args...)...)
		if strings.Contains(out+detail, "never-") || strings.Contains(out+detail, "never.invalid") {
			t.Fatal("untrusted fields echoed")
		}
		return out, err
	}
	if out, err := run(); err != nil || !strings.Contains(out, "payments_get_payment") || strings.Contains(out, "refund") {
		t.Fatal(out, err)
	}
	args := []string{"--tools", "payments_get_payment", "--endpoint", "https://anvil.example.com/mcp"}
	out, err := run(args...)
	var spec aiplex.ToolConnection
	if err != nil || json.Unmarshal([]byte(out), &spec) != nil || spec.Auth != nil || spec.Execution == nil || spec.Execution.IdentityRef != "anvil" || spec.Execution.Mode != "isolated-session" || spec.Tools == nil || !spec.Tools.ReadOnly {
		t.Fatal(out, err)
	}
	for _, bad := range [][]string{
		{"--apply"}, {"--tools", "refund", "--endpoint", args[3]}, {"--tools", "*", "--endpoint", args[3]},
		{"--tools", args[1], "--endpoint", "https://never-echo@upstream.example/mcp"},
		{"--tools", args[1], "--endpoint", "https://upstream.example/mcp?token=never-echo"},
		{"--tools", args[1], "--endpoint", "http://upstream.example/mcp"},
		{"--secret-ref", "s", "--identity-ref", "i"}, {"--check", "team"},
	} {
		if _, err := run(bad...); err == nil {
			t.Errorf("accepted invalid args %v", bad)
		}
	}
	if writes.Load() != 0 {
		t.Fatal("preview contacted API")
	}
	if _, err := run(append(args, "--apply")...); err != nil || writes.Load() != 1 {
		t.Fatal("create", err, writes.Load())
	}
}

func TestAnvilReportsInterruptedPreview(t *testing.T) {
	previous := output
	output = "table"
	t.Cleanup(func() { output = previous })
	file := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(file, []byte(`{"schemaVersion":1,"methods":[`+anvilMethod+`]}`), 0600); err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	_ = reader.Close()
	defer func() { _ = writer.Close() }()
	cmd := mcpAnvilCmd()
	cmd.SetOut(writer)
	for _, names := range [][]string{nil, {"payments_get_payment"}} {
		err := runAnvil(cmd, "payments", anvilFlags{manifest: file, tools: names, identity: "anvil", endpoint: "https://anvil.example.com/mcp"})
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("tools %v: expected output failure, got %v", names, err)
		}
	}
}

func TestAnvilReservedNamespace(t *testing.T) {
	_, detail, err := runCLI(t, "mcp", "anvil", "aiplex_memory", "--check", "finance", "--tools", "get")
	if err == nil || !strings.Contains(detail, "reserved") {
		t.Fatal(detail)
	}
}

func TestAnvilValidatesAPIURLBeforeNetwork(t *testing.T) {
	for _, raw := range []string{"http://api.example", "https://never-echo@api.example"} {
		t.Setenv("AIPLEX_URL", raw)
		for _, args := range [][]string{{"--apply"}, {"--check", "finance", "--tools", "lookup"}} {
			_, detail, err := runCLI(t, append([]string{"mcp", "anvil", "payments"}, args...)...)
			if err == nil || !strings.Contains(detail, "AIPlex context") || strings.Contains(detail, "never-echo") {
				t.Fatal(detail)
			}
		}
	}
}
