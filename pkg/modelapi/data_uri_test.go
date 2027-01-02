package modelapi

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// decodedDataURIs finds the strings that are Cloud Storage URIs once trimmed by
// decoding the whole document, which validateDataURIs does not do.
func decodedDataURIs(t *testing.T, body []byte) []string {
	t.Helper()
	var root any
	if err := json.Unmarshal(body, &root); err != nil {
		t.Fatal(err)
	}
	var found []string
	var visit func(any)
	visit = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			for _, child := range v {
				visit(child)
			}
		case []any:
			for _, child := range v {
				visit(child)
			}
		case string:
			if trimmed := strings.TrimSpace(v); len(trimmed) >= 5 && strings.EqualFold(trimmed[:5], "gs://") {
				found = append(found, v)
			}
		}
	}
	visit(root)
	slices.Sort(found)
	return found
}

func checkDataURIs(t *testing.T, body []byte) {
	t.Helper()
	doc, err := ParseJSONDocument(body)
	if err != nil {
		return
	}
	var found []string
	_ = doc.eachStringValue(func(raw []byte) error {
		if mayBeDataURI(raw[1 : len(raw)-1]) {
			var v string
			if err := json.Unmarshal(raw, &v); err != nil {
				t.Fatal(err)
			}
			if trimmed := strings.TrimSpace(v); len(trimmed) >= 5 && strings.EqualFold(trimmed[:5], "gs://") {
				found = append(found, v)
			}
		}
		return nil
	})
	slices.Sort(found)
	if want := decodedDataURIs(t, body); !slices.Equal(found, want) {
		t.Fatalf("%q: found %q, decoding finds %q", body, found, want)
	}
}

var dataURISeeds = []string{
	`{"a":"gs://b/o"}`, `["GS://b/o",{"x":[" gs://b"]}]`, `{"gs://key":"v"}`, `{"a":"\u0067s://b"}`, `{"a":"g\u0073:\/\/b"}`,
	`{"a":"gs\u003a//b"}`, `{"a":"\n\t\r\f gs://b\n"}`, `{"a":"\u000bgs://b"}`, `{"a":"\u00a0\u2003gs://b"}`, "[\"\u00a0\u3000gs://b\"]",
	`{"a":"\bgs://b"}`, `{"a":"\\gs://b"}`, `{"a":"\"gs://b"}`, `{"a":"\/gs://b"}`, `{"a":"text gs://b"}`, `"gs://b"`, `"gs:/"`, `"gs://"`, `"g"`, `""`, `" "`, `"\n"`,
	"[\"\xffgs://b\"]", `["g\u017f://b"]`, `{"k" : "gs://a" , "l":"gs://b"}`,
}

func TestDataURIsAreFoundAsByDecoding(t *testing.T) {
	for _, s := range dataURISeeds {
		checkDataURIs(t, []byte(s))
	}
}

func FuzzDataURIsAreFoundAsByDecoding(f *testing.F) {
	for _, s := range append(slices.Clone(dataURISeeds), jsonFieldSeeds...) {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) { checkDataURIs(t, body) })
}

// The refusals a surface makes for the URIs of a request.
func TestValidateDataURIs(t *testing.T) {
	g := &Gateway{surface: Surface{DataPrefixes: []string{"gs://allowed/data/"}}}
	for body, want := range map[string]string{
		`{"a":{"b":["gs://allowed/data/x"]}}`:    "",
		`{"a":"\u0067s://allowed/data/x"}`:       "",
		`{"gs://elsewhere/x":"text"}`:            "",
		`{"a":"read gs://elsewhere/x"}`:          "",
		`{"a":"gs://elsewhere/x"}`:               "outside surface data prefixes",
		`{"a":[1,{"b":"\u0067S:\/\/other/x"}]}`:  "outside surface data prefixes",
		`{"a":"gs://allowed/database"}`:          "outside surface data prefixes",
		`{"a":" gs://allowed/data/x"}`:           "invalid Cloud Storage URI",
		`{"a":"gs://allowed/data/x\n"}`:          "invalid Cloud Storage URI",
		`{"ok":"gs://allowed/data/x","b":"gs:"}`: "",
	} {
		doc, err := ParseJSONDocument([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		var metadata Metadata
		err = g.validateDataURIs(doc, &metadata)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", body, err, want)
		}
		if want == "" && strings.Contains(body, "allowed/data/x") && !slices.Equal(metadata.DataURIs, []string{"gs://allowed/data/x"}) {
			t.Errorf("%s: recorded %q", body, metadata.DataURIs)
		}
	}
}

func BenchmarkValidateVertexBody(b *testing.B) {
	code, _ := json.Marshal(strings.Repeat("func main() {\n\tfmt.Println(\"hello, world\") // some source text\n}\n", 50))
	body := []byte(`{"contents":[` + strings.TrimSuffix(strings.Repeat(`{"role":"user","parts":[{"text":`+string(code)+`}]},`, 140), ",") + `]}`)
	g := &Gateway{}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		metadata := Metadata{Model: "m"}
		if err := g.validateBody(b.Context(), Owner{}, Operation{ID: "model.generate"}, &metadata, body, nil); err != nil {
			b.Fatal(err)
		}
	}
}
