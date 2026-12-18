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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type paymentFixture struct {
	*env
	local                  []string
	bundle, url, connector string
	stopFleet              map[string]func()
}

func startPayments(t *testing.T, companions bool) paymentFixture {
	t.Helper()
	bundle := os.Getenv("ANVIL_BUNDLE")
	root := os.Getenv("ANVIL_ROOT")
	if !filepath.IsAbs(root) || !filepath.IsAbs(bundle) {
		t.Fatal("use tools/qualification/anvil/check.sh to set the Anvil paths")
	}
	// Keep workstation provider credentials and SDK overrides out of both
	// processes. Only the AIPlex server and the fleet share the test bearer.
	local := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	ids := []string{"payments"}
	ap := []string{"access-points", "create", "finance", "--allow-users", "developer"}
	amount := "2"
	if companions {
		ids = append(ids, "archive")
		ap = append(ap, "--model", "mock-gpt=local-models")
		amount = "3"
	}
	var origins, secrets []string
	stopFleet := map[string]func(){}
	for _, id := range ids {
		bearer := rand.Text()
		origin, stop := startPaymentFleet(t, local, root, bundle, bearer)
		origins = append(origins, origin)
		stopFleet[id] = stop
		secrets = append(secrets, "AIPLEX_TOOL_SECRET_"+strings.ToUpper(id)+"="+bearer)
		ap = append(ap, "--tool", id)
	}
	e := start(t, func(o *devstack.Options) {
		o.Quota = true
		o.Env = append(o.Env, "AIPLEX_QUOTA_FILE="+writeFile(t, "payments.json", anvilQuota))
		o.Env = append(o.Env, secrets...)
		o.ExtraOrigins = append(o.ExtraOrigins, origins...)
	})
	if companions {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if _, err := e.stack.Seed(ctx, devstack.SeedOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for i, id := range ids {
		e.mustCLI("mcp", "anvil", id, "--manifest", filepath.Join(bundle, "sdk", "manifest.json"),
			"--endpoint", origins[i]+"/mcp", "--tools", "payments_get_payment", "--secret-ref", id, "--apply")
	}
	e.mustCLI(ap...)
	e.mustCLI("budgets", "create", "shared", "--unit", "requests", "--amount", amount, "--window", "day", "--group", devstack.DevGroup)
	if companions {
		e.mustCLI("mcp", "anvil", "archive", "--check", "finance", "--tools", "payments_get_payment")
	}
	check := e.mustCLI("mcp", "anvil", "payments", "--check", "finance", "--tools", "payments_get_payment", "-o", "json")
	var config struct {
		URL       string `json:"ANVIL_GATEWAY_URL"`
		Connector string `json:"ANVIL_GATEWAY_CONNECTOR"`
	}
	if json.Unmarshal([]byte(check.Out), &config) != nil || config.URL != e.stack.APIURL+"/ap/finance/mcp" || config.Connector != "payments" {
		t.Fatal("the verified SDK configuration did not match the access point and connection")
	}

	return paymentFixture{e, local, bundle, config.URL, config.Connector, stopFleet}
}

// TestAnvilPaymentsSDK runs the prebuilt Anvil fleet and both generated
// clients. Run tools/qualification/anvil/check.sh from a trusted checkout.
func TestAnvilPaymentsSDK(t *testing.T) {
	e := startPayments(t, false)
	for _, sdk := range []struct{ runtime, script string }{{"python3", "payments.py"}, {"node", "payments.mjs"}} {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		cmd := exec.CommandContext(ctx, sdk.runtime, sdk.script)
		cmd.Dir = filepath.Join(repoDir, "tools", "qualification", "anvil")
		cmd.Env = append(e.local, "ANVIL_BUNDLE="+e.bundle, "PYTHONDONTWRITEBYTECODE=1", "PYTHONPATH="+filepath.Join(e.bundle, "sdk", "python"),
			"ANVIL_GATEWAY_CONNECTOR="+e.connector, "ANVIL_GATEWAY_URL="+e.url,
			"ANVIL_GATEWAY_TOKEN_FILE="+writeFile(t, "token", e.stack.Token))
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("%s: %v\n%s", sdk.script, err, out)
		}
		t.Logf("%s decoded the payment lookup plan", sdk.script)
	}

	var page struct{ Records []usageledger.Record }
	out := e.mustCLI("usage", "records", "--budget", "shared", "-o", "json").Out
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

func startPaymentFleet(t *testing.T, local []string, root, bundle, bearer string) (string, func()) {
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
	stop := sync.OnceFunc(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	t.Cleanup(stop)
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
	return origin, stop
}

// TestCompanionTurn is opt-in because it requires by, its ACP fixture and ctx.
// Qualification invokes it alongside the standalone Python and TypeScript test.
func TestCompanionTurn(t *testing.T) {
	if os.Getenv("AIPLEX_COMPANION_TEST") != "1" {
		t.Skip("run tools/qualification/anvil/check.sh --companions")
	}
	e := startPayments(t, true)
	module := filepath.Join(t.TempDir(), "finance.ts")
	generate := []string{"mcp", "sdk", "finance", "--out", module, "--anvil", filepath.Join(os.Getenv("ANVIL_ROOT"), "packages", "cli", "dist", "bin-anvil.js")}
	e.mustCLI(generate...)
	original, err := os.ReadFile(module)
	if err != nil || !strings.Contains(string(original), "payments__payments_get_payment") || !strings.Contains(string(original), "archive__payments_get_payment") {
		t.Fatal("expected a single TypeScript module for both Anvil fleets")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", filepath.Join(repoDir, "tools", "qualification", "anvil", "companions.py"), cliBin, e.bundle, filepath.Join(os.Getenv("ANVIL_ROOT"), "packages", "cli", "dist", "bin-anvil.js"))
	cmd.Dir = t.TempDir()
	cmd.Env = append(e.local, "AIPLEX_URL="+e.stack.APIURL, "AIPLEX_TOKEN="+e.stack.Token, "GIT_CONFIG_NOSYSTEM=1", "NO_COLOR=1", "PYTHONDONTWRITEBYTECODE=1")
	out, err := cmd.CombinedOutput()
	if strings.Contains(string(out), e.stack.Token) {
		t.Fatal("companion output contained the caller credential")
	}
	if err != nil {
		t.Fatalf("companion turn: %v\n%s", err, out)
	}
	if len(e.stack.Models.Requests()) != 1 || len(e.stack.ModelsB.Requests()) != 0 {
		t.Fatal("expected exactly one upstream model dispatch across both attempts")
	}
	t.Logf("%s", out)

	// Aggregate discovery can be successful while a connection is absent.
	// Check each expected connector before accepting a replacement SDK.
	e.stopFleet["archive"]()
	failed := e.cli(generate...)
	current, err := os.ReadFile(module)
	if failed.Code == 0 || err != nil || string(current) != string(original) || !strings.Contains(failed.Err, "incomplete MCPlex catalog") {
		t.Fatalf("partial discovery should refuse to replace the SDK: %v %s", err, failed.Err)
	}
	e.mustCLI("mcp", "anvil", "payments", "--check", "finance", "--tools", "payments_get_payment")
	missing := e.cli("mcp", "anvil", "archive", "--check", "finance", "--tools", "payments_get_payment")
	if missing.Code == 0 || !strings.Contains(missing.Err, "archive__payments_get_payment") {
		t.Fatal("expected the archive check to identify the missing tool")
	}
	t.Log("Stopped archive. The SDK retained both connectors, the payments check passed and the archive check failed.")
}
