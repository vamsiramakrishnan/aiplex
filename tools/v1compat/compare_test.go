// Package v1compat checks the subset of OpenAPI emitted by controlplanecontract.
// It is deliberately conservative about shape and validation changes. It does
// not attempt to decide equivalence of arbitrary JSON Schemas.
package v1compat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type object = map[string]any

func document(t *testing.T, raw []byte) object {
	t.Helper()
	var doc object
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber() // Preserve uint64 bounds exactly.
	if !json.Valid(raw) || d.Decode(&doc) != nil || len(obj(doc["paths"])) == 0 {
		t.Fatal("expected an OpenAPI document with paths")
	}
	return doc
}

func obj(x any) object          { o, _ := x.(object); return o }
func list(x any) []any          { a, _ := x.([]any); return a }
func schemas(doc object) object { return obj(obj(doc["components"])["schemas"]) }

type guard struct {
	problems []string
	// One schema can be both an input and an output. Check it once in each
	// direction, even for recursive references.
	seen      map[string]bool
	old, next object
}

func incompatibilities(old, next object) []string {
	g := guard{seen: map[string]bool{}, old: schemas(old), next: schemas(next)}
	g.same("document", "security", old["security"], next["security"])
	for name, scheme := range obj(obj(old["components"])["securitySchemes"]) {
		g.same("securitySchemes", name, scheme, obj(obj(next["components"])["securitySchemes"])[name])
	}
	for path, entry := range obj(old["paths"]) {
		for method, op := range obj(entry) {
			at := strings.ToUpper(method) + " " + path
			candidate := obj(obj(obj(next["paths"])[path])[method])
			if candidate == nil {
				g.problem(at, "operation removed")
				continue
			}
			g.operation(at, obj(op), candidate)
		}
	}
	// The TypeScript wire export also exposes named schemas that are not
	// referenced by any operation. Keep their declared fields and types.
	for name := range g.old {
		if !g.seen["input "+name] && !g.seen["output "+name] {
			g.named(name, false)
		}
	}
	slices.Sort(g.problems)
	return g.problems
}

func (g *guard) problem(at, why string) {
	g.problems = append(g.problems, at+": "+why)
}

func (g *guard) same(at, key string, a, b any) {
	if !reflect.DeepEqual(a, b) {
		g.problem(at, fmt.Sprintf("%s changed from %v to %v", key, a, b))
	}
}

func parameters(op object) map[string]object {
	out := map[string]object{}
	for _, entry := range list(op["parameters"]) {
		p := obj(entry)
		name := fmt.Sprint(p["name"])
		if p["in"] == "header" {
			name = strings.ToLower(name)
		}
		out[fmt.Sprint(p["in"])+" "+name] = p
	}
	return out
}

func (g *guard) operation(at string, a, b object) {
	for _, key := range []string{"operationId", "x-aiplex-access", "x-aiplex-tenant-scoped", "security"} {
		g.same(at, key, a[key], b[key])
	}
	for language, name := range obj(a["x-aiplex-clients"]) {
		g.same(at, language+" SDK method", name, obj(b["x-aiplex-clients"])[language])
	}
	for _, p := range list(a["x-aiplex-preconditions"]) {
		if !slices.ContainsFunc(list(b["x-aiplex-preconditions"]), func(x any) bool {
			return obj(p)["code"] == obj(x)["code"] && obj(p)["status"] == obj(x)["status"]
		}) {
			g.problem(at, fmt.Sprintf("missing precondition %v (%v)", obj(p)["code"], obj(p)["status"]))
		}
	}
	for _, prefix := range list(a["x-aiplex-query-prefixes"]) {
		if !slices.Contains(list(b["x-aiplex-query-prefixes"]), prefix) {
			g.problem(at, fmt.Sprintf("query prefix %v removed", prefix))
		}
	}
	before, after := parameters(a), parameters(b)
	for name, p := range before {
		q, ok := after[name]
		if !ok {
			g.problem(at, name+" parameter removed")
			continue
		}
		g.schema(at+" "+name, p["schema"], q["schema"], true)
	}
	for name, p := range after {
		if p["required"] == true && before[name]["required"] != true {
			g.problem(at, name+" parameter became required")
		}
	}
	aBody, bBody := obj(a["requestBody"]), obj(b["requestBody"])
	if bBody["required"] == true && aBody["required"] != true {
		g.problem(at, "request body became required")
	}
	g.media(at+" request", aBody, bBody, true)
	for status, oldResp := range obj(a["responses"]) {
		resp := obj(obj(b["responses"])[status])
		path := at + " response " + status
		if resp == nil {
			g.problem(path, "status removed")
			continue
		}
		for name, header := range obj(obj(oldResp)["headers"]) {
			g.schema(path+" header "+name, obj(header)["schema"], obj(obj(resp["headers"])[name])["schema"], false)
		}
		g.media(path, obj(oldResp), resp, false)
	}
}

func (g *guard) media(at string, a, b object, input bool) {
	for media, content := range obj(a["content"]) {
		c, ok := obj(b["content"])[media]
		if !ok {
			g.problem(at, media+" removed")
			continue
		}
		g.schema(at+" "+media, obj(content)["schema"], obj(c)["schema"], input)
	}
}

func (g *guard) named(name string, input bool) {
	at := "output " + name
	if input {
		at = "input " + name
	}
	if g.seen[at] {
		return
	}
	g.seen[at] = true
	g.schema(at, g.old[name], g.next[name], input)
}

func (g *guard) schema(at string, before, after any, input bool) {
	if after == nil && before != nil {
		g.problem(at, "schema or field removed")
		return
	}
	a, b := obj(before), obj(after)
	if a == nil || b == nil {
		g.same(at, "schema", before, after)
		return
	}
	if ref, ok := a["$ref"].(string); ok {
		g.named(strings.TrimPrefix(ref, "#/components/schemas/"), input)
	}
	for name, prop := range obj(a["properties"]) {
		g.schema(at+"."+name, prop, obj(b["properties"])[name], input)
	}
	// Existing requests must remain valid. Existing clients must still be
	// able to rely on every guaranteed response field.
	from, to := list(a["required"]), list(b["required"])
	reason := "required response field became optional"
	if input {
		from, to = to, from
		reason = "request field became required"
	}
	for _, name := range from {
		if !slices.Contains(to, name) {
			g.problem(at+"."+fmt.Sprint(name), reason)
		}
	}
	keys := maps.Clone(a)
	maps.Copy(keys, b)
	for key := range keys {
		switch key {
		case "properties", "required", "description", "title", "example", "examples":
		case "items", "additionalProperties":
			g.schema(at+"."+key, a[key], b[key], input)
		case "oneOf":
			left, right := list(a[key]), list(b[key])
			if len(left) != len(right) {
				g.problem(at, "oneOf alternatives changed")
				continue
			}
			for i, variant := range left {
				g.schema(fmt.Sprintf("%s.oneOf[%d]", at, i), variant, right[i], input)
			}
		default:
			// Includes types, nullability, references, bounds, patterns,
			// enum members and newly introduced constraint keywords.
			g.same(at, key, a[key], b[key])
		}
	}
}
