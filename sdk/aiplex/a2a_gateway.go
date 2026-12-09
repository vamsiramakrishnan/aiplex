package aiplex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
)

// Access-point A2A gateway wire types alias pkg/a2aprotocol.
type (
	GatewayAgentCard         = a2aprotocol.AgentCard
	GatewayAgentSkill        = a2aprotocol.AgentSkill
	GatewayAgentCapabilities = a2aprotocol.AgentCapabilities
)

// A2AGatewayRPCError represents a JSON-RPC 2.0 error payload returned by an A2A agent.
type A2AGatewayRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *A2AGatewayRPCError) Error() string {
	return fmt.Sprintf("a2a json-rpc error (%d): %s", e.Code, e.Message)
}

// A2AGatewayRPCResponse is the decoded JSON-RPC 2.0 reply from POST /ap/{ap}/a2a/{agent}.
type A2AGatewayRPCResponse struct {
	JSONRPC   string              `json:"jsonrpc"`
	ID        json.RawMessage     `json:"id"`
	Result    json.RawMessage     `json:"result,omitempty"`
	Error     *A2AGatewayRPCError `json:"error,omitempty"`
	RequestID string              `json:"-"`
}

// A2AGatewayCallOptions attaches correlation headers (tags, client request ID)
// to an access-point A2A gateway call.
type A2AGatewayCallOptions struct {
	Tags            map[string]string
	ClientRequestID string
}

func (o *A2AGatewayCallOptions) headers() (map[string]string, error) {
	hdr := map[string]string{}
	var reqID string
	if o != nil {
		if len(o.Tags) > 0 {
			formatted, err := FormatTags(o.Tags)
			if err != nil {
				return nil, err
			}
			if formatted != "" {
				hdr[HeaderTags] = formatted
			}
		}
		if o.ClientRequestID != "" {
			if err := validateClientRequestID(o.ClientRequestID); err != nil {
				return nil, err
			}
			reqID = o.ClientRequestID
		}
	}
	if reqID == "" {
		reqID = newClientRequestUUID()
	}
	hdr["X-Request-Id"] = reqID
	hdr[HeaderClientRequestID] = reqID
	return hdr, nil
}

// GetAccessPointAgentCard retrieves the policy-filtered A2A agent card for
// accessPointID (GET /ap/{apid}/.well-known/agent.json).
func (c *Client) GetAccessPointAgentCard(ctx context.Context, accessPointID string) (*GatewayAgentCard, error) {
	if err := validateResourceID(accessPointID); err != nil {
		return nil, inputErr("invalid access point ID")
	}
	var card GatewayAgentCard
	path := "/ap/" + url.PathEscape(accessPointID) + "/.well-known/agent.json"
	if err := c.do(ctx, http.MethodGet, path, nil, &card); err != nil {
		return nil, err
	}
	return &card, nil
}

func buildA2ARPCBody(method string, rpcID, params any) ([]byte, error) {
	if rpcID == nil {
		rpcID = 1
	}
	if params == nil {
		params = map[string]any{}
	}
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      rpcID,
		"method":  method,
		"params":  params,
	}
	return json.Marshal(payload)
}

func readGatewayBody(r io.Reader, maxBytes int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("response exceeds %d bytes", maxBytes)
	}
	return raw, nil
}

func (c *Client) openA2AGatewayRequest(ctx context.Context, accessPointID, agent, method string, rpcID, params any, opts *A2AGatewayCallOptions) (*http.Response, error) {
	if err := validateResourceID(accessPointID); err != nil {
		return nil, inputErr("invalid access point ID")
	}
	if err := validateResourceID(agent); err != nil {
		return nil, inputErr("invalid agent identifier")
	}
	if strings.TrimSpace(method) == "" {
		return nil, inputErr("A2A JSON-RPC method is required")
	}
	headers, err := opts.headers()
	if err != nil {
		return nil, err
	}
	raw, err := buildA2ARPCBody(method, rpcID, params)
	if err != nil {
		return nil, fmt.Errorf("aiplex: marshal A2A request: %w", err)
	}
	path := "/ap/" + url.PathEscape(accessPointID) + "/a2a/" + url.PathEscape(agent)
	if err := validateAPIPath(path); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("aiplex: create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if tok := c.getToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.streamingHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("aiplex: request failed: %w", err)
	}
	if err := RefusedRedirect(req.URL, resp); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		defer func() { _ = resp.Body.Close() }()
		body, _ := readGatewayBody(resp.Body, 1<<20)
		return nil, decodeAPIError(resp, body)
	}
	return resp, nil
}

