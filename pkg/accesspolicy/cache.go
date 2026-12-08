package accesspolicy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
)

const compileCacheCapacity = 256

var defaultCompileCache = newCompileCache(compileCacheCapacity)

type compileCache struct {
	mu      sync.Mutex
	cap     int
	entries map[string]*CompiledPolicy
	order   []string
}

func newCompileCache(capacity int) *compileCache {
	if capacity <= 0 {
		capacity = compileCacheCapacity
	}
	return &compileCache{
		cap:     capacity,
		entries: make(map[string]*CompiledPolicy, capacity),
		order:   make([]string, 0, capacity),
	}
}

// CompileCached validates and compiles p, reusing a bounded 256-entry FIFO cache
// keyed by the SHA-256 digest of p's canonical JSON serialization.
func CompileCached(p Policy) (*CompiledPolicy, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return CompilePolicy(p)
	}
	sum := sha256.Sum256(raw)
	key := hex.EncodeToString(sum[:])

	if cp := defaultCompileCache.get(key); cp != nil {
		return cp, nil
	}
	cp, err := CompilePolicy(p)
	if err != nil {
		return nil, err
	}
	defaultCompileCache.put(key, cp)
	return cp, nil
}

func (c *compileCache) get(key string) *CompiledPolicy {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries[key]
}

func (c *compileCache) put(key string, cp *CompiledPolicy) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; exists {
		return
	}
	for len(c.order) >= c.cap {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, oldest)
	}
	c.entries[key] = cp
	c.order = append(c.order, key)
}
