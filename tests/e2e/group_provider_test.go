//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

// `access-points create --group-provider` qualifies groups and user subjects
// with a configured user identity provider exactly as the API derives them
// for a user that provider verified: the provider's user is admitted. Without
// the flag the members are qualified with the operator's own identity
// provider, the output says so, and the provider's user is not admitted.
func TestGroupProviderAdmitsTheNamedProvidersUsers(t *testing.T) {
	e := start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := e.stack.Seed(ctx, devstack.SeedOptions{}); err != nil {
		t.Fatal(err)
	}
	idp := e.stack.Federation.IDP
	provider := map[string]any{"id": "local-idp", "preset": "oidc", "display_name": "Local IdP",
		"inputs": map[string]string{"issuer": idp.IssuerURL(), "jwks_url": idp.JWKSURL, "audience": idp.Audience, "groups_from": "claim", "group_claim": "groups"}}
	e.mustCLI("identity", "user-providers", "apply", "-f", writeFile(t, "idp.json", provider))
	alice := e.mustMint(`{"user":"alice","issuer":"idp","groups":["eng"]}`)

	// An admitted caller without a model grant gets a 403 that says the access
	// point admits it; a caller that is not admitted is not told that.
	admitted := func(ap string) bool {
		r := e.do(http.MethodPost, "/ap/"+ap+"/v1/chat/completions", chatBody, "Authorization", "Bearer "+alice.Token, "Content-Type", "application/json")
		if r.Status != http.StatusForbidden && r.Status != http.StatusNotFound {
			t.Fatalf("%s: unexpected %d %s", ap, r.Status, r.Body)
		}
		return strings.Contains(r.Body, "admits you")
	}

	r := e.mustCLI("access-points", "create", "idp-eng", "--model", "mock-gpt=local-models", "--allow-groups", "eng", "--group-provider", "local-idp")
	contains(t, r.Out, "resolved against user identity provider local-idp (issuer "+idp.IssuerURL(), "output names the provider")
	if !admitted("idp-eng") {
		t.Fatal("a member of the provider's group eng is not admitted by --allow-groups eng --group-provider local-idp")
	}

	r = e.mustCLI("access-points", "create", "idp-alice", "--model", "mock-gpt=local-models", "--allow-users", "alice", "--group-provider", "local-idp")
	contains(t, r.Out, "resolved against user identity provider local-idp", "output names the provider")
	if !admitted("idp-alice") {
		t.Fatal("the provider's user alice is not admitted by --allow-users alice --group-provider local-idp")
	}
	got := e.mustCLI("access-points", "get", "idp-alice", "-o", "json").Out
	contains(t, got, alice.PrincipalID, "the principal ID the API derives for alice")

	// Without the flag, eng is the operator's own provider's group: the
	// output names that provider, and the same-named group of local-idp does
	// not match.
	r = e.mustCLI("access-points", "create", "own-eng", "--model", "mock-gpt=local-models", "--allow-groups", "eng")
	contains(t, r.Out, "resolved against your own identity provider "+e.stack.IssuerURL, "output names the operator's provider")
	if admitted("own-eng") {
		t.Fatal("a group of the operator's own provider matched another provider's same-named group")
	}

	// A provider that does not exist: exit 4, and nothing is created.
	r = e.cli("access-points", "create", "nope-eng", "--model", "mock-gpt=local-models", "--allow-groups", "eng", "--group-provider", "nope")
	if r.Code != 4 {
		t.Fatalf("unknown provider: %s", r)
	}
	if r = e.cli("access-points", "get", "nope-eng"); r.Code != 4 {
		t.Fatalf("an access point was created for an unknown provider: %s", r)
	}
}
