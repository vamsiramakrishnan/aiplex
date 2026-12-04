package auth

import (
	"slices"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

// IdentityGroupView is an owned, source-qualified group view for authorization.
// It never contains groups from a separate quota membership authority.
type IdentityGroupView struct {
	Source string
	IDs    []string
}

// VerifiedIdentityGroups checks the same group evidence for IAM, access points
// and default quota membership. Missing, altered or expired evidence is unknown,
// not an authoritative empty membership. Credential lifetime requirements beyond
// expiry (for example quota's mandatory iat) remain with their consumer.
//
// Trusted adapters that construct an evidence-free identity retain their existing
// explicit Groups/GroupsKnown behavior. Production credential verification always
// supplies VerifiedEvidence; a JSON request cannot populate it or this context.
func VerifiedIdentityGroups(identity *models.WIFIdentity, now time.Time) (IdentityGroupView, bool) {
	if identity == nil || now.IsZero() || !identity.HasKnownGroups() {
		return IdentityGroupView{}, false
	}
	groups, valid := membershipGroups(identity.Groups)
	if !valid {
		return IdentityGroupView{}, false
	}
	if evidence := identity.VerifiedEvidence; evidence != nil {
		if evidence.Issuer == "" || evidence.PoolID == "" || evidence.Subject == "" ||
			evidence.Issuer != identity.Provider || evidence.PoolID != identity.PoolID || evidence.Subject != identity.Subject ||
			identity.PrincipalID != CanonicalPrincipalID(evidence.Issuer, evidence.PoolID, evidence.Subject) ||
			!slices.Equal(groups, evidence.Groups) || evidence.ExpiresAt.IsZero() || !evidence.ExpiresAt.After(now) {
			return IdentityGroupView{}, false
		}
		if !evidence.CredentialExpiresAt.IsZero() && !evidence.CredentialExpiresAt.After(now) {
			return IdentityGroupView{}, false
		}
		if !evidence.GroupsObservedAt.IsZero() || !evidence.GroupsExpiresAt.IsZero() {
			if evidence.GroupsObservedAt.IsZero() || evidence.GroupsObservedAt.After(now) ||
				!evidence.GroupsExpiresAt.After(evidence.GroupsObservedAt) || !evidence.GroupsExpiresAt.After(now) {
				return IdentityGroupView{}, false
			}
		}
	}
	return IdentityGroupView{Source: MembershipSource(identity.Provider, identity.PoolID), IDs: groups}, true
}
