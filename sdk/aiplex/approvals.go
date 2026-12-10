package aiplex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
)

// ApprovalRequest is a tenant-scoped JIT step-up elevation request managed via
// /api/v1/approvals.
type ApprovalRequest = elevation.Request

// ApprovalListOptions filters GET /api/v1/approvals.
type ApprovalListOptions struct {
	Status      string
	PrincipalID string
	Plane       string
	Limit       int
}

// ApprovalListResponse is the HTTP envelope returned by GET /api/v1/approvals.
type ApprovalListResponse struct {
	Approvals []ApprovalRequest `json:"approvals"`
}

// ApprovalDecisionRequest carries the optional or policy-required reason for
// approving, denying, or revoking an elevation request.
type ApprovalDecisionRequest struct {
	Reason string `json:"reason,omitempty"`
}

func approvalPath(id string) (string, error) {
	if err := validateResourceID(id); err != nil {
		return "", err
	}
	return "/api/v1/approvals/" + url.PathEscape(id), nil
}

// ListApprovals lists visible step-up approval requests for the caller's tenant.
func (c *Client) ListApprovals(ctx context.Context, opts *ApprovalListOptions) ([]ApprovalRequest, error) {
	q := url.Values{}
	if opts != nil {
		if opts.Limit < 0 {
			return nil, inputErr("limit must not be negative")
		}
		if v := strings.TrimSpace(opts.Status); v != "" {
			q.Set("status", v)
		}
		if v := strings.TrimSpace(opts.PrincipalID); v != "" {
			q.Set("principal_id", v)
		}
		if v := strings.TrimSpace(opts.Plane); v != "" {
			q.Set("plane", v)
		}
		if opts.Limit > 0 {
			q.Set("limit", strconv.Itoa(opts.Limit))
		}
	}
	var resp ApprovalListResponse
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/approvals", q), nil, &resp); err != nil {
		return nil, err
	}
	if resp.Approvals == nil {
		return []ApprovalRequest{}, nil
	}
	return resp.Approvals, nil
}

// GetApproval returns one visible step-up approval request by ID.
func (c *Client) GetApproval(ctx context.Context, id string) (*ApprovalRequest, error) {
	path, err := approvalPath(id)
	if err != nil {
		return nil, err
	}
	var out ApprovalRequest
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ApproveRequest transitions a pending approval request to approved.
func (c *Client) ApproveRequest(ctx context.Context, id, reason string) (*ApprovalRequest, error) {
	return c.decideApproval(ctx, id, "approve", reason)
}

// DenyRequest transitions a pending approval request to denied.
func (c *Client) DenyRequest(ctx context.Context, id, reason string) (*ApprovalRequest, error) {
	return c.decideApproval(ctx, id, "deny", reason)
}

// RevokeApproval revokes a pending or approved step-up grant.
func (c *Client) RevokeApproval(ctx context.Context, id, reason string) (*ApprovalRequest, error) {
	return c.decideApproval(ctx, id, "revoke", reason)
}

func (c *Client) decideApproval(ctx context.Context, id, action, reason string) (*ApprovalRequest, error) {
	path, err := approvalPath(id)
	if err != nil {
		return nil, err
	}
	var body any
	if strings.TrimSpace(reason) != "" {
		body = ApprovalDecisionRequest{Reason: strings.TrimSpace(reason)}
	}
	var out ApprovalRequest
	if err := c.do(ctx, http.MethodPost, path+"/"+action, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
