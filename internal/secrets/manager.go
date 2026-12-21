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
	name := fmt.Sprintf("projects/%s/secrets/%s/versions/latest", m.projectID, secretID)
	result, err := m.client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: name})
	if err != nil {
		return nil, fmt.Errorf("access secret %q: %w", secretID, err)
	}
	return result.Payload.Data, nil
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
	if m == nil || m.client == nil {
		return "", fmt.Errorf("secret manager not configured")
	}
	name := fmt.Sprintf("projects/%s/secrets/%s", m.projectID, secretID)
	if err := m.ensureVersionParent(ctx, name, secretID); err != nil {
		return "", err
	}
	version, err := m.client.AddSecretVersion(ctx, &secretmanagerpb.AddSecretVersionRequest{Parent: name, Payload: &secretmanagerpb.SecretPayload{Data: data}})
	if err != nil {
		return "", fmt.Errorf("write credential secret: %w", err)
	}
	committed, err := m.returnedVersion(secretID, version.GetName())
	if err != nil {
		return "", err
	}
	if m.versionPolicy != nil && m.versionPolicy.matches(version.GetReplicationStatus()) {
		// Pre-warm the exact immutable version ref so subsequent steady-state
		// reads of this version do not need a separate GetSecretVersion call.
		m.versionPolicy.markVersionVerified(committed)
	}
	return committed, nil
}

func (m *Manager) GetLatestVersion(ctx context.Context, secretID string) ([]byte, string, error) {
	if m == nil || m.client == nil {
		return nil, "", fmt.Errorf("secret manager not configured")
	}
	latestName := fmt.Sprintf("projects/%s/secrets/%s/versions/latest", m.projectID, secretID)
	if m.versionPolicy == nil {
		result, e := m.client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: latestName})
		if e != nil {
			return nil, "", e
		}
		if result.Payload == nil {
			return nil, "", fmt.Errorf("empty secret payload")
		}
		ref, err := m.returnedVersion(secretID, result.GetName())
		if err != nil {
			return nil, "", fmt.Errorf("unexpected secret version response")
		}
		return result.Payload.Data, ref, nil
	}

	// Steady-state fast path for a secret already verified compliant on this
	// replica: call AccessSecretVersion(latest) directly (90,000/min quota)
	// instead of GetSecretVersion(latest) (600/min quota). Immutable numeric
	// version refs already in verifiedVersions skip GetSecretVersion entirely;
	// a newly observed version from another replica is verified once via
	// GetSecretVersion(ref) before returning its payload.
	if m.versionPolicy.isSecretVerified(secretID) {
		result, e := m.client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: latestName})
		if e != nil {
			return nil, "", e
		}
		if result.Payload == nil {
			return nil, "", fmt.Errorf("empty secret payload")
		}
		ref, err := m.returnedVersion(secretID, result.GetName())
		if err != nil {
			return nil, "", fmt.Errorf("unexpected secret version response")
		}
		if m.versionPolicy.isVersionVerified(ref) {
			return result.Payload.Data, ref, nil
		}
		version, err := m.client.GetSecretVersion(ctx, &secretmanagerpb.GetSecretVersionRequest{Name: ref})
		if err != nil {
			return nil, "", err
		}
		gotRef, err := m.returnedVersion(secretID, version.GetName())
		if err != nil || gotRef != ref {
			return nil, "", fmt.Errorf("unexpected secret version response")
		}
		if !m.versionPolicy.matches(version.GetReplicationStatus()) {
			m.versionPolicy.forgetSecret(secretID)
			return nil, "", &VersionPolicyMismatchError{
				SecretID:         secretID,
				VersionName:      ref,
				ExpectedLocation: m.versionPolicy.location,
				ExpectedKMSKey:   m.versionPolicy.key,
				ActualSummary:    describeReplicationStatus(version.GetReplicationStatus()),
			}
		}
		m.versionPolicy.markVersionVerified(ref)
		return result.Payload.Data, ref, nil
	}

	// First read of an unverified secret on this replica: verify replication
	// and encryption metadata before requesting the payload, then pin that
	// exact version number for AccessSecretVersion.
	version, err := m.client.GetSecretVersion(ctx, &secretmanagerpb.GetSecretVersionRequest{Name: latestName})
	if err != nil {
		return nil, "", err
	}
	if !m.versionPolicy.matches(version.GetReplicationStatus()) {
		return nil, "", &VersionPolicyMismatchError{
			SecretID:         secretID,
			VersionName:      version.GetName(),
			ExpectedLocation: m.versionPolicy.location,
			ExpectedKMSKey:   m.versionPolicy.key,
			ActualSummary:    describeReplicationStatus(version.GetReplicationStatus()),
		}
	}
	pinnedName, err := m.returnedVersion(secretID, version.GetName())
	if err != nil {
		return nil, "", err
	}
	result, e := m.client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: pinnedName})
	if e != nil {
		return nil, "", e
	}
	if result.Payload == nil {
		return nil, "", fmt.Errorf("empty secret payload")
	}
	ref, err := m.returnedVersion(secretID, result.GetName())
	if err != nil || ref != pinnedName {
		return nil, "", fmt.Errorf("unexpected secret version response")
	}
	m.versionPolicy.markVerified(secretID, ref)
	return result.Payload.Data, ref, nil
}
