package secrets

import (
	"context"
	"errors"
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
	regionalKey       = "projects/key-project/locations/asia-south1/keyRings/keys/cryptoKeys/session"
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
			Location: "asia-south1", CustomerManagedEncryption: &pb.CustomerManagedEncryptionStatus{KmsKeyVersionName: regionalKey + "/cryptoKeyVersions/5"},
		}}},
	}}}
	base := wireManager(t, backend)
	m, err := base.WithVersionPolicy("asia-south1", regionalKey)
	if err != nil || base.versionPolicy != nil {
		t.Fatalf("scoped manager: %v", err)
	}
	committed, err := m.PutVersion(ctx, testSessionID, []byte("fixture"))
	if err != nil || committed != testSessionParent+"/versions/3" {
		t.Fatal(committed, err)
	}
	replicas := backend.created.Load().GetUserManaged().GetReplicas()
	if len(replicas) != 1 || replicas[0].Location != "asia-south1" || replicas[0].GetCustomerManagedEncryption().GetKmsKeyName() != regionalKey {
		t.Fatalf("replication: %v", replicas)
	}
	_, actual, err := m.GetLatestVersion(ctx, testSessionID)
	if err != nil || actual != committed {
		t.Fatal(actual, err)
	}
	previous, err := PreviousVersion(testSessionID, committed)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.DestroyVersion(ctx, previous); err != nil {
		t.Fatal(err)
	}
	if err := m.DestroyVersion(ctx, sdkSessionVersion); err == nil || backend.destroys.Load() != 1 {
		t.Fatal("accepted caller-provided numeric project")
	}
}

