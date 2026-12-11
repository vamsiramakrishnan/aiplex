package receipts

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
)

func TestCanonicalJSON(t *testing.T) {
	inA := map[string]any{
		"z": 1.0,
		"a": "hello <world> & friends",
		"m": []any{
			map[string]any{"b": 2, "a": 1},
			uint64(math.MaxUint64),
		},
	}
	inB := map[string]any{
		"a": "hello <world> & friends",
		"m": []any{
			map[string]any{"a": 1, "b": 2.0},
			uint64(math.MaxUint64),
		},
		"z": 1,
	}
	gotA, err := CanonicalJSON(inA)
	if err != nil {
		t.Fatalf("CanonicalJSON(inA): %v", err)
	}
	gotB, err := CanonicalJSON(inB)
	if err != nil {
		t.Fatalf("CanonicalJSON(inB): %v", err)
	}
	if !bytes.Equal(gotA, gotB) {
		t.Fatalf("CanonicalJSON mismatch:\nA=%s\nB=%s", gotA, gotB)
	}
	want := `{"a":"hello <world> & friends","m":[{"a":1,"b":2},18446744073709551615],"z":1}`
	if string(gotA) != want {
		t.Fatalf("CanonicalJSON = %s, want %s", gotA, want)
	}
}

func TestEd25519SignerAndPEMRoundTrip(t *testing.T) {
	s, err := NewEphemeralEd25519Signer("key-2026")
	if err != nil {
		t.Fatalf("NewEphemeralEd25519Signer: %v", err)
	}
	if s.KeyID() != "key-2026" {
		t.Fatalf("KeyID = %q, want key-2026", s.KeyID())
	}

	pubPEM := s.PublicKeyPEM()
	parsedPub, err := ParseEd25519PublicKeyPEM(pubPEM)
	if err != nil {
		t.Fatalf("ParseEd25519PublicKeyPEM: %v", err)
	}
	if !bytes.Equal(parsedPub, s.PublicKey()) {
		t.Fatal("parsed public key mismatch")
	}

	// Defensive copy check.
	pubCopy := s.PublicKey()
	pubCopy[0] ^= 0xff
	if bytes.Equal(pubCopy, s.PublicKey()) {
		t.Fatal("PublicKey() did not return a defensive copy")
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	privPEM, err := MarshalPrivateKeyPEM(priv)
	if err != nil {
		t.Fatalf("MarshalPrivateKeyPEM: %v", err)
	}
	parsedPriv, err := ParseEd25519PrivateKeyPEM(privPEM)
	if err != nil {
		t.Fatalf("ParseEd25519PrivateKeyPEM: %v", err)
	}
	s2, err := NewEd25519Signer("imported", parsedPriv)
	if err != nil {
		t.Fatalf("NewEd25519Signer: %v", err)
	}
	if !bytes.Equal(s2.PublicKey(), priv.Public().(ed25519.PublicKey)) {
		t.Fatal("imported signer public key mismatch")
	}

	// Invalid key/PEM inputs fail closed.
	if _, err := NewEd25519Signer("", priv); err == nil {
		t.Fatal("accepted empty keyID")
	}
	if _, err := NewEd25519Signer("k", ed25519.PrivateKey("short")); err == nil {
		t.Fatal("accepted short private key")
	}
	corruptPriv := append(ed25519.PrivateKey(nil), priv...)
	corruptPriv[40] ^= 0x01
	if _, err := NewEd25519Signer("k", corruptPriv); err == nil {
		t.Fatal("accepted private key with mismatched public bytes")
	}
	if _, err := ParseEd25519PublicKeyPEM("not-pem"); err == nil {
		t.Fatal("accepted invalid public PEM")
	}
	if _, err := ParseEd25519PrivateKeyPEM(pubPEM); err == nil {
		t.Fatal("accepted public PEM as private key")
	}
	if _, err := ParseEd25519PublicKeyPEM(privPEM); err == nil {
		t.Fatal("accepted private PEM as public key")
	}
	if _, err := ParseEd25519PublicKeyPEM(pubPEM + "trailing garbage"); err == nil {
		t.Fatal("accepted PEM with trailing data")
	}
}

func TestCheckpointSignAndVerify(t *testing.T) {
	signer, err := NewEphemeralEd25519Signer("cp-key")
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewEphemeralEd25519Signer("other-key")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 5, 12, 0, 0, 123, time.UTC)
	cp, err := signer.SignCheckpoint(Checkpoint{
		TenantID:    "acme",
		ChainSeq:    42,
		HeadHash:    "sha256:" + strings.Repeat("a", 64),
		EventCount:  42,
		GeneratedAt: now,
	})
	if err != nil {
		t.Fatalf("SignCheckpoint: %v", err)
	}
	if cp.Algorithm != AlgorithmEd25519 || cp.KeyID != "cp-key" {
		t.Fatalf("unexpected checkpoint metadata: %+v", cp)
	}
	if err := VerifyCheckpoint(cp, signer.PublicKey()); err != nil {
		t.Fatalf("VerifyCheckpoint(pinned): %v", err)
	}
	if err := VerifyCheckpoint(cp, nil); err != nil {
		t.Fatalf("VerifyCheckpoint(unpinned): %v", err)
	}
	if err := VerifyCheckpoint(cp, other.PublicKey()); err == nil {
		t.Fatal("VerifyCheckpoint accepted wrong pinned key")
	}

	tamperedHash := cp
	tamperedHash.HeadHash = "sha256:" + strings.Repeat("b", 64)
	if err := VerifyCheckpoint(tamperedHash, signer.PublicKey()); err == nil {
		t.Fatal("VerifyCheckpoint accepted tampered head_hash")
	}

	tamperedSeq := cp
	tamperedSeq.ChainSeq = 43
	if err := VerifyCheckpoint(tamperedSeq, signer.PublicKey()); err == nil {
		t.Fatal("VerifyCheckpoint accepted tampered chain_seq")
	}

	tamperedAlg := cp
	tamperedAlg.Algorithm = "none"
	if err := VerifyCheckpoint(tamperedAlg, signer.PublicKey()); err == nil {
		t.Fatal("VerifyCheckpoint accepted algorithm=none")
	}
}

