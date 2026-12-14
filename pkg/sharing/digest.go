package sharing

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// SpecDigest identifies saved specifications in both grants and catalog entries.
// Preserve numeric spellings and the legacy raw-byte fallback for malformed data.
// The standard encoder sorts object keys recursively.
func SpecDigest(raw []byte) string {
	var value any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&value) == nil {
		if canonical, err := json.Marshal(value); err == nil {
			raw = canonical
		}
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}
