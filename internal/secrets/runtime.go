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
	data, _, err := m.access(ctx, name)
	return data, err
}

func (m *Manager) DestroyVersion(ctx context.Context, name string) error {
	if m == nil || m.client == nil || !m.exactSecretVersion(name) {
		return fmt.Errorf("approved exact secret version required")
	}
	err := manage(ctx, func(ctx context.Context) error {
		_, err := m.client.DestroySecretVersion(ctx, &secretmanagerpb.DestroySecretVersionRequest{Name: name})
		return err
	})
	switch status.Code(err) {
	case codes.OK, codes.NotFound:
		return nil
	case codes.FailedPrecondition:
		if v, readErr := m.DescribeVersion(ctx, SecretIDOf(name), name); readErr == nil && v.Retired {
			return nil
		}
	}
	return err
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

// VersionsBetween names the versions of a secret after one and before another,
// the newest first and no more than limit. Secret Manager numbers the versions
// of a secret from 1 without gaps. A version of another secret, or "", comes
// before all of them.
// Never use a read of "latest" to select a version for destruction.
func VersionsBetween(after, before string, limit int) []string {
	project, secret, version, ok := splitVersion(before)
	if !ok {
		return nil
	}
	_, other, first, _ := splitVersion(after)
	if other != secret {
		first = 0
	}
	var names []string
	for version--; version > first && len(names) < limit; version-- {
		names = append(names, fmt.Sprintf("projects/%s/secrets/%s/versions/%d", project, secret, version))
	}
	return names
}

// OwnsVersion reports whether name is an exact version in this project.
func (m *Manager) OwnsVersion(name string) bool { return m.exactSecretVersion(name) }

// SecretIDOf returns the secret ID of an exact version name, or "".
func SecretIDOf(name string) string {
	_, id, _, _ := splitVersion(name)
	return id
}
