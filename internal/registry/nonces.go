package registry

import (
	"context"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var _ resources.NonceStore = (*firestoreResources)(nil)

func (s *firestoreResources) ClaimOnce(ctx context.Context, tenant, namespace, nonce string, retainUntil time.Time) (bool, error) {
	key, deadline, err := resources.NonceKey(tenant, namespace, nonce, retainUntil)
	if err != nil {
		return false, err
	}
	// Create sends a single exists=false precondition. Never overwrite a
	// replay, even if the TTL worker has not yet reclaimed an expired entry.
	_, err = s.client.Collection("aiplex_nonces").Doc(key).Create(ctx, map[string]any{"expires_at": deadline})
	if status.Code(err) == codes.AlreadyExists {
		return false, nil
	}
	return err == nil, err
}
