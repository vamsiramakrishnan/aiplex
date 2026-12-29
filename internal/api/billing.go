package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2/google"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/billingreconcile"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricesync"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// PriceMappingKind is the tenant resource kind holding the reviewed SKU
// mapping of price sync. A tenant has one, with id billingMappingID.
const PriceMappingKind = "price-mapping"

const billingMappingID = "default"

// Billing setting names, as the missing list and the setup check name them.
const (
	BillingAccountSetting     = "AIPLEX_BILLING_ACCOUNT"
	BillingExportTableSetting = "AIPLEX_BILLING_EXPORT_TABLE"
)

// Google identity kinds of GET /api/v1/billing/config.
const (
	BillingIdentityWorkload    = "workload"
	BillingIdentityADC         = "adc"
	BillingIdentityUnavailable = "unavailable"
)

// BillingSettings are the deployment's billing settings (server configuration,
// already validated). They name resources only: credentials are the server's
// own Google identity.
type BillingSettings struct {
	Account          string // XXXXXX-XXXXXX-XXXXXX
	ExportTable      string // project.dataset.table
	Service          string // Google billing service id of the synced SKUs
	JobProject       string // project that runs the reconciliation query
	PricingEndpoint  string // replaces the Cloud Billing API endpoint (tests)
	BigQueryEndpoint string // replaces the BigQuery endpoint (tests)
}

// Missing names the settings that are not set.
func (s BillingSettings) Missing() []string {
	out := []string{}
	if s.Account == "" {
		out = append(out, BillingAccountSetting)
	}
	if s.ExportTable == "" {
		out = append(out, BillingExportTableSetting)
	}
	return out
}

// BillingHandler serves /api/v1/billing: price sync from the deployment's
// billing account and reconciliation with its Cloud Billing export, for
// administrators, with the server's Google identity.
type BillingHandler struct {
	Settings    BillingSettings
	Store       resources.Store
	Ledger      usageledger.Store
	WriteLoss   *usageledger.WriteLossTracker
	Tenant      TenantResolver
	Development bool
	// Gateway serves drafting calls in process: it is the router the server
	// serves, so the access point admits, limits and records the call as any
	// other. Nil refuses drafting.
	Gateway http.Handler
	// Identity reports the kind of Google identity the server has.
	Identity func(context.Context) string
	// Pricing and BigQuery build the Google clients; tests replace them.
	Pricing  func(context.Context) (*pricesync.Client, error)
	BigQuery func(context.Context) (*billingreconcile.Client, error)
	Now      func() time.Time
}

// NewBillingHandler uses Application Default Credentials (workload identity
// on Google Cloud) for both Google APIs.
func NewBillingHandler(settings BillingSettings) *BillingHandler {
	h := &BillingHandler{Settings: settings, Identity: DetectGoogleIdentity, Now: time.Now}
	h.Pricing = func(ctx context.Context) (*pricesync.Client, error) {
		c, err := pricesync.NewADCClient(ctx)
		if err != nil {
			return nil, err
		}
		c.Endpoint = settings.PricingEndpoint
		return c, nil
	}
	h.BigQuery = func(ctx context.Context) (*billingreconcile.Client, error) {
		return billingreconcile.NewClient(ctx, settings.BigQueryEndpoint)
	}
	return h
}

// DetectGoogleIdentity finds Application Default Credentials without
// requesting a token: credentials without a JSON file come from the metadata
// server (workload identity, or the attached service account).
func DetectGoogleIdentity(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	creds, err := google.FindDefaultCredentials(ctx, pricesync.BillingScope)
	switch {
	case err != nil:
		return BillingIdentityUnavailable
	case len(creds.JSON) == 0:
		return BillingIdentityWorkload
	default:
		return BillingIdentityADC
	}
}

// Mount attaches the billing routes under /api/v1.
func (h *BillingHandler) Mount(r chi.Router) {
	r.Route("/billing", func(r chi.Router) {
		r.Get("/config", h.Config)
		r.Get("/price-mapping", h.GetPriceMapping)
		r.Put("/price-mapping", h.PutPriceMapping)
		r.Post("/price-mapping/draft", h.DraftPriceMapping)
		r.Post("/prices/plan", h.PlanPrices)
		r.Post("/prices/apply", h.ApplyPrices)
		r.Post("/reconcile", h.Reconcile)
	})
}

