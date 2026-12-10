package attestation

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func intPtr(v int) *int    { return &v }
func boolPtr(v bool) *bool { return &v }

func shaHex(ch byte) string {
	return "sha256:" + strings.Repeat(string(ch), 64)
}

func newKeyPair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519.GenerateKey: %v", err)
	}
	return pub, priv
}

type faultResourceStore struct {
	inner   resources.Store
	getErr  error
	listErr error
	putErr  error
}

func (f *faultResourceStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if f.getErr != nil {
		return resources.Record{}, f.getErr
	}
	return f.inner.Get(ctx, tenant, kind, id)
}

func (f *faultResourceStore) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.inner.List(ctx, tenant, kind)
}

func (f *faultResourceStore) Put(ctx context.Context, rec resources.Record, expected uint64) (resources.Record, error) {
	if f.putErr != nil {
		return resources.Record{}, f.putErr
	}
	return f.inner.Put(ctx, rec, expected)
}

func (f *faultResourceStore) Delete(ctx context.Context, tenant, kind, id string, expected uint64) error {
	return f.inner.Delete(ctx, tenant, kind, id, expected)
}

func TestCreateAndGetSignedAttestation(t *testing.T) {
	ctx := context.Background()
	pub, priv := newKeyPair(t)
	now := time.Date(2026, 12, 10, 1, 30, 0, 0, time.UTC)

	resStore := resources.NewMemoryStore()
	pinnedStore := NewStore(resStore, WithClock(func() time.Time { return now }), WithPinnedPublicKey(pub))

	att := WorkspaceAttestation{
		TenantID:      "tenant-a",
		RunID:         "run-123",
		RequestID:     "req-456",
		AccessPointID: "ap-local",
		CanonicalURI:  "git+https://github.com/org/repo?ref=main&mode=ro",
		PrincipalID:   "user-alice",
		ActorID:       "agent-coder",
		Workspace: WorkspaceSnapshot{
			BeforeTreeHash:   shaHex('a'),
			AfterTreeHash:    shaHex('b'),
			DiffDigest:       shaHex('c'),
			SnapshotID:       "snap-2",
			ParentSnapshotID: "snap-1",
			ChangedFiles:     intPtr(3),
			AddedFiles:       intPtr(1),
			ModifiedFiles:    intPtr(2),
			DeletedFiles:     intPtr(0),
		},
		Sandbox: SandboxPosture{
			Runtime:         RuntimeBwrap,
			IsolationLevel:  IsolationKernel,
			NetworkPolicy:   NetworkDenyAll,
			SeccompEnforced: boolPtr(true),
			ReadOnlyBase:    boolPtr(true),
		},
	}

	if err := SignAttestation(&att, "runner-key-1", priv); err != nil {
		t.Fatalf("SignAttestation: %v", err)
	}
	if att.SignatureStatus != "" {
		t.Fatalf("SignAttestation must not self-certify signature_status, got %q", att.SignatureStatus)
	}

	// Verify standalone with pinned key and embedded fallback.
	if ok, err := VerifyRunnerSignature(att, pub); !ok || err != nil {
		t.Fatalf("VerifyRunnerSignature(pinned) = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := VerifyRunnerSignature(att, nil); !ok || err != nil {
		t.Fatalf("VerifyRunnerSignature(embedded) = (%v, %v), want (true, nil)", ok, err)
	}

	created, err := pinnedStore.Create(ctx, att)
	if err != nil {
		t.Fatalf("Create signed attestation: %v", err)
	}
	idPattern := regexp.MustCompile(`^att_[0-9a-f]{24}$`)
	if !idPattern.MatchString(created.ID) {
		t.Fatalf("created.ID = %q, want ^att_[0-9a-f]{24}$", created.ID)
	}
	if created.SignatureStatus != SignatureStatusVerified {
		t.Fatalf("created.SignatureStatus = %q, want %q", created.SignatureStatus, SignatureStatusVerified)
	}
	if created.Revision != 1 {
		t.Fatalf("created.Revision = %d, want 1", created.Revision)
	}
	if !created.CreatedAt.Equal(now) {
		t.Fatalf("created.CreatedAt = %v, want %v", created.CreatedAt, now)
	}
	if !sha256Pattern.MatchString(created.AttestationHash) {
		t.Fatalf("created.AttestationHash = %q, invalid format", created.AttestationHash)
	}

	// Verify backing resources.Store record uses Kind and Put(rec, 0).
	rawRec, err := resStore.Get(ctx, "tenant-a", Kind, created.ID)
	if err != nil || rawRec.Revision != 1 {
		t.Fatalf("resources.Store.Get: rec=%+v err=%v", rawRec, err)
	}

	// Duplicate ID must fail with ErrConflict (Put(rec, 0)).
	if _, err := pinnedStore.Create(ctx, created); !errors.Is(err, ErrConflict) || !errors.Is(err, resources.ErrConflict) {
		t.Fatalf("duplicate Create err = %v, want ErrConflict", err)
	}

	// Get retrieves identical verified attestation.
	got, err := pinnedStore.Get(ctx, "tenant-a", created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != created.ID || got.AttestationHash != created.AttestationHash || got.SignatureStatus != SignatureStatusVerified || got.Revision != 1 {
		t.Fatalf("Get mismatch: got=%+v created=%+v", got, created)
	}
	if ok, err := VerifyRunnerSignature(got, pub); !ok || err != nil {
		t.Fatalf("VerifyRunnerSignature on retrieved record = (%v, %v)", ok, err)
	}

	// KeyResolver flow without embedded RunnerPublicKeyPEM.
	resolverStore := NewStore(
		resources.NewMemoryStore(),
		WithClock(func() time.Time { return now }),
		WithKeyResolver(func(_ context.Context, tenant, keyID string) (ed25519.PublicKey, error) {
			if tenant == "tenant-a" && keyID == "runner-key-1" {
				return pub, nil
			}
			return nil, errors.New("unknown key")
		}),
	)
	attNoPEM := att.Clone()
	attNoPEM.ID = ""
	attNoPEM.RunnerPublicKeyPEM = ""
	resolvedCreated, err := resolverStore.Create(ctx, attNoPEM)
	if err != nil || resolvedCreated.SignatureStatus != SignatureStatusVerified {
		t.Fatalf("Create with KeyResolver and no embedded PEM: created=%+v err=%v", resolvedCreated, err)
	}

	// Store without pinned key verifies embedded PEM fallback, unless WithRequirePinnedKey(true).
	embeddedStore := NewStore(resources.NewMemoryStore())
	attEmbedded := att.Clone()
	attEmbedded.ID = ""
	embCreated, err := embeddedStore.Create(ctx, attEmbedded)
	if err != nil || embCreated.SignatureStatus != SignatureStatusVerified {
		t.Fatalf("Create with embedded PEM fallback: created=%+v err=%v", embCreated, err)
	}

	strictPinnedStore := NewStore(resources.NewMemoryStore(), WithRequirePinnedKey(true))
	if _, err := strictPinnedStore.Create(ctx, attEmbedded); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("Create with WithRequirePinnedKey(true) without pinned key got err=%v, want ErrInvalidSignature", err)
	}
}

func TestUnsignedPostureSubmissionStaysUnverified(t *testing.T) {
	ctx := context.Background()
	pub, _ := newKeyPair(t)
	now := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)

	resStore := resources.NewMemoryStore()
	store := NewStore(resStore, WithClock(func() time.Time { return now }), WithPinnedPublicKey(pub))

	// Unsigned submission with omitted sandbox enums and spoofed SignatureStatus: "verified".
	created, err := store.Create(ctx, WorkspaceAttestation{
		TenantID:        "tenant-a",
		RequestID:       "req-unsigned-1",
		PrincipalID:     "user-alice",
		SignatureStatus: SignatureStatusVerified, // caller cannot self-verify without signature
	})
	if err != nil {
		t.Fatalf("Create unsigned posture: %v", err)
	}
	if created.SignatureStatus != SignatureStatusUnverified {
		t.Fatalf("SignatureStatus = %q, want %q", created.SignatureStatus, SignatureStatusUnverified)
	}
	if created.Sandbox.Runtime != RuntimeUnknown ||
		created.Sandbox.IsolationLevel != IsolationUnknown ||
		created.Sandbox.NetworkPolicy != NetworkUnknown {
		t.Fatalf("Sandbox defaults = %+v, want all %q", created.Sandbox, RuntimeUnknown)
	}
	if ok, err := VerifyRunnerSignature(created, pub); ok || err != nil {
		t.Fatalf("VerifyRunnerSignature on unsigned = (%v, %v), want (false, nil)", ok, err)
	}

	// Submitting SignatureStatus: "invalid" explicitly is rejected fail-closed.
	if _, err := store.Create(ctx, WorkspaceAttestation{
		TenantID:        "tenant-a",
		RunID:           "run-invalid-status",
		SignatureStatus: SignatureStatusInvalid,
	}); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("Create with SignatureStatus=invalid got err=%v, want ErrInvalidSignature", err)
	}
}

