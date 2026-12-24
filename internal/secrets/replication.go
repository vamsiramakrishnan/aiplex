package secrets

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	pb "cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/googleapis/gax-go/v2"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// VersionPolicyMismatchError reports that an existing Secret Manager secret or
// version does not satisfy the configured AIPLEX_OAUTH_SESSION_LOCATION or
// AIPLEX_OAUTH_SESSION_KMS_KEY policy. It contains only safe metadata (never
// secret payloads).
type VersionPolicyMismatchError struct {
	SecretID      string
	ActualSummary string
}

func (*VersionPolicyMismatchError) Error() string {
	return "secret does not meet replication or encryption requirements"
}

type versionPolicy struct {
	location string
	key      string
}

var (
	regionName    = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	cryptoKeyName = regexp.MustCompile(`^projects/(?:[a-z][a-z0-9-]{4,28}[a-z0-9]|[1-9][0-9]*)/locations/([a-z0-9-]+)/keyRings/[a-zA-Z0-9_-]{1,63}/cryptoKeys/[a-zA-Z0-9_-]{1,63}$`)
)

// WithVersionPolicy returns a view whose writes must satisfy location and key.
// RequiredStorage tells what that means for a version that is already stored.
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

func (m *Manager) describeParent(ctx context.Context, name string) (secret *pb.Secret, err error) {
	err = manage(ctx, func(ctx context.Context) (err error) {
		secret, err = m.client.GetSecret(ctx, &pb.GetSecretRequest{Name: name})
		return err
	})
	return secret, err
}

func (m *Manager) ensureVersionParent(ctx context.Context, name, secretID string) error {
	replication := m.versionPolicy.replication()
	var secret *pb.Secret
	var err error
	if m.versionPolicy != nil {
		// Refreshes normally target an existing secret. Verify metadata in
		// one call without attempting to recreate it on each refresh.
		secret, err = m.describeParent(ctx, name)
	}
	if m.versionPolicy == nil || status.Code(err) == codes.NotFound {
		err = manage(ctx, func(ctx context.Context) (err error) {
			secret, err = m.client.CreateSecret(ctx, &pb.CreateSecretRequest{
				Parent: "projects/" + m.projectID, SecretId: secretID, Secret: &pb.Secret{Replication: replication},
			})
			return err
		})
		if status.Code(err) == codes.AlreadyExists {
			if m.versionPolicy == nil {
				return nil
			}
			// A concurrent creator won. Check its actual policy.
			secret, err = m.describeParent(ctx, name)
		}
	}
	if err != nil {
		return fmt.Errorf("prepare credential secret: %w", err)
	}
	if m.versionPolicy != nil && !proto.Equal(replication, secret.GetReplication()) {
		return &VersionPolicyMismatchError{SecretID: secretID, ActualSummary: describeReplication(secret.GetReplication())}
	}
	return nil
}

// StoredVersion says where Secret Manager keeps one exact version. The
// location list and the key of a version never change after it is written, so
// a caller can record Storage and compare it later without another request.
type StoredVersion struct {
	Name string
	// Storage lists each replica with its CryptoKey, without the number of the key version.
	Storage string
	Created time.Time // by the clock of Secret Manager
	// Retired is true for a version that is destroyed or scheduled for destruction.
	Retired bool
}

// RequiredStorage is the only StoredVersion.Storage that the configured
// location and key allow, or "" when every storage is allowed.
func (m *Manager) RequiredStorage() string {
	if m == nil || m.versionPolicy == nil {
		return ""
	}
	return describeReplication(m.versionPolicy.replication())
}

func (m *Manager) stored(secretID string, v *pb.SecretVersion) (StoredVersion, error) {
	name, err := m.returnedVersion(secretID, v.GetName())
	if err != nil {
		return StoredVersion{}, fmt.Errorf("unexpected secret version response")
	}
	out := StoredVersion{Name: name, Created: v.GetCreateTime().AsTime(), Retired: retired(v)}
	if v.GetReplicationStatus().GetReplicationStatus() != nil {
		out.Storage = describeReplicationStatus(v.GetReplicationStatus())
	}
	return out, nil
}