func (h *BillingHandler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// admin checks the admin role and returns the verified tenant.
func (h *BillingHandler) admin(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "billing requires the admin role")
		return "", false
	}
	if h.Tenant == nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
		return "", false
	}
	tenant, err := h.Tenant(r)
	if err != nil || tenant == "" {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
		return "", false
	}
	return tenant, true
}

// require answers 503 BILLING_NOT_CONFIGURED when the setting a route needs
// is absent, naming every absent setting.
func (h *BillingHandler) require(w http.ResponseWriter, r *http.Request, setting string) bool {
	missing := h.Settings.Missing()
	for _, m := range missing {
		if m == setting {
			Error(w, r, http.StatusServiceUnavailable, "BILLING_NOT_CONFIGURED",
				fmt.Sprintf("billing is not configured: %s is not set (missing: %s); set it on every replica and restart them, see docs/price-sync.md", setting, strings.Join(missing, ", ")))
			return false
		}
	}
	return true
}

// BillingConfig is GET /api/v1/billing/config.
type BillingConfig struct {
	Configured     bool     `json:"configured"`
	BillingAccount string   `json:"billing_account"`
	ExportTable    string   `json:"export_table"`
	Service        string   `json:"service"`
	Identity       string   `json:"identity"`
	Missing        []string `json:"missing"`
}

// Config reports the billing settings and the kind of Google identity the
// server has. It never reports a credential.
func (h *BillingHandler) Config(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	identity := BillingIdentityUnavailable
	if h.Identity != nil {
		identity = h.Identity(r.Context())
	}
	missing := h.Settings.Missing()
	JSON(w, http.StatusOK, BillingConfig{
		Configured: len(missing) == 0, BillingAccount: h.Settings.Account, ExportTable: h.Settings.ExportTable,
		Service: h.Settings.Service, Identity: identity, Missing: missing,
	})
}

// PriceMappingDocument is the stored mapping with its revision and digest.
type PriceMappingDocument struct {
	Mapping  pricesync.Mapping `json:"mapping"`
	Revision uint64            `json:"revision"`
	Digest   string            `json:"digest"`
}

var errMappingUnreadable = errors.New("the saved price mapping is not valid")

// loadMapping reads the tenant's mapping. None saved is an empty mapping at
// revision 0. A saved mapping that does not decode or validate is an error:
// it is never treated as empty.
func (h *BillingHandler) loadMapping(ctx context.Context, tenant string) (PriceMappingDocument, error) {
	if h.Store == nil {
		return PriceMappingDocument{}, errors.New("resource store unavailable")
	}
	doc := PriceMappingDocument{Mapping: pricesync.Mapping{Version: pricesync.MappingVersion}.Canonical()}
	rec, err := h.Store.Get(ctx, tenant, PriceMappingKind, billingMappingID)
	switch {
	case errors.Is(err, resources.ErrNotFound):
	case err != nil:
		return PriceMappingDocument{}, err
	default:
		var m pricesync.Mapping
		dec := json.NewDecoder(strings.NewReader(string(rec.Spec)))
		dec.DisallowUnknownFields()
		if dec.Decode(&m) != nil || m.Validate() != nil {
			return PriceMappingDocument{}, errMappingUnreadable
		}
		doc.Mapping, doc.Revision = m.Canonical(), rec.Revision
	}
	digest, err := doc.Mapping.Digest()
	if err != nil {
		return PriceMappingDocument{}, err
	}
	doc.Digest = digest
	return doc, nil
}

func mappingStoreError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errMappingUnreadable) {
		Error(w, r, http.StatusServiceUnavailable, "PRICE_MAPPING_UNAVAILABLE", "the saved price mapping is not valid; replace it with PUT /api/v1/billing/price-mapping")
		return
	}
	Error(w, r, http.StatusServiceUnavailable, "RESOURCES_UNAVAILABLE", "saved resources are unavailable")
}

// GetPriceMapping serves GET /api/v1/billing/price-mapping.
func (h *BillingHandler) GetPriceMapping(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.admin(w, r)
	if !ok || !h.require(w, r, BillingAccountSetting) {
		return
	}
	doc, err := h.loadMapping(r.Context(), tenant)
	if err != nil {
		mappingStoreError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, doc)
}

