package apiserver

import (
	"context"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
)

// logSetupChecks runs the setup checks for the home tenant once at boot and
// logs each finding as a structured warning, with the command that fixes it.
// The checks only read saved configuration; a bounded wait keeps a slow store
// from holding startup. The findings hold ids, issuers and counts, never a
// secret value.
func logSetupChecks(ctx context.Context, h *api.ConnectedHandler, tenant string) {
	if h == nil || tenant == "" {
		log.Info().Msg("setup checks skipped at boot: no home tenant; run aiplex doctor --setup as an administrator of the tenant")
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	report := h.RunSetupChecks(cctx, tenant)
	for _, c := range report.Checks {
		event := log.Warn()
		if c.Severity == api.SetupSeverityInfo {
			event = log.Info()
		}
		event.Str("tenant_id", tenant).Str("code", c.Code).Str("severity", c.Severity).
			Str("subject", c.Subject).Str("fix", c.Fix).Msg("setup check: " + c.Message)
	}
	if report.Errors+report.Warnings > 0 {
		log.Warn().Str("tenant_id", tenant).Int("errors", report.Errors).Int("warnings", report.Warnings).
			Msg("setup checks found problems; list them with: aiplex doctor --setup")
	}
}
