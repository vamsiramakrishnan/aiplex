package apiserver

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const portalBinding = `{"id":"portal","provider":"` + authzIssuer + `","pool_id":"people","group":"portal","role":"budget_adjuster","scopes":["aiplex:budget:adjust:tenant:third-party"]}`

func TestBudgetAdjusterNamedGrants(t *testing.T) {
	s := newAuthzServer(t)
	call := func(token, method, path, body, revision string, want int) string {
		t.Helper()
		req := authzRequest(method, "/api/v1/"+path, token, body)
		if revision != "" {
			req.Header.Set("If-Match", revision)
		}
		rec := httptest.NewRecorder()
		s.handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s as %s got %d %s, want %d", method, path, token, rec.Code, rec.Body.String(), want)
		}
		return rec.Body.String()
	}
	const worker = "group.portal"
	const path = "budgets/third-party"
	const grant = "aiplex:budget:adjust:tenant:third-party"
	const topUp = `{"scope_key":"alice","entry_id":"granted","amount":"4","expires_in_seconds":600}`
	const override = `{"scope_key":"alice","entries":[{"id":"hold","mode":"override_limit","unit":"requests","amount":"0"}]}`
	for _, bad := range []string{
		strings.Replace(portalBinding, grant, "aiplex:budget:adjust:tenant:*", 1),
		strings.Replace(portalBinding, grant, "aiplex:budget:adjust:*:third-party", 1),
		strings.Replace(portalBinding, grant, "aiplex:quota:*", 1),
		strings.Replace(portalBinding, `"`+grant+`"`, "", 1),
		strings.Replace(portalBinding, authzIssuer, "", 1),
		strings.Replace(portalBinding, "people", "", 1),
	} {
		call("admin", "POST", "iam/role-bindings", bad, "", 400)
	}
	call("admin", "POST", "iam/role-bindings", portalBinding, "", 201)
	if !strings.Contains(call(worker, "GET", "iam/roles", "", "", 200), `"budget_adjuster"`) {
		t.Fatal("role missing from discovery")
	}
	body := `{"id":"third-party","partition":"per_principal","limit":{"unit":"requests","amount":"10"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},"members":{"groups":[{"source":"` + auth.MembershipSource(authzIssuer, "people") + `","id":"everyone"}]}}`
	for _, tenant := range []string{authzHomeTenant, authzForeign} {
		if _, err := s.resources.Put(t.Context(), resources.Record{TenantID: tenant, Kind: budgets.Kind, ID: "third-party", Spec: []byte(body)}, 0); err != nil {
			t.Fatal(err)
		}
	}

	call(worker, "GET", path, "", "", 200)
	call(worker, "PUT", path+"/adjustments", override, "0", 200)
	call(worker, "POST", path+"/top-ups", topUp, "", 200)
	got := call(worker, "GET", path+"/adjustments?scope_key=alice", "", "", 200)
	if !strings.Contains(got, `"granted"`) || !strings.Contains(got, `"hold"`) {
		t.Fatal(got)
	}
	call(worker, "POST", path+"/adjustments:bulk", `{"idempotency_key":"sync-001","mode":"top_up","unit":"requests","items":[{"principal_id":"bob","amount":"3"}]}`, "", 200)
	adj := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "third-party", "principal:alice")
	call(worker, "DELETE", path+"/adjustments/"+url.PathEscape(adj), "", "2", 204)

	// A grant on an unrelated role cannot extend the portal binding.
	if err := s.store.PutRoleBinding(t.Context(), &models.RoleBinding{ID: "extra", Group: "portal", Role: models.RoleViewer, Scopes: []string{"aiplex:budget:adjust:tenant:other", "aiplex:budget:adjust:tenant:*"}}); err != nil {
		t.Fatal(err)
	}
	for _, denied := range []struct{ method, path string }{
		{"GET", "budgets"}, {"GET", "budgets/other"}, {"GET", "budgets/other/adjustments"},
		{"PUT", "budgets/other/adjustments"}, {"POST", "budgets/other/adjustments:bulk"},
		{"DELETE", "budgets/other/adjustments/" + adj}, {"POST", "budgets/other/top-ups"},
		{"PUT", path}, {"DELETE", path}, {"POST", "budgets/preview"},
		{"GET", "budgets/override-groups/third-party/adjustments"}, {"POST", "budgets/override-groups/third-party/top-ups"},
		{"PUT", "access-points/agy"}, {"GET", "iam/role-bindings"}, {"GET", "quota/policy"},
	} {
		call(worker, denied.method, denied.path, "", "", 403)
	}
	// A delegated caller with the same group grant has no privileged role.
	if err := s.store.PutRoleBinding(t.Context(), &models.RoleBinding{ID: "delegated", Group: "agents", Provider: authzIssuer, PoolID: "people", Role: "budget_adjuster", Scopes: []string{grant}}); err != nil {
		t.Fatal(err)
	}
	call("agent", "POST", path+"/top-ups", topUp, "", 403)
	// Rebinding the worker to a tenant with an identically named budget must
	// not move its budget grant. Prove the other tenant's store stays empty.
	if err := s.store.PutRoleBinding(t.Context(), &models.RoleBinding{ID: "foreign", Group: "portal", Role: models.RoleViewer, Scopes: []string{"aiplex:tenant:" + authzForeign}}); err != nil {
		t.Fatal(err)
	}
	call(worker, "GET", path, "", "", 403)
	call(worker, "POST", path+"/top-ups", topUp, "", 403)
	if rows, err := s.resources.List(t.Context(), authzForeign, budgets.KindAdjustment); err != nil || len(rows) != 0 {
		t.Fatalf("unexpected foreign writes %v, err %v", rows, err)
	}
}

func TestBudgetAdjusterBootstrap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "roles.json")
	var binding models.RoleBinding
	if err := json.Unmarshal([]byte(portalBinding), &binding); err != nil {
		t.Fatal(err)
	}
	for _, valid := range []bool{true, false} {
		if !valid {
			binding.Scopes = []string{"aiplex:budget:adjust:tenant:*"}
		}
		data, err := json.Marshal(roleBindingFile{Bindings: []models.RoleBinding{binding}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := bootstrapRoleBindings(t.Context(), registry.NewMemoryStore(), path); (err == nil) != valid {
			t.Fatalf("valid=%v, err=%v", valid, err)
		}
	}
}
