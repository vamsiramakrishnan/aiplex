package aiplex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/roster"
)

// Licensed roster aliases and wire receipts matching /api/v1/usage/licensed-roster*.
type LicensedRosterSeat = roster.Seat

// LicensedRosterList holds one prefix-scoped page of licensed roster seats.
type LicensedRosterList struct {
	RosterID      string               `json:"roster_id"`
	Items         []LicensedRosterSeat `json:"items"`
	NextCursor    string               `json:"next_cursor,omitempty"`
	TotalReturned int                  `json:"total_returned"`
}

// LicensedRosterSyncRequest imports or reconciles up to 25,000 seats.
type LicensedRosterSyncRequest struct {
	RosterID string               `json:"roster_id,omitempty"`
	Mode     string               `json:"mode,omitempty"`
	Seats    []LicensedRosterSeat `json:"seats"`
}

// LicensedRosterSyncReceipt returns a compact summary of one sync operation.
type LicensedRosterSyncReceipt struct {
	RosterID    string `json:"roster_id"`
	Mode        string `json:"mode"`
	Received    int    `json:"received"`
	Upserted    int    `json:"upserted"`
	Deleted     int    `json:"deleted"`
	ActiveSeats int    `json:"active_seats"`
	Chunks      int    `json:"chunks"`
	ChunkSize   int    `json:"chunk_size"`
}

// LicensedRosterDeleteReceipt summarizes deleting all seats under one roster.
type LicensedRosterDeleteReceipt struct {
	RosterID string `json:"roster_id"`
	Deleted  int    `json:"deleted"`
	Chunks   int    `json:"chunks"`
}

// LicensedRosterQuery filters and paginates ListLicensedRoster.
type LicensedRosterQuery struct {
	RosterID string
	Limit    int
	Cursor   string
}

// ListLicensedRoster lists one page of seats from a tenant's licensed roster (admin only).
func (c *Client) ListLicensedRoster(ctx context.Context, opts ...LicensedRosterQuery) (*LicensedRosterList, error) {
	if len(opts) > 1 {
		return nil, inputErr("at most one LicensedRosterQuery option is allowed")
	}
	q := url.Values{}
	if len(opts) == 1 {
		if opts[0].RosterID != "" {
			if !roster.ValidRosterID(opts[0].RosterID) {
				return nil, inputErr("invalid roster_id")
			}
			q.Set("roster_id", opts[0].RosterID)
		}
		if opts[0].Limit > 0 {
			q.Set("limit", strconv.Itoa(opts[0].Limit))
		}
		if opts[0].Cursor != "" {
			q.Set("cursor", opts[0].Cursor)
		}
	}
	var out LicensedRosterList
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/usage/licensed-roster", q), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SyncLicensedRoster imports or reconciles a licensed-user seat roster (admin only).
func (c *Client) SyncLicensedRoster(ctx context.Context, req LicensedRosterSyncRequest) (*LicensedRosterSyncReceipt, error) {
	if req.RosterID != "" && !roster.ValidRosterID(req.RosterID) {
		return nil, inputErr("invalid roster_id")
	}
	if len(req.Seats) > roster.MaxRosterSyncSeats {
		return nil, inputErr("at most %d seats permitted per sync request", roster.MaxRosterSyncSeats)
	}
	var out LicensedRosterSyncReceipt
	if err := c.do(ctx, http.MethodPost, "/api/v1/usage/licensed-roster:sync", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteLicensedRoster deletes every seat in the named roster idempotently (admin only).
func (c *Client) DeleteLicensedRoster(ctx context.Context, rosterID string) (*LicensedRosterDeleteReceipt, error) {
	rosterID = strings.TrimSpace(rosterID)
	if !roster.ValidRosterID(rosterID) {
		return nil, inputErr("invalid roster_id")
	}
	path := "/api/v1/usage/licensed-roster/" + url.PathEscape(rosterID)
	if err := validateAPIPath(path); err != nil {
		return nil, err
	}
	var out LicensedRosterDeleteReceipt
	if err := c.do(ctx, http.MethodDelete, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
