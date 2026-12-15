package processproof

import (
	"crypto/ecdsa"
	"errors"
)

// Roots accepts a small, explicitly pinned rotation set. Key IDs never select
// a URL, file or resource supplied by a requesting device.
func Roots(pins map[string]string) (map[string]*ecdsa.PublicKey, error) {
	if len(pins) == 0 || len(pins) > 8 {
		return nil, errors.New("configure 1 to 8 enrollment keys")
	}
	keys := make(map[string]*ecdsa.PublicKey, len(pins))
	for kid, pin := range pins {
		key, err := ParsePublicKey(pin)
		if !ValidID(kid) || err != nil {
			return nil, errors.New("invalid enrollment key ID or P-256 public key")
		}
		keys[kid] = key
	}
	return keys, nil
}
