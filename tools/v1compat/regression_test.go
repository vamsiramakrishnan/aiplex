package v1compat

import (
	"strings"
	"testing"
)

// Item is recursive and travels in both directions. A single traversal per
// schema would miss either the input or output required-field regression.
const fixture = `{
  "paths": {"/api/v1/items": {"put": {
    "operationId":"putItem",
    "x-aiplex-access":"operator",
    "x-aiplex-tenant-scoped":true,
    "x-aiplex-clients":{"go":"PutItem"},
    "x-aiplex-preconditions":[{"status":412,"code":"STALE"}],
    "x-aiplex-query-prefixes":["label."],
    "parameters":[{"in":"header","name":"If-Match","schema":{"type":"string"}}],
    "requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}}},
    "responses":{"200":{
      "headers":{"ETag":{"schema":{"type":"string"}}},
      "content":{"application/json":{"schema":{"type":"array","items":{"$ref":"#/components/schemas/Item"}}}}
    }}
  }}},
  "components":{"schemas":{"Item":{
    "type":"object","required":["id"],
    "properties":{
      "id":{"type":"string"},
      "description":{"type":"string","description":"Human-readable"},
      "amount":{"type":["null","integer"],"maximum":18446744073709551615},
      "related":{"$ref":"#/components/schemas/Item"}
    }
  }}}
}`

func TestBreakingChanges(t *testing.T) {
	old := document(t, []byte(fixture))
	for _, tc := range []struct{ from, to, want string }{
		{`"put"`, `"patch"`, "PUT /api/v1/items: operation removed"},
		{"putItem", "writeItem", "operationId changed"},
		{"PutItem", "WriteItem", "go SDK method changed"},
		{"operator", "admin", "x-aiplex-access changed"},
		{"true", "false", "x-aiplex-tenant-scoped changed"},
		{"412", "409", "missing precondition STALE (412)"},
		{"label.", "tag.", "query prefix label. removed"},
		{"If-Match", "Match", "header if-match parameter removed"},
		{`"in":"header"`, `"in":"header","required":true`, "header if-match parameter became required"},
		{`"requestBody":{`, `"requestBody":{"required":true,`, "request body became required"},
		{"application/json", "text/plain", "request: application/json removed"},
		{"200", "204", "response 200: status removed"},
		{"ETag", "X-Tag", "response 200 header ETag: schema or field removed"},
		{"schemas/Item", "schemas/Unknown", "request application/json: $ref changed"},
		{`"Item":{`, `"Renamed":{`, "input Item: schema or field removed"},
		{`["id"]`, `["id","amount"]`, "input Item.amount: request field became required"},
		{`["id"]`, `[]`, "output Item.id: required response field became optional"},
		{`"description":{`, `"note":{`, "output Item.description: schema or field removed"},
		{`["null","integer"]`, `"integer"`, "input Item.amount: type changed"},
		{"18446744073709551615", "18446744073709551614", "input Item.amount: maximum changed"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			next := document(t, []byte(strings.Replace(fixture, tc.from, tc.to, 1)))
			got := strings.Join(incompatibilities(old, next), "\n")
			if !strings.Contains(got, tc.want) {
				t.Errorf("want %q, got %q", tc.want, got)
			}
		})
	}
}

func TestAdditiveChanges(t *testing.T) {
	next := strings.NewReplacer(
		`"put":`, `"get":{"operationId":"getItems"},"put":`,
		`"go":`, `"python":"put_item","go":`,
		`"parameters":[`, `"parameters":[{"in":"query","name":"limit","schema":{"type":"integer"}},`,
		`"id":{`, `"extra":{"type":"string"},"id":{`,
		"If-Match", "if-match",
		"Human-readable", "Updated description",
	).Replace(fixture)
	if got := incompatibilities(document(t, []byte(fixture)), document(t, []byte(next))); len(got) != 0 {
		t.Fatal(got)
	}
}
