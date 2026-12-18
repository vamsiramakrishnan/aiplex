//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// Reuse the two independent upstreams from aiplex dev. Only the first is on
// "local" initially. Observe actual dispatch, not just the command's exit code.
func TestMCPCodeAndSDKFollowAccessPoint(t *testing.T) {
	e := seeded(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	local := []string{"HOME=" + e.home, "AIPLEX_URL=" + e.stack.APIURL, "AIPLEX_TOKEN=" + e.stack.Token,
		"PATH=" + filepath.Dir(e.cliPath) + string(os.PathListSeparator) + os.Getenv("PATH")}
	catalog := func(want ...string) string {
		t.Helper()
		var manifest struct {
			Version     int    `json:"version"`
			AccessPoint string `json:"access_point"`
			Catalog     string `json:"catalog"`
			Tools       []struct {
				Name        string         `json:"name"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
		}
		out := e.mustCLI("mcp", "sdk", "local").Out
		if err := json.Unmarshal([]byte(out), &manifest); err != nil {
			t.Fatal(err)
		}
		if digest, err := hex.DecodeString(manifest.Catalog); err != nil || len(digest) != 32 || manifest.Version != 1 || manifest.AccessPoint != "local" {
			t.Fatalf("invalid MCP SDK manifest: %s", out)
		}
		var names []string
		for _, tool := range manifest.Tools {
			if tool.InputSchema["type"] != "object" {
				t.Fatalf("missing input contract for %s", tool.Name)
			}
			names = append(names, tool.Name)
		}
		if !slices.Equal(names, want) {
			t.Fatalf("read-only tools = %v, want %v", names, want)
		}
		return manifest.Catalog
	}
	run := func(pin, text, wantError string) {
		t.Helper()
		program, err := json.Marshal(map[string]any{
			"source":  `call("local-tools__echo", {"text": input.text}).content[0].text`,
			"catalog": pin,
			"input":   map[string]string{"text": text},
		})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, e.cliPath, "mcp", "code", "local", "--run", "-")
		cmd.Stdin, cmd.Env = bytes.NewReader(program), local
		plain, keyed := len(e.stack.MCP.CallBodies()), len(e.stack.KeyedMCP.CallBodies())
		out, err := cmd.CombinedOutput()
		if len(e.stack.KeyedMCP.CallBodies()) != keyed {
			t.Fatal("unexpected dispatch to local-tools-keyed")
		}
		delta := len(e.stack.MCP.CallBodies()) - plain
		if wantError != "" {
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() <= 0 || delta != 0 || !bytes.Contains(out, []byte(wantError)) {
				t.Fatalf("expected %q before dispatch, got %d calls, %v: %s", wantError, delta, err, out)
			}
			return
		}
		var result struct {
			Catalog string `json:"catalog"`
			Calls   int    `json:"calls"`
			Value   string `json:"value"`
		}
		if err != nil || json.Unmarshal(out, &result) != nil || result.Value != text || result.Catalog != pin || result.Calls != 1 || delta != 1 {
			t.Fatalf("expected one pinned echo, got %d calls, %v: %s", delta, err, out)
		}
	}
	first := catalog("local-tools__add", "local-tools__echo")
	run(first, "hello", "")

	// Wait on the generated file itself, not a fixed sleep. The watch must
	// publish the changed namespace without a manual SDK regeneration.
	sdk := filepath.Join(e.home, "team.py")
	watchCtx, stop := context.WithCancel(ctx)
	watcher := exec.CommandContext(watchCtx, e.cliPath, "mcp", "sdk", "local", "--out", sdk, "--watch", "--interval", "1s")
	log := &syncBuffer{}
	watcher.Env, watcher.Stdout, watcher.Stderr = local, log, log
	if err := watcher.Start(); err != nil {
		stop()
		t.Fatal(err)
	}
	defer func() { stop(); _ = watcher.Wait() }()
	awaitSDK := func(pin string) {
		t.Helper()
		eventually(t, 15*time.Second, func() error {
			data, err := os.ReadFile(sdk)
			if err != nil || !bytes.Contains(data, []byte(pin)) {
				return fmt.Errorf("waiting for SDK %s, read error %v, watch output %q", pin, err, log.String())
			}
			return nil
		})
	}
	awaitSDK(first)

	const path = "/api/v1/access-points/local"
	var ap struct {
		Revision uint64         `json:"revision"`
		Spec     map[string]any `json:"spec"`
	}
	if err := e.api.Do(ctx, "GET", path, nil, nil, &ap); err != nil {
		t.Fatal(err)
	}
	ap.Spec["tools"] = []map[string]string{{"connection_ref": "local-tools"}, {"connection_ref": "local-tools-keyed"}}
	if err := e.api.Do(ctx, "PUT", path, map[string]string{"If-Match": fmt.Sprint(ap.Revision)}, ap.Spec, nil); err != nil {
		t.Fatal(err)
	}
	all := []string{"local-tools-keyed__add", "local-tools-keyed__echo", "local-tools__add", "local-tools__echo"}
	second := catalog(all...)
	if first == second {
		t.Fatal("adding a connection left the catalog pin unchanged")
	}
	run(first, "retry", "catalog changed")
	run(second, "retry", "")

	awaitSDK(second)
	stop()
	assertNoTokenAnywhere(t, e)
	t.Run("generated client", func(t *testing.T) {
		python, err := exec.LookPath("python3")
		if err != nil {
			t.Skip("Python SDK smoke test needs python3")
		}
		plain, keyed := len(e.stack.MCP.CallBodies()), len(e.stack.KeyedMCP.CallBodies())
		cmd := exec.CommandContext(ctx, python, "-I", "-B", "-S", "-c", `
import sys
sys.path.insert(0, sys.argv[1])
from team import create_client

client = create_client()
text = client.local_tools.echo(text="from Python")["content"][0]["text"]
assert text == "from Python", text
assert client.local_tools_keyed.echo(text=text)["content"][0]["text"] == text
`, e.home)
		cmd.Env = local
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generated SDK: %v: %s", err, out)
		}
		if len(e.stack.MCP.CallBodies()) != plain+1 || len(e.stack.KeyedMCP.CallBodies()) != keyed+1 {
			t.Fatal("SDK did not dispatch once per connector")
		}
	})
	e.mustCLI("mcp", "connections", "rules", "add", "local-tools", "--id", "no-secrets", "--effect", "deny",
		"--when", `has(args.text) && args.text.contains('secret')`, "--message", "secret text may not be echoed")
	current := catalog(all...)
	run(current, "secret", "TOOL_POLICY_DENIED")
	run(current, "allowed", "")
}
