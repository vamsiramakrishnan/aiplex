package mdm

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
)

func TestEnrollmentUsesCLIContextContract(t *testing.T) {
	req := Request{AccessPointID: "eng", BaseURL: "https://ml.example.com", ContextName: "corp", MDMTarget: TargetFiles, OS: OSLinux, Clients: []string{ClientGeminiCLI}}
	b, err := Render(req)
	if err != nil {
		t.Fatal(err)
	}
	src := findArtifact(t, b, "managed/aiplex-config.json")
	if src.TargetPath != "/etc/aiplex/config.json" {
		t.Fatal(src.TargetPath)
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	path := filepath.Join(dir, "managed.json")
	t.Setenv(cliconfig.EnvEnterpriseConfig, path)
	if err := os.WriteFile(path, []byte(src.Content), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := cliconfig.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CurrentContext != "corp" || cfg.Contexts["corp"].URL != req.BaseURL {
		t.Fatalf("enterprise context not loaded: %+v", cfg)
	}
	cfg.SetContext("personal", "https://personal.example.com", "", "", "")
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(src.Content, req.BaseURL, "https://new.example.com")), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err = cliconfig.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CurrentContext != "personal" || cfg.Contexts["corp"].URL != "https://new.example.com" {
		t.Fatal("an unrelated save copied the old fleet endpoint into the developer profile")
	}
}

func TestFleetEnrollmentUpgradeRollbackAndDrift(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux target fixture uses POSIX paths")
	}
	root := t.TempDir()
	req := Request{AccessPointID: "eng", BaseURL: "https://ai.example.com", MDMTarget: TargetFleet, OS: OSLinux, Clients: []string{ClientClaudeCode, ClientAntigravity, ClientAntigravityACP, ClientBranchyard}}
	render := func(r Request) Enrollment {
		b, err := Render(r)
		if err != nil {
			t.Fatal(err)
		}
		artifact := findArtifact(t, b, "enrollment.json")
		e, err := DecodeEnrollment(strings.NewReader(artifact.Content))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range e.Files {
			if !strings.HasPrefix(f.Path, "/") {
				t.Fatalf("non-system path %q", f.Path)
			}
		}
		return e
	}
	a := render(req)
	plan := func(bundle Enrollment, previous *Enrollment, apply bool) EnrollmentPlan {
		out, err := reconcile(context.Background(), bundle, previous, apply, OSLinux, root)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if p := plan(a, nil, false); !p.Has("install") {
		t.Fatal(p)
	}
	existing := filepath.Join(root, systemPath(OSLinux, ClientClaudeCode))
	if err := os.MkdirAll(filepath.Dir(existing), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existing, []byte("other team's policy"), 0644); err != nil {
		t.Fatal(err)
	}
	if p := plan(a, nil, true); !p.Has("conflict") {
		t.Fatal(p)
	}
	if _, err := os.Stat(filepath.Join(root, systemPath(OSLinux, "aiplex"))); !os.IsNotExist(err) {
		t.Fatal("partial install ahead of conflict")
	}
	if err := os.Remove(existing); err != nil {
		t.Fatal(err)
	}
	plan(a, nil, true)
	if p := plan(a, nil, true); p.Has("install") || p.Has("replace") || p.Has("conflict") {
		t.Fatal(p)
	}
	req.BaseURL = "https://v2.example.com"
	req.Clients = []string{ClientGeminiCLI}
	b := render(req)
	if p := plan(b, nil, true); !p.Has("conflict") {
		t.Fatal("replaced unproven baseline", p)
	}
	if p := plan(b, &a, true); !p.Has("remove") || !p.Has("replace") || !p.Has("install") {
		t.Fatal(p)
	}
	if info, err := os.Stat(filepath.Join(root, "usr/local/bin/aiplex-gemini")); err != nil || info.Mode().Perm() != 0755 {
		t.Fatal("launcher mode", err)
	}
	if _, err := os.Stat(existing); !os.IsNotExist(err) {
		t.Fatal("removed client policy retained")
	}
	if p := plan(a, &b, true); p.Has("conflict") {
		t.Fatal(p)
	}
	current := plan(a, nil, false)
	if !current.Has("current") || current.Has("install") {
		t.Fatal(current)
	}
	if err := os.Remove(existing); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "elsewhere"), existing); err != nil {
		t.Fatal(err)
	}
	if _, err := reconcile(context.Background(), a, nil, true, OSLinux, root); err == nil {
		t.Fatal("followed managed symlink")
	}
}

