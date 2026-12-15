package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/processproof"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestBAICManagedProofRequiresWholeBody(t *testing.T) {
	v, key := processVerifierFixture(t)
	h := &ConnectedHandler{BAICProcess: v, Store: resources.NewMemoryStore()}
	user := apUser("alice")
	for _, tc := range []struct {
		name, method, body, signed string
		length                     int64
		readAll, allow             bool
	}{
		{"unread GET", "GET", "unexpected", "", 10, false, false},
		{"unread POST", "POST", "payload", "", -1, false, false},
		{"partial POST", "POST", "payload", "pay", 7, false, false},
		{"partial chunked", "POST", "payload", "pay", -1, false, false},
		{"truncated", "POST", "pay", "pay", 7, true, false},
		{"complete chunked", "POST", "payload", "payload", -1, true, true},
		{"empty GET", "GET", "", "", 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const path = "/ap/ide/v1beta:fetchLicenses"
			r := httptest.NewRequest(tc.method, path, strings.NewReader(tc.body))
			if tc.body == "" {
				r.Body = http.NoBody
			}
			r.ContentLength = tc.length
			r = r.WithContext(context.WithValue(r.Context(), keyWIFIdentity, user))
			route := processproof.ManagedRoute(tc.method, path, []byte(tc.signed))
			r.Header.Set(egresscallout.ProcessAssertionHeader, signProcessClaims(t, key, newProcessClaims(t, user.PrincipalID, time.Now(), route)))
			r = h.captureManagedProcess(r)
			if tc.readAll {
				if _, err := io.ReadAll(r.Body); err != nil {
					t.Fatal(err)
				}
			} else if len(tc.signed) > 0 {
				if _, err := io.CopyN(io.Discard, r.Body, int64(len(tc.signed))); err != nil {
					t.Fatal(err)
				}
			}
			status := h.admitManagedProcess(r, "tenant")
			if tc.allow && status != nil || !tc.allow && (status == nil || status.Code != processDenialCode) {
				t.Fatalf("admission = %v, want allow=%t", status, tc.allow)
			}
		})
	}
}

func TestBAICManagedCaptureStripsRejectedAssertions(t *testing.T) {
	v, _ := processVerifierFixture(t)
	h := &ConnectedHandler{BAICProcess: v}
	for _, values := range [][]string{{"first", "second"}, {strings.Repeat("x", egresscallout.MaxProcessAssertionBytes+1)}} {
		r := httptest.NewRequest("GET", "/", nil)
		for _, value := range values {
			r.Header.Add(egresscallout.ProcessAssertionHeader, value)
		}
		r = h.captureManagedProcess(r)
		if r.Context().Value(processEvidenceKey{}) != nil || len(r.Header.Values(egresscallout.ProcessAssertionHeader)) != 0 {
			t.Error("invalid assertion survived capture")
		}
	}
}

func deviceTestKey(t *testing.T) (*ecdsa.PrivateKey, string) {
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

func loadDevicePins(t *testing.T, cfg map[string]any) (*BAICProcessVerifier, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pins.json")
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0600); err != nil {
		t.Fatal(err)
	}
	return LoadBAICProcessVerifier(p, "workforce")
}

func TestBAICDevicePinModes(t *testing.T) {
	_, root := deviceTestKey(t)
	basic := map[string]any{"issuer": "enroller", "audience": "test", "antigravity_signer": "vendor", "antigravity_builds": []string{strings.Repeat("a", 64)}}
	for _, bad := range []map[string]any{
		{}, {"enrollment_keys": map[string]string{}}, {"enrollment_keys": map[string]string{"x": "garbage"}},
		{"public_key": root, "enrollment_keys": map[string]string{"x": root}},
		{"public_key": root, "require_fleet_enrollment": true}, {"public_key": root, "revoked_devices": []string{"dev"}},
		{"public_key": root, "replay_store": "redis"}, {"public_key": root, "unknown_flag": true},
	} {
		for k, v := range bad {
			basic[k] = v
		}
		if _, err := loadDevicePins(t, basic); err == nil {
			t.Fatalf("accepted invalid settings %v", bad)
		}
		for k := range bad {
			delete(basic, k)
		}
	}
}

