package secrets

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// GetVersion reads an exact immutable version, never a mutable latest alias.
func (m *Manager) GetVersion(ctx context.Context, name string) ([]byte, error) {
	if m == nil || m.client == nil || !m.exactSecretVersion(name) {
		return nil, fmt.Errorf("approved exact secret version required")
	}
	result, e := m.client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: name})
	if e != nil {
		return nil, e
	}
	if result.Payload == nil {
		return nil, fmt.Errorf("empty secret payload")
	}
	return append([]byte(nil), result.Payload.Data...), nil
}
func (m *Manager) DestroyVersion(ctx context.Context, name string) error {
	if m == nil || m.client == nil || !m.exactSecretVersion(name) {
		return fmt.Errorf("approved exact secret version required")
	}
	_, e := m.client.DestroySecretVersion(ctx, &secretmanagerpb.DestroySecretVersionRequest{Name: name})
	if e == nil || status.Code(e) == codes.NotFound {
		return nil
	}
	if status.Code(e) == codes.FailedPrecondition {
		current, readErr := m.client.GetSecretVersion(ctx, &secretmanagerpb.GetSecretVersionRequest{Name: name})
		if readErr == nil && m.matchesVersion(name, current) && retired(current) {
			return nil
		}
	}
	return e
}

// splitVersion accepts immutable coordinates only. An alias may resolve to a
// different payload between access and destruction.
func splitVersion(name string) (project, secret string, version uint64, ok bool) {
	parts := strings.Split(name, "/")
	if len(parts) != 6 || parts[0] != "projects" || parts[1] == "" || parts[2] != "secrets" || parts[3] == "" || parts[4] != "versions" {
		return "", "", 0, false
	}
	version, err := strconv.ParseUint(parts[5], 10, 63)
	if err != nil || version == 0 || strconv.FormatUint(version, 10) != parts[5] {
		return "", "", 0, false
	}
	return parts[1], parts[3], version, true
}

func (m *Manager) exactSecretVersion(name string) bool {
	project, _, _, ok := splitVersion(name)
	return m != nil && ok && project == m.projectID
}

// returnedVersion is ONLY for a trusted SDK response to a request scoped to
// m.projectID and secretID. Secret Manager can return the project number even
// when given the project ID. Keep the request coordinates and take only the
// version number from the reply. External references still require an exact
// project match in GetVersion and DestroyVersion.
func (m *Manager) returnedVersion(secretID, name string) (string, error) {
	project, secret, version, ok := splitVersion(name)
	if !ok || secret != secretID || m.projectID == "" {
		return "", fmt.Errorf("invalid secret version response")
	}
	if !m.matchesProject(project) {
		return "", fmt.Errorf("unexpected secret version project")
	}
	return fmt.Sprintf("projects/%s/secrets/%s/versions/%d", m.projectID, secretID, version), nil
}

// Only normalize a project number returned by a project-scoped SDK operation.
func (m *Manager) matchesProject(project string) bool {
	if project == m.projectID {
		return project != ""
	}
	number, err := strconv.ParseUint(project, 10, 64)
	return err == nil && number > 0 && strconv.FormatUint(number, 10) == project && strings.Trim(m.projectID, "0123456789") != ""
}

// PreviousVersion identifies the version displaced by a successful append.
// Secret Manager assigns consecutive IDs starting at 1 for each secret.
// Never use a read of "latest" to select a version for destruction.
func PreviousVersion(secretID, committed string) (string, error) {
	project, secret, version, ok := splitVersion(committed)
	if !ok || secret != secretID {
		return "", fmt.Errorf("invalid committed secret version")
	}
	if version == 1 {
		return "", nil
	}
	return fmt.Sprintf("projects/%s/secrets/%s/versions/%d", project, secretID, version-1), nil
}
