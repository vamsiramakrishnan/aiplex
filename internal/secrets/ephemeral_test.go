package secrets

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pb "cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type ephemeralService struct {
	pb.UnimplementedSecretManagerServiceServer
	fault   string
	created atomic.Pointer[pb.CreateSecretRequest]
	adds    atomic.Int32
}

func (s *ephemeralService) CreateSecret(_ context.Context, req *pb.CreateSecretRequest) (*pb.Secret, error) {
	s.created.Store(req)
	switch s.fault {
	case "collision":
		return nil, status.Error(codes.AlreadyExists, "exists")
	case "no expiry":
		return &pb.Secret{Replication: req.Secret.Replication}, nil
	case "wrong replication":
		return &pb.Secret{Expiration: req.Secret.Expiration}, nil
	}
	return req.Secret, nil
}

func (s *ephemeralService) AddSecretVersion(_ context.Context, req *pb.AddSecretVersionRequest) (*pb.SecretVersion, error) {
	s.adds.Add(1)
	created := s.created.Load()
	if req.Parent != created.Parent+"/secrets/"+created.SecretId || string(req.Payload.Data) != "fixture" {
		return nil, status.Error(codes.InvalidArgument, "payload or parent mismatch")
	}
	version := "1"
	if s.fault == "unexpected version" {
		version = "2"
	}
	return &pb.SecretVersion{Name: "projects/1234567890/secrets/" + created.SecretId + "/versions/" + version}, nil
}

func TestEphemeralToolSessionVersion(t *testing.T) {
	ctx := context.Background()
	id := "aiplex-tool-session-" + strings.Repeat("a", 64)
	deadline := time.Now().Add(30 * time.Second)
	for _, fault := range []string{"", "collision", "no expiry", "wrong replication", "unexpected version"} {
		t.Run("create "+fault, func(t *testing.T) {
			service := &ephemeralService{fault: fault}
			m, err := wireManager(t, service).WithVersionPolicy("europe-west1", regionalKey)
			if err != nil {
				t.Fatal(err)
			}
			ref, err := m.CreateToolSessionVersion(ctx, id, []byte("fixture"), deadline)
			req := service.created.Load()
			if req.GetParent() != "projects/fixture-project" || req.GetSecretId() != id ||
				!req.Secret.GetExpireTime().AsTime().Equal(deadline.Add(toolSessionExpiryMargin).Truncate(time.Second)) ||
				!proto.Equal(req.Secret.GetReplication(), m.versionPolicy.replication()) {
				t.Fatal("missing absolute expiry or replication policy at creation")
			}
			if fault == "" {
				if err != nil || ref != "projects/fixture-project/secrets/"+id+"/versions/1" || service.adds.Load() != 1 {
					t.Fatalf("unexpected version %q or write error %v", ref, err)
				}
			} else if err == nil || ref != "" || (fault != "unexpected version" && service.adds.Load() != 0) {
				t.Fatal("failed to reject a collision or invalid provider reply")
			}
		})
	}
	t.Run("reject shared or expired before RPC", func(t *testing.T) {
		service := &ephemeralService{}
		m := wireManager(t, service)
		for _, invalid := range []string{"aiplex-oauth-session-" + strings.Repeat("a", 64), "aiplex-tool-tenant-shared", id + "/versions/1", id[:len(id)-1]} {
			if _, err := m.CreateToolSessionVersion(ctx, invalid, []byte("fixture"), deadline); err == nil {
				t.Fatal("accepted non-ephemeral secret")
			}
		}
		if _, err := m.CreateToolSessionVersion(ctx, id, []byte("fixture"), time.Now().Add(-time.Second)); err == nil || service.created.Load() != nil {
			t.Fatal("created a secret for an invalid owner or lifetime")
		}
	})
}
