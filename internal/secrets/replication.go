package secrets

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	pb "cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type versionPolicy struct {
	location string
	key      string
}

var (
	regionName    = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	cryptoKeyName = regexp.MustCompile(`^projects/(?:[a-z][a-z0-9-]{4,28}[a-z0-9]|[1-9][0-9]*)/locations/([a-z0-9-]+)/keyRings/[a-zA-Z0-9_-]{1,63}/cryptoKeys/[a-zA-Z0-9_-]{1,63}$`)
)

// WithVersionPolicy returns a view for PutVersion and GetLatestVersion.
// The original manager owns the shared client and remains unchanged.
func (m *Manager) WithVersionPolicy(location, key string) (*Manager, error) {
	if location == "" && key == "" {
		return m, nil
	}
	if m == nil || m.client == nil {
		return nil, fmt.Errorf("configured replication or encryption requires Secret Manager")
	}
	if location != "" && !regionName.MatchString(location) {
		return nil, fmt.Errorf("AIPLEX_OAUTH_SESSION_LOCATION must be a region such as asia-south1")
	}
	if key != "" {
		want := location
		if want == "" {
			want = "global"
		}
		match := cryptoKeyName.FindStringSubmatch(key)
		if match == nil || match[1] != want {
			return nil, fmt.Errorf("AIPLEX_OAUTH_SESSION_KMS_KEY must be a Cloud KMS CryptoKey resource in %s", want)
		}
	}
	view := *m
	view.versionPolicy = &versionPolicy{location: location, key: key}
	return &view, nil
}

func (p *versionPolicy) replication() *pb.Replication {
	var cmek *pb.CustomerManagedEncryption
	if p != nil && p.key != "" {
		cmek = &pb.CustomerManagedEncryption{KmsKeyName: p.key}
	}
	if p == nil || p.location == "" {
		return &pb.Replication{Replication: &pb.Replication_Automatic_{
			Automatic: &pb.Replication_Automatic{CustomerManagedEncryption: cmek},
		}}
	}
	return &pb.Replication{Replication: &pb.Replication_UserManaged_{
		UserManaged: &pb.Replication_UserManaged{Replicas: []*pb.Replication_UserManaged_Replica{{
			Location: p.location, CustomerManagedEncryption: cmek,
		}}},
	}}
}

func (m *Manager) ensureVersionParent(ctx context.Context, name, secretID string) error {
	replication := m.versionPolicy.replication()
	var secret *pb.Secret
	var err error
	if m.versionPolicy != nil {
		// Refreshes normally target an existing secret. Verify metadata in
		// one call without attempting to recreate it on each refresh.
		secret, err = m.client.GetSecret(ctx, &pb.GetSecretRequest{Name: name})
	}
	if m.versionPolicy == nil || status.Code(err) == codes.NotFound {
		secret, err = m.client.CreateSecret(ctx, &pb.CreateSecretRequest{
			Parent: "projects/" + m.projectID, SecretId: secretID, Secret: &pb.Secret{Replication: replication},
		})
		if status.Code(err) == codes.AlreadyExists {
			if m.versionPolicy == nil {
				return nil
			}
			// A concurrent creator won. Check its actual policy.
			secret, err = m.client.GetSecret(ctx, &pb.GetSecretRequest{Name: name})
		}
	}
	if err != nil {
		return fmt.Errorf("prepare credential secret: %w", err)
	}
	if m.versionPolicy != nil && !proto.Equal(replication, secret.GetReplication()) {
		return fmt.Errorf("secret does not meet replication or encryption requirements")
	}
	return nil
}

func (p *versionPolicy) matches(replication *pb.ReplicationStatus) bool {
	var cmek *pb.CustomerManagedEncryptionStatus
	if p.location == "" {
		if replication.GetAutomatic() == nil {
			return false
		}
		cmek = replication.GetAutomatic().GetCustomerManagedEncryption()
	} else {
		replicas := replication.GetUserManaged().GetReplicas()
		if len(replicas) != 1 || replicas[0].GetLocation() != p.location {
			return false
		}
		cmek = replicas[0].GetCustomerManagedEncryption()
	}
	if p.key == "" {
		return cmek == nil
	}
	// Secret Manager reports the primary CryptoKeyVersion used on write.
	name := cmek.GetKmsKeyVersionName()
	for _, suffix := range []string{"/cryptoKeyVersions/", "/versions/"} {
		if version, ok := strings.CutPrefix(name, p.key+suffix); ok {
			n, err := strconv.ParseUint(version, 10, 64)
			return err == nil && n > 0 && strconv.FormatUint(n, 10) == version
		}
	}
	return false
}
