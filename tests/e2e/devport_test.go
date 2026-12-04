//go:build e2e

package e2e

import (
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

// detachDev runs start with a free port until `aiplex dev --detach` starts. The
// test chooses the port and a separate aiplex process binds it, so another
// process can take the port in between; only that failure is retried, with a
// new port, at most three times. It returns the port that worked and the
// command's output.
func detachDev(t *testing.T, start func(port int) (out string, ok bool)) (int, string) {
	t.Helper()
	for attempt := 1; ; attempt++ {
		port, err := devstack.FreePort()
		if err != nil {
			t.Fatal(err)
		}
		out, ok := start(port)
		if ok {
			return port, out
		}
		if attempt == 3 || !strings.Contains(out, "is already in use") {
			t.Fatalf("dev --detach on port %d: %s", port, out)
		}
		t.Logf("port %d was taken before aiplex dev bound it; trying another", port)
	}
}
