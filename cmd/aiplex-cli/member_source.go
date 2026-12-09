package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// memberSource is the identity provider and principal pool that group and
// user members named on the command line are qualified with.
//
// The server qualifies a verified caller's groups with
// auth.MembershipSource(identity.Provider, identity.PoolID) and derives its
// principal ID as auth.CanonicalPrincipalID(identity.Provider,
// identity.PoolID, subject). For a user of a configured user identity
// provider, identity.Provider is the provider's issuer and identity.PoolID is
// the pool GET /api/v1/identity/user-providers/{id} reports as principal_pool.
// Without --group-provider the CLI uses the caller's own identity (whoami).
type memberSource struct {
	issuer, pool string
	// providerID is the user identity provider named with --group-provider;
	// empty for the caller's own identity provider.
	providerID   string
	subjectClaim string
	disabled     bool
}

func (s memberSource) group(id string) quotaplex.GroupRef {
	return quotaplex.GroupRef{Source: auth.MembershipSource(s.issuer, s.pool), ID: id}
}

func (s memberSource) principal(subject string) string {
	return auth.CanonicalPrincipalID(s.issuer, s.pool, subject)
}

// note says which identity provider and pool the members were resolved
// against, for human output.
func (s memberSource) note(what string) string {
	if s.providerID == "" {
		return fmt.Sprintf("%s resolved against your own identity provider %s (pool %s); use --group-provider <user-provider-id> for another.", what, s.issuer, s.pool)
	}
	note := fmt.Sprintf("%s resolved against user identity provider %s (issuer %s, pool %s).", what, s.providerID, s.issuer, s.pool)
	if s.disabled {
		note += " The provider is disabled: its users cannot sign in until it is enabled."
	}
	return note
}

// groupProviderHelp is the help text of --group-provider.
const groupProviderHelp = "User identity provider ID the group and user members belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with"

// providerShadowedBy reports whether a user identity provider carries a
// non-empty shadowed_by marker (H17). The server may send either an object
// ({"issuer","audience","pool_id"}) or a non-empty string ("static-source").
// Any non-null, non-empty value fails closed.
func providerShadowedBy(p *aiplex.UserIdentityProvider) (string, bool) {
	if p == nil || p.Extra == nil {
		return "", false
	}
	raw, ok := p.Extra["shadowed_by"]
	if !ok {
		return "", false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("false")) {
		return "", false
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			s = strings.TrimSpace(s)
			return s, s != ""
		}
	}
	if trimmed[0] == '{' {
		var obj map[string]any
		if err := json.Unmarshal(trimmed, &obj); err == nil {
			if len(obj) == 0 {
				return "", false
			}
			var view struct {
				Issuer   string `json:"issuer"`
				Audience string `json:"audience"`
				PoolID   string `json:"pool_id"`
			}
			if json.Unmarshal(trimmed, &view) == nil {
				var parts []string
				if view.PoolID != "" {
					parts = append(parts, "pool "+view.PoolID)
				}
				if view.Issuer != "" {
					parts = append(parts, "issuer "+view.Issuer)
				}
				if view.Audience != "" {
					parts = append(parts, "audience "+view.Audience)
				}
				if len(parts) > 0 {
					return "static identity source (" + strings.Join(parts, ", ") + ")", true
				}
			}
		}
	}
	return string(trimmed), true
}

// resolveMemberSource finds the issuer and pool to qualify members with:
// those of the user identity provider providerID, or, when it is empty, the
// signed-in caller's own. flags names the member flags for error messages.
// A provider that does not exist is a not-found error, returned before any
// write. A provider shadowed by a static identity source (H17) is refused
// before any write so no rule is written against an unreachable pool.
func resolveMemberSource(ctx context.Context, c *aiplex.Client, providerID, flags string) (memberSource, error) {
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if providerID == "" {
		me, err := c.GetIdentity(lctx)
		if err != nil {
			return memberSource{}, fmt.Errorf("resolve your identity provider for %s: %w", flags, err)
		}
		return memberSource{issuer: me.Identity.Provider, pool: me.Identity.PoolID}, nil
	}
	p, err := c.GetUserIdentityProvider(lctx, providerID)
	if err != nil {
		// An ID the SDK refuses to send names no provider either.
		var apiErr *aiplex.Error
		var inputErr *aiplex.InputError
		if errors.As(err, &inputErr) || errors.As(err, &apiErr) && apiErr.StatusCode == 404 {
			return memberSource{}, &cliError{msg: fmt.Sprintf("--group-provider: user identity provider %q not found", providerID), code: exitNotFound, err: err,
				hints: []string{"List them with: aiplex identity user-providers list", "Nothing was changed."}}
		}
		return memberSource{}, fmt.Errorf("read user identity provider %q for --group-provider: %w", providerID, err)
	}
	// Fail closed (H17): a provider shadowed by a static identity source never
	// verifies tokens at runtime, so its advertised principal_pool is wrong.
	if by, shadowed := providerShadowedBy(p); shadowed {
		return memberSource{}, &cliError{
			msg:  fmt.Sprintf("--group-provider: user identity provider %q is shadowed by %s", providerID, by),
			code: exitConflict,
			hints: []string{
				"A static identity source takes precedence over this provider, so tokens for its issuer do not get this provider's principal pool.",
				"Resolve the overlap or choose a non-shadowed provider. Nothing was changed.",
			},
		}
	}
	// Fail closed: without both values the source and principal IDs cannot be
	// derived as the server derives them.
	if p.Issuer == "" || p.PrincipalPool == "" {
		return memberSource{}, fmt.Errorf("user identity provider %q: the API did not report its issuer and principal pool, so its groups and users cannot be qualified; nothing was changed", providerID)
	}
	return memberSource{issuer: p.Issuer, pool: p.PrincipalPool, providerID: providerID, subjectClaim: p.SubjectClaim, disabled: p.Disabled}, nil
}
