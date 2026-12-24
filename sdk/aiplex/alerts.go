package aiplex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
)

// Alert wire types alias pkg/alerts.
type (
	AlertWebhookSpec    = alerts.WebhookSpec
	AlertDeliveryResult = alerts.DeliveryResult
	// AlertEventCatalog is returned by GET /api/v1/alerts/event-types.
	// EventTypes is empty when the server is release 2.2 or earlier.
	AlertEventCatalog = alerts.Catalog
	AlertEventType    = alerts.EventType
)

// AlertWebhookRecord is a stored alert webhook configuration with its revision.
type AlertWebhookRecord struct {
	ID       string           `json:"id"`
	Revision uint64           `json:"revision"`
	Spec     AlertWebhookSpec `json:"spec"`
}

func alertWebhookPath(id string) (string, error) {
	if err := validateResourceID(id); err != nil {
		return "", err
	}
	return "/api/v1/alerts/webhooks/" + url.PathEscape(id), nil
}

// ListAlertEventTypes returns supported alert event names and payload formats.
func (c *Client) ListAlertEventTypes(ctx context.Context) (*AlertEventCatalog, error) {
	var out AlertEventCatalog
	if err := c.do(ctx, http.MethodGet, "/api/v1/alerts/event-types", nil, &out); err != nil {
		return nil, err
	}
	if out.Events == nil {
		out.Events = []string{}
	}
	if out.Formats == nil {
		out.Formats = []string{}
	}
	return &out, nil
}

// ListAlertWebhooks returns all alert webhooks for the caller's tenant.
func (c *Client) ListAlertWebhooks(ctx context.Context) ([]AlertWebhookRecord, error) {
	var resp struct {
		Webhooks []AlertWebhookRecord `json:"webhooks"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/alerts/webhooks", nil, &resp); err != nil {
		return nil, err
	}
	if resp.Webhooks == nil {
		return []AlertWebhookRecord{}, nil
	}
	return resp.Webhooks, nil
}

// GetAlertWebhook returns one alert webhook and its current revision.
func (c *Client) GetAlertWebhook(ctx context.Context, id string) (*AlertWebhookRecord, error) {
	path, err := alertWebhookPath(id)
	if err != nil {
		return nil, err
	}
	var out AlertWebhookRecord
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PutAlertWebhook creates (expectedRevision 0) or replaces an alert webhook
// using If-Match CAS revision checking.
func (c *Client) PutAlertWebhook(ctx context.Context, spec AlertWebhookSpec, expectedRevision uint64) (*AlertWebhookRecord, error) {
	path, err := alertWebhookPath(spec.ID)
	if err != nil {
		return nil, err
	}
	var headers map[string]string
	if expectedRevision > 0 {
		headers = map[string]string{"If-Match": strconv.FormatUint(expectedRevision, 10)}
	} else {
		headers = map[string]string{"If-Match": "0"}
	}
	var out AlertWebhookRecord
	if err := c.doWithHeaders(ctx, http.MethodPut, path, spec, &out, headers); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteAlertWebhook deletes an alert webhook at expectedRevision (> 0).
func (c *Client) DeleteAlertWebhook(ctx context.Context, id string, expectedRevision uint64) error {
	path, err := alertWebhookPath(id)
	if err != nil {
		return err
	}
	if expectedRevision == 0 {
		return inputErr("positive expected revision required")
	}
	return c.doWithHeaders(ctx, http.MethodDelete, path, nil, nil, map[string]string{
		"If-Match": strconv.FormatUint(expectedRevision, 10),
	})
}

// TestAlertWebhook dispatches a synthetic test event to the named webhook.
func (c *Client) TestAlertWebhook(ctx context.Context, id string) (*AlertDeliveryResult, error) {
	path, err := alertWebhookPath(id)
	if err != nil {
		return nil, err
	}
	var out AlertDeliveryResult
	if err := c.do(ctx, http.MethodPost, path+"/test", struct{}{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
