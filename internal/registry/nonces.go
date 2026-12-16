package registry

import (
	"context"
	"time"

	"github.com/googleapis/gax-go/v2"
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
	// Concurrent creates of the same document can abort on lock contention.
	// Retry only that condition, always with the original absence precondition
	// and expiry. Never turn an uncertain commit into a successful claim.
	doc := s.client.Collection("aiplex_nonces").Doc(key)
	data := map[string]any{"expires_at": deadline}
	backoff := gax.Backoff{Initial: 10 * time.Millisecond, Max: 80 * time.Millisecond, Multiplier: 2}
	const maxAttempts = 5
	for attempt := 1; ; attempt++ {
		_, err = doc.Create(ctx, data)
		switch status.Code(err) {
		case codes.AlreadyExists:
			return false, nil
		case codes.Aborted:
			if attempt == maxAttempts {
				return false, err
			}
			if err := gax.Sleep(ctx, backoff.Pause()); err != nil {
				return false, err
			}
		default:
			return err == nil, err
		}
	}
}
