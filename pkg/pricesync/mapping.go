package pricesync

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Mapping entry statuses. Only accepted entries are ever converted. Ignored
// and rejected both mean reviewed and deliberately not priced: ignored is what
// a person writes for a SKU that is not a token price, rejected what the
// Console records for a drafted entry the reviewer turned down.
const (
	StatusAccepted = "accepted"
	StatusProposed = "proposed"
	StatusIgnored  = "ignored"
	StatusRejected = "rejected"
)

// MappingVersion is the only mapping file version this build reads.
const MappingVersion = 1

// MaxMappingBytes bounds the mapping file.
const MaxMappingBytes = 8 << 20

// Entry links one Google SKU to a model and a ledger meter.
type Entry struct {
	SKUID string `yaml:"sku_id" json:"sku_id"`
	// SKUDescription is the SKU text as it was when the entry was reviewed. An
	// accepted entry whose SKU text has since changed is not applied.
	SKUDescription string `yaml:"sku_description,omitempty" json:"sku_description,omitempty"`
	Model          string `yaml:"model,omitempty" json:"model,omitempty"`
	Provider       string `yaml:"provider,omitempty" json:"provider,omitempty"`
	Meter          string `yaml:"meter,omitempty" json:"meter,omitempty"`
	// Batch marks a SKU that prices batch requests only.
	Batch  bool   `yaml:"batch,omitempty" json:"batch,omitempty"`
	Status string `yaml:"status" json:"status"`
	Note   string `yaml:"note,omitempty" json:"note,omitempty"`
}

// Mapping is the operator-owned mapping file.
type Mapping struct {
	Version int     `yaml:"version" json:"version"`
	Entries []Entry `yaml:"entries" json:"entries"`
}

const mappingHeader = `# AIPlex price mapping: which Google Cloud billing SKU is which model and meter.
# Review every entry. Only entries with status: accepted are ever applied;
# drafted entries arrive as status: proposed. See docs/price-sync.md.
`

// LoadMapping reads a mapping file. A missing file is an empty mapping.
func LoadMapping(path string) (Mapping, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return Mapping{Version: MappingVersion}, nil
	}
	if err != nil {
		return Mapping{}, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, MaxMappingBytes+1))
	if err != nil {
		return Mapping{}, err
	}
	if len(raw) > MaxMappingBytes {
		return Mapping{}, fmt.Errorf("mapping file %s is larger than %d bytes", path, MaxMappingBytes)
	}
	return ParseMapping(raw)
}

// ParseMapping decodes a mapping strictly: unknown fields are refused.
func ParseMapping(raw []byte) (Mapping, error) {
	var m Mapping
	if len(bytes.TrimSpace(raw)) == 0 {
		return Mapping{Version: MappingVersion}, nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return Mapping{}, fmt.Errorf("mapping file: %v", err)
	}
	if err := m.Validate(); err != nil {
		return Mapping{}, fmt.Errorf("mapping file %s", strings.TrimPrefix(err.Error(), "mapping "))
	}
	return m, nil
}

// Validate checks the version, every status and every SKU id: what reading a
// mapping file checks.
func (m Mapping) Validate() error {
	if m.Version != MappingVersion {
		return fmt.Errorf("mapping version %d is not supported (want %d)", m.Version, MappingVersion)
	}
	for i, e := range m.Entries {
		switch e.Status {
		case StatusAccepted, StatusProposed, StatusIgnored, StatusRejected:
		default:
			return fmt.Errorf("mapping entry %d (sku %q): status must be accepted, proposed, ignored or rejected", i+1, e.SKUID)
		}
		if !skuIDRE.MatchString(e.SKUID) {
			return fmt.Errorf("mapping entry %d: sku_id %q is not a SKU id", i+1, e.SKUID)
		}
	}
	return nil
}

// Text limits of a stored mapping entry.
const (
	maxDescription = 300
	maxNote        = 400
)

