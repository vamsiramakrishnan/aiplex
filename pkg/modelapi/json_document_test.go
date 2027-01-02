package modelapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

var quotaJSON = JSONFieldRules{MaxDepth: 64, ScalarsCount: true}

// twoPassJSON is what checkJSON replaces.
func twoPassJSON(body []byte, rules JSONFieldRules) bool {
	return json.Valid(body) && CheckJSONFields(body, rules) == nil
}

// checkScan compares the one pass with the passes it replaces, for one body.
func checkScan(t *testing.T, body []byte) {
	t.Helper()
	for _, rules := range []JSONFieldRules{strictJSON, quotaJSON} {
		if got, want := checkJSON(body, rules), twoPassJSON(body, rules); got != want {
			t.Fatalf("%q, rules %+v: one pass says %v, two say %v", body, rules, got, want)
		}
	}
	doc, err := ParseJSONDocument(body)
	if want := validateJSON(body); (err == nil) != (want == nil) || err != nil && err.Error() != want.Error() {
		t.Fatalf("%q: ParseJSONDocument says %v, ValidateJSON says %v", body, err, want)
	}
	if err != nil {
		if doc != nil {
			t.Fatalf("%q: refused, with a document", body)
		}
		return
	}
	var want map[string]json.RawMessage
	isObject := json.Unmarshal(body, &want) == nil && want != nil
	got, ok := doc.Object()
	if ok != isObject || ok && !reflect.DeepEqual(got, want) {
		t.Fatalf("%q: Object = %q, %v; decoding gives %q, %v", body, got, ok, want, isObject)
	}
	for name, value := range want {
		if member, ok := doc.Member(name); !ok || !bytes.Equal(member, value) {
			t.Fatalf("%q: Member(%q) = %q, %v", body, name, member, ok)
		}
		changed, err := doc.ReplaceMember(name, []byte(`"another, longer or shorter"`))
		if err != nil {
			t.Fatalf("%q: ReplaceMember(%q): %v", body, name, err)
		}
		checkEdited(t, changed)
	}
	if isObject {
		// Names that differ from every key of the body, so only those refuse it.
		if changed, err := doc.PrependMember("added \x01 member", []byte(`{"a":[1]}`)); err == nil {
			checkEdited(t, changed)
			if v, ok := changed.Member("added \x01 member"); !ok || string(v) != `{"a":[1]}` {
				t.Fatalf("%q: the added member is %q, %v", changed.Bytes(), v, ok)
			}
		}
	}
}

// checkEdited compares the places an edit computed with those a new pass finds.
func checkEdited(t *testing.T, edited *JSONDocument) {
	t.Helper()
	again, err := ParseJSONDocument(edited.Bytes())
	if err != nil {
		t.Fatalf("edited document %q is refused: %v", edited.Bytes(), err)
	}
	if !reflect.DeepEqual(again.members, edited.members) || again.object != edited.object {
		t.Fatalf("edited document %q: places %v, a new pass finds %v", edited.Bytes(), edited.members, again.members)
	}
}

func FuzzJSONDocumentMatchesTheDecoder(f *testing.F) {
	for _, s := range jsonFieldSeeds {
		f.Add([]byte(s))
	}
	for _, s := range jsonScanSeeds() {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) { checkScan(t, body) })
}

