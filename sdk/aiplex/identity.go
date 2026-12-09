package aiplex

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"time"
)

// Identity is the verified identity GET /api/v1/iam/whoami reports for the
// caller.
//
// PrincipalID is the canonical identifier. Email, DisplayName and Subject are
// labels, never identifiers. In a delegated call (a token with an act claim)
// PrincipalID is the subject on whose behalf the call is made, and ActorID and
// ActorSubject name the delegated actor doing the calling; both are empty
// when the call is not delegated. AuthorizedParty is the OAuth client the
// token was issued to (its azp claim), empty when the token names none.
//
// Fields the server leaves out stay empty. Fields this SDK version does not
// model (for example trusted_tags or access_levels) are kept in Extra and
// written back by MarshalJSON, so re-encoding an Identity keeps them.
type Identity struct {
	GroupsKnown     *bool    `json:"groups_known,omitempty"`
	PrincipalID     string   `json:"principal_id"`
	Subject         string   `json:"subject"`
	Email           string   `json:"email"`
	Provider        string   `json:"provider"`
	PoolID          string   `json:"pool_id"`
	Groups          []string `json:"groups"`
	ActorID         string   `json:"actor_id,omitempty"`
	IsWorkforce     bool     `json:"is_workforce"`
	ActorSubject    string   `json:"actor_subject,omitempty"`
	AuthorizedParty string   `json:"authorized_party,omitempty"`
	DisplayName     string   `json:"display_name"`
	Domain          string   `json:"domain"`
	// Extra holds fields this SDK version does not know, as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// IdentityAccess is the whoami answer: the verified identity, its roles and
// grants, and the tenant the request resolved to.
//
// TenantID is empty when the server did not report a tenant for the request
// (it could not resolve one, or it predates the field); that means unknown,
// not "no tenant". HomeTenant is the deployment's home tenant and TenancyMode
// is "single" or "multi", or empty when the API could not establish the mode
// (unknown, not single-tenant). DeploymentScoped is nil when the server did not
// report it. Fields this SDK version does not model (for example platform) are
// kept in Extra and written back by MarshalJSON.
type IdentityAccess struct {
	Identity               Identity   `json:"identity"`
	Roles                  []string   `json:"roles"`
	Scopes                 []string   `json:"scopes"`
	GroupScopes            []string   `json:"group_scopes,omitempty"`
	ManualScopes           []string   `json:"manual_scopes,omitempty"`
	MatchedBindings        []string   `json:"matched_bindings,omitempty"`
	ConfigurationRevision  int64      `json:"configuration_revision,omitempty"`
	TenantID               string     `json:"tenant_id,omitempty"`
	TenantUnresolvedReason string     `json:"tenant_unresolved_reason,omitempty"`
	HomeTenant             string     `json:"home_tenant,omitempty"`
	TokenExpiresAt         *time.Time `json:"token_expires_at,omitempty"`
	TenancyMode            string     `json:"tenancy_mode,omitempty"`
	DeploymentScoped       *bool      `json:"deployment_scoped,omitempty"`
	// Extra holds fields this SDK version does not know, as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

type identityWire Identity
type identityAccessWire IdentityAccess

var (
	identityKeys       = structJSONKeys(reflect.TypeOf(identityWire{}))
	identityAccessKeys = structJSONKeys(reflect.TypeOf(identityAccessWire{}))
)

// MarshalJSON writes the known fields and then Extra; Extra never overrides a
// known field.
func (i Identity) MarshalJSON() ([]byte, error) {
	return marshalWithExtra(identityWire(i), i.Extra, identityKeys)
}

// UnmarshalJSON reads the known fields and keeps the rest in Extra.
func (i *Identity) UnmarshalJSON(data []byte) error {
	var wire identityWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	extra, err := extraFields(data, identityKeys)
	if err != nil {
		return err
	}
	wire.Extra = extra
	*i = Identity(wire)
	return nil
}

// MarshalJSON writes the known fields and then Extra; Extra never overrides a
// known field.
func (a IdentityAccess) MarshalJSON() ([]byte, error) {
	return marshalWithExtra(identityAccessWire(a), a.Extra, identityAccessKeys)
}

// UnmarshalJSON reads the known fields and keeps the rest in Extra.
func (a *IdentityAccess) UnmarshalJSON(data []byte) error {
	var wire identityAccessWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	extra, err := extraFields(data, identityAccessKeys)
	if err != nil {
		return err
	}
	wire.Extra = extra
	*a = IdentityAccess(wire)
	return nil
}

func (c *Client) GetIdentity(ctx context.Context) (IdentityAccess, error) {
	var out IdentityAccess
	err := c.do(ctx, http.MethodGet, "/api/v1/iam/whoami", nil, &out)
	return out, err
}

var canonicalPrincipalID = regexp.MustCompile(`^principal-[a-f0-9]{64}$`)

func validatePrincipalID(id string) error {
	if !canonicalPrincipalID.MatchString(id) {
		return inputErr("canonical principal ID required; resolve it with whoami --server")
	}
	return nil
}
