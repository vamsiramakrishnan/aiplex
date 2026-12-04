package api

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	fleetAgent       = "fleet-devices"
	fleetBindIssuer  = "https://workload.example"
	fleetAgentActor  = "spiffe://aiplex.test/agents/fleet-devices"
	fleetBindingMark = "device-%04d"
)

// fleetBindingID is the binding ID (and external subject) of device number n.
func fleetBindingID(n int) string { return fmt.Sprintf(fleetBindingMark, n) }

// fleetDevicePrincipal is the principal an enrollment of binding n derives in
// the tenant.
func fleetDevicePrincipal(tenant string, n int) string {
	return auth.CanonicalPrincipalID(fleetBindIssuer, auth.FederationPoolID(tenant), fleetBindingID(n))
}

// seedFleetBinding stores agent identity binding n for the tenant.
func seedFleetBinding(t *testing.T, store resources.Store, tenant string, n int, mutate func(*agentfederation.Binding)) {
	t.Helper()
	b := agentfederation.Binding{ID: fleetBindingID(n), ClientID: fleetAgent, Preset: "oidc"}
	b.Issuer, b.Subject = fleetBindIssuer, fleetBindingID(n)
	if mutate != nil {
		mutate(&b)
	}
	if _, err := agentfederation.NewStore(store).Put(context.Background(), tenant, b, 0); err != nil {
		t.Fatal(err)
	}
}

// fleetBoundDevice is the caller a device presents with agent identity
// binding n of the tenant: verified federation evidence, the agent
// registration as actor, and a lifetime that covers any test clock.
func fleetBoundDevice(tenant string, n int) fleetCaller {
	pool := auth.FederationPoolID(tenant)
	sub := fleetBindingID(n)
	id := &models.WIFIdentity{
		PrincipalID: auth.CanonicalPrincipalID(fleetBindIssuer, pool, sub), Subject: sub, Provider: fleetBindIssuer, PoolID: pool,
		ActorSubject: fleetAgentActor, ActorID: auth.CanonicalPrincipalID(fleetBindIssuer, pool, fleetAgentActor),
		AuthorizedParty: fleetAgent,
		VerifiedEvidence: &models.IdentityEvidence{
			Issuer: fleetBindIssuer, PoolID: pool, Subject: sub, ActorSubject: fleetAgentActor,
			IssuedAt: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), ExpiresAt: time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC), LifetimeValid: true,
			FederatedAgent: true, FederatedTenant: tenant, FederatedBindingID: fleetBindingID(n), FederatedClientID: fleetAgent,
		},
	}
	return fleetCaller{tenant: tenant, identity: id, access: &models.ResolvedAccess{Identity: *id, Roles: []models.IAMRole{models.RoleViewer}}}
}

// storedDevice reads the enrolled device record of binding n.
func (f *fleetFx) storedDevice(tenant string, n int) (fleet.Device, resources.Record) {
	f.t.Helper()
	rec, err := f.store.Get(context.Background(), tenant, fleet.KindDevice, fleet.DeviceID(tenant, fleetDevicePrincipal(tenant, n)))
	if err != nil {
		f.t.Fatal(err)
	}
	var d fleet.Device
	if err := json.Unmarshal(rec.Spec, &d); err != nil {
		f.t.Fatal(err)
	}
	return d, rec
}

// evidenceExists reports whether the evidence record of the enrollment exists.
func (f *fleetFx) evidenceExists(tenant string, d fleet.Device) bool {
	_, err := f.store.Get(context.Background(), tenant, fleet.KindEvidence, fleet.EvidenceID(d.ID, d.EnrollmentID))
	return err == nil
}

// evidenceCount counts the tenant's evidence records.
func (f *fleetFx) evidenceCount(tenant string) int {
	f.t.Helper()
	recs, err := f.store.List(context.Background(), tenant, fleet.KindEvidence)
	if err != nil {
		f.t.Fatal(err)
	}
	return len(recs)
}