func TestVerifyExportTrailerPinnedAndUnpinned(t *testing.T) {
	signer, err := NewEphemeralEd25519Signer("exp-k1")
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewEphemeralEd25519Signer("exp-k2")
	if err != nil {
		t.Fatal(err)
	}

	tr, err := signer.SignExport(context.Background(), audit.ExportTrailer{
		ExportStatus:  audit.ExportStatusComplete,
		Events:        3,
		TenantID:      "acme",
		FirstSeq:      1,
		LastSeq:       3,
		ChainHeadSeq:  3,
		ChainHeadHash: "sha256:" + strings.Repeat("c", 64),
	})
	if err != nil {
		t.Fatalf("SignExport: %v", err)
	}

	sigValid, keyPinned, err := VerifyExportTrailer(tr, signer.PublicKey())
	if err != nil || !sigValid || !keyPinned {
		t.Fatalf("VerifyExportTrailer(pinned) = (%v, %v, %v), want (true, true, nil)", sigValid, keyPinned, err)
	}

	sigValid, keyPinned, err = VerifyExportTrailer(tr, nil)
	if err != nil || !sigValid || keyPinned {
		t.Fatalf("VerifyExportTrailer(unpinned) = (%v, %v, %v), want (true, false, nil)", sigValid, keyPinned, err)
	}

	sigValid, keyPinned, err = VerifyExportTrailer(tr, other.PublicKey())
	if err == nil || sigValid || keyPinned {
		t.Fatalf("VerifyExportTrailer(wrong pin) = (%v, %v, %v), want (false, false, err)", sigValid, keyPinned, err)
	}

	badSig := tr
	badSig.Signature = strings.Repeat("A", 86) + "=="
	sigValid, keyPinned, err = VerifyExportTrailer(badSig, signer.PublicKey())
	if err == nil || sigValid || !keyPinned {
		t.Fatalf("VerifyExportTrailer(bad sig with pinned key) = (%v, %v, %v), want (false, true, err)", sigValid, keyPinned, err)
	}
}

