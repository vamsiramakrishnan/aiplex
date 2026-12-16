package resources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// NonceStore is an optional durable store for single-use assertions. Exactly
// one concurrent claim may succeed across all replicas. A false result with
// no error means replay. Errors (including ambiguous commits) must deny access.
// Generate fresh nonces: old claims may survive past retainUntil.
type NonceStore interface {
	ClaimOnce(ctx context.Context, tenant, namespace, nonce string, retainUntil time.Time) (bool, error)
}

// NonceKey isolates tenants and protocols and avoids storing raw nonce values.
// Both storage engines use microsecond precision. Round up to retain the claim
// for at least the requested interval, even on databases that truncate timestamps.
func NonceKey(tenant, namespace, nonce string, retainUntil time.Time) (string, time.Time, error) {
	for _, part := range []string{tenant, namespace, nonce} {
		if part == "" || len(part) > 512 || strings.ContainsRune(part, 0) {
			return "", time.Time{}, errors.New("invalid nonce identity")
		}
	}
	deadline := retainUntil.UTC().Add(time.Microsecond - 1).Truncate(time.Microsecond)
	if !retainUntil.After(time.Now()) || deadline.Year() > 9999 {
		return "", time.Time{}, errors.New("invalid nonce retention deadline")
	}
	sum := sha256.Sum256([]byte(tenant + "\x00" + namespace + "\x00" + nonce))
	return hex.EncodeToString(sum[:]), deadline, nil
}
