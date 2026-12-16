package main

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
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/processproof"
	"google.golang.org/api/cloudkms/v1"
	"google.golang.org/api/option"
)

func TestWriteNew(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrolled.jwt")
	if err := writeNew(path, "first"); err != nil {
		t.Fatal(err)
	}
	if err := writeNew(path, "replacement"); err == nil {
		t.Fatal("existing credential was replaced")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "first" {
		t.Fatalf("original credential unavailable: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatal("credential is not private")
	}
}

func TestInvalidInputLeavesNoCredential(t *testing.T) {
	dir := t.TempDir()
	input, output := filepath.Join(dir, "input.json"), filepath.Join(dir, "output.jwt")
	for _, body := range []string{`{"issuer":"a","issuer":"b"}`, `{"unsupported":true}`, `{}{}`} {
		if err := os.WriteFile(input, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		args := []string{"-key-version", "invalid", "-kid", "key-1", "-issuer-key", input, "-enrollment", input, "-out", output}
		if err := run(t.Context(), args); err == nil || err.Error() != "invalid enrollment JSON, check field names and duplicates" {
			t.Fatalf("expected strict enrollment rejection, got %v", err)
		}
		if _, err := os.Lstat(output); !os.IsNotExist(err) {
			t.Fatal("unexpected output")
		}
	}
}

func TestIssueFleetEnrollmentViaLoopbackKMS(t *testing.T) {
	template, err := os.ReadFile("../../examples/process-broker/assignment.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	makeKey := func() (*ecdsa.PrivateKey, string) {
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
	issuer, pin := makeKey()
	_, leaf := makeKey()
	assignment := processproof.Enrollment{
		Issuer: "https://enroll.example.com", Audience: "production-baic",
		DeviceID: "dev-0123456789abcdef01234567", FleetEnrollmentID: "0123456789abcdef0123456789abcdef",
		Tenant: "engineering", Principal: "user-42", PublicKey: leaf,
	}
	data := []byte(strings.NewReplacer(
		"<verified AIPlex user principal>", assignment.Principal,
		"<Fleet spec.id>", assignment.DeviceID,
		"<Fleet spec.enrollment_id>", assignment.FleetEnrollmentID,
		"<device P-256 public key as base64 DER SPKI>", leaf,
	).Replace(string(template)))
	for path, content := range map[string][]byte{"assignment.json": data, "issuer.spki": []byte(pin)} {
		if err := os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
	}

	const version = "projects/example-prod/locations/us-central1/keyRings/engineering/cryptoKeys/broker/cryptoKeyVersions/7"
	kms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req cloudkms.AsymmetricSignRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Digest == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		hash, err := base64.StdEncoding.DecodeString(req.Digest.Sha256)
		if err != nil {
			t.Error(err)
			return
		}
		sig, err := ecdsa.SignASN1(rand.Reader, issuer, hash)
		if err != nil {
			t.Error(err)
			return
		}
		_ = json.NewEncoder(w).Encode(cloudkms.AsymmetricSignResponse{
			Name: version, VerifiedDigestCrc32c: true, Signature: base64.StdEncoding.EncodeToString(sig),
			SignatureCrc32c: int64(crc32.Checksum(sig, crc32.MakeTable(crc32.Castagnoli))),
		})
	}))
	defer kms.Close()
	args := []string{"-key-version", version, "-issuer-key", "issuer.spki", "-kid", "regional-7",
		"-enrollment", "assignment.json", "-ttl", "1h", "-out", "device-42.jwt"}
	if err := run(t.Context(), args, option.WithEndpoint(kms.URL+"/"), option.WithoutAuthentication()); err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile("device-42.jwt")
	if err != nil {
		t.Fatal(err)
	}
	roots := map[string]*ecdsa.PublicKey{"regional-7": &issuer.PublicKey}
	got, err := processproof.VerifyEnrollment(string(token), roots, assignment.Issuer, assignment.Audience, time.Now())
	if err != nil || got != assignment {
		t.Fatalf("issued credential did not preserve the approved Fleet assignment: %v", err)
	}
}
