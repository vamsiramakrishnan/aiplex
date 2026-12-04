//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

// A full stop/start allocates new mock ports while the SQL database survives.
// Editing a seeded resource must not turn --persist into a factory reset.
func TestPersistentRestartPreservesSeededResourceEdits(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "aiplex.db")
	persistent := func(o *devstack.Options) {
		o.Env = append(o.Env, "AIPLEX_STORAGE_BACKEND=sqlite", "AIPLEX_SQLITE_PATH="+dbPath)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	first := start(t, persistent)
	if _, err := first.stack.Seed(ctx, devstack.SeedOptions{Upsert: true}); err != nil {
		t.Fatal(err)
	}
	type record struct {
		Revision uint64         `json:"revision"`
		Spec     map[string]any `json:"spec"`
	}
	read := func(e *env, path string) record {
		t.Helper()
		var out record
		if err := e.api.Do(ctx, "GET", path, nil, nil, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	write := func(e *env, path string, r record) {
		t.Helper()
		if err := e.api.Do(ctx, "PUT", path, map[string]string{"If-Match": fmt.Sprint(r.Revision)}, r.Spec, nil); err != nil {
			t.Fatal(err)
		}
	}
	apPath := "/api/v1/access-points/local"
	ap := read(first, apPath)
	ap.Spec["display_name"] = "My restricted development endpoint"
	ap.Spec["caller_kinds"] = []string{"user"}
	write(first, apPath, ap)
	ap = read(first, apPath)

	surfacePath := "/api/v1/llm/surfaces/local-models"
	surface := read(first, surfacePath)
	model := surface.Spec["surface"].(map[string]any)
	model["models"] = []string{"mock-gpt", "operator-added-model"}
	model["limits"] = map[string]any{"max_body_bytes": 1048576}
	write(first, surfacePath, surface)

	toolPath := "/api/v1/mcp/connections/local-tools"
	tool := read(first, toolPath)
	tool.Spec["execution"].(map[string]any)["allowed_tools"] = []string{"echo"}
	write(first, toolPath, tool)

	pricePath := "/api/v1/usage/prices/mock-gpt"
	price := read(first, pricePath)
	price.Spec["meters"].(map[string]any)["output_tokens"].(map[string]any)["numerator"] = 777
	write(first, pricePath, price)
	price = read(first, pricePath)

	custom := read(first, apPath)
	custom.Spec["id"] = "operator-owned"
	custom.Revision = 0
	write(first, "/api/v1/access-points/operator-owned", custom)
	custom = read(first, "/api/v1/access-points/operator-owned")

	first.stack.Stop()
	second := start(t, persistent)
	if _, err := second.stack.Seed(ctx, devstack.SeedOptions{Upsert: true}); err != nil {
		t.Fatal(err)
	}
	if got := read(second, apPath); !reflect.DeepEqual(got, ap) {
		t.Fatalf("access point restrictions or revision reset: got %#v want %#v", got, ap)
	}
	if got := read(second, pricePath); !reflect.DeepEqual(got, price) {
		t.Fatalf("custom price or revision reset: got %#v want %#v", got, price)
	}
	if got := read(second, "/api/v1/access-points/operator-owned"); !reflect.DeepEqual(got, custom) {
		t.Fatalf("custom resource changed: got %#v want %#v", got, custom)
	}
	surface = read(second, surfacePath)
	model = surface.Spec["surface"].(map[string]any)
	if model["origin"] != second.stack.ModelsURL || !reflect.DeepEqual(model["models"], []any{"mock-gpt", "operator-added-model"}) || model["limits"].(map[string]any)["max_body_bytes"] != float64(1048576) {
		t.Fatalf("surface origin was not refreshed or user controls reset: %#v", surface.Spec)
	}
	tool = read(second, toolPath)
	execution := tool.Spec["execution"].(map[string]any)
	if tool.Spec["resource_url"] != second.stack.MCPURL || execution["endpoint"] != second.stack.MCPURL || !reflect.DeepEqual(execution["allowed_tools"], []any{"echo"}) {
		t.Fatalf("tool endpoints were not refreshed or allowlist reset: %#v", tool.Spec)
	}
	if result := second.post("/ap/local/v1/chat/completions", `{"model":"mock-gpt","messages":[{"role":"user","content":"still working after restart"}]}`); result.Status != 200 {
		t.Fatalf("model request after restart: %d %s", result.Status, result.Body)
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "echo", "arguments": map[string]any{"text": "still working"}}})
	if result := second.post("/api/v1/mcp/connections/local-tools/invoke", string(body)); result.Status != 200 {
		t.Fatalf("tool request after restart: %d %s", result.Status, result.Body)
	}
}
