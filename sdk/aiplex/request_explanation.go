package aiplex

import (
	"context"
	"net/http"
	"net/url"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func (c *Client) ExplainRequest(ctx context.Context, id string) (*usageledger.Explanation, error) {
	if err := validateResourceID(id); err != nil {
		return nil, err
	}
	var result usageledger.Explanation
	err := c.do(ctx, http.MethodGet, "/api/v1/usage/requests/"+url.PathEscape(id)+"/explanation", nil, &result)
	return &result, err
}
