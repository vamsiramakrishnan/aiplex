package api

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// strictRecords are the stored records that every release decodes strictly.
var strictRecords = map[string]reflect.Type{
	"access-point":               reflect.TypeFor[AccessPoint](),
	"access-policy":              reflect.TypeFor[accesspolicy.Policy](),
	"budget":                     reflect.TypeFor[budgets.Budget](),
	"budget-adjustment":          reflect.TypeFor[budgets.Adjustment](),
	"budget-bulk-adjustment-run": reflect.TypeFor[budgets.BulkAdjustmentRun](),
	"contract-discount":          reflect.TypeFor[pricecatalog.ContractDiscount](),
	"hook-policy":                reflect.TypeFor[hooks.Policy](),
	"licensed-seat":              reflect.TypeFor[usageledger.LicensedSeat](),
	"model-price":                reflect.TypeFor[usageledger.Price](),
	"top-up-request":             reflect.TypeFor[budgets.TopUpRequest](),
}

// A release refuses a record that holds a field it does not know. While two
// releases share a database, and after a rollback, one such budget or policy
// makes the older release refuse every call of the tenant. So a new field has
// to be announced with the release that adds it, and no field may go away.
func TestStoredFieldsAreAnnounced(t *testing.T) {
	list, err := os.ReadFile("testdata/stored_fields.txt")
	if err != nil {
		t.Fatal(err)
	}
	guide, err := os.ReadFile("../../docs/compatibility.md")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]string{} // "<kind> <path>" to the release that added it
	for line := range strings.Lines(string(list)) {
		if f := strings.Fields(line); len(f) >= 2 && f[0] != "#" {
			listed[f[0]+" "+f[1]] = strings.Join(f[2:], "")
		}
	}
	for kind, typ := range strictRecords {
		for _, path := range storedPaths(typ, "", nil) {
			field := kind + " " + path
			release, ok := listed[field]
			if !ok {
				t.Errorf("%s is new. Add it to testdata/stored_fields.txt with the release that adds it, and to docs/compatibility.md", field)
			}
			if release != "" && !strings.Contains(string(guide), "`"+path[strings.LastIndex(path, ".")+1:]+"`") {
				t.Errorf("docs/compatibility.md does not say that %s adds %s", release, field)
			}
			delete(listed, field)
		}
	}
	for field := range listed {
		t.Errorf("%s is gone. Records that hold it can no longer be read", field)
	}
}

// storedPaths lists the JSON fields of t and of everything it holds.
func storedPaths(t reflect.Type, prefix string, within []reflect.Type) []string {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || reflect.PointerTo(t).Implements(reflect.TypeFor[json.Unmarshaler]()) || slices.Contains(within, t) {
		return nil
	}
	within = append(slices.Clone(within), t)
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case f.Anonymous && name == "":
			out = append(out, storedPaths(f.Type, prefix, within)...)
			continue
		case !f.IsExported() || name == "-":
			continue
		case name == "":
			name = f.Name
		}
		out = append(out, prefix+name)
		out = append(out, storedPaths(f.Type, prefix+name+".", within)...)
	}
	return out
}