// PutPriceMapping serves PUT /api/v1/billing/price-mapping. expected_digest
// is the digest the change was made from ("" when none is saved); another
// digest answers 409 PRICE_MAPPING_CONFLICT.
func (h *BillingHandler) PutPriceMapping(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.admin(w, r)
	if !ok || !h.require(w, r, BillingAccountSetting) {
		return
	}
	var req struct {
		Mapping        *pricesync.Mapping `json:"mapping"`
		ExpectedDigest string             `json:"expected_digest"`
	}
	if err := decodeStrictJSON(r, &req); err != nil || req.Mapping == nil {
		Error(w, r, http.StatusBadRequest, "INVALID_PRICE_MAPPING", "the body must be {\"mapping\": {...}, \"expected_digest\": \"...\"} with no other fields")
		return
	}
	next := *req.Mapping
	if next.Version == 0 {
		next.Version = pricesync.MappingVersion
	}
	next = next.Canonical()
	if err := next.ValidateEntries(); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_PRICE_MAPPING", err.Error())
		return
	}
	current, err := h.loadMapping(r.Context(), tenant)
	if err != nil && !errors.Is(err, errMappingUnreadable) {
		mappingStoreError(w, r, err)
		return
	}
	if err == nil && req.ExpectedDigest != current.Digest && (current.Revision > 0 || req.ExpectedDigest != "") {
		Error(w, r, http.StatusConflict, "PRICE_MAPPING_CONFLICT", "the price mapping changed since it was read; read it again and reapply the change")
		return
	}
	if err != nil {
		// An unreadable saved mapping can only be replaced from its revision.
		rec, gerr := h.Store.Get(r.Context(), tenant, PriceMappingKind, billingMappingID)
		if gerr != nil {
			mappingStoreError(w, r, gerr)
			return
		}
		current = PriceMappingDocument{Revision: rec.Revision}
	}
	h.saveMapping(w, r, tenant, next, current)
}

func (h *BillingHandler) saveMapping(w http.ResponseWriter, r *http.Request, tenant string, next pricesync.Mapping, current PriceMappingDocument) {
	digest, err := next.Digest()
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "INTERNAL", "the price mapping could not be encoded")
		return
	}
	if digest == current.Digest && current.Revision > 0 {
		JSON(w, http.StatusOK, current)
		return
	}
	raw, err := json.Marshal(next)
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "INTERNAL", "the price mapping could not be encoded")
		return
	}
	if len(raw) > 1<<20 {
		Error(w, r, http.StatusBadRequest, "INVALID_PRICE_MAPPING", "the price mapping is larger than 1 MiB; mark unneeded SKUs ignored without notes, or remove them")
		return
	}
	saved, err := h.Store.Put(r.Context(), resources.Record{TenantID: tenant, Kind: PriceMappingKind, ID: billingMappingID, Spec: raw}, current.Revision)
	if errors.Is(err, resources.ErrConflict) {
		Error(w, r, http.StatusConflict, "PRICE_MAPPING_CONFLICT", "the price mapping changed since it was read; read it again and reapply the change")
		return
	}
	if err != nil {
		mappingStoreError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, PriceMappingDocument{Mapping: next, Revision: saved.Revision, Digest: digest})
}

// billingUpstreamError answers a failed Google call: 403
// BILLING_PERMISSION_DENIED when Google refused the server's identity, naming
// the permission, and 502 UPSTREAM_UNAVAILABLE otherwise. Messages hold
// Google's error text and resource names, never a credential.
func billingUpstreamError(w http.ResponseWriter, r *http.Request, permission string, err error) {
	status, msg := 0, err.Error()
	var pe *pricesync.APIError
	var be *billingreconcile.APIError
	switch {
	case errors.As(err, &pe):
		status, msg = pe.StatusCode, pe.Message
	case errors.As(err, &be):
		status, msg = be.StatusCode, be.Message
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		Error(w, r, http.StatusForbidden, "BILLING_PERMISSION_DENIED",
			fmt.Sprintf("Google refused the server's identity (HTTP %d: %s); grant it %s", status, msg, permission))
		return
	}
	Error(w, r, http.StatusBadGateway, "UPSTREAM_UNAVAILABLE", "Google could not be read: "+msg)
}
