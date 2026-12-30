package api

import (
	"errors"
	"net/http"
	"net/url"
	"slices"

	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// PreviewInspection resolves a real tenant target with the same resolver that
// the gateway uses. It neither acquires scanner credentials nor dispatches.
func (h *ConnectedHandler) PreviewInspection(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	bad := func() {
		Error(w, r, 400, "INVALID_INSPECTION_TARGET", "choose a surface, a connection, an access point and exposed model, or an access point and connection")
	}
	if err != nil {
		bad()
		return
	}
	for key, values := range q {
		if !slices.Contains([]string{"surface", "connection", "access_point", "model"}, key) || len(values) != 1 || values[0] == "" || len(values[0]) > 256 {
			bad()
			return
		}
	}
	ap, model, surface, connection := q.Get("access_point"), q.Get("model"), q.Get("surface"), q.Get("connection")
	target := hooks.Target{AccessPointID: ap}
	switch {
	case surface != "" && connection == "" && model == "" && ap == "":
		target.Plane, target.ModelSurface = hooks.PlaneModels, surface
	case connection != "" && surface == "" && model == "":
		target.Plane, target.ToolConnection = hooks.PlaneTools, connection
	case ap != "" && model != "" && surface == "" && connection == "":
		target.Plane = hooks.PlaneModels
	default:
		bad()
		return
	}
	if h.Store == nil {
		Error(w, r, 503, "INSPECTION_UNAVAILABLE", "inspection configuration is unavailable")
		return
	}
	var revision uint64
	if ap != "" {
		rec, point, err := h.loadAccessPointRecord(r.Context(), tenant, ap)
		if err != nil {
			accessPointLoadError(w, r, err, func(err error) bool { return errors.Is(err, resources.ErrNotFound) })
			return
		}
		revision = rec.Revision
		if model != "" {
			for _, entry := range point.Models {
				if entry.Name == model {
					for _, backend := range entry.allBackends() {
						if !slices.Contains(target.ModelSurfaces, backend.SurfaceRef) {
							target.ModelSurfaces = append(target.ModelSurfaces, backend.SurfaceRef)
						}
					}
					break
				}
			}
			if len(target.ModelSurfaces) == 0 {
				Error(w, r, 404, "NOT_FOUND", "model is unavailable on this access point")
				return
			}
		} else if !slices.ContainsFunc(point.Tools, func(t AccessPointTool) bool { return t.ConnectionRef == connection }) {
			Error(w, r, 404, "NOT_FOUND", "connection is unavailable on this access point")
			return
		}
	}
	kind, id := "model-surface", surface
	if connection != "" {
		kind, id = "tool-connection", connection
	}
	if id != "" {
		if _, err := h.Store.Get(r.Context(), tenant, kind, id); err != nil {
			resourceError(w, r, err)
			return
		}
	}
	policies, err := h.hookPolicies(r.Context(), tenant)
	if err != nil {
		Error(w, r, 503, "INSPECTION_UNAVAILABLE", "inspection configuration is unavailable")
		return
	}
	view := hooks.PreviewTarget(policies, target)
	view.AccessPointRevision = revision
	if enforcingView(w, r) {
		view.ShadowHooks = nil
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, 200, view)
}
