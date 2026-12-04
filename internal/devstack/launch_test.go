package devstack

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLaunchResolvesRelativeBinaryBeforeChangingDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX launcher fixture")
	}
	callerDir := t.TempDir()
	childDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(callerDir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(callerDir, "bin", "mock-api")
	if err := os.WriteFile(path, []byte("#!/bin/sh\npwd\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(callerDir)
	var out bytes.Buffer
	s := &Stack{opts: Options{APIBinary: filepath.Join("bin", "mock-api"), Log: &out}, Dir: childDir, env: os.Environ()}
	if err := s.launch(); err != nil {
		t.Fatalf("relative API executable must resolve from caller directory: %v", err)
	}
	t.Cleanup(s.StopAPI)
	select {
	case <-s.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("launcher fixture did not exit")
	}
	if err := s.ExitErr(); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != childDir {
		t.Fatalf("child working directory = %q, want %q", got, childDir)
	}
}

func TestDevEnvironmentDoesNotInheritProductionSQLStorage(t *testing.T) {
	ambient := []string{
		"AIPLEX_STORAGE_BACKEND=postgres",
		"AIPLEX_DATABASE_URL=postgres://production.invalid/aiplex",
		"AIPLEX_SQLITE_PATH=/production/aiplex.db",
		"PATH=/usr/bin",
	}
	got := filterEnv(ambient)
	for _, item := range ambient[:3] {
		if slices.Contains(got, item) {
			t.Errorf("development API inherited production storage setting %s", strings.SplitN(item, "=", 2)[0])
		}
	}
	if !slices.Contains(got, "PATH=/usr/bin") {
		t.Fatal("unrelated environment was discarded")
	}
	// Explicit --persist options are applied after isolation and must still work.
	want := []string{"AIPLEX_STORAGE_BACKEND=sqlite", "AIPLEX_SQLITE_PATH=/local/aiplex.db"}
	got = mergeEnv(got, want)
	for _, item := range want {
		if !slices.Contains(got, item) {
			t.Errorf("explicit development storage option lost: %s", item)
		}
	}
}

func TestDevEnvironmentDoesNotInheritAmbientTape(t *testing.T) {
	ambient := []string{"TAPE_URL=tape://prod.invalid:7878", "AIPLEX_RETENTION_ENABLED=true", "PATH=/usr/bin"}
	got := filterEnv(ambient)
	for _, item := range ambient[:2] {
		if slices.Contains(got, item) {
			t.Errorf("development API inherited %s", strings.SplitN(item, "=", 2)[0])
		}
	}
	if !slices.Contains(got, "PATH=/usr/bin") {
		t.Fatal("unrelated environment was discarded")
	}
	got = mergeEnv(got, []string{"TAPE_URL=tape://127.0.0.1:1"})
	if !slices.Contains(got, "TAPE_URL=tape://127.0.0.1:1") {
		t.Fatal("explicit harness TAPE_URL lost")
	}
}
