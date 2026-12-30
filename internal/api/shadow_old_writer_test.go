//go:build e2e && shadowcompat

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
)

// A read-modify-write through the released Go SDK must not silently promote
// shadow inspection into enforcement. This needs the actual old SDK binary:
// substituting today's Policy type would preserve Mode and hide the bug.
func TestShadowOldWriterCannotPromotePolicy(t *testing.T) {
	binary := os.Getenv("AIPLEX_SHADOW_OLD_GO")
	if binary == "" {
		t.Skip("set AIPLEX_SHADOW_OLD_GO to the runner's v2.3.3 binary")
	}
	f := newAPFixture(t)
	putHookPolicy(t, f.store, `{"id":"compat-shadow","mode":"shadow","scope":{"kind":"tenant"},"hooks":[{"id":"deny","type":"redact","phases":["request"],"redact":{"rules":[{"id":"email","builtin":"email","action":"deny"}]}}]}`)
	before, err := f.store.Get(context.Background(), "tenant", hooks.Kind, "compat-shadow")
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Get("/api/v1/hooks/policies/{id}", f.h.Resources(HookPolicyKind))
	router.Put("/api/v1/hooks/policies/{id}", f.h.Resources(HookPolicyKind))
	server := httptest.NewServer(router)
	defer server.Close()
	config := filepath.Join(t.TempDir(), "config.json")
	raw, _ := json.Marshal(map[string]string{"url": server.URL})
	if err := os.WriteFile(config, raw, 0600); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(binary, config, "--rewrite-shadow").CombinedOutput()
	if err != nil {
		t.Fatalf("old SDK: %v %s", err, output)
	}
	after, err := f.store.Get(context.Background(), "tenant", hooks.Kind, "compat-shadow")
	if err != nil {
		t.Fatal(err)
	}
	policy, err := hooks.DecodePolicy(after.ID, after.Spec)
	if err != nil {
		t.Fatal(err)
	}
	if policy.Mode != hooks.ModeShadow || after.Revision != before.Revision {
		t.Fatalf("released Go SDK silently promoted shadow to enforcement: mode=%q revision=%d->%d; %s", policy.Mode, before.Revision, after.Revision, output)
	}
	if !bytes.Contains(output, []byte("INVALID_SPEC (400)")) || !bytes.Contains(output, []byte("requires explicit mode")) {
		t.Fatalf("expected an explicit mode error from the server, got %s", output)
	}
	w := f.do("POST", "/ap/ide/v1/chat/completions", `{"model":"chat-model","messages":[{"role":"user","content":"alice@example.com"}]}`)
	if w.Code != 200 {
		t.Fatalf("shadow became enforced: %d %s", w.Code, w.Body)
	}
	t.Logf("%s", output)
}