func buildSignedNDJSONExport(t *testing.T, count int, signer *Ed25519Signer, sameTimestamp bool) ([]byte, []audit.Event) {
	t.Helper()
	ctx := context.Background()
	store := audit.NewMemoryStore(100)
	base := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	for i := 0; i < count; i++ {
		ts := base.Add(time.Duration(i) * time.Minute)
		if sameTimestamp {
			ts = base
		}
		ev := audit.Event{
			Timestamp:    ts,
			TenantID:     "acme",
			PrincipalID:  "alice",
			Method:       http.MethodPut,
			Path:         "/api/v1/budgets/b1",
			Action:       "upsert",
			ResourceKind: "budget",
			ResourceID:   "b1",
			StatusCode:   200,
			DurationMS:   int64(10 + i),
			Summary:      "budget update",
			CanonicalURI: "aiplex://acme/budget/b1",
		}
		if err := store.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}

	firstPage, err := store.List(ctx, "acme", audit.Filter{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := audit.WriteSignedExportNDJSON(ctx, store, "acme", audit.Filter{}, firstPage, &buf, signer); err != nil {
		t.Fatal(err)
	}

	// Also fetch all stored events in order for test inspection.
	allPage, err := store.List(ctx, "acme", audit.Filter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), allPage.Events
}

func TestVerifyNDJSONAuditStreamValidAndTamperDetection(t *testing.T) {
	signer, err := NewEphemeralEd25519Signer("k1")
	if err != nil {
		t.Fatal(err)
	}
	attacker, err := NewEphemeralEd25519Signer("evil")
	if err != nil {
		t.Fatal(err)
	}

	raw, _ := buildSignedNDJSONExport(t, 5, signer, false)

	report, err := VerifyNDJSONAuditStream(bytes.NewReader(raw), signer.PublicKey())
	if err != nil {
		t.Fatalf("VerifyNDJSONAuditStream error: %v", err)
	}
	if !report.Valid || !report.SignatureValid || !report.KeyPinned || report.EventCount != 5 || report.ChainedCount != 5 || report.FirstSeq != 1 || report.LastSeq != 5 {
		t.Fatalf("unexpected valid report: %+v", report)
	}

	// Same-timestamp events can export in ID order rather than strict seq order,
	// and VerifyNDJSONAuditStream still verifies the chain after sorting by ChainSeq.
	sameTSRaw, _ := buildSignedNDJSONExport(t, 6, signer, true)
	sameTSReport, err := VerifyNDJSONAuditStream(bytes.NewReader(sameTSRaw), signer.PublicKey())
	if err != nil || !sameTSReport.Valid {
		t.Fatalf("same-timestamp valid stream failed: report=%+v err=%v", sameTSReport, err)
	}

	// Empty tenant signed export verifies cleanly.
	emptyStore := audit.NewMemoryStore(10)
	emptyPage, err := emptyStore.List(context.Background(), "empty-tenant", audit.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var emptyBuf bytes.Buffer
	if _, err := audit.WriteSignedExportNDJSON(context.Background(), emptyStore, "empty-tenant", audit.Filter{}, emptyPage, &emptyBuf, signer); err != nil {
		t.Fatal(err)
	}
	emptyReport, err := VerifyNDJSONAuditStream(bytes.NewReader(emptyBuf.Bytes()), signer.PublicKey())
	if err != nil || !emptyReport.Valid || emptyReport.EventCount != 0 {
		t.Fatalf("empty export verification failed: report=%+v err=%v", emptyReport, err)
	}

	// Wrapped MemoryStore (cap=3, 5 appends) preserves contiguity for seqs 3..5.
	wrappedStore := audit.NewMemoryStore(3)
	for i := 0; i < 5; i++ {
		if err := wrappedStore.Append(context.Background(), audit.Event{
			TenantID:     "acme",
			PrincipalID:  "alice",
			Method:       http.MethodPost,
			Path:         "/api/v1/budgets",
			Action:       "create",
			ResourceKind: "budget",
			StatusCode:   201,
		}); err != nil {
			t.Fatal(err)
		}
	}
	wrappedFirst, _ := wrappedStore.List(context.Background(), "acme", audit.Filter{})
	var wrappedBuf bytes.Buffer
	if _, err := audit.WriteSignedExportNDJSON(context.Background(), wrappedStore, "acme", audit.Filter{}, wrappedFirst, &wrappedBuf, signer); err != nil {
		t.Fatal(err)
	}
	wrappedReport, err := VerifyNDJSONAuditStream(bytes.NewReader(wrappedBuf.Bytes()), signer.PublicKey())
	if err != nil || !wrappedReport.Valid || wrappedReport.FirstSeq != 3 || wrappedReport.LastSeq != 5 {
		t.Fatalf("wrapped export verification failed: report=%+v err=%v", wrappedReport, err)
	}

	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	// Note: lines[0..4] are newest-first: seq 5, 4, 3, 2, 1; lines[5] is trailer.

	t.Run("modified_event_field", func(t *testing.T) {
		mod := append([]string(nil), lines...)
		var ev audit.Event
		_ = json.Unmarshal([]byte(mod[2]), &ev) // seq 3
		ev.Summary = "tampered summary"
		b, _ := json.Marshal(ev)
		mod[2] = string(b)

		rep, err := VerifyNDJSONAuditStream(strings.NewReader(strings.Join(mod, "\n")+"\n"), signer.PublicKey())
		if err != nil || rep.Valid || len(rep.BrokenLinks) == 0 {
			t.Fatalf("expected invalid report with BrokenLinks for modified event, got report=%+v err=%v", rep, err)
		}
	})

	t.Run("deleted_middle_entry", func(t *testing.T) {
		del := append([]string(nil), lines[:2]...)
		del = append(del, lines[3:]...) // drop seq 3
		rep, err := VerifyNDJSONAuditStream(strings.NewReader(strings.Join(del, "\n")+"\n"), signer.PublicKey())
		if err != nil || rep.Valid || len(rep.BrokenLinks) == 0 || len(rep.Errors) == 0 {
			t.Fatalf("expected invalid report for deleted middle entry, got report=%+v err=%v", rep, err)
		}
	})

	t.Run("swapped_entry_order", func(t *testing.T) {
		swapped := append([]string(nil), lines...)
		var evHigh, evLow audit.Event
		_ = json.Unmarshal([]byte(swapped[1]), &evHigh) // seq 4
		_ = json.Unmarshal([]byte(swapped[2]), &evLow)  // seq 3
		evHigh.ChainSeq, evLow.ChainSeq = evLow.ChainSeq, evHigh.ChainSeq
		b1, _ := json.Marshal(evHigh)
		b2, _ := json.Marshal(evLow)
		swapped[1] = string(b1)
		swapped[2] = string(b2)

		rep, err := VerifyNDJSONAuditStream(strings.NewReader(strings.Join(swapped, "\n")+"\n"), signer.PublicKey())
		if err != nil || rep.Valid || len(rep.BrokenLinks) == 0 {
			t.Fatalf("expected invalid report with BrokenLinks for swapped entry order, got report=%+v err=%v", rep, err)
		}
	})

	t.Run("tampered_trailer", func(t *testing.T) {
		tampered := append([]string(nil), lines...)
		var tr audit.ExportTrailer
		_ = json.Unmarshal([]byte(tampered[len(tampered)-1]), &tr)
		tr.Events = 99
		b, _ := json.Marshal(tr)
		tampered[len(tampered)-1] = string(b)

		rep, err := VerifyNDJSONAuditStream(strings.NewReader(strings.Join(tampered, "\n")+"\n"), signer.PublicKey())
		if err != nil || rep.Valid || rep.SignatureValid || len(rep.Errors) == 0 {
			t.Fatalf("expected invalid signature/count on tampered trailer, got report=%+v err=%v", rep, err)
		}
	})

	t.Run("forged_signature_wrong_key", func(t *testing.T) {
		forged := append([]string(nil), lines...)
		var tr audit.ExportTrailer
		_ = json.Unmarshal([]byte(forged[len(forged)-1]), &tr)
		reSigned, err := attacker.SignExport(context.Background(), tr)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(reSigned)
		forged[len(forged)-1] = string(b)

		rep, err := VerifyNDJSONAuditStream(strings.NewReader(strings.Join(forged, "\n")+"\n"), signer.PublicKey())
		if err != nil || rep.Valid || rep.KeyPinned || rep.SignatureValid || len(rep.Errors) == 0 {
			t.Fatalf("expected pin rejection for forged key, got report=%+v err=%v", rep, err)
		}
	})

	t.Run("missing_trailer", func(t *testing.T) {
		noTrailer := strings.Join(lines[:len(lines)-1], "\n") + "\n"
		rep, err := VerifyNDJSONAuditStream(strings.NewReader(noTrailer), signer.PublicKey())
		if err != nil || rep.Valid || len(rep.Errors) == 0 {
			t.Fatalf("expected invalid report for missing trailer, got report=%+v err=%v", rep, err)
		}
	})

	t.Run("deleted_first_entry", func(t *testing.T) {
		// lines[4] is seq=1; drop it while leaving trailer claiming first_seq=1.
		delFirst := append([]string(nil), lines[:4]...)
		delFirst = append(delFirst, lines[5])
		rep, err := VerifyNDJSONAuditStream(strings.NewReader(strings.Join(delFirst, "\n")+"\n"), signer.PublicKey())
		if err != nil || rep.Valid || len(rep.Errors) == 0 {
			t.Fatalf("expected invalid report for deleted first entry, got report=%+v err=%v", rep, err)
		}
	})

	t.Run("duplicate_chain_seq", func(t *testing.T) {
		dup := append([]string(nil), lines...)
		dup[2] = dup[1] // duplicate seq 4
		rep, err := VerifyNDJSONAuditStream(strings.NewReader(strings.Join(dup, "\n")+"\n"), signer.PublicKey())
		if err != nil || rep.Valid || len(rep.BrokenLinks) == 0 {
			t.Fatalf("expected BrokenLinks for duplicate chain_seq, got report=%+v err=%v", rep, err)
		}
	})

	t.Run("corrupt_genesis_prev_hash", func(t *testing.T) {
		badGen := append([]string(nil), lines...)
		var ev1 audit.Event
		_ = json.Unmarshal([]byte(badGen[4]), &ev1)
		ev1.PrevHash = "sha256:" + strings.Repeat("f", 64)
		b, _ := json.Marshal(ev1)
		badGen[4] = string(b)
		rep, err := VerifyNDJSONAuditStream(strings.NewReader(strings.Join(badGen, "\n")+"\n"), signer.PublicKey())
		if err != nil || rep.Valid || len(rep.BrokenLinks) == 0 {
			t.Fatalf("expected BrokenLinks for non-genesis prev_hash at seq=1, got report=%+v err=%v", rep, err)
		}
	})

	t.Run("mixed_legacy_and_chained", func(t *testing.T) {
		ctx := context.Background()
		store := audit.NewMemoryStore(20)
		_ = store.Append(ctx, audit.Event{ID: "c1", TenantID: "acme", PrincipalID: "alice", Method: http.MethodPut, Path: "/api/v1/budgets/b1", Action: "upsert", ResourceKind: "budget", StatusCode: 200})
		_ = store.Append(ctx, audit.Event{ID: "c2", TenantID: "acme", PrincipalID: "alice", Method: http.MethodPut, Path: "/api/v1/budgets/b2", Action: "upsert", ResourceKind: "budget", StatusCode: 200})
		p, _ := store.List(ctx, "acme", audit.Filter{})
		// Append a legacy seq=0 row onto the page before exporting.
		p.Events = append(p.Events, audit.Event{ID: "legacy-0", TenantID: "acme", Timestamp: time.Unix(100, 0).UTC(), PrincipalID: "alice", Method: http.MethodPut, Path: "/api/v1/budgets/b0", Action: "upsert", ResourceKind: "budget", StatusCode: 200})
		var buf bytes.Buffer
		if _, err := audit.WriteSignedExportNDJSON(ctx, nil, "acme", audit.Filter{}, p, &buf, signer); err != nil {
			t.Fatal(err)
		}
		rep, err := VerifyNDJSONAuditStream(bytes.NewReader(buf.Bytes()), signer.PublicKey())
		if err != nil || !rep.Valid || rep.LegacyCount != 1 || rep.ChainedCount != 2 || rep.EventCount != 3 {
			t.Fatalf("mixed legacy+chained verify failed: report=%+v err=%v", rep, err)
		}
	})

	t.Run("sign_chain_head", func(t *testing.T) {
		cp, err := signer.SignChainHead(audit.ChainHead{
			TenantID:   "acme",
			ChainSeq:   5,
			HeadHash:   report.ChainHeadHash,
			EventCount: 5,
		})
		if err != nil {
			t.Fatalf("SignChainHead: %v", err)
		}
		if err := VerifyCheckpoint(cp, signer.PublicKey()); err != nil {
			t.Fatalf("VerifyCheckpoint(SignChainHead): %v", err)
		}
	})
}

func TestTopUpDecisionReceiptSignAndVerify(t *testing.T) {
	signer, err := NewEphemeralEd25519Signer("topup-k1")
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewEphemeralEd25519Signer("topup-k2")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 11, 9, 30, 0, 123456789, time.UTC)
	windowEnd := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	rec, err := signer.SignTopUpDecision(TopUpDecisionReceipt{
		RequestID:         "tur_0123456789abcdef01234567",
		TenantID:          "acme",
		BudgetID:          "team-eng",
		PrincipalID:       "user:alice",
		Decision:          "approved",
		ApprovedAmount:    "50.00",
		Currency:          "USD",
		Unit:              "cost",
		WindowEnd:         windowEnd,
		AdjustmentID:      "budget:team-eng/deadbeef",
		AdjustmentEntryID: "tu-entry-1",
		DecidedBy:         "user:bob",
		DecidedAt:         now,
	})
	if err != nil {
		t.Fatalf("SignTopUpDecision: %v", err)
	}
	if rec.Type != TopUpDecisionReceiptDomain || rec.KeyID != "topup-k1" || len(rec.PayloadSHA256) != 64 || rec.Signature == "" {
		t.Fatalf("unexpected receipt metadata: %+v", rec)
	}
	if err := VerifyTopUpDecision(rec, signer.PublicKey()); err != nil {
		t.Fatalf("VerifyTopUpDecision valid failed: %v", err)
	}

	// JSON roundtrip preserves verification.
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var roundTripped TopUpDecisionReceipt
	if err := json.Unmarshal(raw, &roundTripped); err != nil {
		t.Fatal(err)
	}
	if err := VerifyTopUpDecision(roundTripped, signer.PublicKey()); err != nil {
		t.Fatalf("VerifyTopUpDecision after JSON roundtrip failed: %v", err)
	}

	// Nil/wrong-length public key fails closed.
	if err := VerifyTopUpDecision(rec, nil); err == nil {
		t.Fatal("VerifyTopUpDecision accepted nil key")
	}
	if err := VerifyTopUpDecision(rec, ed25519.PublicKey([]byte{1, 2, 3})); err == nil {
		t.Fatal("VerifyTopUpDecision accepted short key")
	}
	if err := VerifyTopUpDecision(rec, other.PublicKey()); err == nil {
		t.Fatal("VerifyTopUpDecision accepted wrong public key")
	}

	// Wrong-domain rejection (both on Verify and Sign).
	wrongDomain := rec
	wrongDomain.Type = "aiplex.audit.checkpoint.v1"
	if err := VerifyTopUpDecision(wrongDomain, signer.PublicKey()); err == nil {
		t.Fatal("VerifyTopUpDecision accepted wrong domain type")
	}
	if _, err := signer.SignTopUpDecision(TopUpDecisionReceipt{
		Type:        "aiplex.other.domain.v1",
		RequestID:   "tur_0123456789abcdef01234567",
		TenantID:    "acme",
		BudgetID:    "team-eng",
		PrincipalID: "user:alice",
		Decision:    "approved",
		Unit:        "cost",
		DecidedBy:   "user:bob",
		DecidedAt:   now,
	}); err == nil {
		t.Fatal("SignTopUpDecision accepted wrong domain type")
	}

	// Tamper detection on payload fields, digest, key_id, and signature.
	tamperedAmount := rec
	tamperedAmount.ApprovedAmount = "5000.00"
	if err := VerifyTopUpDecision(tamperedAmount, signer.PublicKey()); err == nil {
		t.Fatal("VerifyTopUpDecision accepted tampered approved_amount")
	}

	tamperedDigest := rec
	tamperedDigest.PayloadSHA256 = strings.Repeat("0", 64)
	if err := VerifyTopUpDecision(tamperedDigest, signer.PublicKey()); err == nil {
		t.Fatal("VerifyTopUpDecision accepted tampered payload_sha256")
	}

	tamperedKeyID := rec
	tamperedKeyID.KeyID = "other-key"
	if err := VerifyTopUpDecision(tamperedKeyID, signer.PublicKey()); err == nil {
		t.Fatal("VerifyTopUpDecision accepted tampered key_id")
	}

	tamperedSig := rec
	tamperedSig.Signature = strings.Repeat("A", 86) + "=="
	if err := VerifyTopUpDecision(tamperedSig, signer.PublicKey()); err == nil {
		t.Fatal("VerifyTopUpDecision accepted tampered signature")
	}
}
