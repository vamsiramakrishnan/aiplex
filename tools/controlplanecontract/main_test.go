package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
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

// A type that writes its own JSON can add fields that reflection does not see. The
// contract would then declare a valid answer invalid.
func TestTypesWithTheirOwnJSONAreDescribed(t *testing.T) {
	described, err := typeSchemas()
	if err != nil {
		t.Fatal(err)
	}
	marshaler := reflect.TypeFor[json.Marshaler]()
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(typ reflect.Type) {
		if seen[typ] || described.TypeSchemas[typ] != nil {
			return
		}
		seen[typ] = true
		if strings.HasPrefix(typ.PkgPath(), "github.com/vamsiramakrishnan/aiplex/") && reflect.PointerTo(typ).Implements(marshaler) {
			t.Errorf("%s has a MarshalJSON of its own and needs an entry in typeSchemas", typ)
		}
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			walk(typ.Elem())
		case reflect.Struct:
			for _, field := range reflect.VisibleFields(typ) {
				walk(field.Type)
			}
		}
	}
	for _, typ := range publishedTypes() {
		walk(typ)
	}
}

func TestCostSchemaMatchesWirePrecision(t *testing.T) {
	schemas, err := buildSchemas("../..", nil)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := schemas["UsageCost"].(*jsonschema.Schema).Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, cost := range []usageledger.Cost{
		usageledger.UnknownCost(),
		usageledger.CachedCost(),
		{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "14", Scale: 6},
	} {
		raw, err := json.Marshal(cost)
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]any
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(wire); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if cost.Basis == usageledger.BasisUnknown {
			wire["scale"] = float64(0)
		} else {
			delete(wire, "scale")
		}
		if err := schema.Validate(wire); err == nil {
			t.Errorf("accepted inconsistent precision: %v", wire)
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

func TestEveryRevisionedWriteDeclaresItsIfMatch(t *testing.T) {
	document, err := build("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range operations {
		if (op.Method == "put" || op.Method == "delete") && !op.NoIfMatch && op.IfMatch == "" {
			t.Errorf("%s is a %s and declares no If-Match semantics", op.ID, op.Method)
		}
		if op.IfMatch != "" && op.IfMatch != ifMatchCreateOrReplace && op.IfMatch != ifMatchRequired {
			t.Errorf("%s declares unknown If-Match semantics %q", op.ID, op.IfMatch)
		}
		entry := document["paths"].(object)[op.Path].(object)[op.Method].(object)
		var header object
		for _, p := range entry["parameters"].([]any) {
			if p.(object)["name"] == "If-Match" {
				header = p.(object)
			}
		}
		if (op.IfMatch != "") != (header != nil) {
			t.Errorf("%s: If-Match parameter present=%v, declared=%q", op.ID, header != nil, op.IfMatch)
		}
		if header != nil && header["required"] != (op.IfMatch == ifMatchRequired) {
			t.Errorf("%s: If-Match required=%v for %q", op.ID, header["required"], op.IfMatch)
		}
		if op.IfMatch == ifMatchRequired {
			hasRequired, hasStale := false, false
			for _, p := range op.Preconditions {
				hasRequired = hasRequired || (p.Code == "REVISION_REQUIRED" && p.Status == 428)
				hasStale = hasStale || (p.Code == "REVISION_CONFLICT" && p.Status == 409)
			}
			if len(op.Preconditions) > 0 && (!hasRequired || !hasStale) {
				t.Errorf("%s requires If-Match but does not list REVISION_REQUIRED and REVISION_CONFLICT", op.ID)
			}
		}
	}
}

// A convenience method that does not exist yet is left out of x-aiplex-clients,
// never emitted empty, and only Fleet operations may lack one.
func TestOperationsWithoutAClientMethodAreFleetOperations(t *testing.T) {
	document, err := build("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range operations {
		if op.Go == "" {
			t.Errorf("%s has no Go method", op.ID)
		}
		clients := document["paths"].(object)[op.Path].(object)[op.Method].(object)["x-aiplex-clients"].(object)
		for name, method := range map[string]string{"go": op.Go, "python": op.Python, "typescript": op.TypeScript} {
			value, present := clients[name]
			if method == "" && present {
				t.Errorf("%s emits an empty %s client", op.ID, name)
			}
			if method != "" && value != method {
				t.Errorf("%s %s client = %v, want %s", op.ID, name, value, method)
			}
			if method == "" && !strings.Contains(op.ID, "Fleet") {
				t.Errorf("%s has no %s method; only Fleet operations may lack one until the convenience methods land", op.ID, name)
			}
		}
	}
}

// Every refusal the manifest lists is a code the handlers send.
func TestPreconditionCodesAreSentByHandlers(t *testing.T) {
	files, err := filepath.Glob("../../internal/api/*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("handlers not found: %v", err)
	}
	var source strings.Builder
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		source.Write(data)
	}
	for _, op := range operations {
		seen := map[string]bool{}
		for _, p := range op.Preconditions {
			if seen[p.Code] {
				t.Errorf("%s lists %s twice", op.ID, p.Code)
			}
			seen[p.Code] = true
			if !strings.Contains(source.String(), `"`+p.Code+`"`) {
				t.Errorf("%s lists %s, which no handler sends", op.ID, p.Code)
			}
			if p.Status < 400 || p.Status > 599 || p.When == "" {
				t.Errorf("%s: precondition %s needs a refusal status and a reason", op.ID, p.Code)
			}
		}
		if len(op.Preconditions) > 0 && !strings.Contains(op.ID, "Fleet") {
			t.Errorf("%s predates the preconditions list and must not invent one", op.ID)
		}
	}
}

func TestSharedFleetFixtureMatchesGeneratedSchemas(t *testing.T) {
	document, err := build("../..")
	if err != nil {
		t.Fatal(err)
	}
	components := document["components"].(object)["schemas"].(object)
	data, err := os.ReadFile("../../schemas/control-plane/testdata/fleet.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Scenarios []struct {
			Name  string `json:"name"`
			Steps []struct {
				Method       string          `json:"method"`
				Path         string          `json:"path"`
				Body         json.RawMessage `json:"body"`
				Schema       string          `json:"schema"`
				ResponseBody json.RawMessage `json:"response_body"`
			} `json:"steps"`
		} `json:"scenarios"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	validate := func(name string, body json.RawMessage) error {
		component, ok := components[name]
		if !ok {
			t.Fatalf("component %s is not generated", name)
		}
		raw, err := json.Marshal(component)
		if err != nil {
			t.Fatal(err)
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var wire any
		if err := json.Unmarshal(body, &wire); err != nil {
			t.Fatal(err)
		}
		return resolved.Validate(wire)
	}
	// What each request body is, by the operation it is sent to.
	requests := map[string]string{
		"PUT /api/v1/fleet/rings/{id}": "FleetRing", "PUT /api/v1/fleet/rollouts/{id}": "FleetRollout",
		"POST /api/v1/fleet/devices": "FleetEnrollRequest", "POST /api/v1/fleet/receipts": "FleetReceipt",
		"POST /api/v1/fleet/rollouts/{id}/decisions": "FleetDecisionRequest",
	}
	if len(file.Scenarios) == 0 {
		t.Fatal("no scenarios")
	}
	for _, sc := range file.Scenarios {
		for i, st := range sc.Steps {
			if st.Schema != "" {
				if err := validate(st.Schema, st.ResponseBody); err != nil {
					t.Errorf("%s step %d response is not a %s: %v", sc.Name, i, st.Schema, err)
				}
			}
			if len(st.Body) == 0 {
				continue
			}
			var matched string
			for key, name := range requests {
				method, pattern, _ := strings.Cut(key, " ")
				if method == st.Method && pathMatches(pattern, st.Path) {
					matched = name
				}
			}
			if matched == "" {
				t.Errorf("%s step %d: no request schema for %s %s", sc.Name, i, st.Method, st.Path)
			} else if err := validate(matched, st.Body); err != nil {
				t.Errorf("%s step %d request is not a %s: %v", sc.Name, i, matched, err)
			}
		}
	}
}

// pathMatches compares a path with an operation pattern whose {id} stands for
// one segment.
func pathMatches(pattern, path string) bool {
	want, have := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(want) != len(have) {
		return false
	}
	for i := range want {
		if want[i] != have[i] && !(strings.HasPrefix(want[i], "{") && have[i] != "") {
			return false
		}
	}
	return true
}

func TestWave4ContractInvariants(t *testing.T) {
	doc, err := build("../..")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	schemas := parsed["components"].(map[string]any)["schemas"].(map[string]any)
	for _, name := range []string{"AccessPoint", "Budget"} {
		b, _ := json.Marshal(schemas[name])
		s := string(b)
		if strings.Contains(s, `"$ref"`) || strings.Contains(s, `"oneOf"`) || strings.Contains(s, `"anyOf"`) {
			t.Fatalf("%s schema must stay inline without $ref/oneOf/anyOf for downstream codegen", name)
		}
	}
	paths := parsed["paths"].(map[string]any)
	assertHasQueryParam(t, paths, "/api/v1/budgets/{id}/status", "get", "model")
	assertHasHeaderParam(t, paths, "/api/v1/runs/{run_id}/redrive", "post", "Idempotency-Key")
	assertHasHeaderParam(t, paths, "/api/v1/runs/{run_id}/cancel", "post", "Idempotency-Key")
	assertHasHeaderParam(t, paths, "/api/v1/runs/{run_id}/compact", "post", "Idempotency-Key")
	assertHasPathParams(t, paths, "/ap/{apid}/a2a/{agent}", "post", []string{"apid", "agent"})
	assertHasPathParams(t, paths, "/api/v1/budgets/override-groups/{group}/adjustments/{adj_id}", "delete", []string{"group", "adj_id"})
	exportOp := paths["/api/v1/audit/export"].(map[string]any)["get"].(map[string]any)
	resp200 := exportOp["responses"].(map[string]any)["200"].(map[string]any)
	content := resp200["content"].(map[string]any)
	if content["application/x-ndjson"] == nil {
		t.Fatalf("exportAuditEvents must declare application/x-ndjson content, got %+v", content)
	}
}

func assertHasQueryParam(t *testing.T, paths map[string]any, path, method, name string) {
	t.Helper()
	op := paths[path].(map[string]any)[method].(map[string]any)
	for _, p := range op["parameters"].([]any) {
		m := p.(map[string]any)
		if m["in"] == "query" && m["name"] == name {
			return
		}
	}
	t.Fatalf("%s %s missing query param %s", method, path, name)
}

func assertHasHeaderParam(t *testing.T, paths map[string]any, path, method, name string) {
	t.Helper()
	op := paths[path].(map[string]any)[method].(map[string]any)
	for _, p := range op["parameters"].([]any) {
		m := p.(map[string]any)
		if m["in"] == "header" && m["name"] == name {
			return
		}
	}
	t.Fatalf("%s %s missing header param %s", method, path, name)
}

func assertHasPathParams(t *testing.T, paths map[string]any, path, method string, want []string) {
	t.Helper()
	op := paths[path].(map[string]any)[method].(map[string]any)
	found := map[string]bool{}
	for _, p := range op["parameters"].([]any) {
		m := p.(map[string]any)
		if m["in"] == "path" {
			found[m["name"].(string)] = true
		}
	}
	for _, w := range want {
		if !found[w] {
			t.Fatalf("%s %s missing path param %s (found=%v)", method, path, w, found)
		}
	}
}
