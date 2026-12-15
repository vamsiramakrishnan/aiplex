// Package gcp issues short-lived AIPlex device enrollments with Cloud KMS.
// The device signs individual requests locally. Only issuance needs Google ADC.
package gcp

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"errors"
	"fmt"
	"hash/crc32"
	"regexp"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/processproof"
	"google.golang.org/api/cloudkms/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

// Issuer pins a specific EC_SIGN_P256_SHA256 version to the independently
// provisioned public key used by the AIPlex verifier.
type Issuer struct {
	KeyVersion string // projects/.../locations/.../keyRings/.../cryptoKeys/.../cryptoKeyVersions/N
	KeyID      string // verifier key ID
	PublicKey  string // standard base64 DER SubjectPublicKeyInfo
}

var keyVersion = regexp.MustCompile(`^projects/([a-z][a-z0-9-]{4,28}[a-z0-9]|[1-9][0-9]{0,18})/locations/[a-z][a-z0-9-]{0,62}/keyRings/[A-Za-z0-9_-]{1,63}/cryptoKeys/[A-Za-z0-9_-]{1,63}/cryptoKeyVersions/[1-9][0-9]{0,18}$`)

// Issue signs one administrator-approved binding. The caller must establish
// the device's identity, possession of its key and authorized user assignment.
func (i Issuer) Issue(ctx context.Context, e processproof.Enrollment, now time.Time, ttl time.Duration, opts ...option.ClientOption) (string, error) {
	if !keyVersion.MatchString(i.KeyVersion) {
		return "", errors.New("expected full Cloud KMS CryptoKeyVersion resource with a numeric version")
	}
	pin, err := processproof.ParsePublicKey(i.PublicKey)
	if err != nil {
		return "", errors.New("expected a pinned P-256 issuer public key in base64 DER format")
	}
	if i.PublicKey == e.PublicKey {
		return "", errors.New("device key must differ from the issuer key")
	}
	return processproof.Issue(ctx, e, i.KeyID, now, ttl, func(ctx context.Context, digest [32]byte) ([]byte, error) {
		service, err := cloudkms.NewService(ctx, opts...)
		if err != nil {
			return nil, errors.New("cannot initialize Cloud KMS client, check Application Default Credentials")
		}
		keys := service.Projects.Locations.KeyRings.CryptoKeys.CryptoKeyVersions
		resp, err := keys.AsymmetricSign(i.KeyVersion, &cloudkms.AsymmetricSignRequest{
			Digest:          &cloudkms.Digest{Sha256: base64.StdEncoding.EncodeToString(digest[:])},
			DigestCrc32c:    checksum(digest[:]),
			ForceSendFields: []string{"DigestCrc32c"}, // Zero is a valid CRC.
		}).Context(ctx).Do()
		if err != nil {
			// API responses can include request data. Return only the status.
			var apiErr *googleapi.Error
			if errors.As(err, &apiErr) {
				return nil, fmt.Errorf("Cloud KMS signing failed (HTTP %d), check key version, signing permission and quota", apiErr.Code)
			}
			return nil, errors.New("Cloud KMS signing unavailable, check connectivity and credentials")
		}
		if resp == nil {
			return nil, errors.New("missing Cloud KMS signing response")
		}
		sig, err := base64.StdEncoding.Strict().DecodeString(resp.Signature)
		if err != nil || resp.Name != i.KeyVersion || !resp.VerifiedDigestCrc32c || checksum(sig) != resp.SignatureCrc32c {
			return nil, errors.New("Cloud KMS response failed key version or integrity checks")
		}
		if !ecdsa.VerifyASN1(pin, digest[:], sig) {
			return nil, errors.New("Cloud KMS signature does not match the pinned issuer key and enrollment digest")
		}
		return sig, nil
	})
}

func checksum(data []byte) int64 {
	return int64(crc32.Checksum(data, crc32.MakeTable(crc32.Castagnoli)))
}
