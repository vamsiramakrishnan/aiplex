package aiplex

import (
	"context"
	"net/http"
)

// SetupCheck is one setup mistake found by the API and the command that
// fixes it. Severity is "error", "warning" or "info".
type SetupCheck struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Subject  string `json:"subject,omitempty"`
	Message  string `json:"message"`
	Fix      string `json:"fix,omitempty"`
}

// SetupReport lists the setup checks that found something for the caller's
// tenant.
type SetupReport struct {
	TenantID string       `json:"tenant_id"`
	Checks   []SetupCheck `json:"checks"`
	Errors   int          `json:"errors"`
	Warnings int          `json:"warnings"`
}

// GetSetupChecks runs the API's setup checks (admin only).
func (c *Client) GetSetupChecks(ctx context.Context) (*SetupReport, error) {
	var out SetupReport
	if err := c.do(ctx, http.MethodGet, "/api/v1/setup/checks", nil, &out); err != nil {
		return nil, err
	}
	if out.Checks == nil {
		out.Checks = []SetupCheck{}
	}
	return &out, nil
}
