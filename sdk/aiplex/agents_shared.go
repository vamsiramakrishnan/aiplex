package aiplex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
)

// AgentPlex domain aliases.
type (
	SharedAgentSpec           = agentplex.AgentSpec
	SkillPin                  = agentplex.SkillPin
	SharedAgentVersionSummary = agentplex.VersionSummary
	SharedAgentVersion        = agentplex.SharedAgentVersion
)

// SharedAgent combines AgentPlex metadata with optional latest Spec and digest-pinned Trust.
type SharedAgent struct {
	agentplex.SharedAgent
	Version string           `json:"version,omitempty"`
	Digest  string           `json:"digest,omitempty"`
	Spec    *SharedAgentSpec `json:"spec,omitempty"`
	Trust   TrustSummary     `json:"trust"`
}

// SharedAgentPublishResult is returned when publishing a new immutable shared agent version.
type SharedAgentPublishResult struct {
	agentplex.SharedAgent
	Version          string              `json:"version,omitempty"`
	Digest           string              `json:"digest,omitempty"`
	PublishedVersion *SharedAgentVersion `json:"published_version"`
	Trust            TrustSummary        `json:"trust"`
}

// SharedAgentInvokeInput configures a managed invocation of a SharedAgent.
type SharedAgentInvokeInput struct {
	AccessPoint     string            `json:"-"`
	ClientRequestID string            `json:"-"`
	Tags            map[string]string `json:"-"`
	Input           string            `json:"input,omitempty"`
	Messages        []map[string]any  `json:"messages,omitempty"`
	Operation       string            `json:"operation,omitempty"`
	Payload         json.RawMessage   `json:"payload,omitempty"`
	SessionID       string            `json:"session_id,omitempty"`
	Version         string            `json:"version,omitempty"`
	Digest          string            `json:"digest,omitempty"`
}

// SharedAgentInvokeResult is the structured reply from a managed SharedAgent invocation.
type SharedAgentInvokeResult struct {
	RootRequestID        string                      `json:"root_request_id,omitempty"`
	DelegationRunID      string                      `json:"delegation_run_id,omitempty"`
	Children             []agentplex.ChildInvocation `json:"children,omitempty"`
	AgentID              string                      `json:"agent_id"`
	Version              string                      `json:"version"`
	Digest               string                      `json:"digest"`
	RequestID            string                      `json:"request_id"`
	Model                string                      `json:"model,omitempty"`
	DelegateConnectionID string                      `json:"delegate_connection_id,omitempty"`
	SkillDigests         map[string]string           `json:"skill_digests,omitempty"`
	Output               string                      `json:"output"`
	Response             json.RawMessage             `json:"response,omitempty"`
	Trust                TrustSummary                `json:"trust"`
}

// AccessPointAgentsDiscovery is returned by GET /ap/{apid}/agents.
type AccessPointAgentsDiscovery struct {
	AccessPointID string           `json:"access_point_id"`
	Agents        []map[string]any `json:"agents"`
	SharedAgents  []SharedAgent    `json:"shared_agents"`
}

// ListSharedAgentsOptions filters ListSharedAgents.
type ListSharedAgentsOptions = ListSharedSkillsOptions

// ListSharedAgents lists shared agents visible to the caller (via /ap/{ap}/agents when AccessPoint is set).
func (c *Client) ListSharedAgents(ctx context.Context, opts ListSharedAgentsOptions) ([]SharedAgent, error) {
	if ap := strings.TrimSpace(opts.AccessPoint); ap != "" {
		disc, err := c.ListAccessPointAgents(ctx, ap, opts)
		if err != nil {
			return nil, err
		}
		return disc.SharedAgents, nil
	}
	var out struct {
		SharedAgents []SharedAgent `json:"shared_agents"`
	}
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/a2a/shared", opts.values()), nil, &out); err != nil {
		return nil, err
	}
	if out.SharedAgents == nil {
		return []SharedAgent{}, nil
	}
	return out.SharedAgents, nil
}

