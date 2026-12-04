//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

// The runs routes against the real binaries in development mode: an anonymous
// loopback caller retains the local view; verified callers resolve to their
// home or explicit tenant; foreign and ambiguous bindings are refused.
func TestRunsTenantIsolationDevStack(t *testing.T) {
	const ingest = "e2e-ingest-token"
	e := start(t, func(o *devstack.Options) {
		o.Env = append(o.Env, "TAPE_INGEST_TOKEN="+ingest, "AIPLEX_DOMAIN_TENANT_MAP=other.example=other-tenant")
	})

	// Two tenants' runs arrive through Tape's ingestion path.
	now := time.Now().UTC().Format(time.RFC3339)
	events := `{"events":[` +
		`{"run_id":"run-dev","seq":1,"tenant_id":"development","agent_id":"a","kind":"run.started","timestamp":"` + now + `"},` +
		`{"run_id":"run-other","seq":1,"tenant_id":"other-tenant","agent_id":"a","kind":"run.started","timestamp":"` + now + `"}]}`
	if r := e.post("/internal/tape/events", events, "Authorization", "Bearer "+ingest); r.Status != 200 || !strings.Contains(r.Body, `"ingested":2`) {
		t.Fatalf("ingest: %d %s", r.Status, r.Body)
	}

	// Anonymous loopback development access retains its explicit local view.
	// The signed developer token below must instead resolve to its home tenant.
	r := e.do("GET", "/api/v1/runs", "")
	if r.Status != 200 || !strings.Contains(r.Body, "run-dev") || !strings.Contains(r.Body, "run-other") {
		t.Fatalf("anonymous local list: %d %s", r.Status, r.Body)
	}
	if r = e.do("GET", "/api/v1/runs/run-other", ""); r.Status != 200 {
		t.Fatalf("anonymous local get: %d %s", r.Status, r.Body)
	}
	if r = e.do("GET", "/api/v1/runs/_health", ""); r.Status != 200 || !strings.Contains(r.Body, "last_ingest_at") || !strings.Contains(r.Body, "tape_instances_count") || !strings.Contains(r.Body, `"has_runs":true`) {
		t.Fatalf("anonymous local health: %d %s", r.Status, r.Body)
	}
	if r.JSON(t)["operator_actions_available"] != false {
		t.Fatalf("anonymous local health must not advertise simulated actions: %s", r.Body)
	}

	bind := func(group string, scopes ...string) {
		// The local stack enables federation, so every binding pins its
		// issuer and pool even when its groups come from the local issuer.
		body, _ := json.Marshal(map[string]any{
			"id": group, "group": group, "role": "deployer", "scopes": scopes,
			"provider": e.stack.IssuerURL, "pool_id": devstack.DevPoolID,
		})
		if r := e.post("/api/v1/iam/role-bindings", string(body), e.auth()...); r.Status/100 != 2 {
			t.Fatalf("bind %s: %d %s", group, r.Status, r.Body)
		}
	}
	mint := func(user, group string) string {
		// Only the custom binding should authorize this caller. The built-in
		// deployer group has broad development scopes and no tenant binding.
		body, _ := json.Marshal(devstack.DevTokenRequest{User: user, Role: "none", Groups: []string{group}})
		req, _ := http.NewRequest("POST", e.stack.IssuerURL+devstack.DevTokenPath, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+e.stack.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out devstack.DevTokenResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Token == "" {
			t.Fatalf("mint %s: %d %v", user, resp.StatusCode, err)
		}
		return out.Token
	}
	bind("e2e-runs-dev", "aiplex:tenant:development", "aiplex:runs:read", "aiplex:runs:cancel")
	bind("e2e-runs-two", "aiplex:tenant:development", "aiplex:tenant:other-tenant", "aiplex:runs:read")
	bind("e2e-runs-other", "aiplex:tenant:other-tenant", "aiplex:runs:read", "aiplex:runs:cancel")
	bind("e2e-runs-domain", "aiplex:runs:read", "aiplex:runs:cancel")
	one := mint("runs-one", "e2e-runs-dev")
	two := mint("runs-two", "e2e-runs-two")
	other := mint("runs-other", "e2e-runs-other")
	// The local issuer signs a workforce domain claim so the API must apply
	// its operator-pinned map; this caller has no explicit tenant grant.
	mapped, err := e.stack.Issuer.Mint(map[string]any{
		"sub": "runs-domain", "email": "runs-domain@other.example", "hd": "other.example",
		"groups": []string{"e2e-runs-domain"},
	}, devstack.CallerTokenTTL)
	if err != nil {
		t.Fatal(err)
	}
	for _, caller := range []struct {
		token, binding, tenant, domain string
		scopes                         []string
	}{
		{one, "e2e-runs-dev", "development", "", []string{"aiplex:runs:cancel", "aiplex:runs:read", "aiplex:tenant:development"}},
		{two, "e2e-runs-two", "", "", []string{"aiplex:runs:read", "aiplex:tenant:development", "aiplex:tenant:other-tenant"}},
		{other, "e2e-runs-other", "other-tenant", "", []string{"aiplex:runs:cancel", "aiplex:runs:read", "aiplex:tenant:other-tenant"}},
		{mapped, "e2e-runs-domain", "other-tenant", "other.example", []string{"aiplex:runs:cancel", "aiplex:runs:read"}},
	} {
		who := e.do("GET", "/api/v1/iam/whoami", "", "Authorization", "Bearer "+caller.token)
		var access models.ResolvedAccess
		if err := json.Unmarshal([]byte(who.Body), &access); err != nil || who.Status != http.StatusOK {
			t.Fatalf("resolve %s fixture: %d %s (%v)", caller.binding, who.Status, who.Body, err)
		}
		if !slices.Equal(access.MatchedBindings, []string{caller.binding}) || !slices.Equal(access.Scopes, caller.scopes) {
			t.Fatalf("%s fixture has unintended grants: bindings=%v scopes=%v", caller.binding, access.MatchedBindings, access.Scopes)
		}
		if access.TenantID != caller.tenant || access.Identity.Domain != caller.domain || (caller.domain != "" && !access.Identity.IsWorkforce) {
			t.Fatalf("%s fixture has unintended tenant: tenant=%q domain=%q workforce=%v", caller.binding, access.TenantID, access.Identity.Domain, access.Identity.IsWorkforce)
		}
	}

	for _, caller := range []struct{ name, token string }{
		{"home fallback", e.stack.Token},
		{"explicit home", one},
	} {
		t.Run(caller.name, func(t *testing.T) {
			hostile := []string{"Authorization", "Bearer " + caller.token, "X-Aiplex-Tenant", "other-tenant", "X-Tenant-Id", "other-tenant"}
			// A query filter can narrow the view to empty, never rebind it.
			r := e.do("GET", "/api/v1/runs?tenant_id=other-tenant", "", hostile...)
			runs, ok := r.JSON(t)["runs"].([]any)
			if r.Status != 200 || !ok || len(runs) != 0 {
				t.Errorf("tenant-bound list naming another tenant: %d %s", r.Status, r.Body)
			}
			if r := e.do("GET", "/api/v1/runs", "", hostile...); r.Status != 200 || strings.Contains(r.Body, "run-other") || !strings.Contains(r.Body, "run-dev") {
				t.Errorf("tenant-bound list: %d %s", r.Status, r.Body)
			}
			for _, path := range []string{"/api/v1/runs/run-other", "/api/v1/runs/run-other/events", "/api/v1/runs/run-other/operator-audit", "/events/stream?run_id=run-other"} {
				if r := e.do("GET", path, "", hostile...); r.Status != 404 {
					t.Errorf("tenant-bound GET %s: %d %s", path, r.Status, r.Body)
				}
			}
			if r := e.do("POST", "/api/v1/runs/run-other/cancel", `{"reason":"x","tenant_id":"other-tenant"}`, hostile...); r.Status != 404 {
				t.Errorf("tenant-bound cancel of another tenant's run: %d %s", r.Status, r.Body)
			}
			if r := e.do("GET", "/api/v1/runs/run-dev", "", hostile...); r.Status != 200 {
				t.Errorf("tenant-bound GET own run: %d %s", r.Status, r.Body)
			}
			// The same authorized caller reaches the missing-backend refusal
			// for its own run; a foreign run stays hidden before that check.
			if r := e.do("POST", "/api/v1/runs/run-dev/cancel", `{"reason":"test","tenant_id":"other-tenant"}`, hostile...); r.Status != http.StatusServiceUnavailable || r.JSON(t)["code"] != "TAPE_UNAVAILABLE" {
				t.Errorf("tenant-bound cancel without Tape: %d %s", r.Status, r.Body)
			}
			// A verified caller's home fallback never exposes deployment-wide
			// pipeline values, even for the local developer's admin role.
			if r := e.do("GET", "/api/v1/runs/_health", "", hostile...); r.Status != 200 || strings.Contains(r.Body, "last_ingest_at") || strings.Contains(r.Body, "tape_instances_count") || !strings.Contains(r.Body, `"has_runs":true`) || r.JSON(t)["operator_actions_available"] != false {
				t.Errorf("tenant-bound health: %d %s", r.Status, r.Body)
			}
		})
	}
	// The CLI shows the confined caller's withheld values as unknown.
	res := e.cliEnv([]string{"AIPLEX_URL=" + e.stack.APIURL, "AIPLEX_TOKEN=" + one}, "runs", "health")
	if res.Code != 0 || !regexp.MustCompile(`Last ingest:\s+unknown`).MatchString(res.Out) || !regexp.MustCompile(`Tape instances:\s+unknown`).MatchString(res.Out) ||
		!regexp.MustCompile(`Operator actions:\s+unavailable \(TAPE_URL not set\)`).MatchString(res.Out) {
		t.Errorf("aiplex runs health as a tenant-bound caller:\n%s", res)
	}
	t.Logf("aiplex runs health as a tenant-bound caller:\n%s", res.Out)

	// These routes are deployment-scoped: both explicit and domain-mapped
	// foreign callers, and identities naming two tenants, are refused before
	// reads or cancellation even when they spoof the home tenant in every input.
	for _, caller := range []struct{ name, token string }{
		{"foreign grant", other}, {"foreign domain", mapped}, {"ambiguous grants", two},
	} {
		t.Run(caller.name, func(t *testing.T) {
			headers := []string{"Authorization", "Bearer " + caller.token, "X-Aiplex-Tenant", "development", "X-Tenant-Id", "development"}
			for _, route := range []struct{ method, path string }{
				{"GET", "/api/v1/runs?tenant_id=development"},
				{"GET", "/api/v1/runs/_health?tenant_id=development"},
				{"GET", "/api/v1/runs/run-dev?tenant_id=development"},
				{"GET", "/api/v1/runs/run-other?tenant_id=development"},
				{"GET", "/api/v1/runs/run-other/events?tenant_id=development"},
				{"GET", "/api/v1/runs/run-other/operator-audit?tenant_id=development"},
				{"GET", "/events/stream?run_id=run-other&tenant_id=development"},
				{"POST", "/api/v1/runs/run-other/cancel?tenant_id=development"},
			} {
				body := ""
				if route.method == "POST" {
					body = `{"reason":"x","tenant_id":"development"}`
				}
				r := e.do(route.method, route.path, body, headers...)
				code, _ := r.JSON(t)["code"].(string)
				if r.Status != 403 || code != "DEPLOYMENT_SCOPE_REQUIRED" || strings.Contains(r.Body, "run-") || strings.Contains(r.Body, `"tenant_id"`) {
					t.Errorf("%s %s: %d %s", route.method, route.path, r.Status, r.Body)
				}
			}
		})
	}
}
