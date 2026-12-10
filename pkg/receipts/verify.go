package receipts

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
)

// VerifyReport summarizes the offline verification of an exported audit NDJSON stream.
type VerifyReport struct {
	Valid          bool                 `json:"valid"`
	TenantID       string               `json:"tenant_id,omitempty"`
	EventCount     int                  `json:"event_count"`
	ChainedCount   int                  `json:"chained_count"`
	LegacyCount    int                  `json:"legacy_count"`
	FirstSeq       uint64               `json:"first_seq,omitempty"`
	LastSeq        uint64               `json:"last_seq,omitempty"`
	ChainHeadSeq   uint64               `json:"chain_head_seq,omitempty"`
	ChainHeadHash  string               `json:"chain_head_hash,omitempty"`
	SignatureValid bool                 `json:"signature_valid"`
	KeyPinned      bool                 `json:"key_pinned"`
	KeyID          string               `json:"key_id,omitempty"`
	BrokenLinks    []BrokenLink         `json:"broken_links,omitempty"`
	Errors         []string             `json:"errors,omitempty"`
	Trailer        *audit.ExportTrailer `json:"trailer,omitempty"`
}

// VerifyCheckpoint verifies cp's Ed25519 signature and optional pinned public key.
// If pinnedPub is non-empty, cp.PublicKeyPEM must parse to the exact same key.
func VerifyCheckpoint(cp Checkpoint, pinnedPub ed25519.PublicKey) error {
	if cp.Algorithm != AlgorithmEd25519 {
		return fmt.Errorf("unsupported checkpoint algorithm %q", cp.Algorithm)
	}
	if cp.Signature == "" {
		return errors.New("checkpoint is missing signature")
	}
	if strings.TrimSpace(cp.TenantID) == "" {
		return errors.New("checkpoint is missing tenant_id")
	}
	if strings.TrimSpace(cp.PublicKeyPEM) == "" {
		return errors.New("checkpoint is missing public_key_pem")
	}
	embeddedPub, err := ParseEd25519PublicKeyPEM(cp.PublicKeyPEM)
	if err != nil {
		return fmt.Errorf("invalid checkpoint public_key_pem: %w", err)
	}
	verifyPub := embeddedPub
	if len(pinnedPub) > 0 {
		if len(pinnedPub) != ed25519.PublicKeySize {
			return fmt.Errorf("invalid pinned Ed25519 public key length %d", len(pinnedPub))
		}
		if !bytes.Equal(pinnedPub, embeddedPub) {
			return errors.New("checkpoint public key does not match pinned key")
		}
		verifyPub = pinnedPub
	}
	sig, err := base64.StdEncoding.DecodeString(cp.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("malformed checkpoint signature")
	}
	payload, err := canonicalCheckpointPayload(cp)
	if err != nil {
		return err
	}
	if !ed25519.Verify(verifyPub, payload, sig) {
		return errors.New("invalid checkpoint signature")
	}
	return nil
}

// VerifyExportTrailer verifies an audit.ExportTrailer's Ed25519 signature.
// When pinnedPub is non-empty, keyPinned is true iff t.PublicKeyPEM parses to pinnedPub.
func VerifyExportTrailer(t audit.ExportTrailer, pinnedPub ed25519.PublicKey) (sigValid bool, keyPinned bool, err error) {
	if len(pinnedPub) > 0 && len(pinnedPub) != ed25519.PublicKeySize {
		return false, false, fmt.Errorf("invalid pinned Ed25519 public key length %d", len(pinnedPub))
	}
	if t.Algorithm != AlgorithmEd25519 {
		return false, false, fmt.Errorf("unsupported export trailer algorithm %q", t.Algorithm)
	}
	if t.Signature == "" {
		return false, false, errors.New("export trailer is missing signature")
	}
	if strings.TrimSpace(t.PublicKeyPEM) == "" {
		return false, false, errors.New("export trailer is missing public_key_pem")
	}
	embeddedPub, err := ParseEd25519PublicKeyPEM(t.PublicKeyPEM)
	if err != nil {
		return false, false, fmt.Errorf("invalid export trailer public_key_pem: %w", err)
	}
	verifyPub := embeddedPub
	if len(pinnedPub) > 0 {
		if !bytes.Equal(pinnedPub, embeddedPub) {
			return false, false, errors.New("export trailer public key does not match pinned key")
		}
		keyPinned = true
		verifyPub = pinnedPub
	}
	sig, err := base64.StdEncoding.DecodeString(t.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false, keyPinned, errors.New("malformed export trailer signature")
	}
	payload, err := canonicalExportTrailerPayload(t)
	if err != nil {
		return false, keyPinned, err
	}
	if !ed25519.Verify(verifyPub, payload, sig) {
		return false, keyPinned, errors.New("invalid export trailer signature")
	}
	return true, keyPinned, nil
}

