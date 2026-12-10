package memplex_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

type errStore struct {
	resources.Store
	failOp   string
	failKind string
	err      error
}

func (e errStore) Get(ctx context.Context, t, k, id string) (resources.Record, error) {
	if e.failOp == "get" && (e.failKind == "" || e.failKind == k) {
		return resources.Record{}, e.err
	}
	return e.Store.Get(ctx, t, k, id)
}

func (e errStore) List(ctx context.Context, t, k string) ([]resources.Record, error) {
	if e.failOp == "list" && (e.failKind == "" || e.failKind == k) {
		return nil, e.err
	}
	return e.Store.List(ctx, t, k)
}

func (e errStore) Put(ctx context.Context, r resources.Record, exp uint64) (resources.Record, error) {
	if e.failOp == "put" && (e.failKind == "" || e.failKind == r.Kind) {
		return resources.Record{}, e.err
	}
	return e.Store.Put(ctx, r, exp)
}

func (e errStore) Delete(ctx context.Context, t, k, id string, exp uint64) error {
	if e.failOp == "delete" && (e.failKind == "" || e.failKind == k) {
		return e.err
	}
	return e.Store.Delete(ctx, t, k, id, exp)
}

func boolPtr(b bool) *bool       { return &b }
func intPtr(i int) *int          { return &i }
func strPtr(s string) *string    { return &s }
func uint64Ptr(u uint64) *uint64 { return &u }

