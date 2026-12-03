// Package skillsplex implements the tenant-scoped, content-addressed,
// versioned skill bundle registry backed by pkg/resources.Store.
package skillsplex

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

const (
	KindSkill        = "skill"
	KindSkillVersion = "skill-version"

	MaxFilesPerBundle   = 200
	MaxBundleBytes      = 1 << 20 // 1 MiB decoded content bound
	MaxBundleJSONBytes  = 8 << 20 // 8 MiB wire JSON bound (6x \uXXXX escaping + metadata)
	MaxPathLength       = 256
	MaxDescriptionBytes = 2048
	MaxNotesBytes       = 2048
	MaxTags             = 16

	bundleHashPrefix = "aiplex-skill-bundle-v1\x00"
	SkillEntrypoint  = "SKILL.md"
)

var (
	ErrNotFound         = errors.New("skill not found")
	ErrVersionNotFound  = errors.New("skill version not found")
	ErrAlreadyExists    = errors.New("skill already exists")
	ErrConflict         = errors.New("skill revision conflict")
	ErrVersionImmutable = errors.New("skill version is immutable")
	ErrInvalid          = errors.New("invalid skill specification")
	ErrForbidden        = errors.New("skill access denied")

	slugPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)
	tagKeyRe    = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,31}$`)
)

// SkillFile is one UTF-8 file inside a skill bundle.
type SkillFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// ValidSlug checks whether s is a canonical skill/agent slug:
// ^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$ with no consecutive "--".
func ValidSlug(s string) bool {
	return slugPattern.MatchString(s) && !strings.Contains(s, "--")
}

// ValidateCleanPath validates a relative '/' bundle file path, rejecting empty
// paths, leading or trailing '/', '\', '.' or '..' segments, '//', and NUL or
// ASCII control characters.
func ValidateCleanPath(p string) error {
	if p == "" || len(p) > MaxPathLength {
		return fmt.Errorf("%w: file path must be 1..%d bytes", ErrInvalid, MaxPathLength)
	}
	if !utf8.ValidString(p) {
		return fmt.Errorf("%w: file path must be valid UTF-8", ErrInvalid)
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return fmt.Errorf("%w: file path %q must be relative without leading or trailing '/'", ErrInvalid, p)
	}
	if strings.ContainsRune(p, '\\') {
		return fmt.Errorf("%w: file path %q cannot contain '\\'", ErrInvalid, p)
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: file path cannot contain NUL or control characters", ErrInvalid)
		}
	}
	segments := strings.Split(p, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: file path %q contains disallowed segment %q", ErrInvalid, p, seg)
		}
	}
	if path.Clean(p) != p {
		return fmt.Errorf("%w: file path %q is not canonical", ErrInvalid, p)
	}
	return nil
}

// validateSkillMarkdown ensures SKILL.md is non-empty UTF-8 markdown and, when
// YAML frontmatter is present at the top of the file, that the frontmatter is
// properly closed and parses as a YAML mapping.
func validateSkillMarkdown(content string) error {
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("%w: %s cannot be empty", ErrInvalid, SkillEntrypoint)
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if strings.HasPrefix(normalized, "---\n") || normalized == "---" {
		rest := strings.TrimPrefix(normalized, "---\n")
		if normalized == "---" {
			return fmt.Errorf("%w: %s has unclosed YAML frontmatter", ErrInvalid, SkillEntrypoint)
		}
		endIdx := -1
		bodyAfter := ""
		if strings.HasPrefix(rest, "---\n") || rest == "---" {
			endIdx = 0
			bodyAfter = strings.TrimPrefix(strings.TrimPrefix(rest, "---"), "\n")
		} else if i := strings.Index(rest, "\n---\n"); i >= 0 {
			endIdx = i
			bodyAfter = rest[i+len("\n---\n"):]
		} else if strings.HasSuffix(rest, "\n---") {
			endIdx = len(rest) - len("\n---")
			bodyAfter = ""
		}
		if endIdx < 0 {
			return fmt.Errorf("%w: %s has unclosed YAML frontmatter", ErrInvalid, SkillEntrypoint)
		}
		fmText := rest[:endIdx]
		var fm map[string]any
		if err := yaml.Unmarshal([]byte(fmText), &fm); err != nil {
			return fmt.Errorf("%w: %s has invalid YAML frontmatter: %v", ErrInvalid, SkillEntrypoint, err)
		}
		if len(fm) == 0 && strings.TrimSpace(bodyAfter) == "" {
			return fmt.Errorf("%w: %s must have non-empty frontmatter or markdown body", ErrInvalid, SkillEntrypoint)
		}
	}
	return nil
}

// canonicalizeFiles validates file count, total size, UTF-8, clean relative
// paths, and uniqueness, returning a sorted copy and total content byte size.
func canonicalizeFiles(files []SkillFile, requireEntrypoint bool) ([]SkillFile, int64, error) {
	if len(files) == 0 || len(files) > MaxFilesPerBundle {
		return nil, 0, fmt.Errorf("%w: bundle must contain 1..%d files (got %d)", ErrInvalid, MaxFilesPerBundle, len(files))
	}
	out := make([]SkillFile, len(files))
	seen := make(map[string]struct{}, len(files))
	var totalBytes int64
	hasSkillMD := false
	for i, f := range files {
		if err := ValidateCleanPath(f.Path); err != nil {
			return nil, 0, err
		}
		if !utf8.ValidString(f.Content) {
			return nil, 0, fmt.Errorf("%w: file %q content must be valid UTF-8", ErrInvalid, f.Path)
		}
		if _, dup := seen[f.Path]; dup {
			return nil, 0, fmt.Errorf("%w: duplicate file path %q", ErrInvalid, f.Path)
		}
		seen[f.Path] = struct{}{}
		totalBytes += int64(len(f.Content))
		if totalBytes > MaxBundleBytes {
			return nil, 0, fmt.Errorf("%w: bundle exceeds maximum size of %d bytes", ErrInvalid, MaxBundleBytes)
		}
		if f.Path == SkillEntrypoint {
			hasSkillMD = true
			if err := validateSkillMarkdown(f.Content); err != nil {
				return nil, 0, err
			}
		}
		out[i] = f
	}
	if requireEntrypoint && !hasSkillMD {
		return nil, 0, fmt.Errorf("%w: bundle must include %s", ErrInvalid, SkillEntrypoint)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, totalBytes, nil
}

// ValidateBundle validates and canonicalizes a complete skill bundle (requiring SKILL.md).
func ValidateBundle(files []SkillFile) ([]SkillFile, string, int64, error) {
	sorted, totalBytes, err := canonicalizeFiles(files, true)
	if err != nil {
		return nil, "", 0, err
	}
	digest := hashSortedFiles(sorted)
	return sorted, digest, totalBytes, nil
}

// CanonicalDigest validates file paths, UTF-8, duplicate paths, count and size
// bounds, sorts files lexicographically by Path, and computes:
//
//	"sha256:" + hex(SHA256("aiplex-skill-bundle-v1\x00" || sum_i(u64_be(len(path)) || path || u64_be(len(content)) || content)))
func CanonicalDigest(files []SkillFile) (string, error) {
	sorted, _, err := canonicalizeFiles(files, false)
	if err != nil {
		return "", err
	}
	return hashSortedFiles(sorted), nil
}

func hashSortedFiles(sorted []SkillFile) string {
	h := sha256.New()
	_, _ = h.Write([]byte(bundleHashPrefix))
	var lenBuf [8]byte
	for _, f := range sorted {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(f.Path)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(f.Path))
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(f.Content)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(f.Content))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func validateOptionalText(s string, max int, field string) error {
	if s == "" {
		return nil
	}
	if len(s) > max || !utf8.ValidString(s) {
		return fmt.Errorf("%w: %s exceeds %d bytes or is invalid UTF-8", ErrInvalid, field, max)
	}
	for _, r := range s {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return fmt.Errorf("%w: %s contains control characters", ErrInvalid, field)
		}
	}
	return nil
}

func validateTags(tags map[string]string) (map[string]string, error) {
	if len(tags) == 0 {
		return nil, nil
	}
	if len(tags) > MaxTags {
		return nil, fmt.Errorf("%w: tags bounded to %d entries", ErrInvalid, MaxTags)
	}
	out := make(map[string]string, len(tags))
	for k, v := range tags {
		if !tagKeyRe.MatchString(k) {
			return nil, fmt.Errorf("%w: invalid tag key %q", ErrInvalid, k)
		}
		if v == "" || len(v) > 128 || !utf8.ValidString(v) || strings.TrimSpace(v) != v {
			return nil, fmt.Errorf("%w: invalid tag value for %q", ErrInvalid, k)
		}
		for _, r := range v {
			if r < 0x20 || r == 0x7f {
				return nil, fmt.Errorf("%w: tag value for %q contains control characters", ErrInvalid, k)
			}
		}
		out[k] = v
	}
	return out, nil
}

func validateVersionOrDefault(version string, fallback string) (string, error) {
	if version == "" {
		version = fallback
	}
	if !sharing.ValidVersionLabel(version) {
		return "", fmt.Errorf("%w: invalid version %q", ErrInvalid, version)
	}
	return version, nil
}

func marshalNoEscapeHTML(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return out, nil
}

func rewriteForkedSkillMarkdown(content, sourceID, sourceName, newName string) string {
	if newName == "" || !ValidSlug(newName) {
		return content
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return content
	}
	rest := strings.TrimPrefix(normalized, "---\n")
	endIdx := -1
	suffix := ""
	if strings.HasPrefix(rest, "---\n") || rest == "---" {
		return content
	} else if i := strings.Index(rest, "\n---\n"); i >= 0 {
		endIdx = i
		suffix = rest[i:]
	} else if strings.HasSuffix(rest, "\n---") {
		endIdx = len(rest) - len("\n---")
		suffix = "\n---"
	}
	if endIdx < 0 {
		return content
	}
	fmText := rest[:endIdx]
	var fm map[string]any
	if err := yaml.Unmarshal([]byte(fmText), &fm); err != nil {
		return content
	}
	curName, ok := fm["name"].(string)
	if !ok || strings.TrimSpace(curName) == "" || curName == newName {
		return content
	}
	if (sourceID != "" || sourceName != "") && curName != sourceID && curName != sourceName {
		return content
	}
	lines := strings.Split(fmText, "\n")
	replaced := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") && strings.HasPrefix(trimmed, "name:") {
			lines[i] = "name: " + newName
			replaced = true
			break
		}
	}
	if replaced {
		candidate := "---\n" + strings.Join(lines, "\n") + suffix
		if validateSkillMarkdown(candidate) == nil {
			return candidate
		}
	}
	fm["name"] = newName
	reencoded, err := yaml.Marshal(fm)
	if err != nil {
		return content
	}
	candidate := "---\n" + strings.TrimRight(string(reencoded), "\n") + suffix
	if validateSkillMarkdown(candidate) == nil {
		return candidate
	}
	return content
}

func compressFilesGzip(rawJSON []byte) (string, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return "", err
	}
	if _, err := zw.Write(rawJSON); err != nil {
		_ = zw.Close()
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

const maxDecompressedBundleJSONBytes = (MaxBundleBytes * 6) + 65536

func decompressFilesGzip(encoded string) ([]byte, error) {
	compressed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	limited := io.LimitReader(zr, maxDecompressedBundleJSONBytes+1)
	out, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(out)) > maxDecompressedBundleJSONBytes {
		return nil, fmt.Errorf("%w: compressed bundle exceeds maximum decompressed size", ErrInvalid)
	}
	return out, nil
}
