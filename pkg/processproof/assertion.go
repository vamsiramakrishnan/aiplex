package processproof

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
)

const AssertionType = "aiplex-process+jwt"

// Claims embeds an optional authority-signed enrollment. Legacy central issuers
// omit it. The verifier chooses exactly one trust mode at startup.
type Claims struct {
	jwt.RegisteredClaims
	Tenant     string `json:"tenant_id"`
	Actor      string `json:"actor_id,omitempty"`
	App        string `json:"app"`
	Signer     string `json:"signer"`
	Build      string `json:"build_sha256"`
	Route      Route  `json:"route"`
	Enrollment string `json:"enrollment,omitempty"`
}

// DeviceProof returns a signing callback for use inside a trusted forwarder.
// The callback must never be exposed over IPC. Device keys sign the JWS input,
// while the enrollment authority only signs during device provisioning.
func DeviceProof(raw string, roots map[string]*ecdsa.PublicKey, issuer, audience, signer string, sign func(context.Context, []byte) ([]byte, error)) (func(context.Context, Route, string) (string, error), error) {
	e, err := VerifyEnrollment(raw, roots, issuer, audience, time.Now())
	if err != nil || !ValidID(signer) || sign == nil {
		return nil, errEnrollment
	}
	key, err := ParsePublicKey(e.PublicKey)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, r Route, build string) (string, error) {
		now := time.Now()
		if _, err := VerifyEnrollment(raw, roots, issuer, audience, now); err != nil {
			return "", err
		}
		if !ValidDigest(build) || !ValidDigest(r.BodySHA256) || r.Method == "" || r.Target == "" || (r.Channel != "managed" && r.Channel != "egress") {
			return "", errors.New("invalid measured process or request binding")
		}
		// Tolerate up to two seconds of device clock lead without weakening
		// server validation. The signed interval stays below 30 seconds.
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return "", err
		}
		c := Claims{
			RegisteredClaims: jwt.RegisteredClaims{Issuer: e.Issuer, Audience: jwt.ClaimStrings{e.Audience}, Subject: e.Principal,
				ID: base64.RawURLEncoding.EncodeToString(nonce[:]), IssuedAt: jwt.NewNumericDate(now.Add(-2 * time.Second)), ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Second))},
			Tenant: e.Tenant, Actor: e.Actor, App: "antigravity", Signer: signer, Build: build, Route: r, Enrollment: raw,
		}
		t := jwt.NewWithClaims(jwt.SigningMethodES256, c)
		t.Header["typ"] = AssertionType
		input, err := t.SigningString()
		if err != nil || len(input)+87 > egresscallout.MaxProcessAssertionBytes {
			return "", errors.New("invalid or oversized process proof")
		}
		data := []byte(input)
		sig, err := sign(ctx, data)
		if err != nil {
			return "", err
		}
		h := sha256.Sum256(data)
		if !ecdsa.VerifyASN1(key, h[:], sig) {
			return "", errors.New("device signature does not match enrollment")
		}
		return signed(input, sig)
	}, nil
}
