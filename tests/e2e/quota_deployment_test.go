//go:build e2e

package e2e

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

// The quota file is generated from what is saved while QuotaPlex is off, and
// a server started on it admits and refuses by the budgets created after.
func TestQuotaDeploymentFileFromSavedResourcesBoots(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	off := start(t)
	if _, err := off.stack.Seed(ctx, devstack.SeedOptions{}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "quota.json")
	r := off.mustCLI("quota", "deployment-file", "--out", path)
	contains(t, r.Err+r.Out, "Policy tenant-quota revision 1", "generated policy")

	on := start(t, func(o *devstack.Options) {
		o.Quota = true
		o.Env = append(o.Env, "AIPLEX_QUOTA_FILE="+path)
	})
	if _, err := on.stack.Seed(ctx, devstack.SeedOptions{}); err != nil {
		t.Fatal(err)
	}
	token, err := on.stack.Issuer.Mint(map[string]any{"sub": "alice", "email": "alice@localhost", "groups": []string{"eng"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	id := auth.CanonicalPrincipalID(on.stack.IssuerURL, devstack.DevPoolID, "alice")
	on.mustCLI("agents", "user-scopes", "set", id, "--scopes", "llm:model:mock-gpt,llm:surface:local-models:*")
	on.mustCLI("budgets", "create", "one-call", "--unit", "requests", "--amount", "1", "--window", "day", "--user", id)
	if resp := on.chat(token, "mock-gpt"); resp.Status != 200 {
		t.Fatalf("first call under the generated policy: %d %s", resp.Status, resp.Body)
	}
	resp := on.chat(token, "mock-gpt")
	if resp.Status != 429 {
		t.Fatalf("second call: %d %s", resp.Status, resp.Body)
	}
	contains(t, resp.Body, "QUOTA_BUDGET_EXHAUSTED", "budget refusal")
}
