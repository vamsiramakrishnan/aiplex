package aiplex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/attestation"
)

// Attestation wire types alias pkg/attestation so SDK consumers share identical
// signed snapshot schemas and unknown-stays-nil posture fields.
type (
	WorkspaceAttestation = attestation.WorkspaceAttestation
	WorkspaceSnapshot    = attestation.WorkspaceSnapshot
	SandboxPosture       = attestation.SandboxPosture
)

// CreateAttestationRequest submits a workspace snapshot and sandbox posture
// attestation for a managed run or request.
type CreateAttestationRequest struct {
	ID                 string            `json:"id,omitempty"`
	RunID              string            `json:"run_id,omitempty"`
	RequestID          string            `json:"request_id,omitempty"`
	AccessPointID      string            `json:"access_point_id,omitempty"`
	CanonicalURI       string            `json:"canonical_uri,omitempty"`
	Workspace          WorkspaceSnapshot `json:"workspace"`
	Sandbox            SandboxPosture    `json:"sandbox"`
	RunnerKeyID        string            `json:"runner_key_id,omitempty"`
	RunnerPublicKeyPEM string            `json:"runner_public_key_pem,omitempty"`
	RunnerSignature    string            `json:"runner_signature,omitempty"`
}

// AttestationListOptions filters GET /api/v1/attestations.
type AttestationListOptions struct {
	RunID       string
	RequestID   string
	ActorID     string
	PrincipalID string
	Limit       int
}

// AttestationListResponse is the HTTP envelope returned by GET /api/v1/attestations.
type AttestationListResponse struct {
	Attestations []WorkspaceAttestation `json:"attestations"`
}

func attestationPath(id string) (string, error) {
	if err := validateResourceID(id); err != nil {
		return "", err
	}
	return "/api/v1/attestations/" + url.PathEscape(id), nil
}

// CreateAttestation records and verifies a workspace snapshot attestation via
// POST /api/v1/attestations.
func (c *Client) CreateAttestation(ctx context.Context, req CreateAttestationRequest) (*WorkspaceAttestation, error) {
	var out WorkspaceAttestation
	if err := c.do(ctx, http.MethodPost, "/api/v1/attestations", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListAttestations returns workspace snapshot attestations visible to the caller.
func (c *Client) ListAttestations(ctx context.Context, opts *AttestationListOptions) ([]WorkspaceAttestation, error) {
	q := url.Values{}
	if opts != nil {
		if opts.Limit < 0 {
			return nil, inputErr("limit must not be negative")
		}
		if v := strings.TrimSpace(opts.RunID); v != "" {
			q.Set("run_id", v)
		}
		if v := strings.TrimSpace(opts.RequestID); v != "" {
			q.Set("request_id", v)
		}
		if v := strings.TrimSpace(opts.ActorID); v != "" {
			q.Set("actor_id", v)
		}
		if v := strings.TrimSpace(opts.PrincipalID); v != "" {
			q.Set("principal_id", v)
		}
		if opts.Limit > 0 {
			q.Set("limit", strconv.Itoa(opts.Limit))
		}
	}
	var resp AttestationListResponse
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/attestations", q), nil, &resp); err != nil {
		return nil, err
	}
	if resp.Attestations == nil {
		return []WorkspaceAttestation{}, nil
	}
	return resp.Attestations, nil
}

// GetAttestation retrieves one visible workspace snapshot attestation by ID.
func (c *Client) GetAttestation(ctx context.Context, id string) (*WorkspaceAttestation, error) {
	path, err := attestationPath(id)
	if err != nil {
		return nil, err
	}
	var out WorkspaceAttestation
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
