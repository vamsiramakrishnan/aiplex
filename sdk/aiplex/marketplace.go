package aiplex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
)

// Marketplace plane constants supported by ListMarketplace and GetMarketplaceAnalytics.
const (
	MarketplacePlaneSkill  = marketplace.PlaneSkill
	MarketplacePlaneTool   = marketplace.PlaneTool
	MarketplacePlaneAgent  = marketplace.PlaneAgent
	MarketplacePlaneModel  = marketplace.PlaneModel
	MarketplacePlaneMemory = marketplace.PlaneMemory
)

// Marketplace wire types alias pkg/marketplace so SDK consumers and the API
// server share identical JSON encoding and unknown-is-never-zero semantics.
type (
	MarketplaceCatalogEntry       = marketplace.CatalogEntry
	MarketplaceCatalogPage        = marketplace.CatalogPage
	MarketplaceAnalyticsRow       = marketplace.AnalyticsRow
	MarketplaceVersionDelta       = marketplace.VersionDelta
	MarketplaceSkillActivationRow = marketplace.SkillActivationAnalytics
	MarketplaceAnalyticsReport    = marketplace.AnalyticsReport
)

// MarketplaceListOptions filters and paginates a marketplace catalog query.
// Zero-valued fields are omitted from the request query string.
type MarketplaceListOptions struct {
	Plane             string
	Query             string
	Tag               string
	MinTrustTier      string
	Visibility        string
	IncludeUnadmitted bool
	Limit             int
	Offset            int
}

func (o MarketplaceListOptions) values() (url.Values, error) {
	if o.Limit < 0 {
		return nil, inputErr("limit must not be negative")
	}
	if o.Offset < 0 {
		return nil, inputErr("offset must not be negative")
	}
	q := url.Values{}
	for k, v := range map[string]string{
		"plane":          o.Plane,
		"q":              o.Query,
		"tag":            o.Tag,
		"min_trust_tier": o.MinTrustTier,
		"visibility":     o.Visibility,
	} {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			q.Set(k, trimmed)
		}
	}
	if o.IncludeUnadmitted {
		q.Set("include_unadmitted", "true")
	}
	if o.Limit > 0 {
		q.Set("limit", strconv.Itoa(o.Limit))
	}
	if o.Offset > 0 {
		q.Set("offset", strconv.Itoa(o.Offset))
	}
	return q, nil
}

// MarketplaceAnalyticsOptions filters and bounds a marketplace analytics query.
// Zero-valued fields are omitted from the request query string.
type MarketplaceAnalyticsOptions struct {
	Plane           string
	ResourceID      string
	Since           time.Time
	Until           time.Time
	IncludeReported bool
	Limit           int
}

func (o MarketplaceAnalyticsOptions) values() (url.Values, error) {
	if o.Limit < 0 {
		return nil, inputErr("limit must not be negative")
	}
	if !o.Since.IsZero() && !o.Until.IsZero() && o.Until.Before(o.Since) {
		return nil, inputErr("until must not precede since")
	}
	q := url.Values{}
	if v := strings.TrimSpace(o.Plane); v != "" {
		q.Set("plane", v)
	}
	if v := strings.TrimSpace(o.ResourceID); v != "" {
		q.Set("resource_id", v)
	}
	if !o.Since.IsZero() {
		q.Set("since", o.Since.UTC().Format(time.RFC3339Nano))
	}
	if !o.Until.IsZero() {
		q.Set("until", o.Until.UTC().Format(time.RFC3339Nano))
	}
	if o.IncludeReported {
		q.Set("include_reported", "true")
	}
	if o.Limit > 0 {
		q.Set("limit", strconv.Itoa(o.Limit))
	}
	return q, nil
}

// ListMarketplace returns one page of sanitized, sharing-authorized, and
// policy-filtered marketplace catalog entries across skills, tools, and agents.
func (c *Client) ListMarketplace(ctx context.Context, opts *MarketplaceListOptions) (*marketplace.CatalogPage, error) {
	var q url.Values
	if opts != nil {
		var err error
		q, err = opts.values()
		if err != nil {
			return nil, err
		}
	}
	var out marketplace.CatalogPage
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/marketplace", q), nil, &out); err != nil {
		return nil, err
	}
	if out.Entries == nil {
		out.Entries = []marketplace.CatalogEntry{}
	}
	return &out, nil
}

// GetMarketplaceAnalytics returns authoritative managed usage, success rate,
// p50/p95 latency, cost, and version deltas for marketplace assets.
func (c *Client) GetMarketplaceAnalytics(ctx context.Context, opts *MarketplaceAnalyticsOptions) (*marketplace.AnalyticsReport, error) {
	var q url.Values
	if opts != nil {
		var err error
		q, err = opts.values()
		if err != nil {
			return nil, err
		}
	}
	var out marketplace.AnalyticsReport
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/marketplace/analytics", q), nil, &out); err != nil {
		return nil, err
	}
	if out.Rows == nil {
		out.Rows = []marketplace.AnalyticsRow{}
	}
	if out.Deltas == nil {
		out.Deltas = []marketplace.VersionDelta{}
	}
	return &out, nil
}