func TestBAICDeviceFleetRotationAndDurableReplay(t *testing.T) {
	ctx := t.Context()
	root, pin := deviceTestKey(t)
	_, next := deviceTestKey(t)
	leaf, public := deviceTestKey(t)
	const tenant, user, actor = "tenant", "alice", "assistant"
	device := fleet.Device{PrincipalID: "machine-identity", EnrollmentID: strings.Repeat("b", 32), Agent: "managed", Binding: "fleet"}
	device.ID = fleet.DeviceID(tenant, device.PrincipalID)
	e := processproof.Enrollment{Issuer: "enroller", Audience: "prod", DeviceID: device.ID, FleetEnrollmentID: device.EnrollmentID, Tenant: tenant, Principal: user, Actor: actor, PublicKey: public}
	build := strings.Repeat("a", 64)
	pins := map[string]string{"old": pin, "new": next}
	cfg := map[string]any{"issuer": e.Issuer, "audience": e.Audience, "enrollment_keys": pins, "require_fleet_enrollment": true,
		"antigravity_signer": "vendor", "antigravity_builds": []string{build}, "replay_store": "nonce"}
	load := func() *BAICProcessVerifier {
		v, err := loadDevicePins(t, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := load()
	if v.CheckStore(resources.NewMemoryStore()) == nil {
		t.Fatal("accepted store with no native claim support")
	}
	db := filepath.Join(t.TempDir(), "replay.db")
	open := func() resources.Store {
		s, err := sqlstore.Open(ctx, sqlstore.DialectSQLite, db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if err := v.CheckStore(s.ModuleResources()); err != nil {
			t.Fatal(err)
		}
		return s.ModuleResources()
	}
	a, b := open(), open()
	route := processproof.ManagedRoute("GET", "/ap/ide/v1beta:fetchLicenses", nil)
	issue := func(en processproof.Enrollment) string {
		cert, err := processproof.Issue(ctx, en, "old", time.Now(), time.Hour, func(_ context.Context, h [32]byte) ([]byte, error) {
			return ecdsa.SignASN1(rand.Reader, root, h[:])
		})
		if err != nil {
			t.Fatal(err)
		}
		sign, err := processproof.DeviceProof(cert, v.roots, e.Issuer, e.Audience, v.signer, func(_ context.Context, b []byte) ([]byte, error) {
			h := sha256.Sum256(b)
			return ecdsa.SignASN1(rand.Reader, leaf, h[:])
		})
		if err != nil {
			t.Fatal(err)
		}
		token, err := sign(ctx, route, build)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	expect := func(verifier *BAICProcessVerifier, store resources.Store, proof string, want int) {
		t.Helper()
		result := verifier.admit(ctx, store, time.Now(), proof, tenant, user, actor, route)
		if (want == 200 && result != nil) || (want != 200 && (result == nil || result.Status != want)) {
			t.Fatalf("wanted %d, got %v", want, result)
		}
	}
	put := func() resources.Record {
		raw, _ := json.Marshal(device)
		rec, err := a.Put(ctx, resources.Record{TenantID: tenant, Kind: fleet.KindDevice, ID: device.ID, Spec: raw}, 0)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	proof := issue(e)
	expect(v, nil, proof, http.StatusServiceUnavailable)
	expect(v, a, proof, 403) // absent Fleet entry
	rec := put()
	missing := e
	missing.FleetEnrollmentID = ""
	expect(v, a, issue(missing), 403)
	expect(v, a, proof, 200)
	expect(load(), b, proof, 403) // second API process, same durable nonce store
	fresh := issue(e)
	cfg["revoked_devices"] = []string{device.ID}
	expect(load(), b, fresh, 403)
	delete(cfg, "revoked_devices")
	delete(pins, "old")
	expect(load(), b, fresh, 403)
	pins["old"] = pin
	expect(load(), b, fresh, 200)
	if err := a.Delete(ctx, tenant, fleet.KindDevice, device.ID, rec.Revision); err != nil {
		t.Fatal(err)
	}
	expect(v, b, issue(e), 403)
	device.EnrollmentID = strings.Repeat("c", 32)
	put()
	expect(v, b, issue(e), 403) // same machine, newly enrolled
	e.FleetEnrollmentID = device.EnrollmentID
	expect(v, b, issue(e), 200)
}

func TestBAICDeviceExampleVerifier(t *testing.T) {
	raw, err := os.ReadFile("../../examples/process-broker/verifier.json")
	if err != nil {
		t.Fatal(err)
	}
	_, pin := deviceTestKey(t)
	policy := strings.NewReplacer(
		"<issuer P-256 public key as base64 DER SPKI>", pin,
		"<verified package signer>", "vendor",
		"<lowercase executable SHA-256>", processproof.Digest([]byte("approved executable")),
	).Replace(string(raw))
	path := filepath.Join(t.TempDir(), "verifier.json")
	if err := os.WriteFile(path, []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	v, err := LoadBAICProcessVerifier(path, "workforce")
	if err != nil || !v.requireFleet || !v.nonceStore || v.roots["regional-7"] == nil || v.issuer != "https://enroll.example.com" || v.audience != "production-baic" {
		t.Fatalf("example verifier differs from the documented pilot: %v", err)
	}
}
