package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"gopkg.in/yaml.v3"
)

const (
	whoamiPrincipal = "principal-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	whoamiActor     = "principal-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// delegatedWhoami is what GET /api/v1/iam/whoami returns for an agent acting
// for alice through an OAuth client: the server's own types, every field set.
func delegatedWhoami() models.ResolvedAccess {
	return models.ResolvedAccess{
		ConfigurationRevision: 7,
		Identity: models.WIFIdentity{
			ActorID:         whoamiActor,
			ActorSubject:    "agent-7",
			AuthorizedParty: "harness-client",
			PrincipalID:     whoamiPrincipal,
			Subject:         "alice-sub",
			Email:           "alice@example.com",
			DisplayName:     "Alice",
			Groups:          []string{"eng"},
			Domain:          "example.com",
			Provider:        "https://idp.example",
			PoolID:          "people",
			IsWorkforce:     true,
			TrustedTags:     map[string]string{"by_branch": "main"},
			AccessLevels:    []string{"corp"},
		},
		Roles:            []models.IAMRole{},
		Scopes:           []string{"llm:model:mock-gpt"},
		GroupScopes:      []string{"llm:*", "mcp:*"},
		ManualScopes:     []string{"llm:model:mock-gpt"},
		MatchedBindings:  []string{"eng-viewers"},
		TenantID:         "acme",
		HomeTenant:       "platform",
		DeploymentScoped: false,
		TenancyMode:      "multi",
		Platform:         &models.PlatformPosture{StorageBackend: "memory", DevelopmentMode: true},
	}
}

// runWhoami runs `aiplex whoami ARGS` against a stub API that answers whoami
// with body, and returns stdout.
func runWhoami(t *testing.T, body []byte, args ...string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/iam/whoami":
			_, _ = w.Write(body)
		case "/api/v1/modules":
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AIPLEX_URL", server.URL)
	t.Setenv("AIPLEX_TOKEN", "t")
	saved := output
	t.Cleanup(func() { output = saved })
	root := newTestRootCmd(t)
	root.SetArgs(append([]string{"whoami"}, args...))
	var stdout, stderr strings.Builder
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	if _, err := root.ExecuteC(); err != nil {
		t.Fatalf("whoami %v: %v\nstderr: %s", args, err, stderr.String())
	}
	return stdout.String()
}

// whoami shows the principal, the delegated actor, the OAuth client and the
// tenant on lines of their own; the email is only a label of the principal.
func TestWhoamiShowsDelegatedActorClientAndTenant(t *testing.T) {
	body, err := json.Marshal(delegatedWhoami())
	if err != nil {
		t.Fatal(err)
	}
	out := runWhoami(t, body)
	lines := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		label, value, ok := strings.Cut(line, ":")
		if ok {
			lines[label] = strings.TrimSpace(value)
		}
	}
	want := map[string]string{
		"Principal":    whoamiPrincipal + "  (alice@example.com)",
		"Subject":      "alice-sub",
		"Actor":        whoamiActor + "  (subject agent-7, acting for the principal)",
		"OAuth client": "harness-client",
		"Tenant":       "acme  (home tenant: platform; tenancy: multi)",
		"Groups":       "eng",
		"Roles":        "none (a delegated actor does not inherit the principal's roles)",
		// The principal's group grants are not the actor's: only the
		// effective scopes of the request are shown.
		"Grants": "llm:model:mock-gpt",
	}
	for label, value := range want {
		if lines[label] != value {
			t.Errorf("%s line = %q, want %q\n%s", label, lines[label], value, out)
		}
	}
	if strings.Contains(out, "Identity:") {
		t.Errorf("the email is shown as an identity of its own:\n%s", out)
	}
}

