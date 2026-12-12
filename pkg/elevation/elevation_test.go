package elevation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestComputeArgsDigestAndWWWAuthenticateHeader(t *testing.T) {
	rawA := []byte(`{"command":"deploy","env":"prod"}`)
	rawB := []byte(`{"command":"deploy","env":"staging"}`)
	dA1 := ComputeArgsDigest(rawA)
	dA2 := ComputeArgsDigest(rawA)
	dB := ComputeArgsDigest(rawB)

	if !ValidArgsDigest(dA1) || !strings.HasPrefix(dA1, "sha256:") || len(dA1) != 71 {
		t.Fatalf("unexpected digest format: %q", dA1)
	}
	if dA1 != dA2 {
		t.Fatalf("digest not deterministic: %q vs %q", dA1, dA2)
	}
	if dA1 == dB {
		t.Fatalf("different args produced same digest: %q", dA1)
	}

	req := Request{
		ID:        "elev_0123456789abcdef01234567",
		PolicyID:  `pol"bad\line` + "\r\n",
		RuleID:    "rule-1",
		ExpiresAt: time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC),
	}
	hdr := BuildWWWAuthenticateHeader(req, "https://aiplex.example/elevations/elev_0123456789abcdef01234567\r\nX-Injected: 1")
	if !strings.HasPrefix(hdr, "Bearer ") {
		t.Fatalf("expected Bearer scheme, got %q", hdr)
	}
	for _, want := range []string{
		`realm="aiplex"`,
		`error="insufficient_approval"`,
		`elevation_id="elev_0123456789abcdef01234567"`,
		`rule_id="rule-1"`,
		`expires_at="2026-12-10T02:00:00Z"`,
		`approval_url="https://aiplex.example/elevations/elev_0123456789abcdef01234567X-Injected: 1"`,
	} {
		if !strings.Contains(hdr, want) {
			t.Fatalf("header %q missing %q", hdr, want)
		}
	}
	if strings.ContainsAny(hdr, "\r\n\\") {
		t.Fatalf("header contained unstripped injection characters: %q", hdr)
	}
}

