package modelapi

import (
	"encoding/json"
	"strings"
	"testing"
)

var jsonFieldSeeds = []string{
	`{}`, `[]`, `"x"`, `1`, `null`, ` {"a":1} `, `{"a":1,"a":2}`, `{"a":1,"A":2}`, `{"a":{"b":1,"b":2}}`,
	`{"a":[{"x":1},{"x":1}]}`, `{"\u0061":1,"a":2}`, `{"a\"b":1,"a\"b":2}`, `{"k":"v\\","k2":"\"}"}`,
	`[[[[[[[[[[1]]]]]]]]]]`, `{"a":1}x`, `{"a":1`, `{"a" 1}`, `{"a":1,}`, `[1,]`, `{"a":tru}`, ``, ` `,
	`{"a":-1.5e+10,"b":true,"c":false,"d":null,"e":[1,"2",{"f":[]}]}`, "{\"\xff\":1,\"\xfe\":2}",
	`{"emoji":"\ud83d\ude00","emoji ":1}`, `{"a":1}{"b":2}`, `{"Model":1,"model":2}`,
}

func nested(n int, open, close string) string {
	return strings.Repeat(open, n) + "1" + strings.Repeat(close, n)
}

// The check on the bytes must refuse exactly what the decoder refuses, and say the same.
func FuzzValidateJSONMatchesTheDecoder(f *testing.F) {
	for _, s := range jsonFieldSeeds {
		f.Add([]byte(s))
	}
	for _, n := range []int{MaxJSONDepth - 1, MaxJSONDepth, MaxJSONDepth + 1} {
		f.Add([]byte(nested(n, "[", "]")))
		f.Add([]byte(nested(n, `{"a":`, "}")))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		got, want := validateJSON(body), validateJSONDecoder(body)
		if (got == nil) != (want == nil) || (got != nil && json.Valid(body) && got.Error() != want.Error()) {
			t.Fatalf("%q: bytes say %v, decoder says %v", body, got, want)
		}
	})
}

func TestValidateJSONMatchesTheDecoderOnSeeds(t *testing.T) {
	for _, s := range jsonFieldSeeds {
		got, want := validateJSON([]byte(s)), validateJSONDecoder([]byte(s))
		if (got == nil) != (want == nil) {
			t.Errorf("%q: bytes say %v, decoder says %v", s, got, want)
		}
	}
	for _, n := range []int{MaxJSONDepth - 1, MaxJSONDepth, MaxJSONDepth + 1} {
		for _, s := range []string{nested(n, "[", "]"), nested(n, `{"a":`, "}")} {
			got, want := validateJSON([]byte(s)), validateJSONDecoder([]byte(s))
			if (got == nil) != (want == nil) || (got != nil && got.Error() != want.Error()) {
				t.Errorf("depth %d: bytes say %v, decoder says %v", n, got, want)
			}
		}
	}
}

// A long prompt is checked without copying it.
func TestValidateJSONDoesNotCopyALongPrompt(t *testing.T) {
	body := []byte(`{"contents":[{"parts":[{"text":"` + strings.Repeat("a long prompt ", 1<<18) + `"}]}]}`)
	allocated := testing.AllocsPerRun(5, func() {
		if err := validateJSON(body); err != nil {
			t.Fatal(err)
		}
	})
	if allocated > 20 {
		t.Fatalf("%v allocations to check a %d-byte body", allocated, len(body))
	}
}
