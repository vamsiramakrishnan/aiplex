package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

// OfficialMCPSource fetches MCP server templates from an explicitly configured MCP registry.
type OfficialMCPSource struct {
	registryURL string
	client      *http.Client
}

// NewOfficialMCPSource creates a source that fetches from the given MCP registry URL.
// An empty registryURL disables remote fetching (fail-closed outbound network hygiene).
func NewOfficialMCPSource(registryURL string) *OfficialMCPSource {
	return NewOfficialMCPSourceWithClient(registryURL, nil)
}

// NewOfficialMCPSourceWithClient creates an MCP registry source backed by a caller-supplied
// (for example endpointpolicy-pinned) HTTP client.
func NewOfficialMCPSourceWithClient(registryURL string, client *http.Client) *OfficialMCPSource {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &OfficialMCPSource{
		registryURL: strings.TrimRight(strings.TrimSpace(registryURL), "/"),
		client:      client,
	}
}

func (o *OfficialMCPSource) Name() string        { return "official-mcp-registry" }
func (o *OfficialMCPSource) Plane() models.Plane { return models.PlaneMCPlex }

// registryEntry represents a single server from the MCP registry API.
type registryEntry struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Repository  string   `json:"repository"`
	Homepage    string   `json:"homepage"`
	Tags        []string `json:"tags"`
}

func (o *OfficialMCPSource) Fetch(ctx context.Context) ([]models.Template, error) {
	if o == nil || o.registryURL == "" {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", o.registryURL+"/api/servers", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := o.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch MCP registry: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MCP registry returned status %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil || len(raw) > 4<<20 {
		return nil, fmt.Errorf("MCP registry response exceeds 4MiB")
	}
	var entries []registryEntry
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&entries); err != nil {
		return nil, fmt.Errorf("decode MCP registry: %w", err)
	}

	templates := make([]models.Template, 0, len(entries))
	for _, entry := range entries {
		tmpl := models.Template{
			ID:          entry.Name,
			Name:        entry.Name,
			Description: entry.Description,
			Plane:       models.PlaneMCPlex,
			Source:      "official-mcp-registry",
			Category:    "mcp-server",
			Verified:    true, // Official registry entries are verified
		}
		if entry.Repository != "" {
			tmpl.Repository = entry.Repository
			tmpl.Image = entry.Repository // Use repository as image for now
		}
		if len(entry.Tags) > 0 {
			tmpl.Tags = entry.Tags
		}
		templates = append(templates, tmpl)
	}

	return templates, nil
}
