package receipts_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
)

func buildSignedNDJSONFixture(t *testing.T, tenant string, count int) (string, *receipts.Ed25519Signer, audit.ChainHead) {
	t.Helper()
	signer, err := receipts.NewEphemeralEd25519Signer("k-interrogate-1")
	if err != nil {
		t.Fatalf("NewEphemeralEd25519Signer: %v", err)
	}
	store := audit.NewMemoryStore(50)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	for i := 0; i < count; i++ {
		if err := store.Append(ctx, audit.Event{
			Timestamp:    base.Add(time.Duration(i) * time.Second),
			TenantID:     tenant,
			Action:       "create",
			ResourceKind: "budget",
			ResourceID:   "b" + string(rune('0'+i)),
			StatusCode:   201,
			CanonicalURI: "aiplex://" + tenant + "/budget/b" + string(rune('0'+i)),
		}); err != nil {
			t.Fatalf("Append(%d): %v", i, err)
		}
	}
	page, err := store.List(ctx, tenant, audit.Filter{Limit: 50})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var buf bytes.Buffer
	if _, err := audit.WriteSignedExportNDJSON(ctx, store, tenant, audit.Filter{}, page, &buf, signer); err != nil {
		t.Fatalf("WriteSignedExportNDJSON: %v", err)
	}
	head, err := store.ChainHead(ctx, tenant)
	if err != nil {
		t.Fatalf("ChainHead: %v", err)
	}
	return buf.String(), signer, head
}

func TestReceiptsInterrogateAdversarialTampering(t *testing.T) {
	ndjson, signer, head := buildSignedNDJSONFixture(t, "acme", 3)
	pub, err := receipts.ParseEd25519PublicKeyPEM(signer.PublicKeyPEM())
	if err != nil {
		t.Fatalf("ParseEd25519PublicKeyPEM: %v", err)
	}

	// Baseline succeeds cleanly.
	rep, err := receipts.VerifyNDJSONAuditStream(strings.NewReader(ndjson), pub)
	if err != nil || !rep.SignatureValid || !rep.Valid {
		t.Fatalf("baseline VerifyNDJSONAuditStream = (%+v, %v)", rep, err)
	}

	assertInvalid := func(name, input string, pinned ed25519.PublicKey) {
		t.Helper()
		r, err := receipts.VerifyNDJSONAuditStream(strings.NewReader(input), pinned)
		if err == nil && r.Valid {
			t.Fatalf("%s: expected verification failure, got valid report %+v", name, r)
		}
	}

	// 1. Event payload mutation breaks hash chain.
	mutated := strings.Replace(ndjson, `"b1"`, `"b9"`, 1)
	assertInvalid("payload mutation", mutated, pub)

	// 2. Omitted middle event, duplicate event, or swapped chain_seq fails chain verification.
	lines := strings.Split(strings.TrimSpace(ndjson), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 NDJSON lines (3 events + trailer), got %d", len(lines))
	}
	omittedMiddle := strings.Join([]string{lines[0], lines[2], lines[3]}, "\n") + "\n"
	assertInvalid("omitted middle event", omittedMiddle, pub)

	duplicatedEvent := strings.Join([]string{lines[0], lines[1], lines[1], lines[2], lines[3]}, "\n") + "\n"
	assertInvalid("duplicated event", duplicatedEvent, pub)

	swap1 := strings.Replace(lines[0], `"chain_seq":1`, `"chain_seq":2`, 1)
	swap2 := strings.Replace(lines[1], `"chain_seq":2`, `"chain_seq":1`, 1)
	swappedSeq := strings.Join([]string{swap1, swap2, lines[2], lines[3]}, "\n") + "\n"
	assertInvalid("swapped chain_seq", swappedSeq, pub)

	// 3. Sequence gap fails fail-closed (even if forged line swaps seq 2 -> seq 4).
	gapLine := strings.Replace(lines[1], `"chain_seq":2`, `"chain_seq":4`, 1)
	gapped := strings.Join([]string{lines[0], gapLine, lines[2], lines[3]}, "\n") + "\n"
	assertInvalid("sequence gap", gapped, pub)

	// 4. Cross-tenant checkpoint splice / mismatched TenantID fails closed.
	cp, err := signer.SignCheckpoint(receipts.Checkpoint{
		TenantID:   "acme",
		ChainSeq:   head.ChainSeq,
		HeadHash:   head.HeadHash,
		EventCount: head.EventCount,
	})
	if err != nil {
		t.Fatalf("SignCheckpoint: %v", err)
	}
	if err := receipts.VerifyCheckpoint(cp, pub); err != nil {
		t.Fatalf("baseline VerifyCheckpoint failed: %v", err)
	}
	cpForeign := cp
	cpForeign.TenantID = "evil-tenant"
	if err := receipts.VerifyCheckpoint(cpForeign, pub); err == nil {
		t.Fatal("expected cross-tenant checkpoint splice to fail VerifyCheckpoint")
	}

	// Cross-tenant trailer splice in NDJSON stream also fails closed.
	var tr audit.ExportTrailer
	if err := json.Unmarshal([]byte(lines[3]), &tr); err != nil {
		t.Fatalf("unmarshal trailer: %v", err)
	}
	otherSigner, _ := receipts.NewEphemeralEd25519Signer("k-other")
	foreignTrailer, err := otherSigner.SignExport(context.Background(), audit.ExportTrailer{
		ExportStatus:  tr.ExportStatus,
		Events:        tr.Events,
		TenantID:      "other-tenant",
		FirstSeq:      tr.FirstSeq,
		LastSeq:       tr.LastSeq,
		ChainHeadSeq:  tr.ChainHeadSeq,
		ChainHeadHash: tr.ChainHeadHash,
	})
	if err != nil {
		t.Fatalf("otherSigner.SignExport: %v", err)
	}
	rawForeignTr, _ := json.Marshal(foreignTrailer)
	splicedStream := strings.Join([]string{lines[0], lines[1], lines[2], string(rawForeignTr)}, "\n") + "\n"
	assertInvalid("cross-tenant trailer splice", splicedStream, pub)

	// 5. Forged Ed25519 signature (signed by attacker, checked against pinned key) fails closed.
	wrongPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	assertInvalid("wrong pinned key", ndjson, wrongPub)
	if valid, _, err := receipts.VerifyExportTrailer(tr, wrongPub); valid || err == nil {
		t.Fatalf("expected VerifyExportTrailer with wrong pinned key to fail, got valid=%v err=%v", valid, err)
	}

	// 6. Malformed PEM and corrupted base64 signature fail closed.
	if _, err := receipts.ParseEd25519PublicKeyPEM("-----BEGIN PUBLIC KEY-----\nnot-valid-der\n-----END PUBLIC KEY-----\n"); err == nil {
		t.Fatal("expected malformed PEM to fail ParseEd25519PublicKeyPEM")
	}
	badSigTr := tr
	badSigTr.Signature = "!!!not-base64!!!"
	if _, _, err := receipts.VerifyExportTrailer(badSigTr, pub); err == nil {
		t.Fatal("expected corrupted base64 signature to fail VerifyExportTrailer")
	}

	// 7. Trailing garbage or data after signed ExportTrailer fails closed.
	trailingGarbage := ndjson + `{"id":"extra","tenant_id":"acme"}` + "\n"
	assertInvalid("trailing garbage", trailingGarbage, pub)
}
