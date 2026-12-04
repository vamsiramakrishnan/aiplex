package auth

import (
	"fmt"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

// FederatedBindingRef names the agent identity binding that verified a
// workload identity: the agent registration's client ID and the binding ID.
type FederatedBindingRef struct {
	Agent   string
	Binding string
}

// FederatedBinding returns the agent identity binding behind a verified
// workload identity. It holds every check FederatedActorMembership makes, and
// also requires the binding ID, the agent client ID and an authorized party
// equal to that client ID. Any other identity (a static-source token, a
// workforce token, another tenant's federation) fails closed.
func FederatedBinding(identity *models.WIFIdentity, tenant string, now time.Time) (FederatedBindingRef, error) {
	evidence, _, _, err := verifiedFederatedEvidence(identity, tenant, now)
	if err != nil {
		return FederatedBindingRef{}, err
	}
	if evidence.FederatedBindingID == "" || evidence.FederatedClientID == "" || identity.AuthorizedParty != evidence.FederatedClientID {
		return FederatedBindingRef{}, fmt.Errorf("identity does not carry a verified agent identity binding")
	}
	return FederatedBindingRef{Agent: evidence.FederatedClientID, Binding: evidence.FederatedBindingID}, nil
}
