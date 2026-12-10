// Package receipts provides canonical JSON encoding, Ed25519 checkpoint and
// audit-export signing, and offline hash-chain verification for AIPlex audit streams.
package receipts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
)

// CanonicalJSON serializes v into deterministic compact JSON with
// lexicographically sorted map keys at every depth, normalized numeric values,
// and unescaped HTML characters.
func CanonicalJSON(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var generic any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&generic); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := writeCanonicalJSON(&buf, generic); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeCanonicalJSON(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if x {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		return writeCanonicalNumber(buf, x)
	case string:
		return writeCanonicalString(buf, x)
	case []any:
		return writeCanonicalSlice(buf, x)
	case map[string]any:
		return writeCanonicalObject(buf, x)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		buf.Write(b)
	}
	return nil
}

func writeCanonicalNumber(buf *bytes.Buffer, x json.Number) error {
	s := x.String()
	if !strings.ContainsAny(s, ".eE") {
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			buf.WriteString(strconv.FormatInt(i, 10))
			return nil
		}
		if u, err := strconv.ParseUint(s, 10, 64); err == nil {
			buf.WriteString(strconv.FormatUint(u, 10))
			return nil
		}
	}
	f, err := x.Float64()
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		buf.WriteString(s)
		return nil
	}
	if f == 0 {
		buf.WriteByte('0')
		return nil
	}
	if f >= math.MinInt64 && f <= math.MaxInt64 && math.Trunc(f) == f {
		buf.WriteString(strconv.FormatInt(int64(f), 10))
		return nil
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	buf.Write(b)
	return nil
}

func writeCanonicalString(buf *bytes.Buffer, s string) error {
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return err
	}
	if b := buf.Bytes(); len(b) > 0 && b[len(b)-1] == '\n' {
		buf.Truncate(len(b) - 1)
	}
	return nil
}

func writeCanonicalSlice(buf *bytes.Buffer, items []any) error {
	buf.WriteByte('[')
	for i, elem := range items {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := writeCanonicalJSON(buf, elem); err != nil {
			return err
		}
	}
	buf.WriteByte(']')
	return nil
}

func writeCanonicalObject(buf *bytes.Buffer, obj map[string]any) error {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := writeCanonicalJSON(buf, k); err != nil {
			return err
		}
		buf.WriteByte(':')
		if err := writeCanonicalJSON(buf, obj[k]); err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	return nil
}

// BrokenLink describes a hash-chain or sequence integrity violation on an audit event.
type BrokenLink struct {
	Seq      uint64 `json:"seq"`
	EventID  string `json:"event_id,omitempty"`
	Reason   string `json:"reason"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
}

// chainVerification summarizes hash-chain validation across a slice of audit events.
type chainVerification struct {
	ChainedCount int
	LegacyCount  int
	FirstSeq     uint64
	LastSeq      uint64
	HeadHash     string
	BrokenLinks  []BrokenLink
}

func verifyEventChain(events []audit.Event) chainVerification {
	var res chainVerification
	chained := make([]audit.Event, 0, len(events))

	for _, ev := range events {
		if ev.ChainSeq == 0 {
			res.LegacyCount++
			if ev.PrevHash != "" || ev.EntryHash != "" {
				res.BrokenLinks = append(res.BrokenLinks, BrokenLink{
					Seq:     0,
					EventID: ev.ID,
					Reason:  "legacy event with chain_seq=0 carries unexpected hash metadata",
					Actual:  fmt.Sprintf("prev=%q entry=%q", ev.PrevHash, ev.EntryHash),
				})
			}
			continue
		}

		payload, err := audit.CanonicalPayload(ev)
		if err != nil {
			res.BrokenLinks = append(res.BrokenLinks, BrokenLink{
				Seq:     ev.ChainSeq,
				EventID: ev.ID,
				Reason:  fmt.Sprintf("canonical payload encoding failed: %v", err),
			})
		} else {
			expectedHash := audit.ComputeEntryHash(ev.PrevHash, ev.ChainSeq, payload)
			if ev.EntryHash != expectedHash {
				res.BrokenLinks = append(res.BrokenLinks, BrokenLink{
					Seq:      ev.ChainSeq,
					EventID:  ev.ID,
					Reason:   "entry_hash mismatch (modified event content or chain fields)",
					Expected: expectedHash,
					Actual:   ev.EntryHash,
				})
			}
		}
		if ev.PrevHash == "" {
			res.BrokenLinks = append(res.BrokenLinks, BrokenLink{
				Seq:     ev.ChainSeq,
				EventID: ev.ID,
				Reason:  "missing prev_hash on chained event",
			})
		}
		chained = append(chained, ev)
	}

	res.ChainedCount = len(chained)
	if len(chained) == 0 {
		return res
	}

	sort.SliceStable(chained, func(i, j int) bool {
		return chained[i].ChainSeq < chained[j].ChainSeq
	})

	res.FirstSeq = chained[0].ChainSeq
	res.LastSeq = chained[len(chained)-1].ChainSeq
	res.HeadHash = chained[len(chained)-1].EntryHash

	if chained[0].ChainSeq == 1 && chained[0].PrevHash != audit.GenesisHash {
		res.BrokenLinks = append(res.BrokenLinks, BrokenLink{
			Seq:      1,
			EventID:  chained[0].ID,
			Reason:   "first chained event (seq=1) prev_hash does not match genesis hash",
			Expected: audit.GenesisHash,
			Actual:   chained[0].PrevHash,
		})
	}

	for i := 1; i < len(chained); i++ {
		prev := chained[i-1]
		curr := chained[i]
		if curr.ChainSeq == prev.ChainSeq {
			res.BrokenLinks = append(res.BrokenLinks, BrokenLink{
				Seq:      curr.ChainSeq,
				EventID:  curr.ID,
				Reason:   "duplicate chain_seq",
				Expected: fmt.Sprintf("%d", prev.ChainSeq+1),
				Actual:   fmt.Sprintf("%d", curr.ChainSeq),
			})
		} else if curr.ChainSeq != prev.ChainSeq+1 {
			res.BrokenLinks = append(res.BrokenLinks, BrokenLink{
				Seq:      curr.ChainSeq,
				EventID:  curr.ID,
				Reason:   "non-contiguous chain_seq gap (missing audit entry)",
				Expected: fmt.Sprintf("%d", prev.ChainSeq+1),
				Actual:   fmt.Sprintf("%d", curr.ChainSeq),
			})
		}
		if curr.PrevHash != prev.EntryHash {
			res.BrokenLinks = append(res.BrokenLinks, BrokenLink{
				Seq:      curr.ChainSeq,
				EventID:  curr.ID,
				Reason:   "prev_hash does not match previous entry_hash",
				Expected: prev.EntryHash,
				Actual:   curr.PrevHash,
			})
		}
	}

	return res
}
