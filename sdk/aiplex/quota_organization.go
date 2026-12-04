package aiplex

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func organizationPath(tenant string, start time.Time) (string, error) {
	path, err := quotaAdminPath("organization/allocations", tenant)
	if err != nil {
		return "", err
	}
	if !start.IsZero() {
		path += "?" + url.Values{"window_start": {start.UTC().Format(time.RFC3339Nano)}}.Encode()
	}
	return path, nil
}

func (c *Client) GetOrganizationAllocation(ctx context.Context, tenant string, start time.Time) (*quotaplex.OrganizationAllocation, error) {
	path, err := organizationPath(tenant, start)
	if err != nil {
		return nil, err
	}
	var out quotaplex.OrganizationAllocation
	err = c.do(ctx, http.MethodGet, path, nil, &out)
	return &out, err
}
func (c *Client) SetOrganizationAllocation(ctx context.Context, tenant string, start time.Time, expected, amount int64) (*quotaplex.OrganizationGrant, error) {
	path, err := organizationPath(tenant, start)
	if err != nil {
		return nil, err
	}
	if start.IsZero() || expected < 0 || amount < 0 {
		return nil, inputErr("window start, exact revision and nonnegative amount required")
	}
	var out quotaplex.OrganizationGrant
	err = c.doWithHeaders(ctx, http.MethodPut, path, map[string]int64{"amount": amount}, &out, map[string]string{"If-Match": fmt.Sprintf(`"%d"`, expected)})
	return &out, err
}
