// Package mcpcode runs bounded expressions over a caller's governed MCP tools.
package mcpcode

import "encoding/json"

// Tool is one read tool as exposed through the aggregate access point.
type Tool struct {
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
}

// Catalog is the portable, credential-free input to SDK generators.
type Catalog struct {
	Version     int    `json:"version"`
	AccessPoint string `json:"access_point"`
	Catalog     string `json:"catalog"`
	Tools       []Tool `json:"tools"`
}

// Program describes one execution. Catalog pins a previously discovered view.
type Program struct {
	Source  string `json:"source"`
	Input   any    `json:"input,omitempty"`
	Catalog string `json:"catalog,omitempty"`
}

// Result retains the dispatch count and snapshot alongside the expression value.
type Result struct {
	Value   any    `json:"value"`
	Calls   int    `json:"calls"`
	Catalog string `json:"catalog"`
}
