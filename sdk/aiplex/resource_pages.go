package aiplex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/vamsiramakrishnan/aiplex/pkg/pagination"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// ResourcePageOptions opts into bounded enumeration. Zero Limit selects 100;
// existing List methods retain their unpaged legacy wire shape.
type ResourcePageOptions struct {
	Limit  int
	Cursor string
}
type AccessPointPage = pagination.Page[AccessPointRecord]
type BudgetPage = pagination.Page[BudgetRecord]

func (o ResourcePageOptions) query() (string, error) {
	limit := o.Limit
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 1000 {
		return "", inputErr("limit must be between 1 and 1000")
	}
	query := url.Values{"limit": []string{strconv.Itoa(limit)}}
	if o.Cursor != "" {
		query.Set("cursor", o.Cursor)
	}
	return "?" + query.Encode(), nil
}

// ListAccessPointsPage lists full records for operators. A nonoperator should use
// the caller-view API; unknown/empty records never imply successful exhaustion.
func (c *Client) ListAccessPointsPage(ctx context.Context, options ResourcePageOptions) (*AccessPointPage, error) {
	query, err := options.query()
	if err != nil {
		return nil, err
	}
	var page AccessPointPage
	if err := c.do(ctx, http.MethodGet, "/api/v1/access-points/"+query, nil, &page); err != nil {
		return nil, err
	}
	for _, record := range page.Records {
		if record.Spec.ID == "" || record.Revision == 0 {
			return nil, inputErr("full access-point records require an operator role; use ListVisibleAccessPoints for caller views")
		}
	}
	return &page, nil
}

// ListBudgetsPage returns one page; follow NextCursor even when Records is empty.
func (c *Client) ListBudgetsPage(ctx context.Context, options ResourcePageOptions) (*BudgetPage, error) {
	query, err := options.query()
	if err != nil {
		return nil, err
	}
	var page BudgetPage
	if err := c.do(ctx, http.MethodGet, "/api/v1/budgets/"+query, nil, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// ListResourcesPage is the raw, extension-preserving resource enumeration API.
func (c *Client) ListResourcesPage(ctx context.Context, kind ResourceKind, options ResourcePageOptions) (*resources.Page, error) {
	path, err := resourcePath(kind)
	if err != nil {
		return nil, err
	}
	query, err := options.query()
	if err != nil {
		return nil, err
	}
	var page resources.Page
	if err := c.do(ctx, http.MethodGet, path+"/"+query, nil, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// AccessPointViewPage contains only caller-facing discovery information.
type AccessPointViewPage = pagination.Page[AccessPointCallerView]

// ListVisibleAccessPointsPage works for admitted callers and operators. It never
// exposes saved policy through its returned values. A server scan-bound refusal
// remains an error; callers must not treat it as an empty final page.
func (c *Client) ListVisibleAccessPointsPage(ctx context.Context, options ResourcePageOptions) (*AccessPointViewPage, error) {
	query, err := options.query()
	if err != nil {
		return nil, err
	}
	var raw pagination.Page[struct {
		ID          string                      `json:"id"`
		DisplayName string                      `json:"display_name,omitempty"`
		Endpoints   []AccessPointCallerEndpoint `json:"endpoints"`
		Spec        *AccessPoint                `json:"spec,omitempty"`
	}]
	if err := c.do(ctx, http.MethodGet, "/api/v1/access-points/"+query, nil, &raw); err != nil {
		return nil, err
	}
	out := AccessPointViewPage{Records: []AccessPointCallerView{}, NextCursor: raw.NextCursor, Scanned: raw.Scanned}
	for _, item := range raw.Records {
		if item.ID == "" || (item.Spec == nil && item.Endpoints == nil) {
			return nil, inputErr("invalid access-point caller view")
		}
		display := item.DisplayName
		if display == "" && item.Spec != nil {
			display = item.Spec.DisplayName
		}
		endpoints := item.Endpoints
		if endpoints == nil {
			endpoints = []AccessPointCallerEndpoint{}
		}
		out.Records = append(out.Records, AccessPointCallerView{ID: item.ID, DisplayName: display, Endpoints: endpoints})
	}
	return &out, nil
}