// AppendVersion adds a version and returns where it is stored. With a policy,
// a version that does not satisfy it is destroyed again and never returned.
func (m *Manager) AppendVersion(ctx context.Context, secretID string, data []byte) (StoredVersion, error) {
	if m == nil || m.client == nil {
		return StoredVersion{}, fmt.Errorf("secret manager not configured")
	}
	parent := fmt.Sprintf("projects/%s/secrets/%s", m.projectID, secretID)
	if m.versionPolicy != nil {
		if err := m.ensureVersionParent(ctx, parent, secretID); err != nil {
			return StoredVersion{}, err
		}
	}
	version, err := m.addVersion(ctx, parent, data)
	if m.versionPolicy == nil && status.Code(err) == codes.NotFound {
		// Only the first write finds no secret. Creating it before each write
		// would cost one more request of the write quota every time.
		if err := m.ensureVersionParent(ctx, parent, secretID); err != nil {
			return StoredVersion{}, err
		}
		version, err = m.addVersion(ctx, parent, data)
	}
	if err != nil {
		return StoredVersion{}, fmt.Errorf("write credential secret: %w", err)
	}
	out, err := m.stored(secretID, version)
	if err != nil {
		return StoredVersion{}, err
	}
	if m.versionPolicy == nil {
		return out, nil
	}
	if out.Storage == "" {
		if out, err = m.DescribeVersion(ctx, secretID, out.Name); err != nil {
			return StoredVersion{}, fmt.Errorf("check credential secret version: %w", err)
		}
	}
	if out.Storage != m.RequiredStorage() {
		if err := m.DestroyVersion(ctx, out.Name); err != nil {
			return StoredVersion{}, fmt.Errorf("destroy misplaced credential secret version: %w", err)
		}
		return StoredVersion{}, &VersionPolicyMismatchError{SecretID: secretID, ActualSummary: out.Storage}
	}
	return out, nil
}

// addVersion can leave a second version with the same data when it is repeated.
func (m *Manager) addVersion(ctx context.Context, parent string, data []byte) (version *pb.SecretVersion, err error) {
	err = manage(ctx, func(ctx context.Context) (err error) {
		version, err = m.client.AddSecretVersion(ctx, &pb.AddSecretVersionRequest{Parent: parent, Payload: &pb.SecretPayload{Data: data}})
		return err
	})
	return version, err
}

// DescribeVersion reads the metadata of an exact version, or of the most
// recently created one when name is empty. It never requests a payload.
func (m *Manager) DescribeVersion(ctx context.Context, secretID, name string) (StoredVersion, error) {
	if m == nil || m.client == nil {
		return StoredVersion{}, fmt.Errorf("secret manager not configured")
	}
	ask := name
	if ask == "" {
		ask = m.latest(secretID)
	} else if !m.exactSecretVersion(name) {
		return StoredVersion{}, fmt.Errorf("approved exact secret version required")
	}
	var version *pb.SecretVersion
	err := manage(ctx, func(ctx context.Context) (err error) {
		version, err = m.client.GetSecretVersion(ctx, &pb.GetSecretVersionRequest{Name: ask})
		return err
	})
	if err != nil {
		return StoredVersion{}, err
	}
	out, err := m.stored(secretID, version)
	if err != nil || (name != "" && out.Name != name) {
		return StoredVersion{}, fmt.Errorf("unexpected secret version response")
	}
	return out, nil
}

// managementRetry waits at most 7.75 s in total: 250 ms, 500 ms, 1, 2 and 4 s.
var managementRetry = retry.Policy{MaxAttempts: 6, Backoff: retry.Backoff{Base: 250 * time.Millisecond, Max: 4 * time.Second, Jitter: retry.EqualJitter}}