func TestNamespaceLifecycleDefaultsValidationCASAndCleanup(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	store := resources.NewMemoryStore()
	svc := memplex.NewService(store, memplex.WithClock(func() time.Time { return now }))

	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true}

	// Defaults applied cleanly: MaxEntries=500, MaxValueBytes=64KiB, MaxTTLSeconds=30d, EnableHooks=true, Visibility=private.
	ns, err := svc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{
		ID:          "agent-prefs.v1",
		DisplayName: "Agent Prefs",
		Description: "User preferences",
		Tags:        map[string]string{"env": "prod"},
	})
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}
	if ns.Revision != 1 || ns.MaxEntries != 500 || ns.MaxValueBytes != 64<<10 || ns.MaxTTLSeconds != 30*86400 ||
		ns.Visibility != sharing.VisibilityPrivate || ns.Owner.PrincipalID != "p-alice" ||
		ns.EnableHooks == nil || !*ns.EnableHooks || !ns.HooksEnabled() {
		t.Fatalf("unexpected defaults: %+v", ns)
	}

	// Duplicate creation fails with ErrAlreadyExists.
	if _, err := svc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{ID: "agent-prefs.v1"}); !errors.Is(err, memplex.ErrAlreadyExists) {
		t.Fatalf("expected ErrAlreadyExists, got %v", err)
	}

	// Invalid namespace specs rejected.
	badSpecs := []memplex.NamespaceSpec{
		{ID: ""},
		{ID: "../evil"},
		{ID: "bad/ns"},
		{ID: "a..b"},
		{ID: "ok", TenantID: "t2"},
		{ID: "ok", MaxEntries: -1},
		{ID: "ok", MaxEntries: 5001},
		{ID: "ok", MaxValueBytes: -1},
		{ID: "ok", MaxValueBytes: (256 << 10) + 1},
		{ID: "ok", DefaultTTLSeconds: 100, MaxTTLSeconds: 50},
		{ID: "ok", DefaultTTLSeconds: -1},
		{ID: "ok", Tags: map[string]string{"BAD KEY": "v"}},
	}
	for i, bad := range badSpecs {
		if _, err := svc.CreateNamespace(ctx, alice, bad); err == nil {
			t.Errorf("badSpecs[%d] (%+v) should have failed", i, bad)
		}
	}

	// Write an entry, then update namespace with CAS.
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace: ns.ID,
		Key:       "theme/color",
		Value:     json.RawMessage(`{"mode":"dark"}`),
	}); err != nil {
		t.Fatalf("PutEntry: %v", err)
	}

	// Stale CAS update fails with ErrConflict.
	if _, err := svc.UpdateNamespace(ctx, alice, ns.ID, memplex.UpdateNamespaceInput{
		DisplayName:      strPtr("Stale"),
		ExpectedRevision: 99,
	}); !errors.Is(err, memplex.ErrConflict) {
		t.Fatalf("expected ErrConflict on stale UpdateNamespace, got %v", err)
	}

	// Valid CAS update succeeds and increments revision.
	now = now.Add(time.Minute)
	updated, err := svc.UpdateNamespace(ctx, alice, ns.ID, memplex.UpdateNamespaceInput{
		DisplayName:       strPtr("Updated Prefs"),
		MaxEntries:        intPtr(10),
		MaxValueBytes:     intPtr(4096),
		DefaultTTLSeconds: intPtr(60),
		MaxTTLSeconds:     intPtr(3600),
		EnableHooks:       boolPtr(false),
		ClearTags:         true,
		ExpectedRevision:  ns.Revision,
	})
	if err != nil {
		t.Fatalf("UpdateNamespace: %v", err)
	}
	if updated.Revision != 2 || updated.DisplayName != "Updated Prefs" || updated.MaxEntries != 10 ||
		updated.MaxValueBytes != 4096 || updated.DefaultTTLSeconds != 60 || updated.MaxTTLSeconds != 3600 ||
		updated.HooksEnabled() || len(updated.Tags) != 0 {
		t.Fatalf("unexpected updated namespace: %+v", updated)
	}

	// Inconsistent DefaultTTLSeconds > MaxTTLSeconds on update fails closed.
	if _, err := svc.UpdateNamespace(ctx, alice, ns.ID, memplex.UpdateNamespaceInput{
		MaxTTLSeconds: intPtr(30),
	}); !errors.Is(err, memplex.ErrInvalid) {
		t.Fatalf("expected ErrInvalid when MaxTTLSeconds < existing DefaultTTLSeconds, got %v", err)
	}

	// DeleteNamespace with stale revision conflicts.
	if err := svc.DeleteNamespace(ctx, alice, ns.ID, 1); !errors.Is(err, memplex.ErrConflict) {
		t.Fatalf("expected ErrConflict on stale DeleteNamespace, got %v", err)
	}
	// DeleteNamespace with current revision removes namespace AND its entries.
	if err := svc.DeleteNamespace(ctx, alice, ns.ID, updated.Revision); err != nil {
		t.Fatalf("DeleteNamespace: %v", err)
	}
	if _, err := svc.GetNamespace(ctx, alice, ns.ID); !errors.Is(err, memplex.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if _, err := svc.GetEntry(ctx, alice, ns.ID, "theme/color"); !errors.Is(err, memplex.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for entry after namespace delete, got %v", err)
	}
	// Recreating the same namespace ID does NOT resurrect old entries and never reuses old revision.
	recreated, err := svc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{ID: ns.ID})
	if err != nil {
		t.Fatalf("recreate namespace: %v", err)
	}
	if recreated.Revision <= updated.Revision {
		t.Fatalf("recreated revision %d must exceed deleted revision %d", recreated.Revision, updated.Revision)
	}
	page, err := svc.ListEntries(ctx, alice, memplex.ListEntriesQuery{Namespace: ns.ID})
	if err != nil || len(page.Entries) != 0 {
		t.Fatalf("expected 0 entries in recreated namespace, got %+v err=%v", page.Entries, err)
	}
}

