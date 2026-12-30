package api

import (
	"cmp"
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	defaultRoutesLimit = 100
	maxRoutesLimit     = 500
	// maxRoutesCursor bounds the encoded cursor.
	maxRoutesCursor = 1024
)

// InspectionRoutes serves one page of the coverage map, sorted by route key.
// It resolves each route with the preview resolver and keeps no state. Any
// store or policy load error refuses the whole answer.
func (h *ConnectedHandler) InspectionRoutes(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	limit, after, ok := routesPageQuery(r.URL.RawQuery)
	if !ok {
		Error(w, r, 400, "INVALID_INSPECTION_ROUTES", "limit is 1 to 500 and cursor is the next_cursor of an earlier page")
		return
	}
	unavailable := func() {
		Error(w, r, 503, "INSPECTION_UNAVAILABLE", "inspection configuration is unavailable")
	}
	if h.Store == nil {
		unavailable()
		return
	}
	routes, err := h.inspectionRoutes(r.Context(), tenant)
	if err != nil {
		unavailable()
		return
	}
	policies, err := h.hookPolicies(r.Context(), tenant)
	if err != nil {
		unavailable()
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, 200, routesPage(routes, policies, limit, after))
}

// routesPageQuery reads limit and cursor. No other key is accepted, so a
// caller cannot believe it filtered or chose a tenant.
func routesPageQuery(raw string) (limit int, after string, ok bool) {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return 0, "", false
	}
	limit = defaultRoutesLimit
	for key, values := range q {
		if len(values) != 1 || values[0] == "" {
			return 0, "", false
		}
		switch key {
		case "limit":
			limit, err = strconv.Atoi(values[0])
			if err != nil || limit < 1 || limit > maxRoutesLimit {
				return 0, "", false
			}
		case "cursor":
			if len(values[0]) > maxRoutesCursor {
				return 0, "", false
			}
			decoded, err := base64.RawURLEncoding.DecodeString(values[0])
			if err != nil {
				return 0, "", false
			}
			after = string(decoded)
		default:
			return 0, "", false
		}
	}
	return limit, after, true
}

// routesPage resolves the routes whose keys follow after, at most limit.
func routesPage(routes []routeTarget, policies []hooks.Policy, limit int, after string) hooks.RoutesPage {
	slices.SortFunc(routes, func(a, b routeTarget) int { return cmp.Compare(a.key, b.key) })
	page := hooks.RoutesPage{Routes: []hooks.RouteCoverage{}, TotalRoutes: len(routes), NotCovered: hooks.RoutesNotCovered}
	for _, route := range routes {
		if route.key <= after {
			continue
		}
		if len(page.Routes) == limit {
			page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(page.Routes[limit-1].Key))
			break
		}
		page.Routes = append(page.Routes, routeCoverage(route, policies))
	}
	return page
}

// routeCoverage classifies over all hooks, then bounds the hooks it lists.
func routeCoverage(route routeTarget, policies []hooks.Policy) hooks.RouteCoverage {
	out := hooks.RouteCoverage{Key: route.key, Model: route.model}
	if route.unknown {
		out.Preview = hooks.Preview{AccessPoint: route.target.AccessPointID, AccessPointRevision: route.revision, Hooks: []hooks.PreviewHook{}}
		out.Status, out.Flags = hooks.RouteStatusUnknown, []string{}
		return out
	}
	out.Preview = hooks.PreviewTarget(policies, route.target)
	out.AccessPointRevision = route.revision
	out.Status, out.Flags = classifyRoute(out.Preview)
	if len(out.Hooks) > hooks.MaxRouteHooks {
		out.OmittedHooks = len(out.Hooks) - hooks.MaxRouteHooks
		out.Hooks = out.Hooks[:hooks.MaxRouteHooks]
	}
	if len(out.ShadowHooks) > hooks.MaxRouteHooks {
		out.OmittedShadowHooks = len(out.ShadowHooks) - hooks.MaxRouteHooks
		out.ShadowHooks = out.ShadowHooks[:hooks.MaxRouteHooks]
	}
	return out
}

// routeTarget is one route of the coverage map before its hooks are resolved.
type routeTarget struct {
	key    string
	model  string
	target hooks.Target
	// revision is the access point's revision; zero for a direct route.
	revision uint64
	// unknown marks an access point that does not decode: its routes cannot be
	// enumerated, so it is listed once and never counted as covered.
	unknown bool
}

