package sharing

import (
	"testing"
	"time"
)

// Repro 1: SubjectClient omits the delegated-agent VerbManage guard enforced on
// SubjectPrincipal and SubjectGroup, allowing any delegated agent sharing an OAuth
// client_id (azp) to exercise VerbManage (and allowing an agent with VerbManage
// to self-escalate persistently by granting VerbManage to SubjectClient).
func TestAdversary_SubjectClientGrantBypassesDelegatedAgentManageGuard(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	owner := Owner{PrincipalID: "principal-alice"}
	grants := []Grant{{
		ID:          "gr_client_manage",
		SubjectKind: SubjectClient,
		Subject:     "vscode-client",
		Verbs:       []Verb{VerbManage},
	}}
	delegatedAgent := Caller{
		TenantID:    "tenant-a",
		PrincipalID: "principal-bob",
		CallerKind:  CallerAgent,
		IsWorkforce: true,
		AgentID:     "untrusted-subagent",
		ClientID:    "vscode-client",
	}

	dec := Authorize(delegatedAgent, "tenant-a", owner, VisibilityShared, grants, VerbManage, "v1", "", "unverified", DefaultTierRank, now)
	if dec.Allowed {
		t.Fatalf("EXPECTED delegated agent without SubjectAgent grant to be denied VerbManage on SubjectClient grant; OBSERVED Decision=%+v", dec)
	}
}

// Repro 2: ValidateOwnerForCaller only restricts Owner.AgentID when CallerKind == "agent",
// allowing any non-admin human user to forge Owner.AgentID = "<victim-or-colluding-agent>"
// (which also grants that agent permanent owner VerbManage bypass).
func TestAdversary_ValidateOwnerForCaller_HumanCanSpoofArbitraryAgentID(t *testing.T) {
	humanCaller := Caller{
		TenantID:    "tenant-a",
		PrincipalID: "principal-alice",
		CallerKind:  CallerUser,
		IsWorkforce: true,
		GroupsKnown: true,
	}
	got, err := ValidateOwnerForCaller(humanCaller, Owner{
		PrincipalID: "principal-alice",
		AgentID:     "system-release-bot",
	})
	if err == nil {
		t.Fatalf("EXPECTED ValidateOwnerForCaller to reject forged AgentID from human caller; OBSERVED nil error and Owner=%+v", got)
	}
}

// Repro 3: Authorize allows VerbUse, VerbInvoke, and VerbFork on a QUARANTINED
// version ("quarantined") whenever Visibility == VisibilityTenant, caller is owner,
// or a Grant has MinTrustTier == "" — violating package invariant "quarantined or
// insufficient trust tiers are refused".
func TestAdversary_Authorize_QuarantinedTierStillAllowedForTenantAndUnpinnedGrants(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	owner := Owner{PrincipalID: "principal-alice"}
	peer := Caller{
		TenantID:    "tenant-a",
		PrincipalID: "principal-bob",
		CallerKind:  CallerUser,
		IsWorkforce: true,
	}

	dec := Authorize(peer, "tenant-a", owner, VisibilityTenant, nil, VerbFork, "v1", "sha256:1111111111111111111111111111111111111111111111111111111111111111", "quarantined", DefaultTierRank, now)
	if dec.Allowed {
		t.Fatalf("EXPECTED Authorize to refuse VerbFork on quarantined version; OBSERVED Decision=%+v", dec)
	}
}
