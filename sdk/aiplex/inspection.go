package aiplex

import (
	"context"
	"net/http"
	"net/url"

	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
)

func (c *Client) InspectionCoverage(ctx context.Context) (*hooks.CoverageCatalog, error) {
	var out hooks.CoverageCatalog
	err := c.do(ctx, http.MethodGet, "/api/v1/inspection/coverage", nil, &out)
	return &out, err
}

// InspectionTarget selects a stored endpoint or a stored access-point binding.
type InspectionTarget struct {
	AccessPoint string
	Model       string
	Surface     string
	Connection  string
}

func (c *Client) PreviewInspection(ctx context.Context, target InspectionTarget) (*hooks.Preview, error) {
	q := url.Values{}
	for key, val := range map[string]string{"access_point": target.AccessPoint, "model": target.Model, "surface": target.Surface, "connection": target.Connection} {
		if val != "" {
			q.Set(key, val)
		}
	}
	var view hooks.Preview
	err := c.do(ctx, http.MethodGet, "/api/v1/inspection/preview?"+q.Encode(), nil, &view)
	return &view, err
}
