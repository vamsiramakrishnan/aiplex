package skillsplex

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type contractContentRepeat struct {
	Unit  string `json:"unit"`
	Count int    `json:"count"`
}

type contractVectorFile struct {
	Path          string                 `json:"path"`
	Content       *string                `json:"content,omitempty"`
	ContentRepeat *contractContentRepeat `json:"content_repeat,omitempty"`
}

type contractFilesGenerate struct {
	Prefix  string `json:"prefix"`
	Suffix  string `json:"suffix"`
	Count   int    `json:"count"`
	Content string `json:"content"`
}

type skillDigestVector struct {
	ID            string                 `json:"id"`
	Category      string                 `json:"category"`
	Description   string                 `json:"description"`
	Files         *[]contractVectorFile  `json:"files,omitempty"`
	FilesGenerate *contractFilesGenerate `json:"files_generate,omitempty"`
	ExpectDigest  string                 `json:"expect_digest,omitempty"`
	ExpectError   bool                   `json:"expect_error"`
	ErrorKind     string                 `json:"error_kind,omitempty"`
}

type skillDigestContractDoc struct {
	Contract  string              `json:"contract"`
	Algorithm string              `json:"algorithm"`
	Limits    map[string]int      `json:"limits"`
	Vectors   []skillDigestVector `json:"vectors"`
}

type skillDigestDeviationsDoc struct {
	Contract        string `json:"contract"`
	KnownDeviations []struct {
		VectorID string `json:"vector_id"`
		Reason   string `json:"reason"`
	} `json:"known_deviations"`
}

func materializeContractVector(t *testing.T, v skillDigestVector) []SkillFile {
	t.Helper()
	if v.FilesGenerate != nil {
		out := make([]SkillFile, 0, v.FilesGenerate.Count)
		for i := 0; i < v.FilesGenerate.Count; i++ {
			out = append(out, SkillFile{
				Path:    fmt.Sprintf("%s%03d%s", v.FilesGenerate.Prefix, i, v.FilesGenerate.Suffix),
				Content: v.FilesGenerate.Content,
			})
		}
		return out
	}
	if v.Files == nil {
		return nil
	}
	out := make([]SkillFile, 0, len(*v.Files))
	for _, f := range *v.Files {
		content := ""
		if f.Content != nil {
			content = *f.Content
		}
		if f.ContentRepeat != nil {
			content = strings.Repeat(f.ContentRepeat.Unit, f.ContentRepeat.Count)
		}
		out = append(out, SkillFile{Path: f.Path, Content: content})
	}
	return out
}

