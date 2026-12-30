package hooks

// Route statuses of the coverage map. A status reports which phases have a
// mandatory hook configured (one that is not fail_open). It does not prove
// that any content was inspected.
const (
	RouteStatusNone               = "none"
	RouteStatusFailOpenOnly       = "fail_open_only"
	RouteStatusRequestOnly        = "request_only"
	RouteStatusResponseOnly       = "response_only"
	RouteStatusRequestAndResponse = "request_and_response"
	// RouteStatusUnknown is a route whose configuration could not be read. It
	// is never counted as covered.
	RouteStatusUnknown = "unknown"
)

// Route flags of the coverage map.
const (
	// RouteFlagStreamUninspected: a mandatory response hook applies to a model
	// route, but streamed responses pass through uninspected.
	RouteFlagStreamUninspected = "stream_uninspected"
	// RouteFlagAllowsUninspectable: a mandatory hook lets a body it cannot
	// inspect through.
	RouteFlagAllowsUninspectable = "allows_uninspectable"
)

// MaxRouteHooks bounds the hooks, and separately the shadow hooks, listed for
// one route.
const MaxRouteHooks = 32

// RoutesNotCovered names the traffic the coverage map does not list, so an
// empty or fully covered page is not read as "everything is inspected".
var RoutesNotCovered = []string{"a2a_agents", "skills", "websocket_sessions", "egress_callout_routes", "batch_and_file_content", "mcp_methods_other_than_tools_call", "access_point_memory"}

// RouteCoverage is the configured inspection of one route.
type RouteCoverage struct {
	Key string `json:"key"`
	Preview
	Model        string   `json:"model,omitempty"`
	Status       string   `json:"status"`
	Flags        []string `json:"flags"`
	OmittedHooks int      `json:"omitted_hooks,omitempty"`
	// OmittedShadowHooks counts the shadow hooks left out of ShadowHooks.
	OmittedShadowHooks int `json:"omitted_shadow_hooks,omitempty"`
}

// RoutesPage is one page of the coverage map, sorted by route key.
type RoutesPage struct {
	Routes      []RouteCoverage `json:"routes"`
	TotalRoutes int             `json:"total_routes"`
	NextCursor  string          `json:"next_cursor,omitempty"`
	NotCovered  []string        `json:"not_covered"`
}
