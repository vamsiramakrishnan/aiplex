package api

import (
	"context"
	"errors"
	"net/http"
	"sort"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/pagination"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// AccessPointCallerView is what a caller without an operator role may read
// about an access point that admits it: enough to connect, nothing about who
// else may call it or what it is built from.
type AccessPointCallerView struct {
	ID          string                      `json:"id"`
	DisplayName string                      `json:"display_name,omitempty"`
	Endpoints   []AccessPointCallerEndpoint `json:"endpoints"`
}

// AccessPointCallerEndpoint is one client-facing URL of an access point.
type AccessPointCallerEndpoint struct {
	Kind string `json:"kind"`
	URL  string `json:"url"`
}

func (h *ConnectedHandler) accessPointCallerView(ap AccessPoint) AccessPointCallerView {
	base := h.publicBase() + "/ap/" + ap.ID
	view := AccessPointCallerView{ID: ap.ID, DisplayName: ap.DisplayName, Endpoints: []AccessPointCallerEndpoint{}}
	if len(ap.Models) > 0 {
		view.Endpoints = append(view.Endpoints, AccessPointCallerEndpoint{Kind: "models", URL: base + "/v1/models"})
	}
	if len(ap.Tools) > 0 && h.moduleEnabled("mcplex") {
		view.Endpoints = append(view.Endpoints,
			AccessPointCallerEndpoint{Kind: "mcp", URL: h.publicBase() + accessPointResourcePath(ap.ID, "")},
			AccessPointCallerEndpoint{Kind: "mcp_catalog", URL: base + "/v0.1/servers"})
	}
	if len(ap.Skills) > 0 && h.moduleEnabled("skillsplex") {
		view.Endpoints = append(view.Endpoints, AccessPointCallerEndpoint{Kind: "skills", URL: base + "/skills"})
	}
	if len(ap.Agents) > 0 && h.moduleEnabled("a2aplex") {
		view.Endpoints = append(view.Endpoints, AccessPointCallerEndpoint{Kind: "agents", URL: base + "/agents"})
	}
	return view
}

// accessPointReads serves GET /api/v1/access-points[/{id}]. Admins and
// deployers read the revisioned resource. Every other verified caller reads
// only the access points that admit it, as AccessPointCallerView; one that
// does not admit the caller answers exactly like a missing one.
func (h *ConnectedHandler) accessPointReads(resource http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if privilegedOrDevelopment(r, h.Development, models.RoleAdmin, models.RoleDeployer) {
			resource(w, r)
			return
		}
		tenant, ok := h.tenant(w, r)
		if !ok {
			return
		}
		identity := GetWIFIdentity(r.Context())
		if identity == nil || identity.PrincipalID == "" {
			Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
			return
		}
		caller, err := h.resolveAccessPointCaller(r.Context(), tenant, identity)
		if err != nil {
			Error(w, r, http.StatusServiceUnavailable, "CALLER_UNAVAILABLE", "caller resolution is unavailable")
			return
		}
		if id := idParam(r); id != "" {
			_, ap, err := h.loadAccessPointRecord(r.Context(), tenant, id)
			if err == nil && ap.admits(identity, caller) {
				JSON(w, http.StatusOK, h.accessPointCallerView(ap))
				return
			}
			if err != nil && !errors.Is(err, resources.ErrNotFound) && !errors.Is(err, errAccessPointRecordInvalid) {
				Error(w, r, http.StatusServiceUnavailable, "ACCESS_POINT_UNAVAILABLE", "access point configuration is unavailable")
				return
			}
			resourceError(w, r, resources.ErrNotFound)
			return
		}
		q, paged, ok := resourcePageQuery(w, r)
		if !ok {
			return
		}
		if paged {
			if _, _, err := resources.NormalizeQuery(tenant, AccessPointKind, q); err != nil {
				Error(w, r, 400, "INVALID_PAGE", "invalid resource cursor")
				return
			}
			page, err := h.visibleAccessPointPage(r, tenant, identity, caller, q)
			if err != nil {
				Error(w, r, 503, "ACCESS_POINT_PAGE_UNAVAILABLE", "visible access points could not be completely paged")
				return
			}
			JSON(w, http.StatusOK, page)
			return
		}
		records, err := h.Store.List(r.Context(), tenant, AccessPointKind)
		if err != nil {
			resourceError(w, r, err)
			return
		}
		views := []AccessPointCallerView{}
		for _, record := range records {
			if record.TenantID != tenant || record.Kind != AccessPointKind {
				continue
			}
			ap, err := decodeAccessPoint(record.ID, record.Spec)
			if err != nil || !ap.admits(identity, caller) {
				continue
			}
			views = append(views, h.accessPointCallerView(ap))
		}
		sort.Slice(views, func(i, j int) bool { return views[i].ID < views[j].ID })
		JSON(w, http.StatusOK, views)
	}
}

// A caller continuation names only a visible, returned ID. Raw backend cursors
// and scan counts would expose identifiers or cardinality of denied resources.
func (h *ConnectedHandler) visibleAccessPointPage(r *http.Request, tenant string, identity *models.WIFIdentity, caller accessPointCaller, q resources.Query) (pagination.Page[AccessPointCallerView], error) {
	limit, _, err := resources.NormalizeQuery(tenant, AccessPointKind, q)
	if err != nil {
		return pagination.Page[AccessPointCallerView]{}, err
	}
	out := pagination.Page[AccessPointCallerView]{Records: []AccessPointCallerView{}}
	full := errors.New("visible page full")
	result, err := pagination.Walk(r.Context(), q.Cursor, pagination.Limits{PageSize: resources.MaxLimit, MaxPages: 20, MaxRecords: 10000, MaxScanned: 10000}, func(ctx context.Context, cursor string, size int) (resources.Page, error) {
		return resources.ListPage(ctx, h.Store, tenant, AccessPointKind, resources.Query{Limit: size, Cursor: cursor})
	}, func(ctx context.Context, records []resources.Record) error {
		for _, record := range records {
			if record.TenantID != tenant || record.Kind != AccessPointKind {
				return errors.New("access point namespace mismatch")
			}
			ap, err := decodeAccessPoint(record.ID, record.Spec)
			if err != nil || !ap.admits(identity, caller) {
				continue
			}
			if len(out.Records) == limit {
				return full
			}
			out.Records = append(out.Records, h.accessPointCallerView(ap))
		}
		return nil
	})
	if err != nil && !errors.Is(err, full) {
		return out, err
	}
	if errors.Is(err, full) || !result.Complete {
		if len(out.Records) == 0 {
			return out, errors.New("visible access point scan bound reached")
		}
		out.NextCursor = resources.EncodeCursor(tenant, AccessPointKind, out.Records[len(out.Records)-1].ID)
	}
	return out, nil
}
