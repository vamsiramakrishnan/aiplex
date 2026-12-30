package modelapi

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// Two surfaces that differ only in base path must each match their own
// routes. The cache key is the full pattern, so the base path is part of it.
func TestCompiledPatternsKeepSurfacesApart(t *testing.T) {
	ops, err := SelectProviderOperations(ProviderOpenAICompatible, "compat.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	surfaceAt := func(base string) Surface {
		p := Provider{ID: ProviderOpenAICompatible, BasePath: base}
		return Surface{ID: "s", Protocol: ProtocolOpenAIChat, Origin: "https://compat.example.com", Models: []string{"m"}, Operations: ops, Provider: &p}
	}
	alpha, beta := surfaceAt("/alpha"), surfaceAt("/beta")
	method := ops[0].Method
	for _, tc := range []struct {
		s    Surface
		path string
		want bool
	}{
		{alpha, "/alpha/chat/completions", true},
		{alpha, "/beta/chat/completions", false},
		{beta, "/beta/chat/completions", true},
		{beta, "/alpha/chat/completions", false},
	} {
		_, _, ok := tc.s.OperationFor(method, tc.path)
		if ok != tc.want {
			t.Errorf("base %s, path %s: matched=%v, want %v", tc.s.Provider.BasePath, tc.path, ok, tc.want)
		}
	}
}

// The cache stops growing at maxCompiledPatterns. Patterns past the cap still
// compile and match; they are just not stored.
func TestCompiledPatternsCacheIsBounded(t *testing.T) {
	compiledPatterns.Lock()
	saved := compiledPatterns.m
	compiledPatterns.m = map[string]*regexp.Regexp{}
	compiledPatterns.Unlock()
	defer func() {
		compiledPatterns.Lock()
		compiledPatterns.m = saved
		compiledPatterns.Unlock()
	}()

	for i := range maxCompiledPatterns + 10 {
		pattern := fmt.Sprintf("^/p%d$", i)
		r, err := compilePattern(pattern)
		if err != nil || !r.MatchString(pattern[1:len(pattern)-1]) {
			t.Fatalf("pattern %d: %v", i, err)
		}
	}
	compiledPatterns.RLock()
	size := len(compiledPatterns.m)
	compiledPatterns.RUnlock()
	if size != maxCompiledPatterns {
		t.Fatalf("cache size %d, want %d", size, maxCompiledPatterns)
	}
}

// A pattern that does not compile is returned as an error and is not stored.
func TestCompiledPatternsDoNotCacheErrors(t *testing.T) {
	if _, err := compilePattern("^(unclosed$"); err == nil {
		t.Fatal("expected a compile error")
	}
	compiledPatterns.RLock()
	defer compiledPatterns.RUnlock()
	if _, ok := compiledPatterns.m["^(unclosed$"]; ok {
		t.Fatal("failed pattern was cached")
	}
}

// A pattern longer than maxCachedPatternBytes compiles and matches but is not
// stored, so long tenant-set fields cannot grow the cache's memory.
func TestCompiledPatternsSkipLongPatterns(t *testing.T) {
	path := "/" + strings.Repeat("a", 600)
	pattern := "^" + path + "$"
	size := func() int {
		compiledPatterns.RLock()
		defer compiledPatterns.RUnlock()
		return len(compiledPatterns.m)
	}
	before := size()
	r, err := compilePattern(pattern)
	if err != nil || !r.MatchString(path) {
		t.Fatalf("long pattern: %v", err)
	}
	compiledPatterns.RLock()
	_, stored := compiledPatterns.m[pattern]
	compiledPatterns.RUnlock()
	if stored {
		t.Error("long pattern was cached")
	}
	if after := size(); after != before {
		t.Errorf("cache size %d, want %d", after, before)
	}
}
