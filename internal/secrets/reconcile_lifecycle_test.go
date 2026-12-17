package secrets

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pb "cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"golang.org/x/time/rate"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var fixedNow = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func clocked(t *testing.T, m *Manager, now time.Time, grace time.Duration) *Manager {
	t.Helper()
	view, err := m.WithSessionClock(SessionClock{Now: func() time.Time { return now }, Grace: grace})
	if err != nil {
		t.Fatal(err)
	}
	return view
}

// twoVersions returns a session whose version 1 was displaced by version 2
// at displaced. Version 1 is eligible once version 2 is grace old.
func twoVersions(displaced time.Time) *historyServer {
	h := newHistory(2)
	h.created = displaced.Add(-time.Hour)
	h.history[0].CreateTime = timestamppb.New(displaced.Add(-time.Minute))
	h.history[1].CreateTime = timestamppb.New(displaced)
	return h
}

func TestSessionReconcileGraceBoundary(t *testing.T) {
	displaced := fixedNow.Add(-24 * time.Hour)
	for _, grace := range []time.Duration{0, 90 * time.Minute} {
		effective := grace
		if effective == 0 {
			effective = DefaultSessionGrace
		}
		for _, tc := range []struct {
			name     string
			offset   time.Duration
			eligible bool
		}{
			{"just inside", -time.Nanosecond, false},
			{"exactly at", 0, true},
			{"just outside", time.Nanosecond, true},
		} {
			t.Run(effective.String()+" "+tc.name, func(t *testing.T) {
				h := twoVersions(displaced)
				now := displaced.Add(effective + tc.offset)
				m := clocked(t, wireManager(t, h), now, grace)
				lim := rate.NewLimiter(rate.Inf, 1)
				want := SessionReport{Sessions: 1, Active: 2, Skipped: 1, Complete: true}
				if tc.eligible {
					want = SessionReport{Sessions: 1, Active: 2, Eligible: 1, Complete: true}
				}
				if got, err := m.reconcile(t.Context(), 0, lim); err != nil || got != want {
					t.Fatalf("audit: got %+v, %v, want %+v", got, err, want)
				}
				got, err := m.reconcile(t.Context(), 1, lim)
				if err != nil || (got.Destroyed == 1) != tc.eligible {
					t.Fatalf("apply: got %+v, %v", got, err)
				}
				h.Lock()
				defer h.Unlock()
				if (len(h.requests) == 1) != tc.eligible {
					t.Fatal("destroyed inside the grace or missed an eligible version", h.requests)
				}
			})
		}
	}
}

func TestSessionReconcileOverdueScheduledDestructionBoundary(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset time.Duration
		ok     bool
	}{
		{"just overdue", -time.Nanosecond, false},
		{"exactly at grace", 0, true},
		{"within grace", time.Nanosecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := twoVersions(fixedNow.Add(-24 * time.Hour))
			h.history[0].State = pb.SecretVersion_DISABLED
			h.history[0].ScheduledDestroyTime = timestamppb.New(fixedNow.Add(-DefaultSessionGrace + tc.offset))
			got, err := clocked(t, wireManager(t, h), fixedNow, 0).reconcile(t.Context(), 0, rate.NewLimiter(rate.Inf, 1))
			if tc.ok != (err == nil) || got.Pending != 1 {
				t.Fatalf("got %+v, %v", got, err)
			}
			if !tc.ok && got.Failures.Ambiguous != 1 {
				t.Fatalf("overdue destruction not reported as ambiguous: %+v", got.Failures)
			}
		})
	}
}

func TestSessionClockRejectsNegativeGrace(t *testing.T) {
	m := wireManager(t, newHistory(1))
	if _, err := m.WithSessionClock(SessionClock{Grace: -time.Second}); err == nil {
		t.Fatal("accepted a negative grace")
	}
	view := clocked(t, m, fixedNow, 0)
	if m.clock.Now != nil || view.grace() != DefaultSessionGrace || !view.now().Equal(fixedNow) {
		t.Fatal("clock view changed the original or lost its defaults")
	}
}

func TestEphemeralToolSessionDeadlineUsesClock(t *testing.T) {
	id := "aiplex-tool-session-" + strings.Repeat("a", 64)
	service := &ephemeralService{}
	m := clocked(t, wireManager(t, service), fixedNow, 0)
	if _, err := m.CreateToolSessionVersion(t.Context(), id, []byte("fixture"), fixedNow); err == nil || service.created.Load() != nil {
		t.Fatal("accepted a deadline equal to the clock")
	}
	deadline := fixedNow.Add(time.Nanosecond)
	if _, err := m.CreateToolSessionVersion(t.Context(), id, []byte("fixture"), deadline); err != nil {
		t.Fatal(err)
	}
	if got := service.created.Load().Secret.GetExpireTime().AsTime(); !got.Equal(fixedNow.Add(toolSessionExpiryMargin)) {
		t.Fatalf("expiry %v", got)
	}
}

