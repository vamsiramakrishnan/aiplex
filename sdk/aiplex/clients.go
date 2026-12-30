package aiplex

import (
	"context"
	"fmt"
	"net/http"
	"regexp"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type ClientProfile = clientplex.Profile
type ClientRegistration = clientplex.Registration
type ClientConnectionPlan = clientplex.Plan
type ClientTrafficCoverage = clientplex.TrafficCoverage
type ClientRegistrationRecord = resources.Record
type ClientVerification = clientplex.Verification

// ClientPlanRequest optionally projects access-point policies for one or more groups onto a client plan.
type ClientPlanRequest struct {
	AccessPointID string                  `json:"access_point_id,omitempty"`
	Group         *accesspolicy.GroupRef  `json:"group,omitempty"`
	Groups        []accesspolicy.GroupRef `json:"groups,omitempty"`
	Desktop       bool                    `json:"desktop,omitempty"`
}

var clientIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

func clientRegistrationPath(id string) (string, error) {
	if !clientIDPattern.MatchString(id) {
		return "", inputErr("invalid client registration id")
	}
	return "/api/v1/clients/registrations/" + id, nil
}
func (c *Client) ListClientProfiles(ctx context.Context) ([]ClientProfile, error) {
	var result []ClientProfile
	e := c.do(ctx, http.MethodGet, "/api/v1/clients/profiles", nil, &result)
	return result, e
}
func (c *Client) ListClientRegistrations(ctx context.Context) ([]ClientRegistrationRecord, error) {
	var result []ClientRegistrationRecord
	e := c.do(ctx, http.MethodGet, "/api/v1/clients/registrations", nil, &result)
	return result, e
}
func (c *Client) GetClientRegistration(ctx context.Context, id string) (ClientRegistrationRecord, error) {
	path, e := clientRegistrationPath(id)
	if e != nil {
		return ClientRegistrationRecord{}, e
	}
	var result ClientRegistrationRecord
	e = c.do(ctx, http.MethodGet, path, nil, &result)
	return result, e
}
func (c *Client) PutClientRegistration(ctx context.Context, r ClientRegistration, expected uint64) (ClientRegistrationRecord, error) {
	path, e := clientRegistrationPath(r.ID)
	if e != nil {
		return ClientRegistrationRecord{}, e
	}
	headers := map[string]string{}
	if expected > 0 {
		headers["If-Match"] = fmt.Sprintf("\"%d\"", expected)
	}
	var result ClientRegistrationRecord
	e = c.doWithHeaders(ctx, http.MethodPut, path, r, &result, headers)
	return result, e
}
func (c *Client) DeleteClientRegistration(ctx context.Context, id string, expected uint64) error {
	path, e := clientRegistrationPath(id)
	if e != nil {
		return e
	}
	if expected == 0 {
		return inputErr("positive expected revision required")
	}
	return c.doWithHeaders(ctx, http.MethodDelete, path, nil, nil, map[string]string{"If-Match": fmt.Sprintf("\"%d\"", expected)})
}
func (c *Client) PlanClientConnection(ctx context.Context, id string) (ClientConnectionPlan, error) {
	path, e := clientRegistrationPath(id)
	if e != nil {
		return ClientConnectionPlan{}, e
	}
	var result ClientConnectionPlan
	e = c.do(ctx, http.MethodPost, path+"/plan", nil, &result)
	return result, e
}

// PlanClientConnectionForGroups produces a client connection plan with group access policies projected onto allowed models or GatewayServer policies.
func (c *Client) PlanClientConnectionForGroups(ctx context.Context, id string, req ClientPlanRequest) (ClientConnectionPlan, error) {
	path, e := clientRegistrationPath(id)
	if e != nil {
		return ClientConnectionPlan{}, e
	}
	var result ClientConnectionPlan
	e = c.do(ctx, http.MethodPost, path+"/plan", req, &result)
	return result, e
}

// VerifyClientRegistration asks the API to judge one request id, which the caller got from an
// X-Aiplex-Request-Id response header, against the usage ledger. It sends no model request.
func (c *Client) VerifyClientRegistration(ctx context.Context, id, requestID string, revision uint64) (ClientVerification, error) {
	path, e := clientRegistrationPath(id)
	if e != nil {
		return ClientVerification{}, e
	}
	if requestID == "" {
		return ClientVerification{}, inputErr("request id required")
	}
	if revision == 0 {
		return ClientVerification{}, inputErr("positive registration revision required")
	}
	var result ClientVerification
	e = c.do(ctx, http.MethodPost, path+"/verification", map[string]any{"request_id": requestID, "registration_revision": revision}, &result)
	return result, e
}
