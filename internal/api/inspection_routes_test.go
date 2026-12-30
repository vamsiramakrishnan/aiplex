package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
)

// routeListStore fails List for one kind, and adds records of another tenant
// and another kind to every list, as a faulty store might.
type routeListStore struct {
	resources.Store
	failKind string
}

func (s routeListStore) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	if kind == s.failKind {
		return nil, errors.New("store down")
	}
	records, err := s.Store.List(ctx, tenant, kind)
	return append(records,
		resources.Record{TenantID: "other", Kind: kind, ID: "foreign", Spec: json.RawMessage(`{}`)},
		resources.Record{TenantID: tenant, Kind: "something-else", ID: "stray", Spec: json.RawMessage(`{}`)}), err
}

func TestInspectionRoutesEnumeratesAll(t *testing.T) {
	f := newAPFixture(t)
	f.put(AccessPointKind, "fallback", AccessPoint{ID: "fallback", CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{{Name: "routed", Backends: []routing.Backend{
			{SurfaceRef: "genai", NativeModel: "a"}, {SurfaceRef: "chat", NativeModel: "b"}, {SurfaceRef: "genai", NativeModel: "c"}}}}})
	f.put(AccessPointKind, "bad", json.RawMessage(`{"id":"bad","extra":1}`))
	f.h.Store = routeListStore{Store: f.store}

	routes, err := f.h.inspectionRoutes(context.Background(), "tenant")
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]routeTarget{}
	keys := []string{}
	for _, route := range routes {
		byKey[route.key] = route
		keys = append(keys, route.key)
	}
	slices.Sort(keys)
	want := []string{
		"access_point/bad",
		"access_point/fallback/model/routed",
		"access_point/ide/connection/broken", "access_point/ide/connection/github", "access_point/ide/connection/search",
		"access_point/ide/model/chat-model", "access_point/ide/model/claude", "access_point/ide/model/gemini-pro", "access_point/ide/model/provider-error",
		"connection/broken", "connection/github", "connection/search",
		"surface/chat", "surface/claude", "surface/genai",
	}
	if !slices.Equal(keys, want) {
		t.Fatalf("keys = %v\nwant %v", keys, want)
	}
	routed := byKey["access_point/fallback/model/routed"]
	if routed.model != "routed" || routed.revision == 0 || routed.target.AccessPointID != "fallback" || routed.target.Plane != hooks.PlaneModels || !slices.Equal(routed.target.ModelSurfaces, []string{"genai", "chat"}) {
		t.Errorf("routed model: %+v", routed)
	}
	tool := byKey["access_point/ide/connection/github"].target
	if tool.Plane != hooks.PlaneTools || tool.AccessPointID != "ide" || tool.ToolConnection != "github" {
		t.Errorf("access point connection: %+v", tool)
	}
	if got := byKey["surface/genai"].target; got.Plane != hooks.PlaneModels || got.ModelSurface != "genai" || got.AccessPointID != "" {
		t.Errorf("direct surface: %+v", got)
	}
	if got := byKey["connection/github"].target; got.Plane != hooks.PlaneTools || got.ToolConnection != "github" || got.AccessPointID != "" {
		t.Errorf("direct connection: %+v", got)
	}
	for key, route := range byKey {
		if route.unknown != (key == "access_point/bad") {
			t.Errorf("%s unknown = %v", key, route.unknown)
		}
	}

	for _, kind := range []string{"model-surface", "tool-connection", AccessPointKind} {
		f.h.Store = routeListStore{Store: f.store, failKind: kind}
		if routes, err := f.h.inspectionRoutes(context.Background(), "tenant"); err == nil || routes != nil {
			t.Errorf("failing %s list: routes %v, err %v", kind, routes, err)
		}
	}
}