// ListAccessPointAgents returns both native cloud agents and shared agents exposed on an access point.
func (c *Client) ListAccessPointAgents(ctx context.Context, accessPointID string, opts ListSharedAgentsOptions) (*AccessPointAgentsDiscovery, error) {
	if err := validateResourceID(accessPointID); err != nil {
		return nil, inputErr("invalid access point ID")
	}
	var out AccessPointAgentsDiscovery
	if err := c.do(ctx, http.MethodGet, withQuery("/ap/"+url.PathEscape(accessPointID)+"/agents", opts.values()), nil, &out); err != nil {
		return nil, err
	}
	if out.SharedAgents == nil {
		out.SharedAgents = []SharedAgent{}
	}
	return &out, nil
}

// CreateSharedAgentInput holds parameters for creating a new shared agent.
type CreateSharedAgentInput struct {
	AccessPoint string             `json:"-"`
	ID          string             `json:"id"`
	Version     string             `json:"version,omitempty"`
	Notes       string             `json:"notes,omitempty"`
	Spec        SharedAgentSpec    `json:"spec"`
	Owner       ResourceOwner      `json:"owner,omitempty"`
	Visibility  ResourceVisibility `json:"visibility,omitempty"`
	Grants      []ResourceGrant    `json:"grants,omitempty"`
}

