package apiserver

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
)

// capabilityDiscovery composes trusted module and backend probes. Descriptors
// remain immutable; operational status is scoped to this bounded request.
func capabilityDiscovery(registry *modules.Registry, runtime *modules.Runtime, available map[string]*httpModule, k8s deploy.K8sClient, runs *api.RunsHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		descriptors := make(map[string]modules.Descriptor, len(available))
		enabled := map[string]bool{}
		for name, module := range available {
			descriptors[name] = module.Descriptor()
		}
		if _, present := descriptors["quotaplex"]; !present {
			descriptors["quotaplex"] = quotaModuleDescriptor()
		}
		for _, d := range registry.Descriptors() {
			descriptors[d.Name], enabled[d.Name] = d, true
		}
		// Independent backends share the response deadline, not a sequential
		// budget. A stalled Kubernetes probe must not hide a healthy Tape service.
		var ready map[string]bool
		var tape modules.CapabilityAvailability
		deployment := modules.CapabilityAvailability{Enabled: true,
			ReasonCode: "readiness_unknown", Reason: "The deployment backend does not expose an availability probe."}
		var probes sync.WaitGroup
		probes.Add(3)
		go func() { defer probes.Done(); ready = runtime.Readiness(ctx) }()
		go func() {
			defer probes.Done()
			if probe, ok := k8s.(modules.AvailabilityProbe); ok {
				deployment = probe.Availability(ctx)
			}
		}()
		go func() { defer probes.Done(); tape = runs.ActionAvailability(ctx) }()
		probes.Wait()
		out := modules.CapabilityList{Capabilities: []modules.CapabilityAvailability{}}
		for name, d := range descriptors {
			for _, capability := range d.Capabilities {
				id := capability
				if !strings.HasPrefix(id, name+".") {
					id = name + "." + id
				}
				out.Capabilities = append(out.Capabilities, (modules.CapabilityAvailability{
					ID: id, Module: name, Enabled: enabled[name], Configured: enabled[name], Ready: ready[name],
				}).Normalize())
			}
		}
		deployment.ID, deployment.Module = "deployment.instances", "platform"
		tape.ID, tape.Module = "tape.actions", "platform"
		out.Capabilities = append(out.Capabilities, deployment.Normalize(), tape.Normalize())
		sort.Slice(out.Capabilities, func(i, j int) bool { return out.Capabilities[i].ID < out.Capabilities[j].ID })
		w.Header().Set("Cache-Control", "no-store")
		api.JSON(w, http.StatusOK, out)
	}
}