// inspectionRoutes lists every stored model surface and tool connection
// (direct), and every model and tool connection of every access point. Any
// store error is returned: a partial list would read as a complete one.
func (h *ConnectedHandler) inspectionRoutes(ctx context.Context, tenant string) ([]routeTarget, error) {
	surfaces, err := h.tenantRecords(ctx, tenant, "model-surface")
	if err != nil {
		return nil, err
	}
	connections, err := h.tenantRecords(ctx, tenant, "tool-connection")
	if err != nil {
		return nil, err
	}
	points, err := h.tenantRecords(ctx, tenant, AccessPointKind)
	if err != nil {
		return nil, err
	}
	routes := []routeTarget{}
	for _, record := range surfaces {
		routes = append(routes, routeTarget{key: "surface/" + record.ID,
			target: hooks.Target{Plane: hooks.PlaneModels, ModelSurface: record.ID}})
	}
	for _, record := range connections {
		routes = append(routes, routeTarget{key: "connection/" + record.ID,
			target: hooks.Target{Plane: hooks.PlaneTools, ToolConnection: record.ID}})
	}
	for _, record := range points {
		routes = append(routes, accessPointRoutes(record)...)
	}
	return routes, nil
}

// tenantRecords lists one kind, dropping any record outside the tenant or kind.
func (h *ConnectedHandler) tenantRecords(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	records, err := h.Store.List(ctx, tenant, kind)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(records), func(r resources.Record) bool {
		return r.TenantID != tenant || r.Kind != kind
	}), nil
}

// accessPointRoutes lists the model and tool routes of one stored access point.
// A repeated model name or connection is one route; the first entry wins, as it
// does in PreviewInspection.
func accessPointRoutes(record resources.Record) []routeTarget {
	// A valid id is unchanged by the escape. An invalid one cannot then take
	// the key of another access point's route.
	prefix := "access_point/" + url.PathEscape(record.ID)
	ap, err := decodeAccessPoint(record.ID, record.Spec)
	if err != nil {
		return []routeTarget{{key: prefix, target: hooks.Target{AccessPointID: record.ID}, revision: record.Revision, unknown: true}}
	}
	routes := []routeTarget{}
	seen := map[string]bool{}
	add := func(route routeTarget) {
		if !seen[route.key] {
			seen[route.key] = true
			route.revision = record.Revision
			routes = append(routes, route)
		}
	}
	for _, entry := range ap.Models {
		target := hooks.Target{Plane: hooks.PlaneModels, AccessPointID: ap.ID}
		for _, backend := range entry.allBackends() {
			if !slices.Contains(target.ModelSurfaces, backend.SurfaceRef) {
				target.ModelSurfaces = append(target.ModelSurfaces, backend.SurfaceRef)
			}
		}
		add(routeTarget{key: prefix + "/model/" + entry.Name, model: entry.Name, target: target})
	}
	for _, tool := range ap.Tools {
		add(routeTarget{key: prefix + "/connection/" + tool.ConnectionRef,
			target: hooks.Target{Plane: hooks.PlaneTools, AccessPointID: ap.ID, ToolConnection: tool.ConnectionRef}})
	}
	return routes
}

// classifyRoute reports what is configured for a resolved route, over all of
// its hooks. A fail_open hook is not mandatory.
func classifyRoute(p hooks.Preview) (status string, flags []string) {
	var request, response, allows bool
	for _, hook := range p.Hooks {
		if hook.FailOpen {
			continue
		}
		request = request || slices.Contains(hook.Phases, hooks.PhaseRequest)
		response = response || slices.Contains(hook.Phases, hooks.PhaseResponse)
		allows = allows || hook.OnUninspectable == "allow"
	}
	switch {
	case len(p.Hooks) == 0:
		status = hooks.RouteStatusNone
	case request && response:
		status = hooks.RouteStatusRequestAndResponse
	case request:
		status = hooks.RouteStatusRequestOnly
	case response:
		status = hooks.RouteStatusResponseOnly
	default:
		status = hooks.RouteStatusFailOpenOnly
	}
	flags = []string{}
	if response && p.Plane == hooks.PlaneModels && p.Streaming == hooks.StreamingPassthrough {
		flags = append(flags, hooks.RouteFlagStreamUninspected)
	}
	if allows {
		flags = append(flags, hooks.RouteFlagAllowsUninspectable)
	}
	return status, flags
}
