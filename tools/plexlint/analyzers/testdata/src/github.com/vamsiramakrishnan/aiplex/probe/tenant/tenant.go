package tenant

import (
	web "net/http"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
)

type identity struct{ TenantID string }

type cache struct{}

func (cache) Get(string) string { return "" }

func scope(tenantID string) {}

func direct(r *web.Request, verified string) {
	tenant := strings.TrimSpace(r.Header.Get("X-Tenant")) // want `TENANT001 derive the tenant from verified identity instead of HTTP input`
	i := identity{TenantID: r.URL.Query().Get("t")}       // want `TENANT001`
	i.TenantID = r.FormValue("id")                        // want `TENANT001`
	scope(r.PathValue("tenant"))                          // want `TENANT001`
	_ = auth.TenantBinding{ID: r.PostFormValue("id")}     // want `TENANT001`
	b := &auth.TenantBinding{}
	b.ID = strings.ToLower(r.Header.Get("X-Scope")) // want `TENANT001`
	tenant = cache{}.Get("tenant")
	filter := r.URL.Query().Get("tenant_id")
	if tenant == filter {
		scope(i.TenantID)
	}
	scope(verified)
}

func aliases(r *web.Request, verified string) {
	header := r.Header.Get
	value := header("X-Scope")
	var candidate = strings.TrimSpace(value)
	scope(candidate) // want `TENANT001`
	key, other := r.PathValue("key"), verified
	_ = auth.TenantBinding{ID: key} // want `TENANT001`
	scope(other)
	raw := r.FormValue("id")
	raw = verified
	scope(raw)
	alias := r.Header.Get("scope")
	{
		alias := verified
		scope(alias)
	}
	scope(alias) // want `TENANT001`
}
