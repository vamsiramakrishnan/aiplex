package aiplex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
)

// Access-policy aliases mirror the authoritative pkg/accesspolicy model used across
// LLMPlex, MCPlex, SkillsPlex, and A2APlex enforcement and dry-run endpoints.
type (
	AccessPolicy                = accesspolicy.Policy
	AccessPolicyScope           = accesspolicy.Scope
	AccessPolicyRule            = accesspolicy.Rule
	AccessPolicySubjectSpec     = accesspolicy.SubjectSpec
	AccessPolicyTargetSpec      = accesspolicy.TargetSpec
	AccessPolicyGroupRef        = accesspolicy.GroupRef
	AccessPolicyEvalInput       = accesspolicy.EvalInput
	AccessPolicyDecision        = accesspolicy.Decision
	AccessPolicyStackDecision   = accesspolicy.StackDecision
	AccessPolicyGroupProjection = accesspolicy.GroupProjection
	AccessPolicyProjectedModel  = accesspolicy.ProjectedModel
)

// AccessPolicyResource is a stored access policy with its revision. Pass
// Revision to PutPolicy / DeletePolicy.
type AccessPolicyResource struct {
	ID       string       `json:"id"`
	Revision uint64       `json:"revision"`
	Policy   AccessPolicy `json:"policy"`
}

type accessPolicyRecord struct {
	ID       string          `json:"id"`
	Revision uint64          `json:"revision"`
	Spec     json.RawMessage `json:"spec"`
}

func (r accessPolicyRecord) resource() (AccessPolicyResource, error) {
	out := AccessPolicyResource{ID: r.ID, Revision: r.Revision}
	if err := json.Unmarshal(r.Spec, &out.Policy); err != nil {
		return out, fmt.Errorf("aiplex: decode access policy %q: %w", r.ID, err)
	}
	if out.Policy.ID == "" {
		out.Policy.ID = r.ID
	}
	return out, nil
}

// AccessPolicyExplainRequest simulates the full tenant stack with an optional
// unsaved candidate policy over synthetic request facts.
type AccessPolicyExplainRequest struct {
	Input     AccessPolicyEvalInput `json:"input"`
	Candidate *AccessPolicy         `json:"candidate,omitempty"`
}

// AccessPolicyProjectRequest computes effective allowed and denied models for a
// single group against a saved access point.
type AccessPolicyProjectRequest struct {
	AccessPointID string               `json:"access_point_id"`
	Group         AccessPolicyGroupRef `json:"group"`
	Now           *time.Time           `json:"now,omitempty"`
}

// AccessPolicyTestRequest evaluates one saved or inline policy against sample facts.
type AccessPolicyTestRequest struct {
	Policy *AccessPolicy         `json:"policy,omitempty"`
	Input  AccessPolicyEvalInput `json:"input"`
}

const accessPoliciesPath = "/api/v1/policies/"

// AccessPolicyPage is one cursor-paginated page of access policies.
type AccessPolicyPage struct {
	Records    []AccessPolicyResource `json:"records"`
	NextCursor string                 `json:"next_cursor,omitempty"`
	Scanned    int                    `json:"scanned,omitempty"`
}