func jsonScanSeeds() []string {
	many := func(n int, last string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, `"k%d":%d,`, i, i)
		}
		return "{" + b.String() + `"` + last + `":0}`
	}
	seeds := []string{
		`-`, `-0`, `00`, `01`, `1.`, `.1`, `1e`, `1e+`, `1E-5`, `-1.5e+10`, `+1`, `0x1`, `1 2`, `true`, `truex`, `tru`, `nul`, `NaN`,
		`"`, `"\`, `"\"`, `"\u`, `"\u12"`, `"\u12G4"`, `"\uD800"`, `"\uDc00\ud800"`, `"\x"`, `"\/\b\f\n\r\t"`,
		"\"\x7f\"", "\"\xff\xfe\"", "\"\xc3\"", "\"\x00\"", "\"\n\"", "\xef\xbb\xbf{}", "{}\x00", "\v{}", "\u00a0{}",
		`{`, `}`, `{]`, `[}`, `{,}`, `[,]`, `[1 2]`, `{"a"}`, `{"a":}`, `{1:2}`, `{"a":1 "b":2}`, `{"a":1,,"b":2}`, `[1,,2]`,
		"{ \"a\" : [ 1 , { \"b\" : null } ] , \"c\" : \"d\" }\n", `{"":1}`, `{"":1,"":2}`, `{"a":{"a":{"a":1}},"b":{"a":1}}`,
		"{\"\u212a\":1,\"k\":2}", "{\"\u212a\":1,\"K\":2}", "{\"\u0130\":1,\"i\u0307\":2}", "{\"\xff\":1,\"\xfe\":2}", "{\"\xff\":1,\"\\ufffd\":2}",
		`{"\u004dodel":1,"model":2}`, `{"mod\u0065l":"x"}`, `{"a\"b":1,"a\\b":2}`,
		many(15, "k3"), many(16, "k3"), many(17, "k3"), many(17, "K16"), many(18, "k17"), many(40, "k39"), many(40, "x"),
	}
	for _, n := range []int{62, 63, 64, 65, 127, 128, 129} {
		seeds = append(seeds, nested(n, "[", "]"), nested(n, `{"a":`, "}"), strings.Repeat("[", n)+strings.Repeat("]", n))
	}
	return seeds
}

func TestJSONDocumentMatchesTheDecoderOnSeeds(t *testing.T) {
	for _, s := range append(jsonScanSeeds(), jsonFieldSeeds...) {
		checkScan(t, []byte(s))
	}
}

// Strings are read eight bytes at a time. Every byte value must count the same
// at every place of a word, in its tail, and after another special byte.
func TestJSONScanReadsEveryByteAtEveryPlace(t *testing.T) {
	for c := range 256 {
		for length := range 20 {
			for at := range length {
				text := bytes.Repeat([]byte{'a'}, length)
				text[at] = byte(c)
				quoted := append(append([]byte{'"'}, text...), '"')
				checkScan(t, quoted)
				checkScan(t, append(append([]byte(`{"k":`), quoted...), `,"z":1}`...))
				if at > 0 {
					text[at-1] = '\\'
					checkScan(t, append(append([]byte{'"'}, text...), '"'))
					text[at-1] = 0x80 // the high bit next to it
					checkScan(t, append(append([]byte{'"'}, text...), '"'))
				}
			}
		}
	}
}

func TestJSONDocumentEdits(t *testing.T) {
	parse := func(s string) *JSONDocument {
		t.Helper()
		doc, err := ParseJSONDocument([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	doc := parse(" {\"a\": [1], \"model\" :\"x\" , \"z\":2}\n")
	edited, err := doc.ReplaceMember("model", []byte(`"longer"`))
	if err != nil || string(edited.Bytes()) != " {\"a\": [1], \"model\" :\"longer\" , \"z\":2}\n" {
		t.Fatalf("ReplaceMember = %q, %v", edited.Bytes(), err)
	}
	checkEdited(t, edited)
	if edited, err = edited.PrependMember("first", []byte(" true ")); err != nil || !strings.HasPrefix(string(edited.Bytes()), ` {"first":true,"a"`) {
		t.Fatalf("PrependMember = %q, %v", edited.Bytes(), err)
	}
	checkEdited(t, edited)
	if got, err := parse(`{}`).PrependMember("a", []byte("1")); err != nil || string(got.Bytes()) != `{"a":1}` {
		t.Fatalf("PrependMember to an empty object = %v, %v", got, err)
	}
	// Nothing an edit makes may be a document that ValidateJSON refuses.
	for name, edit := range map[string]func() (*JSONDocument, error){
		"replace with two values":     func() (*JSONDocument, error) { return doc.ReplaceMember("z", []byte(`1,"q":2`)) },
		"replace with nothing":        func() (*JSONDocument, error) { return doc.ReplaceMember("z", nil) },
		"replace with a repeated key": func() (*JSONDocument, error) { return doc.ReplaceMember("z", []byte(`{"q":1,"Q":2}`)) },
		"replace too deep":            func() (*JSONDocument, error) { return doc.ReplaceMember("z", []byte(nested(MaxJSONDepth, "[", "]"))) },
		"replace a missing member":    func() (*JSONDocument, error) { return doc.ReplaceMember("Model", []byte(`1`)) },
		"prepend a repeated key":      func() (*JSONDocument, error) { return doc.PrependMember("MODEL", []byte(`1`)) },
		"prepend a repeated key, lower case only": func() (*JSONDocument, error) {
			return parse("{\"stream_opt\u0130ons\":1}").PrependMember("stream_options", []byte(`1`))
		},
		"prepend two values":  func() (*JSONDocument, error) { return doc.PrependMember("n", []byte(`1,"q":2`)) },
		"prepend to an array": func() (*JSONDocument, error) { return parse(`[1]`).PrependMember("n", []byte(`1`)) },
		"replace in an array": func() (*JSONDocument, error) { return parse(`[1]`).ReplaceMember("n", []byte(`1`)) },
	} {
		if got, err := edit(); err == nil {
			t.Errorf("%s: accepted as %q", name, got.Bytes())
		}
	}
	if got, err := doc.ReplaceMember("z", []byte(nested(MaxJSONDepth-1, "[", "]"))); err != nil {
		t.Errorf("the deepest value that fits is refused: %v", err)
	} else {
		checkEdited(t, got)
	}
}

func BenchmarkValidateJSON(b *testing.B) {
	line := "func main() {\n\tfmt.Println(\"hello, world\") // some source text, as an agent sends it\n}\n"
	code, _ := json.Marshal(strings.Repeat(line, 40))
	var messages strings.Builder
	for messages.Len() < 512<<10 {
		fmt.Fprintf(&messages, `{"role":"user","content":%s},`, code)
	}
	for _, c := range []struct{ name, body string }{
		{"chunk", `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}`},
		{"512KiB of code", `{"model":"m","messages":[` + messages.String() + `{"role":"user","content":"go on"}]}`},
		{"512KiB of prose", `{"model":"m","input":"` + strings.Repeat("a long prompt ", 512<<10/14) + `"}`},
	} {
		body := []byte(c.body)
		b.Run(c.name, func(b *testing.B) {
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				if validateJSON(body) != nil {
					b.Fatal("refused")
				}
			}
		})
	}
}
