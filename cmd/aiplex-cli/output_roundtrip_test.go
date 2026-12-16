package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestYAMLExportPreservesJSONTypesAndOrder(t *testing.T) {
	input := struct {
		Revision uint64          `json:"revision"`
		Spec     json.RawMessage `json:"spec"`
		Ignore   string          `json:"-"`
	}{1<<64 - 1, json.RawMessage(`{"date":"2026-12-17","values":[-9223372036854775808,9007199254740993,0.125,null,false],"count":"9007199254740993","true":"yes"}`), "ignored"}
	var out bytes.Buffer
	if err := writeYAMLViaJSON(&out, input); err != nil {
		t.Fatal(err)
	}
	const want = `revision: 18446744073709551615
spec:
  count: "9007199254740993"
  date: "2026-12-17"
  "true": "yes"
  values:
    - -9223372036854775808
    - 9007199254740993
    - 0.125
    - null
    - false
`
	if out.String() != want {
		t.Fatalf("unexpected YAML:\n%s", out.String())
	}
	back, err := spReadSpec("-", &out)
	if err != nil || string(back) != `{"revision":18446744073709551615,"spec":{"count":"9007199254740993","date":"2026-12-17","true":"yes","values":[-9223372036854775808,9007199254740993,0.125,null,false]}}` {
		t.Fatalf("YAML changed the JSON representation: %s (%v)", back, err)
	}
}

func TestApplyRetainsFullWidthYAMLRevision(t *testing.T) {
	const revision = "9007199254740993"
	record := strings.Replace(spAPRecord, `"revision":3`, `"revision":`+revision, 1)
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/access-points/ide": record,
		"PUT /api/v1/access-points/ide": record,
	})
	output = "yaml"
	doc, err := runSP(t, "", accessPointsCmd(), "get", "ide")
	if err != nil {
		t.Fatal(err)
	}
	output = "table"
	if _, err := runSP(t, doc, accessPointsCmd(), "apply", "-f", "-"); err != nil {
		t.Fatal(err, doc)
	}
	if len(calls) != 2 || calls[1].method != "PUT" || calls[1].ifMatch != revision {
		t.Fatalf("the file must pin the original revision without rereading: %+v", calls)
	}
}
