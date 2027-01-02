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
	// Compare the refusal as well as what is found: a decode refuses a number that
	// does not fit a float64.
	var decoded any
	wantErr := json.Unmarshal(body, &decoded)
	g := &Gateway{}
	if err := g.validateDataURIs(doc, &Metadata{}); wantErr != nil {
		if err == nil || err.Error() != "invalid native JSON" {
			t.Fatalf("%q: %v, decoding says %v", body, err, wantErr)
		}
		return
	}
	var found []string
	_ = doc.eachStringOrNumber(func(raw []byte) error {
		if raw[0] == '"' && mayBeDataURI(raw[1:len(raw)-1]) {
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
	`{"a":1e309,"b":"gs://b"}`, `[-1e400]`, `[1e-400,-0,1.5E+3]`, `{"1e999":"1e999"}`,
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

// A Google surface refuses a number that encoding/json cannot decode, wherever it
// stands, and a body that is not an object.
func TestGoogleBodyRefusals(t *testing.T) {
	g := &Gateway{surface: Surface{DataPrefixes: []string{"gs://allowed/"}}}
	validate := func(body string) error {
		return g.validateBody(t.Context(), Owner{}, Operation{ID: "model.generate"}, &Metadata{Model: "m"}, []byte(body), nil)
	}
	long := strings.Repeat("9", 400)
	for _, n := range []string{"0", "-0", "1", "-1.5e+10", "1e308", "1.7976931348623157e308", "1e309", "-1e400", "1E+999999999999", "1e-400", "0e999", long, "-" + long, "0." + long, long + "e-300", long + ".5", strings.Repeat("9", 308), strings.Repeat("9", 309)} {
		for _, body := range []string{`{"a":` + n + `}`, `{"a":[1,{"b":` + n + ` }],"c":"1e999"}`, `{"x":"gs://allowed/o","a":[` + n + `]}`} {
			var decoded any
			want := json.Unmarshal([]byte(body), &decoded)
			if got := validate(body); (got == nil) != (want == nil) {
				t.Errorf("%.80s: %v, decoding says %v", body, got, want)
			}
		}
	}
	doc, err := ParseJSONDocument([]byte(`{"a":"gs://elsewhere/x","b":1e400}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := g.validateDataURIs(doc, &Metadata{}); err == nil || err.Error() != "invalid native JSON" {
		t.Errorf("a number that cannot be decoded behind a refused URI: %v", err)
	}
	for body, ok := range map[string]bool{`null`: true, `{}`: true, `[]`: false, `1`: false, `"m"`: false, `true`: false} {
		if err := validate(body); (err == nil) != ok {
			t.Errorf("%s: %v", body, err)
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
