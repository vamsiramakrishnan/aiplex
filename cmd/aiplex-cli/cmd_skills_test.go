package main

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
)

const skillsInvocationsBody = `[{"id":"inv-1","agent_id":"agent-a","instance_id":"","skill_name":"summarize","status":"ok","started_at":"2026-11-01T10:00:00Z","reported_at":"2026-11-01T10:00:01Z"}]`

func TestSkillsInvocationsLimitFlag(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/skills/invocations": skillsInvocationsBody})

	out, err := runSP(t, "", skillsCmd(), "invocations", "--limit", "5", "--agent", "agent-a")
	if err != nil {
		t.Fatal(out, err)
	}
	if len(calls) != 1 || calls[0].query != "agent_id=agent-a&limit=5" {
		t.Fatalf("calls %+v", calls)
	}
	if !strings.Contains(out, "inv-1") || !strings.Contains(out, "1 invocation(s)") {
		t.Fatalf("table:\n%s", out)
	}

	calls = nil
	if _, err := runSP(t, "", skillsCmd(), "invocations"); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].query != "limit=100" {
		t.Fatalf("the default limit is the server's 100: %+v", calls)
	}
}

func TestSkillsInvocationsLimitValidation(t *testing.T) {
	for _, arg := range []string{"--limit=0", "--limit=-3", "--limit=1001", "--limit=many"} {
		var calls []spCall
		spServer(t, &calls, map[string]string{"GET /api/v1/skills/invocations": skillsInvocationsBody})
		_, err := runSP(t, "", skillsCmd(), "invocations", arg)
		if err == nil {
			t.Errorf("%s must be refused", arg)
			continue
		}
		if code := reportError(io.Discard, skillsCmd(), nil, err); code != 2 {
			t.Errorf("%s: exit code %d, want 2 (%v)", arg, code, err)
		}
		if len(calls) != 0 {
			t.Errorf("%s must not call the API: %+v", arg, calls)
		}
	}
}

func TestSkillsInvocationsStructuredOutput(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/skills/invocations": skillsInvocationsBody})

	output = "json"
	out, err := runSP(t, "", skillsCmd(), "invocations", "--limit", "1")
	var got []map[string]any
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || len(got) != 1 || got[0]["skill_name"] != "summarize" {
		t.Fatalf("json: %v\n%s", err, out)
	}

	output = "yaml"
	out, err = runSP(t, "", skillsCmd(), "invocations", "--limit", "1")
	if err != nil || !strings.Contains(out, "skill_name: summarize") {
		t.Fatalf("yaml: %v\n%s", err, out)
	}
}

