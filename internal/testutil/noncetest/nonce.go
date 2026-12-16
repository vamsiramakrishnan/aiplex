// Package noncetest checks shared single-use storage across registry backends.
package noncetest

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// Check races two adapters for one nonce. Their backing database must be fresh.
func Check(t *testing.T, first, second resources.Store) {
	t.Helper()
	clients := [2]resources.NonceStore{first.(resources.NonceStore), second.(resources.NonceStore)}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	until := time.Now().Add(time.Minute)
	var wins atomic.Int32
	var group sync.WaitGroup
	start := make(chan struct{})
	for i := range 12 {
		group.Go(func() {
			<-start
			ok, err := clients[i%2].ClaimOnce(ctx, "acme", "baic", "same", until)
			if err != nil {
				t.Error(err)
			}
			if ok {
				wins.Add(1)
			}
		})
	}
	close(start)
	group.Wait()
	if wins.Load() != 1 {
		t.Fatalf("got %d successful claims for one nonce", wins.Load())
	}
	for _, params := range [][3]string{{"other", "baic", "same"}, {"acme", "other", "same"}, {"acme", "baic", "new"}} {
		if ok, err := clients[0].ClaimOnce(ctx, params[0], params[1], params[2], until); err != nil || !ok {
			t.Fatalf("independent claim %q: ok=%t err=%v", params, ok, err)
		}
	}
	cancel()
	if ok, err := clients[1].ClaimOnce(ctx, "acme", "baic", "cancelled", until); err == nil || ok {
		t.Fatalf("cancelled claim: ok=%t err=%v", ok, err)
	}
}
