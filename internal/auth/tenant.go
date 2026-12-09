package auth

import (
	"errors"
	"fmt"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

var (
	ErrTenantRequired  = errors.New("verified tenant binding required")
	ErrInvalidTenant   = errors.New("invalid tenant binding")
	ErrAmbiguousTenant = errors.New("the verified identity names more than one tenant")
)

type TenantSource string

const (
	TenantSourceGrant      TenantSource = "grant"
	TenantSourceDomain     TenantSource = "workforce-domain"
	TenantSourceFederation TenantSource = "federation"
	TenantSourceHome       TenantSource = "home"
)

// TenantBinding records the operator-controlled source of a tenant selection.
// It is never decoded from a request header, body or token tenant claim.
type TenantBinding struct {
	ID     string
	Source TenantSource
}

// TenantPolicy is an immutable deployment policy shared by request surfaces.
// A verified explicit grant wins over a workforce-domain mapping, then an
// operator-owned federation pool binding, then home.
type TenantPolicy struct {
	home    string
	domains map[string][]string
}

func NewTenantPolicy(home, domainMap string) (*TenantPolicy, error) {
	if home != "" && !tenants.ValidID(home) {
		return nil, fmt.Errorf("%w: home tenant must be canonical", ErrInvalidTenant)
	}
	policy := &TenantPolicy{home: home, domains: map[string][]string{}}
	if strings.TrimSpace(domainMap) == "" {
		return policy, nil
	}
	for _, pair := range strings.Split(domainMap, ",") {
		domain, tenant, found := strings.Cut(pair, "=")
		domain, tenant = strings.TrimSpace(domain), strings.TrimSpace(tenant)
		if !found || !validTenantDomain(domain) || !tenants.ValidID(tenant) {
			return nil, fmt.Errorf("%w: domain map must contain domain=tenant entries", ErrInvalidTenant)
		}
		// An explicit grant wins even if this domain has conflicting mappings.
		policy.domains[domain] = append(policy.domains[domain], tenant)
	}
	return policy, nil
}

func validTenantDomain(domain string) bool {
	if domain == "" || len(domain) > 253 || strings.ContainsAny(domain, "=/\\@,\"*") {
		return false
	}
	for _, ch := range domain {
		if ch <= 0x20 || ch > 0x7e {
			return false
		}
	}
	return true
}

// TenantGrant returns the single canonical tenant named by trusted effective
// scopes. A malformed or ambiguous grant never falls through to a default.
func TenantGrant(scopes []string) (string, error) {
	var selected string
	for _, scope := range scopes {
		if !strings.HasPrefix(scope, "aiplex:tenant:") {
			continue
		}
		id := strings.TrimPrefix(scope, "aiplex:tenant:")
		if !tenants.ValidID(id) {
			return "", ErrInvalidTenant
		}
		if selected != "" && selected != id {
			return "", ErrAmbiguousTenant
		}
		selected = id
	}
	return selected, nil
}

func federationPoolTenant(poolID string) string {
	for _, prefix := range []string{"agent-federation/", "user-federation/"} {
		if id, ok := strings.CutPrefix(poolID, prefix); ok && tenants.ValidID(id) {
			return id
		}
	}
	return ""
}

func (p *TenantPolicy) Resolve(access *models.ResolvedAccess) (TenantBinding, error) {
	if p == nil || access == nil {
		return TenantBinding{}, ErrTenantRequired
	}
	grant, err := TenantGrant(access.Scopes)
	if err != nil {
		return TenantBinding{}, err
	}
	if grant != "" {
		return TenantBinding{ID: grant, Source: TenantSourceGrant}, nil
	}
	if access.Identity.IsWorkforce && access.Identity.Domain != "" {
		var selected string
		for _, id := range p.domains[access.Identity.Domain] {
			if selected != "" && selected != id {
				return TenantBinding{}, ErrAmbiguousTenant
			}
			selected = id
		}
		if selected != "" {
			return TenantBinding{ID: selected, Source: TenantSourceDomain}, nil
		}
	}
	if access.Identity.FederatedTenantID != "" {
		return TenantBinding{ID: access.Identity.FederatedTenantID, Source: TenantSourceFederation}, nil
	}
	if fedTenant := federationPoolTenant(access.Identity.PoolID); fedTenant != "" {
		return TenantBinding{ID: fedTenant, Source: TenantSourceFederation}, nil
	}
	if p.home != "" {
		return TenantBinding{ID: p.home, Source: TenantSourceHome}, nil
	}
	return TenantBinding{}, ErrTenantRequired
}