func TestSkillBundleDigestContractVectorsV1(t *testing.T) {
	t.Parallel()

	contractDir := filepath.Join("..", "..", "contracts", "skill-bundle-digest", "v1")

	// 1. Verify MANIFEST.sha256 covers every sibling file with exact SHA-256 digests.
	manifestRaw, err := os.ReadFile(filepath.Join(contractDir, "MANIFEST.sha256"))
	if err != nil {
		t.Fatalf("read MANIFEST.sha256: %v", err)
	}
	manifestHashes := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(manifestRaw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "  ", 2)
		if len(parts) != 2 || len(parts[0]) != 64 {
			t.Fatalf("malformed MANIFEST.sha256 line: %q", line)
		}
		manifestHashes[parts[1]] = parts[0]
	}

	entries, err := os.ReadDir(contractDir)
	if err != nil {
		t.Fatalf("read contract dir: %v", err)
	}
	var siblingFiles []string
	for _, e := range entries {
		if e.IsDir() || e.Name() == "MANIFEST.sha256" {
			continue
		}
		siblingFiles = append(siblingFiles, e.Name())
	}
	sort.Strings(siblingFiles)
	if len(manifestHashes) != len(siblingFiles) {
		t.Fatalf("MANIFEST.sha256 lists %d files, directory has %d sibling files (%v)",
			len(manifestHashes), len(siblingFiles), siblingFiles)
	}
	for _, name := range siblingFiles {
		wantSum, ok := manifestHashes[name]
		if !ok {
			t.Fatalf("file %s is missing from MANIFEST.sha256", name)
		}
		data, err := os.ReadFile(filepath.Join(contractDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		sum := sha256.Sum256(data)
		gotSum := hex.EncodeToString(sum[:])
		if gotSum != wantSum {
			t.Errorf("MANIFEST.sha256 mismatch for %s: got %s want %s", name, gotSum, wantSum)
		}
	}

	// 2. Load known-deviations.json and verify it is empty in canonical aiplex.
	devRaw, err := os.ReadFile(filepath.Join(contractDir, "known-deviations.json"))
	if err != nil {
		t.Fatalf("read known-deviations.json: %v", err)
	}
	var devDoc skillDigestDeviationsDoc
	if err := json.Unmarshal(devRaw, &devDoc); err != nil {
		t.Fatalf("parse known-deviations.json: %v", err)
	}
	if devDoc.Contract != "skill-bundle-digest/v1" {
		t.Errorf("known-deviations.json contract=%q want skill-bundle-digest/v1", devDoc.Contract)
	}
	if len(devDoc.KnownDeviations) != 0 {
		t.Errorf("canonical aiplex contract must have empty known_deviations, got %+v", devDoc.KnownDeviations)
	}

	// 3. Load and replay vectors.json against CanonicalDigest.
	vecRaw, err := os.ReadFile(filepath.Join(contractDir, "vectors.json"))
	if err != nil {
		t.Fatalf("read vectors.json: %v", err)
	}
	var doc skillDigestContractDoc
	if err := json.Unmarshal(vecRaw, &doc); err != nil {
		t.Fatalf("parse vectors.json: %v", err)
	}
	if doc.Contract != "skill-bundle-digest/v1" {
		t.Errorf("vectors.json contract=%q want skill-bundle-digest/v1", doc.Contract)
	}
	if doc.Limits["max_files_per_bundle"] != MaxFilesPerBundle ||
		doc.Limits["max_bundle_bytes"] != MaxBundleBytes ||
		doc.Limits["max_path_length"] != MaxPathLength {
		t.Errorf("vectors.json limits %v do not match package constants (%d, %d, %d)",
			doc.Limits, MaxFilesPerBundle, MaxBundleBytes, MaxPathLength)
	}

	seenIDs := map[string]bool{}
	seenCategories := map[string]bool{}
	gotDigests := map[string]string{}

	for _, v := range doc.Vectors {
		if v.ID == "" {
			t.Fatal("vector with empty id")
		}
		if seenIDs[v.ID] {
			t.Fatalf("duplicate vector id %q", v.ID)
		}
		seenIDs[v.ID] = true
		seenCategories[v.Category] = true

		t.Run(v.ID, func(t *testing.T) {
			files := materializeContractVector(t, v)
			digest, err := CanonicalDigest(files)
			if v.ExpectError {
				if err == nil {
					t.Fatalf("expected error (%s), got digest %q", v.ErrorKind, digest)
				}
				if !errors.Is(err, ErrInvalid) {
					t.Errorf("expected ErrInvalid, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if digest != v.ExpectDigest {
				t.Fatalf("digest mismatch: got %q want %q", digest, v.ExpectDigest)
			}
			gotDigests[v.ID] = digest
		})
	}

	for _, reqCat := range []string{"path_ordering", "unicode", "empty_content", "duplicate_path", "size_limits"} {
		if !seenCategories[reqCat] {
			t.Errorf("missing required vector category %q", reqCat)
		}
	}
	if gotDigests["path_ordering_unsorted_a"] == "" || gotDigests["path_ordering_unsorted_a"] != gotDigests["path_ordering_unsorted_b"] {
		t.Errorf("unsorted path ordering vectors must match: a=%q b=%q",
			gotDigests["path_ordering_unsorted_a"], gotDigests["path_ordering_unsorted_b"])
	}
}
