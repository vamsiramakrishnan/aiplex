package sharing_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

func TestValidateOwnerForCallerStampingAndBoundaries(t *testing.T) {
	alice := sharing.Caller{
		TenantID:    "tenant-1",
		PrincipalID: "p-alice",
		CallerKind:  sharing.CallerUser,
		IsWorkforce: true,
		Groups:      []string{"eng", "sec"},
		GroupsKnown: true,
	}

	// Stamps PrincipalID when empty.
	owner, err := sharing.ValidateOwnerForCaller(alice, sharing.Owner{Group: "eng"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if owner.PrincipalID != "p-alice" || owner.Group != "eng" {
		t.Fatalf("unexpected stamped owner: %+v", owner)
	}

	// Rejects setting another PrincipalID for non-admin.
	if _, err := sharing.ValidateOwnerForCaller(alice, sharing.Owner{PrincipalID: "p-bob"}); !errors.Is(err, sharing.ErrInvalidOwner) {
		t.Fatalf("expected ErrInvalidOwner for foreign principal, got %v", err)
	}

	// Rejects unverified group membership (GroupsKnown=false or non-member).
	unknownGroups := alice
	unknownGroups.GroupsKnown = false
	if _, err := sharing.ValidateOwnerForCaller(unknownGroups, sharing.Owner{Group: "eng"}); !errors.Is(err, sharing.ErrInvalidOwner) {
		t.Fatalf("expected ErrInvalidOwner when GroupsKnown=false, got %v", err)
	}
	if _, err := sharing.ValidateOwnerForCaller(alice, sharing.Owner{Group: "finance"}); !errors.Is(err, sharing.ErrInvalidOwner) {
		t.Fatalf("expected ErrInvalidOwner for non-member group, got %v", err)
	}

	// Agent caller stamps AgentID and rejects mismatched AgentID.
	agentCaller := sharing.Caller{
		TenantID:    "tenant-1",
		PrincipalID: "p-alice",
		CallerKind:  sharing.CallerAgent,
		AgentID:     "agent-alpha",
	}
	agentOwner, err := sharing.ValidateOwnerForCaller(agentCaller, sharing.Owner{})
	if err != nil {
		t.Fatalf("agent ValidateOwnerForCaller: %v", err)
	}
	if agentOwner.PrincipalID != "p-alice" || agentOwner.AgentID != "agent-alpha" {
		t.Fatalf("expected stamped agent owner, got %+v", agentOwner)
	}
	if _, err := sharing.ValidateOwnerForCaller(agentCaller, sharing.Owner{AgentID: "agent-beta"}); !errors.Is(err, sharing.ErrInvalidOwner) {
		t.Fatalf("expected ErrInvalidOwner on mismatched AgentID, got %v", err)
	}

	// Admin can set explicit owner principal, group, and agent.
	admin := sharing.Caller{TenantID: "tenant-1", PrincipalID: "p-admin", IsAdmin: true}
	customOwner, err := sharing.ValidateOwnerForCaller(admin, sharing.Owner{PrincipalID: "p-bob", Group: "finance", AgentID: "agent-beta"})
	if err != nil || customOwner.PrincipalID != "p-bob" || customOwner.Group != "finance" || customOwner.AgentID != "agent-beta" {
		t.Fatalf("admin owner override failed: %+v, err=%v", customOwner, err)
	}
}

func TestValidateGrantsAndSelfEscalationGuard(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	valid := []sharing.Grant{
		{
			ID:            "g1",
			SubjectKind:   sharing.SubjectPrincipal,
			Subject:       "p-bob",
			Verbs:         []sharing.Verb{sharing.VerbUse, sharing.VerbFork},
			PinnedVersion: "v1",
			PinnedDigest:  digest,
			MinTrustTier:  "trusted",
		},
	}
	if err := sharing.ValidateGrants(valid); err != nil {
		t.Fatalf("ValidateGrants rejected valid grant: %v", err)
	}

	badCases := map[string][]sharing.Grant{
		"empty_subject":      {{SubjectKind: sharing.SubjectPrincipal, Subject: "", Verbs: []sharing.Verb{sharing.VerbRead}}},
		"bad_subject_kind":   {{SubjectKind: "team", Subject: "eng", Verbs: []sharing.Verb{sharing.VerbRead}}},
		"empty_verbs":        {{SubjectKind: sharing.SubjectPrincipal, Subject: "p-bob"}},
		"bad_verb":           {{SubjectKind: sharing.SubjectPrincipal, Subject: "p-bob", Verbs: []sharing.Verb{"delete"}}},
		"bad_digest":         {{SubjectKind: sharing.SubjectPrincipal, Subject: "p-bob", Verbs: []sharing.Verb{sharing.VerbUse}, PinnedDigest: "md5:1234"}},
		"bad_tier":           {{SubjectKind: sharing.SubjectPrincipal, Subject: "p-bob", Verbs: []sharing.Verb{sharing.VerbUse}, MinTrustTier: "super-trusted"}},
		"quarantined_tier":   {{SubjectKind: sharing.SubjectPrincipal, Subject: "p-bob", Verbs: []sharing.Verb{sharing.VerbUse}, MinTrustTier: "quarantined"}},
		"self_escalate_self": {{SubjectKind: sharing.SubjectAgent, Subject: "agent-1", Verbs: []sharing.Verb{sharing.VerbManage}, GrantedBy: "agent-1"}},
	}
	for name, grants := range badCases {
		if err := sharing.ValidateGrants(grants); !errors.Is(err, sharing.ErrInvalidGrant) {
			t.Errorf("%s: expected ErrInvalidGrant, got %v", name, err)
		}
	}

	// Non-owner delegated agent cannot grant VerbManage to any SubjectAgent.
	delegatedAgent := sharing.Caller{
		TenantID:    "tenant-1",
		PrincipalID: "p-alice",
		CallerKind:  sharing.CallerAgent,
		AgentID:     "agent-helper",
	}
	humanOwned := sharing.Owner{PrincipalID: "p-alice"}
	escalate := []sharing.Grant{{
		SubjectKind: sharing.SubjectAgent,
		Subject:     "agent-other",
		Verbs:       []sharing.Verb{sharing.VerbManage},
	}}
	if err := sharing.ValidateGrantsForCaller(delegatedAgent, humanOwned, escalate); !errors.Is(err, sharing.ErrInvalidGrant) {
		t.Fatalf("expected non-owner agent granting manage to SubjectAgent to fail, got %v", err)
	}
}

func TestAuthorizeFailClosedDelegationGuardPinsAndTrust(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	digestV1 := "sha256:" + strings.Repeat("1", 64)
	digestV2 := "sha256:" + strings.Repeat("2", 64)
	owner := sharing.Owner{PrincipalID: "p-alice", Group: "eng"}

	// 1. Tenant isolation fail-closed.
	for _, tc := range []struct {
		callerTenant string
		resTenant    string
	}{
		{"", "t1"},
		{"t1", ""},
		{"t1", "t2"},
	} {
		dec := sharing.Authorize(
			sharing.Caller{TenantID: tc.callerTenant, PrincipalID: "p-alice", IsAdmin: true},
			tc.resTenant, owner, sharing.VisibilityTenant, nil, sharing.VerbRead, "v1", digestV1, "verified", sharing.DefaultTierRank, now,
		)
		if dec.Allowed {
			t.Fatalf("expected tenant check to fail closed for (%q, %q)", tc.callerTenant, tc.resTenant)
		}
	}

	// 2. Delegation guard: delegated agent acting for human owner can use/read,
	//    but CANNOT manage unless owner.AgentID matches OR explicit SubjectAgent VerbManage grant exists.
	delegated := sharing.Caller{
		TenantID:    "t1",
		PrincipalID: "p-alice",
		CallerKind:  sharing.CallerAgent,
		AgentID:     "untrusted-agent",
	}
	if dec := sharing.Authorize(delegated, "t1", owner, sharing.VisibilityPrivate, nil, sharing.VerbUse, "v1", digestV1, "unverified", sharing.DefaultTierRank, now); !dec.Allowed {
		t.Fatalf("delegated agent should be allowed VerbUse on owner's resource: %+v", dec)
	}
	if dec := sharing.Authorize(delegated, "t1", owner, sharing.VisibilityPrivate, nil, sharing.VerbManage, "v1", digestV1, "unverified", sharing.DefaultTierRank, now); dec.Allowed {
		t.Fatalf("delegated agent MUST NOT be allowed VerbManage without owner.AgentID or SubjectAgent grant: %+v", dec)
	}

	// Explicit SubjectAgent grant with VerbManage unlocks management for that specific agent.
	explicitGrant := []sharing.Grant{{
		ID:          "gr_delegate",
		SubjectKind: sharing.SubjectAgent,
		Subject:     "untrusted-agent",
		Verbs:       []sharing.Verb{sharing.VerbManage},
	}}
	if dec := sharing.Authorize(delegated, "t1", owner, sharing.VisibilityPrivate, explicitGrant, sharing.VerbManage, "v1", digestV1, "unverified", sharing.DefaultTierRank, now); !dec.Allowed || dec.GrantID != "gr_delegate" {
		t.Fatalf("expected explicit SubjectAgent grant to allow manage: %+v", dec)
	}

	// Owning agent (owner.AgentID == caller.AgentID) can manage its own created resource.
	agentOwned := sharing.Owner{PrincipalID: "p-alice", AgentID: "creator-agent"}
	creatorCaller := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerAgent, AgentID: "creator-agent"}
	if dec := sharing.Authorize(creatorCaller, "t1", agentOwned, sharing.VisibilityPrivate, nil, sharing.VerbManage, "v1", digestV1, "unverified", sharing.DefaultTierRank, now); !dec.Allowed || dec.Reason != "owner" {
		t.Fatalf("expected creator agent to manage its own resource: %+v", dec)
	}

	// 3. Group owner requires GroupsKnown == true.
	groupMemberUnknown := sharing.Caller{TenantID: "t1", PrincipalID: "p-carol", Groups: []string{"eng"}, GroupsKnown: false}
	if dec := sharing.Authorize(groupMemberUnknown, "t1", owner, sharing.VisibilityPrivate, nil, sharing.VerbRead, "v1", digestV1, "unverified", sharing.DefaultTierRank, now); dec.Allowed {
		t.Fatalf("group owner MUST fail closed when GroupsKnown=false")
	}
	groupMemberKnown := groupMemberUnknown
	groupMemberKnown.GroupsKnown = true
	if dec := sharing.Authorize(groupMemberKnown, "t1", owner, sharing.VisibilityPrivate, nil, sharing.VerbUse, "v1", digestV1, "unverified", sharing.DefaultTierRank, now); !dec.Allowed || dec.Reason != "group_owner" {
		t.Fatalf("expected verified group owner to be allowed: %+v", dec)
	}

	// 4. VisibilityTenant allows read, use, invoke, fork, but NEVER manage.
	bob := sharing.Caller{TenantID: "t1", PrincipalID: "p-bob", CallerKind: sharing.CallerUser}
	for _, v := range []sharing.Verb{sharing.VerbRead, sharing.VerbUse, sharing.VerbInvoke, sharing.VerbFork} {
		if dec := sharing.Authorize(bob, "t1", owner, sharing.VisibilityTenant, nil, v, "v1", digestV1, "unverified", sharing.DefaultTierRank, now); !dec.Allowed {
			t.Errorf("VisibilityTenant should allow %s: %+v", v, dec)
		}
	}
	if dec := sharing.Authorize(bob, "t1", owner, sharing.VisibilityTenant, nil, sharing.VerbManage, "v1", digestV1, "unverified", sharing.DefaultTierRank, now); dec.Allowed {
		t.Fatalf("VisibilityTenant MUST NEVER allow VerbManage")
	}

	// 5. Grants: verb implications, expiry, PinnedVersion, PinnedDigest, MinTrustTier, quarantined block.
	future := now.Add(time.Hour)
	past := now.Add(-time.Minute)
	grants := []sharing.Grant{
		{
			ID:          "expired",
			SubjectKind: sharing.SubjectPrincipal,
			Subject:     "p-bob",
			Verbs:       []sharing.Verb{sharing.VerbManage},
			ExpiresAt:   &past,
		},
		{
			ID:            "pinned-trusted",
			SubjectKind:   sharing.SubjectPrincipal,
			Subject:       "p-bob",
			Verbs:         []sharing.Verb{sharing.VerbUse},
			PinnedVersion: "v1",
			PinnedDigest:  digestV1,
			MinTrustTier:  "trusted",
			ExpiresAt:     &future,
		},
		{
			ID:          "group-invoke",
			SubjectKind: sharing.SubjectGroup,
			Subject:     "ml-team",
			Verbs:       []sharing.Verb{sharing.VerbInvoke},
		},
		{
			ID:          "client-read",
			SubjectKind: sharing.SubjectClient,
			Subject:     "claude-code-cli",
			Verbs:       []sharing.Verb{sharing.VerbRead},
		},
	}

	// Expired manage grant is skipped.
	if dec := sharing.Authorize(bob, "t1", owner, sharing.VisibilityShared, grants, sharing.VerbManage, "v1", digestV1, "verified", sharing.DefaultTierRank, now); dec.Allowed {
		t.Fatalf("expired grant must not authorize manage")
	}
	// Matching version + digest + trusted tier allows use AND implied read.
	if dec := sharing.Authorize(bob, "t1", owner, sharing.VisibilityShared, grants, sharing.VerbUse, "v1", digestV1, "trusted", sharing.DefaultTierRank, now); !dec.Allowed || dec.GrantID != "pinned-trusted" {
		t.Fatalf("expected pinned-trusted grant to allow use: %+v", dec)
	}
	if dec := sharing.Authorize(bob, "t1", owner, sharing.VisibilityShared, grants, sharing.VerbRead, "v1", digestV1, "verified", sharing.DefaultTierRank, now); !dec.Allowed {
		t.Fatalf("VerbUse must imply VerbRead: %+v", dec)
	}
	// Wrong digest, wrong version, lower tier, or quarantined must all deny.
	if dec := sharing.Authorize(bob, "t1", owner, sharing.VisibilityShared, grants, sharing.VerbUse, "v2", digestV1, "trusted", sharing.DefaultTierRank, now); dec.Allowed {
		t.Errorf("wrong version must fail PinnedVersion")
	}
	if dec := sharing.Authorize(bob, "t1", owner, sharing.VisibilityShared, grants, sharing.VerbUse, "v1", digestV2, "trusted", sharing.DefaultTierRank, now); dec.Allowed {
		t.Errorf("wrong digest must fail PinnedDigest")
	}
	if dec := sharing.Authorize(bob, "t1", owner, sharing.VisibilityShared, grants, sharing.VerbUse, "v1", digestV1, "emerging", sharing.DefaultTierRank, now); dec.Allowed {
		t.Errorf("insufficient trust tier must fail MinTrustTier")
	}
	if dec := sharing.Authorize(bob, "t1", owner, sharing.VisibilityShared, grants, sharing.VerbUse, "v1", digestV1, "quarantined", sharing.DefaultTierRank, now); dec.Allowed {
		t.Errorf("quarantined target must fail MinTrustTier")
	}

	// SubjectGroup requires GroupsKnown.
	daveUnknown := sharing.Caller{TenantID: "t1", PrincipalID: "p-dave", Groups: []string{"ml-team"}, GroupsKnown: false}
	if dec := sharing.Authorize(daveUnknown, "t1", owner, sharing.VisibilityShared, grants, sharing.VerbInvoke, "v1", digestV1, "unverified", sharing.DefaultTierRank, now); dec.Allowed {
		t.Errorf("SubjectGroup grant must fail when GroupsKnown=false")
	}
	daveKnown := daveUnknown
	daveKnown.GroupsKnown = true
	// VerbInvoke also implies VerbRead!
	if dec := sharing.Authorize(daveKnown, "t1", owner, sharing.VisibilityShared, grants, sharing.VerbRead, "v1", digestV1, "unverified", sharing.DefaultTierRank, now); !dec.Allowed || dec.GrantID != "group-invoke" {
		t.Errorf("VerbInvoke must imply VerbRead for SubjectGroup: %+v", dec)
	}

	// SubjectClient match.
	clientCaller := sharing.Caller{TenantID: "t1", PrincipalID: "p-eve", ClientID: "claude-code-cli", CallerKind: sharing.CallerClient}
	if dec := sharing.Authorize(clientCaller, "t1", owner, sharing.VisibilityShared, grants, sharing.VerbRead, "v1", digestV1, "unverified", sharing.DefaultTierRank, now); !dec.Allowed || dec.GrantID != "client-read" {
		t.Errorf("SubjectClient grant should match client caller: %+v", dec)
	}
}