func TestEnrollmentRejectsArbitraryDestination(t *testing.T) {
	b, _ := json.Marshal(Enrollment{Version: "v1", OS: OSLinux, Files: []ManagedFile{{Path: "/tmp/foreign.conf", Content: "example"}}})
	if _, err := DecodeEnrollment(strings.NewReader(string(b))); err == nil {
		t.Fatal("accepted unmanaged path")
	}
}

func TestHundredSimulatedLaptopEnrollments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux system paths")
	}
	from := Enrollment{Version: "v1", OS: OSLinux, Files: []ManagedFile{{Path: "/etc/aiplex/config.json", Content: "previous fixture"}}}
	to := Enrollment{Version: "v1", OS: OSLinux, Files: []ManagedFile{{Path: "/etc/aiplex/config.json", Content: "desired fixture"}}}
	var eligible, conflicts, offline int
	for i := range 100 {
		directory := t.TempDir()
		if i >= 95 {
			offline++
			continue
		}
		var old *Enrollment
		if i >= 80 && i < 90 {
			if _, err := reconcile(t.Context(), from, nil, true, OSLinux, directory); err != nil {
				t.Fatal(err)
			}
			old = &from
		}
		if i >= 90 {
			path := filepath.Join(directory, "etc/aiplex/config.json")
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("existing unrelated policy"), 0644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := reconcile(t.Context(), to, old, true, OSLinux, directory)
		if err != nil {
			t.Fatal(err)
		}
		if got.Has("conflict") {
			conflicts++
			continue
		}
		confirmed, err := reconcile(t.Context(), to, nil, false, OSLinux, directory)
		if err != nil || !confirmed.Has("current") {
			t.Fatal(confirmed, err)
		}
		eligible++
	}
	if eligible != 90 || conflicts != 5 || offline != 5 {
		t.Fatal(eligible, conflicts, offline)
	}
}

func TestEnrollmentDigestAndSentinelErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux target fixture uses POSIX paths")
	}
	root := t.TempDir()
	b, err := Render(Request{AccessPointID: "eng", BaseURL: "https://ai.example.com", MDMTarget: TargetFleet, OS: OSLinux, Clients: []string{ClientClaudeCode}})
	if err != nil {
		t.Fatal(err)
	}
	desired, err := DecodeEnrollment(strings.NewReader(findArtifact(t, b, "enrollment.json").Content))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := reconcile(context.Background(), desired, nil, false, OSLinux, root)
	if err != nil {
		t.Fatal(err)
	}
	if got := Digest(desired); got != plan.Digest || len(got) != 64 {
		t.Fatalf("digest %q, plan %q", got, plan.Digest)
	}

	_, err = reconcile(context.Background(), desired, nil, false, OSMacOS, root)
	if !errors.Is(err, ErrWrongOS) || err.Error() != "bundle OS does not match this workstation" {
		t.Fatalf("wrong OS: %v", err)
	}
	if err := (Enrollment{OS: "plan9"}).CheckWorkstationOS(); !errors.Is(err, ErrWrongOS) {
		t.Fatal(err)
	}

	retired := Enrollment{Version: "v1", OS: OSMacOS, Files: []ManagedFile{{Path: "/Library/Application Support/Codex/requirements.toml", Content: "x"}}}
	_, err = reconcile(context.Background(), retired, nil, false, OSMacOS, root)
	if err == nil {
		t.Skip("path is not retired in this release")
	}
	if !errors.Is(err, ErrRetiredDestination) || !strings.HasPrefix(err.Error(), "retired managed destination /Library") {
		t.Fatalf("retired: %v", err)
	}

	// A symlinked parent of a managed path is untrusted.
	target := filepath.Join(root, systemPath(OSLinux, ClientClaudeCode))
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(filepath.Dir(target)), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Dir(target)); err != nil {
		t.Skip("symlinks unavailable")
	}
	_, err = reconcile(context.Background(), desired, nil, false, OSLinux, root)
	if !errors.Is(err, ErrUntrustedPath) || !strings.HasPrefix(err.Error(), "managed path requires administrator ownership and trusted parents: ") {
		t.Fatalf("untrusted: %v", err)
	}
}
