package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// routesServer serves the pages keyed by the cursor query and records every
// inspection request as path?query. It also answers the module check that
// guards the command.
func routesServer(t *testing.T, pages map[string]hooks.RoutesPage) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/modules" {
			_ = json.NewEncoder(w).Encode([]aiplex.ModuleDescriptor{{Name: "inspectionplex", ContractVersion: "v1"}})
			return
		}
		mu.Lock()
		seen = append(seen, r.URL.RequestURI())
		mu.Unlock()
		if r.URL.Path == "/api/v1/inspection/coverage" {
			_ = json.NewEncoder(w).Encode(hooks.CoverageCatalog{Wires: []hooks.WireCoverage{{Wire: "openai-chat"}}})
			return
		}
		page, ok := pages[r.URL.Query().Get("cursor")]
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func testRoute(key, status string) hooks.RouteCoverage {
	return hooks.RouteCoverage{Key: key, Status: status, Flags: []string{}}
}

func TestInspectionCoverageRoutes(t *testing.T) {
	first := testRoute("surface/a", hooks.RouteStatusNone)
	full := testRoute("surface/f", hooks.RouteStatusRequestAndResponse)
	full.Hooks = []hooks.PreviewHook{{Name: "armor"}, {Name: "dlp"}}
	full.OmittedHooks = 8
	full.Streaming = "buffer"
	full.Flags = []string{hooks.RouteFlagAllowsUninspectable}
	url, requests := routesServer(t, map[string]hooks.RoutesPage{
		"": {Routes: []hooks.RouteCoverage{first, testRoute("surface/b", hooks.RouteStatusFailOpenOnly), testRoute("surface/c", hooks.RouteStatusRequestOnly)},
			TotalRoutes: 6, NextCursor: "p2", NotCovered: hooks.RoutesNotCovered},
		"p2": {Routes: []hooks.RouteCoverage{testRoute("surface/d", hooks.RouteStatusResponseOnly), testRoute("surface/e", hooks.RouteStatusUnknown), full},
			TotalRoutes: 6, NotCovered: hooks.RoutesNotCovered},
	})
	out, code := runFleet(t, "", fleetFlags(url, "inspection", "coverage", "--routes")...)
	for _, want := range []string{"ROUTE", "surface/a", "surface/f", "armor, dlp, +8 more", "buffer", "allows_uninspectable",
		"5 of 6 routes have no mandatory request and response hook\n",
		"Not listed here: " + strings.Join(hooks.RoutesNotCovered, ", ") + "\n"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("code %d, missing %q:\n%s", code, want, out)
		}
	}
	if got := requests(); len(got) != 2 || got[0] != "/api/v1/inspection/routes?limit=500" || got[1] != "/api/v1/inspection/routes?cursor=p2&limit=500" {
		t.Fatalf("requests %q", got)
	}

	out, code = runFleet(t, "", fleetFlags(url, "-o", "json", "inspection", "coverage", "--routes")...)
	var merged hooks.RoutesPage
	if err := json.Unmarshal([]byte(out), &merged); code != 0 || err != nil || len(merged.Routes) != 6 || merged.NextCursor != "" || len(merged.NotCovered) != len(hooks.RoutesNotCovered) {
		t.Fatalf("json %d %v:\n%s", code, err, out)
	}
}

func TestInspectionCoverageRoutesNeverPrintsPartial(t *testing.T) {
	page := func(next string) hooks.RoutesPage {
		return hooks.RoutesPage{Routes: []hooks.RouteCoverage{testRoute("surface/a", hooks.RouteStatusNone)}, TotalRoutes: 9, NextCursor: next}
	}
	for name, tc := range map[string]struct {
		pages map[string]hooks.RoutesPage
		want  string
	}{
		"repeated cursor": {map[string]hooks.RoutesPage{"": page("x"), "x": page("x")}, "repeated a page cursor"},
		"failing page":    {map[string]hooks.RoutesPage{"": page("gone")}, "list inspection routes"},
	} {
		url, _ := routesServer(t, tc.pages)
		out, code := runFleet(t, "", fleetFlags(url, "inspection", "coverage", "--routes")...)
		if code == 0 || !strings.Contains(out, tc.want) || strings.Contains(out, "surface/a") {
			t.Fatalf("%s: code %d:\n%s", name, code, out)
		}
	}
}

func TestInspectionCoverageWithoutRoutes(t *testing.T) {
	url, requests := routesServer(t, nil)
	out, code := runFleet(t, "", fleetFlags(url, "inspection", "coverage")...)
	if got := requests(); code != 0 || !strings.Contains(out, "openai-chat") || len(got) != 1 || got[0] != "/api/v1/inspection/coverage" {
		t.Fatalf("code %d, requests %q:\n%s", code, got, out)
	}
}
