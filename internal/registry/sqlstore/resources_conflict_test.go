package sqlstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// Replicas that create or change one record at the same moment: one wins, and
// every other one gets ErrConflict, never the text of the database error.
func TestResourcePutConcurrentWriters(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, a, b *Store) {
		for i := range 25 {
			for _, expected := range []uint64{0, 1} {
				var won atomic.Int32
				var writers sync.WaitGroup
				for _, s := range []*Store{a, b, a, b} {
					writers.Go(func() {
						_, err := s.ModuleResources().Put(t.Context(), resources.Record{TenantID: "acme", Kind: "test", ID: fmt.Sprint("id-", i), Spec: json.RawMessage(`{}`)}, expected)
						switch {
						case err == nil:
							won.Add(1)
						case !errors.Is(err, resources.ErrConflict):
							t.Errorf("revision %d: %v", expected, err)
						}
					})
				}
				writers.Wait()
				if n := won.Load(); n != 1 {
					t.Fatalf("revision %d: %d writers won", expected, n)
				}
			}
		}
	})
}
