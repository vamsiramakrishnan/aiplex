// Command controlplanecontract emits the reviewed OpenAPI boundary used by SDKs
// and Console. Runtime Go DTOs remain authoritative; jsonschema-go derives their
// fields, and this manifest supplies HTTP operations and compatibility metadata.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type object = map[string]any

type record[T any] struct {
	TenantID string `json:"tenant_id"`
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
	Spec     T      `json:"spec"`
}

type operation struct {
	ID, Method, Path, Access string
	Response, Request        string
	Go, Python, TypeScript   string
	Description              string
	Query                    []string
}

var operations = []operation{
	{ID: "listAccessPoints", Method: "get", Path: "/api/v1/access-points/", Access: "authenticated", Response: "AccessPointList", Go: "ListAccessPoints", Python: "list_access_points", TypeScript: "listAccessPoints", Description: "Operators receive full resource records; other admitted callers receive reduced views. limit or cursor opts into a page envelope; no paging keys retains the legacy array.", Query: []string{"limit", "cursor"}},
	{ID: "getAccessPoint", Method: "get", Path: "/api/v1/access-points/{id}", Access: "authenticated", Response: "AccessPointDetail", Go: "GetAccessPoint", Python: "get_access_point", TypeScript: "getAccessPoint"},
	{ID: "putAccessPoint", Method: "put", Path: "/api/v1/access-points/{id}", Access: "admin", Response: "AccessPointRecord", Request: "AccessPoint", Go: "PutAccessPoint", Python: "put_access_point", TypeScript: "putAccessPoint", Description: "Create at revision 0 or replace the complete saved spec at its current revision. This is not a PATCH; omitted policy fields are removed. Unknown fields are rejected by this server version."},
	{ID: "deleteAccessPoint", Method: "delete", Path: "/api/v1/access-points/{id}", Access: "admin", Go: "DeleteAccessPoint", Python: "delete_access_point", TypeScript: "deleteAccessPoint"},
	{ID: "listBudgets", Method: "get", Path: "/api/v1/budgets/", Access: "operator", Response: "BudgetList", Go: "ListBudgets", Python: "list_budgets", TypeScript: "listBudgets", Query: []string{"limit", "cursor"}},
	{ID: "getBudget", Method: "get", Path: "/api/v1/budgets/{id}", Access: "operator", Response: "BudgetRecord", Go: "GetBudget", Python: "get_budget", TypeScript: "getBudget"},
	{ID: "putBudget", Method: "put", Path: "/api/v1/budgets/{id}", Access: "admin", Response: "BudgetRecord", Request: "Budget", Go: "PutBudget", Python: "put_budget", TypeScript: "putBudget"},
	{ID: "deleteBudget", Method: "delete", Path: "/api/v1/budgets/{id}", Access: "admin", Go: "DeleteBudget", Python: "delete_budget", TypeScript: "deleteBudget"},
	{ID: "getBudgetStatus", Method: "get", Path: "/api/v1/budgets/{id}/status", Access: "authenticated", Response: "BudgetStatus", Go: "GetBudgetStatus", Python: "get_budget_status", TypeScript: "getBudgetStatus", Query: []string{"scope_key"}},
	{ID: "previewBudget", Method: "post", Path: "/api/v1/budgets/preview", Access: "admin", Response: "BudgetPreview", Request: "BudgetPreviewRequest", Go: "PreviewBudgets", Python: "preview_budget", TypeScript: "previewBudget"},
	{ID: "queryUsageRecords", Method: "get", Path: "/api/v1/usage/records", Access: "authenticated", Response: "UsagePage", Go: "QueryUsageRecords", Python: "list_usage_records", TypeScript: "listUsageRecords"},
	{ID: "getUsageRecord", Method: "get", Path: "/api/v1/usage/records/{id}", Access: "authenticated", Response: "UsageRecordDetail", Go: "GetUsageLedgerRecord", Python: "get_usage_record", TypeScript: "getUsageRecord"},
	{ID: "summarizeUsage", Method: "get", Path: "/api/v1/usage/summary", Access: "authenticated", Response: "UsageSummary", Go: "SummarizeUsage", Python: "usage_summary", TypeScript: "usageSummary"},
	{ID: "explainRequest", Method: "get", Path: "/api/v1/usage/requests/{id}/explanation", Access: "authenticated", Response: "RequestExplanation", Go: "ExplainRequest", Python: "explain_request", TypeScript: "explainRequest"},
	{ID: "inspectionCoverage", Method: "get", Path: "/api/v1/inspection/coverage", Access: "authenticated", Response: "InspectionCoverage", Go: "InspectionCoverage", Python: "inspection_coverage", TypeScript: "inspectionCoverage"},
	{ID: "previewInspection", Method: "get", Path: "/api/v1/inspection/preview", Access: "operator", Response: "InspectionPreview", Go: "PreviewInspection", Python: "preview_inspection", TypeScript: "previewInspection", Query: []string{"surface", "connection", "access_point", "model"}},
	{ID: "listCapabilities", Method: "get", Path: "/api/v1/modules/capabilities", Access: "authenticated", Response: "CapabilityList", Go: "ListCapabilities", Python: "list_capabilities", TypeScript: "listCapabilities", Description: "Availability is explanatory metadata, never authorization. Missing or unavailable capability data must not enable an action."},
}

