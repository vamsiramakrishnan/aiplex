package fleet

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io"
	"time"
)

// NewPresenceCode reads 16 bytes from random and returns a presence code.
func NewPresenceCode(random io.Reader) (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(random, b[:]); err != nil {
		return "", fmt.Errorf("generate presence code: %w", err)
	}
	return "fpc_" + hex.EncodeToString(b[:]), nil
}

// ValidPresenceCode reports whether code has the shape of a presence code.
func ValidPresenceCode(code string) bool { return presenceCodePattern.MatchString(code) }

// HashPresenceCode returns the hex SHA-256 of code.
func HashPresenceCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// PresenceValid reports whether code matches an unexpired stored hash. Every
// stored hash is compared in constant time.
func (ev Evidence) PresenceValid(code string, now time.Time) bool {
	if !ValidPresenceCode(code) {
		return false
	}
	h := []byte(HashPresenceCode(code))
	ok := 0
	for _, p := range ev.Presence {
		match := subtle.ConstantTimeCompare(h, []byte(p.SHA256))
		if now.Before(p.ExpiresAt) {
			ok |= match
		}
	}
	return ok == 1
}
