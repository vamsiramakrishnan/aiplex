package secrets

import (
	"context"
	"fmt"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// IDPrefix starts every Secret Manager secret ID the API reads or writes.
// Terraform grants the API's secret roles only on secrets with this prefix
// (variable api_secret_prefix, an IAM condition), so a secret named
// otherwise cannot be read by a deployed API.
const IDPrefix = "aiplex-"

// Manager wraps GCP Secret Manager for validating and reading secrets.
type Manager struct {
	client        *secretmanager.Client
	projectID     string
	versionPolicy *versionPolicy
	clock         SessionClock
}

// NewManager creates a Secret Manager client.
// Returns nil manager (no-op) if projectID is empty (local dev mode).
func NewManager(ctx context.Context, projectID string) (*Manager, error) {
	if projectID == "" {
		return nil, nil
	}
	client, err := secretmanager.NewClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("secret manager client: %w", err)
	}
	return &Manager{client: client, projectID: projectID}, nil
}

// Close releases the Secret Manager client resources.
func (m *Manager) Close() error {
	if m == nil || m.client == nil {
		return nil
	}
	return m.client.Close()
}

// Exists checks if a secret exists in Secret Manager.
func (m *Manager) Exists(ctx context.Context, secretID string) (bool, error) {
	if m == nil {
		return true, nil // no-op in local dev
	}
	name := fmt.Sprintf("projects/%s/secrets/%s", m.projectID, secretID)
	_, err := m.client.GetSecret(ctx, &secretmanagerpb.GetSecretRequest{Name: name})
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return false, nil
		}
		return false, fmt.Errorf("get secret metadata: %w", err)
	}
	return true, nil
}

// GetLatest reads the latest version of a secret.
func (m *Manager) GetLatest(ctx context.Context, secretID string) ([]byte, error) {
	if m == nil {
		return nil, fmt.Errorf("secret manager not configured")
	}
	data, _, err := m.access(ctx, m.latest(secretID))
	if err != nil {
		return nil, fmt.Errorf("access secret %q: %w", secretID, err)
	}
	return data, nil
}

// Create creates a new secret and adds the first version with the given data.
func (m *Manager) Create(ctx context.Context, secretID string, data []byte) error {
	if m == nil {
		return nil // no-op in local dev
	}

	// Create the secret
	name := fmt.Sprintf("projects/%s", m.projectID)
	secret, err := m.client.CreateSecret(ctx, &secretmanagerpb.CreateSecretRequest{
		Parent:   name,
		SecretId: secretID,
		Secret:   &secretmanagerpb.Secret{Replication: m.versionPolicy.replication()},
	})
	if err != nil {
		return fmt.Errorf("create secret %q: %w", secretID, err)
	}

	// Add the version
	_, err = m.client.AddSecretVersion(ctx, &secretmanagerpb.AddSecretVersionRequest{
		Parent: secret.Name,
		Payload: &secretmanagerpb.SecretPayload{
			Data: data,
		},
	})
	if err != nil {
		return fmt.Errorf("add secret version %q: %w", secretID, err)
	}
	return nil
}

// Put stores a new version in an explicitly configured Secret Manager. It never
// succeeds without persistence, including local development callers.
func (m *Manager) Put(ctx context.Context, secretID string, data []byte) error {
	_, e := m.PutVersion(ctx, secretID, data)
	return e
}

func (m *Manager) PutVersion(ctx context.Context, secretID string, data []byte) (string, error) {
	v, err := m.AppendVersion(ctx, secretID, data)
	return v.Name, err
}

// GetLatestVersion reads the most recently created version. It does not check
// where that version is stored: see DescribeVersion.
func (m *Manager) GetLatestVersion(ctx context.Context, secretID string) ([]byte, string, error) {
	if m == nil || m.client == nil {
		return nil, "", fmt.Errorf("secret manager not configured")
	}
	data, name, err := m.access(ctx, m.latest(secretID))
	if err != nil {
		return nil, "", err
	}
	ref, err := m.returnedVersion(secretID, name)
	if err != nil {
		return nil, "", fmt.Errorf("unexpected secret version response")
	}
	return data, ref, nil
}

func (m *Manager) latest(secretID string) string {
	return fmt.Sprintf("projects/%s/secrets/%s/versions/latest", m.projectID, secretID)
}
