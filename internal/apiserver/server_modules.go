package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

type serverModules struct {
	registry     *modules.Registry
	runtime      *modules.Runtime
	available    map[string]*httpModule
	enabled      []*httpModule
	enabledNames []string
}

type quotaUnknownBreach struct {
	tenant string
	scan   quotaplex.UnknownExposure
}

func wireQuotaUnknownExposureAlerts(m *quotaRuntime, sink alerts.EventSink, closers *[]func()) {
	if m == nil || sink == nil || closers == nil {
		return
	}
	interval := m.interval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	lastSeen := make(map[string]time.Time, len(m.workers))
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				emitQuotaUnknownExposureAlerts(m, sink, lastSeen)
			}
		}
	}()
	*closers = append(*closers, func() {
		cancel()
		<-done
	})
}

func emitQuotaUnknownExposureAlerts(m *quotaRuntime, sink alerts.EventSink, lastSeen map[string]time.Time) {
	if m == nil || sink == nil {
		return
	}
	var breaches []quotaUnknownBreach
	m.unknownMu.Lock()
	warnAfter := m.warnAfter
	for i := range m.workers {
		w := &m.workers[i]
		if w.unknown == nil || w.completedAt.IsZero() {
			continue
		}
		if prev, ok := lastSeen[w.tenant]; ok && !w.completedAt.After(prev) {
			continue
		}
		if lastSeen != nil {
			lastSeen[w.tenant] = w.completedAt
		}
		age, known := w.unknown.OldestAge()
		if w.unknown.Attempts > 0 && (!known || age > warnAfter) {
			cp := *w.unknown
			cp.Exposure = append([]quotaplex.HeldExposure(nil), w.unknown.Exposure...)
			breaches = append(breaches, quotaUnknownBreach{tenant: w.tenant, scan: cp})
		}
	}
	m.unknownMu.Unlock()
	for _, b := range breaches {
		api.EmitUnknownExposureAlert(sink, b.tenant, b.scan, warnAfter)
	}
}

func initServerModules(
	ctx context.Context,
	cfg *config.Config,
	engine *deploy.Engine,
	deployOpts deploy.Options,
	h serverHandlers,
	quotaRuntime *quotaRuntime,
	s *server,
) (serverModules, error) {
	moduleRegistry := modules.NewRegistry()
	identityMod := identityplex.NewModule()
	if err := moduleRegistry.Register(&httpModule{descriptor: identityMod.Descriptor(), mount: func(chi.Router) {}, lifecycle: identityMod}); err != nil {
		return serverModules{}, fmt.Errorf("register identity: %w", err)
	}
	availableModules := builtinModules(h.llmH, h.a2aH, h.skillsH)
	extendConnectedModules(availableModules, h.connectedH, h.clientH)
	if quotaRuntime != nil {
		h.usageH.VisibleQuotaState = func(r *http.Request, tenant, id string) string {
			attempt, status, _ := quotaRuntime.visibleAttempt(h.connectedH, r, tenant, id)
			if status == http.StatusOK {
				return attempt.Decision.State
			}
			return "unknown"
		}
		availableModules["quotaplex"] = &httpModule{descriptor: quotaRuntime.Descriptor(), mount: func(r chi.Router) { quotaRuntime.mount(r, h.connectedH) }, lifecycle: quotaRuntime}
	}
	enabledModules, err := selectModules(cfg.EnabledModules, availableModules)
	if err != nil {
		return serverModules{}, fmt.Errorf("invalid module configuration: %w", err)
	}
	enabledPlanes := make([]models.Plane, 0, len(enabledModules))
	for _, m := range enabledModules {
		if err := moduleRegistry.Register(m); err != nil {
			return serverModules{}, fmt.Errorf("register module: %w", err)
		}
		if usesWorkloadRoutes(m) {
			enabledPlanes = append(enabledPlanes, models.Plane(m.descriptor.Name))
		}
	}
	routes, err := deploy.NewRouteRegistryForPlanesWithOptions(deployOpts, enabledPlanes...)
	if err != nil {
		return serverModules{}, fmt.Errorf("configure module routes: %w", err)
	}
	engine.WithRouteRegistry(routes)
	h.catalogH.WithEnabledPlanes(enabledPlanes...)
	if err := registerExternalModules(moduleRegistry, cfg.ModuleManifest, cfg.DevelopmentMode); err != nil {
		return serverModules{}, fmt.Errorf("external module configuration failed: %w", err)
	}

	runtime := modules.NewRuntime(moduleRegistry)
	startCtx, startCancel := context.WithTimeout(ctx, 15*time.Second)
	err = runtime.Start(startCtx)
	startCancel()
	if err != nil {
		return serverModules{}, fmt.Errorf("module startup failed: %w", err)
	}
	s.closers = append(s.closers, func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := runtime.Stop(stopCtx); err != nil {
			log.Error().Err(err).Msg("module shutdown failed")
		}
	})

	enabledModuleNames := make([]string, 0, len(enabledModules))
	for _, m := range enabledModules {
		enabledModuleNames = append(enabledModuleNames, m.descriptor.Name)
	}
	sort.Strings(enabledModuleNames)

	return serverModules{
		registry:     moduleRegistry,
		runtime:      runtime,
		available:    availableModules,
		enabled:      enabledModules,
		enabledNames: enabledModuleNames,
	}, nil
}

