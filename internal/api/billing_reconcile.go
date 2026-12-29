package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/billingreconcile"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricesync"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// decodeOptionalJSON decodes a strict JSON body; an empty body leaves out
// unchanged.
func decodeOptionalJSON(r *http.Request, out any) error {
	if r == nil || r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("request body must contain a single JSON value")
	}
	return nil
}

// draftHost is the host of in-process drafting requests. They never leave the
// process: billingGateway serves them with the server's own router.
const draftHost = "http://aiplex.invalid"

// billingGateway is an http.RoundTripper that serves a drafting request with
// the server's router in process. The request carries the admin's own
// credential headers from the billing request, so the access point verifies,
// admits, limits and records the call as it does any call from that admin.
// The credential never leaves the process. X-Forwarded-For is copied so the
// per-caller limits see the same client address.
type billingGateway struct {
	handler http.Handler
	from    *http.Request
}

var forwardedCallerHeaders = []string{"Authorization", "X-Goog-Iap-Jwt-Assertion", "X-Forwarded-For"}

func (g billingGateway) RoundTrip(req *http.Request) (*http.Response, error) {
	// A fresh context: the router must not see the billing request's route
	// context or identity, only what it verifies from the headers.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := context.AfterFunc(req.Context(), cancel)
	defer stop()
	// A server-side request for the router: a clone with the path and query
	// alone, as a server receives it. Nothing here dials the network.
	in := req.Clone(ctx)
	if in.Body == nil {
		in.Body = http.NoBody
	}
	in.URL = &url.URL{Path: req.URL.Path, RawPath: req.URL.RawPath, RawQuery: req.URL.RawQuery}
	in.Header.Del("Authorization")
	for _, name := range forwardedCallerHeaders {
		for _, v := range g.from.Header.Values(name) {
			in.Header.Add(name, v)
		}
	}
	in.RequestURI = req.URL.RequestURI()
	in.Host, in.RemoteAddr, in.TLS = g.from.Host, g.from.RemoteAddr, g.from.TLS
	rec := httptest.NewRecorder()
	g.handler.ServeHTTP(rec, in)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

// DraftPriceMapping serves POST /api/v1/billing/price-mapping/draft. A model,
// through the named access point, drafts entries for SKUs the mapping does
// not name. The drafts are returned with status proposed and are not stored.
func (h *BillingHandler) DraftPriceMapping(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.admin(w, r)
	if !ok || !h.require(w, r, BillingAccountSetting) {
		return
	}
	var req struct {
		AccessPoint string `json:"access_point"`
		Model       string `json:"model"`
	}
	if err := decodeStrictJSON(r, &req); err != nil || !accessPointIDPattern.MatchString(req.AccessPoint) || !accessPointModelPattern.MatchString(req.Model) {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "the body must be {\"access_point\": \"<id>\", \"model\": \"<model id the access point serves>\"}")
		return
	}
	if h.Gateway == nil {
		Error(w, r, http.StatusServiceUnavailable, "DRAFTING_UNAVAILABLE", "drafting through an access point is not available on this server")
		return
	}
	doc, err := h.loadMapping(r.Context(), tenant)
	if err != nil {
		mappingStoreError(w, r, err)
		return
	}
	snap, err := h.fetchPrices(r.Context())
	if err != nil {
		writeBillingError(w, r, err)
		return
	}
	snap, left := limitDraft(snap, doc.Mapping, draftMaxSKUs)
	d := pricesync.Drafter{
		HTTP:    &http.Client{Transport: billingGateway{handler: h.Gateway, from: r}, Timeout: 5 * time.Minute},
		BaseURL: draftHost, AccessPoint: req.AccessPoint, Model: req.Model,
	}
	proposed, notes := pricesync.DraftMissing(r.Context(), d, doc.Mapping, snap)
	if proposed == nil {
		proposed = []pricesync.Entry{}
	}
	if left > 0 {
		notes = append(notes, fmt.Sprintf("%d more unmapped SKU(s) were not sent (at most %d per request); save the reviewed drafts as accepted or rejected and draft again", left, draftMaxSKUs))
	}
	JSON(w, http.StatusOK, map[string]any{"proposed": proposed, "warnings": notes})
}

// draftMaxSKUs bounds one drafting request: five model calls of
// pricesync.DraftBatchSize SKUs.
const draftMaxSKUs = 5 * pricesync.DraftBatchSize

// limitDraft keeps the mapped SKUs and the first max unmapped ones (by id),
// and says how many unmapped SKUs it left out.
func limitDraft(snap pricesync.Snapshot, m pricesync.Mapping, max int) (pricesync.Snapshot, int) {
	skus := append([]pricesync.SKU{}, snap.SKUs...)
	sort.SliceStable(skus, func(i, j int) bool { return skus[i].ID < skus[j].ID })
	kept, unmapped, left := skus[:0], map[string]bool{}, 0
	for _, s := range skus {
		if !m.Has(s.ID) && !unmapped[s.ID] {
			if len(unmapped) >= max {
				left++
				continue
			}
			unmapped[s.ID] = true
		}
		kept = append(kept, s)
	}
	snap.SKUs = kept
	return snap, left
}

