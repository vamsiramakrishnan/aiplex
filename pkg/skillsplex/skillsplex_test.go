package skillsplex_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
)

func TestCanonicalDigestAndBundleValidation(t *testing.T) {
	// Order independence.
	d1, err := skillsplex.CanonicalDigest([]skillsplex.SkillFile{
		{Path: "scripts/run.sh", Content: "#!/bin/sh\necho hi\n"},
		{Path: "SKILL.md", Content: "---\nname: demo\n---\n# Demo\n"},
	})
	if err != nil {
		t.Fatalf("CanonicalDigest: %v", err)
	}
	d2, err := skillsplex.CanonicalDigest([]skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "---\nname: demo\n---\n# Demo\n"},
		{Path: "scripts/run.sh", Content: "#!/bin/sh\necho hi\n"},
	})
	if err != nil || d1 != d2 {
		t.Fatalf("expected order-independent digest, got %q vs %q (err=%v)", d1, d2, err)
	}

	// Length-prefix framing prevents concatenation boundary collisions.
	c1, err := skillsplex.CanonicalDigest([]skillsplex.SkillFile{{Path: "ab", Content: "c"}})
	if err != nil {
		t.Fatal(err)
	}
	c2, err := skillsplex.CanonicalDigest([]skillsplex.SkillFile{{Path: "a", Content: "bc"}})
	if err != nil {
		t.Fatal(err)
	}
	if c1 == c2 {
		t.Fatalf("length-prefix collision between {ab, c} and {a, bc}: %s", c1)
	}

	// Reject malformed paths, missing SKILL.md, bad frontmatter, >200 files, >1 MiB.
	badBundles := map[string][]skillsplex.SkillFile{
		"empty":              {},
		"missing_skill_md":   {{Path: "README.md", Content: "hi"}},
		"empty_skill_md":     {{Path: "SKILL.md", Content: "   \n\t "}},
		"unclosed_fm":        {{Path: "SKILL.md", Content: "---\nname: broken\n# no close"}},
		"invalid_yaml_fm":    {{Path: "SKILL.md", Content: "---\n: [unclosed\n---\nbody"}},
		"leading_slash":      {{Path: "SKILL.md", Content: "# ok"}, {Path: "/etc/passwd", Content: "x"}},
		"trailing_slash":     {{Path: "SKILL.md", Content: "# ok"}, {Path: "dir/", Content: "x"}},
		"backslash":          {{Path: "SKILL.md", Content: "# ok"}, {Path: `dir\file.txt`, Content: "x"}},
		"dotdot":             {{Path: "SKILL.md", Content: "# ok"}, {Path: "a/../b.txt", Content: "x"}},
		"dot_segment":        {{Path: "SKILL.md", Content: "# ok"}, {Path: "./b.txt", Content: "x"}},
		"double_slash":       {{Path: "SKILL.md", Content: "# ok"}, {Path: "a//b.txt", Content: "x"}},
		"nul_byte":           {{Path: "SKILL.md", Content: "# ok"}, {Path: "a\x00b.txt", Content: "x"}},
		"control_char":       {{Path: "SKILL.md", Content: "# ok"}, {Path: "a\nb.txt", Content: "x"}},
		"duplicate_path":     {{Path: "SKILL.md", Content: "# ok"}, {Path: "SKILL.md", Content: "# dup"}},
		"invalid_utf8":       {{Path: "SKILL.md", Content: string([]byte{0xff, 0xfe})}},
		"over_1mib":          {{Path: "SKILL.md", Content: strings.Repeat("a", skillsplex.MaxBundleBytes+1)}},
	}
	for name, files := range badBundles {
		if _, _, _, err := skillsplex.ValidateBundle(files); !errors.Is(err, skillsplex.ErrInvalid) {
			t.Errorf("%s: expected ErrInvalid, got %v", name, err)
		}
	}

	tooMany := make([]skillsplex.SkillFile, skillsplex.MaxFilesPerBundle+1)
	tooMany[0] = skillsplex.SkillFile{Path: "SKILL.md", Content: "# ok"}
	for i := 1; i < len(tooMany); i++ {
		tooMany[i] = skillsplex.SkillFile{Path: fmt.Sprintf("f/%03d.txt", i), Content: "x"}
	}
	if _, _, _, err := skillsplex.ValidateBundle(tooMany); !errors.Is(err, skillsplex.ErrInvalid) {
		t.Fatalf("expected >200 files to fail with ErrInvalid, got %v", err)
	}

	// Slug checks.
	for _, badSlug := range []string{"", "-abc", "abc-", "a--b", "UpperCase", "has_underscore", strings.Repeat("a", 65)} {
		if skillsplex.ValidSlug(badSlug) {
			t.Errorf("slug %q should be invalid", badSlug)
		}
	}
	for _, goodSlug := range []string{"a", "ctx-harness", "skill-123-v2"} {
		if !skillsplex.ValidSlug(goodSlug) {
			t.Errorf("slug %q should be valid", goodSlug)
		}
	}
}

