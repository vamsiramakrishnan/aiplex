package secrets

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
)

// A request that waits for Secret Manager keeps the slot of an API call. An
// outage must leave slots to the callers who need no secret.
func TestOnlySomeRequestsWaitForSecretManager(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var down atomic.Bool
		request := func(context.Context) error {
			if down.Load() {
				return status.Error(codes.Unavailable, "private")
			}
			return nil
		}
		var failed atomic.Int32
		send := func(n int) {
			for range n {
				go func() {
					if manage(t.Context(), request) != nil {
						failed.Add(1)
					}
				}()
			}
			synctest.Wait()
		}
		const places, more = 64, 100
		down.Store(true)
		send(places + more)
		if got := failed.Load(); got != more {
			t.Fatalf("%d of %d requests failed at once, want %d", got, places+more, more)
		}
		// The others get their answer when the service is back, and their places are free again.
		down.Store(false)
		bubble.Pass(time.Minute)
		down.Store(true)
		send(places)
		if got := failed.Load(); got != more {
			t.Fatalf("%d requests failed, want %d", got, more)
		}
		bubble.Pass(time.Minute)
		if got := failed.Load(); got != more+places {
			t.Fatalf("%d requests failed in an outage of a minute, want %d", got, more+places)
		}
	})
}
