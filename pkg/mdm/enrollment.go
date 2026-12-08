package mdm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/gofrs/flock"
	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
)

// Enrollment is the self-contained, versioned system-file payload delivered by
// an administrator's MDM. An old payload remains readable after renderer changes.
type Enrollment struct {
	Version string        `json:"version"`
	OS      string        `json:"os"`
	Files   []ManagedFile `json:"files"`
}

type ManagedFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

const maxEnrollmentBytes = 2 << 20

func systemTarget(osName, target string) bool {
	return allowedTarget(osName, target) && !legacyTarget(osName, target)
}

func enrollmentFor(req Request, artifacts []Artifact) Enrollment {
	out := Enrollment{Version: "v1", OS: req.OS}
	seen := map[string]bool{}
	for _, a := range artifacts {
		if !systemTarget(req.OS, a.TargetPath) || seen[a.TargetPath] {
			continue
		}
		seen[a.TargetPath] = true
		out.Files = append(out.Files, ManagedFile{a.TargetPath, a.Content})
	}
	sort.Slice(out.Files, func(i, j int) bool { return out.Files[i].Path < out.Files[j].Path })
	return out
}

// ManagedContext reads the same context object that the workstation CLI loads.
func (e Enrollment) ManagedContext() (name, endpoint string, err error) {
	for _, f := range e.Files {
		if f.Path != systemPath(e.OS, "aiplex") {
			continue
		}
		var cfg cliconfig.Config
		if json.Unmarshal([]byte(f.Content), &cfg) != nil {
			break
		}
		n := cfg.CurrentContext
		if c := cfg.Contexts[n]; idRe.MatchString(n) && c != nil && validateBaseURL(c.URL) == nil {
			return n, c.URL, nil
		}
	}
	return "", "", errors.New("enrollment has no valid managed CLI context")
}

// Sentinel errors a caller can test with errors.Is to report a bounded reason
// without sending the error text.
var (
	// ErrWrongOS means the bundle is for another operating system.
	ErrWrongOS = errors.New("bundle OS does not match this workstation")
	// ErrUntrustedPath means a managed path or one of its parents is not
	// administrator-owned and trusted.
	ErrUntrustedPath = errors.New("untrusted managed path")
	// ErrRetiredDestination means the desired bundle writes a retired path.
	ErrRetiredDestination = errors.New("retired managed destination")
)

// sentinelError keeps a detailed message while matching a sentinel.
type sentinelError struct {
	msg      string
	sentinel error
}

func (e *sentinelError) Error() string { return e.msg }
func (e *sentinelError) Unwrap() error { return e.sentinel }

func wrapSentinel(sentinel error, format string, args ...any) error {
	return &sentinelError{msg: fmt.Sprintf(format, args...), sentinel: sentinel}
}

