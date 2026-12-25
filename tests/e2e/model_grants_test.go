//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

// Admission lets a caller reach an access point; calling a model also needs
// the caller's own grants (the model and the surface that serves it). A 403
// for a missing grant names exactly what is missing and the command to add it.
func TestAdmittedNoRoleCallerNeedsModelGrants(t *testing.T) {
	e := start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := e.stack.Seed(ctx, devstack.SeedOptions{}); err != nil {
		t.Fatal(err)
	}
	bobID := auth.CanonicalPrincipalID(e.stack.IssuerURL, devstack.DevPoolID, "bob")
	bob, err := e.stack.Issuer.Mint(map[string]any{"sub": "bob", "email": "bob@localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	carolID := auth.CanonicalPrincipalID(e.stack.IssuerURL, devstack.DevPoolID, "carol")
	carol, err := e.stack.Issuer.Mint(map[string]any{"sub": "carol", "email": "carol@localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// The harness has no `aiplex dev` state, so admit by principal ID (under
	// `aiplex dev` the email bob@localhost resolves to the same principal).
	e.mustCLI("access-points", "create", "team", "--model", "mock-gpt=local-models", "--allow-users", bobID)
	chat := func(token string) httpResp {
		return e.do("POST", "/ap/team/v1/chat/completions", `{"model":"mock-gpt","messages":[{"role":"user","content":"hi"}]}`,
			"Authorization", "Bearer "+token, "Content-Type", "application/json")
	}

	// Admitted, no grant: refused, and the refusal says what to grant.
	r := chat(bob)
	if r.Status != 403 {
		t.Fatalf("admitted but not granted: %d %s", r.Status, r.Body)
	}
	for _, want := range []string{"admits you", "llm:model:mock-gpt", "llm:surface:local-models:", "--scopes llm:surface:local-models:*,llm:model:mock-gpt", "aiplex agents user-scopes set " + bobID, "permission_error"} {
		contains(t, r.Body, want, "403 for a missing grant")
	}

	// The model grant alone is not enough, and the message now names only the surface.
	e.mustCLI("agents", "user-scopes", "set", bobID, "--scopes", "llm:model:mock-gpt")
	r = chat(bob)
	if r.Status != 403 {
		t.Fatalf("model grant only: %d %s", r.Status, r.Body)
	}
	contains(t, r.Body, "llm:surface:local-models:", "surface still missing")
	notContains(t, r.Body, "missing the grant(s): llm:model", "model grant already held")

	// The command the CLI documents (model plus surface) makes the call work.
	e.mustCLI("agents", "user-scopes", "set", bobID, "--scopes", "llm:model:mock-gpt,llm:surface:local-models:*")
	if r = chat(bob); r.Status != 200 {
		t.Fatalf("admitted and granted: %d %s", r.Status, r.Body)
	}
	contains(t, r.Body, "mock model", "mock reply")

	// Not admitted: refused as before, with the same grants held, and without
	// the missing-grant explanation (it would reveal that the access point exists).
	e.mustCLI("agents", "user-scopes", "set", carolID, "--scopes", "llm:model:mock-gpt,llm:surface:local-models:*")
	r = chat(carol)
	if r.Status != 403 && r.Status != 404 {
		t.Fatalf("not admitted: %d %s", r.Status, r.Body)
	}
	notContains(t, strings.ToLower(r.Body), "admits you", "not-admitted caller told about grants")
	notContains(t, r.Body, "user-scopes", "not-admitted caller told about grants")
}

// The models of a batch file are checked at the upload and again at the create,
// which another replica may serve.
func TestBatchFileNeedsTheRightsForEveryModel(t *testing.T) {
	var objects atomic.Int64
	provider, origin, err := devstack.Listen(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"object-%d","status":"validating"}`, objects.Add(1))
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Close() })
	e := start(t, withProviderSecrets, func(o *devstack.Options) { o.ExtraOrigins = append(o.ExtraOrigins, origin) })
	e.mustCLI("llm", "surfaces", "create", "batches", "--provider", "openai", "--models", "small,big",
		"--operations", "openai.v1.files-create,openai.v1.batches-create", "--origin", origin, "--secret-ref", "openai-key")
	bob, err := e.stack.Issuer.Mint(map[string]any{"sub": "bob"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	grant := func(models string) {
		e.mustCLI("agents", "user-scopes", "set", auth.CanonicalPrincipalID(e.stack.IssuerURL, devstack.DevPoolID, "bob"), "--scopes", "llm:surface:batches:*,"+models)
	}
	post := func(operation, contentType, body string) httpResp {
		return e.do("POST", "/api/v1/llm/native/batches/v1/"+operation, body, "Authorization", "Bearer "+bob, "Content-Type", contentType)
	}
	upload := func(models ...string) httpResp {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		_ = form.WriteField("purpose", "batch")
		file, _ := form.CreateFormFile("file", "in.jsonl")
		for i, model := range models {
			_, _ = fmt.Fprintf(file, `{"custom_id":"r%d","method":"POST","url":"/v1/chat/completions","body":{"model":%q,"messages":[]}}`+"\n", i, model)
		}
		_ = form.Close()
		return post("files", form.FormDataContentType(), body.String())
	}
	create := func(file any) httpResp {
		return post("batches", "application/json", fmt.Sprintf(`{"input_file_id":%q,"endpoint":"/v1/chat/completions","completion_window":"24h"}`, file))
	}
	expect := func(what string, r httpResp, status int, text string) httpResp {
		t.Helper()
		if r.Status != status || !strings.Contains(r.Body, text) {
			t.Errorf("%s: %d %s", what, r.Status, r.Body)
		}
		return r
	}

	grant("llm:model:small,llm:model:big")
	both := expect("upload for two models", upload("small", "big"), 200, "object-").JSON(t)["id"]
	expect("batch for two models", create(both), 200, "object-")

	grant("llm:model:small")
	expect("batch after a grant is withdrawn", create(both), 403, "llm:model:big")
	expect("upload without the grant", upload("small", "big"), 403, "llm:model:big")

	grant("llm:model:small,llm:model:big")
	e.mustCLI("policies", "apply", "small-only", "-f", writeFile(t, "policy.yaml", `id: small-only
mode: enforce
scope: {kind: tenant}
planes: [model]
default_effect: deny
rules:
  - {id: small, effect: allow, subjects: {any: true}, targets: {models: [small]}}
`))
	expect("batch after the policy", create(both), 403, `"big"`)
	small := expect("upload for the allowed model", upload("small"), 200, "object-").JSON(t)["id"]
	expect("batch for the allowed model", create(small), 200, "object-")
	if n := objects.Load(); n != 4 {
		t.Errorf("the provider got %d requests, want 4", n)
	}
}

// `aiplex llm costs` reads the usage ledger: a priced model call shows its
// cost and tokens, never $0.00.
func TestLLMCostsReadsTheLedger(t *testing.T) {
	e := start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := e.stack.Seed(ctx, devstack.SeedOptions{}); err != nil {
		t.Fatal(err)
	}
	if r := e.post("/ap/local/v1/chat/completions", `{"model":"mock-gpt","messages":[{"role":"user","content":"hi"}]}`); r.Status != 200 {
		t.Fatalf("chat: %d %s", r.Status, r.Body)
	}
	out := e.mustCLI("llm", "costs").Out
	notContains(t, out, "$0.00", "llm costs")
	contains(t, out, "Requests:      1", "llm costs")
	notContains(t, out, "Total Tokens:  unknown", "llm costs tokens")
	if usage := e.mustCLI("llm", "usage").Out; !strings.Contains(usage, "mock-gpt") {
		t.Fatalf("llm usage should list the ledger record:\n%s", usage)
	}
}
