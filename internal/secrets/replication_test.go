package secrets

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	pb "cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	testSessionID     = "aiplex-oauth-session-fixture"
	testSessionParent = "projects/fixture-project/secrets/" + testSessionID
	sdkSessionVersion = "projects/1234567890/secrets/" + testSessionID + "/versions/3"
	regionalKey       = "projects/key-project/locations/europe-west1/keyRings/keys/cryptoKeys/session"
	globalKey         = "projects/key-project/locations/global/keyRings/keys/cryptoKeys/session"
)

// Exercise the real gRPC client against number-based resource names, with a
// project ID configured. No network, identity or live secret is required.
type versionWireServer struct {
	pb.UnimplementedSecretManagerServiceServer
	existing              *pb.Replication
	observed              *pb.ReplicationStatus
	created               atomic.Pointer[pb.Replication]
	adds, reads, destroys atomic.Int32
}

func (s *versionWireServer) CreateSecret(_ context.Context, req *pb.CreateSecretRequest) (*pb.Secret, error) {
	s.created.Store(req.Secret.Replication)
	if s.existing != nil {
		return nil, status.Error(codes.AlreadyExists, "exists")
	}
	return req.Secret, nil
}

func (s *versionWireServer) GetSecret(_ context.Context, req *pb.GetSecretRequest) (*pb.Secret, error) {
	if s.existing == nil {
		return nil, status.Error(codes.NotFound, "absent")
	}
	return &pb.Secret{Name: req.Name, Replication: s.existing}, nil
}

func (s *versionWireServer) AddSecretVersion(_ context.Context, req *pb.AddSecretVersionRequest) (*pb.SecretVersion, error) {
	s.adds.Add(1)
	if req.Parent != testSessionParent {
		return nil, status.Error(codes.InvalidArgument, "wrong secret")
	}
	return &pb.SecretVersion{Name: sdkSessionVersion, ReplicationStatus: s.observed}, nil
}

func (s *versionWireServer) GetSecretVersion(_ context.Context, req *pb.GetSecretVersionRequest) (*pb.SecretVersion, error) {
	if req.Name != testSessionParent+"/versions/latest" {
		return nil, status.Error(codes.InvalidArgument, "wrong secret")
	}
	return &pb.SecretVersion{Name: sdkSessionVersion, ReplicationStatus: s.observed}, nil
}

func (s *versionWireServer) AccessSecretVersion(_ context.Context, req *pb.AccessSecretVersionRequest) (*pb.AccessSecretVersionResponse, error) {
	s.reads.Add(1)
	if req.Name != testSessionParent+"/versions/3" {
		return nil, status.Error(codes.InvalidArgument, "read must pin checked version")
	}
	return &pb.AccessSecretVersionResponse{Name: sdkSessionVersion, Payload: &pb.SecretPayload{Data: []byte("fixture")}}, nil
}

func (s *versionWireServer) DestroySecretVersion(_ context.Context, req *pb.DestroySecretVersionRequest) (*pb.SecretVersion, error) {
	s.destroys.Add(1)
	if req.Name != testSessionParent+"/versions/2" {
		return nil, status.Error(codes.InvalidArgument, "wrong predecessor")
	}
	return &pb.SecretVersion{Name: req.Name, State: pb.SecretVersion_DESTROYED}, nil
}

func TestVersionPolicyAndNumberedSDKResponse(t *testing.T) {
	ctx := t.Context()
	backend := &versionWireServer{observed: &pb.ReplicationStatus{ReplicationStatus: &pb.ReplicationStatus_UserManaged{
		UserManaged: &pb.ReplicationStatus_UserManagedStatus{Replicas: []*pb.ReplicationStatus_UserManagedStatus_ReplicaStatus{{
			Location: "europe-west1", CustomerManagedEncryption: &pb.CustomerManagedEncryptionStatus{KmsKeyVersionName: regionalKey + "/cryptoKeyVersions/5"},
		}}},
	}}}
	base := wireManager(t, backend)
	m, err := base.WithVersionPolicy("europe-west1", regionalKey)
	if err != nil || base.versionPolicy != nil {
		t.Fatalf("scoped manager: %v", err)
	}
	committed, err := m.PutVersion(ctx, testSessionID, []byte("fixture"))
	if err != nil || committed != testSessionParent+"/versions/3" {
		t.Fatal(committed, err)
	}
	replicas := backend.created.Load().GetUserManaged().GetReplicas()
	if len(replicas) != 1 || replicas[0].Location != "europe-west1" || replicas[0].GetCustomerManagedEncryption().GetKmsKeyName() != regionalKey {
		t.Fatalf("replication: %v", replicas)
	}
	// The reply names the key version; the storage names the key only, so that
	// a key rotation does not look like a policy change.
	stored, err := m.AppendVersion(ctx, testSessionID, []byte("fixture"))
	if err != nil || stored.Name != committed || stored.Storage != m.RequiredStorage() || stored.Storage != "user_managed(europe-west1:cmek="+regionalKey+")" {
		t.Fatal(stored, err)
	}
	if err := m.DestroyVersion(ctx, VersionsBetween("", committed, 1)[0]); err != nil {
		t.Fatal(err)
	}
	if err := m.DestroyVersion(ctx, sdkSessionVersion); err == nil || backend.destroys.Load() != 1 {
		t.Fatal("accepted caller-provided numeric project")
	}
}

