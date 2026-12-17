package secrets

import (
	"context"
	"fmt"
	"regexp"
	"time"

	pb "cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var toolSessionID = regexp.MustCompile("^" + IDPrefix + "tool-session-[0-9a-f]{64}$")

// toolSessionExpiryMargin is added to a tool session's deadline to set the
// secret's expire_time. Secret Manager rejects an expiration less than 60
// seconds ahead; the margin covers that minimum, RPC latency and a rotation
// just before the deadline. It never extends the grant that the OAuth
// runtime checks: the runtime enforces the deadline itself.
const toolSessionExpiryMargin = 2 * time.Minute

// CreateToolSessionVersion creates one disposable parent per verifier or token
// generation. Never attach expiration to a shared parent or append on collision.
func (m *Manager) CreateToolSessionVersion(ctx context.Context, id string, data []byte, expiresAt time.Time) (string, error) {
	if m == nil || m.client == nil || !toolSessionID.MatchString(id) || !expiresAt.After(m.now()) {
		return "", fmt.Errorf("new tool session secret and future deadline required")
	}
	expiry := timestamppb.New(expiresAt.Add(toolSessionExpiryMargin).Truncate(time.Second))
	project := "projects/" + m.projectID
	replication := m.versionPolicy.replication()
	secret, err := m.client.CreateSecret(ctx, &pb.CreateSecretRequest{
		Parent: project, SecretId: id,
		Secret: &pb.Secret{Replication: replication, Expiration: &pb.Secret_ExpireTime{ExpireTime: expiry}},
	})
	if err != nil {
		return "", fmt.Errorf("create expiring tool session secret: %w", err)
	}
	if !proto.Equal(secret.GetExpireTime(), expiry) || !proto.Equal(secret.GetReplication(), replication) {
		return "", fmt.Errorf("tool session secret policy mismatch")
	}
	parent := project + "/secrets/" + id
	version, err := m.client.AddSecretVersion(ctx, &pb.AddSecretVersionRequest{
		Parent: parent, Payload: &pb.SecretPayload{Data: data},
	})
	if err != nil {
		return "", fmt.Errorf("write tool session secret: %w", err)
	}
	ref, err := m.returnedVersion(id, version.GetName())
	if err != nil || ref != parent+"/versions/1" {
		return "", fmt.Errorf("unexpected tool session secret version")
	}
	return ref, nil
}