// pageServer serves versions 1..n in pages of the given sizes.
type pageServer struct {
	pb.UnimplementedSecretManagerServiceServer
	pages    [][]int
	failPage int
	requests atomic.Int32
}

func (s *pageServer) ListSecretVersions(_ context.Context, req *pb.ListSecretVersionsRequest) (*pb.ListSecretVersionsResponse, error) {
	s.requests.Add(1)
	page := 0
	if req.PageToken != "" {
		page, _ = strconv.Atoi(req.PageToken)
	}
	if page == s.failPage {
		return nil, status.Error(codes.PermissionDenied, "provider detail "+fixtureSession)
	}
	out := &pb.ListSecretVersionsResponse{}
	for _, n := range s.pages[page] {
		out.Versions = append(out.Versions, &pb.SecretVersion{Name: fixtureProject + fixtureSession + "/versions/" + strconv.Itoa(n)})
	}
	if page+1 < len(s.pages) {
		out.NextPageToken = strconv.Itoa(page + 1)
	}
	return out, nil
}

func listWith(t *testing.T, s *pageServer, burst int, visit func(*pb.SecretVersion) error) ([]string, error) {
	t.Helper()
	m := wireManager(t, s)
	// A zero rate allows exactly burst waits. With any deadline, a further
	// wait fails at once instead of blocking forever.
	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	it := m.client.ListSecretVersions(ctx, &pb.ListSecretVersionsRequest{Parent: fixtureProject + fixtureSession})
	var seen []string
	err := paged(ctx, it, func() bool { return it.Response != nil }, rate.NewLimiter(0, burst), func(v *pb.SecretVersion) error {
		seen = append(seen, strings.TrimPrefix(v.GetName(), fixtureProject+fixtureSession+"/versions/"))
		return visit(v)
	})
	return seen, err
}

func TestPagedWaitsOncePerPageAndStopsWithoutExtraRequest(t *testing.T) {
	ok := func(*pb.SecretVersion) error { return nil }
	for _, pages := range [][][]int{{{}}, {{3}}, {{6, 5}, {4, 3}, {2, 1}}} {
		s := &pageServer{pages: pages, failPage: -1}
		seen, err := listWith(t, s, len(pages), ok)
		var want []string
		for _, p := range pages {
			for _, n := range p {
				want = append(want, strconv.Itoa(n))
			}
		}
		if err != nil || strings.Join(seen, ",") != strings.Join(want, ",") || int(s.requests.Load()) != len(pages) {
			t.Fatalf("pages %v: seen %v, %d requests, %v", pages, seen, s.requests.Load(), err)
		}
		if len(pages) > 1 {
			// One wait short of the page count must stop before the last page.
			s = &pageServer{pages: pages, failPage: -1}
			seen, err = listWith(t, s, len(pages)-1, ok)
			if err == nil || errors.Is(err, errSessionHistory) || int(s.requests.Load()) != len(pages)-1 || len(seen) != 4 {
				t.Fatalf("budget not applied per page: %v, %d requests, %v", seen, s.requests.Load(), err)
			}
		}
	}
}

func TestPagedClassifiesListFailureAndPassesVisitErrors(t *testing.T) {
	s := &pageServer{pages: [][]int{{4, 3}, {2, 1}}, failPage: 1}
	seen, err := listWith(t, s, 2, func(*pb.SecretVersion) error { return nil })
	var se *SessionError
	if !errors.As(err, &se) || se.Kind != SessionListFailed || se.Code != codes.PermissionDenied ||
		!errors.Is(err, errSessionHistory) || strings.Contains(err.Error(), fixtureSession) || len(seen) != 2 {
		t.Fatalf("list failure: %v %v", seen, err)
	}
	stop := errors.New("stop")
	s = &pageServer{pages: [][]int{{4, 3}, {2, 1}}, failPage: -1}
	seen, err = listWith(t, s, 2, func(*pb.SecretVersion) error { return stop })
	if !errors.Is(err, stop) || len(seen) != 1 || s.requests.Load() != 1 {
		t.Fatalf("visit error: %v %v", seen, err)
	}
}

func kindOf(err error) SessionErrorKind {
	var se *SessionError
	if errors.As(err, &se) {
		return se.Kind
	}
	return 0
}