func TestVersionPolicyReusesCompatibleSecret(t *testing.T) {
	backend := &versionWireServer{existing: (&versionPolicy{location: "asia-south1"}).replication()}
	m, err := wireManager(t, backend).WithVersionPolicy("asia-south1", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.PutVersion(t.Context(), testSessionID, []byte("fixture")); err != nil || backend.adds.Load() != 1 || backend.created.Load() != nil {
		t.Fatalf("refresh attempted to recreate an existing secret or failed: %v", err)
	}
}

func TestVersionPolicyRejectsPreexistingMismatchBeforePayload(t *testing.T) {
	for _, existing := range []*pb.Replication{
		(*versionPolicy)(nil).replication(),
		(&versionPolicy{location: "asia-south1"}).replication(),
		(&versionPolicy{location: "asia-south1", key: regionalKey + "-other"}).replication(),
	} {
		backend := &versionWireServer{existing: existing}
		m, err := wireManager(t, backend).WithVersionPolicy("asia-south1", regionalKey)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.PutVersion(t.Context(), testSessionID, []byte("fixture")); err == nil || backend.adds.Load() != 0 {
			t.Fatal("appended to incompatible secret")
		}
		if _, _, err := m.GetLatestVersion(t.Context(), testSessionID); err == nil || backend.reads.Load() != 0 {
			t.Fatal("read unchecked version")
		}
	}
}

func TestVersionPolicyValidationAndDefaults(t *testing.T) {
	base := wireManager(t, &versionWireServer{})
	for _, tc := range []struct{ location, key string }{
		{"global", ""}, {"global", globalKey}, {"asia-south1", globalKey}, {"", regionalKey},
		{"asia-south1", regionalKey + "/cryptoKeyVersions/1"}, {"asia-south1", "key-material"}, {"asia south1", ""},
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
		if m.versionPolicy.matches(observed) != (name == globalKey+"/versions/2") {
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

type steadyStateVersionServer struct {
	pb.UnimplementedSecretManagerServiceServer
	currentVersion  atomic.Pointer[string]
	observed        atomic.Pointer[pb.ReplicationStatus]
	getVersionCalls atomic.Int32
	accessCalls     atomic.Int32
}

func (s *steadyStateVersionServer) GetSecretVersion(_ context.Context, req *pb.GetSecretVersionRequest) (*pb.SecretVersion, error) {
	s.getVersionCalls.Add(1)
	ver := *s.currentVersion.Load()
	return &pb.SecretVersion{Name: ver, ReplicationStatus: s.observed.Load()}, nil
}

func (s *steadyStateVersionServer) AccessSecretVersion(_ context.Context, req *pb.AccessSecretVersionRequest) (*pb.AccessSecretVersionResponse, error) {
	s.accessCalls.Add(1)
	ver := *s.currentVersion.Load()
	return &pb.AccessSecretVersionResponse{Name: ver, Payload: &pb.SecretPayload{Data: []byte("payload-" + ver)}}, nil
}

func TestVersionPolicyCachesSteadyStateReadsWithoutGetSecretVersion(t *testing.T) {
	ctx := t.Context()
	compliant := &pb.ReplicationStatus{ReplicationStatus: &pb.ReplicationStatus_UserManaged{
		UserManaged: &pb.ReplicationStatus_UserManagedStatus{Replicas: []*pb.ReplicationStatus_UserManagedStatus_ReplicaStatus{{
			Location: "asia-south1", CustomerManagedEncryption: &pb.CustomerManagedEncryptionStatus{KmsKeyVersionName: regionalKey + "/cryptoKeyVersions/1"},
		}}},
	}}
	srv := &steadyStateVersionServer{}
	v3 := "projects/1234567890/secrets/" + testSessionID + "/versions/3"
	srv.currentVersion.Store(&v3)
	srv.observed.Store(compliant)

	m, err := wireManager(t, srv).WithVersionPolicy("asia-south1", regionalKey)
	if err != nil {
		t.Fatal(err)
	}
	// First read checks GetSecretVersion once before payload access.
	if _, ref, err := m.GetLatestVersion(ctx, testSessionID); err != nil || ref != testSessionParent+"/versions/3" {
		t.Fatalf("first read: ref=%q err=%v", ref, err)
	}
	if srv.getVersionCalls.Load() != 1 || srv.accessCalls.Load() != 1 {
		t.Fatalf("after first read: getVersion=%d access=%d, want 1/1", srv.getVersionCalls.Load(), srv.accessCalls.Load())
	}

	// Steady-state reads of the same immutable version skip GetSecretVersion completely.
	for range 10 {
		if _, ref, err := m.GetLatestVersion(ctx, testSessionID); err != nil || ref != testSessionParent+"/versions/3" {
			t.Fatalf("steady-state read: ref=%q err=%v", ref, err)
		}
	}
	if srv.getVersionCalls.Load() != 1 || srv.accessCalls.Load() != 11 {
		t.Fatalf("after steady-state reads: getVersion=%d access=%d, want 1/11", srv.getVersionCalls.Load(), srv.accessCalls.Load())
	}

	// A new version written by another replica is verified once, then cached.
	v4 := "projects/1234567890/secrets/" + testSessionID + "/versions/4"
	srv.currentVersion.Store(&v4)
	for range 5 {
		if _, ref, err := m.GetLatestVersion(ctx, testSessionID); err != nil || ref != testSessionParent+"/versions/4" {
			t.Fatalf("v4 read: ref=%q err=%v", ref, err)
		}
	}
	if srv.getVersionCalls.Load() != 2 || srv.accessCalls.Load() != 16 {
		t.Fatalf("after v4 reads: getVersion=%d access=%d, want 2/16", srv.getVersionCalls.Load(), srv.accessCalls.Load())
	}

	// A non-compliant new version is rejected with VersionPolicyMismatchError and forgets secret verification.
	v5 := "projects/1234567890/secrets/" + testSessionID + "/versions/5"
	srv.currentVersion.Store(&v5)
	srv.observed.Store(&pb.ReplicationStatus{ReplicationStatus: &pb.ReplicationStatus_Automatic{Automatic: &pb.ReplicationStatus_AutomaticStatus{}}})
	_, _, err = m.GetLatestVersion(ctx, testSessionID)
	var mismatch *VersionPolicyMismatchError
	if !errors.As(err, &mismatch) || mismatch.SecretID != testSessionID || mismatch.ExpectedLocation != "asia-south1" || mismatch.ActualSummary != "automatic(google-managed)" {
		t.Fatalf("expected VersionPolicyMismatchError with safe metadata, got %T %v (%+v)", err, err, mismatch)
	}
}

func TestDescribeReplicationAndMismatchError(t *testing.T) {
	if got := (&VersionPolicyMismatchError{OnWrite: true}).Error(); !strings.Contains(got, "secret does not meet") {
		t.Fatalf("unexpected OnWrite error: %q", got)
	}
	if got := (&VersionPolicyMismatchError{OnWrite: false}).Error(); !strings.Contains(got, "secret version does not meet") {
		t.Fatalf("unexpected read error: %q", got)
	}

	var nilPolicy *versionPolicy
	if nilPolicy.isSecretVerified("s") || nilPolicy.isVersionVerified("v") {
		t.Fatal("nil versionPolicy must report false")
	}
	nilPolicy.markVersionVerified("v")
	nilPolicy.markVerified("s", "v")
	nilPolicy.forgetSecret("s")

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
					{Location: "europe-west1"},
				},
			},
		},
	}); got != "user_managed(us-central1:cmek=k2,europe-west1:google-managed)" {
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
	}); got != "automatic(cmek=kv1)" {
		t.Fatalf("automatic cmek status: %q", got)
	}
	if got := describeReplicationStatus(&pb.ReplicationStatus{
		ReplicationStatus: &pb.ReplicationStatus_UserManaged{
			UserManaged: &pb.ReplicationStatus_UserManagedStatus{
				Replicas: []*pb.ReplicationStatus_UserManagedStatus_ReplicaStatus{
					{Location: "asia-south1", CustomerManagedEncryption: &pb.CustomerManagedEncryptionStatus{KmsKeyVersionName: "kv2"}},
					{Location: "us-east1"},
				},
			},
		},
	}); got != "user_managed(asia-south1:cmek=kv2,us-east1:google-managed)" {
		t.Fatalf("user_managed status: %q", got)
	}
}
