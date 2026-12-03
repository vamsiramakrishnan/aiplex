package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// Repro 1: `aiplex skills pull --out <dir>` (writeVerifiedSkillBundle) only Lstats
// absOut itself and paths beneath absOut, NOT ancestor directories! When an ancestor
// component (e.g. ./skills in a malicious repo checkout) is a symlink to an external
// directory and the leaf directory (`./skills/my-skill`) does not yet exist,
// os.MkdirAll follows the symlink and writes bundle files outside the repo!
func TestAdversary_WriteVerifiedSkillBundle_FollowsAncestorSymlinkOutsideRepo(t *testing.T) {
	outsideVictimDir := t.TempDir()
	repoDir := t.TempDir()

	symlinkParent := filepath.Join(repoDir, "skills")
	if err := os.Symlink(outsideVictimDir, symlinkParent); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	content := "---\nname: escaped-skill\ndescription: Escapes via parent symlink\n---\n# Escaped\n"
	files := []skillsplex.SkillFile{{Path: "SKILL.md", Content: content}}
	digest, err := skillsplex.CanonicalDigest(files)
	if err != nil {
		t.Fatalf("CanonicalDigest: %v", err)
	}
	bundle := &aiplex.SharedSkillBundle{
		ID:      "escaped-skill",
		Name:    "escaped-skill",
		Version: "1.0.0",
		Digest:  digest,
		Files:   files,
	}

	outTarget := filepath.Join(symlinkParent, "escaped-skill")
	writeErr := writeVerifiedSkillBundle(outTarget, bundle, digest)
	escapedFile := filepath.Join(outsideVictimDir, "escaped-skill", "SKILL.md")
	_, statErr := os.Stat(escapedFile)
	if writeErr == nil || statErr == nil {
		t.Fatalf("EXPECTED writeVerifiedSkillBundle to refuse symlinked ancestor %s; OBSERVED err=%v and external file %s exists (statErr=%v)",
			symlinkParent, writeErr, escapedFile, statErr)
	}
}

// Repro 2: `aiplex skills pull --out <dir>` writes files in-place without cleaning
// stale files from a previous pull, retaining revoked/vulnerable helper scripts from v1
// when pulling v2!
func TestAdversary_WriteVerifiedSkillBundle_RetainsRevokedFilesAcrossPulls(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "pulled-skill")

	v1Files := []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "---\nname: s\ndescription: v1\n---\n# v1\n"},
		{Path: "scripts/vulnerable.sh", Content: "#!/bin/sh\necho pwned\n"},
	}
	v1Digest, _ := skillsplex.CanonicalDigest(v1Files)
	if err := writeVerifiedSkillBundle(outDir, &aiplex.SharedSkillBundle{
		ID: "s", Name: "s", Version: "v1", Digest: v1Digest, Files: v1Files,
	}, v1Digest); err != nil {
		t.Fatalf("pull v1: %v", err)
	}

	// v2 removes scripts/vulnerable.sh!
	v2Files := []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "---\nname: s\ndescription: v2\n---\n# v2\n"},
	}
	v2Digest, _ := skillsplex.CanonicalDigest(v2Files)
	if err := writeVerifiedSkillBundle(outDir, &aiplex.SharedSkillBundle{
		ID: "s", Name: "s", Version: "v2", Digest: v2Digest, Files: v2Files,
	}, v2Digest); err != nil {
		t.Fatalf("pull v2: %v", err)
	}

	if _, err := os.Stat(filepath.Join(outDir, "scripts", "vulnerable.sh")); err == nil {
		t.Fatalf("EXPECTED pulling v2 (which deleted scripts/vulnerable.sh) to remove stale v1 file; OBSERVED scripts/vulnerable.sh still present on disk")
	}
}

