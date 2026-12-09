package api

import (
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

func FuzzJSONRPCIDParity(f *testing.F) {
	seeds := [][]byte{
		[]byte(`1`),
		[]byte(`0`),
		[]byte(`-1`),
		[]byte(`1.5`),
		[]byte(`1.0`),
		[]byte(`1e2`),
		[]byte(`9223372036854775807`),
		[]byte(`9223372036854775808`),
		[]byte(`-9223372036854775809`),
		[]byte(`""`),
		[]byte(`"abc"`),
		[]byte(`null`),
		[]byte(`true`),
		[]byte(`false`),
		[]byte(`{}`),
		[]byte(`[]`),
		[]byte(`1 2`),
		[]byte(` 42 `),
		[]byte{},
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 8192 {
			return
		}
		aID, aErr := a2aprotocol.CanonicalRPCID(raw)
		tID, tErr := toolexec.CanonicalRPCID(raw)
		if (aErr == nil) != (tErr == nil) {
			t.Fatalf("rpcID disagreement on %q: a2aprotocol=(%q, %v) toolexec=(%q, %v)", raw, aID, aErr, tID, tErr)
		}
		if aErr == nil && aID != tID {
			t.Fatalf("rpcID canonical value mismatch on %q: a2aprotocol=%q toolexec=%q", raw, aID, tID)
		}
	})
}
