package devstack

import "github.com/vamsiramakrishnan/aiplex/internal/testutil/upstream"

// MockMCP is the shared MCP fake (Streamable HTTP, JSON responses) that
// `aiplex dev` serves. It implements initialize, notifications/initialized,
// ping, tools/list and tools/call for echo, add and reset_counter; see
// upstream.MCP.
type MockMCP = upstream.MCP

// SupportedProtocolVersions are the MCP revisions the mock speaks.
var SupportedProtocolVersions = upstream.MCPProtocolVersions

// MockTools are the tool names the mock serves.
var MockTools = upstream.MCPTools