// Digest returns the lowercase hex SHA-256 of the enrollment's JSON: the value
// `aiplex mdm plan|verify` prints and fleet rollouts name.
func Digest(e Enrollment) string {
	raw, _ := json.Marshal(e)
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

// CheckWorkstationOS verifies that the payload is intended for this host.
func (e Enrollment) CheckWorkstationOS() error {
	if e.OS != nativeOS() {
		return ErrWrongOS
	}
	return nil
}

func nativeOS() string {
	if runtime.GOOS == "darwin" {
		return OSMacOS
	}
	return runtime.GOOS
}

// Only the renderer-owned absolute destinations can be written. Relative
// project and per-user artifacts belong to the developer's own installation.
func legacyTarget(osName, path string) bool {
	// Older approved manifests can identify retired files for a byte-checked
	// removal. Never create a new deployment at a superseded location.
	switch osName {
	case OSWindows:
		switch path {
		case `C:\ProgramData\ClaudeCode\managed-settings.json`, `C:\ProgramData\Codex\requirements.toml`,
			`C:\ProgramData\Codex\managed_config.toml`, `C:\ProgramData\GeminiCli\settings.json`:
			return true
		}
	case OSMacOS:
		return path == "/Library/Application Support/Codex/requirements.toml" || path == "/Library/Application Support/Codex/managed_config.toml" || path == "/usr/local/bin/aiplex-gemini"
	}
	return false
}

func allowedTarget(osName, path string) bool {
	if path == "" || strings.HasPrefix(path, "~") {
		return false
	}
	if legacyTarget(osName, path) {
		return true
	}
	for _, key := range []string{"aiplex", ClientClaudeCode, "claude-mcp", ClientCodex, "codex-requirements", ClientGeminiCLI, ClientAntigravity} {
		if path == systemPath(osName, key) {
			return true
		}
	}
	switch osName {
	case OSWindows:
		return path == `C:\ProgramData\aiplex\bin\aiplex-gemini.ps1` ||
			path == `C:\ProgramData\aiplex\aiplex-token-proxy-task.xml` ||
			path == `C:\ProgramData\aiplex\browser\chrome-policy.reg` ||
			path == `C:\ProgramData\aiplex\browser\edge-policy.reg`
	case OSLinux:
		return path == "/usr/local/bin/aiplex-gemini" ||
			path == "/etc/systemd/user/aiplex-token-proxy.service" ||
			path == "/etc/opt/chrome/policies/managed/aiplex-browser-policy.json" ||
			path == "/etc/opt/edge/policies/managed/aiplex-browser-policy.json"
	case OSMacOS:
		return path == macGeminiLauncher ||
			path == "/Library/LaunchAgents/com.aiplex.token-proxy.plist" ||
			path == "/Library/Application Support/aiplex/browser/chrome-managed-policy.json" ||
			path == "/Library/Application Support/aiplex/browser/edge-managed-policy.json"
	}
	return false
}

func DecodeEnrollment(r io.Reader) (Enrollment, error) {
	var result Enrollment
	raw, err := io.ReadAll(io.LimitReader(r, maxEnrollmentBytes+1))
	if err != nil || len(raw) > maxEnrollmentBytes {
		return result, errors.New("cannot read bounded enrollment payload")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&result); err != nil {
		return result, errors.New("invalid enrollment JSON")
	}
	if dec.Decode(new(any)) != io.EOF {
		return result, errors.New("trailing enrollment data")
	}
	if result.Version != "v1" || !validOS[result.OS] || len(result.Files) == 0 || len(result.Files) > 32 {
		return result, errors.New("invalid enrollment version, OS or file count")
	}
	seen := map[string]bool{}
	for _, f := range result.Files {
		if !allowedTarget(result.OS, f.Path) || seen[f.Path] || len(f.Content) == 0 {
			return result, errors.New("unsupported or repeated managed path, or empty content")
		}
		seen[f.Path] = true
	}
	return result, nil
}

type FileChange struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}
type EnrollmentPlan struct {
	Digest string       `json:"digest"`
	Files  []FileChange `json:"files"`
}

func (p EnrollmentPlan) Has(action string) bool {
	return slices.ContainsFunc(p.Files, func(f FileChange) bool { return f.Action == action })
}

func fileMode(path string) fs.FileMode {
	if path == "/usr/local/bin/aiplex-gemini" || path == macGeminiLauncher {
		return 0755
	}
	return 0644
}

// Stop at the OS installation boundary. ProgramData itself permits users to
// create subdirectories on Windows, so check each actual product directory.
func trustedPath(path, boundary string, ownership bool) error {
	for current := path; current != boundary; current = filepath.Dir(current) {
		if filepath.Dir(current) == current {
			break
		}
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 || (current != path && !info.IsDir()) || ownership && !adminOwned(current, info) {
			return wrapSentinel(ErrUntrustedPath, "managed path requires administrator ownership and trusted parents: %s", current)
		}
	}
	return nil
}

func planChange(path string, want, prior *ManagedFile) (string, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if want == nil {
			return "current", nil
		}
		return "install", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > maxEnrollmentBytes {
		return "conflict", nil
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxEnrollmentBytes+1))
	if err != nil {
		return "", err
	}
	match := func(f *ManagedFile) bool {
		return f != nil && (runtime.GOOS == "windows" || info.Mode().Perm() == fileMode(f.Path)) && string(data) == f.Content
	}
	if match(want) {
		return "current", nil
	}
	if match(prior) {
		if want == nil {
			return "remove", nil
		}
		return "replace", nil
	}
	return "conflict", nil
}

// Reconcile operates only on system paths for this OS. MDM authenticates the
// bundle. Previous is an explicit known-good baseline for upgrades and rollback.
func Reconcile(ctx context.Context, desired Enrollment, previous *Enrollment, apply bool) (EnrollmentPlan, error) {
	return reconcile(ctx, desired, previous, apply, nativeOS(), "")
}

