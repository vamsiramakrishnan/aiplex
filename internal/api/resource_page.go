package api

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func resourcePageQuery(w http.ResponseWriter, r *http.Request) (resources.Query, bool, bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		Error(w, r, 400, "INVALID_PAGE", "invalid resource query encoding")
		return resources.Query{}, true, false
	}
	_, hasLimit := values["limit"]
	_, hasCursor := values["cursor"]
	if !hasLimit && !hasCursor {
		return resources.Query{}, false, true
	}
	q := resources.Query{Cursor: values.Get("cursor")}
	if len(values["limit"]) > 1 || len(values["cursor"]) > 1 {
		Error(w, r, 400, "INVALID_PAGE", "one limit and cursor are required")
		return q, true, false
	}
	if hasLimit {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > resources.MaxLimit {
			Error(w, r, 400, "INVALID_PAGE", "limit must be between 1 and 1000")
			return q, true, false
		}
		q.Limit = limit
	}
	return q, true, true
}

// resourcePage handles opt-in paging; requests without paging keys keep the
// established array response. Tenant is supplied only after authentication.
func (h *ConnectedHandler) resourcePage(w http.ResponseWriter, r *http.Request, tenant, kind string) bool {
	q, paged, ok := resourcePageQuery(w, r)
	if !paged || !ok {
		return paged
	}
	if _, _, err := resources.NormalizeQuery(tenant, kind, q); err != nil {
		Error(w, r, 400, "INVALID_PAGE", "invalid resource cursor")
		return true
	}
	page, err := resources.ListPage(r.Context(), h.Store, tenant, kind, q)
	if err != nil {
		resourceError(w, r, err)
		return true
	}
	JSON(w, http.StatusOK, page)
	return true
}
