package aiplex

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
)

type (
	SimulationRequest   = routing.SimulationRequest
	Simulation          = routing.Simulation
	SimulationCandidate = routing.SimulationCandidate
)

// SimulateAccessPoint checks a model under the signed-in administrator's grants.
// Eligibility is a preview, never a reservation or permission to dispatch.
func (c *Client) SimulateAccessPoint(ctx context.Context, id string, req SimulationRequest) (*Simulation, error) {
	if err := validateResourceID(id); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Model) == "" {
		return nil, inputErr("simulation requires a model")
	}
	var result Simulation
	if err := c.do(ctx, http.MethodPost, "/api/v1/access-points/"+url.PathEscape(id)+"/simulate", req, &result); err != nil {
		return nil, err
	}
	if err := result.Validate(id, req.Model); err != nil {
		return nil, fmt.Errorf("aiplex: invalid simulation response: %w", err)
	}
	return &result, nil
}