func TestServiceLifecycleImmutabilitySharingForkAndLargeBundle(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	store := resources.NewMemoryStore()
	svc := skillsplex.NewService(store, skillsplex.WithClock(func() time.Time { return now }))

	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true, Groups: []string{"eng"}, GroupsKnown: true}
	bob := sharing.Caller{TenantID: "t1", PrincipalID: "p-bob", CallerKind: sharing.CallerUser, IsWorkforce: true}
	foreign := sharing.Caller{TenantID: "t2", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsAdmin: true}

	v1Files := []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "---\nname: code-review\ndescription: Strict review\n---\n# Code Review v1\n"},
		{Path: "references/checklist.md", Content: "- Check invariants\n"},
	}
	sk, ver1, err := svc.Create(ctx, alice, skillsplex.CreateInput{
		ID:          "code-review",
		Description: "Strict review skill",
		Files:       v1Files,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if sk.Visibility != sharing.VisibilityPrivate || sk.LatestVersion != "v1" || ver1.Digest != sk.LatestDigest {
		t.Fatalf("unexpected created skill/version: %+v / %+v", sk, ver1)
	}

	// Duplicate Create fails.
	if _, _, err := svc.Create(ctx, alice, skillsplex.CreateInput{ID: "code-review", Files: v1Files}); !errors.Is(err, skillsplex.ErrAlreadyExists) {
		t.Fatalf("expected ErrAlreadyExists, got %v", err)
	}

	// Foreign tenant cannot see it even as admin of t2.
	if _, err := svc.Get(ctx, foreign, "code-review", nil); !errors.Is(err, skillsplex.ErrNotFound) {
		t.Fatalf("expected ErrNotFound in foreign tenant, got %v", err)
	}

	// Private skill denied to Bob.
	if _, err := svc.Get(ctx, bob, "code-review", nil); !errors.Is(err, skillsplex.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for Bob on private skill, got %v", err)
	}

	// Immutability: publishing v1 with different content MUST fail with ErrVersionImmutable;
	// publishing v1 with identical content is idempotent!
	modifiedFiles := []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Tampered v1\n"}}
	if _, _, err := svc.PublishVersion(ctx, alice, "code-review", skillsplex.PublishVersionInput{
		Version: "v1",
		Files:   modifiedFiles,
	}); !errors.Is(err, skillsplex.ErrVersionImmutable) {
		t.Fatalf("expected ErrVersionImmutable when mutating v1, got %v", err)
	}
	if _, idemVer, err := svc.PublishVersion(ctx, alice, "code-review", skillsplex.PublishVersionInput{
		Version: "v1",
		Files:   v1Files,
	}); err != nil || idemVer.Digest != ver1.Digest {
		t.Fatalf("expected idempotent publish of identical v1, got err=%v", err)
	}

	// Publish v2.
	v2Files := []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Code Review v2\n"}}
	sk2, ver2, err := svc.PublishVersion(ctx, alice, "code-review", skillsplex.PublishVersionInput{
		Version: "v2",
		Files:   v2Files,
	})
	if err != nil {
		t.Fatalf("PublishVersion v2: %v", err)
	}
	if sk2.LatestVersion != "v2" || len(sk2.Versions) != 2 || ver2.Digest != sk2.LatestDigest {
		t.Fatalf("expected v2 latest with 2 versions, got %+v / %+v", sk2, ver2)
	}

	// Share pinned v1 + Fork + MinTrustTier="trusted" with Bob via CAS UpdateSharing.
	if _, err := svc.UpdateSharing(ctx, alice, "code-review", sk.Revision, sharing.VisibilityShared, nil, nil); !errors.Is(err, skillsplex.ErrConflict) {
		t.Fatalf("expected stale revision %d to fail with ErrConflict, got %v", sk.Revision, err)
	}
	sharedSk, err := svc.UpdateSharing(ctx, alice, "code-review", sk2.Revision, sharing.VisibilityShared, []sharing.Grant{{
		SubjectKind:   sharing.SubjectPrincipal,
		Subject:       "p-bob",
		Verbs:         []sharing.Verb{sharing.VerbUse, sharing.VerbFork},
		PinnedVersion: "v1",
		PinnedDigest:  ver1.Digest,
		MinTrustTier:  "trusted",
	}}, nil)
	if err != nil {
		t.Fatalf("UpdateSharing: %v", err)
	}

	trustLookup := func(_ context.Context, _ string, digest string) (string, error) {
		if digest == ver1.Digest {
			return "trusted", nil
		}
		return "unverified", nil
	}

	// Bob can see skill in Get & ListVisible (via v1 pinned grant), can GetBundle by "v1" and by ver1.Digest,
	// but CANNOT GetBundle latest ("v2")!
	if _, err := svc.Get(ctx, bob, "code-review", trustLookup); err != nil {
		t.Fatalf("Bob Get failed despite valid v1 grant: %v", err)
	}
	visible, err := svc.ListVisible(ctx, bob, skillsplex.ListFilter{}, trustLookup)
	if err != nil || len(visible) != 1 || visible[0].ID != "code-review" {
		t.Fatalf("Bob ListVisible mismatch: %+v err=%v", visible, err)
	}
	if _, gotB1, err := svc.GetBundle(ctx, bob, "code-review", "v1", trustLookup); err != nil || gotB1.Digest != ver1.Digest {
		t.Fatalf("Bob GetBundle(v1) failed: %v", err)
	}
	if _, gotBDig, err := svc.GetBundle(ctx, bob, "code-review", ver1.Digest, trustLookup); err != nil || gotBDig.Version != "v1" {
		t.Fatalf("Bob GetBundle(digest) failed: %v", err)
	}
	if _, _, err := svc.GetBundle(ctx, bob, "code-review", "", trustLookup); !errors.Is(err, skillsplex.ErrForbidden) {
		t.Fatalf("Bob GetBundle(latest=v2) must be forbidden by PinnedVersion=v1, got %v", err)
	}

	// Delegated agent acting for Alice cannot UpdateSharing without SubjectAgent grant.
	delegatedAlice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerAgent, AgentID: "helper-agent"}
	if _, err := svc.UpdateSharing(ctx, delegatedAlice, "code-review", sharedSk.Revision, sharing.VisibilityTenant, nil, nil); !errors.Is(err, skillsplex.ErrForbidden) {
		t.Fatalf("delegated agent must not manage Alice's skill: got %v", err)
	}

	// Fork v1 by Bob -> creates new skill owned by Bob with exact lineage!
	forkedSk, forkedVer, err := svc.Fork(ctx, bob, "code-review", skillsplex.ForkInput{
		NewID:         "bob-review",
		SourceVersion: "v1",
	}, trustLookup)
	if err != nil {
		t.Fatalf("Fork: %v", err)
	}
	if forkedSk.Owner.PrincipalID != "p-bob" || forkedVer.Digest != forkedSk.LatestDigest || !strings.Contains(forkedVer.Files[0].Content, "name: bob-review") {
		t.Fatalf("fork owner, frontmatter name, or digest mismatch: %+v / %+v", forkedSk, forkedVer)
	}
	if forkedSk.Provenance.ForkedFrom == nil ||
		forkedSk.Provenance.ForkedFrom.ResourceKind != skillsplex.KindSkill ||
		forkedSk.Provenance.ForkedFrom.ResourceID != "code-review" ||
		forkedSk.Provenance.ForkedFrom.Version != "v1" ||
		forkedSk.Provenance.ForkedFrom.Digest != ver1.Digest ||
		forkedSk.Provenance.ForkedFrom.OwnerPrincipalID != "p-alice" {
		t.Fatalf("fork lineage mismatch: %+v", forkedSk.Provenance.ForkedFrom)
	}

	// Exact 1 MiB bundle roundtrips cleanly through transparent compression.
	oneMiBContent := "# Big Skill\n" + strings.Repeat("x\n", (skillsplex.MaxBundleBytes-12)/2)
	_, bigVer, err := svc.Create(ctx, alice, skillsplex.CreateInput{
		ID:    "max-size-skill",
		Files: []skillsplex.SkillFile{{Path: "SKILL.md", Content: oneMiBContent}},
	})
	if err != nil {
		t.Fatalf("1 MiB skill Create failed: %v", err)
	}
	_, loadedBig, err := svc.GetBundle(ctx, alice, "max-size-skill", "v1", nil)
	if err != nil || loadedBig.Digest != bigVer.Digest || len(loadedBig.Files[0].Content) != len(oneMiBContent) {
		t.Fatalf("1 MiB skill GetBundle roundtrip failed: err=%v", err)
	}
}

func TestConcurrentPublishVersionRaceSafety(t *testing.T) {
	ctx := context.Background()
	store := resources.NewMemoryStore()
	svc := skillsplex.NewService(store)
	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser}

	if _, _, err := svc.Create(ctx, alice, skillsplex.CreateInput{
		ID:    "concurrent-skill",
		Files: []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# v1\n"}},
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 2; i <= 9; i++ {
		wg.Add(1)
		go func(v int) {
			defer wg.Done()
			_, _, err := svc.PublishVersion(ctx, alice, "concurrent-skill", skillsplex.PublishVersionInput{
				Version: fmt.Sprintf("v%d", v),
				Files:   []skillsplex.SkillFile{{Path: "SKILL.md", Content: fmt.Sprintf("# v%d\n", v)}},
			})
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent PublishVersion error: %v", err)
	}

	sk, err := svc.Get(ctx, alice, "concurrent-skill", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sk.Versions) != 9 {
		t.Fatalf("expected all 9 versions recorded without lost updates, got %d", len(sk.Versions))
	}
}
