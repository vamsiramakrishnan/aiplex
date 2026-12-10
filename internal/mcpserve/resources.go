package mcpserve

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

type resourceDef struct {
	uri         string
	name        string
	title       string
	description string
	mimeType    string
	read        func(ctx context.Context, s *Server) (any, error)
}

var resourcesList = []resourceDef{
	{
		uri:         "aiplex://whoami",
		name:        "whoami",
		title:       "Current AIPlex Identity",
		description: "Read-only JSON snapshot of the signed-in caller's AIPlex identity: principal, delegated actor, OAuth client, tenant, email, provider, groups, roles, and scopes.",
		mimeType:    "application/json",
		read: func(ctx context.Context, s *Server) (any, error) {
			return s.Client.GetIdentity(ctx)
		},
	},
	{
		uri:         "aiplex://access-points",
		name:        "access-points",
		title:       "Visible AIPlex Access Points",
		description: "Read-only JSON snapshot of the first page of AIPlex access points visible to the caller (operator summary when permitted, or caller-scoped endpoints for non-operators).",
		mimeType:    "application/json",
		read: func(ctx context.Context, s *Server) (any, error) {
			return listAccessPoints(ctx, s, defaultAccessPoints, "")
		},
	},
	{
		uri:         "aiplex://marketplace",
		name:        "marketplace",
		title:       "AIPlex Marketplace Catalog",
		description: "Read-only JSON snapshot of the tenant-scoped AIPlex marketplace catalog across skills, tools, agents, model surfaces, and memory namespaces (sanitized, sharing-authorized, and policy-filtered; unknown metrics omitted, never zero).",
		mimeType:    "application/json",
		read: func(ctx context.Context, s *Server) (any, error) {
			return s.Client.ListMarketplace(ctx, &aiplex.MarketplaceListOptions{})
		},
	},
}

func registerResources(server *mcp.Server, s *Server) {
	for _, def := range resourcesList {
		d := def
		server.AddResource(&mcp.Resource{
			URI:         d.uri,
			Name:        d.name,
			Title:       d.title,
			Description: d.description,
			MIMEType:    d.mimeType,
		}, func(ctx context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			val, err := d.read(ctx, s)
			if err != nil {
				return nil, fmt.Errorf("%s", s.scrub(formatToolError(err)))
			}
			_, text, err := s.encodeScrubbedResult(val)
			if err != nil {
				return nil, fmt.Errorf("could not encode resource %s", d.uri)
			}
			return &mcp.ReadResourceResult{
				Contents: []*mcp.ResourceContents{{
					URI:      d.uri,
					MIMEType: d.mimeType,
					Text:     text,
				}},
			}, nil
		})
	}
}