// CreateSharedAgent creates a new shared agent and its initial version.
func (c *Client) CreateSharedAgent(ctx context.Context, in CreateSharedAgentInput) (*SharedAgent, error) {
	if err := validateResourceID(in.ID); err != nil {
		return nil, inputErr("invalid shared agent ID")
	}
	path := "/api/v1/a2a/shared"
	if ap := strings.TrimSpace(in.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = "/ap/" + url.PathEscape(ap) + "/agents/shared"
	}
	var out SharedAgent
	if err := c.do(ctx, http.MethodPost, path, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetSharedAgent retrieves metadata, version history, spec, and trust summary for one shared agent.
func (c *Client) GetSharedAgent(ctx context.Context, id, accessPoint string) (*SharedAgent, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid shared agent ID")
	}
	path := "/api/v1/a2a/shared/" + url.PathEscape(id)
	if ap := strings.TrimSpace(accessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = "/ap/" + url.PathEscape(ap) + "/agents/shared/" + url.PathEscape(id)
	}
	var out SharedAgent
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PublishSharedAgentVersionInput holds parameters for publishing a new immutable shared agent version.
type PublishSharedAgentVersionInput struct {
	AccessPoint      string          `json:"-"`
	ExpectedRevision uint64          `json:"expected_revision,omitempty"`
	Version          string          `json:"version,omitempty"`
	Notes            string          `json:"notes,omitempty"`
	Spec             SharedAgentSpec `json:"spec"`
}

// PublishSharedAgentVersion publishes a new immutable version of a shared agent.
func (c *Client) PublishSharedAgentVersion(ctx context.Context, id string, in PublishSharedAgentVersionInput) (*SharedAgentPublishResult, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid shared agent ID")
	}
	path := "/api/v1/a2a/shared/" + url.PathEscape(id) + "/versions"
	if ap := strings.TrimSpace(in.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = "/ap/" + url.PathEscape(ap) + "/agents/shared/" + url.PathEscape(id) + "/versions"
	}
	var headers map[string]string
	if in.ExpectedRevision > 0 {
		headers = map[string]string{"If-Match": strconv.FormatUint(in.ExpectedRevision, 10)}
	}
	var out SharedAgentPublishResult
	if err := c.doWithHeaders(ctx, http.MethodPost, path, in, &out, headers); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateSharedAgentShares updates visibility, grants, and optional owner on a shared agent.
func (c *Client) UpdateSharedAgentShares(ctx context.Context, id string, in UpdateSharesInput) (*SharedAgent, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid shared agent ID")
	}
	path := "/api/v1/a2a/shared/" + url.PathEscape(id) + "/shares"
	if ap := strings.TrimSpace(in.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = "/ap/" + url.PathEscape(ap) + "/agents/shared/" + url.PathEscape(id) + "/shares"
	}
	if in.Grants == nil {
		in.Grants = []ResourceGrant{}
	}
	var headers map[string]string
	if in.ExpectedRevision > 0 {
		headers = map[string]string{"If-Match": strconv.FormatUint(in.ExpectedRevision, 10)}
	}
	var out SharedAgent
	if err := c.doWithHeaders(ctx, http.MethodPut, path, in, &out, headers); err != nil {
		return nil, err
	}
	return &out, nil
}

// ForkSharedAgent clones an authorized shared agent version into caller's ownership with provenance.forked_from.
func (c *Client) ForkSharedAgent(ctx context.Context, sourceID string, in ForkResourceInput) (*SharedAgent, error) {
	if err := validateResourceID(sourceID); err != nil {
		return nil, inputErr("invalid source agent ID")
	}
	if err := validateResourceID(in.NewID); err != nil {
		return nil, inputErr("invalid new agent ID")
	}
	path := "/api/v1/a2a/shared/" + url.PathEscape(sourceID) + "/fork"
	if ap := strings.TrimSpace(in.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = "/ap/" + url.PathEscape(ap) + "/agents/shared/" + url.PathEscape(sourceID) + "/fork"
	}
	var out SharedAgent
	if err := c.do(ctx, http.MethodPost, path, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// InvokeSharedAgent invokes a SharedAgent via an access point (/ap/{ap}/agents/{id}/invoke)
// or control plane (/api/v1/a2a/shared/{id}/invoke).
func (c *Client) InvokeSharedAgent(ctx context.Context, id string, in SharedAgentInvokeInput) (*SharedAgentInvokeResult, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid shared agent ID")
	}
	if err := validateClientRequestID(in.ClientRequestID); err != nil {
		return nil, err
	}
	headers := map[string]string{}
	if len(in.Tags) > 0 {
		formatted, err := FormatTags(in.Tags)
		if err != nil {
			return nil, err
		}
		if formatted != "" {
			headers[HeaderTags] = formatted
		}
	}
	reqID := in.ClientRequestID
	if reqID == "" {
		reqID = newClientRequestUUID()
	}
	headers["X-Request-Id"] = reqID
	headers[HeaderClientRequestID] = reqID

	q := url.Values{}
	if strings.TrimSpace(in.Version) != "" {
		q.Set("version", strings.TrimSpace(in.Version))
	}
	if strings.TrimSpace(in.Digest) != "" {
		q.Set("digest", strings.TrimSpace(in.Digest))
	}
	var path string
	if ap := strings.TrimSpace(in.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = withQuery("/ap/"+url.PathEscape(ap)+"/agents/"+url.PathEscape(id)+"/invoke", q)
	} else {
		path = withQuery("/api/v1/a2a/shared/"+url.PathEscape(id)+"/invoke", q)
	}
	var out SharedAgentInvokeResult
	if err := c.doJSONWithClient(ctx, c.streamingHTTPClient(), http.MethodPost, path, in, &out, headers); err != nil {
		return nil, err
	}
	return &out, nil
}

// InvokeAccessPointAgent invokes an agent exposed on an access point
// (POST /ap/{ap}/agents/{agent}/invoke), streaming the response like InvokeAgent.
func (c *Client) InvokeAccessPointAgent(ctx context.Context, accessPointID, agent string, req InvokeAgentRequest) (*AgentResponse, error) {
	if err := validateResourceID(accessPointID); err != nil {
		return nil, inputErr("invalid access point ID")
	}
	if err := validateResourceID(agent); err != nil {
		return nil, inputErr("invalid agent name")
	}
	if req.Operation == "" || strings.TrimSpace(req.Operation) != req.Operation {
		return nil, inputErr("an operation is required, with no leading or trailing space")
	}
	if len(req.Payload) > 0 && !json.Valid(req.Payload) {
		return nil, inputErr("the payload must be valid JSON")
	}
	if strings.ContainsAny(req.Tags, "\r\n\x00") {
		return nil, inputErr("tags must not contain control characters")
	}
	if err := validateClientRequestID(req.ClientRequestID); err != nil {
		return nil, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, inputErr("the invocation cannot be encoded: %v", err)
	}
	if len(body) > maxInvokeBody {
		return nil, inputErr("the invocation is larger than the 1 MiB the API accepts")
	}
	path := "/ap/" + url.PathEscape(accessPointID) + "/agents/" + url.PathEscape(agent) + "/invoke"
	if err = validateAPIPath(path); err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("aiplex: create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("User-Agent", c.userAgent)
	if tok := c.getToken(); tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}
	if tags := strings.TrimSpace(req.Tags); tags != "" {
		httpReq.Header.Set(HeaderTags, tags)
	}
	if req.ClientRequestID != "" {
		httpReq.Header.Set(HeaderClientRequestID, req.ClientRequestID)
	}
	hc := http.Client{CheckRedirect: NoFollowRedirects, Transport: redirectGuard{}}
	if c.HTTPClient != nil {
		hc = *c.HTTPClient
	}
	hc.Timeout = 0
	resp, err := hc.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("aiplex: request failed: %w", err)
	}
	if isRedirectStatus(resp.StatusCode) {
		defer resp.Body.Close()
		return nil, redirectRefused(httpReq.URL, resp)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		apiErr := decodeAPIError(resp, raw)
		if apiErr.Code == "unknown" {
			apiErr.Code = "provider_error"
		}
		return nil, apiErr
	}
	return &AgentResponse{StatusCode: resp.StatusCode, Header: resp.Header, Body: resp.Body}, nil
}

// GetSharedAgentTrust returns the earned trust summary for a shared agent (or access-point agent).
func (c *Client) GetSharedAgentTrust(ctx context.Context, id string, q TrustTargetQuery) (*TrustSummary, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid agent ID")
	}
	path := "/api/v1/a2a/shared/" + url.PathEscape(id) + "/trust"
	if ap := strings.TrimSpace(q.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = "/ap/" + url.PathEscape(ap) + "/agents/" + url.PathEscape(id) + "/trust"
	}
	var out TrustSummary
	if err := c.do(ctx, http.MethodGet, withQuery(path, q.values()), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AttestSharedAgent records an administrator attestation for a shared agent version/digest.
func (c *Client) AttestSharedAgent(ctx context.Context, id string, in TrustGovernanceInput) (*TrustAttestationResult, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid shared agent ID")
	}
	var out TrustAttestationResult
	if err := c.do(ctx, http.MethodPost, "/api/v1/a2a/shared/"+url.PathEscape(id)+"/attest", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeSharedAgentAttestation removes an attestation from a shared agent version/digest.
func (c *Client) RevokeSharedAgentAttestation(ctx context.Context, id string, q TrustTargetQuery) (*TrustSummary, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid shared agent ID")
	}
	var out struct {
		Trust TrustSummary `json:"trust"`
	}
	if err := c.do(ctx, http.MethodDelete, withQuery("/api/v1/a2a/shared/"+url.PathEscape(id)+"/attest", q.values()), nil, &out); err != nil {
		return nil, err
	}
	return &out.Trust, nil
}

// QuarantineSharedAgent places a shared agent version/digest (or all versions) into operator quarantine.
func (c *Client) QuarantineSharedAgent(ctx context.Context, id string, in TrustGovernanceInput) (*TrustQuarantineResult, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid shared agent ID")
	}
	var out TrustQuarantineResult
	if err := c.do(ctx, http.MethodPost, "/api/v1/a2a/shared/"+url.PathEscape(id)+"/quarantine", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ClearSharedAgentQuarantine clears manual or automatic quarantine on a shared agent.
func (c *Client) ClearSharedAgentQuarantine(ctx context.Context, id string, in TrustGovernanceInput) (*TrustQuarantineResult, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid shared agent ID")
	}
	q := url.Values{}
	if in.Version != "" {
		q.Set("version", in.Version)
	}
	if in.Digest != "" {
		q.Set("digest", in.Digest)
	}
	if in.AllVersions {
		q.Set("all_versions", "true")
	}
	var out TrustQuarantineResult
	if err := c.do(ctx, http.MethodDelete, withQuery("/api/v1/a2a/shared/"+url.PathEscape(id)+"/quarantine", q), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AgentConnectionSharesResult describes companion sharing policy and trust on a saved agent-connection.
type AgentConnectionSharesResult struct {
	ConnectionID string             `json:"connection_id"`
	TenantID     string             `json:"tenant_id"`
	Owner        ResourceOwner      `json:"owner"`
	Visibility   ResourceVisibility `json:"visibility"`
	Grants       []ResourceGrant    `json:"grants,omitempty"`
	Revision     uint64             `json:"revision"`
	Trust        TrustSummary       `json:"trust"`
}

// UpdateAgentConnectionShares configures sharing policy on a saved agent-connection (operators).
func (c *Client) UpdateAgentConnectionShares(ctx context.Context, connectionID string, in UpdateSharesInput) (*AgentConnectionSharesResult, error) {
	if err := validateResourceID(connectionID); err != nil {
		return nil, inputErr("invalid agent connection ID")
	}
	if in.Grants == nil {
		in.Grants = []ResourceGrant{}
	}
	var headers map[string]string
	if in.ExpectedRevision > 0 {
		headers = map[string]string{"If-Match": strconv.FormatUint(in.ExpectedRevision, 10)}
	}
	var out AgentConnectionSharesResult
	if err := c.doWithHeaders(ctx, http.MethodPut, "/api/v1/a2a/connections/"+url.PathEscape(connectionID)+"/shares", in, &out, headers); err != nil {
		return nil, err
	}
	return &out, nil
}

// QuarantineAgentConnection refuses all calls of a saved agent-connection, also after a
// change of its settings, until ClearAgentConnectionQuarantine (operators). A connection
// has no versions, so in may only hold a reason.
func (c *Client) QuarantineAgentConnection(ctx context.Context, connectionID string, in TrustGovernanceInput) (*TrustQuarantineResult, error) {
	return c.changeConnectionQuarantine(ctx, http.MethodPost, connectionID, in)
}

// ClearAgentConnectionQuarantine ends the quarantine of a saved agent-connection, whether
// an operator or negative feedback caused it (operators).
func (c *Client) ClearAgentConnectionQuarantine(ctx context.Context, connectionID string, in TrustGovernanceInput) (*TrustQuarantineResult, error) {
	return c.changeConnectionQuarantine(ctx, http.MethodDelete, connectionID, in)
}

func (c *Client) changeConnectionQuarantine(ctx context.Context, method, connectionID string, in TrustGovernanceInput) (*TrustQuarantineResult, error) {
	if err := validateResourceID(connectionID); err != nil {
		return nil, inputErr("invalid agent connection ID")
	}
	var out TrustQuarantineResult
	if err := c.do(ctx, method, "/api/v1/a2a/connections/"+url.PathEscape(connectionID)+"/quarantine", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetAgentConnectionTrust returns the earned trust summary for a saved agent-connection.
func (c *Client) GetAgentConnectionTrust(ctx context.Context, connectionID string) (*TrustSummary, error) {
	if err := validateResourceID(connectionID); err != nil {
		return nil, inputErr("invalid agent connection ID")
	}
	var out TrustSummary
	if err := c.do(ctx, http.MethodGet, "/api/v1/a2a/connections/"+url.PathEscape(connectionID)+"/trust", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