func TestCreateOrReusePendingDedupAndExpiryAndRawArgsNotStored(t *testing.T) {
	ctx := context.Background()
	resStore := resources.NewMemoryStore()
	store := NewStore(resStore, WithRequestTTL(10*time.Minute))
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)

	secretArgs := []byte(`{"secret_arg":"do-not-persist-raw-args","target":"prod-db"}`)
	digest := ComputeArgsDigest(secretArgs)

	baseReq := Request{
		TenantID:             "acme",
		CanonicalURI:         "aiplex://tool/infra/deploy_db",
		Plane:                "tool",
		ResourceID:           "infra/deploy_db",
		Action:               "tools/call",
		ArgsDigest:           digest,
		PrincipalID:          "user:alice",
		ActorID:              "agent:coder-1",
		AccessPointID:        "prod-ap",
		PolicyID:             "pol-prod",
		RuleID:               "require-prod-approval",
		ApproverRoles:        []string{"admin"},
		ApproverGroups:       []string{"okta:sec-ops"},
		RequireJustification: true,
		RequestID:            "req-1",
	}

	got1, created1, err := store.CreateOrReusePending(ctx, baseReq, now)
	if err != nil {
		t.Fatalf("CreateOrReusePending failed: %v", err)
	}
	if !created1 {
		t.Fatalf("expected created=true on first call")
	}
	if !ValidRequestID(got1.ID) || got1.Status != StatusPending || got1.GrantTTLSeconds != DefaultGrantTTLSeconds || got1.MaxUses != DefaultMaxUses {
		t.Fatalf("unexpected created request: %+v", got1)
	}
	if !got1.ExpiresAt.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("ExpiresAt = %v, want %v", got1.ExpiresAt, now.Add(10*time.Minute))
	}

	// Verify raw record JSON in resources.Store never contains raw argument text.
	rawRec, err := resStore.Get(ctx, "acme", Kind, got1.ID)
	if err != nil {
		t.Fatalf("resStore.Get failed: %v", err)
	}
	if strings.Contains(string(rawRec.Spec), "do-not-persist-raw-args") {
		t.Fatalf("stored spec leaked raw args: %s", string(rawRec.Spec))
	}

	// Repeated call within TTL reuses the exact same pending request (created=false).
	got2, created2, err := store.CreateOrReusePending(ctx, baseReq, now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("CreateOrReusePending reuse failed: %v", err)
	}
	if created2 || got2.ID != got1.ID {
		t.Fatalf("expected reuse of %q with created=false, got id=%q created=%v", got1.ID, got2.ID, created2)
	}

	// Distinct key dimensions create separate pending requests.
	variants := []struct {
		name   string
		mutate func(r *Request)
	}{
		{"tenant", func(r *Request) { r.TenantID = "beta" }},
		{"principal", func(r *Request) { r.PrincipalID = "user:bob" }},
		{"actor", func(r *Request) { r.ActorID = "agent:coder-2" }},
		{"uri", func(r *Request) { r.CanonicalURI = "aiplex://tool/infra/restart" }},
		{"args_digest", func(r *Request) { r.ArgsDigest = ComputeArgsDigest([]byte(`{"target":"staging"}`)) }},
	}
	for _, v := range variants {
		r := baseReq
		v.mutate(&r)
		gotVar, createdVar, err := store.CreateOrReusePending(ctx, r, now.Add(2*time.Minute))
		if err != nil || !createdVar || gotVar.ID == got1.ID {
			t.Fatalf("variant %s: expected distinct created=true request, got id=%q created=%v err=%v", v.name, gotVar.ID, createdVar, err)
		}
	}

	// Once original pending expires, CreateOrReusePending creates a fresh request.
	gotAfterExp, createdAfterExp, err := store.CreateOrReusePending(ctx, baseReq, now.Add(10*time.Minute+time.Second))
	if err != nil || !createdAfterExp || gotAfterExp.ID == got1.ID {
		t.Fatalf("expected new request after expiry, got id=%q created=%v err=%v", gotAfterExp.ID, createdAfterExp, err)
	}

	// Concurrent CreateOrReusePending burst on identical tuple creates exactly 1 pending request.
	raceStore := NewStore(resources.NewMemoryStore())
	const workers = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	var createdCount atomic.Int32
	ids := make([]string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			r, created, err := raceStore.CreateOrReusePending(ctx, baseReq, now)
			if err != nil {
				t.Errorf("concurrent CreateOrReusePending err: %v", err)
				return
			}
			ids[idx] = r.ID
			if created {
				createdCount.Add(1)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if createdCount.Load() != 1 {
		t.Fatalf("expected strictly 1 created request under concurrency, got %d", createdCount.Load())
	}
	for i := 1; i < workers; i++ {
		if ids[i] != ids[0] {
			t.Fatalf("workers observed mismatched IDs: %q vs %q", ids[i], ids[0])
		}
	}
}

func TestApproveAuthzSelfApprovalJustificationAndExpiry(t *testing.T) {
	ctx := context.Background()
	store := NewStore(resources.NewMemoryStore())
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)

	req, _, err := store.CreateOrReusePending(ctx, Request{
		TenantID:             "acme",
		CanonicalURI:         "aiplex://memory/prod/secrets/token",
		Plane:                "memory",
		ArgsDigest:           ComputeArgsDigest([]byte(`{"op":"write"}`)),
		PrincipalID:          "user:alice",
		ApproverRoles:        []string{"admin"},
		ApproverGroups:       []string{"okta:sec-ops"},
		RequireJustification: true,
		GrantTTLSeconds:      600,
		MaxUses:              2,
	}, now)
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}

	// Self-approval strictly blocked by default even with admin role.
	if _, err := store.Approve(ctx, "acme", req.ID, Approver{
		PrincipalID: "user:alice",
		Roles:       []string{"admin"},
		Groups:      []string{"okta:sec-ops"},
	}, "need it", now.Add(time.Minute)); !errors.Is(err, ErrSelfApproval) || !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrSelfApproval & ErrForbidden, got %v", err)
	}

	// Unauthorized approver (wrong role and wrong/unqualified group) blocked.
	if _, err := store.Approve(ctx, "acme", req.ID, Approver{
		PrincipalID: "user:mallory",
		Roles:       []string{"viewer"},
		Groups:      []string{"google:sec-ops", "sec-ops"},
	}, "reason", now.Add(time.Minute)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for wrong role/source-mismatched group, got %v", err)
	}

	// Missing justification blocked when RequireJustification is true.
	if _, err := store.Approve(ctx, "acme", req.ID, Approver{
		PrincipalID: "user:bob",
		Roles:       []string{"admin"},
	}, "   ", now.Add(time.Minute)); !errors.Is(err, ErrJustificationRequired) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrJustificationRequired & ErrInvalid, got %v", err)
	}

	// Authorized via ApproverGroups (with verified reason) succeeds.
	approveTime := now.Add(2 * time.Minute)
	approved, err := store.Approve(ctx, "acme", req.ID, Approver{
		PrincipalID: "user:carol",
		Groups:      []string{"okta:sec-ops"},
	}, "incident-42 mitigation", approveTime)
	if err != nil {
		t.Fatalf("Approve via group failed: %v", err)
	}
	if approved.Status != StatusApproved || approved.DecidedBy != "user:carol" ||
		approved.DecisionReason != "incident-42 mitigation" || approved.GrantExpiresAt == nil ||
		!approved.GrantExpiresAt.Equal(approveTime.Add(600*time.Second)) {
		t.Fatalf("unexpected approved request: %+v", approved)
	}

	// Re-approving an already approved request fails with ErrConflict & ErrInvalidTransition.
	if _, err := store.Approve(ctx, "acme", req.ID, Approver{
		PrincipalID: "user:dave",
		Roles:       []string{"admin"},
	}, "again", approveTime.Add(time.Second)); !errors.Is(err, ErrConflict) || !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected ErrConflict/ErrInvalidTransition on second approve, got %v", err)
	}

	// Explicit AllowSelfApproval permits self-approval when role/group constraints are satisfied.
	selfReq, _, err := store.CreateOrReusePending(ctx, Request{
		TenantID:     "acme",
		CanonicalURI: "aiplex://tool/local/ping",
		Plane:        "tool",
		PrincipalID:  "user:alice",
	}, now)
	if err != nil {
		t.Fatalf("create selfReq failed: %v", err)
	}
	if _, err := store.Approve(ctx, "acme", selfReq.ID, Approver{
		PrincipalID:       "user:alice",
		AllowSelfApproval: true,
	}, "break-glass", now.Add(time.Minute)); err != nil {
		t.Fatalf("expected AllowSelfApproval=true to succeed, got %v", err)
	}

	// Expired pending request transitions to StatusExpired and returns ErrConflict + ErrExpired.
	expReq, _, err := store.CreateOrReusePending(ctx, Request{
		TenantID:     "acme",
		CanonicalURI: "aiplex://tool/local/expiring",
		Plane:        "tool",
		PrincipalID:  "user:alice",
		ExpiresAt:    now.Add(5 * time.Minute),
	}, now)
	if err != nil {
		t.Fatalf("create expReq failed: %v", err)
	}
	if _, err := store.Approve(ctx, "acme", expReq.ID, Approver{PrincipalID: "user:bob"}, "too late", now.Add(5*time.Minute+time.Second)); !errors.Is(err, ErrExpired) || !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrExpired & ErrConflict on expired pending request, got %v", err)
	}
	persistedExp, err := store.Get(ctx, "acme", expReq.ID)
	if err != nil || persistedExp.Status != StatusExpired {
		t.Fatalf("expected persisted status expired, got %+v err=%v", persistedExp, err)
	}
}

