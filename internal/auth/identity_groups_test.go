package auth

import (
	"context"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

func groupEvidenceIdentity(now time.Time) *models.WIFIdentity {
	const issuer, pool, subject = "https://groups.example", "people", "alice"
	return &models.WIFIdentity{
		PrincipalID: CanonicalPrincipalID(issuer, pool, subject), Subject: subject,
		Provider: issuer, PoolID: pool, IsWorkforce: true, Groups: []string{"employees"},
		VerifiedEvidence: &models.IdentityEvidence{
			Issuer: issuer, PoolID: pool, Subject: subject,
			IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour), LifetimeValid: true,
			GroupsPresent: true, GroupsValid: true, Groups: []string{"employees"},
		},
	}
}

func TestRoleBindingsRejectModifiedOrExpiredGroupEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*models.WIFIdentity)
	}{
		{"modified public groups", func(id *models.WIFIdentity) { id.Groups = []string{"admins"} }},
		{"expired directory view", func(id *models.WIFIdentity) {
			id.Groups = []string{"admins"}
			id.VerifiedEvidence.Groups = []string{"admins"}
			id.VerifiedEvidence.GroupsObservedAt = time.Now().Add(-time.Hour)
			id.VerifiedEvidence.GroupsExpiresAt = time.Now().Add(-time.Minute)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity := groupEvidenceIdentity(time.Now())
			tc.change(identity)
			store := &bindingStore{bindings: []models.RoleBinding{{ID: "admins", Group: "admins", Role: models.RoleAdmin}}}
			validator := NewWIFValidator(store, WIFConfig{})
			access, err := validator.ResolveAccess(context.Background(), identity)
			if err != nil {
				t.Fatal(err)
			}
			if len(access.Roles) != 0 || len(access.GroupScopes) != 0 || len(access.MatchedBindings) != 0 {
				t.Fatalf("untrusted group view granted roles: %+v", access)
			}
			if _, err := PrincipalMembership(identity, "tenant", time.Now()); err == nil {
				t.Fatal("quota accepted the rejected group view")
			}
		})
	}
}

func TestVerifiedIdentityGroupsChecksEvidenceAndReturnsOwnedView(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		change func(*models.WIFIdentity)
	}{
		{"unknown groups", func(id *models.WIFIdentity) { id.VerifiedEvidence.GroupsPresent = false }},
		{"malformed groups", func(id *models.WIFIdentity) { id.VerifiedEvidence.GroupsValid = false }},
		{"changed issuer", func(id *models.WIFIdentity) { id.Provider = "https://other.example" }},
		{"changed pool", func(id *models.WIFIdentity) { id.PoolID = "other" }},
		{"changed principal", func(id *models.WIFIdentity) { id.PrincipalID = "principal-other" }},
		{"expired credential", func(id *models.WIFIdentity) { id.VerifiedEvidence.ExpiresAt = now }},
		{"expired proof of possession", func(id *models.WIFIdentity) { id.VerifiedEvidence.CredentialExpiresAt = now }},
		{"future directory observation", func(id *models.WIFIdentity) {
			id.VerifiedEvidence.GroupsObservedAt = now.Add(time.Minute)
			id.VerifiedEvidence.GroupsExpiresAt = now.Add(2 * time.Minute)
		}},
		{"partial directory proof", func(id *models.WIFIdentity) { id.VerifiedEvidence.GroupsExpiresAt = now.Add(time.Minute) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity := groupEvidenceIdentity(now)
			tc.change(identity)
			if view, known := VerifiedIdentityGroups(identity, now); known || len(view.IDs) != 0 || view.Source != "" {
				t.Fatalf("accepted invalid evidence: %+v known=%v", view, known)
			}
		})
	}
	identity := groupEvidenceIdentity(now)
	view, known := VerifiedIdentityGroups(identity, now)
	if !known || view.Source != MembershipSource(identity.Provider, identity.PoolID) || len(view.IDs) != 1 {
		t.Fatalf("valid source-qualified view refused: %+v %v", view, known)
	}
	view.IDs[0] = "modified-copy"
	if identity.Groups[0] != "employees" || identity.VerifiedEvidence.Groups[0] != "employees" {
		t.Fatal("returned group view aliases identity evidence")
	}
}

func TestVerifiedIdentityGroupsPreservesExplicitCompatibility(t *testing.T) {
	now := time.Now()
	identity := groupEvidenceIdentity(now)
	identity.VerifiedEvidence.IssuedAt = time.Time{}
	identity.VerifiedEvidence.LifetimeValid = false
	if _, known := VerifiedIdentityGroups(identity, now); !known {
		t.Fatal("ordinary group authorization unexpectedly required quota's iat evidence")
	}
	if _, err := PrincipalMembership(identity, "tenant", now); err == nil {
		t.Fatal("quota lost its stricter lifetime evidence requirement")
	}
	identity.VerifiedEvidence = nil
	if _, known := VerifiedIdentityGroups(identity, now); !known {
		t.Fatal("trusted evidence-free adapter lost its explicit group view")
	}
	identity.Groups = nil
	if _, known := VerifiedIdentityGroups(identity, now); known {
		t.Fatal("missing group view became a verified empty view")
	}
	identity.Groups = []string{}
	if _, known := VerifiedIdentityGroups(identity, now); !known {
		t.Fatal("explicitly empty group view became unavailable")
	}
}

func TestExternalQuotaGroupsNeverGrantIAMAuthority(t *testing.T) {
	now := time.Now()
	identity := groupEvidenceIdentity(now)
	resolver, err := NewDirectoryMembershipResolver(&quotaAuthority{}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	subject, err := resolver.ResolveQuotaSubject(context.Background(), "tenant", identity, "principal", now)
	if err != nil || len(subject.Membership.Groups) != 1 || subject.Membership.Groups[0].ID != "quota-group" {
		t.Fatalf("external quota authority not applied: %+v %v", subject, err)
	}
	validator := NewWIFValidator(&bindingStore{bindings: []models.RoleBinding{{
		ID: "quota-admin", Group: "quota-group", Provider: identity.Provider, PoolID: identity.PoolID,
		Role: models.RoleAdmin, Scopes: []string{"aiplex:tenant:privileged", "llm:model:*"},
	}}}, WIFConfig{Now: func() time.Time { return now }})
	access, err := validator.ResolveAccess(context.Background(), identity)
	if err != nil || len(access.Roles) != 0 || len(access.Scopes) != 0 {
		t.Fatalf("quota-only membership became IAM authority: %+v %v", access, err)
	}
	view, known := VerifiedIdentityGroups(identity, now)
	if !known || view.Source != MembershipSource(identity.Provider, identity.PoolID) || len(view.IDs) != 1 || view.IDs[0] != "employees" {
		t.Fatalf("external quota authority changed the IAM/AP group view: %+v %v", view, known)
	}
}