// VerifyNDJSONAuditStream parses an NDJSON audit export stream (audit events plus
// terminating audit.ExportTrailer), verifies per-event SHA-256 hash chaining,
// contiguous chain sequences, trailer counts/head hash, and Ed25519 trailer signature.
func VerifyNDJSONAuditStream(r io.Reader, pinnedPub ed25519.PublicKey) (VerifyReport, error) {
	if r == nil {
		return VerifyReport{Errors: []string{"nil reader"}}, errors.New("nil reader")
	}

	var report VerifyReport
	var events []audit.Event
	var trailer audit.ExportTrailer
	seenTrailer := false

	br := bufio.NewReaderSize(r, 64*1024)
	lineNum := 0
	for {
		lineBytes, readErr := br.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			report.Errors = append(report.Errors, fmt.Sprintf("read stream line %d: %v", lineNum+1, readErr))
			return report, readErr
		}
		trimmed := bytes.TrimSpace(lineBytes)
		if len(trimmed) > 0 {
			lineNum++
			var probe struct {
				ExportStatus *string `json:"export_status"`
			}
			if err := json.Unmarshal(trimmed, &probe); err != nil {
				msg := fmt.Sprintf("line %d: invalid JSON: %v", lineNum, err)
				report.Errors = append(report.Errors, msg)
				return report, fmt.Errorf("%s", msg)
			}
			if probe.ExportStatus != nil {
				if seenTrailer {
					report.Errors = append(report.Errors, fmt.Sprintf("line %d: duplicate export trailer", lineNum))
				}
				var tr audit.ExportTrailer
				if err := json.Unmarshal(trimmed, &tr); err != nil {
					msg := fmt.Sprintf("line %d: invalid export trailer: %v", lineNum, err)
					report.Errors = append(report.Errors, msg)
					return report, fmt.Errorf("%s", msg)
				}
				seenTrailer = true
				trailer = tr
			} else {
				if seenTrailer {
					report.Errors = append(report.Errors, fmt.Sprintf("line %d: unexpected audit event after export trailer", lineNum))
				}
				var ev audit.Event
				if err := json.Unmarshal(trimmed, &ev); err != nil {
					msg := fmt.Sprintf("line %d: invalid audit event: %v", lineNum, err)
					report.Errors = append(report.Errors, msg)
					return report, fmt.Errorf("%s", msg)
				}
				events = append(events, ev)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}

	report.EventCount = len(events)
	chainRes := verifyEventChain(events)
	report.ChainedCount = chainRes.ChainedCount
	report.LegacyCount = chainRes.LegacyCount
	report.FirstSeq = chainRes.FirstSeq
	report.LastSeq = chainRes.LastSeq
	report.ChainHeadSeq = chainRes.LastSeq
	report.ChainHeadHash = chainRes.HeadHash
	report.BrokenLinks = append(report.BrokenLinks, chainRes.BrokenLinks...)

	if !seenTrailer {
		report.Errors = append(report.Errors, "missing terminating export trailer")
		return report, nil
	}

	trCopy := trailer
	report.Trailer = &trCopy
	report.TenantID = trailer.TenantID
	report.KeyID = trailer.KeyID

	if trailer.ExportStatus != audit.ExportStatusComplete {
		report.Errors = append(report.Errors, fmt.Sprintf("export status is %q, want %q", trailer.ExportStatus, audit.ExportStatusComplete))
	}
	if trailer.Events != len(events) {
		report.Errors = append(report.Errors, fmt.Sprintf("trailer event count %d does not match stream event count %d", trailer.Events, len(events)))
	}
	if trailer.TenantID != "" {
		for _, ev := range events {
			if ev.TenantID != trailer.TenantID {
				report.Errors = append(report.Errors, fmt.Sprintf("event %q belongs to tenant %q, expected %q", ev.ID, ev.TenantID, trailer.TenantID))
			}
		}
	}

	if chainRes.ChainedCount == 0 {
		if trailer.FirstSeq != 0 || trailer.LastSeq != 0 || trailer.ChainHeadSeq != 0 || trailer.ChainHeadHash != "" {
			report.Errors = append(report.Errors, "trailer declares chain metadata but stream contains no chained events")
		}
	} else {
		if trailer.FirstSeq != chainRes.FirstSeq {
			report.Errors = append(report.Errors, fmt.Sprintf("trailer first_seq %d does not match stream minimum chained seq %d", trailer.FirstSeq, chainRes.FirstSeq))
		}
		if trailer.LastSeq != chainRes.LastSeq {
			report.Errors = append(report.Errors, fmt.Sprintf("trailer last_seq %d does not match stream maximum chained seq %d", trailer.LastSeq, chainRes.LastSeq))
		}
		if trailer.ChainHeadSeq != chainRes.LastSeq {
			report.Errors = append(report.Errors, fmt.Sprintf("trailer chain_head_seq %d does not match stream maximum chained seq %d", trailer.ChainHeadSeq, chainRes.LastSeq))
		}
		if trailer.ChainHeadHash != chainRes.HeadHash {
			report.Errors = append(report.Errors, fmt.Sprintf("trailer chain_head_hash %q does not match max chained event entry_hash %q", trailer.ChainHeadHash, chainRes.HeadHash))
		}
	}

	sigValid, keyPinned, sigErr := VerifyExportTrailer(trailer, pinnedPub)
	report.SignatureValid = sigValid
	report.KeyPinned = keyPinned
	if sigErr != nil {
		report.Errors = append(report.Errors, sigErr.Error())
	} else if !sigValid {
		report.Errors = append(report.Errors, "invalid export trailer signature")
	}
	if len(pinnedPub) > 0 && !keyPinned {
		report.Errors = append(report.Errors, "export trailer public key is not pinned")
	}

	report.Valid = len(report.BrokenLinks) == 0 && len(report.Errors) == 0 && report.SignatureValid && (len(pinnedPub) == 0 || report.KeyPinned)
	return report, nil
}
