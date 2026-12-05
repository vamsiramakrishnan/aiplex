package fleet

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
)

var (
	idPattern           = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	digestPattern       = regexp.MustCompile(`^[0-9a-f]{64}$`)
	principalPattern    = regexp.MustCompile(`^principal-[0-9a-f]{64}$`)
	deviceIDPattern     = regexp.MustCompile(`^dev-[0-9a-f]{24}$`)
	requestIDPattern    = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	receiptIDPattern    = regexp.MustCompile(`^[A-Za-z0-9._:-]{8,128}$`)
	agentIDPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	presenceCodePattern = regexp.MustCompile(`^fpc_[0-9a-f]{32}$`)
)

// ValidID reports whether id is a ring, rollout or access point reference.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// ValidOS reports whether os is a supported operating system.
func ValidOS(os string) bool { return os == OSMacOS || os == OSLinux || os == OSWindows }

// ValidDigest reports whether d is a lowercase hex SHA-256.
func ValidDigest(d string) bool { return digestPattern.MatchString(d) }

// ValidAgentID reports whether id can be an agent registration's client ID.
func ValidAgentID(id string) bool { return agentIDPattern.MatchString(id) }

// ValidPrincipalID reports whether p is a verified principal ID.
func ValidPrincipalID(p string) bool { return principalPattern.MatchString(p) }

// DeviceID derives the pseudonymous device ID for a tenant and principal.
func DeviceID(tenant, principalID string) string {
	sum := sha256.Sum256([]byte("aiplex-fleet-device\x00" + tenant + "\x00" + principalID))
	return "dev-" + hex.EncodeToString(sum[:])[:24]
}

// ValidDeviceID reports whether id has the shape of a device ID.
func ValidDeviceID(id string) bool { return deviceIDPattern.MatchString(id) }

// ClaimID is the ID of the claim record for a ring and operating system.
func ClaimID(ring, os string) string { return ring + "." + os }

// ReceiptKeyFor hashes the reporting principal and its receipt ID.
func ReceiptKeyFor(principalID, receiptID string) string {
	sum := sha256.Sum256([]byte(principalID + "\x00" + receiptID))
	return hex.EncodeToString(sum[:])[:32]
}

// ValidRequestID reports whether id can be an access point request ID.
func ValidRequestID(id string) bool { return requestIDPattern.MatchString(id) }

// ValidReceiptID reports whether id is an acceptable receipt idempotency key.
func ValidReceiptID(id string) bool { return receiptIDPattern.MatchString(id) }

// EvidenceID is the KindEvidence record ID of one enrollment of a device.
func EvidenceID(deviceID, enrollmentID string) string { return deviceID + "." + enrollmentID }