// ValidateEntries checks what Validate checks and also refuses a SKU named
// twice, text that is too long or holds control characters, a model,
// provider or meter that is set but not usable, and an accepted entry that
// lacks any of them. The API stores only mappings that pass it; a mapping
// file is read with Validate, and Build reports such entries as invalid.
func (m Mapping) ValidateEntries() error {
	if err := m.Validate(); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i, e := range m.Entries {
		at := fmt.Sprintf("mapping entry %d (sku %s)", i+1, e.SKUID)
		if seen[e.SKUID] {
			return fmt.Errorf("%s: the SKU is named more than once", at)
		}
		seen[e.SKUID] = true
		if len(e.SKUDescription) > maxDescription || clean(e.SKUDescription, maxDescription) != strings.TrimSpace(e.SKUDescription) {
			return fmt.Errorf("%s: sku_description must be at most %d characters without control characters", at, maxDescription)
		}
		if len(e.Note) > maxNote || clean(e.Note, maxNote) != strings.TrimSpace(e.Note) {
			return fmt.Errorf("%s: note must be at most %d characters without control characters", at, maxNote)
		}
		if err := checkTarget(e); err != nil {
			return fmt.Errorf("%s: %v", at, err)
		}
	}
	return nil
}

func checkTarget(e Entry) error {
	accepted := e.Status == StatusAccepted
	switch {
	case e.Model != "" && !modelIDRE.MatchString(e.Model):
		return fmt.Errorf("model %q is not a model id", e.Model)
	case e.Provider != "" && !allowedProvider(e.Provider):
		return fmt.Errorf("provider %q is not one of %s", e.Provider, strings.Join(AllowedProviders(), ", "))
	case e.Meter != "" && !allowedMeter(e.Meter):
		return fmt.Errorf("meter %q is not one of %s", e.Meter, strings.Join(AllowedMeters, ", "))
	case accepted && (e.Model == "" || e.Provider == "" || e.Meter == ""):
		return fmt.Errorf("an accepted entry needs model, provider and meter")
	}
	return nil
}

// Canonical returns the mapping with its entries sorted by SKU id (never
// nil), the form that is stored and digested.
func (m Mapping) Canonical() Mapping {
	out := Mapping{Version: m.Version, Entries: append([]Entry{}, m.Entries...)}
	sort.SliceStable(out.Entries, func(i, j int) bool { return out.Entries[i].SKUID < out.Entries[j].SKUID })
	return out
}

// Digest is "sha256:" and the hex SHA-256 of the canonical mapping's JSON. Two
// mappings with the same entries have the same digest whatever their order.
func (m Mapping) Digest() (string, error) {
	raw, err := json.Marshal(m.Canonical())
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Marshal renders the mapping with a header, entries sorted by SKU id.
func (m Mapping) Marshal() ([]byte, error) {
	m.Version = MappingVersion
	sort.SliceStable(m.Entries, func(i, j int) bool { return m.Entries[i].SKUID < m.Entries[j].SKUID })
	var buf bytes.Buffer
	buf.WriteString(mappingHeader)
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// SaveMapping writes the mapping atomically (temporary file and rename).
func SaveMapping(path string, m Mapping) error {
	data, err := m.Marshal()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".prices-mapping-*.yaml")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// Accept marks the proposed entries for the given SKU ids accepted. It
// returns the ids that had no proposed entry.
func (m *Mapping) Accept(ids []string) []string {
	var missing []string
	for _, id := range ids {
		found := false
		for i := range m.Entries {
			if m.Entries[i].SKUID == id && m.Entries[i].Status == StatusProposed {
				m.Entries[i].Status = StatusAccepted
				found = true
			}
		}
		if !found {
			missing = append(missing, id)
		}
	}
	return missing
}

// Has reports whether any entry names the SKU.
func (m Mapping) Has(sku string) bool {
	for _, e := range m.Entries {
		if e.SKUID == sku {
			return true
		}
	}
	return false
}
