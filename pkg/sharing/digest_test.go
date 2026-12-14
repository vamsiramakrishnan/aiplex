package sharing

import (
	"crypto/sha256"
	"fmt"
	"testing"
)

func TestSpecDigestCompatibility(t *testing.T) {
	for _, tc := range []struct{ input, canonical string }{
		{`{ "z": [3, 2], "a": {"y": 1.00, "x":9007199254740993} }`, `{"a":{"x":9007199254740993,"y":1.00},"z":[3,2]}`},
		{`{"a":"<"}`, `{"a":"\u003c"}`},
		{`broken json `, `broken json `},
	} {
		want := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(tc.canonical)))
		if got := SpecDigest([]byte(tc.input)); got != want {
			t.Errorf("digest for %s: got %s want %s", tc.input, got, want)
		}
	}
}