func TestSkillsSharedCreatePullDigestVerificationAndUnknownTrust(t *testing.T) {
	bundleDir := t.TempDir()
	skillMD := "---\nname: go-review\ndescription: Go diff review\n---\n# Go Review\nCheck error handling.\n"
	if err := osWriteTestFile(t, bundleDir+"/SKILL.md", skillMD); err != nil {
		t.Fatal(err)
	}
	files := []aiplexSkillFileAlias{{Path: "SKILL.md", Content: skillMD}}
	validDigest := mustCanonicalSkillDigest(t, files)

	var calls []spCall
	spServer(t, &calls, map[string]string{
		"POST /api/v1/skills":                   `{"id":"go-review","name":"go-review","revision":1,"visibility":"shared","latest_version":"1.0.0","latest_digest":"` + validDigest + `","trust":{"tier":"unverified","total_managed_uses":0}}`,
		"GET /ap/local/skills/go-review/bundle": `{"id":"go-review","name":"go-review","version":"1.0.0","digest":"` + validDigest + `","request_id":"req-pull-1","trust":{"tier":"emerging","total_managed_uses":6},"files":[{"path":"SKILL.md","content":` + jsonQuote(skillMD) + `}]}`,
		"GET /ap/local/skills/tampered/bundle":  `{"id":"tampered","name":"tampered","version":"1.0.0","digest":"sha256:0000000000000000000000000000000000000000000000000000000000000000","request_id":"req-bad","trust":{"tier":"unverified"},"files":[{"path":"SKILL.md","content":` + jsonQuote(skillMD) + `}]}`,
		"GET /api/v1/skills/go-review":          `{"id":"go-review","name":"go-review","revision":1,"visibility":"private","owner":{"principal_id":"user-alice"},"trust":{"tier":"unverified"}}`,
		"PUT /api/v1/skills/go-review/shares":   `{"id":"go-review","name":"go-review","revision":2,"visibility":"shared","owner":{"principal_id":"user-alice","group":"eng"},"grants":[{"subject_kind":"group","subject":"eng","verbs":["read","use"]}],"trust":{"tier":"unverified"}}`,
		"GET /api/v1/skills/go-review/trust":    `{"tier":"unverified","digest":"` + validDigest + `","total_managed_uses":0,"deduplicated_uses":0}`,
	})

	// 1. Create from bundle directory.
	out, err := runSP(t, "", skillsCmd(), "create", "go-review", "--dir", bundleDir, "--visibility", "shared", "--grant", "group:eng:read,use")
	if err != nil || !strings.Contains(out, "Created skill go-review") {
		t.Fatalf("skills create: %v\n%s", err, out)
	}

	// 2. Pull verified bundle writes SKILL.md cleanly.
	pullDir := t.TempDir() + "/pulled"
	out, err = runSP(t, "", skillsCmd(), "pull", "go-review", "--access-point", "local", "--out", pullDir)
	if err != nil || !strings.Contains(out, "(verified)") {
		t.Fatalf("skills pull: %v\n%s", err, out)
	}
	gotDisk := mustReadTestFile(t, pullDir+"/SKILL.md")
	if gotDisk != skillMD {
		t.Fatalf("pulled content mismatch: %q", gotDisk)
	}

	// 3. Tampered digest is refused BEFORE creating output directory or writing files.
	tamperedOut := t.TempDir() + "/must-not-exist"
	if _, err := runSP(t, "", skillsCmd(), "pull", "tampered", "--access-point", "local", "--out", tamperedOut); err == nil || !strings.Contains(err.Error(), "digest verification failed") {
		t.Fatalf("expected digest verification failure, got %v", err)
	}
	if testPathExists(tamperedOut) {
		t.Fatalf("tampered bundle wrote to disk at %s", tamperedOut)
	}

	// 4. Share updates grants with If-Match revision.
	out, err = runSP(t, "", skillsCmd(), "share", "go-review", "--visibility", "shared", "--owner-group", "eng", "--grant", "group:eng:read,use")
	if err != nil || !strings.Contains(out, "revision 2") {
		t.Fatalf("skills share: %v\n%s", err, out)
	}
	if last := calls[len(calls)-1]; last.ifMatch != "1" {
		t.Fatalf("expected If-Match 1 on share update, got %+v", last)
	}

	// 5. Trust with zero attempts prints "unknown" for ratios/scores, never 0% or 0.000.
	out, err = runSP(t, "", skillsCmd(), "trust", "go-review")
	if err != nil {
		t.Fatalf("skills trust: %v", err)
	}
	for _, want := range []string{"Success rate:          unknown", "Wilson 95% lower:      unknown", "Trust score:           unknown", "Distinct groups:       unknown"} {
		if !strings.Contains(out, want) {
			t.Errorf("trust output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "0.0%") || strings.Contains(out, "0.000") {
		t.Errorf("nil trust ratios must never print as zero:\n%s", out)
	}
}

type aiplexSkillFileAlias = skillsplex.SkillFile

func osWriteTestFile(t *testing.T, path, content string) error {
	t.Helper()
	return os.WriteFile(path, []byte(content), 0o600)
}

func mustReadTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func testPathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func mustCanonicalSkillDigest(t *testing.T, files []skillsplex.SkillFile) string {
	t.Helper()
	d, err := skillsplex.CanonicalDigest(files)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
