package processproof

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"math/big"
	"strings"
	"time"
	"unicode"

	"github.com/golang-jwt/jwt/v5"
)

const (
	enrollmentType = "aiplex-device+jwt"
	maxEnrollment  = 2048
	MaxLifetime    = 24 * time.Hour
)

var errEnrollment = errors.New("invalid, expired or untrusted device enrollment")

// Enrollment is approved by the enterprise enrollment authority. The public key
// belongs to a single broker. No credential used for ordinary sign-in goes here.
type Enrollment struct {
	Issuer            string `json:"issuer"`
	Audience          string `json:"audience"`
	DeviceID          string `json:"device_id"`
	FleetEnrollmentID string `json:"fleet_enrollment_id,omitempty"`
	Tenant            string `json:"tenant_id"`
	Principal         string `json:"principal_id"`
	Actor             string `json:"actor_id,omitempty"`
	PublicKey         string `json:"public_key"`
}

type certificate struct {
	jwt.RegisteredClaims
	DeviceID          string `json:"device_id"`
	FleetEnrollmentID string `json:"fleet_enrollment_id,omitempty"`
	Tenant            string `json:"tenant_id"`
	Actor             string `json:"actor_id,omitempty"`
	PublicKey         string `json:"public_key"`
}

func ParsePublicKey(raw string) (*ecdsa.PublicKey, error) {
	der, err := base64.StdEncoding.Strict().DecodeString(raw)
	if err != nil || base64.StdEncoding.EncodeToString(der) != raw {
		return nil, errEnrollment
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	key, ok := pub.(*ecdsa.PublicKey)
	if err != nil || !ok || key.Curve != elliptic.P256() {
		return nil, errEnrollment
	}
	return key, nil
}

func ValidID(s string) bool {
	return len(s) > 0 && len(s) <= 512 && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (e Enrollment) valid() bool {
	_, err := ParsePublicKey(e.PublicKey)
	return err == nil && ValidID(e.Issuer) && ValidID(e.Audience) && ValidID(e.DeviceID) && (e.FleetEnrollmentID == "" || ValidID(e.FleetEnrollmentID)) && ValidID(e.Tenant) && ValidID(e.Principal) && (e.Actor == "" || ValidID(e.Actor))
}

// Issue authorizes an already attested device key outside the request path.
// sign receives a SHA256 digest and returns a DER encoded P-256 signature.
func Issue(ctx context.Context, e Enrollment, kid string, now time.Time, ttl time.Duration, sign func(context.Context, [32]byte) ([]byte, error)) (string, error) {
	if !e.valid() || !ValidID(kid) || ttl < time.Second || ttl > MaxLifetime || sign == nil {
		return "", errEnrollment
	}
	c := certificate{
		RegisteredClaims: jwt.RegisteredClaims{Issuer: e.Issuer, Audience: jwt.ClaimStrings{e.Audience}, Subject: e.Principal,
			IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(ttl))},
		DeviceID: e.DeviceID, FleetEnrollmentID: e.FleetEnrollmentID, Tenant: e.Tenant, Actor: e.Actor, PublicKey: e.PublicKey,
	}
	t := jwt.NewWithClaims(jwt.SigningMethodES256, c)
	t.Header["typ"] = enrollmentType
	t.Header["kid"] = kid
	input, err := t.SigningString()
	if err != nil || len(input)+87 > maxEnrollment {
		return "", errEnrollment
	}
	sig, err := sign(ctx, sha256.Sum256([]byte(input)))
	if err != nil {
		return "", err
	}
	return signed(input, sig)
}

func signed(input string, der []byte) (string, error) {
	var sig struct{ R, S *big.Int }
	rest, err := asn1.Unmarshal(der, &sig)
	if err != nil || len(rest) != 0 || sig.R == nil || sig.S == nil {
		return "", errEnrollment
	}
	var wire [64]byte
	for i, n := range []*big.Int{sig.R, sig.S} {
		if n.Sign() <= 0 || n.Cmp(elliptic.P256().Params().N) >= 0 {
			return "", errEnrollment
		}
		n.FillBytes(wire[i*32 : (i+1)*32])
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(wire[:]), nil
}

func VerifyEnrollment(raw string, roots map[string]*ecdsa.PublicKey, issuer, audience string, now time.Time) (Enrollment, error) {
	if len(raw) == 0 || len(raw) > maxEnrollment || len(roots) == 0 {
		return Enrollment{}, errEnrollment
	}
	var c certificate
	_, err := jwt.ParseWithClaims(raw, &c, func(t *jwt.Token) (any, error) {
		kid, ok := t.Header["kid"].(string)
		if !ok || !ValidID(kid) || roots[kid] == nil || t.Header["typ"] != enrollmentType || len(t.Header) != 3 {
			return nil, errEnrollment
		}
		return roots[kid], nil
	}, jwt.WithValidMethods([]string{"ES256"}), jwt.WithStrictDecoding(), jwt.WithIssuer(issuer), jwt.WithAudience(audience),
		jwt.WithTimeFunc(func() time.Time { return now }), jwt.WithIssuedAt(), jwt.WithExpirationRequired())
	if err != nil || len(c.Audience) != 1 || c.IssuedAt == nil || c.ExpiresAt == nil || !c.ExpiresAt.After(c.IssuedAt.Time) || c.ExpiresAt.Sub(c.IssuedAt.Time) > MaxLifetime {
		return Enrollment{}, errEnrollment
	}
	e := Enrollment{Issuer: c.Issuer, Audience: c.Audience[0], DeviceID: c.DeviceID, FleetEnrollmentID: c.FleetEnrollmentID, Tenant: c.Tenant, Principal: c.Subject, Actor: c.Actor, PublicKey: c.PublicKey}
	if !e.valid() || e.Issuer != issuer || e.Audience != audience {
		return Enrollment{}, errEnrollment
	}
	pub, _ := ParsePublicKey(e.PublicKey)
	for _, root := range roots {
		if root != nil && pub.Equal(root) {
			return Enrollment{}, errEnrollment
		}
	}
	return e, nil
}