// CallA2AGateway sends one unary JSON-RPC 2.0 request to POST /ap/{ap}/a2a/{agent}
// using a nil-safe cloned HTTP client bounded only by ctx (Timeout=0).
func (c *Client) CallA2AGateway(ctx context.Context, accessPointID, agent, method string, rpcID, params any, opts ...*A2AGatewayCallOptions) (*A2AGatewayRPCResponse, error) {
	if len(opts) > 1 {
		return nil, inputErr("at most one A2AGatewayCallOptions is allowed")
	}
	var opt *A2AGatewayCallOptions
	if len(opts) == 1 {
		opt = opts[0]
	}
	resp, err := c.openA2AGatewayRequest(ctx, accessPointID, agent, method, rpcID, params, opt)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readGatewayBody(resp.Body, 8<<20)
	if err != nil {
		return nil, fmt.Errorf("aiplex: read A2A gateway response: %w", err)
	}
	var out A2AGatewayRPCResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("aiplex: decode A2A gateway response: %w", err)
	}
	if rid := strings.TrimSpace(resp.Header.Get("X-Aiplex-Request-Id")); rid != "" {
		out.RequestID = rid
	} else {
		out.RequestID = strings.TrimSpace(resp.Header.Get("X-Request-Id"))
	}
	if out.Error != nil {
		return &out, out.Error
	}
	return &out, nil
}

// SendA2ATask invokes tasks/send through POST /ap/{ap}/a2a/{agent}.
func (c *Client) SendA2ATask(ctx context.Context, accessPointID, agent string, rpcID, params any, opts ...*A2AGatewayCallOptions) (*A2AGatewayRPCResponse, error) {
	return c.CallA2AGateway(ctx, accessPointID, agent, a2aprotocol.MethodTasksSend, rpcID, params, opts...)
}

// GetA2ATask invokes tasks/get through POST /ap/{ap}/a2a/{agent}.
func (c *Client) GetA2ATask(ctx context.Context, accessPointID, agent string, rpcID, params any, opts ...*A2AGatewayCallOptions) (*A2AGatewayRPCResponse, error) {
	return c.CallA2AGateway(ctx, accessPointID, agent, a2aprotocol.MethodTasksGet, rpcID, params, opts...)
}

// CancelA2ATask invokes tasks/cancel through POST /ap/{ap}/a2a/{agent}.
func (c *Client) CancelA2ATask(ctx context.Context, accessPointID, agent string, rpcID, params any, opts ...*A2AGatewayCallOptions) (*A2AGatewayRPCResponse, error) {
	return c.CallA2AGateway(ctx, accessPointID, agent, a2aprotocol.MethodTasksCancel, rpcID, params, opts...)
}

// StreamA2ATask invokes tasks/sendSubscribe through POST /ap/{ap}/a2a/{agent},
// returning the open SSE response (caller must close Body).
func (c *Client) StreamA2ATask(ctx context.Context, accessPointID, agent string, rpcID, params any, opts ...*A2AGatewayCallOptions) (*AgentResponse, error) {
	if len(opts) > 1 {
		return nil, inputErr("at most one A2AGatewayCallOptions is allowed")
	}
	var opt *A2AGatewayCallOptions
	if len(opts) == 1 {
		opt = opts[0]
	}
	resp, err := c.openA2AGatewayRequest(ctx, accessPointID, agent, a2aprotocol.MethodTasksSendSubscribe, rpcID, params, opt)
	if err != nil {
		return nil, err
	}
	return &AgentResponse{
		StatusCode: resp.StatusCode,
		Header:     resp.Header,
		Body:       resp.Body,
	}, nil
}
