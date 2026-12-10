package aiplex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

// MemPlex wire types alias pkg/memplex so callers share identical ACL,
// TTL, redaction, and lexical+cosine search structures.
type (
	MemoryNamespace            = memplex.NamespaceSpec
	MemoryEntry                = memplex.Entry
	MemoryEntriesPage          = memplex.EntryPage
	MemorySearchResult         = memplex.SearchResult
	UpdateMemoryNamespaceInput = memplex.UpdateNamespaceInput
)

// CreateMemoryNamespaceRequest creates a governed MemPlex namespace via
// POST /api/v1/memory/namespaces.
type CreateMemoryNamespaceRequest struct {
	ID                string             `json:"id"`
	DisplayName       string             `json:"display_name,omitempty"`
	Description       string             `json:"description,omitempty"`
	Visibility        sharing.Visibility `json:"visibility,omitempty"`
	Owner             sharing.Owner      `json:"owner,omitempty"`
	Grants            []sharing.Grant    `json:"grants,omitempty"`
	MaxEntries        int                `json:"max_entries,omitempty"`
	MaxValueBytes     int                `json:"max_value_bytes,omitempty"`
	DefaultTTLSeconds int                `json:"default_ttl_seconds,omitempty"`
	MaxTTLSeconds     int                `json:"max_ttl_seconds,omitempty"`
	Tags              map[string]string  `json:"tags,omitempty"`
	EnableHooks       *bool              `json:"enable_hooks,omitempty"`
}

// UpdateMemorySharesRequest updates namespace visibility, owner, and sharing
// grants via PUT /api/v1/memory/namespaces/{id}/shares.
type UpdateMemorySharesRequest struct {
	ExpectedRevision uint64             `json:"expected_revision,omitempty"`
	Visibility       sharing.Visibility `json:"visibility"`
	Grants           []sharing.Grant    `json:"grants,omitempty"`
	Owner            *sharing.Owner     `json:"owner,omitempty"`
}

// MemoryNamespaceListResponse is returned by GET /api/v1/memory/namespaces.
type MemoryNamespaceListResponse struct {
	Namespaces []MemoryNamespace `json:"namespaces"`
}

// ListMemoryNamespacesOptions filters GET /api/v1/memory/namespaces.
type ListMemoryNamespacesOptions struct {
	OwnerPrincipalID string
	OwnerGroup       string
	Visibility       string
	Tags             map[string]string
	Query            string
}

// ListMemoryEntriesOptions filters and paginates GET /api/v1/memory/namespaces/{id}/entries.
type ListMemoryEntriesOptions struct {
	Prefix string
	Tag    string
	Tags   map[string]string
	Limit  int
	Cursor string
}

// PutMemoryEntryRequest creates or updates a memory entry via
// PUT /api/v1/memory/namespaces/{id}/entries/{key}.
type PutMemoryEntryRequest struct {
	Value            json.RawMessage   `json:"value,omitempty"`
	Text             string            `json:"text,omitempty"`
	Tags             map[string]string `json:"tags,omitempty"`
	Embedding        []float32         `json:"embedding,omitempty"`
	TTLSeconds       int               `json:"ttl_seconds,omitempty"`
	ExpiresAt        *time.Time        `json:"expires_at,omitempty"`
	ExpectedRevision *uint64           `json:"expected_revision,omitempty"`
}

// SearchMemoryRequest queries entries via POST /api/v1/memory/namespaces/{id}/search.
type SearchMemoryRequest struct {
	Query          string            `json:"query,omitempty"`
	QueryEmbedding []float32         `json:"query_embedding,omitempty"`
	Prefix         string            `json:"prefix,omitempty"`
	Tag            string            `json:"tag,omitempty"`
	Tags           map[string]string `json:"tags,omitempty"`
	Limit          int               `json:"limit,omitempty"`
}

// SearchMemoryResponse is returned by POST /api/v1/memory/namespaces/{id}/search.
type SearchMemoryResponse struct {
	Results []MemorySearchResult `json:"results"`
}