func ref(name string) object { return object{"$ref": "#/components/schemas/" + name} }
func array(item any) object  { return object{"type": []string{"array", "null"}, "items": item} }

func main() {
	check := flag.Bool("check", false, "fail if the checked-in schema differs from runtime DTOs or operations")
	root := flag.String("root", ".", "repository root")
	flag.Parse()
	doc, err := build(*root)
	if err != nil {
		fatal(err)
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		fatal(err)
	}
	data = append(data, '\n')
	path := filepath.Join(*root, "schemas/control-plane/openapi.json")
	if *check {
		old, err := os.ReadFile(path)
		if err != nil {
			fatal(err)
		}
		if !bytes.Equal(old, data) {
			fatal(fmt.Errorf("control-plane schema is stale: run go run ./tools/controlplanecontract"))
		}
		fmt.Println("Control-plane schema matches runtime DTOs and operation manifest")
	} else {
		if err := os.WriteFile(path, data, 0644); err != nil {
			fatal(err)
		}
		fmt.Println("Wrote schemas/control-plane/openapi.json")
	}
}
func fatal(err error) { fmt.Fprintln(os.Stderr, err); os.Exit(1) }

func build(root string) (object, error) {
	types := map[string]reflect.Type{
		"RequestExplanation": reflect.TypeFor[usageledger.Explanation](),
		"InspectionCoverage": reflect.TypeFor[hooks.CoverageCatalog](),
		"InspectionPreview":  reflect.TypeFor[hooks.Preview](),
		"AccessPoint":        reflect.TypeFor[api.AccessPoint](), "AccessPointRecord": reflect.TypeFor[record[api.AccessPoint]](),
		"AccessPointSubjects": reflect.TypeFor[api.AccessPointSubjects](), "AccessPointModel": reflect.TypeFor[api.AccessPointModel](),
		"AccessPointTool": reflect.TypeFor[api.AccessPointTool](), "AccessPointSkill": reflect.TypeFor[api.AccessPointSkill](),
		"AccessPointAgent": reflect.TypeFor[api.AccessPointAgent](), "AccessPointQoS": reflect.TypeFor[api.AccessPointQoS](),
		"AccessPointLimit": reflect.TypeFor[api.AccessPointLimit](), "RoutingBackend": reflect.TypeFor[routing.Backend](),
		"ResponseCache": reflect.TypeFor[routing.Cache](), "PolicyRule": reflect.TypeFor[toolpolicy.Rule](),
		"Budget": reflect.TypeFor[budgets.Budget](), "BudgetRecord": reflect.TypeFor[record[budgets.Budget]](),
		"BudgetStatus": reflect.TypeFor[api.BudgetStatus](), "BudgetPreview": reflect.TypeFor[api.BudgetPreview](),
		"BudgetPreviewRequest": reflect.TypeFor[api.BudgetPreviewRequest](),
		"UsageRecord":          reflect.TypeFor[usageledger.Record](), "UsagePage": reflect.TypeFor[usageledger.Page](),
		"UsageRecordDetail": reflect.TypeFor[api.UsageRecordDetail](),
		"UsageSummary":      reflect.TypeFor[usageledger.Summary](), "UsageCost": reflect.TypeFor[usageledger.Cost](),
		"UsageCounters": reflect.TypeFor[usageledger.Usage](), "APIError": reflect.TypeFor[models.APIError](),
		"CapabilityAvailability": reflect.TypeFor[modules.CapabilityAvailability](), "CapabilityList": reflect.TypeFor[modules.CapabilityList](),
	}
	schemas := object{}
	for name, typ := range types {
		schema, err := jsonschema.ForType(typ, &jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{
			reflect.TypeFor[json.RawMessage](): {},
			reflect.TypeFor[int64]():           {Type: "integer", Format: "int64"},
			reflect.TypeFor[uint64]():          {Type: "integer", Format: "uint64", Minimum: jsonschema.Ptr(float64(0))},
		}})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		schema.Title = name
		// The schema describes wire shape, not semantic authorization. CEL,
		// reference resolution, quota requirements and trust remain server checks.
		schemas[name] = schema
	}
	view, err := jsonschema.For[api.AccessPointCallerView](nil)
	if err != nil {
		return nil, err
	}
	schemas["AccessPointCallerView"] = view
	schemas["AccessPointDetail"] = object{"oneOf": []any{ref("AccessPointRecord"), ref("AccessPointCallerView")}, "description": "Operators receive a full resource record; admitted nonoperators receive only the caller view. Typed record SDK methods require operator access."}
	apItem := object{"oneOf": []any{ref("AccessPointRecord"), ref("AccessPointCallerView")}}
	for _, item := range []struct {
		name string
		item any
	}{{"AccessPoint", apItem}, {"Budget", ref("BudgetRecord")}} {
		page := object{"type": "object", "required": []string{"records"}, "properties": object{
			"records": array(item.item), "next_cursor": object{"type": "string"}, "scanned": object{"type": "integer", "minimum": 0},
		}, "description": "Continue while next_cursor is present, including an empty records page. scanned counts backend work, not total matches."}
		schemas[item.name+"Page"] = page
		schemas[item.name+"List"] = object{"oneOf": []any{array(item.item), ref(item.name + "Page")}}
	}
	filters, err := usageFilters(root)
	if err != nil {
		return nil, err
	}
	filterProperties := object{}
	for _, name := range filters {
		filterProperties[name] = querySchema(name)
	}
	filterProperties["tags"] = object{"type": "object", "additionalProperties": object{"type": "string"}, "description": "Encode each pair as tag.<key>=<value>."}
	schemas["UsageFilter"] = object{"type": "object", "additionalProperties": false, "properties": filterProperties}
	paths := object{}
	ids := map[string]bool{}
	for _, op := range operations {
		if ids[op.ID] {
			return nil, fmt.Errorf("duplicate operation ID %s", op.ID)
		}
		ids[op.ID] = true
		params := []any{}
		if strings.Contains(op.Path, "{id}") {
			params = append(params, object{"name": "id", "in": "path", "required": true, "schema": object{"type": "string", "minLength": 1}, "description": "One resource path segment; encode once, refuse traversal and nested path separators."})
		}
		if op.Method == "put" || op.Method == "delete" {
			params = append(params, object{"name": "If-Match", "in": "header", "required": op.Method == "delete", "schema": object{"type": "string", "pattern": "^(?:[0-9]+|\"[0-9]+\")$"}, "description": "Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409."})
		}
		query := append([]string{}, op.Query...)
		if op.ID == "queryUsageRecords" {
			query = append(append([]string{}, filters...), "limit", "cursor")
		}
		if op.ID == "summarizeUsage" {
			query = append(append([]string{}, filters...), "group_by", "by", "bucket", "merge_sources", "feedback")
		}
		for _, name := range query {
			params = append(params, object{"name": name, "in": "query", "schema": querySchema(name)})
		}
		responses := object{"default": object{"description": "Structured refusal; no success should be inferred from an unavailable dependency.", "content": object{"application/json": object{"schema": ref("APIError")}}}}
		status := "200"
		if op.Method == "delete" {
			status = "204"
		}
		response := object{"description": "Success"}
		if op.Response != "" {
			response["content"] = object{"application/json": object{"schema": ref(op.Response)}}
		}
		if op.ID == "getAccessPoint" || op.ID == "getBudget" {
			response["headers"] = object{"ETag": object{"schema": object{"type": "string"}, "description": "Quoted resource revision."}}
		}
		responses[status] = response
		entry := object{"operationId": op.ID, "responses": responses, "parameters": params,
			"x-aiplex-access": op.Access, "x-aiplex-tenant-scoped": true,
			"x-aiplex-clients": object{"go": op.Go, "python": op.Python, "typescript": op.TypeScript},
		}
		if op.Description != "" {
			entry["description"] = op.Description
		}
		if op.Request != "" {
			entry["requestBody"] = object{"required": true, "content": object{"application/json": object{"schema": ref(op.Request)}}}
		}
		if op.ID == "queryUsageRecords" || op.ID == "summarizeUsage" {
			entry["x-aiplex-query-prefixes"] = []string{"tag."}
		}
		if paths[op.Path] == nil {
			paths[op.Path] = object{}
		}
		paths[op.Path].(object)[op.Method] = entry
	}
	return object{"openapi": "3.1.0", "info": object{"title": "AIPlex control-plane contract", "version": "v1", "description": "Checked wire contract for access points, budgets, usage and errors. Runtime Go types and the reviewed operation manifest generate this artifact. It deliberately covers a declared subset of the API. Unknown usage/cost is never zero; money is an exact decimal or minor-unit string. Availability never authorizes an action."},
		"paths": paths, "components": object{"schemas": schemas, "securitySchemes": object{"bearerAuth": object{"type": "http", "scheme": "bearer"}}},
		"security": []object{{"bearerAuth": []string{}}},
	}, nil
}