// A caller that is not delegated has no actor line, and a tenant the API did
// not report is unknown, not blank. Groups the API did not report are not
// shown as an empty membership.
func TestWhoamiUndelegatedAndUnknownTenant(t *testing.T) {
	body := []byte(`{"identity":{"principal_id":"` + whoamiPrincipal + `","subject":"bob","email":"bob@localhost","groups":[]},"roles":[],"scopes":[]}`)
	out := runWhoami(t, body)
	for _, want := range []string{
		"Principal:    " + whoamiPrincipal + "  (bob@localhost)\n",
		"Subject:      bob\n",
		"Tenant:       unknown (the API did not report one for this request)\n",
		"Groups:       none reported\n",
		"Roles:        none\n",
		"Grants:       none\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, absent := range []string{"Actor:", "OAuth client:", "delegated"} {
		if strings.Contains(out, absent) {
			t.Errorf("undelegated caller shows %q:\n%s", absent, out)
		}
	}
	home := runWhoami(t, []byte(`{"identity":{"principal_id":"`+whoamiPrincipal+`","subject":"bob"},"roles":["admin"],"scopes":["llm:*"],"tenant_id":"development","home_tenant":"development","tenancy_mode":"single"}`))
	if !strings.Contains(home, "Tenant:       development  (the home tenant; tenancy: single)\n") {
		t.Errorf("home tenant line:\n%s", home)
	}
}

// --server and -o json|yaml print every field the API returned, including the
// ones the CLI does not show and the ones this SDK version does not model.
func TestWhoamiMachineOutputKeepsEveryServerField(t *testing.T) {
	// An undelegated caller with no group grants: the API omits
	// group_scopes, and the output must not add it back as null.
	plain := delegatedWhoami()
	plain.Identity.ActorID, plain.Identity.ActorSubject, plain.Identity.AuthorizedParty = "", "", ""
	plain.GroupScopes = nil
	for _, answer := range []models.ResolvedAccess{delegatedWhoami(), plain} {
		assertWhoamiMachineOutput(t, answer)
	}
}

func assertWhoamiMachineOutput(t *testing.T, answer models.ResolvedAccess) {
	t.Helper()
	body, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--server"},
		{"-o", "json"},
		{"--server", "-o", "json"},
		{"-o", "yaml"},
	} {
		out := runWhoami(t, body, args...)
		var got map[string]any
		if args[len(args)-1] == "yaml" {
			err = yaml.Unmarshal([]byte(out), &got)
			// YAML integers decode as int; JSON numbers as float64.
			if rev, ok := got["configuration_revision"].(int); ok {
				got["configuration_revision"] = float64(rev)
			}
		} else {
			err = json.Unmarshal([]byte(out), &got)
		}
		if err != nil {
			t.Fatalf("whoami %v: %v\n%s", args, err, out)
		}
		if !reflect.DeepEqual(got, sent) {
			t.Errorf("whoami %v changed the API's answer\n got: %v\nsent: %v", args, got, sent)
		}
	}
}

func TestWhoamiSurfacesH14Fields(t *testing.T) {
	body := []byte(`{
		"identity": {
			"principal_id": "` + whoamiPrincipal + `",
			"subject": "alice",
			"email": "alice@example.com",
			"groups": [],
			"groups_known": false
		},
		"roles": [],
		"scopes": [],
		"tenant_unresolved_reason": "ambiguous_grants",
		"token_expires_at": "2035-01-02T03:04:05Z"
	}`)
	out := runWhoami(t, body)
	for _, want := range []string{
		"Tenant:       unknown (ambiguous tenant grants: ambiguous_grants)",
		"Groups:       unknown (group membership was not verified for this token)",
		"Token expiry: 2035-01-02T03:04:05Z",
		"verified by API",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	verifiedEmpty := []byte(`{
		"identity": {
			"principal_id": "` + whoamiPrincipal + `",
			"subject": "alice",
			"groups": [],
			"groups_known": true
		},
		"roles": [],
		"scopes": [],
		"tenant_unresolved_reason": "no_binding"
	}`)
	out = runWhoami(t, verifiedEmpty)
	for _, want := range []string{
		"Tenant:       unknown (no tenant binding: no_binding)",
		"Groups:       none (verified empty)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
