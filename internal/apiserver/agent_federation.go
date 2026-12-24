package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

// activeFederationTenants returns a fail-closed lister of active tenant IDs
// from the platform tenant directory, plus homeTenant when set and not
// suspended in the directory.
func activeFederationTenants(store resources.Store, homeTenant string) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		if store == nil {
			if homeTenant != "" {
				return []string{homeTenant}, nil
			}
			return nil, fmt.Errorf("tenant directory store unavailable")
		}
		recs, err := store.List(ctx, tenants.PlatformNamespace, tenants.Kind)
		if err != nil {
			return nil, err
		}
		suspended := make(map[string]bool)
		active := make(map[string]bool)
		for _, rec := range recs {
			var spec tenants.Spec
			if err := json.Unmarshal(rec.Spec, &spec); err != nil {
				return nil, fmt.Errorf("corrupt tenant record %s", rec.ID)
			}
			id := spec.ID
			if id == "" {
				id = rec.ID
			}
			if !tenants.ValidID(id) {
				continue
			}
			if spec.Status == tenants.StatusSuspended {
				suspended[id] = true
				continue
			}
			active[id] = true
		}
		if homeTenant != "" && tenants.ValidID(homeTenant) && !suspended[homeTenant] {
			active[homeTenant] = true
		}
		ids := make([]string, 0, len(active))
		for id := range active {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		return ids, nil
	}
}

func singleActiveFederationTenant(store resources.Store, tenantID string) func(context.Context) ([]string, error) {
	list := activeFederationTenants(store, tenantID)
	return func(ctx context.Context) ([]string, error) {
		active, err := list(ctx)
		if err != nil {
			return nil, err
		}
		for _, id := range active {
			if id == tenantID {
				return []string{tenantID}, nil
			}
		}
		return nil, nil
	}
}

func tenantLiveChecker(list func(context.Context) ([]string, error)) func(context.Context, string) bool {
	return func(ctx context.Context, tenant string) bool {
		if tenant == "" {
			return false
		}
		active, err := list(ctx)
		if err != nil {
			return false
		}
		for _, id := range active {
			if id == tenant {
				return true
			}
		}
		return false
	}
}

// agentFederation wires cross-cloud agent identity (AgentPlex section 2).
//
// The API (presets, bindings, plans, dry-run verification) is always mounted.
// Live authentication with bindings is opt-in:
//
//	AIPLEX_AGENT_FEDERATION=enabled       turn on single-tenant live authentication (requires AIPLEX_TENANT_ID unless development mode)
//	AIPLEX_AGENT_FEDERATION=multi-tenant  turn on multi-tenant live authentication across active registered tenants
//	AIPLEX_TENANT_ID                      home tenant for single-tenant mode (also included when active in multi-tenant mode)
//	AIPLEX_AGENT_FEDERATION_AUDIENCE      optional default audience suggested by presets (falls back to AIPLEX_PUBLIC_URL)
//
// When enabled, bindings are a fallback identity source behind the statically
// configured ones, through the same WIFValidator and access resolution.
func agentFederation(cfg *config.Config, agents registry.AgentStore, store resources.Store, network endpointpolicy.Config, tenant api.TenantResolver, wif *auth.WIFValidator) (*api.AgentFederationHandler, error) {
	if network.AllowLoopback && !cfg.DevelopmentMode {
		return nil, fmt.Errorf("loopback JWKS endpoints require development mode")
	}
	homeTenant := cfg.TenantID
	if homeTenant == "" && cfg.DevelopmentMode {
		homeTenant = "development"
	}
	keys := auth.NewJWKSKeyResolver(network)
	engine := &agentfederation.Engine{Keys: keys, Agents: api.AgentLookupForTenant(agents, homeTenant)}
	bindings := agentfederation.NewStore(store)
	audience := strings.TrimSpace(os.Getenv("AIPLEX_AGENT_FEDERATION_AUDIENCE"))
	if audience == "" {
		audience = strings.TrimSuffix(cfg.PublicURL, "/")
	}
	handler := &api.AgentFederationHandler{Bindings: bindings, Agents: agents, Engine: engine, Tenant: tenant, HomeTenant: homeTenant, DefaultAudience: audience, PublicURL: cfg.PublicURL}
	handler.ValidateJWKS = func(raw string) error {
		u, err := url.Parse(raw)
		if err != nil {
			return err
		}
		policy := network
		policy.AllowedOrigins = []string{u.Scheme + "://" + u.Host}
		p, err := endpointpolicy.New(policy)
		if err != nil {
			return err
		}
		return p.ValidateURL(raw)
	}
	switch mode := strings.TrimSpace(os.Getenv("AIPLEX_AGENT_FEDERATION")); mode {
	case "", "disabled":
	case "enabled":
		if cfg.TenantID != "" {
			tenantsFn := singleActiveFederationTenant(store, cfg.TenantID)
			wif.WithFederation(&auth.AgentFederation{Tenants: tenantsFn, Bindings: bindings, Engine: engine})
			handler.LiveEnabled = true
			handler.LiveForTenant = tenantLiveChecker(tenantsFn)
			break
		}
		if cfg.DevelopmentMode {
			tenantsFn := activeFederationTenants(store, "development")
			wif.WithFederation(&auth.AgentFederation{Tenants: tenantsFn, Bindings: bindings, Engine: engine})
			handler.LiveEnabled = true
			handler.LiveForTenant = tenantLiveChecker(tenantsFn)
			break
		}
		return nil, fmt.Errorf("AIPLEX_AGENT_FEDERATION=enabled requires AIPLEX_TENANT_ID (or use AIPLEX_AGENT_FEDERATION=multi-tenant)")
	case "multi-tenant":
		tenantsFn := activeFederationTenants(store, homeTenant)
		wif.WithFederation(&auth.AgentFederation{Tenants: tenantsFn, Bindings: bindings, Engine: engine})
		handler.LiveEnabled = true
		handler.LiveForTenant = tenantLiveChecker(tenantsFn)
	default:
		return nil, fmt.Errorf("AIPLEX_AGENT_FEDERATION must be enabled, multi-tenant, or disabled")
	}
	return handler, nil
}
