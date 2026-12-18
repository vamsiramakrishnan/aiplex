package mcpsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
)

func example() mcpcode.Catalog {
	c := mcpcode.Catalog{
		Version: 1, AccessPoint: "team", Catalog: strings.Repeat("a", 64),
		Tools: []mcpcode.Tool{},
	}
	for _, name := range []string{"local-tools__echo", "local-tools__a.b", "local-tools__a_b",
		"ops-us__class", "ops.us__class", "1a__2b", "call____init__"} {
		c.Tools = append(c.Tools, mcpcode.Tool{
			Name: name, Description: "quotes \"\\\nraise AssertionError()\n#\u2028",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`),
		})
	}
	return c
}

func TestAliasesAreDistinctAndUnambiguous(t *testing.T) {
	names := []string{"alpha-beta", "c.d", "c-d", "c_d", "1", "class", "__init__", "_mcp_63", "call", "execute"}
	m := aliases(names)
	if m["alpha-beta"] != "alpha_beta" {
		t.Fatal(m)
	}
	seen := map[string]bool{}
	for _, name := range names[1:] {
		alias := m[name]
		if !strings.HasPrefix(alias, "_mcp_") || seen[alias] {
			t.Fatalf("ambiguous or unsafe alias %q for %q", alias, name)
		}
		seen[alias] = true
	}
}

func TestRenderIsDeterministic(t *testing.T) {
	c := example()
	one, err := Render(t.Context(), c, "python", "")
	if err != nil {
		t.Fatal(err)
	}
	two, err := Render(t.Context(), c, "python", "")
	if err != nil || !bytes.Equal(one, two) || bytes.Contains(one, []byte("\nraise AssertionError()")) {
		t.Fatalf("unexpected generated source: %v", err)
	}
	for _, want := range []string{pythonHeader, c.Catalog, "def echo(", "self.local_tools = ", "ALIASES[\"local-tools__echo\"] = \"local_tools.echo\""} {
		if !bytes.Contains(one, []byte(want)) {
			t.Errorf("missing %s", want)
		}
	}
	c.Tools = []mcpcode.Tool{}
	empty, err := Render(t.Context(), c, "python", "")
	if err != nil || bytes.Contains(empty, []byte("def echo(")) {
		t.Fatalf("removed tools survived: %v", err)
	}
}

func TestRenderRejectsBadCatalogs(t *testing.T) {
	for _, invalid := range []func(*mcpcode.Catalog){
		func(c *mcpcode.Catalog) { c.Catalog = "" },
		func(c *mcpcode.Catalog) { c.AccessPoint = "--unsafe" },
		func(c *mcpcode.Catalog) { c.Tools = nil },
		func(c *mcpcode.Catalog) { c.Tools[1] = c.Tools[0] },
		func(c *mcpcode.Catalog) { c.Tools[0].Name = "aiplex_memory__echo" },
		func(c *mcpcode.Catalog) { c.Tools[0].Name = strings.Repeat("a", 64) + "__echo" },
		func(c *mcpcode.Catalog) { c.Tools[0].Name = "a__b():\n  pass" },
		func(c *mcpcode.Catalog) { c.Tools[0].InputSchema = nil },
		func(c *mcpcode.Catalog) { c.Tools[0].InputSchema = json.RawMessage("{") },
		func(c *mcpcode.Catalog) { c.Tools[0].OutputSchema = json.RawMessage(`{"type":"string"}`) },
	} {
		c := example()
		invalid(&c)
		if src, err := Render(t.Context(), c, "python", ""); err == nil || src != nil {
			t.Fatal("invalid catalog produced source")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Render(ctx, example(), "typescript", ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Render(t.Context(), example(), "unknown", ""); err == nil {
		t.Fatal("unsupported language")
	}
}

func TestPublishKeepsLastCompleteGeneration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "team.py")
	src, err := Render(t.Context(), example(), "python", "")
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := Publish(path, src); !changed || err != nil {
		t.Fatalf("publish: %v %v", changed, err)
	}
	first, err := os.Stat(path)
	if err != nil || (runtime.GOOS != "windows" && first.Mode().Perm() != 0o600) {
		t.Fatalf("private SDK: %v %v", first, err)
	}
	if changed, err := Publish(path, src); changed || err != nil {
		t.Fatalf("unchanged: %v %v", changed, err)
	}
	if st, err := os.Stat(path); err != nil || !os.SameFile(first, st) {
		t.Fatal("unchanged publish replaced file")
	}
	for _, bad := range [][]byte{nil, []byte("arbitrary\ncode"), []byte(pythonHeader), []byte(anvilHeader + "export const sdk = 1")} {
		if changed, err := Publish(path, bad); changed || err == nil {
			t.Fatal("accepted invalid or unrelated replacement")
		}
	}
	c := example()
	c.Catalog = strings.Repeat("b", 64)
	c.Tools = c.Tools[:1]
	next, err := Render(t.Context(), c, "python", "")
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := Publish(path, next); !changed || err != nil {
		t.Fatalf("new revision: %v %v", changed, err)
	}
	if st, err := os.Stat(path); err != nil || os.SameFile(first, st) {
		t.Fatal("changed publish rewrote in place")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, next) {
		t.Fatal("unexpected published content")
	}
	if names, err := os.ReadDir(dir); err != nil || len(names) != 1 {
		t.Fatal("temporary files left behind")
	}
}

func TestPublishRejectsForeignFiles(t *testing.T) {
	dir := t.TempDir()
	sdk := []byte(anvilHeader + "export const sdk = 1")
	path := filepath.Join(dir, "team.ts")
	if err := os.WriteFile(path, []byte("handwritten"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dest := range []string{dir, path, filepath.Join(dir, "missing", "team.ts")} {
		if changed, err := Publish(dest, sdk); err == nil || changed {
			t.Fatalf("unsafe destination %q", dest)
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "handwritten" {
		t.Fatalf("existing file changed: %v", err)
	}
	target := filepath.Join(dir, "target.ts")
	if err := os.WriteFile(target, sdk, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.ts")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if changed, err := Publish(link, sdk); err == nil || changed {
		t.Fatal("accepted a symlink to a generated file")
	}
}