func memoryNamespacePath(id string) (string, error) {
	if err := validateResourceID(id); err != nil {
		return "", err
	}
	return "/api/v1/memory/namespaces/" + url.PathEscape(id), nil
}

func encodeMemoryKeyPath(key string) (string, error) {
	if key == "" || strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") || strings.ContainsAny(key, "\\\x00\r\n?#") {
		return "", &InputError{Message: "memory key must be a non-empty relative path without traversal"}
	}
	parts := strings.Split(key, "/")
	escaped := make([]string, len(parts))
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", &InputError{Message: "memory key contains invalid or traversal segment"}
		}
		escaped[i] = url.PathEscape(part)
	}
	return strings.Join(escaped, "/"), nil
}

func memoryEntryPath(nsID, key string) (string, error) {
	base, err := memoryNamespacePath(nsID)
	if err != nil {
		return "", err
	}
	encodedKey, err := encodeMemoryKeyPath(key)
	if err != nil {
		return "", err
	}
	return base + "/entries/" + encodedKey, nil
}

func formatTagsQueryParam(tags map[string]string) string {
	if len(tags) == 0 {
		return ""
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+tags[k])
	}
	return strings.Join(parts, ",")
}

// ListMemoryNamespaces lists MemPlex namespaces visible to the caller.
func (c *Client) ListMemoryNamespaces(ctx context.Context, opts *ListMemoryNamespacesOptions) ([]MemoryNamespace, error) {
	q := url.Values{}
	if opts != nil {
		if v := strings.TrimSpace(opts.OwnerPrincipalID); v != "" {
			q.Set("owner_principal_id", v)
		}
		if v := strings.TrimSpace(opts.OwnerGroup); v != "" {
			q.Set("owner_group", v)
		}
		if v := strings.TrimSpace(opts.Visibility); v != "" {
			q.Set("visibility", v)
		}
		if raw := formatTagsQueryParam(opts.Tags); raw != "" {
			q.Set("tags", raw)
		}
		if v := strings.TrimSpace(opts.Query); v != "" {
			q.Set("q", v)
		}
	}
	var resp MemoryNamespaceListResponse
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/memory/namespaces", q), nil, &resp); err != nil {
		return nil, err
	}
	if resp.Namespaces == nil {
		return []MemoryNamespace{}, nil
	}
	return resp.Namespaces, nil
}

