package registry

import (
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/noncetest"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestFirestoreNonceClaims(t *testing.T) {
	store, backend := parityWireFixture(t)
	noncetest.Check(t, store.ModuleResources(), store.ModuleResources())
	until := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	claims := store.ModuleResources().(resources.NonceStore)
	if ok, err := claims.ClaimOnce(t.Context(), "acme", "baic", "opaque", until); err != nil || !ok {
		t.Fatal(ok, err)
	}
	key, _, err := resources.NonceKey("acme", "baic", "opaque", until)
	if err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	for name, doc := range backend.documents {
		if strings.HasSuffix(name, "/documents/aiplex_nonces/"+key) {
			if len(doc.Fields) != 1 || !doc.Fields["expires_at"].GetTimestampValue().AsTime().Equal(until) {
				t.Fatalf("expected only a TTL timestamp: %v", doc.Fields)
			}
			return
		}
	}
	t.Fatal("no replay document under dedicated TTL collection")
}

func TestQuotaEmulatorProcessNonces(t *testing.T) {
	first, second, _ := quotaEmulatorStores(t)
	noncetest.Check(t, first.ModuleResources(), second.ModuleResources())
}
