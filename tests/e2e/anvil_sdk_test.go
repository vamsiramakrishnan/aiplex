//go:build e2e && anvil

package e2e

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// TestAnvilPaymentsSDK runs the prebuilt Anvil fleet and both generated
// clients. Run tools/qualification/anvil/check.sh from a trusted checkout.
func TestAnvilPaymentsSDK(t *testing.T) {
	bundle := os.Getenv("ANVIL_BUNDLE")
	root := os.Getenv("ANVIL_ROOT")
	if !filepath.IsAbs(root) || !filepath.IsAbs(bundle) {
		t.Fatal("use tools/qualification/anvil/check.sh to set the Anvil paths")
	}
	// Keep workstation provider credentials and SDK overrides out of both
	// processes. Only the AIPlex server and the fleet share the test bearer.
	local := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	bearer := rand.Text()
	origin := startPaymentFleet(t, local, root, bundle, bearer)
	e := start(t, func(o *devstack.Options) {
		o.Quota = true
		o.Env = append(o.Env, "AIPLEX_QUOTA_FILE="+writeFile(t, "payments.json", anvilQuota), "AIPLEX_TOOL_SECRET_ANVIL="+bearer)
		o.ExtraOrigins = append(o.ExtraOrigins, origin)
	})
	e.mustCLI("mcp", "anvil", "payments", "--manifest", filepath.Join(bundle, "sdk", "manifest.json"),
		"--endpoint", origin+"/mcp", "--tools", "payments_get_payment", "--secret-ref", "anvil", "--apply")
	e.mustCLI("access-points", "create", "finance", "--tool", "payments", "--allow-users", "developer")
	e.mustCLI("budgets", "create", "two", "--unit", "requests", "--amount", "2", "--window", "day", "--group", devstack.DevGroup)
	check := e.mustCLI("mcp", "anvil", "payments", "--check", "finance", "--tools", "payments_get_payment", "-o", "json")
	var config struct {
		URL       string `json:"ANVIL_GATEWAY_URL"`
		Connector string `json:"ANVIL_GATEWAY_CONNECTOR"`
	}
	if json.Unmarshal([]byte(check.Out), &config) != nil || config.URL != e.stack.APIURL+"/ap/finance/mcp" || config.Connector != "payments" {
		t.Fatal("the verified SDK configuration did not match the access point and connection")
	}

	for _, sdk := range []struct{ runtime, script string }{{"python3", "payments.py"}, {"node", "payments.mjs"}} {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		cmd := exec.CommandContext(ctx, sdk.runtime, sdk.script)
		cmd.Dir = filepath.Join(repoDir, "tools", "qualification", "anvil")
		cmd.Env = append(local, "ANVIL_BUNDLE="+bundle, "PYTHONDONTWRITEBYTECODE=1", "PYTHONPATH="+filepath.Join(bundle, "sdk", "python"),
			"ANVIL_GATEWAY_CONNECTOR="+config.Connector, "ANVIL_GATEWAY_URL="+config.URL,
			"ANVIL_GATEWAY_TOKEN_FILE="+writeFile(t, "token", e.stack.Token))
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("%s: %v\n%s", sdk.script, err, out)
		}
		t.Logf("%s decoded the payment lookup plan", sdk.script)
	}

	var page struct{ Records []usageledger.Record }
	out := e.mustCLI("usage", "records", "--budget", "two", "-o", "json").Out
	if err := json.Unmarshal([]byte(out), &page); err != nil || len(page.Records) != 2 {
		t.Fatalf("expected two metered tool calls, got %d (decode error %v)", len(page.Records), err)
	}
	for _, r := range page.Records {
		if r.Source != "managed" || r.Status != "ok" || r.ToolName != "payments_get_payment" ||
			r.AccessPointID != "finance" || r.PrincipalDisplay != "developer@localhost" {
			t.Fatal("incorrect payment lookup attribution")
		}
	}
}

func startPaymentFleet(t *testing.T, local []string, root, bundle, bearer string) string {
	t.Helper()
	port, err := devstack.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://127.0.0.1:" + strconv.Itoa(port)
	cmd := exec.CommandContext(t.Context(), "node", "packages/cli/dist/bin-anvil.js", "serve", "mcp",
		bundle, "--fleet", "--http", strconv.Itoa(port), "--host", "127.0.0.1")
	cmd.Dir = root
	cmd.Env = append(local, "ANVIL_ENV=dev", "ANVIL_PRINCIPALS="+bearer+":aiplex:payments.read")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	client := &http.Client{Timeout: time.Second}
	eventually(t, 15*time.Second, func() error {
		resp, err := client.Get(origin + "/healthz")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		var health struct {
			Fleet   bool
			Bundles int
		}
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&health) != nil || !health.Fleet || health.Bundles != 1 {
			return fmt.Errorf("expected an Anvil fleet serving exactly one bundle")
		}
		return nil
	})
	return origin
}
