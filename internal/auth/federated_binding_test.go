package auth

import (
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

func federatedBindingIdentity(now time.Time) *models.WIFIdentity {
	issuer, sub, actor := "https://workload.example", "device-1", "spiffe://aiplex.test/agents/fleet"
	pool := FederationPoolID("tenant")
	return &models.WIFIdentity{
		Provider: issuer, PoolID: pool, Subject: sub, PrincipalID: CanonicalPrincipalID(issuer, pool, sub),
		ActorSubject: actor, ActorID: CanonicalPrincipalID(issuer, pool, actor), AuthorizedParty: "fleet-devices",
		VerifiedEvidence: &models.IdentityEvidence{
			Issuer: issuer, PoolID: pool, Subject: sub, ActorSubject: actor,
			IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour), LifetimeValid: true,
			FederatedAgent: true, FederatedTenant: "tenant", FederatedBindingID: "device-1", FederatedClientID: "fleet-devices",
		},
	}
}

func TestFederatedBinding(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ref, err := FederatedBinding(federatedBindingIdentity(now), "tenant", now)
	if err != nil || ref.Agent != "fleet-devices" || ref.Binding != "device-1" {
		t.Fatalf("ref = %+v, err = %v", ref, err)
	}
	cases := map[string]func(*models.WIFIdentity){
		"workforce":         func(i *models.WIFIdentity) { i.IsWorkforce = true },
		"no evidence":       func(i *models.WIFIdentity) { i.VerifiedEvidence = nil },
		"not federated":     func(i *models.WIFIdentity) { i.VerifiedEvidence.FederatedAgent = false },
		"other tenant":      func(i *models.WIFIdentity) { i.VerifiedEvidence.FederatedTenant = "other" },
		"wrong pool":        func(i *models.WIFIdentity) { i.PoolID = "agent-federation/other"; i.VerifiedEvidence.PoolID = i.PoolID },
		"no actor":          func(i *models.WIFIdentity) { i.ActorID, i.ActorSubject = "", ""; i.VerifiedEvidence.ActorSubject = "" },
		"actor not derived": func(i *models.WIFIdentity) { i.ActorID = "principal-forged" },
		"no binding":        func(i *models.WIFIdentity) { i.VerifiedEvidence.FederatedBindingID = "" },
		"no client":         func(i *models.WIFIdentity) { i.VerifiedEvidence.FederatedClientID = "" },
		"azp differs":       func(i *models.WIFIdentity) { i.AuthorizedParty = "another-agent" },
		"expired":           func(i *models.WIFIdentity) { i.VerifiedEvidence.ExpiresAt = now.Add(-time.Second) },
		"not yet valid":     func(i *models.WIFIdentity) { i.VerifiedEvidence.IssuedAt = now.Add(time.Minute) },
		"lifetime invalid":  func(i *models.WIFIdentity) { i.VerifiedEvidence.LifetimeValid = false },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			id := federatedBindingIdentity(now)
			mutate(id)
			if ref, err := FederatedBinding(id, "tenant", now); err == nil {
				t.Fatalf("accepted: %+v", ref)
			}
		})
	}
	if _, err := FederatedBinding(nil, "tenant", now); err == nil {
		t.Fatal("nil identity accepted")
	}
	if _, err := FederatedBinding(federatedBindingIdentity(now), "", now); err == nil {
		t.Fatal("empty tenant accepted")
	}
}