func reconcile(ctx context.Context, desired Enrollment, previous *Enrollment, apply bool, system, root string) (EnrollmentPlan, error) {
	plan := EnrollmentPlan{}
	if desired.OS != system || previous != nil && previous.OS != system {
		return plan, ErrWrongOS
	}

	want, prior := map[string]*ManagedFile{}, map[string]*ManagedFile{}
	paths := map[string]bool{}
	for _, pair := range []struct {
		bundle *Enrollment
		files  map[string]*ManagedFile
	}{{&desired, want}, {previous, prior}} {
		if pair.bundle == nil {
			continue
		}
		raw, err := json.Marshal(pair.bundle)
		if err != nil {
			return plan, err
		}
		valid, err := DecodeEnrollment(bytes.NewReader(raw))
		if err != nil {
			return plan, err
		}
		for i := range valid.Files {
			f := &valid.Files[i]
			if pair.bundle == &desired && legacyTarget(system, f.Path) {
				return plan, wrapSentinel(ErrRetiredDestination, "retired managed destination %s: export a current bundle and use the old bundle as --previous", f.Path)
			}
			pair.files[f.Path] = f
			paths[f.Path] = true
		}
	}
	plan.Digest = Digest(desired)
	locations := make(map[string]installLocation, len(paths))
	for path := range paths {
		loc, err := resolveInstallLocation(system, path, root)
		if err != nil {
			return plan, err
		}
		if err := trustedPath(loc.path, loc.boundary, root == ""); err != nil {
			return plan, err
		}
		locations[path] = loc
	}
	if apply {
		config, err := resolveInstallLocation(system, systemPath(system, "aiplex"), root)
		if err != nil {
			return plan, err
		}
		lockDir := filepath.Dir(config.path)
		lockPath := filepath.Join(lockDir, ".enrollment.lock")
		if err := trustedPath(lockPath, config.boundary, root == ""); err != nil {
			return plan, err
		}
		if err := makeManagedDirs(lockDir, config.boundary); err != nil {
			return plan, err
		}
		if err := prepareLockFile(lockPath); err != nil {
			return plan, err
		}
		if err := trustedPath(lockPath, config.boundary, root == ""); err != nil {
			return plan, err
		}
		lock := flock.New(lockPath)
		locked, err := lock.TryLock()
		if err != nil {
			return plan, err
		}
		if !locked {
			return plan, errors.New("another enrollment is running")
		}
		defer lock.Unlock()
	}
	for path := range paths {
		action, err := planChange(locations[path].path, want[path], prior[path])
		if err != nil {
			return plan, err
		}
		plan.Files = append(plan.Files, FileChange{path, action})
	}
	sort.Slice(plan.Files, func(i, j int) bool { return plan.Files[i].Path < plan.Files[j].Path })
	if !apply || plan.Has("conflict") {
		return plan, nil
	}
	for _, entry := range plan.Files {
		if err := ctx.Err(); err != nil {
			return plan, err
		}
		if entry.Action == "current" {
			continue
		}
		loc := locations[entry.Path]
		dst, boundary := loc.path, loc.boundary
		if err := trustedPath(dst, boundary, root == ""); err != nil {
			return plan, err
		}
		current, err := planChange(dst, want[entry.Path], prior[entry.Path])
		if err != nil {
			return plan, err
		}
		if current != entry.Action {
			return plan, fmt.Errorf("managed path changed during enrollment: %s", entry.Path)
		}
		if entry.Action == "install" {
			if err := makeManagedDirs(filepath.Dir(dst), boundary); err != nil {
				return plan, err
			}
			if err := trustedPath(dst, boundary, root == ""); err != nil {
				return plan, err
			}
		}
		if entry.Action == "remove" {
			err = os.Remove(dst)
		} else {
			err = installFile(dst, *want[entry.Path], entry.Action == "install")
		}
		if err != nil {
			return plan, fmt.Errorf("enroll %s: %w", entry.Path, err)
		}
	}
	return plan, nil
}

func installFile(dst string, f ManagedFile, create bool) error {
	dir := filepath.Dir(dst)
	tmp, err := newManagedTemp(dir)
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(f.Content)
	if err == nil {
		err = tmp.Chmod(fileMode(f.Path))
	}
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if create {
		return os.Link(tmp.Name(), dst)
	}
	return os.Rename(tmp.Name(), dst)
}

// IsManagedPath reports whether path is a system destination the renderer
// manages, or has managed, for osName. Per-user and project paths are never
// managed paths, so a path that passes contains no user name.
func IsManagedPath(osName, path string) bool {
	return allowedTarget(osName, path)
}