func TestOmittedPointerCountsAndBoolsStayNil(t *testing.T) {
	ctx := context.Background()
	resStore := resources.NewMemoryStore()
	store := NewStore(resStore)

	// Explicitly set AddedFiles=0 and SeccompEnforced=false, while leaving ChangedFiles, ModifiedFiles, DeletedFiles, ReadOnlyBase nil.
	addedZero := 0
	seccompFalse := false
	in := WorkspaceAttestation{
		TenantID:    "tenant-a",
		RunID:       "run-nil-counts",
		PrincipalID: "user-alice",
		Workspace: WorkspaceSnapshot{
			AfterTreeHash: shaHex('1'),
			AddedFiles:    &addedZero,
		},
		Sandbox: SandboxPosture{
			Runtime:         RuntimeContainer,
			IsolationLevel:  IsolationContainer,
			NetworkPolicy:   NetworkAllowlist,
			SeccompEnforced: &seccompFalse,
		},
	}

	created, err := store.Create(ctx, in)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Mutate caller pointers to verify deep isolation.
	addedZero = 99
	seccompFalse = true

	got, err := store.Get(ctx, "tenant-a", created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Workspace.ChangedFiles != nil || got.Workspace.ModifiedFiles != nil || got.Workspace.DeletedFiles != nil {
		t.Fatalf("omitted file counts coalesced to non-nil: %+v", got.Workspace)
	}
	if got.Workspace.AddedFiles == nil || *got.Workspace.AddedFiles != 0 {
		t.Fatalf("explicit 0 AddedFiles = %v, want *0", got.Workspace.AddedFiles)
	}
	if got.Sandbox.ReadOnlyBase != nil {
		t.Fatalf("omitted ReadOnlyBase coalesced to non-nil: %v", *got.Sandbox.ReadOnlyBase)
	}
	if got.Sandbox.SeccompEnforced == nil || *got.Sandbox.SeccompEnforced != false {
		t.Fatalf("explicit false SeccompEnforced = %v, want *false", got.Sandbox.SeccompEnforced)
	}

	// Verify raw persisted JSON omits nil fields and retains explicit zero/false.
	rec, err := resStore.Get(ctx, "tenant-a", Kind, created.ID)
	if err != nil {
		t.Fatalf("resStore.Get: %v", err)
	}
	var rawMap map[string]any
	if err := json.Unmarshal(rec.Spec, &rawMap); err != nil {
		t.Fatalf("json.Unmarshal raw spec: %v", err)
	}
	wsMap := rawMap["workspace"].(map[string]any)
	for _, omitted := range []string{"changed_files", "modified_files", "deleted_files"} {
		if _, exists := wsMap[omitted]; exists {
			t.Fatalf("raw JSON unexpectedly contains %q: %s", omitted, string(rec.Spec))
		}
	}
	if v, exists := wsMap["added_files"]; !exists || v != float64(0) {
		t.Fatalf("raw JSON added_files = (%v, %v), want (0, true)", v, exists)
	}
	sbMap := rawMap["sandbox"].(map[string]any)
	if _, exists := sbMap["read_only_base"]; exists {
		t.Fatalf("raw JSON unexpectedly contains read_only_base: %s", string(rec.Spec))
	}
	if v, exists := sbMap["seccomp_enforced"]; !exists || v != false {
		t.Fatalf("raw JSON seccomp_enforced = (%v, %v), want (false, true)", v, exists)
	}

	// Verify List preserves nil vs *0 as well.
	listed, err := store.List(ctx, "tenant-a", Filter{RunID: "run-nil-counts"})
	if err != nil || len(listed) != 1 {
		t.Fatalf("List: len=%d err=%v", len(listed), err)
	}
	if listed[0].Workspace.ChangedFiles != nil || listed[0].Workspace.AddedFiles == nil || *listed[0].Workspace.AddedFiles != 0 {
		t.Fatalf("List did not preserve nil vs *0: %+v", listed[0].Workspace)
	}
}

func TestInvalidSignatureRejectedFailClosed(t *testing.T) {
	ctx := context.Background()
	pubA, privA := newKeyPair(t)
	pubB, privB := newKeyPair(t)

	base := WorkspaceAttestation{
		TenantID:    "tenant-a",
		RunID:       "run-sig-1",
		PrincipalID: "user-alice",
		Workspace:   WorkspaceSnapshot{BeforeTreeHash: shaHex('a'), AfterTreeHash: shaHex('b')},
		Sandbox:     SandboxPosture{Runtime: RuntimeMicrosandbox, IsolationLevel: IsolationMicroVM, NetworkPolicy: NetworkDenyAll},
	}

	signed := base.Clone()
	if err := SignAttestation(&signed, "key-a", privA); err != nil {
		t.Fatalf("SignAttestation: %v", err)
	}

	cases := []struct {
		name      string
		mutate    func(WorkspaceAttestation) WorkspaceAttestation
		pinnedPub ed25519.PublicKey
		resolver  KeyResolver
	}{
		{
			name:      "wrong pinned key",
			mutate:    func(a WorkspaceAttestation) WorkspaceAttestation { return a },
			pinnedPub: pubB,
		},
		{
			name: "tampered workspace hash after signing",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation {
				a.Workspace.AfterTreeHash = shaHex('f')
				return a
			},
			pinnedPub: pubA,
		},
		{
			name: "tampered tenant after signing",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation {
				a.TenantID = "tenant-evil"
				return a
			},
			pinnedPub: pubA,
		},
		{
			name: "tampered sandbox posture after signing",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation {
				a.Sandbox.NetworkPolicy = NetworkUnrestricted
				return a
			},
			pinnedPub: pubA,
		},
		{
			name: "tampered runner_key_id after signing",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation {
				a.RunnerKeyID = "key-b"
				return a
			},
			pinnedPub: pubA,
		},
		{
			name: "malformed base64 signature",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation {
				a.RunnerSignature = "not-valid-base64!!!"
				return a
			},
			pinnedPub: pubA,
		},
		{
			name: "short signature",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation {
				a.RunnerSignature = base64.StdEncoding.EncodeToString([]byte("short"))
				return a
			},
			pinnedPub: pubA,
		},
		{
			name: "signature with trailing newline",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation {
				a.RunnerSignature = a.RunnerSignature + "\n"
				return a
			},
			pinnedPub: pubA,
		},
		{
			name: "embedded PEM missing when unpinned",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation {
				a.RunnerPublicKeyPEM = ""
				return a
			},
		},
		{
			name: "embedded PEM malformed when unpinned",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation {
				a.RunnerPublicKeyPEM = "-----BEGIN PUBLIC KEY-----\nnot-pem\n-----END PUBLIC KEY-----\n"
				return a
			},
		},
		{
			name: "embedded PEM mismatches pinned key even if signed by pinned key",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation {
				pemB, _ := encodeEd25519PublicKeyPEM(pubB)
				// Sign payload with privA, attach pubB's PEM while store pins pubA.
				a.RunnerPublicKeyPEM = string(pemB)
				return a
			},
			pinnedPub: pubA,
		},
		{
			name: "signed by B but claiming A PEM when unpinned",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation {
				other := a.Clone()
				_ = SignAttestation(&other, "key-b", privB)
				a.RunnerSignature = other.RunnerSignature
				return a
			},
		},
		{
			name:   "key resolver returns error",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation { return a },
			resolver: func(context.Context, string, string) (ed25519.PublicKey, error) {
				return nil, errors.New("revoked key")
			},
		},
		{
			name:   "key resolver returns nil key without error",
			mutate: func(a WorkspaceAttestation) WorkspaceAttestation { return a },
			resolver: func(context.Context, string, string) (ed25519.PublicKey, error) {
				return nil, nil
			},
		},
		{
			name:      "non-nil empty pinned public key",
			mutate:    func(a WorkspaceAttestation) WorkspaceAttestation { return a },
			pinnedPub: ed25519.PublicKey{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			candidate := tc.mutate(signed.Clone())
			if tc.resolver == nil {
				ok, err := VerifyRunnerSignature(candidate, tc.pinnedPub)
				if ok || !errors.Is(err, ErrInvalidSignature) {
					t.Fatalf("VerifyRunnerSignature = (%v, %v), want (false, ErrInvalidSignature)", ok, err)
				}
			}

			resStore := resources.NewMemoryStore()
			var opts []Option
			if tc.pinnedPub != nil {
				opts = append(opts, WithPinnedPublicKey(tc.pinnedPub))
			}
			if tc.resolver != nil {
				opts = append(opts, WithKeyResolver(tc.resolver))
			}
			store := NewStore(resStore, opts...)
			if _, err := store.Create(ctx, candidate); !errors.Is(err, ErrInvalidSignature) {
				t.Fatalf("Store.Create err = %v, want ErrInvalidSignature", err)
			}
			// Nothing may be persisted on invalid signature.
			recs, err := resStore.List(ctx, candidate.TenantID, Kind)
			if err != nil {
				t.Fatalf("resStore.List: %v", err)
			}
			if len(recs) != 0 {
				t.Fatalf("expected 0 stored records after rejected signature, got %d", len(recs))
			}
		})
	}
}

func TestValidationBoundsHashesAndEnums(t *testing.T) {
	ctx := context.Background()
	store := NewStore(resources.NewMemoryStore())

	valid := func() WorkspaceAttestation {
		return WorkspaceAttestation{
			TenantID: "tenant-a",
			RunID:    "run-1",
			Workspace: WorkspaceSnapshot{
				BeforeTreeHash: shaHex('0'),
				AfterTreeHash:  shaHex('a'),
				DiffDigest:     shaHex('f'),
			},
			Sandbox: SandboxPosture{
				Runtime:        RuntimeDirect,
				IsolationLevel: IsolationNone,
				NetworkPolicy:  NetworkUnrestricted,
			},
		}
	}

	if _, err := store.Create(ctx, valid()); err != nil {
		t.Fatalf("valid baseline failed: %v", err)
	}

	// Either RunID or RequestID alone is accepted.
	reqOnly := valid()
	reqOnly.RunID = ""
	reqOnly.RequestID = "req-only"
	if _, err := store.Create(ctx, reqOnly); err != nil {
		t.Fatalf("request_id only failed: %v", err)
	}

	tooLong := strings.Repeat("x", MaxFieldBytes+1)
	badCases := []struct {
		name string
		mod  func(*WorkspaceAttestation)
	}{
		{"missing tenant", func(a *WorkspaceAttestation) { a.TenantID = "" }},
		{"missing run_id and request_id", func(a *WorkspaceAttestation) { a.RunID = ""; a.RequestID = "" }},
		{"uppercase sha256", func(a *WorkspaceAttestation) { a.Workspace.BeforeTreeHash = "sha256:" + strings.Repeat("A", 64) }},
		{"missing sha256 prefix", func(a *WorkspaceAttestation) { a.Workspace.AfterTreeHash = strings.Repeat("a", 64) }},
		{"short sha256", func(a *WorkspaceAttestation) { a.Workspace.DiffDigest = "sha256:" + strings.Repeat("a", 63) }},
		{"negative changed_files", func(a *WorkspaceAttestation) { a.Workspace.ChangedFiles = intPtr(-1) }},
		{"negative added_files", func(a *WorkspaceAttestation) { a.Workspace.AddedFiles = intPtr(-1) }},
		{"negative modified_files", func(a *WorkspaceAttestation) { a.Workspace.ModifiedFiles = intPtr(-2) }},
		{"negative deleted_files", func(a *WorkspaceAttestation) { a.Workspace.DeletedFiles = intPtr(-1) }},
		{"invalid runtime", func(a *WorkspaceAttestation) { a.Sandbox.Runtime = "docker" }},
		{"invalid isolation_level", func(a *WorkspaceAttestation) { a.Sandbox.IsolationLevel = "vm" }},
		{"invalid network_policy", func(a *WorkspaceAttestation) { a.Sandbox.NetworkPolicy = "open" }},
		{"id > 256 bytes", func(a *WorkspaceAttestation) { a.ID = tooLong }},
		{"id with slash", func(a *WorkspaceAttestation) { a.ID = "att/1" }},
		{"id with control char", func(a *WorkspaceAttestation) { a.ID = "att\x001" }},
		{"tenant > 256 bytes", func(a *WorkspaceAttestation) { a.TenantID = tooLong }},
		{"run_id > 256 bytes", func(a *WorkspaceAttestation) { a.RunID = tooLong }},
		{"request_id control char", func(a *WorkspaceAttestation) { a.RequestID = "req\n1" }},
		{"canonical_uri > 256 bytes", func(a *WorkspaceAttestation) { a.CanonicalURI = tooLong }},
		{"canonical_uri control char", func(a *WorkspaceAttestation) { a.CanonicalURI = "file:///tmp/\x7fbad" }},
		{"snapshot_id > 256 bytes", func(a *WorkspaceAttestation) { a.Workspace.SnapshotID = tooLong }},
		{"parent_snapshot_id control char", func(a *WorkspaceAttestation) { a.Workspace.ParentSnapshotID = "p\t1" }},
		{"principal_id whitespace", func(a *WorkspaceAttestation) { a.PrincipalID = "   " }},
		{"actor_id > 256 bytes", func(a *WorkspaceAttestation) { a.ActorID = tooLong }},
		{"access_point_id control char", func(a *WorkspaceAttestation) { a.AccessPointID = "ap\r1" }},
		{"runner_key_id > 256 bytes", func(a *WorkspaceAttestation) { a.RunnerKeyID = tooLong }},
		{"invalid signature_status", func(a *WorkspaceAttestation) { a.SignatureStatus = "trusted" }},
		{"invalid attestation_hash", func(a *WorkspaceAttestation) { a.AttestationHash = "md5:1234" }},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			a := valid()
			tc.mod(&a)
			if _, err := store.Create(ctx, a); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Create(%s) err = %v, want ErrInvalid", tc.name, err)
			}
		})
	}
}

