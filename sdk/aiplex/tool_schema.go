package aiplex

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// ToolSchemaQuarantine lists the tools of one tool connection whose calls are
// refused because their schema drifted from the pin. All means the whole
// connection is refused.
type ToolSchemaQuarantine struct {
	Tools map[string]ToolSchemaQuarantineEntry `json:"tools"`
	All   bool                                 `json:"all"`
}

// ToolSchemaQuarantineEntry is one drifted tool. An empty digest is unknown.
type ToolSchemaQuarantineEntry struct {
	Kind           string    `json:"kind"`
	ExpectedDigest string    `json:"expected_digest"`
	ActualDigest   string    `json:"actual_digest"`
	ObservedAt     time.Time `json:"observed_at"`
}

// GetToolSchemaQuarantine returns the schema quarantine of a tool connection.
func (c *Client) GetToolSchemaQuarantine(ctx context.Context, id string) (*ToolSchemaQuarantine, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid tool connection ID")
	}
	var out ToolSchemaQuarantine
	if err := c.do(ctx, http.MethodGet, schemaQuarantinePath(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AcceptToolSchema pins digest for one quarantined tool and lifts its
// quarantine. It needs an administrator. The digest must be the observed one or
// the current pin. The answer is what remains quarantined.
func (c *Client) AcceptToolSchema(ctx context.Context, id, tool, digest string) (*ToolSchemaQuarantine, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid tool connection ID")
	}
	if tool == "" || digest == "" {
		return nil, inputErr("tool and digest are required")
	}
	in := struct {
		Tool   string `json:"tool"`
		Digest string `json:"digest"`
	}{tool, digest}
	var out ToolSchemaQuarantine
	if err := c.do(ctx, http.MethodPost, schemaQuarantinePath(id)+"/accept", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func schemaQuarantinePath(id string) string {
	return "/api/v1/mcp/connections/" + url.PathEscape(id) + "/schema-quarantine"
}
