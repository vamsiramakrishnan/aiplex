package main

import (
	"context"
	"errors"
	"fmt"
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

// resolveMemberSource finds the issuer and pool to qualify members with:
// those of the user identity provider providerID, or, when it is empty, the
// signed-in caller's own. flags names the member flags for error messages.
// A provider that does not exist is a not-found error, returned before any
// write.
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
	// Fail closed: without both values the source and principal IDs cannot be
	// derived as the server derives them.
	if p.Issuer == "" || p.PrincipalPool == "" {
		return memberSource{}, fmt.Errorf("user identity provider %q: the API did not report its issuer and principal pool, so its groups and users cannot be qualified; nothing was changed", providerID)
	}
	return memberSource{issuer: p.Issuer, pool: p.PrincipalPool, providerID: providerID, subjectClaim: p.SubjectClaim, disabled: p.Disabled}, nil
}