func querySchema(name string) object {
	switch name {
	case "limit":
		return object{"type": "integer", "minimum": 1, "maximum": 1000, "default": 100}
	case "batch", "merge_sources", "feedback":
		return object{"type": "boolean"}
	case "request_id", "client_request_id", "parent_request_id", "trace_id":
		return object{"type": "string", "minLength": 1}
	default:
		return object{"type": "string"}
	}
}

func usageFilters(root string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, "internal/api/usage.go"), nil, 0)
	if err != nil {
		return nil, err
	}
	var found []string
	ast.Inspect(f, func(n ast.Node) bool {
		v, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range v.Names {
			if name.Name != "usageFilterParams" {
				continue
			}
			if i >= len(v.Values) {
				continue
			}
			lit, ok := v.Values[i].(*ast.CompositeLit)
			if !ok {
				continue
			}
			for _, elt := range lit.Elts {
				b, ok := elt.(*ast.BasicLit)
				if !ok {
					continue
				}
				value, e := strconv.Unquote(b.Value)
				if e == nil {
					found = append(found, value)
				}
			}
		}
		return true
	})
	if len(found) == 0 {
		return nil, fmt.Errorf("usageFilterParams not found; update the contract emitter for changed parser shape")
	}
	sort.Strings(found)
	return found, nil
}
