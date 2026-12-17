package egresscallout

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package's tests when any goroutine is still running after
// they finish, so a leaked worker, ticker or connection shows up here instead
// of as a slow flake elsewhere.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
