package aiplex

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestAccessPointSharedWireFixture(t *testing.T) {
	data, err := os.ReadFile("../../schemas/control-plane/testdata/access-point.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec AccessPoint
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	spec.DisplayName = "Renamed research team"
	spec.Extra = map[string]json.RawMessage{"future_policy": json.RawMessage(`{"generation":9007199254740993,"nullable":null,"empty":[]}`)}
	result, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var before, after map[string]any
	decode := func(raw []byte, out any) {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		if err := d.Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	decode(data, &before)
	decode(result, &after)
	before["display_name"] = spec.DisplayName
	var future any
	decode(spec.Extra["future_policy"], &future)
	before["future_policy"] = future
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("round trip changed fields: before=%#v after=%#v", before, after)
	}
}

func TestAccessPointUnmodeledNestedPolicyRefusesReplacementBeforeHTTP(t *testing.T) {
	var spec AccessPoint
	data := []byte(`{"id":"team","caller_kinds":["user"],"subjects":{},"tools":[{"connection_ref":"tools","rules":[{"id":"r","when":"true","effect":"deny","future_ceiling":{"generation":9007199254740993}}]}]}`)
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	fields := spec.UnknownNestedFields()
	if string(fields["tools[0].rules[0].future_ceiling"]) != `{"generation":9007199254740993}` {
		t.Fatalf("lost inspectable field: %#v", fields)
	}
	delete(fields, "tools[0].rules[0].future_ceiling")
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer server.Close()
	spec.DisplayName = "Renamed"
	_, err := NewClient(server.URL).PutAccessPoint(context.Background(), spec, 1)
	if err == nil || !strings.Contains(err.Error(), "complete raw specification") || called {
		t.Fatalf("unsafe replacement: error=%v called=%v", err, called)
	}
	if _, err := json.Marshal(spec); err == nil {
		t.Fatal("direct serialization must not silently lose nested policy")
	}
}

func TestAccessPointCanonicalFieldsExcludeUnicodeAliases(t *testing.T) {
	for _, alias := range []string{"SUBJECTS", "ſubjects", "caller_Kinds", "toolſ"} {
		t.Run(alias, func(t *testing.T) {
			wire, err := json.Marshal(map[string]any{"id": "team", "caller_kinds": []string{"user"}, "subjects": map[string]any{}, alias: nil})
			if err != nil {
				t.Fatal(err)
			}
			var decoded AccessPoint
			if err := json.Unmarshal(wire, &decoded); err == nil || !strings.Contains(err.Error(), "case mismatch") {
				t.Fatalf("alternate spelling could shadow a canonical field: %v", err)
			}
			spec := AccessPoint{ID: "team", CallerKinds: []string{"user"}, Extra: map[string]json.RawMessage{
				alias:              json.RawMessage(`{"stale_policy":true}`),
				"future_ſtatement": json.RawMessage(`{"retained":true}`),
			}}
			encoded, err := json.Marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
			var actual map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &actual); err != nil {
				t.Fatal(err)
			}
			if _, exists := actual[alias]; exists || strings.Contains(string(encoded), "stale_policy") {
				t.Fatalf("extra restored a canonical policy field: %s", encoded)
			}
			if string(actual["future_ſtatement"]) != `{"retained":true}` {
				t.Fatalf("unrelated extension lost: %s", encoded)
			}
		})
	}
}
