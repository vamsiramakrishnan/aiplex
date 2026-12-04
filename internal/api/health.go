package api

import (
	"context"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

// HealthHandler provides liveness and readiness checks.
type HealthHandler struct {
	store  registry.InstanceLister
	probes func(context.Context) []SubsystemProbe
}

// NewHealthHandler creates a health check handler that verifies dependencies.
func NewHealthHandler(store registry.InstanceLister) *HealthHandler {
	return &HealthHandler{store: store}
}

// WithProbes attaches optional subsystem probes reported by /readyz?verbose=true.
func (h *HealthHandler) WithProbes(probes func(context.Context) []SubsystemProbe) *HealthHandler {
	h.probes = probes
	return h
}

// Liveness returns 200 OK — the process is running.
func (h *HealthHandler) Liveness(w http.ResponseWriter, r *http.Request) {
	JSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// Readiness checks that the store is reachable before accepting traffic.
// Prefers a lightweight Ping(ctx) when supported rather than scanning instances.
func (h *HealthHandler) Readiness(w http.ResponseWriter, r *http.Request) {
	var err error
	if pinger, ok := h.store.(interface{ Ping(context.Context) error }); ok {
		err = pinger.Ping(r.Context())
	} else {
		_, err = h.store.ListInstances(r.Context(), "")
	}
	if err != nil {
		JSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "unavailable",
			"error":  "store unreachable",
		})
		return
	}
	if r.URL.Query().Get("verbose") == "true" && h.probes != nil {
		JSON(w, http.StatusOK, map[string]any{
			"status": "ok",
			"probes": h.probes(r.Context()),
		})
		return
	}
	JSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// Health is a backward-compatible static health check for simple liveness probes.
func Health(w http.ResponseWriter, r *http.Request) {
	JSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
