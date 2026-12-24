package secrets

import (
	"testing"
	"time"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
)

// NewTestManager returns a Manager that uses client, for tests of its callers.
func NewTestManager(client *secretmanager.Client, projectID string) *Manager {
	return &Manager{client: client, projectID: projectID}
}

// FastRetries shortens the waits between repeated management requests.
func FastRetries(t testing.TB) {
	saved := managementRetry
	managementRetry.Backoff = retry.Backoff{Base: time.Millisecond, Max: 2 * time.Millisecond}
	t.Cleanup(func() { managementRetry = saved })
}
