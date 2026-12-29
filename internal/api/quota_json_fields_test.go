package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
)

// quotaJSONSingleUniqueDecoder is the decoder-based check that quotaJSONSingleUnique
// replaced for valid JSON, kept as the reference it must agree with.
func quotaJSONSingleUniqueDecoder(body []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := quotaJSONUnique(decoder, 0); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("single JSON object required")
	}
	return nil
}

var quotaJSONSeeds = []string{
	`{}`, `{"a":1,"a":2}`, `{"a":1,"A":2}`, `{"\u0061":1,"a":2}`, `{"a":{"b":[{"c":1,"c":1}]}}`,
	`{"a":1}x`, `{"a":1}{"b":2}`, `{"a":"\\","b":"\"}"}`, `[1,2,{"x":null}]`, ` "s" `, `{"a":1`,
	strings.Repeat("[", 64) + "1" + strings.Repeat("]", 64), strings.Repeat("[", 65) + "1" + strings.Repeat("]", 65),
	strings.Repeat(`{"a":`, 64) + "1" + strings.Repeat("}", 64), strings.Repeat(`{"a":`, 65) + "1" + strings.Repeat("}", 65),
}

func FuzzQuotaJSONSingleUniqueMatchesTheDecoder(f *testing.F) {
	for _, s := range quotaJSONSeeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		got, want := quotaJSONSingleUnique(body), quotaJSONSingleUniqueDecoder(body)
		if (got == nil) != (want == nil) || (got != nil && json.Valid(body) && got.Error() != want.Error()) {
			t.Fatalf("%q: bytes say %v, decoder says %v", body, got, want)
		}
	})
}

func TestQuotaJSONSingleUniqueMatchesTheDecoderOnSeeds(t *testing.T) {
	for _, s := range quotaJSONSeeds {
		got, want := quotaJSONSingleUnique([]byte(s)), quotaJSONSingleUniqueDecoder([]byte(s))
		if (got == nil) != (want == nil) || (got != nil && json.Valid([]byte(s)) && got.Error() != want.Error()) {
			t.Errorf("%.40q: bytes say %v, decoder says %v", s, got, want)
		}
	}
}
