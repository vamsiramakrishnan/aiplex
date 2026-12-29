package apiserver

import (
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
)

// billingSettings are the validated billing settings of the configuration.
func billingSettings(cfg *config.Config) api.BillingSettings {
	return api.BillingSettings{
		Account: cfg.BillingAccount, ExportTable: cfg.BillingExportTable, Service: cfg.BillingService,
		JobProject: cfg.BillingJobProject, PricingEndpoint: cfg.BillingPricingEndpoint, BigQueryEndpoint: cfg.BillingBigQueryEndpoint,
	}
}

// newBillingHandler serves /api/v1/billing with the server's own Google
// identity. Its drafting gateway is the server's router, set once it is built.
func newBillingHandler(cfg *config.Config, st serverStorage, usageH *api.UsageHandler, connectedH *api.ConnectedHandler) *api.BillingHandler {
	h := api.NewBillingHandler(billingSettings(cfg))
	h.Store, h.Tenant, h.Development = st.resources, connectedH.Tenant, cfg.DevelopmentMode
	if usageH != nil {
		h.Ledger, h.WriteLoss = usageH.Ledger, usageH.WriteLoss
	}
	return h
}
