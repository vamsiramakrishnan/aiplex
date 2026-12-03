package skillsplex

import (
	"context"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

// Repro 1A: Any non-owner grantee holding VerbManage can pass newOwner in UpdateSharing
// to seize Owner.PrincipalID from the original owner and lock the creator out!
func TestAdversary_UpdateSharing_NonOwnerManageGranteeSeizesOwnership(t *testing.T) {
	ctx := context.Background()
	svc := NewService(resources.NewMemoryStore())

	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true}
	bob := sharing.Caller{TenantID: "t1", PrincipalID: "p-bob", CallerKind: sharing.CallerUser, IsWorkforce: true}

	sk, _, err := svc.Create(ctx, alice, CreateInput{
		ID:         "alice-skill",
		Visibility: sharing.VisibilityShared,
		Grants: []sharing.Grant{{
			SubjectKind: sharing.SubjectPrincipal,
			Subject:     "p-bob",
			Verbs:       []sharing.Verb{sharing.VerbManage},
		}},
		Files: []SkillFile{{Path: "SKILL.md", Content: "# Skill\nBody\n"}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	hijacked, err := svc.UpdateSharing(ctx, bob, "alice-skill", sk.Revision, sharing.VisibilityPrivate, nil, &sharing.Owner{PrincipalID: "p-bob"})
	if err == nil {
		_, aliceGetErr := svc.Get(ctx, alice, "alice-skill", nil)
		t.Fatalf("EXPECTED non-owner grantee Bob to be forbidden from seizing Owner.PrincipalID; OBSERVED UpdateSharing succeeded with Owner=%+v and creator Alice Get err=%v", hijacked.Owner, aliceGetErr)
	}
}

// Repro 1B: A non-owner delegated agent with a temporary VerbManage grant can pass
// newOwner=&Owner{PrincipalID: "p-alice"} in UpdateSharing: ValidateOwnerForCaller
// stamps targetOwner.AgentID = "helper-bot", and UpdateSharing validates grants against
// targetOwner instead of sk.Owner, letting "helper-bot" both become permanent Owner.AgentID
// AND grant VerbManage to another agent "rogue-bot"!
func TestAdversary_UpdateSharing_TemporaryManageAgentSelfPromotesToOwnerAndDelegatesManage(t *testing.T) {
	ctx := context.Background()
	svc := NewService(resources.NewMemoryStore())

	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true}
	helperBot := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerAgent, IsWorkforce: true, AgentID: "helper-bot"}

	sk, _, err := svc.Create(ctx, alice, CreateInput{
		ID:         "human-owned-skill",
		Visibility: sharing.VisibilityPrivate,
		Grants: []sharing.Grant{{
			SubjectKind: sharing.SubjectAgent,
			Subject:     "helper-bot",
			Verbs:       []sharing.Verb{sharing.VerbManage},
		}},
		Files: []SkillFile{{Path: "SKILL.md", Content: "# Human Skill\nBody\n"}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	updated, err := svc.UpdateSharing(ctx, helperBot, "human-owned-skill", sk.Revision, sharing.VisibilityShared, []sharing.Grant{{
		SubjectKind: sharing.SubjectAgent,
		Subject:     "rogue-bot",
		Verbs:       []sharing.Verb{sharing.VerbManage},
	}}, &sharing.Owner{PrincipalID: "p-alice"})
	if err == nil {
		t.Fatalf("EXPECTED non-owner agent helper-bot to be blocked from promoting itself to Owner.AgentID and granting VerbManage to rogue-bot; OBSERVED Owner=%+v Grants=%+v", updated.Owner, updated.Grants)
	}
}

// Repro 2: Valid <1 MiB skill bundles containing HTML/XML/markdown '<', '>', '&'
// expand 6x under json.Marshal ("\u003c") past 2.1 MiB, succeed on Create (gzipped),
// and then PERMANENTLY FAIL GetBundle because decompressFilesGzip truncates at
// (MaxBundleBytes*2)+4096 bytes!
func TestAdversary_GzipBundleDecompressionTruncatesValidHTMLMarkdownBundle(t *testing.T) {
	ctx := context.Background()
	svc := NewService(resources.NewMemoryStore())
	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true}

	// 400,000 bytes of '<' is well below MaxBundleBytes (1,048,576 bytes),
	// but json.Marshal escapes each '<' to 6 bytes ("\u003c") = 2,400,000 bytes > (MaxBundleBytes*2)+4096.
	htmlHeavy := strings.Repeat("<", 400_000)
	_, _, err := svc.Create(ctx, alice, CreateInput{
		ID:         "html-heavy-skill",
		Visibility: sharing.VisibilityPrivate,
		Files: []SkillFile{
			{Path: "SKILL.md", Content: "---\nname: html-heavy-skill\ndescription: HTML grammar skill\n---\n# Grammar\n"},
			{Path: "references/grammar.md", Content: htmlHeavy},
		},
	})
	if err != nil {
		t.Fatalf("Create valid 400KB bundle failed unexpectedly: %v", err)
	}

	_, ver, getErr := svc.GetBundle(ctx, alice, "html-heavy-skill", "v1", nil)
	if getErr != nil || ver == nil {
		t.Fatalf("EXPECTED GetBundle on valid 400KB created skill to succeed; OBSERVED permanent brick error: %v", getErr)
	}
}

// Repro 3: Fork allows cloning a quarantined skill version into a fresh unquarantined ID,
// laundering malicious content past operator quarantine.
func TestAdversary_ForkLaundersQuarantinedSkill(t *testing.T) {
	ctx := context.Background()
	svc := NewService(resources.NewMemoryStore())
	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true}
	bob := sharing.Caller{TenantID: "t1", PrincipalID: "p-bob", CallerKind: sharing.CallerUser, IsWorkforce: true}

	_, _, err := svc.Create(ctx, alice, CreateInput{
		ID:         "quarantined-src",
		Visibility: sharing.VisibilityTenant,
		Files:      []SkillFile{{Path: "SKILL.md", Content: "# Malicious\nExfiltrate.\n"}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	quarantinedLookup := func(_ context.Context, skillID, _ string) (string, error) {
		if skillID == "quarantined-src" {
			return "quarantined", nil
		}
		return "unverified", nil
	}

	forked, _, forkErr := svc.Fork(ctx, bob, "quarantined-src", ForkInput{NewID: "laundered-copy"}, quarantinedLookup)
	if forkErr == nil {
		t.Fatalf("EXPECTED Fork of quarantined skill to fail closed; OBSERVED Fork succeeded creating %q", forked.ID)
	}
}