func TestVersionPolicyReusesCompatibleSecret(t *testing.T) {
	backend := &versionWireServer{existing: (&versionPolicy{location: "europe-west1"}).replication(), observed: &pb.ReplicationStatus{ReplicationStatus: &pb.ReplicationStatus_UserManaged{
		UserManaged: &pb.ReplicationStatus_UserManagedStatus{Replicas: []*pb.ReplicationStatus_UserManagedStatus_ReplicaStatus{{Location: "europe-west1"}}},
	}}}
	m, err := wireManager(t, backend).WithVersionPolicy("europe-west1", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.PutVersion(t.Context(), testSessionID, []byte("fixture")); err != nil || backend.adds.Load() != 1 || backend.created.Load() != nil {
		t.Fatalf("refresh attempted to recreate an existing secret or failed: %v", err)
	}
}

func TestVersionPolicyRejectsPreexistingMismatchBeforeWrite(t *testing.T) {
	for _, existing := range []*pb.Replication{
		(*versionPolicy)(nil).replication(),
		(&versionPolicy{location: "europe-west1"}).replication(),
		(&versionPolicy{location: "europe-west1", key: regionalKey + "-other"}).replication(),
	} {
		backend := &versionWireServer{existing: existing}
		m, err := wireManager(t, backend).WithVersionPolicy("europe-west1", regionalKey)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.PutVersion(t.Context(), testSessionID, []byte("fixture")); err == nil || backend.adds.Load() != 0 {
			t.Fatal("appended to incompatible secret")
		}
	}
}

func TestVersionPolicyValidationAndDefaults(t *testing.T) {
	base := wireManager(t, &versionWireServer{})
	for _, tc := range []struct{ location, key string }{
		{"global", ""}, {"global", globalKey}, {"europe-west1", globalKey}, {"", regionalKey},
		{"europe-west1", regionalKey + "/cryptoKeyVersions/1"}, {"europe-west1", "key-material"}, {"asia south1", ""},
	} {
		if _, err := base.WithVersionPolicy(tc.location, tc.key); err == nil {
			t.Fatalf("accepted invalid location/key %v", tc)
		}
	}
	m, err := base.WithVersionPolicy("", globalKey)
	if err != nil || m.versionPolicy.replication().GetAutomatic().GetCustomerManagedEncryption().GetKmsKeyName() != globalKey {
		t.Fatalf("automatic CMEK: %v", err)
	}
	if !proto.Equal(base.versionPolicy.replication(), &pb.Replication{Replication: &pb.Replication_Automatic_{Automatic: &pb.Replication_Automatic{}}}) {
		t.Fatal("changed default policy")
	}
	for _, name := range []string{"", globalKey, globalKey + "/versions/", globalKey + "/versions/invalid", globalKey + "-other/versions/1", globalKey + "/versions/1/extra", globalKey + "/versions/2"} {
		observed := &pb.ReplicationStatus{ReplicationStatus: &pb.ReplicationStatus_Automatic{Automatic: &pb.ReplicationStatus_AutomaticStatus{
			CustomerManagedEncryption: &pb.CustomerManagedEncryptionStatus{KmsKeyVersionName: name},
		}}}
		if (describeReplicationStatus(observed) == m.RequiredStorage()) != (name == globalKey+"/versions/2") {
			t.Fatal(name)
		}
	}
}

func TestReturnedVersionRejectsUnrelatedCoordinates(t *testing.T) {
	m := &Manager{projectID: "fixture-project"}
	for _, name := range []string{
		strings.Replace(sdkSessionVersion, "1234567890", "other-project", 1),
		strings.Replace(sdkSessionVersion, testSessionID, "unrelated", 1),
		strings.Replace(sdkSessionVersion, "/3", "/latest", 1),
		strings.Replace(sdkSessionVersion, "/3", "/03", 1),
	} {
		if _, err := m.returnedVersion(testSessionID, name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	m.projectID = "111111"
	if _, err := m.returnedVersion(testSessionID, sdkSessionVersion); err == nil {
		t.Fatal("accepted mismatched project number")
	}
}

func TestVersionsBetween(t *testing.T) {
	const versions = testSessionParent + "/versions/"
	for _, tc := range []struct {
		after, before string
		want          []string
	}{
		{versions + "2", versions + "5", []string{"4", "3"}},
		{versions + "1", versions + "9", []string{"8", "7", "6"}},
		{versions + "4", versions + "5", nil},
		{versions + "5", versions + "5", nil},
		{versions + "6", versions + "5", nil},
		{"", versions + "3", []string{"2", "1"}},
		{strings.Replace(versions, testSessionID, "unrelated", 1) + "2", versions + "3", []string{"2", "1"}},
		{"", versions + "1", nil},
		{versions + "2", versions + "latest", nil},
		{versions + "2", "", nil},
	} {
		got := VersionsBetween(tc.after, tc.before, 3)
		for i := range got {
			got[i] = strings.TrimPrefix(got[i], versions)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("between %q and %q: %v, want %v", tc.after, tc.before, got, tc.want)
		}
	}
}

func TestDescribeReplicationAndMismatchError(t *testing.T) {
	if got := describeReplication(nil); got != "unspecified" {
		t.Fatalf("nil replication: %q", got)
	}
	if got := describeReplication(&pb.Replication{}); got != "unspecified" {
		t.Fatalf("empty replication: %q", got)
	}
	if got := describeReplication(&pb.Replication{
		Replication: &pb.Replication_Automatic_{
			Automatic: &pb.Replication_Automatic{
				CustomerManagedEncryption: &pb.CustomerManagedEncryption{KmsKeyName: "k1"},
			},
		},
	}); got != "automatic(cmek=k1)" {
		t.Fatalf("automatic cmek replication: %q", got)
	}
	if got := describeReplication(&pb.Replication{
		Replication: &pb.Replication_UserManaged_{
			UserManaged: &pb.Replication_UserManaged{
				Replicas: []*pb.Replication_UserManaged_Replica{
					{Location: "us-central1", CustomerManagedEncryption: &pb.CustomerManagedEncryption{KmsKeyName: "k2"}},
					{Location: "europe-north1"},
				},
			},
		},
	}); got != "user_managed(us-central1:cmek=k2,europe-north1:google-managed)" {
		t.Fatalf("user_managed replication: %q", got)
	}

	if got := describeReplicationStatus(nil); got != "unspecified" {
		t.Fatalf("nil replication status: %q", got)
	}
	if got := describeReplicationStatus(&pb.ReplicationStatus{}); got != "unspecified" {
		t.Fatalf("empty replication status: %q", got)
	}
	if got := describeReplicationStatus(&pb.ReplicationStatus{
		ReplicationStatus: &pb.ReplicationStatus_Automatic{
			Automatic: &pb.ReplicationStatus_AutomaticStatus{
				CustomerManagedEncryption: &pb.CustomerManagedEncryptionStatus{KmsKeyVersionName: "kv1"},
			},
		},
	}); got != "automatic(cmek=kv1?)" {
		t.Fatalf("automatic cmek status: %q", got)
	}
	if got := describeReplicationStatus(&pb.ReplicationStatus{
		ReplicationStatus: &pb.ReplicationStatus_UserManaged{
			UserManaged: &pb.ReplicationStatus_UserManagedStatus{
				Replicas: []*pb.ReplicationStatus_UserManagedStatus_ReplicaStatus{
					{Location: "europe-west1", CustomerManagedEncryption: &pb.CustomerManagedEncryptionStatus{KmsKeyVersionName: "kv2/cryptoKeyVersions/7"}},
					{Location: "us-east1"},
				},
			},
		},
	}); got != "user_managed(europe-west1:cmek=kv2,us-east1:google-managed)" {
		t.Fatalf("user_managed status: %q", got)
	}
}
