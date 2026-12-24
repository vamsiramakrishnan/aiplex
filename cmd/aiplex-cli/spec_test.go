package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every command with -f reads JSON and YAML alike, so a file means the same
// under either name.
func TestJSONFilesReadAsTheirYAMLWould(t *testing.T) {
	for _, doc := range []string{
		`{"hours":24.0,"minutes":1e3,"max":18446744073709551615,"exact":9007199254740993,"low":-9223372036854775808,"rate":0.25,"zero":-0}`,
		`{"a":null,"b":[true,false,[],{}],"c":{"d":"2026-01-01","e":"yes","f":"1.10"}}`,
		`{"Team":"a","team":"b","<<":"c","\u00e9":"\n\u20ac"}`,
		`["x"]`, `"x"`, `7`, `null`, ``, " \n",
	} {
		fromJSON, err := decodeSingleDoc([]byte(doc))
		if err != nil {
			t.Fatalf("%s: %v", doc, err)
		}
		fromYAML, err := decodeSingleYAMLDoc([]byte(doc))
		if err != nil {
			t.Fatalf("%s: %v", doc, err)
		}
		got, _ := json.Marshal(fromJSON)
		if want, _ := json.Marshal(fromYAML); string(got) != string(want) {
			t.Errorf("%s: %s, as YAML %s", doc, got, want)
		}
	}
}

func TestJSONFilesKeepEveryCharacter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.json")
	read := func(doc string) (string, error) {
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		raw, err := spReadSpec(path, nil)
		return string(raw), err
	}
	// Escapes that the YAML decoder refuses: Python writes an emoji as two of
	// them, PHP writes one for every slash.
	for doc, want := range map[string]string{
		`{"refusal_message":"\ud83d\ude80 later"}`:       "{\"refusal_message\":\"\U0001F680 later\"}",
		`{"refusal_message":"\uD83D\uDE80\uD83D\uDE80"}`: "{\"refusal_message\":\"\U0001F680\U0001F680\"}",
		`{"model":"team\/chat"}`:                         `{"model":"team/chat"}`,
		`{"model":"team\\ud83d"}`:                        `{"model":"team\\ud83d"}`,
	} {
		if got, err := read(doc); err != nil || got != want {
			t.Errorf("%s: %s %v", doc, got, err)
		}
	}
	for doc, want := range map[string]string{
		`{"spec":{"id":"a","id":"b"}}`:          `duplicate JSON key "id"`,
		`{"id":"a","\u0069d":"b"}`:              `duplicate JSON key "id"`,
		`{"amount":1e400}`:                      "out of range",
		`{"principal_id":"a\ud83d"}`:            "invalid Unicode",
		`{"principal_id":"\ud83d\ud83d\ude80"}`: "invalid Unicode",
		`{"principal_id":"\\\udE80"}`:           "invalid Unicode",
		"{\"display_name\":\"B\xfcro\"}":        "UTF-8", // Latin-1
		`{"id":"a"} {"id":"b"}`:                 "invalid JSON",
	} {
		if got, err := read(doc); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %s %v", doc, got, err)
		}
	}
}