func TestSessionReconcileReportsFailureKinds(t *testing.T) {
	for fault, want := range map[string]SessionFailures{
		"page": {List: 1}, "alias": {Ambiguous: 1}, "disabled": {Ambiguous: 1}, "unrelated": {Name: 1},
		"stamp": {Ambiguous: 1}, "empty": {Ambiguous: 1}, "order": {Ambiguous: 1}, "etag": {Ambiguous: 1},
		"changed": {Destroy: 1}, "overdue": {Ambiguous: 1},
	} {
		t.Run(fault, func(t *testing.T) {
			h := ambiguousHistory(fault)
			got, err := wireManager(t, h).reconcile(t.Context(), 10, rate.NewLimiter(rate.Inf, 1))
			if got.Failures != want || kindOf(err) != SessionIncomplete || !errors.Is(err, errSessionHistory) ||
				strings.Contains(err.Error(), "provider detail") || strings.Contains(err.Error(), fixtureSession) {
				t.Fatalf("got %+v, %v, want %+v", got.Failures, err, want)
			}
		})
	}
}

// inventoryFault changes only the project listing.
type inventoryFault struct {
	*historyServer
	listing string
}

func (s *inventoryFault) ListSecrets(ctx context.Context, req *pb.ListSecretsRequest) (*pb.ListSecretsResponse, error) {
	session := &pb.Secret{Name: fixtureProject + fixtureSession, CreateTime: timestamppb.New(s.created)}
	switch s.listing {
	case "error":
		return nil, status.Error(codes.PermissionDenied, "provider detail")
	case "duplicate":
		return &pb.ListSecretsResponse{Secrets: []*pb.Secret{session, session}}, nil
	case "project":
		return &pb.ListSecretsResponse{Secrets: []*pb.Secret{{Name: "projects/other-project/secrets/" + fixtureSession, CreateTime: session.CreateTime}}}, nil
	case "malformed":
		return &pb.ListSecretsResponse{Secrets: []*pb.Secret{{Name: "projects/fixture-project/" + fixtureSession}}}, nil
	case "stamp":
		return &pb.ListSecretsResponse{Secrets: []*pb.Secret{{Name: fixtureProject + fixtureSession}}}, nil
	}
	return s.historyServer.ListSecrets(ctx, req)
}

func TestSessionReconcileInventoryErrorKinds(t *testing.T) {
	for listing, want := range map[string]SessionErrorKind{
		"error": SessionListFailed, "duplicate": SessionAmbiguousHistory, "project": SessionUnexpectedName,
		"malformed": SessionUnexpectedName, "stamp": SessionAmbiguousHistory,
	} {
		t.Run(listing, func(t *testing.T) {
			h := &inventoryFault{historyServer: newHistory(3), listing: listing}
			got, err := wireManager(t, h).reconcile(t.Context(), 0, rate.NewLimiter(rate.Inf, 1))
			if kindOf(err) != want || !errors.Is(err, errSessionHistory) || got.Complete || strings.Contains(err.Error(), "provider detail") {
				t.Fatalf("got %+v, %v, want %v", got, err, want)
			}
		})
	}
	if _, err := (*Manager)(nil).reconcile(t.Context(), 0, rate.NewLimiter(rate.Inf, 1)); kindOf(err) != SessionInvalidRequest {
		t.Fatal(err)
	}
}

func TestSessionRepairErrorKinds(t *testing.T) {
	h := newHistory(2)
	m := wireManager(t, h)
	base := fixtureProject + fixtureSession + "/versions/"
	for committed, want := range map[string]SessionErrorKind{
		base + "latest": SessionInvalidRequest,
		fixtureProject + SessionPrefix + strings.Repeat("b", 64) + "/versions/2": SessionInvalidRequest,
		base + "3": SessionReadFailed,
		base + "4": SessionReadFailed,
	} {
		err := m.EnsurePredecessorRetired(t.Context(), fixtureSession, committed)
		if kindOf(err) != want || !errors.Is(err, errSessionHistory) {
			t.Fatalf("%s: %v, want %v", committed, err, want)
		}
	}
	var se *SessionError
	if err := m.EnsurePredecessorRetired(t.Context(), fixtureSession, base+"3"); !errors.As(err, &se) || se.Code != codes.NotFound {
		t.Fatalf("read failure lost its code: %v", err)
	}
	h.Lock()
	h.fault = "changed"
	h.Unlock()
	if err := m.EnsurePredecessorRetired(t.Context(), fixtureSession, base+"2"); kindOf(err) != SessionDestroyFailed {
		t.Fatal(err)
	}
}