// ListPolicies returns the tenant's configured access policies.
func (c *Client) ListPolicies(ctx context.Context) ([]AccessPolicyResource, error) {
	var raw []accessPolicyRecord
	if err := c.do(ctx, http.MethodGet, accessPoliciesPath, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]AccessPolicyResource, 0, len(raw))
	for _, r := range raw {
		item, err := r.resource()
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// ListPoliciesPage returns one cursor-paginated page of tenant access policies.
func (c *Client) ListPoliciesPage(ctx context.Context, options ResourcePageOptions) (*AccessPolicyPage, error) {
	query, err := options.query()
	if err != nil {
		return nil, err
	}
	var raw struct {
		Records    []accessPolicyRecord `json:"records"`
		NextCursor string               `json:"next_cursor,omitempty"`
		Scanned    int                  `json:"scanned,omitempty"`
	}
	if err := c.do(ctx, http.MethodGet, accessPoliciesPath+query, nil, &raw); err != nil {
		return nil, err
	}
	out := &AccessPolicyPage{
		Records:    make([]AccessPolicyResource, 0, len(raw.Records)),
		NextCursor: raw.NextCursor,
		Scanned:    raw.Scanned,
	}
	for _, r := range raw.Records {
		item, err := r.resource()
		if err != nil {
			return nil, err
		}
		out.Records = append(out.Records, item)
	}
	return out, nil
}

// GetPolicy returns one access policy with its current revision.
func (c *Client) GetPolicy(ctx context.Context, id string) (*AccessPolicyResource, error) {
	if err := validateResourceID(id); err != nil {
		return nil, err
	}
	var raw accessPolicyRecord
	if err := c.do(ctx, http.MethodGet, accessPoliciesPath+url.PathEscape(id), nil, &raw); err != nil {
		return nil, err
	}
	out, err := raw.resource()
	return &out, err
}

// PutPolicy creates (revision 0) or replaces (current revision) an access policy
// after local structural and CEL compilation checks.
func (c *Client) PutPolicy(ctx context.Context, policy AccessPolicy, revision uint64) (*AccessPolicyResource, error) {
	if err := validateResourceID(policy.ID); err != nil {
		return nil, err
	}
	if _, err := accesspolicy.CompilePolicy(policy); err != nil {
		return nil, inputErr("%s", err.Error())
	}
	var raw accessPolicyRecord
	headers := map[string]string{"If-Match": strconv.FormatUint(revision, 10)}
	if err := c.doWithHeaders(ctx, http.MethodPut, accessPoliciesPath+url.PathEscape(policy.ID), policy, &raw, headers); err != nil {
		return nil, err
	}
	out, err := raw.resource()
	return &out, err
}

// DeletePolicy deletes an access policy at the given positive revision.
func (c *Client) DeletePolicy(ctx context.Context, id string, revision uint64) error {
	if err := validateResourceID(id); err != nil {
		return err
	}
	if revision == 0 {
		return inputErr("positive expected revision required")
	}
	return c.doWithHeaders(ctx, http.MethodDelete, accessPoliciesPath+url.PathEscape(id), nil, nil, map[string]string{"If-Match": strconv.FormatUint(revision, 10)})
}

// ExplainPolicy dry-runs the hierarchical policy stack (plus optional candidate)
// without modifying store or ledger state.
func (c *Client) ExplainPolicy(ctx context.Context, req AccessPolicyExplainRequest) (*AccessPolicyStackDecision, error) {
	if !accesspolicy.ValidPlane(req.Input.Plane) {
		return nil, inputErr("input.plane must be model, tool, skill, or agent")
	}
	if req.Candidate != nil {
		if _, err := accesspolicy.CompilePolicy(*req.Candidate); err != nil {
			return nil, inputErr("%s", err.Error())
		}
	}
	var out AccessPolicyStackDecision
	if err := c.do(ctx, http.MethodPost, accessPoliciesPath+"explain", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProjectPolicies projects effective allowed vs denied models for a group on an access point.
func (c *Client) ProjectPolicies(ctx context.Context, req AccessPolicyProjectRequest) (*AccessPolicyGroupProjection, error) {
	if strings.TrimSpace(req.AccessPointID) == "" || strings.TrimSpace(req.Group.ID) == "" {
		return nil, inputErr("access_point_id and group.id are required")
	}
	var out AccessPolicyGroupProjection
	if err := c.do(ctx, http.MethodPost, accessPoliciesPath+"project", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TestPolicy dry-runs one saved or inline access policy against synthetic request facts.
func (c *Client) TestPolicy(ctx context.Context, id string, req AccessPolicyTestRequest) (*AccessPolicyDecision, error) {
	if err := validateResourceID(id); err != nil {
		return nil, err
	}
	if !accesspolicy.ValidPlane(req.Input.Plane) {
		return nil, inputErr("input.plane must be model, tool, skill, or agent")
	}
	if req.Policy != nil {
		if _, err := accesspolicy.CompilePolicy(*req.Policy); err != nil {
			return nil, inputErr("%s", err.Error())
		}
	}
	var out AccessPolicyDecision
	if err := c.do(ctx, http.MethodPost, accessPoliciesPath+url.PathEscape(id)+"/test", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
