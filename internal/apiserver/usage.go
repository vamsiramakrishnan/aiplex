package apiserver

import (
	"context"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// configureUsageLedger selects the ledger store matching the registry store
// (SQLite, PostgreSQL, or Firestore when configured, memory otherwise) and
// attaches the recorder to the managed handlers and legacy LLM usage reports.
func configureUsageLedger(ctx context.Context, store registry.Store, cfg *config.Config, connected *api.ConnectedHandler, llm *api.LLMHandler, closers *[]func()) (*api.UsageHandler, error) {
	var ledger usageledger.Store
	if durable, ok := store.(interface {
		UsageLedger(time.Duration) usageledger.Store
	}); ok {
		ledger = durable.UsageLedger(cfg.EffectiveUsageRetention())
	} else {
		ledger = newMemoryUsageLedger(cfg)
	}
	var err error
	if ledger, err = wrapUsageLedgerBigQuery(ctx, ledger, cfg, closers); err != nil {
		return nil, err
	}
	writeLoss := usageledger.NewWriteLossTracker()
	recorder := usageledger.NewRecorder(
		ledger,
		usageledger.WithWriteLossTracker(writeLoss),
		usageledger.WithErrorHandler(api.LogAndCountUsageWriteFailure),
	)
	registerRecorderFlushCloser(recorder, closers)
	connected.Ledger = recorder
	connected.ConfigureSharingAndTrust(ledger, nil)
	llm.WithUsageLedger(recorder, connected.Tenant, connected.ModelPrices)
	handler := api.NewUsageHandler(ledger, connected.Tenant, cfg.DevelopmentMode)
	handler.Store = connected.Store
	handler.Recorder = recorder
	handler.MaskSalt = cfg.UsageMaskSalt
	handler.Prices = connected.ModelPrices
	handler.WriteLoss = writeLoss
	return handler, nil
}

// newMemoryUsageLedger honors the configured retention window like the durable
// stores do. WithRetention ignores zero, and EffectiveUsageRetention never
// returns zero, so the window is always explicit.
func newMemoryUsageLedger(cfg *config.Config) usageledger.Store {
	return usageledger.NewMemoryStore(usageledger.WithRetention(cfg.EffectiveUsageRetention()))
}

// mountHookPolicies serves /api/v1/hooks/policies: hook-policy tenant
// resources on the shared revisioned resource handler, plus a dry run.
func mountHookPolicies(r chi.Router, connected *api.ConnectedHandler) {
	r.Route("/hooks/policies", func(r chi.Router) {
		resourceRoutes(r, connected, api.HookPolicyKind)
		r.Post("/{id}/test", connected.TestHookPolicy)
	})
}

// mountAccessPolicies serves /api/v1/policies: tenant access-policy resources
// on the shared revisioned resource handler plus dry-run explain, project, and test.
func mountAccessPolicies(r chi.Router, connected *api.ConnectedHandler) {
	r.Route("/policies", func(r chi.Router) {
		resourceRoutes(r, connected, api.AccessPolicyKind)
		r.Post("/explain", connected.ExplainAccessPolicy)
		r.Post("/project", connected.ProjectAccessPolicy)
		r.Post("/{id}/test", connected.TestAccessPolicy)
	})
}

// mountUsageLedger serves /api/v1/usage. Prices are tenant resources of kind
// model-price and use the shared revisioned resource handler.
func mountUsageLedger(r chi.Router, usage *api.UsageHandler, connected *api.ConnectedHandler, priceCatalog *api.PriceCatalogHandler) {
	r.Route("/usage", func(r chi.Router) {
		r.Get("/records", usage.ListRecords)
		r.Get("/requests/{id}/explanation", usage.ExplainRequest)
		r.Get("/records/{id}", usage.GetRecord)
		r.Get("/records/{id}/feedback", usage.ListFeedback)
		r.Post("/records/{id}/feedback", usage.PostFeedback)
		r.Get("/summary", usage.Summary)
		r.Post("/backfill", usage.Backfill)
		r.Get("/config", usage.Config)
		usage.MountFinOps(r)
		r.Get("/licensed-roster", usage.ListLicensedRoster)
		r.Post("/licensed-roster:sync", usage.SyncLicensedRoster)
		r.Delete("/licensed-roster/{roster_id}", usage.DeleteLicensedRoster)
		r.Route("/prices", func(r chi.Router) { resourceRoutes(r, connected, usageledger.PriceKind) })
		if priceCatalog != nil {
			priceCatalog.Mount(r)
		}
	})
}
