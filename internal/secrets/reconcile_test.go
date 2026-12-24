package secrets

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	pb "cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"golang.org/x/time/rate"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const fixtureProject = "projects/fixture-project/secrets/"

var fixtureSession = SessionPrefix + strings.Repeat("a", 64)

type historyServer struct {
	pb.UnimplementedSecretManagerServiceServer
	sync.Mutex
	created  time.Time
	history  []*pb.SecretVersion
	requests []string
	fault    string
}

func newHistory(count int) *historyServer {
	h := &historyServer{created: time.Now().Add(-24 * time.Hour)}
	for n := 1; n <= count; n++ {
		h.history = append(h.history, &pb.SecretVersion{
			Name:  "projects/1234567890/secrets/" + fixtureSession + "/versions/" + strconv.Itoa(n),
			State: pb.SecretVersion_ENABLED, Etag: fmt.Sprintf("version-%d", n),
			CreateTime: timestamppb.New(h.created.Add(time.Duration(n) * time.Minute)),
		})
	}
	return h
}

func (s *historyServer) ListSecrets(_ context.Context, req *pb.ListSecretsRequest) (*pb.ListSecretsResponse, error) {
	if req.Parent != "projects/fixture-project" || req.Filter != "name:"+SessionPrefix {
		return nil, status.Error(codes.InvalidArgument, "unscoped inventory")
	}
	if req.PageToken == "" {
		return &pb.ListSecretsResponse{Secrets: []*pb.Secret{{Name: fixtureProject + "other-" + fixtureSession}, {Name: fixtureProject + fixtureSession + "-backup"}}, NextPageToken: "next"}, nil
	}
	return &pb.ListSecretsResponse{Secrets: []*pb.Secret{{Name: "projects/1234567890/secrets/" + fixtureSession, CreateTime: timestamppb.New(s.created)}}}, nil
}

func (s *historyServer) ListSecretVersions(_ context.Context, req *pb.ListSecretVersionsRequest) (*pb.ListSecretVersionsResponse, error) {
	s.Lock()
	defer s.Unlock()
	if req.Parent != fixtureProject+fixtureSession || req.Filter != "state:(ENABLED OR DISABLED)" {
		return nil, status.Error(codes.PermissionDenied, "incorrect parent")
	}
	end := len(s.history)
	if req.PageToken != "" {
		if s.fault == "page" {
			return nil, status.Error(codes.PermissionDenied, "provider detail")
		}
		end, _ = strconv.Atoi(req.PageToken)
	}
	out := &pb.ListSecretVersionsResponse{}
	for i := end - 1; i >= 0; i-- {
		v := s.history[i]
		if v.State == pb.SecretVersion_DESTROYED {
			continue
		}
		out.Versions = append(out.Versions, proto.Clone(v).(*pb.SecretVersion))
		if len(out.Versions) == 7 && i > 0 {
			out.NextPageToken = strconv.Itoa(i)
			break
		}
	}
	return out, nil
}

func (s *historyServer) GetSecretVersion(_ context.Context, req *pb.GetSecretVersionRequest) (*pb.SecretVersion, error) {
	s.Lock()
	defer s.Unlock()
	id := strings.TrimPrefix(req.Name, fixtureProject+fixtureSession+"/versions/")
	n, _ := strconv.Atoi(id)
	if id == "latest" {
		n = len(s.history)
		if s.fault == "alias" {
			n--
		}
	}
	if n < 1 || n > len(s.history) {
		return nil, status.Error(codes.NotFound, "absent")
	}
	return proto.Clone(s.history[n-1]).(*pb.SecretVersion), nil
}

func (s *historyServer) DestroySecretVersion(_ context.Context, req *pb.DestroySecretVersionRequest) (*pb.SecretVersion, error) {
	s.Lock()
	defer s.Unlock()
	s.requests = append(s.requests, req.Name)
	n, _ := strconv.Atoi(strings.TrimPrefix(req.Name, fixtureProject+fixtureSession+"/versions/"))
	if n < 1 || n >= len(s.history) {
		return nil, status.Error(codes.InvalidArgument, "unexpected target")
	}
	v := s.history[n-1]
	if v.State == pb.SecretVersion_DESTROYED || v.ScheduledDestroyTime != nil {
		return nil, status.Error(codes.FailedPrecondition, "already retired")
	}
	if req.Etag == "" || req.Etag != v.Etag || s.fault == "changed" {
		return nil, status.Error(codes.FailedPrecondition, "stale provider detail")
	}
	v.State = pb.SecretVersion_DESTROYED
	if s.fault == "lost" {
		return nil, status.Error(codes.Unknown, "lost provider detail")
	}
	if s.fault == "delay" {
		v.State = pb.SecretVersion_DISABLED
		v.ScheduledDestroyTime = timestamppb.New(s.created.Add(25 * time.Hour))
	}
	return proto.Clone(v).(*pb.SecretVersion), nil
}

// All tests use the production gRPC client on an in-process transport.
// AccessSecretVersion is deliberately unimplemented.
func TestSessionReconcileUpgradeAndRestart(t *testing.T) {
	h := newHistory(101)
	lim := rate.NewLimiter(rate.Inf, 1)
	check := func(apply int, want SessionReport) {
		t.Helper()
		got, err := wireManager(t, h).reconcile(t.Context(), apply, lim)
		if err != nil || got != want {
			t.Fatalf("got %+v, %v, want %+v", got, err, want)
		}
	}
	check(0, SessionReport{Sessions: 1, Active: 101, Eligible: 100, Complete: true})
	check(25, SessionReport{Sessions: 1, Active: 101, Eligible: 100, Destroyed: 25, Skipped: 75, Complete: true})
	check(100, SessionReport{Sessions: 1, Active: 76, Eligible: 75, Destroyed: 75, Complete: true})
	check(100, SessionReport{Sessions: 1, Active: 1, Complete: true})
	h.Lock()
	defer h.Unlock()
	if len(h.requests) != 100 || h.history[100].State != pb.SecretVersion_ENABLED {
		t.Fatal("retry changed the current session or repeated work")
	}
}