func TestCrossTenantIsolationAndVisibilityFilters(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	tick := 0
	store := NewStore(resources.NewMemoryStore(), WithClock(func() time.Time {
		tick++
		return t0.Add(time.Duration(tick) * time.Minute)
	}))

	a1, err := store.Create(ctx, WorkspaceAttestation{
		TenantID:    "tenant-a",
		RunID:       "run-1",
		RequestID:   "req-1",
		PrincipalID: "alice",
		ActorID:     "agent-1",
	})
	if err != nil {
		t.Fatalf("create a1: %v", err)
	}
	a2, err := store.Create(ctx, WorkspaceAttestation{
		TenantID:    "tenant-a",
		RunID:       "run-2",
		RequestID:   "req-2",
		PrincipalID: "bob",
		ActorID:     "agent-alice-delegated",
	})
	if err != nil {
		t.Fatalf("create a2: %v", err)
	}
	a3, err := store.Create(ctx, WorkspaceAttestation{
		TenantID:  "tenant-a",
		RunID:     "run-3",
		RequestID: "req-3",
		// Neither PrincipalID nor ActorID set.
	})
	if err != nil {
		t.Fatalf("create a3: %v", err)
	}
	b1, err := store.Create(ctx, WorkspaceAttestation{
		TenantID:    "tenant-b",
		RunID:       "run-1",
		PrincipalID: "alice",
	})
	if err != nil {
		t.Fatalf("create b1: %v", err)
	}

	// Cross-tenant Get must fail closed with ErrNotFound.
	if _, err := store.Get(ctx, "tenant-b", a1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-tenant Get(tenant-b, a1.ID) = %v, want ErrNotFound", err)
	}
	if _, err := store.Get(ctx, "tenant-a", b1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-tenant Get(tenant-a, b1.ID) = %v, want ErrNotFound", err)
	}

	// Admin List (VisiblePrincipals == nil) sees all 3 tenant-a records newest-first, never tenant-b.
	adminList, err := store.List(ctx, "tenant-a", Filter{})
	if err != nil {
		t.Fatalf("admin List: %v", err)
	}
	if len(adminList) != 3 || adminList[0].ID != a3.ID || adminList[1].ID != a2.ID || adminList[2].ID != a1.ID {
		t.Fatalf("admin List order/count mismatch: %+v", adminList)
	}

	// Limit bounds results deterministically (newest-first).
	limited, err := store.List(ctx, "tenant-a", Filter{Limit: 2})
	if err != nil || len(limited) != 2 || limited[0].ID != a3.ID || limited[1].ID != a2.ID {
		t.Fatalf("limited List = %+v err=%v", limited, err)
	}

	// Non-admin VisiblePrincipals sees own PrincipalID or ActorID, never other owners or unowned records.
	aliceList, err := store.List(ctx, "tenant-a", Filter{VisiblePrincipals: []string{"alice"}})
	if err != nil || len(aliceList) != 1 || aliceList[0].ID != a1.ID {
		t.Fatalf("alice VisiblePrincipals = %+v err=%v", aliceList, err)
	}

	// Actor visibility works for delegated actor.
	delegatedList, err := store.List(ctx, "tenant-a", Filter{VisiblePrincipals: []string{"agent-alice-delegated"}})
	if err != nil || len(delegatedList) != 1 || delegatedList[0].ID != a2.ID {
		t.Fatalf("delegated actor VisiblePrincipals = %+v err=%v", delegatedList, err)
	}

	// Non-admin asking for PrincipalID="bob" cannot bypass VisiblePrincipals=["alice"].
	forgedPrincipalFilter, err := store.List(ctx, "tenant-a", Filter{
		PrincipalID:       "bob",
		VisiblePrincipals: []string{"alice"},
	})
	if err != nil || len(forgedPrincipalFilter) != 0 {
		t.Fatalf("non-admin PrincipalID=bob bypass check got %+v err=%v, want empty", forgedPrincipalFilter, err)
	}

	// Non-nil empty VisiblePrincipals fails closed (never acts like admin!).
	emptyNonAdmin, err := store.List(ctx, "tenant-a", Filter{VisiblePrincipals: []string{}})
	if err != nil || len(emptyNonAdmin) != 0 {
		t.Fatalf("empty non-nil VisiblePrincipals got %+v err=%v, want empty", emptyNonAdmin, err)
	}

	// VisiblePrincipals containing "" must NOT match unattributed record a3.
	emptyEntryList, err := store.List(ctx, "tenant-a", Filter{VisiblePrincipals: []string{""}})
	if err != nil || len(emptyEntryList) != 0 {
		t.Fatalf("VisiblePrincipals=[\"\"] matched %+v err=%v, want empty", emptyEntryList, err)
	}

	// Exact filters for RunID, RequestID, ActorID, PrincipalID.
	byReq, err := store.List(ctx, "tenant-a", Filter{RequestID: "req-2", ActorID: "agent-alice-delegated"})
	if err != nil || len(byReq) != 1 || byReq[0].ID != a2.ID {
		t.Fatalf("List by RequestID+ActorID = %+v err=%v", byReq, err)
	}

	// Invalid filter bounds fail closed.
	if _, err := store.List(ctx, "tenant-a", Filter{Limit: -1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("negative limit err = %v, want ErrInvalid", err)
	}
	if _, err := store.List(ctx, "tenant-a", Filter{Limit: MaxLimit + 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("over-max limit err = %v, want ErrInvalid", err)
	}
	if _, err := store.List(ctx, "", Filter{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty tenant List err = %v, want ErrInvalid", err)
	}
}

func TestDeterministicCanonicalHashing(t *testing.T) {
	_, priv := newKeyPair(t)
	a := WorkspaceAttestation{
		TenantID:      "tenant-a",
		RunID:         "run-1",
		RequestID:     "req-1",
		AccessPointID: "ap-1",
		CanonicalURI:  "https://example.com/repo?a=1&b=<safe>",
		PrincipalID:   "alice",
		ActorID:       "agent-1",
		Workspace: WorkspaceSnapshot{
			BeforeTreeHash:   shaHex('a'),
			AfterTreeHash:    shaHex('b'),
			DiffDigest:       shaHex('c'),
			SnapshotID:       "s2",
			ParentSnapshotID: "s1",
			ChangedFiles:     intPtr(1),
			AddedFiles:       nil,
		},
		Sandbox:     SandboxPosture{}, // omitted enums normalize to "unknown"
		RunnerKeyID: "k1",
	}

	b := a.Clone()
	b.ID = "att_0123456789abcdef01234567"
	b.CreatedAt = time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	b.Revision = 42
	b.SignatureStatus = SignatureStatusVerified
	b.RunnerSignature = "unrelated"
	b.AttestationHash = shaHex('9')
	b.Sandbox = SandboxPosture{
		Runtime:        RuntimeUnknown,
		IsolationLevel: IsolationUnknown,
		NetworkPolicy:  NetworkUnknown,
	}

	p1, err := CanonicalSignPayload(a)
	if err != nil {
		t.Fatalf("CanonicalSignPayload(a): %v", err)
	}
	p2, err := CanonicalSignPayload(b)
	if err != nil {
		t.Fatalf("CanonicalSignPayload(b): %v", err)
	}
	if !bytes.Equal(p1, p2) {
		t.Fatalf("canonical payloads differ:\n  p1=%s\n  p2=%s", p1, p2)
	}
	if bytes.Contains(p1, []byte(`\u003c`)) || bytes.Contains(p1, []byte(`\u0026`)) {
		t.Fatalf("canonical payload should not HTML-escape URI chars: %s", p1)
	}

	h1, err := ComputeAttestationHash(a)
	if err != nil {
		t.Fatalf("ComputeAttestationHash(a): %v", err)
	}
	h2, err := ComputeAttestationHash(b)
	if err != nil {
		t.Fatalf("ComputeAttestationHash(b): %v", err)
	}
	if h1 != h2 {
		t.Fatalf("AttestationHash differed across metadata-only fields: %s vs %s", h1, h2)
	}

	// nil AddedFiles vs explicit 0 AddedFiles MUST hash differently ("unknown is never zero").
	c := a.Clone()
	c.Workspace.AddedFiles = intPtr(0)
	hZero, err := ComputeAttestationHash(c)
	if err != nil {
		t.Fatalf("ComputeAttestationHash(added=0): %v", err)
	}
	if hZero == h1 {
		t.Fatalf("nil AddedFiles and &0 AddedFiles hashed identically: %s", h1)
	}

	// nil SeccompEnforced vs explicit false SeccompEnforced MUST hash differently.
	d := a.Clone()
	d.Sandbox.SeccompEnforced = boolPtr(false)
	hBoolFalse, err := ComputeAttestationHash(d)
	if err != nil {
		t.Fatalf("ComputeAttestationHash(seccomp=false): %v", err)
	}
	if hBoolFalse == h1 {
		t.Fatalf("nil SeccompEnforced and &false SeccompEnforced hashed identically: %s", h1)
	}

	// SignAttestation produces the exact same AttestationHash.
	signed := a.Clone()
	if err := SignAttestation(&signed, "k1", priv); err != nil {
		t.Fatalf("SignAttestation: %v", err)
	}
	if signed.AttestationHash != h1 {
		t.Fatalf("SignAttestation hash = %s, want %s", signed.AttestationHash, h1)
	}
}

func TestStoreErrorsPaginationAndTamperedRecords(t *testing.T) {
	ctx := context.Background()
	mem := resources.NewMemoryStore()
	errBoom := errors.New("backend unavailable")

	// Store errors are never swallowed.
	failingPut := NewStore(&faultResourceStore{inner: mem, putErr: errBoom})
	if _, err := failingPut.Create(ctx, WorkspaceAttestation{TenantID: "t1", RunID: "r1"}); !errors.Is(err, errBoom) {
		t.Fatalf("Create err = %v, want %v", err, errBoom)
	}

	failingGet := NewStore(&faultResourceStore{inner: mem, getErr: errBoom})
	if _, err := failingGet.Get(ctx, "t1", "att_0123456789abcdef01234567"); !errors.Is(err, errBoom) {
		t.Fatalf("Get err = %v, want %v", err, errBoom)
	}

	failingList := NewStore(&faultResourceStore{inner: mem, listErr: errBoom})
	if _, err := failingList.List(ctx, "t1", Filter{}); !errors.Is(err, errBoom) {
		t.Fatalf("List err = %v, want %v", err, errBoom)
	}

	// Cancelled context fails closed.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	store := NewStore(mem)
	if _, err := store.Create(canceledCtx, WorkspaceAttestation{TenantID: "t1", RunID: "r1"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Create err = %v, want context.Canceled", err)
	}
	if _, err := store.Get(canceledCtx, "t1", "att_0123456789abcdef01234567"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Get err = %v, want context.Canceled", err)
	}
	if _, err := store.List(canceledCtx, "t1", Filter{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled List err = %v, want context.Canceled", err)
	}

	// Malformed or invalid-status record injected into backing store fails closed on Get and List.
	tamperMem := resources.NewMemoryStore()
	_, err := tamperMem.Put(ctx, resources.Record{
		TenantID: "t1",
		Kind:     Kind,
		ID:       "att_bad",
		Spec:     json.RawMessage(`{"id":"att_bad","tenant_id":"t1","run_id":"r1","signature_status":"invalid"}`),
	}, 0)
	if err != nil {
		t.Fatalf("inject tampered record: %v", err)
	}
	tamperStore := NewStore(tamperMem)
	if _, err := tamperStore.Get(ctx, "t1", "att_bad"); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("Get tampered invalid-status record err = %v, want ErrInvalidSignature", err)
	}
	if _, err := tamperStore.List(ctx, "t1", Filter{}); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("List tampered invalid-status record err = %v, want ErrInvalidSignature", err)
	}

	// Multi-page pagination (> resources.MaxLimit = 1000) works cleanly and returns newest first.
	bigMem := resources.NewMemoryStore()
	baseTime := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)
	seq := 0
	bigStore := NewStore(bigMem, WithClock(func() time.Time {
		seq++
		return baseTime.Add(time.Duration(seq) * time.Second)
	}))
	const total = 1050
	var newestID string
	for i := 0; i < total; i++ {
		c, err := bigStore.Create(ctx, WorkspaceAttestation{
			TenantID:    "t-big",
			RunID:       fmt.Sprintf("run-%04d", i),
			PrincipalID: "alice",
		})
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		newestID = c.ID
	}
	pageAll, err := bigStore.List(ctx, "t-big", Filter{Limit: MaxLimit})
	if err != nil {
		t.Fatalf("big List: %v", err)
	}
	if len(pageAll) != MaxLimit {
		t.Fatalf("big List len = %d, want %d", len(pageAll), MaxLimit)
	}
	if pageAll[0].ID != newestID {
		t.Fatalf("big List newest ID = %s, want %s", pageAll[0].ID, newestID)
	}
}

func TestParseRunnerPublicKeyPEMRejectsMalformedAndTrailing(t *testing.T) {
	pub, _ := newKeyPair(t)
	validPEM, err := encodeEd25519PublicKeyPEM(pub)
	if err != nil {
		t.Fatalf("encodeEd25519PublicKeyPEM: %v", err)
	}
	parsed, err := ParseRunnerPublicKeyPEM(string(validPEM))
	if err != nil || !parsed.Equal(pub) {
		t.Fatalf("ParseRunnerPublicKeyPEM(valid) = (%v, %v)", parsed, err)
	}

	badPEMs := []string{
		"",
		"not pem",
		string(validPEM) + string(validPEM),
		strings.ReplaceAll(string(validPEM), "PUBLIC KEY", "RSA PUBLIC KEY"),
		"-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n",
	}
	for i, bad := range badPEMs {
		if _, err := ParseRunnerPublicKeyPEM(bad); err == nil {
			t.Fatalf("case %d: expected error for malformed PEM", i)
		}
	}
}

func TestCanonicalPayloadSensitivityAndConcurrentCreate(t *testing.T) {
	base := WorkspaceAttestation{
		TenantID:      "tenant-a",
		RunID:         "run-1",
		RequestID:     "req-1",
		AccessPointID: "ap-1",
		CanonicalURI:  "repo://org/proj",
		PrincipalID:   "alice",
		ActorID:       "agent-1",
		Workspace: WorkspaceSnapshot{
			BeforeTreeHash:   shaHex('a'),
			AfterTreeHash:    shaHex('b'),
			DiffDigest:       shaHex('c'),
			SnapshotID:       "snap-1",
			ParentSnapshotID: "snap-0",
			ChangedFiles:     intPtr(1),
			AddedFiles:       intPtr(1),
			ModifiedFiles:    intPtr(0),
			DeletedFiles:     intPtr(0),
		},
		Sandbox: SandboxPosture{
			Runtime:         RuntimeBwrap,
			IsolationLevel:  IsolationKernel,
			NetworkPolicy:   NetworkDenyAll,
			SeccompEnforced: boolPtr(true),
			ReadOnlyBase:    boolPtr(true),
		},
		RunnerKeyID: "key-1",
	}
	baseHash, err := ComputeAttestationHash(base)
	if err != nil {
		t.Fatalf("ComputeAttestationHash(base): %v", err)
	}

	mutations := []struct {
		name string
		mod  func(*WorkspaceAttestation)
	}{
		{"tenant_id", func(a *WorkspaceAttestation) { a.TenantID = "tenant-b" }},
		{"run_id", func(a *WorkspaceAttestation) { a.RunID = "run-2" }},
		{"request_id", func(a *WorkspaceAttestation) { a.RequestID = "req-2" }},
		{"access_point_id", func(a *WorkspaceAttestation) { a.AccessPointID = "ap-2" }},
		{"canonical_uri", func(a *WorkspaceAttestation) { a.CanonicalURI = "repo://org/other" }},
		{"principal_id", func(a *WorkspaceAttestation) { a.PrincipalID = "bob" }},
		{"actor_id", func(a *WorkspaceAttestation) { a.ActorID = "agent-2" }},
		{"before_tree_hash", func(a *WorkspaceAttestation) { a.Workspace.BeforeTreeHash = shaHex('1') }},
		{"after_tree_hash", func(a *WorkspaceAttestation) { a.Workspace.AfterTreeHash = shaHex('2') }},
		{"diff_digest", func(a *WorkspaceAttestation) { a.Workspace.DiffDigest = shaHex('3') }},
		{"snapshot_id", func(a *WorkspaceAttestation) { a.Workspace.SnapshotID = "snap-2" }},
		{"parent_snapshot_id", func(a *WorkspaceAttestation) { a.Workspace.ParentSnapshotID = "snap-x" }},
		{"changed_files", func(a *WorkspaceAttestation) { a.Workspace.ChangedFiles = intPtr(2) }},
		{"added_files", func(a *WorkspaceAttestation) { a.Workspace.AddedFiles = intPtr(2) }},
		{"modified_files", func(a *WorkspaceAttestation) { a.Workspace.ModifiedFiles = intPtr(1) }},
		{"deleted_files", func(a *WorkspaceAttestation) { a.Workspace.DeletedFiles = intPtr(1) }},
		{"runtime", func(a *WorkspaceAttestation) { a.Sandbox.Runtime = RuntimeContainer }},
		{"isolation_level", func(a *WorkspaceAttestation) { a.Sandbox.IsolationLevel = IsolationContainer }},
		{"network_policy", func(a *WorkspaceAttestation) { a.Sandbox.NetworkPolicy = NetworkAllowlist }},
		{"seccomp_enforced", func(a *WorkspaceAttestation) { a.Sandbox.SeccompEnforced = boolPtr(false) }},
		{"read_only_base", func(a *WorkspaceAttestation) { a.Sandbox.ReadOnlyBase = boolPtr(false) }},
		{"runner_key_id", func(a *WorkspaceAttestation) { a.RunnerKeyID = "key-2" }},
	}

	for _, m := range mutations {
		cp := base.Clone()
		m.mod(&cp)
		h, err := ComputeAttestationHash(cp)
		if err != nil {
			t.Fatalf("ComputeAttestationHash(%s): %v", m.name, err)
		}
		if h == baseHash {
			t.Fatalf("changing %s did not change AttestationHash (%s)", m.name, h)
		}
	}

	// Concurrent Create with identical explicit ID allows exactly one winner via Put(rec, 0).
	ctx := context.Background()
	pub, priv := newKeyPair(t)
	store := NewStore(resources.NewMemoryStore(), WithPinnedPublicKey(pub))
	const workers = 12
	ready := make(chan struct{})
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			<-ready
			att := base.Clone()
			att.ID = "att_race_fixed_id_0001"
			if err := SignAttestation(&att, "key-1", priv); err != nil {
				errs <- err
				return
			}
			_, err := store.Create(ctx, att)
			errs <- err
		}()
	}
	close(ready)
	var winners, conflicts int
	for i := 0; i < workers; i++ {
		err := <-errs
		switch {
		case err == nil:
			winners++
		case errors.Is(err, ErrConflict):
			conflicts++
		default:
			t.Fatalf("unexpected concurrent Create error: %v", err)
		}
	}
	if winners != 1 || conflicts != workers-1 {
		t.Fatalf("concurrent Create winners=%d conflicts=%d, want 1 and %d", winners, conflicts, workers-1)
	}
}

