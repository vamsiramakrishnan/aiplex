package main

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	sdk "github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestCheckedInContract(t *testing.T) {
	document, err := build("../..")
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("../../schemas/control-plane/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatal("schema differs from runtime DTOs; run go run ./tools/controlplanecontract")
	}
	client := reflect.TypeFor[*sdk.Client]()
	for _, op := range operations {
		if _, ok := client.MethodByName(op.Go); !ok {
			t.Errorf("%s names a missing Go client method %s", op.ID, op.Go)
		}
	}
}

func wireKeys(typ reflect.Type) map[string]bool {
	keys := map[string]bool{}
	for _, field := range reflect.VisibleFields(typ) {
		if !field.IsExported() {
			continue
		}
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name != "" && name != "-" {
			keys[name] = true
		}
	}
	return keys
}

func TestGoAccessPointFieldsMatchRuntime(t *testing.T) {
	if !reflect.DeepEqual(wireKeys(reflect.TypeFor[api.AccessPoint]()), wireKeys(reflect.TypeFor[sdk.AccessPoint]())) {
		t.Fatal("Go access-point fields drifted from the runtime")
	}
}

func TestSharedAccessPointFixtureAndPolicyRules(t *testing.T) {
	data, err := os.ReadFile("../../schemas/control-plane/testdata/access-point.json")
	if err != nil {
		t.Fatal(err)
	}
	schema, err := jsonschema.For[api.AccessPoint](nil)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	var wire any
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	if err := resolved.Validate(wire); err != nil {
		t.Fatal(err)
	}
	var spec api.AccessPoint
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	rules := append(append([]toolpolicy.Rule{}, spec.SkillRules...), spec.AgentRules...)
	for _, tool := range spec.Tools {
		rules = append(rules, tool.Rules...)
	}
	if _, err := toolpolicy.CompileCached(rules); err != nil {
		t.Fatalf("fixture CEL must be real policy: %v", err)
	}
}
