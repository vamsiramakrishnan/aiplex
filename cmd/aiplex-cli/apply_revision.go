package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

// A command that writes a whole specification from a file or from flags sends
// one expected revision (If-Match). Where that revision comes from decides
// what a conflict means (docs/naming.md, Apply):
//
//   - the record that "get -o yaml" or "-o json" prints carries the revision it
//     was read at. That revision is pinned, so a stale file is refused instead
//     of replacing the changes made since it was read;
//   - --expected-revision pins one explicitly (0 requires that nothing exists);
//   - a bare specification carries none, so the command reads the current
//     revision just before its single write.
//
// A pinned revision is never replaced by a newer one.

// spRecordFile is a specification file, split into the specification and, when
// the file is a record ({"id", "revision", "spec"|"policy"|"price", ...}),
// the record's id and revision.
type spRecordFile struct {
	spec     []byte  // the record's unwrapped payload, or the whole file
	record   bool    // the file is a wrapped record envelope
	id       string  // the record's id
	revision *uint64 // the record's revision; nil when it has none
}

// spSplitRecord tells a record from a bare specification: a record has both
// "id" and "spec" at the top. Its revision must be a whole number when given.
func spSplitRecord(raw []byte) (spRecordFile, error) {
	return spSplitEnvelope(raw, "spec")
}

// spSplitEnvelope extracts a wrapped specification from a CLI `get -o json|yaml`
// record envelope (for example {"id","revision","spec":...},
// {"id","revision","policy":...}, {"id","revision","price":...}, or
// `aiplex quota policy` inspection output {"policy":...,"reference":...}).
// Bare specifications pass through unchanged.
func spSplitEnvelope(raw []byte, wrapperKeys ...string) (spRecordFile, error) {
	if len(wrapperKeys) == 0 {
		wrapperKeys = []string{"spec"}
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return spRecordFile{}, err
	}
	for _, key := range wrapperKeys {
		payload, ok := probe[key]
		if !ok {
			continue
		}
		trimmed := bytes.TrimSpace(payload)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			continue
		}
		isRecordEnvelope := probe["id"] != nil
		isPolicyInspection := key == "policy" && (probe["reference"] != nil || probe["active"] != nil)
		if !isRecordEnvelope && !isPolicyInspection {
			continue
		}
		var envelope struct {
			ID       string  `json:"id"`
			Revision *uint64 `json:"revision"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			return spRecordFile{}, fmt.Errorf("record id and revision: %w", err)
		}
		return spRecordFile{spec: trimmed, record: true, id: envelope.ID, revision: envelope.Revision}, nil
	}
	return spRecordFile{spec: raw}, nil
}

// readSpecEnvelope reads one JSON or YAML document from path (or "-" for stdin),
// unwraps any matching `get -o json|yaml` record envelope, and strictly decodes
// the specification into out (refusing unknown fields, duplicate keys, and
// multi-document YAML streams).
func readSpecEnvelope(path string, stdin io.Reader, out any, wrapperKeys ...string) (spRecordFile, error) {
	raw, err := spReadSpec(path, stdin)
	if err != nil {
		return spRecordFile{}, err
	}
	rf, err := spSplitEnvelope(raw, wrapperKeys...)
	if err != nil {
		return spRecordFile{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(rf.spec))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return spRecordFile{}, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return spRecordFile{}, fmt.Errorf("one document required")
	}
	return rf, nil
}

// spWriteRevision is the expected revision of one whole-specification write.
type spWriteRevision struct {
	value  uint64
	pinned bool   // supplied by the caller; the command reads no newer one
	from   string // where a pinned revision came from
}

// spPinRevision decides whether the write is pinned, from --expected-revision
// and the revision of the file's record (nil when the file has none). When both
// are given they must agree: that is a usage error, found before any request.
// Neither given means not pinned: the caller reads the current revision and
// records it with read. A revision pinned by the file marks the command so a
// conflict is explained as a stale revision (see revisionPinned).
func spPinRevision(cmd *cobra.Command, flagValue uint64, fileRevision *uint64) (spWriteRevision, error) {
	flagSet := cmd.Flags().Changed("expected-revision")
	switch {
	case flagSet && fileRevision != nil && *fileRevision != flagValue:
		return spWriteRevision{}, usageError(fmt.Sprintf("--expected-revision %d differs from revision %d in the file", flagValue, *fileRevision),
			"A record's revision is the one it was read at, and it is pinned. Drop --expected-revision, or give the same revision.",
			"Nothing was sent.")
	case flagSet:
		return spWriteRevision{value: flagValue, pinned: true, from: "--expected-revision"}, nil
	case fileRevision != nil:
		markRevisionPinned(cmd)
		return spWriteRevision{value: *fileRevision, pinned: true, from: "the file"}, nil
	}
	return spWriteRevision{}, nil
}

// read records the revision the command read itself (0 when nothing exists).
func (r *spWriteRevision) read(revision uint64) { r.value, r.pinned, r.from = revision, false, "" }

// print says which revision the write expected and whether it was pinned or
// read. A write that created what it read as absent says nothing more.
func (r spWriteRevision) print(out io.Writer) {
	switch {
	case r.pinned && r.value == 0:
		fmt.Fprintf(out, "  Expected revision 0 (none existed), from %s (pinned).\n", r.from)
	case r.pinned:
		fmt.Fprintf(out, "  Expected revision %d, from %s (pinned).\n", r.value, r.from)
	case r.value > 0:
		fmt.Fprintf(out, "  Expected revision %d, read just before the write.\n", r.value)
	}
}
