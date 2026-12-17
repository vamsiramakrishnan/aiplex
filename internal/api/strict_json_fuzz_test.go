package api

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/harnessfragment"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

func FuzzStrictJSONDifferential(f *testing.F) {
	seeds := []struct {
		body []byte
		key  string
	}{
		{[]byte(`{}`), "a"},
		{[]byte(`[]`), "b"},
		{[]byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`), "model"},
		{[]byte(`{"a":1,"a":2}`), "a"},
		{[]byte(`{"a":1,"\u0061":2}`), `\u0061`},
		{[]byte(`{"a":{"b":1,"b":2}}`), "b"},
		{[]byte(`{"a":null}`), "a\nb"},
		{[]byte(`{} {}`), "x"},
		{[]byte("\xff"), "k"},
		{bytes.Repeat([]byte("["), 65), "deep"},
		{[]byte(strings.Repeat(`{"a":`, 129) + `1` + strings.Repeat(`}`, 129)), "deep"},
	}
	for _, s := range seeds {
		f.Add(s.body, s.key)
	}

	f.Fuzz(func(t *testing.T, body []byte, key string) {
		if len(body) > 64<<10 {
			return
		}

		// 1. No validator may panic or crash on arbitrary bytes.
		mErr := modelapi.ValidateJSON(body)
		hErr := hooks.ValidateStrictJSON(body)
		tErr := toolexec.ValidateStrictJSON(body)
		aErr := a2aprotocol.ValidateStrictJSON(body)
		_, fErr := harnessfragment.ParseObject(body)
		_ = mErr
		_ = hErr
		_ = tErr
		_ = aErr
		_ = fErr

		// 2. Differential invariant: for any key string (up to 512 bytes),
		// duplicate object keys at top-level or nested depth must be rejected
		// by every strict JSON validator.
		if len(key) > 512 {
			key = key[:512]
		}
		quotedKey, err := json.Marshal(key)
		if err != nil {
			return
		}
		topDup := []byte(`{` + string(quotedKey) + `:1,` + string(quotedKey) + `:2}`)
		nestedDup := []byte(`{"nested":{` + string(quotedKey) + `:1,` + string(quotedKey) + `:2}}`)
		escapedDup := []byte(`{"a":1,"\u0061":2}`)

		for _, dupDoc := range [][]byte{topDup, nestedDup, escapedDup} {
			if modelapi.ValidateJSON(dupDoc) == nil {
				t.Fatalf("modelapi.ValidateJSON accepted duplicate key doc: %s", dupDoc)
			}
			if hooks.ValidateStrictJSON(dupDoc) == nil {
				t.Fatalf("hooks.ValidateStrictJSON accepted duplicate key doc: %s", dupDoc)
			}
			if toolexec.ValidateStrictJSON(dupDoc) == nil {
				t.Fatalf("toolexec.ValidateStrictJSON accepted duplicate key doc: %s", dupDoc)
			}
			if a2aprotocol.ValidateStrictJSON(dupDoc) == nil {
				t.Fatalf("a2aprotocol.ValidateStrictJSON accepted duplicate key doc: %s", dupDoc)
			}
		}
	})
}