// ambiguousHistory returns ten versions with one named fault.
func ambiguousHistory(fault string) *historyServer {
	h := newHistory(10)
	h.fault = fault
	switch fault {
	case "disabled":
		h.history[9].State = pb.SecretVersion_DISABLED
	case "unrelated":
		h.history[0].Name = fixtureProject + "other/versions/1"
	case "stamp":
		h.history[0].CreateTime = timestamppb.New(h.created.Add(-time.Hour))
	case "empty":
		h.history = nil
	case "order":
		h.history[1], h.history[0] = h.history[0], h.history[1]
	case "etag":
		h.history[0].Etag = ""
	case "overdue":
		h.history[0].State = pb.SecretVersion_DISABLED
		h.history[0].ScheduledDestroyTime = timestamppb.New(time.Now().Add(-2 * time.Hour))
	}
	return h
}

func TestSessionReconcileRejectsAmbiguousHistory(t *testing.T) {
	for _, fault := range []string{"page", "alias", "disabled", "unrelated", "stamp", "order", "etag", "changed", "overdue"} {
		t.Run(fault, func(t *testing.T) {
			h := ambiguousHistory(fault)
			got, err := wireManager(t, h).reconcile(t.Context(), 10, rate.NewLimiter(rate.Inf, 1))
			if err == nil || got.Complete || got.Failed != 1 || got.Destroyed != 0 || strings.Contains(err.Error(), "provider detail") {
				t.Fatalf("unconfirmed history: %+v %v", got, err)
			}
			h.Lock()
			defer h.Unlock()
			if len(h.requests) > 0 && !(fault == "changed" && len(h.requests) == 1) {
				t.Fatal("unsafe write", h.requests)
			}
		})
	}
}

func TestSessionReconcilePendingAndUncertainWrites(t *testing.T) {
	for _, fault := range []string{"lost", "delay"} {
		t.Run(fault, func(t *testing.T) {
			h := newHistory(3)
			h.fault = fault
			h.history[2].CreateTime = timestamppb.Now()
			m := wireManager(t, h)
			lim := rate.NewLimiter(rate.Inf, 1)
			got, err := m.reconcile(t.Context(), 1, lim)
			if got.Skipped != 1 || got.Eligible != 1 || got.Destroyed != 0 {
				t.Fatalf("grace: %+v", got)
			}
			if fault == "lost" && (got.Complete || err == nil) {
				t.Fatal("ambiguous receipt reported as success")
			}
			if fault == "delay" && (got.Scheduled != 1 || err != nil) {
				t.Fatal("lost scheduled retirement", got, err)
			}
			again, err := m.reconcile(t.Context(), 2, lim)
			if err != nil || again.Eligible != 0 || (fault == "delay" && again.Pending != 1) {
				t.Fatal("did not converge", again, err)
			}
			h.Lock()
			defer h.Unlock()
			if len(h.requests) != 1 || h.requests[0] != fixtureProject+fixtureSession+"/versions/1" {
				t.Fatal("replayed an ambiguous or pending mutation", h.requests)
			}
		})
	}
}

func TestSessionReconcileFrequentRefreshCannotMaskBacklog(t *testing.T) {
	h := newHistory(4)
	h.history[3].CreateTime = timestamppb.Now()
	h.history[2].State = pb.SecretVersion_DESTROYED
	h.history[1].State = pb.SecretVersion_DISABLED
	got, err := wireManager(t, h).reconcile(t.Context(), 10, rate.NewLimiter(rate.Inf, 1))
	if err != nil || got.Active != 3 || got.Destroyed != 2 || !got.Complete {
		t.Fatalf("fresh head hid historical versions: %+v, %v", got, err)
	}
}

func TestSessionReconcileCountsSecretsWithoutACurrentVersion(t *testing.T) {
	for name, tc := range map[string]struct {
		states  []pb.SecretVersion_State // oldest first
		pending []bool
		empty   int
	}{
		"all destroyed":          {[]pb.SecretVersion_State{pb.SecretVersion_DESTROYED, pb.SecretVersion_DESTROYED}, []bool{false, false}, 1},
		"destruction scheduled":  {[]pb.SecretVersion_State{pb.SecretVersion_DESTROYED, pb.SecretVersion_DISABLED}, []bool{false, true}, 1},
		"older one still active": {[]pb.SecretVersion_State{pb.SecretVersion_ENABLED, pb.SecretVersion_DISABLED}, []bool{false, true}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHistory(2)
			for i := range h.history {
				h.history[i].State = tc.states[i]
				if tc.pending[i] {
					h.history[i].ScheduledDestroyTime = timestamppb.New(h.created.Add(25 * time.Hour))
				}
			}
			got, err := wireManager(t, h).reconcile(t.Context(), 10, rate.NewLimiter(rate.Inf, 1))
			if got.Empty != tc.empty || got.Failed != 1-tc.empty || got.Complete != (tc.empty == 1) || (err == nil) != (tc.empty == 1) || len(h.requests) != 0 {
				t.Fatalf("got %+v, %v, writes %v", got, err, h.requests)
			}
		})
	}
}
