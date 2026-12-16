package gcp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/processproof"
	"google.golang.org/api/cloudkms/v1"
	"google.golang.org/api/option"
)

const version = "projects/demo-cloud/locations/us-central1/keyRings/identity/cryptoKeys/broker/cryptoKeyVersions/7"

func testKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return key, base64.StdEncoding.EncodeToString(der)
}

func TestIssueWithCloudKMS(t *testing.T) {
	key, pin := testKey(t)
	_, leaf := testKey(t)
	device := processproof.Enrollment{
		Issuer: "https://enroll.example", Audience: "production", DeviceID: "host-42",
		Tenant: "tenant-1", Principal: "user-42", PublicKey: leaf,
	}
	for _, stage := range []string{"valid", "wrong-key", "wrong-version", "digest-not-verified", "bad-signature-crc", "null", "forbidden"} {
		t.Run(stage, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req cloudkms.AsymmetricSignRequest
				if r.Method != "POST" || r.URL.Path != "/v1/"+version+":asymmetricSign" ||
					json.NewDecoder(r.Body).Decode(&req) != nil || req.Digest == nil || req.Data != "" {
					t.Error("expected a version-pinned digest-only signing request")
					w.WriteHeader(400)
					return
				}
				hash, err := base64.StdEncoding.DecodeString(req.Digest.Sha256)
				if err != nil || len(hash) != 32 || req.DigestCrc32c != int64(crc32.Checksum(hash, crc32.MakeTable(crc32.Castagnoli))) {
					t.Error("missing SHA-256 digest or bad Castagnoli checksum")
				}
				sig, err := ecdsa.SignASN1(rand.Reader, key, hash)
				if err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				resp := cloudkms.AsymmetricSignResponse{
					Name: version, VerifiedDigestCrc32c: true,
					Signature: base64.StdEncoding.EncodeToString(sig), SignatureCrc32c: checksum(sig),
				}
				switch stage {
				case "wrong-version":
					resp.Name = version + "0"
				case "digest-not-verified":
					resp.VerifiedDigestCrc32c = false
				case "bad-signature-crc":
					resp.SignatureCrc32c++
				case "null":
					_ = json.NewEncoder(w).Encode(nil)
					return
				case "forbidden":
					http.Error(w, "sensitive-error-detail", http.StatusForbidden)
					return
				}
				if err := json.NewEncoder(w).Encode(resp); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			issuer := Issuer{KeyVersion: version, KeyID: "key-7", PublicKey: pin}
			if stage == "wrong-key" {
				_, issuer.PublicKey = testKey(t)
			}
			now := time.Now().UTC().Truncate(time.Second)
			token, err := issuer.Issue(t.Context(), device, now, time.Hour,
				option.WithoutAuthentication(), option.WithEndpoint(server.URL+"/"))
			if stage != "valid" {
				if token != "" || err == nil || strings.Contains(err.Error(), "sensitive-error-detail") {
					t.Fatalf("expected a safe failure, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			roots := map[string]*ecdsa.PublicKey{"key-7": &key.PublicKey}
			got, err := processproof.VerifyEnrollment(token, roots, device.Issuer, device.Audience, now)
			if err != nil || got.DeviceID != device.DeviceID || got.PublicKey != leaf || got.Principal != device.Principal {
				t.Fatalf("unexpected verified enrollment: %v", err)
			}
		})
	}
}

func TestRejectInvalidVersion(t *testing.T) {
	for _, input := range []string{"", "latest", version + "/other", version + "?alt=media", version + "#7",
		strings.TrimSuffix(version, "7") + "0", strings.Replace(version, "/identity/", "/../", 1),
		strings.Replace(version, "/identity/", "/a%2Fb/", 1)} {
		if keyVersion.MatchString(input) {
			t.Errorf("invalid resource accepted: %q", input)
		}
	}
}
