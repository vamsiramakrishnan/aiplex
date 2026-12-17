package accesspolicy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	lru "github.com/hashicorp/golang-lru/v2"
)

const compileCacheCapacity = 256

// defaultCompileCache holds compiled policies by content digest. Only
// successful compilations are kept; the least recently used is evicted.
var defaultCompileCache = mustCompileCache(compileCacheCapacity)

func mustCompileCache(capacity int) *lru.Cache[string, *CompiledPolicy] {
	c, err := lru.New[string, *CompiledPolicy](capacity)
	if err != nil {
		panic(err) // capacity is a positive constant
	}
	return c
}

// CompileCached validates and compiles p, reusing a bounded 256-entry LRU cache
// keyed by the SHA-256 digest of p's canonical JSON serialization.
func CompileCached(p Policy) (*CompiledPolicy, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return CompilePolicy(p)
	}
	sum := sha256.Sum256(raw)
	key := hex.EncodeToString(sum[:])

	if cp, ok := defaultCompileCache.Get(key); ok {
		return cp, nil
	}
	cp, err := CompilePolicy(p)
	if err != nil {
		return nil, err
	}
	// A concurrent compile of the same policy may have stored first; keep it.
	if prior, ok, _ := defaultCompileCache.PeekOrAdd(key, cp); ok {
		return prior, nil
	}
	return cp, nil
}