const (
	reconcileMaxWindow = 93 * 24 * time.Hour
	reconcileProvider  = "google"
	bigQueryPermission = "bigquery.jobs.create in the job project and bigquery.tables.getData on the export table (for example BigQuery Job User and BigQuery Data Viewer)"
)

// parseReconcileTime reads a duration ago (72h, 7d) or an RFC3339 time.
func parseReconcileTime(v string, now time.Time) (time.Time, error) {
	v = strings.TrimSpace(v)
	if days, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 {
			return time.Time{}, fmt.Errorf("%q is not a number of days", v)
		}
		return now.Add(-time.Duration(n) * 24 * time.Hour), nil
	}
	if d, err := time.ParseDuration(v); err == nil {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("%q must be positive", v)
		}
		return now.Add(-d), nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is neither a duration like 72h or 7d nor an RFC3339 time", v)
	}
	return t.UTC(), nil
}

type reconcileBody struct {
	Since     string `json:"since"`
	Until     string `json:"until"`
	Tolerance string `json:"tolerance"`
	Compare   string `json:"compare"`
}

func (b reconcileBody) request(table billingreconcile.Table, jobProject string, now time.Time) (billingreconcile.Request, error) {
	req := billingreconcile.Request{Table: table, JobProject: jobProject, Provider: reconcileProvider, Until: now, Now: now, Compare: billingreconcile.CompareGross}
	since := b.Since
	if since == "" {
		since = "72h"
	}
	from, err := parseReconcileTime(since, now)
	if err != nil {
		return req, fmt.Errorf("since: %v", err)
	}
	req.Since = from
	if b.Until != "" {
		if req.Until, err = parseReconcileTime(b.Until, now); err != nil {
			return req, fmt.Errorf("until: %v", err)
		}
	}
	if !req.Since.Before(req.Until) || req.Until.After(now) {
		return req, errors.New("since must be before until, and until not in the future")
	}
	if req.Until.Sub(req.Since) > reconcileMaxWindow {
		return req, fmt.Errorf("the window is at most %d days", int(reconcileMaxWindow.Hours()/24))
	}
	tolerance := b.Tolerance
	if tolerance == "" {
		tolerance = "2%"
	}
	if req.Tolerance, err = billingreconcile.ParseTolerance(tolerance); err != nil {
		return req, errors.New(strings.ReplaceAll(err.Error(), "--tolerance", "tolerance"))
	}
	switch b.Compare {
	case "", billingreconcile.CompareGross:
	case billingreconcile.CompareNet:
		req.Compare = billingreconcile.CompareNet
	default:
		return req, errors.New("compare must be gross or net")
	}
	return req, nil
}

// Reconcile serves POST /api/v1/billing/reconcile: the configured Cloud
// Billing export, read with the server identity, against the tenant's usage
// ledger. It answers the report `aiplex usage reconcile -o json` prints;
// rows that do not reconcile are in the report (ok false), not an error.
func (h *BillingHandler) Reconcile(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.admin(w, r)
	if !ok || !h.require(w, r, BillingExportTableSetting) {
		return
	}
	var body reconcileBody
	if err := decodeOptionalJSON(r, &body); err != nil {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "the body must be {\"since\": \"72h\", \"tolerance\": \"2%\", \"compare\": \"gross\"|\"net\"}; every field is optional")
		return
	}
	table, err := billingreconcile.ParseTable(h.Settings.ExportTable)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "BILLING_NOT_CONFIGURED", "AIPLEX_BILLING_EXPORT_TABLE is not project.dataset.table")
		return
	}
	req, err := body.request(table, h.Settings.JobProject, h.now().UTC().Truncate(time.Second))
	if err != nil {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if h.Ledger == nil {
		Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_UNAVAILABLE", "the usage ledger is not enabled on this server")
		return
	}
	if h.BigQuery == nil {
		errNoGoogleIdentity.write(w, r)
		return
	}
	bq, err := h.BigQuery(r.Context())
	if err != nil {
		errNoGoogleIdentity.write(w, r)
		return
	}
	summarize := func(ctx context.Context, provider string, since, until time.Time) (*usageledger.Summary, error) {
		q := billingreconcile.SummaryQuery(provider, since, until)
		q.WriteLoss = h.WriteLoss
		s, err := usageledger.Summarize(ctx, h.Ledger, tenant, q)
		return &s, err
	}
	report, err := billingreconcile.Run(r.Context(), bq, summarize, req)
	switch {
	case errors.Is(err, billingreconcile.ErrSummaryTruncated):
		Error(w, r, http.StatusUnprocessableEntity, "USAGE_SUMMARY_TRUNCATED", "the usage summary was truncated, so AIPlex totals would be low; narrow the window with since and until")
	case errors.Is(err, billingreconcile.ErrSummary):
		Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_UNAVAILABLE", "the usage ledger could not be read")
	case err != nil:
		billingUpstreamError(w, r, bigQueryPermission, err)
	default:
		JSON(w, http.StatusOK, report)
	}
}