func TestDenyRevokeFindActiveApprovedAndConsumeGrant(t *testing.T) {
	ctx := context.Background()
	store := NewStore(resources.NewMemoryStore())
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)

	digest := ComputeArgsDigest([]byte(`{"action":"drop"}`))
	caller := CallerMatch{
		PrincipalID:  "user:alice",
		ActorID:      "agent:ops",
		CanonicalURI: "aiplex://tool/db/drop",
		ArgsDigest:   digest,
	}

	// 1. Multi-use grant lifecycle (MaxUses=2): FindActiveApproved -> ConsumeGrant x2 -> consumed.
	req, _, err := store.CreateOrReusePending(ctx, Request{
		TenantID:        "acme",
		CanonicalURI:    caller.CanonicalURI,
		Plane:           "tool",
		ArgsDigest:      digest,
		PrincipalID:     caller.PrincipalID,
		ActorID:         caller.ActorID,
		GrantTTLSeconds: 120,
		MaxUses:         2,
	}, now)
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	approved, err := store.Approve(ctx, "acme", req.ID, Approver{PrincipalID: "user:bob"}, "ok", now.Add(time.Second))
	if err != nil {
		t.Fatalf("approve failed: %v", err)
	}

	found, ok, err := store.FindActiveApproved(ctx, "acme", caller, now.Add(2*time.Second))
	if err != nil || !ok || found.ID != approved.ID {
		t.Fatalf("FindActiveApproved failed: ok=%v found=%+v err=%v", ok, found, err)
	}

	// Mismatched caller fields must fail closed with ErrForbidden + ErrCallerMismatch.
	for _, bad := range []CallerMatch{
		{PrincipalID: "user:eve", ActorID: caller.ActorID, CanonicalURI: caller.CanonicalURI, ArgsDigest: digest},
		{PrincipalID: caller.PrincipalID, ActorID: "agent:other", CanonicalURI: caller.CanonicalURI, ArgsDigest: digest},
		{PrincipalID: caller.PrincipalID, ActorID: caller.ActorID, CanonicalURI: "aiplex://tool/db/other", ArgsDigest: digest},
		{PrincipalID: caller.PrincipalID, ActorID: caller.ActorID, CanonicalURI: caller.CanonicalURI, ArgsDigest: ComputeArgsDigest([]byte(`{"action":"other"}`))},
	} {
		if _, err := store.ConsumeGrant(ctx, "acme", req.ID, bad, now.Add(2*time.Second)); !errors.Is(err, ErrCallerMismatch) || !errors.Is(err, ErrForbidden) {
			t.Fatalf("expected ErrCallerMismatch & ErrForbidden for %+v, got %v", bad, err)
		}
	}

	// Cross-tenant isolation: tenant beta cannot see or consume acme's request.
	if _, err := store.Get(ctx, "beta", req.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound across tenants, got %v", err)
	}
	if _, ok, err := store.FindActiveApproved(ctx, "beta", caller, now.Add(2*time.Second)); err != nil || ok {
		t.Fatalf("expected no active grant in tenant beta, got ok=%v err=%v", ok, err)
	}

	// First consumption: UseCount=1, Status remains StatusApproved.
	c1, err := store.ConsumeGrant(ctx, "acme", req.ID, caller, now.Add(3*time.Second))
	if err != nil || c1.UseCount != 1 || c1.Status != StatusApproved {
		t.Fatalf("first ConsumeGrant failed: %+v err=%v", c1, err)
	}

	// Second consumption: UseCount=2, Status becomes StatusConsumed.
	c2, err := store.ConsumeGrant(ctx, "acme", req.ID, caller, now.Add(4*time.Second))
	if err != nil || c2.UseCount != 2 || c2.Status != StatusConsumed {
		t.Fatalf("second ConsumeGrant failed: %+v err=%v", c2, err)
	}

	// Third consumption & FindActiveApproved fail cleanly once consumed.
	if _, ok, err := store.FindActiveApproved(ctx, "acme", caller, now.Add(5*time.Second)); err != nil || ok {
		t.Fatalf("expected no active grant after MaxUses consumed, got ok=%v err=%v", ok, err)
	}
	if _, err := store.ConsumeGrant(ctx, "acme", req.ID, caller, now.Add(5*time.Second)); !errors.Is(err, ErrConflict) || !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected ErrConflict/ErrInvalidTransition after consumed, got %v", err)
	}

	// 2. Revoke invalidates an active approved grant.
	revReq, _, err := store.CreateOrReusePending(ctx, Request{
		TenantID:     "acme",
		CanonicalURI: caller.CanonicalURI,
		Plane:        "tool",
		ArgsDigest:   digest,
		PrincipalID:  caller.PrincipalID,
		ActorID:      caller.ActorID,
	}, now.Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Approve(ctx, "acme", revReq.ID, Approver{PrincipalID: "user:bob"}, "ok", now.Add(11*time.Second)); err != nil {
		t.Fatal(err)
	}
	revoked, err := store.Revoke(ctx, "acme", revReq.ID, Approver{PrincipalID: "user:bob"}, "revoked", now.Add(12*time.Second))
	if err != nil || revoked.Status != StatusRevoked {
		t.Fatalf("Revoke failed: %+v err=%v", revoked, err)
	}
	if _, ok, err := store.FindActiveApproved(ctx, "acme", caller, now.Add(13*time.Second)); err != nil || ok {
		t.Fatalf("expected revoked grant not active, got ok=%v err=%v", ok, err)
	}
	if _, err := store.ConsumeGrant(ctx, "acme", revReq.ID, caller, now.Add(13*time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ConsumeGrant on revoked grant to fail with ErrConflict, got %v", err)
	}

	// 3. Expired approved grant fails ConsumeGrant with ErrExpired + ErrConflict.
	expGrantReq, _, err := store.CreateOrReusePending(ctx, Request{
		TenantID:        "acme",
		CanonicalURI:    caller.CanonicalURI,
		Plane:           "tool",
		ArgsDigest:      digest,
		PrincipalID:     caller.PrincipalID,
		ActorID:         caller.ActorID,
		GrantTTLSeconds: 60,
	}, now.Add(20*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Approve(ctx, "acme", expGrantReq.ID, Approver{PrincipalID: "user:bob"}, "ok", now.Add(21*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.FindActiveApproved(ctx, "acme", caller, now.Add(82*time.Second)); err != nil || ok {
		t.Fatalf("expected expired grant skipped by FindActiveApproved, got ok=%v err=%v", ok, err)
	}
	if _, err := store.ConsumeGrant(ctx, "acme", expGrantReq.ID, caller, now.Add(82*time.Second)); !errors.Is(err, ErrExpired) || !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrExpired & ErrConflict on expired grant, got %v", err)
	}

	// 4. Deny transitions pending -> denied.
	denyReq, _, err := store.CreateOrReusePending(ctx, Request{
		TenantID:      "acme",
		CanonicalURI:  "aiplex://memory/prod/key",
		Plane:         "memory",
		PrincipalID:   "user:alice",
		ApproverRoles: []string{"admin"},
	}, now.Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	denied, err := store.Deny(ctx, "acme", denyReq.ID, Approver{PrincipalID: "user:bob", Roles: []string{"admin"}}, "too risky", now.Add(31*time.Second))
	if err != nil || denied.Status != StatusDenied || denied.DecisionReason != "too risky" {
		t.Fatalf("Deny failed: %+v err=%v", denied, err)
	}

	// 5. List filters & newest-first ordering.
	all, err := store.List(ctx, "acme", Filter{})
	if err != nil || len(all) != 4 {
		t.Fatalf("expected 4 requests in acme, got %d err=%v", len(all), err)
	}
	for i := 1; i < len(all); i++ {
		if all[i].CreatedAt.After(all[i-1].CreatedAt) {
			t.Fatalf("List not sorted newest-first: %v before %v", all[i-1].CreatedAt, all[i].CreatedAt)
		}
	}
	memOnly, err := store.List(ctx, "acme", Filter{Plane: "memory", Status: StatusDenied, PrincipalID: "user:alice", Limit: 5})
	if err != nil || len(memOnly) != 1 || memOnly[0].ID != denyReq.ID {
		t.Fatalf("filtered List unexpected: %+v err=%v", memOnly, err)
	}
	limited, err := store.List(ctx, "acme", Filter{Limit: 2})
	if err != nil || len(limited) != 2 || limited[0].ID != denyReq.ID {
		t.Fatalf("limited List unexpected: %+v err=%v", limited, err)
	}
}

type staleCASStore struct {
	resources.Store
	failNextPut atomic.Bool
}

func (s *staleCASStore) Put(ctx context.Context, r resources.Record, expected uint64) (resources.Record, error) {
	if s.failNextPut.Swap(false) {
		return resources.Record{}, resources.ErrConflict
	}
	return s.Store.Put(ctx, r, expected)
}

func TestUnacknowledgedExpiryWriteStillRefusesApproval(t *testing.T) {
	ctx := context.Background()
	res := &staleCASStore{Store: resources.NewMemoryStore()}
	store := NewStore(res)
	now := time.Now().UTC()
	req, _, err := store.CreateOrReusePending(ctx, Request{
		TenantID: "acme", PrincipalID: "alice", Plane: "tool", CanonicalURI: "aiplex://tool/local/expired",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	res.failNextPut.Store(true)
	_, err = store.Approve(ctx, "acme", req.ID, Approver{PrincipalID: "bob"}, "", req.ExpiresAt.Add(time.Second))
	if !errors.Is(err, ErrExpired) || !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "expiry write could not be confirmed") {
		t.Fatalf("expected explicit failure to persist expiry: %v", err)
	}
	if persisted, err := store.Get(ctx, "acme", req.ID); err != nil || persisted.Status != StatusPending {
		t.Fatalf("failed CAS changed the approval: %+v %v", persisted, err)
	}
}

func TestConsumeGrantConcurrencyAndStaleCASRejection(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)

	// 1. Concurrent race on MaxUses=1: strictly 1 win and 15 ErrConflict.
	store1 := NewStore(resources.NewMemoryStore())
	caller := CallerMatch{
		PrincipalID:  "user:alice",
		ActorID:      "agent:bot",
		CanonicalURI: "aiplex://tool/prod/exec",
		ArgsDigest:   ComputeArgsDigest([]byte(`{"cmd":"restart"}`)),
	}
	req1, _, err := store1.CreateOrReusePending(ctx, Request{
		TenantID:        "acme",
		CanonicalURI:    caller.CanonicalURI,
		Plane:           "tool",
		ArgsDigest:      caller.ArgsDigest,
		PrincipalID:     caller.PrincipalID,
		ActorID:         caller.ActorID,
		GrantTTLSeconds: 300,
		MaxUses:         1,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store1.Approve(ctx, "acme", req1.ID, Approver{PrincipalID: "user:bob"}, "go", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	var wins atomic.Int32
	var conflicts atomic.Int32
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := store1.ConsumeGrant(ctx, "acme", req1.ID, caller, now.Add(2*time.Second))
			if err == nil {
				wins.Add(1)
				return
			}
			if errors.Is(err, ErrConflict) {
				conflicts.Add(1)
				return
			}
			t.Errorf("unexpected error in concurrent ConsumeGrant: %v", err)
		}()
	}
	close(start)
	wg.Wait()
	if wins.Load() != 1 || conflicts.Load() != workers-1 {
		t.Fatalf("MaxUses=1 race: wins=%d conflicts=%d, want 1 and %d", wins.Load(), conflicts.Load(), workers-1)
	}

	// 2. Concurrent race on MaxUses=3: wins never exceeds MaxUses (3), final UseCount == wins.
	store3 := NewStore(resources.NewMemoryStore())
	req3, _, err := store3.CreateOrReusePending(ctx, Request{
		TenantID:        "acme",
		CanonicalURI:    caller.CanonicalURI,
		Plane:           "tool",
		ArgsDigest:      caller.ArgsDigest,
		PrincipalID:     caller.PrincipalID,
		ActorID:         caller.ActorID,
		GrantTTLSeconds: 300,
		MaxUses:         3,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store3.Approve(ctx, "acme", req3.ID, Approver{PrincipalID: "user:bob"}, "go", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	start3 := make(chan struct{})
	var wg3 sync.WaitGroup
	var wins3 atomic.Int32
	for i := 0; i < workers; i++ {
		wg3.Add(1)
		go func() {
			defer wg3.Done()
			<-start3
			_, err := store3.ConsumeGrant(ctx, "acme", req3.ID, caller, now.Add(2*time.Second))
			if err == nil {
				wins3.Add(1)
			} else if !errors.Is(err, ErrConflict) {
				t.Errorf("unexpected error in MaxUses=3 race: %v", err)
			}
		}()
	}
	close(start3)
	wg3.Wait()
	final3, err := store3.Get(ctx, "acme", req3.ID)
	if err != nil {
		t.Fatal(err)
	}
	if wins3.Load() < 1 || wins3.Load() > 3 || int(wins3.Load()) != final3.UseCount {
		t.Fatalf("MaxUses=3 race exceeded bounds or drifted: wins=%d persisted_use_count=%d", wins3.Load(), final3.UseCount)
	}

	// 3. Explicit stale CAS conflict from backing Store is rejected cleanly without mutating state.
	casWrap := &staleCASStore{Store: resources.NewMemoryStore()}
	storeStale := NewStore(casWrap)
	reqStale, _, err := storeStale.CreateOrReusePending(ctx, Request{
		TenantID:        "acme",
		CanonicalURI:    caller.CanonicalURI,
		Plane:           "tool",
		ArgsDigest:      caller.ArgsDigest,
		PrincipalID:     caller.PrincipalID,
		ActorID:         caller.ActorID,
		GrantTTLSeconds: 300,
		MaxUses:         1,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storeStale.Approve(ctx, "acme", reqStale.ID, Approver{PrincipalID: "user:bob"}, "ok", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	casWrap.failNextPut.Store(true)
	if _, err := storeStale.ConsumeGrant(ctx, "acme", reqStale.ID, caller, now.Add(2*time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on stale CAS put, got %v", err)
	}
	afterStale, err := storeStale.Get(ctx, "acme", reqStale.ID)
	if err != nil || afterStale.UseCount != 0 || afterStale.Status != StatusApproved {
		t.Fatalf("stale CAS conflict mutated grant unexpectedly: %+v err=%v", afterStale, err)
	}
	// Verify JSON roundtrip of Request with Revision preserved on struct.
	rawJSON, err := json.Marshal(afterStale)
	if err != nil || !strings.Contains(string(rawJSON), fmt.Sprintf(`"id":"%s"`, reqStale.ID)) {
		t.Fatalf("marshal failed: %s err=%v", string(rawJSON), err)
	}
}

func TestStackedApproverRequirementsAndContextBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	store := NewStore(resources.NewMemoryStore())

	baseReq := Request{
		TenantID:             "acme",
		CanonicalURI:         "aiplex://acme/model/openai/gpt-4o",
		Plane:                "model",
		ArgsDigest:           ComputeArgsDigest([]byte(`{"model":"gpt-4o","prompt":"hi"}`)),
		PrincipalID:          "user:alice",
		AccessPointID:        "ap-prod",
		PolicyID:             "tenant-pol",
		RuleID:               "rule-role",
		RequireJustification: true,
		GrantTTLSeconds:      90,
		MaxUses:              2,
		ApproverRequirements: []ApproverRequirement{
			{PolicyID: "tenant-pol", RuleID: "rule-role", ApproverRoles: []string{"admin"}},
			{PolicyID: "ap-pol", RuleID: "rule-secops", ApproverGroups: []string{"okta:secops"}},
		},
	}
	baseReq.PolicyContextHash = ComputePolicyContextHash(baseReq)

	// ComputePolicyContextHash is order-independent over selectors/requirements but sensitive to changes.
	reordered := baseReq.Clone()
	reordered.ApproverRequirements = []ApproverRequirement{
		baseReq.ApproverRequirements[1].Clone(),
		baseReq.ApproverRequirements[0].Clone(),
	}
	if ComputePolicyContextHash(reordered) != baseReq.PolicyContextHash {
		t.Fatalf("expected order-independent PolicyContextHash")
	}
	changedAP := baseReq.Clone()
	changedAP.AccessPointID = "ap-dev"
	if ComputePolicyContextHash(changedAP) == baseReq.PolicyContextHash {
		t.Fatalf("expected AccessPointID change to change PolicyContextHash")
	}

	createdReq, _, err := store.CreateOrReusePending(ctx, baseReq, now)
	if err != nil {
		t.Fatalf("CreateOrReusePending: %v", err)
	}

	// Same call under another access point does not reuse ap-prod pending request.
	otherAPReq := baseReq.Clone()
	otherAPReq.AccessPointID = "ap-dev"
	otherAPReq.PolicyContextHash = ComputePolicyContextHash(otherAPReq)
	otherPending, otherCreated, err := store.CreateOrReusePending(ctx, otherAPReq, now.Add(time.Second))
	if err != nil || !otherCreated || otherPending.ID == createdReq.ID {
		t.Fatalf("expected distinct pending request per AccessPointID, got id=%q same=%v created=%v err=%v", otherPending.ID, otherPending.ID == createdReq.ID, otherCreated, err)
	}

	// Conjunctive ApproverRequirements: admin alone OR secops alone must fail; admin+secops succeeds.
	adminOnly := Approver{PrincipalID: "user:bob", Roles: []string{"admin"}}
	secopsOnly := Approver{PrincipalID: "user:carol", Roles: []string{"viewer"}, Groups: []string{"okta:secops"}}
	both := Approver{PrincipalID: "user:dave", Roles: []string{"admin"}, Groups: []string{"okta:secops"}}

	if CanDecide(adminOnly, createdReq) || CanDecide(secopsOnly, createdReq) || !CanDecide(both, createdReq) {
		t.Fatalf("unexpected CanDecide results: adminOnly=%v secopsOnly=%v both=%v", CanDecide(adminOnly, createdReq), CanDecide(secopsOnly, createdReq), CanDecide(both, createdReq))
	}
	if _, err := store.Approve(ctx, "acme", createdReq.ID, adminOnly, "INC-1", now.Add(2*time.Second)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("admin outside secops approve expected ErrForbidden, got %v", err)
	}
	if _, err := store.Approve(ctx, "acme", createdReq.ID, secopsOnly, "INC-1", now.Add(2*time.Second)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("secops without admin role approve expected ErrForbidden, got %v", err)
	}
	if _, err := store.Approve(ctx, "acme", createdReq.ID, both, "INC-1", now.Add(2*time.Second)); err != nil {
		t.Fatalf("admin+secops approve failed: %v", err)
	}

	validMatch := CallerMatch{
		PrincipalID:       baseReq.PrincipalID,
		CanonicalURI:      baseReq.CanonicalURI,
		ArgsDigest:        baseReq.ArgsDigest,
		AccessPointID:     baseReq.AccessPointID,
		PolicyID:          baseReq.PolicyID,
		RuleID:            baseReq.RuleID,
		PolicyContextHash: baseReq.PolicyContextHash,
	}
	for name, bad := range map[string]CallerMatch{
		"wrong_ap":       {PrincipalID: validMatch.PrincipalID, CanonicalURI: validMatch.CanonicalURI, ArgsDigest: validMatch.ArgsDigest, AccessPointID: "ap-other", PolicyID: validMatch.PolicyID, RuleID: validMatch.RuleID, PolicyContextHash: validMatch.PolicyContextHash},
		"wrong_policy":   {PrincipalID: validMatch.PrincipalID, CanonicalURI: validMatch.CanonicalURI, ArgsDigest: validMatch.ArgsDigest, AccessPointID: validMatch.AccessPointID, PolicyID: "other-pol", RuleID: validMatch.RuleID, PolicyContextHash: validMatch.PolicyContextHash},
		"wrong_rule":     {PrincipalID: validMatch.PrincipalID, CanonicalURI: validMatch.CanonicalURI, ArgsDigest: validMatch.ArgsDigest, AccessPointID: validMatch.AccessPointID, PolicyID: validMatch.PolicyID, RuleID: "other-rule", PolicyContextHash: validMatch.PolicyContextHash},
		"wrong_ctx_hash": {PrincipalID: validMatch.PrincipalID, CanonicalURI: validMatch.CanonicalURI, ArgsDigest: validMatch.ArgsDigest, AccessPointID: validMatch.AccessPointID, PolicyID: validMatch.PolicyID, RuleID: validMatch.RuleID, PolicyContextHash: "sha256:" + strings.Repeat("a", 64)},
	} {
		if _, ok, err := store.FindActiveApproved(ctx, "acme", bad, now.Add(3*time.Second)); err != nil || ok {
			t.Fatalf("%s: expected FindActiveApproved mismatch, got ok=%v err=%v", name, ok, err)
		}
		if _, err := store.ConsumeGrant(ctx, "acme", createdReq.ID, bad, now.Add(3*time.Second)); !errors.Is(err, ErrCallerMismatch) {
			t.Fatalf("%s: expected ConsumeGrant ErrCallerMismatch, got %v", name, err)
		}
	}
	if _, err := store.ConsumeGrant(ctx, "acme", createdReq.ID, validMatch, now.Add(3*time.Second)); err != nil {
		t.Fatalf("valid bound ConsumeGrant failed: %v", err)
	}
}