func TestInspectionRouteStatus(t *testing.T) {
	both := []string{hooks.PhaseRequest, hooks.PhaseResponse}
	request, response := both[:1], both[1:]
	hook := func(phases []string, failOpen bool, onUninspectable string) hooks.PreviewHook {
		return hooks.PreviewHook{Phases: phases, FailOpen: failOpen, OnUninspectable: onUninspectable}
	}
	pass, deny := hooks.StreamingPassthrough, hooks.StreamingDeny
	cases := []struct {
		name, plane, streaming string
		hooks                  []hooks.PreviewHook
		status                 string
		flags                  []string
	}{
		{"no hooks", hooks.PlaneModels, pass, nil, "none", nil},
		{"fail open only", hooks.PlaneModels, deny, []hooks.PreviewHook{hook(both, true, "allow")}, "fail_open_only", nil},
		{"request only", hooks.PlaneModels, pass, []hooks.PreviewHook{hook(request, false, "deny")}, "request_only", nil},
		{"fail open request, mandatory response", hooks.PlaneModels, deny, []hooks.PreviewHook{hook(request, true, "deny"), hook(response, false, "deny")}, "response_only", nil},
		{"two hooks cover both", hooks.PlaneModels, deny, []hooks.PreviewHook{hook(request, false, "deny"), hook(response, false, "deny")}, "request_and_response", nil},
		{"passthrough with mandatory response", hooks.PlaneModels, pass, []hooks.PreviewHook{hook(both, false, "deny")}, "request_and_response", []string{"stream_uninspected"}},
		{"passthrough with fail open response", hooks.PlaneModels, pass, []hooks.PreviewHook{hook(request, false, "deny"), hook(response, true, "deny")}, "request_only", nil},
		{"tools have no stream flag", hooks.PlaneTools, pass, []hooks.PreviewHook{hook(response, false, "deny")}, "response_only", nil},
		{"both flags", hooks.PlaneModels, pass, []hooks.PreviewHook{hook(response, false, "allow")}, "response_only", []string{"stream_uninspected", "allows_uninspectable"}},
	}
	for _, c := range cases {
		status, flags := classifyRoute(hooks.Preview{Plane: c.plane, Streaming: c.streaming, Hooks: c.hooks})
		if status != c.status || flags == nil || !slices.Equal(flags, c.flags) {
			t.Errorf("%s: %q %#v, want %q %v", c.name, status, flags, c.status, c.flags)
		}
	}
}

func getRoutes(f *apFixture, query string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.h.InspectionRoutes(w, httptest.NewRequest(http.MethodGet, "/api/v1/inspection/routes?"+query, nil))
	return w
}

func routesPageOf(t *testing.T, f *apFixture, query string) hooks.RoutesPage {
	t.Helper()
	w := getRoutes(f, query)
	var page hooks.RoutesPage
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &page) != nil {
		t.Fatalf("%q: %d %s", query, w.Code, w.Body.String())
	}
	if !slices.Equal(page.NotCovered, hooks.RoutesNotCovered) {
		t.Fatalf("%q: not_covered = %v", query, page.NotCovered)
	}
	return page
}

func TestInspectionRoutesPagination(t *testing.T) {
	f := newAPFixture(t)
	f.put(AccessPointKind, "bad", json.RawMessage(`{"id":"bad","extra":1}`))
	all := routesPageOf(t, f, "")
	if all.TotalRoutes < 3 || len(all.Routes) != all.TotalRoutes || all.NextCursor != "" {
		t.Fatalf("full page: total %d, %d routes, cursor %q", all.TotalRoutes, len(all.Routes), all.NextCursor)
	}
	want := []string{}
	for _, route := range all.Routes {
		want = append(want, route.Key)
		unknown := route.Key == "access_point/bad"
		if unknown != (route.Status == hooks.RouteStatusUnknown) || route.Flags == nil || route.Hooks == nil {
			t.Errorf("route %+v", route)
		}
	}
	if !slices.IsSorted(want) {
		t.Errorf("unsorted: %v", want)
	}

	got, query := []string{}, "limit=2"
	for range want {
		page := routesPageOf(t, f, query)
		if page.TotalRoutes != all.TotalRoutes || len(page.Routes) > 2 {
			t.Fatalf("page %q: total %d, %d routes", query, page.TotalRoutes, len(page.Routes))
		}
		for _, route := range page.Routes {
			got = append(got, route.Key)
		}
		if page.NextCursor == "" {
			break
		}
		query = "limit=2&cursor=" + page.NextCursor
	}
	if !slices.Equal(got, want) {
		t.Errorf("walk = %v\nwant %v", got, want)
	}

	cursor := base64.RawURLEncoding.EncodeToString([]byte("surface/"))
	for _, query := range []string{"limit=0", "limit=501", "limit=x", "limit=", "limit=1&limit=2", "offset=1", "tenant=other",
		"cursor=%21%21", "cursor=" + strings.Repeat("a", 2000), "cursor=" + cursor + "&cursor=" + cursor, "limit=%zz"} {
		if w := getRoutes(f, query); w.Code != 400 || !strings.Contains(w.Body.String(), "INVALID_INSPECTION_ROUTES") {
			t.Errorf("%.40q: %d %s", query, w.Code, w.Body.String())
		}
	}
	routesPageOf(t, f, "limit=500")

	// A cursor that names no route, such as a deleted one, starts after it.
	for _, key := range []string{"connection/zzz-missing", want[0] + "~"} {
		rest := []string{}
		for _, k := range want {
			if k > key {
				rest = append(rest, k)
			}
		}
		page := routesPageOf(t, f, "cursor="+base64.RawURLEncoding.EncodeToString([]byte(key)))
		keys := []string{}
		for _, route := range page.Routes {
			keys = append(keys, route.Key)
		}
		if len(rest) == 0 || len(rest) == len(want) || !slices.Equal(keys, rest) {
			t.Errorf("cursor %q: %v\nwant %v", key, keys, rest)
		}
	}

	f.tenant = "empty"
	if page := routesPageOf(t, f, ""); page.TotalRoutes != 0 || page.Routes == nil || len(page.Routes) != 0 {
		t.Errorf("empty tenant: %+v", page)
	}
}