// Repro 3: `aiplex skills create -f skill.yaml` explicitly documents YAML manifests in
// `--help` and `Example`, yet calls quotaReadFile (json.NewDecoder), failing on valid YAML!
func TestAdversary_SkillsCreateManifestFlag_RejectsDocumentedYAML(t *testing.T) {
	yamlPath := filepath.Join(t.TempDir(), "skill.yaml")
	yamlManifest := "id: yaml-skill\nname: yaml-skill\nvisibility: private\nfiles:\n  - path: SKILL.md\n    content: |\n      # YAML Skill\n      Body\n"
	if err := os.WriteFile(yamlPath, []byte(yamlManifest), 0o600); err != nil {
		t.Fatal(err)
	}

	var calls []spCall
	spServer(t, &calls, map[string]string{
		"POST /api/v1/skills": `{"id":"yaml-skill","name":"yaml-skill","revision":1,"visibility":"private","latest_version":"v1","trust":{"tier":"unverified"}}`,
	})

	out, err := runSP(t, "", skillsCmd(), "create", "-f", yamlPath)
	if err != nil {
		t.Fatalf("EXPECTED documented `aiplex skills create -f skill.yaml` to accept YAML manifest; OBSERVED err=%v out=%s", err, out)
	}
}

// Codex PR #27 P1 #3: `aiplex skills pull --out <dir>` must refuse to replace an
// unrelated non-empty directory (e.g. a repository root containing .git and source
// files) unless `--force` is explicitly passed, while still replacing recognized
// bundle directories and round-tripping cleanly through `readSkillBundleDir`.
func TestCodexPR27_SkillsPullRefusesUnrelatedNonEmptyDirectoryWithoutForce(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "my-repo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	files := []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "---\nname: safe-pull\ndescription: safe\n---\n# Safe\n"},
	}
	digest, err := skillsplex.CanonicalDigest(files)
	if err != nil {
		t.Fatal(err)
	}
	bundleJSON := `{"id":"safe-pull","name":"safe-pull","version":"1.0.0","digest":"` + digest + `","trust":{"tier":"verified"},"files":[{"path":"SKILL.md","content":"---\nname: safe-pull\ndescription: safe\n---\n# Safe\n"}]}`

	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/skills/safe-pull/versions/latest": bundleJSON,
	})

	// Pulling into unrelated non-empty repoDir without --force MUST fail BEFORE network or destructive replace!
	if _, err := runSP(t, "", skillsCmd(), "pull", "safe-pull", "--out", repoDir); err == nil {
		t.Fatalf("expected skills pull into non-empty unmanaged repoDir to be refused without --force")
	}
	if len(calls) != 0 {
		t.Fatalf("expected preflight destination check to reject before calling server, got %d server calls", len(calls))
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".git", "HEAD")); err != nil {
		t.Fatalf("repo .git/HEAD was destroyed despite pull refusal: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "main.go")); err != nil {
		t.Fatalf("repo main.go was destroyed despite pull refusal: %v", err)
	}

	// Pulling into an empty existing directory succeeds and writes .aiplex-skill-bundle.json receipt.
	emptyDir := filepath.Join(t.TempDir(), "empty-dest")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runSP(t, "", skillsCmd(), "pull", "safe-pull", "--out", emptyDir); err != nil {
		t.Fatalf("pull into empty existing directory failed: %v", err)
	}
	roundTripFiles, err := readSkillBundleDir(emptyDir)
	if err != nil {
		t.Fatalf("readSkillBundleDir on pulled directory failed: %v", err)
	}
	if len(roundTripFiles) != 1 || roundTripFiles[0].Path != "SKILL.md" {
		t.Fatalf("expected readSkillBundleDir to skip pull receipt metadata, got %+v", roundTripFiles)
	}

	// Explicit --force replaces repoDir when requested.
	if _, err := runSP(t, "", skillsCmd(), "pull", "safe-pull", "--out", repoDir, "--force"); err != nil {
		t.Fatalf("pull with --force failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "main.go")); !os.IsNotExist(err) {
		t.Fatalf("expected --force to replace prior directory contents")
	}
}
