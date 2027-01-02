package api

import (
	"net/http"
	"runtime"
	"testing"
)

// A long prompt is in memory once, and once more when an alias is replaced by
// the native name. Losing the document on its way to the model gateway, or a
// decode that copies the prompt, costs at least one more.
func TestModelCallHoldsALongPromptOnce(t *testing.T) {
	const size = 900 << 10
	for _, c := range []struct {
		name, model string
		stream      bool
		copies      float64
	}{{"native name", "m", false, 1}, {"alias", "fast", false, 2}, {"alias, usage injected", "fast", true, 3}} {
		f := newRouteFixtureWithPrimary(t, drainingProvider)
		f.model(AccessPointModel{Name: c.model, Backends: backends("a/m")})
		body := longChat(c.model, size, c.stream)
		call := func() {
			if w := f.chat(body); w.Code != http.StatusOK {
				t.Fatalf("%s: %d %.300s", c.name, w.Code, w.Body)
			}
		}
		call() // fills the caches
		const calls = 8
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for range calls {
			call()
		}
		runtime.ReadMemStats(&after)
		copies := float64(after.TotalAlloc-before.TotalAlloc) / calls / float64(len(body))
		if t.Logf("%s: %.2f times the body allocated", c.name, copies); copies > c.copies+0.6 {
			t.Errorf("%s: a call allocates %.2f times its body, want about %v", c.name, copies, c.copies)
		}
	}
}
