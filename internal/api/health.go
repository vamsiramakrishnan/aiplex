package api

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

// HealthHandler provides liveness and readiness checks.
type HealthHandler struct {
	store       registry.InstanceLister
	probes      func(context.Context) []SubsystemProbe
	development bool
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

// WithDevelopment records whether unauthenticated direct local callers may
// inspect verbose readiness probes.
func (h *HealthHandler) WithDevelopment(development bool) *HealthHandler {
	h.development = development
	return h
}

// Liveness returns 200 OK — the process is running.
func (h *HealthHandler) Liveness(w http.ResponseWriter, r *http.Request) {
	JSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *HealthHandler) allowVerbose(r *http.Request) bool {
	if r == nil {
		return false
	}
	if access := GetWIFAccess(r.Context()); access != nil {
		id := GetWIFIdentity(r.Context())
		return id != nil && id.ActorID == "" && access.Identity.ActorID == "" &&
			HasRole(access, models.RoleAdmin, models.RoleDeployer)
	}
	if dev, _ := r.Context().Value(keyDevelopment).(bool); dev || h.development {
		return true
	}
	return isDirectLoopback(r)
}

func isDirectLoopback(r *http.Request) bool {
	for _, hdr := range forwardingHeaders {
		if r.Header.Get(hdr) != "" {
			return false
		}
	}
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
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
	if r.URL.Query().Get("verbose") == "true" && h.probes != nil && h.allowVerbose(r) {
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
