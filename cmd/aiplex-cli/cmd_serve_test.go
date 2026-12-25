package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveDevAPICommandDefaultsToSelfServe(t *testing.T) {
	t.Setenv("AIPLEX_API_BIN", "")
	bin, args, err := resolveDevAPICommand("")
	if err != nil {
		t.Fatalf("resolveDevAPICommand: %v", err)
	}
	if bin == "" {
		t.Fatal("expected non-empty executable path")
	}
	if len(args) != 1 || args[0] != "serve" {
		t.Fatalf("expected args [serve], got %v", args)
	}
}

func TestResolveDevAPICommandRespectsOverrides(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "custom-api")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}

	t.Setenv("AIPLEX_API_BIN", fake)
	bin, args, err := resolveDevAPICommand("")
	if err != nil {
		t.Fatalf("env override: %v", err)
	}
	if bin != fake || len(args) != 0 {
		t.Fatalf("env override got (%q, %v), want (%q, nil)", bin, args, fake)
	}

	other := filepath.Join(dir, "flag-api")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write flag binary: %v", err)
	}
	bin, args, err = resolveDevAPICommand(other)
	if err != nil {
		t.Fatalf("flag override: %v", err)
	}
	if bin != other || len(args) != 0 {
		t.Fatalf("flag override got (%q, %v), want (%q, nil)", bin, args, other)
	}
}

func TestServeCommandRegisteredAndVersionReportsBuiltIn(t *testing.T) {
	t.Setenv("AIPLEX_API_BIN", "")
	root := newTestRootCmd(t)
	cmd, _, err := root.Find([]string{"serve"})
	if err != nil || cmd == nil || cmd.Name() != "serve" {
		t.Fatalf("expected 'serve' command to be registered, got cmd=%v err=%v", cmd, err)
	}
	if cmd.GroupID != "operate" {
		t.Fatalf("expected serve GroupID=operate, got %q", cmd.GroupID)
	}

	var buf bytes.Buffer
	root = newTestRootCmd(t)
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs([]string{"version", "-o", "json"})
	if err := root.Execute(); err != nil {
		t.Fatalf("version -o json: %v (output=%s)", err, buf.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(buf.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal version JSON %q: %v", buf.String(), err)
	}
	if embedded, _ := payload["api_embedded"].(bool); !embedded {
		t.Fatalf("expected api_embedded=true, got %v", payload["api_embedded"])
	}
	if apiBin, _ := payload["api_binary"].(string); !strings.EqualFold(apiBin, "built-in") {
		t.Fatalf("expected api_binary=built-in, got %q", apiBin)
	}
}
