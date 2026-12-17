package auth

import (
	"fmt"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
)

// The resolver keeps one verifier per trust, up to maxResolvedVerifiers, and
// drops the least recently used one first.
func TestJWKSKeyResolverKeepsRecentlyUsedVerifiers(t *testing.T) {
	k := NewJWKSKeyResolver(endpointpolicy.Config{})
	resolve := func(i int) any {
		t.Helper()
		v, err := k.ForTrust(fmt.Sprintf("https://issuer-%d.example", i), "aud", fmt.Sprintf("https://keys-%d.example/jwks", i))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	first, second := resolve(0), resolve(1)
	if resolve(0) != first {
		t.Fatal("a cached trust built a second verifier")
	}
	for i := 2; i < maxResolvedVerifiers; i++ {
		resolve(i)
	}
	resolve(0) // most recently used
	resolve(maxResolvedVerifiers)
	if resolve(0) != first {
		t.Fatal("a recently used verifier was dropped")
	}
	if resolve(1) == second {
		t.Fatal("the least recently used verifier was kept past the bound")
	}
	if n := k.cache.Len(); n != maxResolvedVerifiers {
		t.Fatalf("resolver holds %d verifiers", n)
	}
}
