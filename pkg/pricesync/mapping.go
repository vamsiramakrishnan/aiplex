package pricesync

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"gopkg.in/yaml.v3"
)

// Mapping entry statuses. Only accepted entries are ever converted.
const (
	StatusAccepted = "accepted"
	StatusProposed = "proposed"
	StatusIgnored  = "ignored"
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
	if m.Version != MappingVersion {
		return Mapping{}, fmt.Errorf("mapping file version %d is not supported (want %d)", m.Version, MappingVersion)
	}
	for i, e := range m.Entries {
		switch e.Status {
		case StatusAccepted, StatusProposed, StatusIgnored:
		default:
			return Mapping{}, fmt.Errorf("mapping entry %d (sku %q): status must be accepted, proposed or ignored", i+1, e.SKUID)
		}
		if !skuIDRE.MatchString(e.SKUID) {
			return Mapping{}, fmt.Errorf("mapping entry %d: sku_id %q is not a SKU id", i+1, e.SKUID)
		}
	}
	return m, nil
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
