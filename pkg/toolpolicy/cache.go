package toolpolicy

import (
	"crypto/sha256"
	"encoding/json"

	lru "github.com/hashicorp/golang-lru/v2"
)

const maxCached = 256

// cache holds compiled rule sets by content digest, evicting the least
// recently used.
var cache = func() *lru.Cache[[32]byte, *Set] {
	c, err := lru.New[[32]byte, *Set](maxCached)
	if err != nil {
		panic(err) // maxCached is a positive constant
	}
	return c
}()

// CompileCached is Compile with a bounded cache keyed by the rules' content,
// so a hot connection does not recompile its rules on every call. Only
// successful compilations are cached. The returned Set is safe for concurrent
// use.
func CompileCached(rules []Rule) (*Set, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	encoded, err := json.Marshal(rules)
	if err != nil {
		return nil, &CompileError{Err: err}
	}
	key := sha256.Sum256(encoded)
	if set, ok := cache.Get(key); ok {
		return set, nil
	}
	set, err := Compile(rules)
	if err != nil {
		return nil, err
	}
	cache.Add(key, set)
	return set, nil
}