func TestZeroExistenceOracleSharingACLsAndDelegationGuards(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	store := resources.NewMemoryStore()
	svc := memplex.NewService(store, memplex.WithClock(func() time.Time { return now }))

	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true, Groups: []string{"eng"}, GroupsKnown: true}
	bob := sharing.Caller{TenantID: "t1", PrincipalID: "p-bob", CallerKind: sharing.CallerUser, IsWorkforce: true, Groups: []string{"eng"}, GroupsKnown: false}
	bobKnown := bob
	bobKnown.GroupsKnown = true
	carol := sharing.Caller{TenantID: "t1", PrincipalID: "p-carol", CallerKind: sharing.CallerUser, IsWorkforce: true}
	ops := sharing.Caller{TenantID: "t1", PrincipalID: "p-ops", CallerKind: sharing.CallerUser, IsAdmin: true}
	foreignAdmin := sharing.Caller{TenantID: "t2", PrincipalID: "p-ops", CallerKind: sharing.CallerUser, IsAdmin: true}
	delegatedAgent := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerAgent, AgentID: "helper-bot", IsAdmin: true}

	privNS, err := svc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{
		ID:         "alice-priv",
		Visibility: sharing.VisibilityPrivate,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace: privNS.ID,
		Key:       "secret/note",
		Text:      "private memory",
	}); err != nil {
		t.Fatal(err)
	}

	// Unauthenticated caller fails closed with ErrUnauthorized.
	if _, err := svc.GetNamespace(ctx, sharing.Caller{}, privNS.ID); !errors.Is(err, memplex.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for empty caller, got %v", err)
	}
	if _, err := svc.GetNamespace(ctx, sharing.Caller{TenantID: "t1"}, privNS.ID); !errors.Is(err, memplex.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for unauthenticated caller, got %v", err)
	}

	// Zero existence oracle: Carol (and foreign admin) receive identical ErrNotFound for privNS vs missing NS.
	for _, unauthCaller := range []sharing.Caller{carol, foreignAdmin} {
		for _, targetNS := range []string{privNS.ID, "nonexistent-ns"} {
			if _, err := svc.GetNamespace(ctx, unauthCaller, targetNS); !errors.Is(err, memplex.ErrNotFound) {
				t.Errorf("GetNamespace(%q, %q) = %v, want ErrNotFound", unauthCaller.PrincipalID, targetNS, err)
			}
			if _, err := svc.UpdateNamespace(ctx, unauthCaller, targetNS, memplex.UpdateNamespaceInput{DisplayName: strPtr("x")}); !errors.Is(err, memplex.ErrNotFound) {
				t.Errorf("UpdateNamespace(%q, %q) = %v, want ErrNotFound", unauthCaller.PrincipalID, targetNS, err)
			}
			if _, err := svc.ShareNamespace(ctx, unauthCaller, targetNS, 0, sharing.VisibilityTenant, nil, nil); !errors.Is(err, memplex.ErrNotFound) {
				t.Errorf("ShareNamespace(%q, %q) = %v, want ErrNotFound", unauthCaller.PrincipalID, targetNS, err)
			}
			if err := svc.DeleteNamespace(ctx, unauthCaller, targetNS, 0); !errors.Is(err, memplex.ErrNotFound) {
				t.Errorf("DeleteNamespace(%q, %q) = %v, want ErrNotFound", unauthCaller.PrincipalID, targetNS, err)
			}
			if _, err := svc.PutEntry(ctx, unauthCaller, memplex.PutEntryInput{Namespace: targetNS, Key: "k", Text: "v"}); !errors.Is(err, memplex.ErrNotFound) {
				t.Errorf("PutEntry(%q, %q) = %v, want ErrNotFound", unauthCaller.PrincipalID, targetNS, err)
			}
			if _, err := svc.GetEntry(ctx, unauthCaller, targetNS, "secret/note"); !errors.Is(err, memplex.ErrNotFound) {
				t.Errorf("GetEntry(%q, %q) = %v, want ErrNotFound", unauthCaller.PrincipalID, targetNS, err)
			}
			if err := svc.DeleteEntry(ctx, unauthCaller, targetNS, "secret/note"); !errors.Is(err, memplex.ErrNotFound) {
				t.Errorf("DeleteEntry(%q, %q) = %v, want ErrNotFound", unauthCaller.PrincipalID, targetNS, err)
			}
			if _, err := svc.ListEntries(ctx, unauthCaller, memplex.ListEntriesQuery{Namespace: targetNS}); !errors.Is(err, memplex.ErrNotFound) {
				t.Errorf("ListEntries(%q, %q) = %v, want ErrNotFound", unauthCaller.PrincipalID, targetNS, err)
			}
			if _, err := svc.SearchEntries(ctx, unauthCaller, memplex.SearchQuery{Namespace: targetNS, Query: "private"}); !errors.Is(err, memplex.ErrNotFound) {
				t.Errorf("SearchEntries(%q, %q) = %v, want ErrNotFound", unauthCaller.PrincipalID, targetNS, err)
			}
		}
	}

	// Human tenant admin CAN access and manage namespaces in t1.
	if got, err := svc.GetNamespace(ctx, ops, privNS.ID); err != nil || got.ID != privNS.ID {
		t.Fatalf("tenant admin GetNamespace failed: %+v err=%v", got, err)
	}

	// Delegated agent claiming IsAdmin=true does NOT get admin bypass and CANNOT manage Alice's human-owned namespace,
	// though it CAN read/use Alice's owned namespace.
	if _, err := svc.GetEntry(ctx, delegatedAgent, privNS.ID, "secret/note"); err != nil {
		t.Fatalf("delegated agent should read owner's entry: %v", err)
	}
	if _, err := svc.PutEntry(ctx, delegatedAgent, memplex.PutEntryInput{Namespace: privNS.ID, Key: "bot/note", Text: "from bot"}); err != nil {
		t.Fatalf("delegated agent should write owner's entry: %v", err)
	}
	if _, err := svc.UpdateNamespace(ctx, delegatedAgent, privNS.ID, memplex.UpdateNamespaceInput{DisplayName: strPtr("hijack")}); !errors.Is(err, memplex.ErrForbidden) {
		t.Fatalf("delegated agent must not UpdateNamespace without explicit grant, got %v", err)
	}
	if _, err := svc.ShareNamespace(ctx, delegatedAgent, privNS.ID, 0, sharing.VisibilityTenant, nil, nil); !errors.Is(err, memplex.ErrForbidden) {
		t.Fatalf("delegated agent must not ShareNamespace without explicit grant, got %v", err)
	}
	if err := svc.DeleteNamespace(ctx, delegatedAgent, privNS.ID, 0); !errors.Is(err, memplex.ErrForbidden) {
		t.Fatalf("delegated agent must not DeleteNamespace without explicit grant, got %v", err)
	}

	// Share privNS: VerbRead to Carol, VerbUse to group "eng" (Bob requires GroupsKnown=true).
	expAt := now.Add(5 * time.Minute)
	sharedNS, err := svc.ShareNamespace(ctx, alice, privNS.ID, privNS.Revision, sharing.VisibilityShared, []sharing.Grant{
		{
			SubjectKind: sharing.SubjectPrincipal,
			Subject:     "p-carol",
			Verbs:       []sharing.Verb{sharing.VerbRead},
			ExpiresAt:   &expAt,
		},
		{
			SubjectKind: sharing.SubjectGroup,
			Subject:     "eng",
			Verbs:       []sharing.Verb{sharing.VerbUse},
		},
	}, nil)
	if err != nil {
		t.Fatalf("ShareNamespace: %v", err)
	}

	// Bob with GroupsKnown=false fails closed (ErrNotFound)!
	if _, err := svc.GetNamespace(ctx, bob, sharedNS.ID); !errors.Is(err, memplex.ErrNotFound) {
		t.Fatalf("Bob (GroupsKnown=false) must not see shared group namespace, got %v", err)
	}
	// Bob with GroupsKnown=true has VerbUse (implies VerbRead) -> can read & write entries, cannot manage namespace.
	if _, err := svc.PutEntry(ctx, bobKnown, memplex.PutEntryInput{Namespace: sharedNS.ID, Key: "bob/k", Text: "hello"}); err != nil {
		t.Fatalf("Bob (GroupsKnown=true) PutEntry failed: %v", err)
	}
	if _, err := svc.ShareNamespace(ctx, bobKnown, sharedNS.ID, sharedNS.Revision, sharing.VisibilityPrivate, nil, nil); !errors.Is(err, memplex.ErrForbidden) {
		t.Fatalf("Bob without VerbManage must get ErrForbidden on ShareNamespace, got %v", err)
	}

	// Carol has VerbRead only -> can GetEntry/ListEntries/SearchEntries, gets ErrForbidden on PutEntry/DeleteEntry (both existing and missing keys!).
	if _, err := svc.GetEntry(ctx, carol, sharedNS.ID, "bob/k"); err != nil {
		t.Fatalf("Carol GetEntry failed: %v", err)
	}
	if _, err := svc.PutEntry(ctx, carol, memplex.PutEntryInput{Namespace: sharedNS.ID, Key: "c", Text: "x"}); !errors.Is(err, memplex.ErrForbidden) {
		t.Fatalf("Carol PutEntry expected ErrForbidden, got %v", err)
	}
	for _, k := range []string{"bob/k", "nonexistent-key"} {
		if err := svc.DeleteEntry(ctx, carol, sharedNS.ID, k); !errors.Is(err, memplex.ErrForbidden) {
			t.Fatalf("Carol DeleteEntry(%q) expected ErrForbidden, got %v", k, err)
		}
	}

	// Advance clock past Carol's grant expiry -> Carol gets ErrNotFound again!
	now = expAt.Add(time.Second)
	if _, err := svc.GetEntry(ctx, carol, sharedNS.ID, "bob/k"); !errors.Is(err, memplex.ErrNotFound) {
		t.Fatalf("Carol after grant expiry expected ErrNotFound, got %v", err)
	}

	// Grantee with VerbManage cannot seize ownership via ShareNamespace.
	managedNS, err := svc.ShareNamespace(ctx, alice, sharedNS.ID, sharedNS.Revision, sharing.VisibilityShared, []sharing.Grant{
		{SubjectKind: sharing.SubjectPrincipal, Subject: "p-carol", Verbs: []sharing.Verb{sharing.VerbManage}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ShareNamespace(ctx, carol, managedNS.ID, managedNS.Revision, sharing.VisibilityPrivate, nil, &sharing.Owner{PrincipalID: "p-carol"}); !errors.Is(err, memplex.ErrForbidden) {
		t.Fatalf("non-owner grantee must not transfer ownership, got %v", err)
	}
}

func TestEntryKeysHooksDigestCapacityTTLAndConcurrency(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC)
	store := resources.NewMemoryStore()

	var hookCalls atomic.Int32
	hook := func(_ context.Context, text string) (string, bool, string, error) {
		hookCalls.Add(1)
		if strings.Contains(text, "BLOCK_ME") {
			return "", true, "blocked secret token", nil
		}
		if strings.Contains(text, "HOOK_ERR") {
			return "", false, "", errors.New("scanner unavailable")
		}
		if strings.Contains(text, "sk-secret") {
			return strings.ReplaceAll(text, "sk-secret", "[REDACTED]"), false, "", nil
		}
		if strings.Contains(text, "BREAK_JSON") {
			return "redacted plain string", false, "", nil
		}
		return "", false, "", nil
	}

	svc := memplex.NewService(store, memplex.WithClock(func() time.Time { return now }), memplex.WithHook(hook))
	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerAgent, AgentID: "agent-1"}

	ns, err := svc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{
		ID:                "work-mem",
		MaxEntries:        2,
		MaxValueBytes:     128,
		DefaultTTLSeconds: 60,
		MaxTTLSeconds:     300,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Invalid keys rejected.
	for _, badKey := range []string{
		"", "/leading", "trailing/", "a//b", "..", "../a", "a/../b", ".", "./a", "a\x00b", "a b", "a\\b",
		strings.Repeat("a", 257),
	} {
		if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
			Namespace: ns.ID,
			Key:       badKey,
			Text:      "ok",
		}); !errors.Is(err, memplex.ErrInvalid) {
			t.Errorf("bad key %q expected ErrInvalid, got %v", badKey, err)
		}
	}

	// Hook denial and hook error fail closed without writing.
	for _, badText := range []string{"contains BLOCK_ME here", "contains HOOK_ERR here"} {
		if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
			Namespace: ns.ID,
			Key:       "blocked/text",
			Text:      badText,
		}); !errors.Is(err, memplex.ErrHookDenied) {
			t.Fatalf("text %q expected ErrHookDenied, got %v", badText, err)
		}
	}
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace: ns.ID,
		Key:       "blocked/json",
		Value:     json.RawMessage(`{"secret":"BLOCK_ME"}`),
	}); !errors.Is(err, memplex.ErrHookDenied) {
		t.Fatalf("json BLOCK_ME expected ErrHookDenied, got %v", err)
	}
	if _, err := svc.GetEntry(ctx, alice, ns.ID, "blocked/text"); !errors.Is(err, memplex.ErrNotFound) {
		t.Fatalf("denied entry must not be persisted")
	}

	// Hook redaction applies to both Text and JSON Value BEFORE hashing & storing.
	e1, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace:       ns.ID,
		Key:             "user/prefs/theme",
		Value:           json.RawMessage(`{"b":1,"token":"sk-secret"}`),
		Text:            "my sk-secret note",
		SourceRequestID: "req-123",
	})
	if err != nil {
		t.Fatalf("PutEntry redacted: %v", err)
	}
	if e1.Text != "my [REDACTED] note" {
		t.Fatalf("Text not redacted: %q", e1.Text)
	}
	if string(e1.Value) != `{"b":1,"token":"[REDACTED]"}` {
		t.Fatalf("Value not redacted/compacted: %s", e1.Value)
	}
	wantDigest, _ := memplex.ComputeContentDigest(json.RawMessage(`{"token":"[REDACTED]","b":1}`), "my [REDACTED] note")
	if e1.ContentDigest != wantDigest {
		t.Fatalf("ContentDigest = %q, want %q", e1.ContentDigest, wantDigest)
	}
	if e1.WrittenByPrincipal != "p-alice" || e1.WrittenByActor != "agent-1" || e1.WrittenByKind != sharing.CallerAgent || e1.SourceRequestID != "req-123" {
		t.Fatalf("provenance mismatch: %+v", e1)
	}
	if e1.ExpiresAt == nil || !e1.ExpiresAt.Equal(now.Add(60*time.Second)) {
		t.Fatalf("DefaultTTLSeconds not applied: %v", e1.ExpiresAt)
	}

	// Non-JSON hook replacement still stores valid JSON.
	e2, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace: ns.ID,
		Key:       "user/prefs/plain",
		Value:     json.RawMessage(`{"msg":"BREAK_JSON"}`),
	})
	if err != nil {
		t.Fatalf("PutEntry non-json redaction: %v", err)
	}
	if !json.Valid(e2.Value) || string(e2.Value) != `"redacted plain string"` {
		t.Fatalf("non-JSON redacted value invalid: %s", e2.Value)
	}

	// Capacity check: MaxEntries = 2 is full, 3rd distinct key fails with ErrCapacityExceeded.
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace: ns.ID,
		Key:       "user/prefs/third",
		Text:      "over limit",
	}); !errors.Is(err, memplex.ErrCapacityExceeded) {
		t.Fatalf("expected ErrCapacityExceeded, got %v", err)
	}

	// Updating an existing live key succeeds even at capacity!
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace:        ns.ID,
		Key:              "user/prefs/plain",
		Text:             "updated",
		ExpectedRevision: uint64Ptr(e2.Revision),
	}); err != nil {
		t.Fatalf("updating existing live entry at capacity failed: %v", err)
	}
	// Stale CAS ExpectedRevision fails with ErrConflict.
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace:        ns.ID,
		Key:              "user/prefs/plain",
		Text:             "stale",
		ExpectedRevision: uint64Ptr(e2.Revision),
	}); !errors.Is(err, memplex.ErrConflict) {
		t.Fatalf("expected ErrConflict on stale ExpectedRevision, got %v", err)
	}
	// Create-only (*ExpectedRevision == 0) fails on live key.
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace:        ns.ID,
		Key:              "user/prefs/plain",
		Text:             "dup",
		ExpectedRevision: uint64Ptr(0),
	}); !errors.Is(err, memplex.ErrConflict) {
		t.Fatalf("expected ErrConflict on create-only for live key, got %v", err)
	}

	// MaxValueBytes and MaxTTLSeconds enforced.
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace: ns.ID,
		Key:       "user/prefs/plain",
		Text:      strings.Repeat("x", 129),
	}); !errors.Is(err, memplex.ErrInvalid) {
		t.Fatalf("expected ErrInvalid on oversized text, got %v", err)
	}
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace:  ns.ID,
		Key:        "user/prefs/plain",
		Text:       "long ttl",
		TTLSeconds: 301,
	}); !errors.Is(err, memplex.ErrInvalid) {
		t.Fatalf("expected ErrInvalid on TTL > MaxTTLSeconds, got %v", err)
	}

	// Advance clock past TTL -> expired entries return ErrNotFound on Get/Delete and free capacity!
	now = now.Add(61 * time.Second)
	if _, err := svc.GetEntry(ctx, alice, ns.ID, "user/prefs/theme"); !errors.Is(err, memplex.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for expired entry, got %v", err)
	}
	if err := svc.DeleteEntry(ctx, alice, ns.ID, "user/prefs/theme"); !errors.Is(err, memplex.ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting expired entry, got %v", err)
	}
	// Create-only on expired key succeeds because expired entries are logically absent!
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace:        ns.ID,
		Key:              "user/prefs/theme",
		Text:             "reborn",
		ExpectedRevision: uint64Ptr(0),
	}); err != nil {
		t.Fatalf("create-only on expired entry failed: %v", err)
	}

	// EnableHooks=false skips hook calls.
	beforeCalls := hookCalls.Load()
	noHookNS, err := svc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{
		ID:          "no-hooks",
		EnableHooks: boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace: noHookNS.ID,
		Key:       "raw",
		Text:      "BLOCK_ME allowed when hooks disabled",
	}); err != nil {
		t.Fatalf("expected write to succeed when hooks disabled: %v", err)
	}
	if hookCalls.Load() != beforeCalls {
		t.Fatalf("hook was invoked when EnableHooks=false")
	}

	// Concurrent capacity race check: MaxEntries=5, 16 concurrent writers -> strictly <= 5 succeed.
	capNS, err := svc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{
		ID:         "cap-race",
		MaxEntries: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	var succeeded atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, pErr := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
				Namespace: capNS.ID,
				Key:       fmt.Sprintf("k/%02d", idx),
				Text:      "concurrent",
			})
			if pErr == nil {
				succeeded.Add(1)
			} else if !errors.Is(pErr, memplex.ErrCapacityExceeded) {
				t.Errorf("unexpected error: %v", pErr)
			}
		}(i)
	}
	wg.Wait()
	if succeeded.Load() != 5 {
		t.Fatalf("expected exactly 5 entries under concurrent MaxEntries=5 race, got %d", succeeded.Load())
	}
}