func TestSignAttestationFilterAndNilStoreEdgeCases(t *testing.T) {
	ctx := context.Background()
	_, priv := newKeyPair(t)

	if err := SignAttestation(nil, "k1", priv); !errors.Is(err, ErrInvalid) {
		t.Fatalf("SignAttestation(nil) err = %v, want ErrInvalid", err)
	}

	valid := WorkspaceAttestation{TenantID: "t1", RunID: "r1"}
	before := valid.Clone()
	if err := SignAttestation(&valid, "k1", ed25519.PrivateKey{1, 2, 3}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("SignAttestation(short priv) err = %v, want ErrInvalid", err)
	}
	if valid.RunnerSignature != before.RunnerSignature || valid.RunnerKeyID != before.RunnerKeyID {
		t.Fatalf("SignAttestation mutated att on failure: %+v", valid)
	}

	inconsistent := append(ed25519.PrivateKey(nil), priv...)
	inconsistent[len(inconsistent)-1] ^= 0xff
	if err := SignAttestation(&valid, "k1", inconsistent); !errors.Is(err, ErrInvalid) {
		t.Fatalf("SignAttestation(inconsistent priv) err = %v, want ErrInvalid", err)
	}

	if err := SignAttestation(&valid, strings.Repeat("k", MaxFieldBytes+1), priv); !errors.Is(err, ErrInvalid) {
		t.Fatalf("SignAttestation(oversized keyID) err = %v, want ErrInvalid", err)
	}

	store := NewStore(resources.NewMemoryStore())
	for _, badID := range []string{".", "..", "att 1"} {
		a := valid.Clone()
		a.ID = badID
		if _, err := store.Create(ctx, a); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Create(id=%q) err = %v, want ErrInvalid", badID, err)
		}
		if _, err := store.Get(ctx, "t1", badID); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Get(id=%q) err = %v, want ErrInvalid", badID, err)
		}
	}

	badFilters := []Filter{
		{RunID: strings.Repeat("r", MaxFieldBytes+1)},
		{RequestID: "req\x001"},
		{ActorID: "act\n1"},
		{PrincipalID: " prin"},
		{VisiblePrincipals: []string{"ok", "bad\tprincipal"}},
	}
	for i, f := range badFilters {
		if _, err := store.List(ctx, "t1", f); !errors.Is(err, ErrInvalid) {
			t.Fatalf("List(badFilter[%d]) err = %v, want ErrInvalid", i, err)
		}
	}

	nilStore := NewStore(nil)
	if _, err := nilStore.Create(ctx, valid); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nilStore.Create err = %v, want ErrInvalid", err)
	}
	if _, err := nilStore.Get(ctx, "t1", "att_1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nilStore.Get err = %v, want ErrInvalid", err)
	}
	if _, err := nilStore.List(ctx, "t1", Filter{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nilStore.List err = %v, want ErrInvalid", err)
	}
}