func TestInspectionRoutesUnavailable(t *testing.T) {
	refused := func(f *apFixture, name string) {
		t.Helper()
		w := getRoutes(f, "")
		if w.Code != 503 || !strings.Contains(w.Body.String(), "INSPECTION_UNAVAILABLE") || strings.Contains(w.Body.String(), `"routes"`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	f := newAPFixture(t)
	f.put(HookPolicyKind, "broken", json.RawMessage(`{"id":"broken"}`))
	refused(f, "invalid hook policy")

	f = newAPFixture(t)
	f.h.Store = routeListStore{Store: f.store, failKind: "model-surface"}
	refused(f, "failing list")
	f.h.Store = nil
	refused(f, "no store")
}

func TestInspectionRoutesBoundsListedHooks(t *testing.T) {
	f := newAPFixture(t)
	// 32 request hooks, then 8 response hooks that the listing omits.
	for _, p := range []struct {
		id, phase string
		n         int
	}{{"a", hooks.PhaseRequest, 16}, {"b", hooks.PhaseRequest, 16}, {"c", hooks.PhaseResponse, 8}} {
		policy := hooks.Policy{ID: p.id, Scope: hooks.Scope{Kind: hooks.ScopeTenant}}
		for i := range p.n {
			policy.Hooks = append(policy.Hooks, hooks.Hook{ID: fmt.Sprintf("h%d", i), Type: hooks.TypeSizeLimit,
				Phases: []string{p.phase}, SizeLimit: &hooks.SizeLimitConfig{MaxChars: 10}})
		}
		f.put(HookPolicyKind, p.id, policy)
	}
	for _, route := range routesPageOf(t, f, "").Routes {
		if len(route.Hooks) != hooks.MaxRouteHooks || route.OmittedHooks != 8 || route.Status != hooks.RouteStatusRequestAndResponse {
			t.Errorf("%s: %d hooks, %d omitted, %s", route.Key, len(route.Hooks), route.OmittedHooks, route.Status)
		}
	}
}

func TestInspectionRoutesBoundsListedShadowHooks(t *testing.T) {
	f := newAPFixture(t)
	// 40 shadow request hooks: 32 are listed, and they never count as coverage.
	for id, n := range map[string]int{"s1": 16, "s2": 16, "s3": 8} {
		policy := hooks.Policy{ID: id, Mode: hooks.ModeShadow, Scope: hooks.Scope{Kind: hooks.ScopeTenant}}
		for i := range n {
			policy.Hooks = append(policy.Hooks, hooks.Hook{ID: fmt.Sprintf("h%d", i), Type: hooks.TypeSizeLimit,
				Phases: []string{hooks.PhaseRequest}, SizeLimit: &hooks.SizeLimitConfig{MaxChars: 10}})
		}
		f.put(HookPolicyKind, id, policy)
	}
	routes := routesPageOf(t, f, "").Routes
	if len(routes) == 0 {
		t.Fatal("no routes")
	}
	for _, route := range routes {
		if len(route.ShadowHooks) != hooks.MaxRouteHooks || route.OmittedShadowHooks != 8 || len(route.Hooks) != 0 || route.OmittedHooks != 0 {
			t.Errorf("%s: %d shadow hooks, %d omitted, %d hooks", route.Key, len(route.ShadowHooks), route.OmittedShadowHooks, len(route.Hooks))
		}
		if route.Status == hooks.RouteStatusRequestOnly || route.Status == hooks.RouteStatusRequestAndResponse {
			t.Errorf("%s: shadow hooks counted as coverage: %s", route.Key, route.Status)
		}
	}
}