func buildPlatformProbes(
	cfg *config.Config,
	opts serverOptions,
	st serverStorage,
	wifValidator *auth.WIFValidator,
	mods serverModules,
) (func() models.PlatformPosture, func(context.Context) []api.SubsystemProbe) {
	platformPosture := func() models.PlatformPosture {
		return models.PlatformPosture{
			StorageBackend:          st.backend,
			IAPEnabled:              cfg.IAPEnabled,
			OTelTracesExported:      opts.tracesExported,
			OTelMetricsExported:     opts.metricsExported,
			OTelLogsExported:        opts.logsExported,
			DevelopmentMode:         cfg.DevelopmentMode,
			RoleBindingPinsRequired: wifValidator.RoleBindingPinsRequired(),
		}
	}
	otelDetail := "otlp receiver only"
	var signals []string
	if opts.tracesExported {
		signals = append(signals, "traces")
	}
	if opts.metricsExported {
		signals = append(signals, "metrics")
	}
	if opts.logsExported {
		signals = append(signals, "logs")
	}
	if len(signals) > 0 {
		otelDetail = "exporting " + strings.Join(signals, ",")
	}
	iapDetail := "disabled"
	if cfg.IAPEnabled {
		iapDetail = "enabled"
	}
	subsystemProbes := func(pctx context.Context) []api.SubsystemProbe {
		storeHealthy := true
		storeDetail := st.backend
		if pinger, ok := st.store.(interface{ Ping(context.Context) error }); ok {
			if err := pinger.Ping(pctx); err != nil {
				storeHealthy, storeDetail = false, st.backend+": unreachable"
			}
		} else if _, err := st.store.ListInstances(pctx, ""); err != nil {
			storeHealthy, storeDetail = false, st.backend+": unreachable"
		}
		modHealthy := true
		modDetail := fmt.Sprintf("%d enabled", len(mods.enabledNames))
		if err := mods.runtime.Ready(pctx); err != nil {
			modHealthy, modDetail = false, "module unavailable"
		}
		probeStatus := func(healthy bool) string {
			if healthy {
				return "healthy"
			}
			return "unhealthy"
		}
		return []api.SubsystemProbe{
			{Name: "storage", Healthy: storeHealthy, Status: probeStatus(storeHealthy), Detail: storeDetail},
			{Name: "modules", Healthy: modHealthy, Status: probeStatus(modHealthy), Detail: modDetail},
			{Name: "otel", Healthy: false, Status: "not_checked", Detail: otelDetail + " (connectivity not probed)"},
			{Name: "iap", Healthy: false, Status: "not_checked", Detail: iapDetail + " (edge assertion not probed)"},
			{Name: "audit", Healthy: st.audit != nil, Status: probeStatus(st.audit != nil), Detail: auditProbeDetail(st.audit, st.backend)},
		}
	}
	return platformPosture, subsystemProbes
}