// access reads the payload of a version and returns the exact name of it. The
// generated client would repeat a payload read until ctx ends and then return
// the error of ctx, which hides why Secret Manager did not answer.
func (m *Manager) access(ctx context.Context, name string) (data []byte, exact string, err error) {
	var result *pb.AccessSecretVersionResponse
	err = manage(ctx, func(ctx context.Context) (err error) {
		result, err = m.client.AccessSecretVersion(ctx, &pb.AccessSecretVersionRequest{Name: name}, gax.WithRetry(nil))
		return err
	})
	if err != nil {
		return nil, "", err
	}
	if result.Payload == nil {
		return nil, "", fmt.Errorf("empty secret payload")
	}
	return result.Payload.Data, result.GetName(), nil
}

// waiting holds one entry for each request of this process that waits for its
// next attempt. A waiting request keeps the slot of the API call that needs it,
// so without a bound an outage of Secret Manager would also take the slots of
// callers who need no secret.
var waiting = make(chan struct{}, 64)

// manage repeats a request while Secret Manager is throttling or unavailable.
// Its default quota allows 600 metadata reads per minute and project, and the
// generated client repeats none of them. When enough requests wait already, the
// next one fails at once.
func manage(ctx context.Context, call func(context.Context) error) error {
	waits := false
	defer func() {
		if waits {
			<-waiting
		}
	}()
	return retry.Do(ctx, managementRetry, func(ctx context.Context, _ int) error {
		err := call(ctx)
		if code := status.Code(err); code != codes.ResourceExhausted && code != codes.Unavailable {
			return retry.Permanent(err)
		}
		if !waits {
			select {
			case waiting <- struct{}{}:
				waits = true
			default:
				return retry.Permanent(err)
			}
		}
		return err
	})
}

// cryptoKeyOf reduces a CryptoKeyVersion name to its CryptoKey. Any other name
// gets a question mark, so that it equals no configured key.
func cryptoKeyOf(name string) string {
	for _, sep := range []string{"/cryptoKeyVersions/", "/versions/"} {
		if key, version, ok := strings.Cut(name, sep); ok {
			if n, err := strconv.ParseUint(version, 10, 64); err == nil && n > 0 && strconv.FormatUint(n, 10) == version {
				return key
			}
		}
	}
	return name + "?"
}

func describeReplication(r *pb.Replication) string {
	if r == nil {
		return "unspecified"
	}
	if auto := r.GetAutomatic(); auto != nil {
		if key := auto.GetCustomerManagedEncryption().GetKmsKeyName(); key != "" {
			return "automatic(cmek=" + key + ")"
		}
		return "automatic(google-managed)"
	}
	if um := r.GetUserManaged(); um != nil {
		parts := make([]string, 0, len(um.GetReplicas()))
		for _, rep := range um.GetReplicas() {
			loc := rep.GetLocation()
			if key := rep.GetCustomerManagedEncryption().GetKmsKeyName(); key != "" {
				parts = append(parts, loc+":cmek="+key)
			} else {
				parts = append(parts, loc+":google-managed")
			}
		}
		return "user_managed(" + strings.Join(parts, ",") + ")"
	}
	return "unspecified"
}

func describeReplicationStatus(r *pb.ReplicationStatus) string {
	if r == nil {
		return "unspecified"
	}
	if auto := r.GetAutomatic(); auto != nil {
		if cmek := auto.GetCustomerManagedEncryption(); cmek != nil {
			return "automatic(cmek=" + cryptoKeyOf(cmek.GetKmsKeyVersionName()) + ")"
		}
		return "automatic(google-managed)"
	}
	if um := r.GetUserManaged(); um != nil {
		parts := make([]string, 0, len(um.GetReplicas()))
		for _, rep := range um.GetReplicas() {
			loc := rep.GetLocation()
			if cmek := rep.GetCustomerManagedEncryption(); cmek != nil {
				parts = append(parts, loc+":cmek="+cryptoKeyOf(cmek.GetKmsKeyVersionName()))
			} else {
				parts = append(parts, loc+":google-managed")
			}
		}
		return "user_managed(" + strings.Join(parts, ",") + ")"
	}
	return "unspecified"
}
