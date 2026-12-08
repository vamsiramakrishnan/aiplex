package identityplex

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/membership"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

type stubAuthority struct {
	name    string
	source  string
	resolve func(context.Context, membership.Query, time.Time) (membership.Snapshot, error)
}

func (s *stubAuthority) Resolve(ctx context.Context, q membership.Query, at time.Time) (membership.Snapshot, error) {
	return s.resolve(ctx, q, at)
}

func (s *stubAuthority) ConfigurationDigest() string {
	return membership.Digest(s.name + ":" + s.source)
}
func (s *stubAuthority) Name() string   { return s.name }
func (s *stubAuthority) Source() string { return s.source }

func testMembershipQuery() membership.Query {
	return membership.Query{
		TenantID:      "tenant-a",
		SubjectID:     "principal-alice",
		Kind:          "human",
		Issuer:        "https://accounts.google.com",
		PoolID:        "user-federation/tenant-a",
		NativeSubject: "1234567890",
		Role:          "principal",
	}
}

func TestMembershipBrokerNativeAndLegacyCompatibility(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	q := testMembershipQuery()
	nativeSource := "google-cloud-identity:example.com"
	auth := &stubAuthority{
		name:   "directory:google-cloud-identity",
		source: nativeSource,
		resolve: func(_ context.Context, q membership.Query, at time.Time) (membership.Snapshot, error) {
			return membership.Snapshot{
				Version:   membership.Version,
				Query:     q,
				Authority: "directory:google-cloud-identity",
				Ref:       contracts.SnapshotRef{ID: "dir:google", Version: "v1"},
				Groups: []membership.Group{
					{Source: nativeSource, ID: "sec@example.com"},
					{Source: nativeSource, ID: "eng@example.com"},
				},
				Complete:  true,
				Expanded:  true,
				IssuedAt:  at,
				ExpiresAt: at.Add(3 * time.Minute),
			}, nil
		},
	}

	broker, err := NewMembershipBroker(MembershipBrokerConfig{
		Authority:          auth,
		DeriveLegacySource: true,
		Clock:              func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewMembershipBroker: %v", err)
	}

	view, err := broker.Resolve(context.Background(), q)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	wantLegacy := LegacyMembershipSource(q.Issuer, q.PoolID)
	if !strings.HasPrefix(wantLegacy, "source-") || len(wantLegacy) != len("source-")+64 {
		t.Fatalf("unexpected legacy source %q", wantLegacy)
	}
	if !view.Available || view.Source != nativeSource || view.LegacySource != wantLegacy {
		t.Fatalf("unexpected GroupView metadata: %+v", view)
	}
	if strings.Join(view.BareIDs, ",") != "eng@example.com,sec@example.com" {
		t.Fatalf("BareIDs = %v", view.BareIDs)
	}
	// Matches BOTH native directory GroupRefs and legacy "source-<sha256>" GroupRefs.
	for _, wantRef := range []quotaplex.GroupRef{
		{Source: nativeSource, ID: "eng@example.com"},
		{Source: nativeSource, ID: "sec@example.com"},
		{Source: wantLegacy, ID: "eng@example.com"},
		{Source: wantLegacy, ID: "sec@example.com"},
	} {
		if !slices.Contains(view.Groups, wantRef) || !view.Matches(wantRef, now) {
			t.Fatalf("missing expected GroupRef %+v in %+v", wantRef, view.Groups)
		}
	}

	// Converts cleanly to quotaplex.Membership while fresh, and fails closed once expired.
	qm, err := view.ToQuotaMembership(contracts.SnapshotRef{ID: "m1", Version: "1"}, "tenant-a", "principal-alice", now)
	if err != nil || len(qm.Groups) != 4 {
		t.Fatalf("ToQuotaMembership: %+v %v", qm, err)
	}
	expiredAt := now.Add(3 * time.Minute)
	if view.ValidAt(expiredAt) || view.Matches(quotaplex.GroupRef{Source: nativeSource, ID: "eng@example.com"}, expiredAt) {
		t.Fatal("expired GroupView must fail closed")
	}
	if _, err := view.ToQuotaMembership(contracts.SnapshotRef{ID: "m1", Version: "1"}, "tenant-a", "principal-alice", expiredAt); !errors.Is(err, membership.ErrUnavailable) {
		t.Fatalf("expired ToQuotaMembership: got %v, want ErrUnavailable", err)
	}
}

func TestMembershipBrokerCachingInvalidationAndFailClosed(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	q := testMembershipQuery()
	var calls atomic.Int32
	var failCalls atomic.Bool
	auth := &stubAuthority{
		name:   "directory:google-cloud-identity",
		source: "google-cloud-identity:example.com",
		resolve: func(_ context.Context, q membership.Query, at time.Time) (membership.Snapshot, error) {
			calls.Add(1)
			if failCalls.Load() {
				return membership.Snapshot{}, membership.ErrUnavailable
			}
			return membership.Snapshot{
				Version:   membership.Version,
				Query:     q,
				Authority: "directory:google-cloud-identity",
				Ref:       contracts.SnapshotRef{ID: "dir:google", Version: "v1"},
				Groups:    []membership.Group{{Source: "google-cloud-identity:example.com", ID: "eng@example.com"}},
				Complete:  true,
				Expanded:  true,
				IssuedAt:  at,
				ExpiresAt: at.Add(2 * time.Minute),
			}, nil
		},
	}

	broker, err := NewMembershipBroker(MembershipBrokerConfig{
		Authority:    auth,
		CacheTTL:     time.Minute,
		LegacySource: "source-custom",
		Clock:        clock,
	})
	if err != nil {
		t.Fatalf("NewMembershipBroker: %v", err)
	}

	v1, err := broker.Resolve(context.Background(), q)
	if err != nil || !v1.Available {
		t.Fatalf("first resolve: %+v %v", v1, err)
	}
	// Cached hit within 1m TTL.
	advance(30 * time.Second)
	v2, err := broker.Resolve(context.Background(), q)
	if err != nil || !v2.Available || calls.Load() != 1 {
		t.Fatalf("expected cached hit: calls=%d err=%v", calls.Load(), err)
	}

	// Invalidate forces re-fetch; if authority fails, broker fails closed with Available=false and Groups=nil.
	if err := broker.Invalidate(q, clock()); err != nil {
		t.Fatalf("Invalidate: %v", err)
	}
	failCalls.Store(true)
	v3, err := broker.Resolve(context.Background(), q)
	if err == nil || v3.Available || v3.Groups != nil || v3.UnavailableReason == "" {
		t.Fatalf("expected fail-closed unavailable view, got %+v err=%v", v3, err)
	}
	if v3.Matches(quotaplex.GroupRef{Source: "google-cloud-identity:example.com", ID: "eng@example.com"}, clock()) {
		t.Fatal("unavailable GroupView matched a group")
	}

	// Authoritative empty list succeeds cleanly.
	failCalls.Store(false)
	auth.resolve = func(_ context.Context, q membership.Query, at time.Time) (membership.Snapshot, error) {
		return membership.Snapshot{
			Version:   membership.Version,
			Query:     q,
			Authority: "directory:google-cloud-identity",
			Ref:       contracts.SnapshotRef{ID: "dir:google", Version: "v2"},
			Groups:    []membership.Group{},
			Complete:  true,
			Expanded:  true,
			IssuedAt:  at,
			ExpiresAt: at.Add(2 * time.Minute),
		}, nil
	}
	v4, err := broker.Resolve(context.Background(), q)
	if err != nil || !v4.Available || v4.Groups == nil || len(v4.Groups) != 0 || len(v4.BareIDs) != 0 {
		t.Fatalf("authoritative empty failed: %+v %v", v4, err)
	}
}

func TestMembershipBrokerRejectsExpiredOrSpoofedSnapshots(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	q := testMembershipQuery()

	for name, mutate := range map[string]func(*membership.Snapshot){
		"expired":        func(s *membership.Snapshot) { s.ExpiresAt = now.Add(-time.Second) },
		"incomplete":     func(s *membership.Snapshot) { s.Complete = false },
		"unexpanded":     func(s *membership.Snapshot) { s.Expanded = false },
		"wrong source":   func(s *membership.Snapshot) { s.Groups[0].Source = "spoofed-source" },
		"wrong query":    func(s *membership.Snapshot) { s.Query.TenantID = "tenant-other" },
		"missing groups": func(s *membership.Snapshot) { s.Groups = nil },
	} {
		t.Run(name, func(t *testing.T) {
			auth := &stubAuthority{
				name:   "directory:google-cloud-identity",
				source: "google-cloud-identity:example.com",
				resolve: func(_ context.Context, q membership.Query, at time.Time) (membership.Snapshot, error) {
					s := membership.Snapshot{
						Version:   membership.Version,
						Query:     q,
						Authority: "directory:google-cloud-identity",
						Ref:       contracts.SnapshotRef{ID: "dir:google", Version: "v1"},
						Groups:    []membership.Group{{Source: "google-cloud-identity:example.com", ID: "eng@example.com"}},
						Complete:  true,
						Expanded:  true,
						IssuedAt:  at.Add(-time.Second),
						ExpiresAt: at.Add(time.Minute),
					}
					mutate(&s)
					return s, nil
				},
			}
			broker, err := NewMembershipBroker(MembershipBrokerConfig{
				Authority: auth,
				Clock:     func() time.Time { return now },
			})
			if err != nil {
				t.Fatal(err)
			}
			view, err := broker.Resolve(context.Background(), q)
			if !errors.Is(err, membership.ErrInvalidEvidence) || view.Available || view.Groups != nil {
				t.Fatalf("%s: expected fail-closed ErrInvalidEvidence, got view=%+v err=%v", name, view, err)
			}
		})
	}
}