// CreateMemoryNamespace creates a MemPlex namespace.
func (c *Client) CreateMemoryNamespace(ctx context.Context, req CreateMemoryNamespaceRequest) (*MemoryNamespace, error) {
	var out MemoryNamespace
	if err := c.do(ctx, http.MethodPost, "/api/v1/memory/namespaces", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetMemoryNamespace retrieves one visible MemPlex namespace by ID.
func (c *Client) GetMemoryNamespace(ctx context.Context, id string) (*MemoryNamespace, error) {
	path, err := memoryNamespacePath(id)
	if err != nil {
		return nil, err
	}
	var out MemoryNamespace
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateMemoryNamespace updates mutable metadata and quotas on a MemPlex namespace.
func (c *Client) UpdateMemoryNamespace(ctx context.Context, id string, req UpdateMemoryNamespaceInput, expectedRevision uint64) (*MemoryNamespace, error) {
	path, err := memoryNamespacePath(id)
	if err != nil {
		return nil, err
	}
	var headers map[string]string
	if expectedRevision > 0 {
		headers = map[string]string{"If-Match": strconv.FormatUint(expectedRevision, 10)}
	}
	var out MemoryNamespace
	if err := c.doWithHeaders(ctx, http.MethodPut, path, req, &out, headers); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateMemoryNamespaceShares updates sharing visibility, grants, and owner on a MemPlex namespace.
func (c *Client) UpdateMemoryNamespaceShares(ctx context.Context, id string, req UpdateMemorySharesRequest, expectedRevision uint64) (*MemoryNamespace, error) {
	path, err := memoryNamespacePath(id)
	if err != nil {
		return nil, err
	}
	var headers map[string]string
	if expectedRevision > 0 {
		headers = map[string]string{"If-Match": strconv.FormatUint(expectedRevision, 10)}
	}
	var out MemoryNamespace
	if err := c.doWithHeaders(ctx, http.MethodPut, path+"/shares", req, &out, headers); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteMemoryNamespace deletes a MemPlex namespace.
func (c *Client) DeleteMemoryNamespace(ctx context.Context, id string, expectedRevision uint64) error {
	path, err := memoryNamespacePath(id)
	if err != nil {
		return err
	}
	var headers map[string]string
	if expectedRevision > 0 {
		headers = map[string]string{"If-Match": strconv.FormatUint(expectedRevision, 10)}
	}
	return c.doWithHeaders(ctx, http.MethodDelete, path, nil, nil, headers)
}

// ListMemoryEntries lists live entries in a MemPlex namespace.
func (c *Client) ListMemoryEntries(ctx context.Context, namespace string, opts *ListMemoryEntriesOptions) (*MemoryEntriesPage, error) {
	base, err := memoryNamespacePath(namespace)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if opts != nil {
		if opts.Limit < 0 {
			return nil, inputErr("limit must not be negative")
		}
		if v := strings.TrimSpace(opts.Prefix); v != "" {
			q.Set("prefix", v)
		}
		if v := strings.TrimSpace(opts.Tag); v != "" {
			q.Set("tag", v)
		}
		if raw := formatTagsQueryParam(opts.Tags); raw != "" {
			q.Set("tags", raw)
		}
		if opts.Limit > 0 {
			q.Set("limit", strconv.Itoa(opts.Limit))
		}
		if v := strings.TrimSpace(opts.Cursor); v != "" {
			q.Set("cursor", v)
		}
	}
	var out MemoryEntriesPage
	if err := c.do(ctx, http.MethodGet, withQuery(base+"/entries", q), nil, &out); err != nil {
		return nil, err
	}
	if out.Entries == nil {
		out.Entries = []*MemoryEntry{}
	}
	return &out, nil
}

// GetMemoryEntry retrieves a live memory entry by namespace and key.
func (c *Client) GetMemoryEntry(ctx context.Context, namespace, key string) (*MemoryEntry, error) {
	path, err := memoryEntryPath(namespace, key)
	if err != nil {
		return nil, err
	}
	var out MemoryEntry
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PutMemoryEntry writes or updates a memory entry.
func (c *Client) PutMemoryEntry(ctx context.Context, namespace, key string, req PutMemoryEntryRequest, expectedRevision uint64) (*MemoryEntry, error) {
	path, err := memoryEntryPath(namespace, key)
	if err != nil {
		return nil, err
	}
	var headers map[string]string
	if expectedRevision > 0 {
		headers = map[string]string{"If-Match": strconv.FormatUint(expectedRevision, 10)}
	}
	var out MemoryEntry
	if err := c.doWithHeaders(ctx, http.MethodPut, path, req, &out, headers); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteMemoryEntry removes a memory entry.
func (c *Client) DeleteMemoryEntry(ctx context.Context, namespace, key string, expectedRevision uint64) error {
	path, err := memoryEntryPath(namespace, key)
	if err != nil {
		return err
	}
	var headers map[string]string
	if expectedRevision > 0 {
		headers = map[string]string{"If-Match": strconv.FormatUint(expectedRevision, 10)}
	}
	return c.doWithHeaders(ctx, http.MethodDelete, path, nil, nil, headers)
}

// SearchMemory searches live entries in a MemPlex namespace using lexical and/or vector scoring.
func (c *Client) SearchMemory(ctx context.Context, namespace string, req SearchMemoryRequest) ([]MemorySearchResult, error) {
	base, err := memoryNamespacePath(namespace)
	if err != nil {
		return nil, err
	}
	var resp SearchMemoryResponse
	if err := c.do(ctx, http.MethodPost, base+"/search", req, &resp); err != nil {
		return nil, err
	}
	if resp.Results == nil {
		return []MemorySearchResult{}, nil
	}
	return resp.Results, nil
}