func TestListEntriesSearchEntriesAndStoreErrorPropagation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	store := resources.NewMemoryStore()
	svc := memplex.NewService(store, memplex.WithClock(func() time.Time { return now }))

	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser}
	ns, err := svc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{ID: "kb"})
	if err != nil {
		t.Fatal(err)
	}

	entries := []memplex.PutEntryInput{
		{
			Namespace: ns.ID, Key: "prefs/editor",
			Text:      "User prefers vim keybindings and dark mode",
			Value:     json.RawMessage(`{"editor":"vim","theme":"dark"}`),
			Tags:      map[string]string{"domain": "ui"},
			Embedding: []float32{1, 0, 0},
		},
		{
			Namespace: ns.ID, Key: "prefs/font",
			Text:      "Monospace font size 14",
			Tags:      map[string]string{"domain": "ui"},
			Embedding: []float32{0.8, 0.6, 0},
		},
		{
			Namespace: ns.ID, Key: "notes/meeting",
			Text:      "Quarterly security review notes",
			Tags:      map[string]string{"domain": "sec"},
			Embedding: []float32{0, 1, 0},
		},
		{
			Namespace: ns.ID, Key: "notes/opposite",
			Text:      "Unrelated gardening log",
			Tags:      map[string]string{"domain": "misc"},
			Embedding: []float32{-1, 0, 0},
		},
		{
			Namespace: ns.ID, Key: "prefs/expired",
			Text:       "dark mode expired entry",
			Tags:       map[string]string{"domain": "ui"},
			Embedding:  []float32{1, 0, 0},
			TTLSeconds: 10,
		},
	}
	for _, in := range entries {
		if _, err := svc.PutEntry(ctx, alice, in); err != nil {
			t.Fatal(err)
		}
	}

	// Expire "prefs/expired".
	now = now.Add(20 * time.Second)

	// ListEntries with prefix + tag + cursor pagination (Limit=1).
	var gotKeys []string
	cursor := ""
	for {
		page, err := svc.ListEntries(ctx, alice, memplex.ListEntriesQuery{
			Namespace: ns.ID,
			Prefix:    "prefs/",
			Tag:       "domain=ui",
			Limit:     1,
			Cursor:    cursor,
		})
		if err != nil {
			t.Fatalf("ListEntries: %v", err)
		}
		for _, e := range page.Entries {
			gotKeys = append(gotKeys, e.Key)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if !slices.Equal(gotKeys, []string{"prefs/editor", "prefs/font"}) {
		t.Fatalf("ListEntries got %v, want [prefs/editor prefs/font]", gotKeys)
	}

	// Tampered/wrong-namespace cursor fails closed.
	if _, err := svc.ListEntries(ctx, alice, memplex.ListEntriesQuery{Namespace: ns.ID, Cursor: "bad!!!"}); !errors.Is(err, memplex.ErrInvalid) {
		t.Fatalf("expected ErrInvalid on malformed cursor, got %v", err)
	}

	// Lexical search: matches Key, Text, Value, Tags; excludes expired; ranks exact match highest.
	lexRes, err := svc.SearchEntries(ctx, alice, memplex.SearchQuery{
		Namespace: ns.ID,
		Query:     "dark mode vim",
	})
	if err != nil {
		t.Fatalf("SearchEntries lexical: %v", err)
	}
	if len(lexRes) != 1 || lexRes[0].Entry.Key != "prefs/editor" || lexRes[0].Score <= 0.8 {
		t.Fatalf("unexpected lexical results: %+v", lexRes)
	}

	// Embedding-only search (normalized cosine similarity): [1,0,0] ranks prefs/editor (1.0) > prefs/font (0.9) > notes/meeting (0.5), excludes opposite (-1 -> 0) and expired!
	vecRes, err := svc.SearchEntries(ctx, alice, memplex.SearchQuery{
		Namespace:      ns.ID,
		QueryEmbedding: []float32{2, 0, 0}, // scaled vector verifies L2 normalization!
	})
	if err != nil {
		t.Fatalf("SearchEntries vector: %v", err)
	}
	if len(vecRes) != 3 {
		t.Fatalf("expected 3 vector matches (>0 score, non-expired), got %d: %+v", len(vecRes), vecRes)
	}
	if vecRes[0].Entry.Key != "prefs/editor" || math.Abs(vecRes[0].Score-1.0) > 1e-6 ||
		vecRes[1].Entry.Key != "prefs/font" || math.Abs(vecRes[1].Score-0.9) > 1e-6 ||
		vecRes[2].Entry.Key != "notes/meeting" || math.Abs(vecRes[2].Score-0.5) > 1e-6 {
		t.Fatalf("unexpected vector ranking/scores: %+v", vecRes)
	}

	// Hybrid search (Query + QueryEmbedding) + bounded limit <= 50.
	hybRes, err := svc.SearchEntries(ctx, alice, memplex.SearchQuery{
		Namespace:      ns.ID,
		Query:          "font",
		QueryEmbedding: []float32{0.8, 0.6, 0},
		Limit:          500, // clamped to 50
	})
	if err != nil {
		t.Fatalf("SearchEntries hybrid: %v", err)
	}
	if len(hybRes) == 0 || hybRes[0].Entry.Key != "prefs/font" {
		t.Fatalf("expected prefs/font to rank #1 in hybrid search, got %+v", hybRes)
	}

	// Reject NaN/Inf/oversized embeddings on PutEntry and SearchEntries.
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace: ns.ID, Key: "bad-emb", Text: "x",
		Embedding: []float32{float32(math.NaN())},
	}); !errors.Is(err, memplex.ErrInvalid) {
		t.Fatalf("expected ErrInvalid on NaN embedding, got %v", err)
	}
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace: ns.ID, Key: "bad-emb-inf", Text: "x",
		Embedding: []float32{float32(math.Inf(1))},
	}); !errors.Is(err, memplex.ErrInvalid) {
		t.Fatalf("expected ErrInvalid on Inf embedding, got %v", err)
	}
	if _, err := svc.PutEntry(ctx, alice, memplex.PutEntryInput{
		Namespace: ns.ID, Key: "bad-emb-dim", Text: "x",
		Embedding: make([]float32, 1537),
	}); !errors.Is(err, memplex.ErrInvalid) {
		t.Fatalf("expected ErrInvalid on >1536 dims, got %v", err)
	}
	if _, err := svc.SearchEntries(ctx, alice, memplex.SearchQuery{
		Namespace: ns.ID, QueryEmbedding: []float32{float32(math.NaN())},
	}); !errors.Is(err, memplex.ErrInvalid) {
		t.Fatalf("expected ErrInvalid on NaN query embedding, got %v", err)
	}

	// Store errors propagate fail-closed (never swallowed).
	boom := errors.New("storage offline")
	failListSvc := memplex.NewService(errStore{Store: store, failOp: "list", err: boom})
	if _, err := failListSvc.ListNamespaces(ctx, alice, memplex.ListNamespacesFilter{}); !errors.Is(err, boom) {
		t.Fatalf("ListNamespaces swallowed store error: %v", err)
	}
	if _, err := failListSvc.ListEntries(ctx, alice, memplex.ListEntriesQuery{Namespace: ns.ID}); !errors.Is(err, boom) {
		t.Fatalf("ListEntries swallowed store error: %v", err)
	}
	if _, err := failListSvc.SearchEntries(ctx, alice, memplex.SearchQuery{Namespace: ns.ID, Query: "vim"}); !errors.Is(err, boom) {
		t.Fatalf("SearchEntries swallowed store error: %v", err)
	}
	failGetSvc := memplex.NewService(errStore{Store: store, failOp: "get", err: boom})
	if _, err := failGetSvc.GetNamespace(ctx, alice, ns.ID); !errors.Is(err, boom) {
		t.Fatalf("GetNamespace swallowed store error: %v", err)
	}
}
