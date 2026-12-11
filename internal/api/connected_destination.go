package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func (h *ConnectedHandler) ResolveDestination(ctx context.Context, tenant, ref string) (clientplex.Destination, error) {
	surfRec, surfFound, err := h.lookupOptionalResource(ctx, tenant, "model-surface", ref)
	if err != nil {
		return clientplex.Destination{}, err
	}
	destRec, destFound, err := h.lookupOptionalResource(ctx, tenant, "client-destination", ref)
	if err != nil {
		return clientplex.Destination{}, err
	}
	apRec, apFound, err := h.lookupOptionalResource(ctx, tenant, AccessPointKind, ref)
	if err != nil {
		return clientplex.Destination{}, err
	}

	found := 0
	if surfFound {
		found++
	}
	if destFound {
		found++
	}
	if apFound {
		found++
	}
	if found == 0 {
		return clientplex.Destination{}, resources.ErrNotFound
	}
	if found > 1 {
		return clientplex.Destination{}, fmt.Errorf("destination reference is ambiguous across resource kinds")
	}
	if surfFound {
		return h.resolveModelSurfaceDestination(ctx, tenant, ref, surfRec)
	}
	if apFound {
		return h.resolveAccessPointDestination(ctx, tenant, ref, apRec)
	}
	return resolveClientDestination(ref, destRec)
}

func (h *ConnectedHandler) lookupOptionalResource(ctx context.Context, tenant, kind, ref string) (resources.Record, bool, error) {
	rec, err := h.Store.Get(ctx, tenant, kind, ref)
	if err == nil {
		return rec, true, nil
	}
	if errors.Is(err, resources.ErrNotFound) {
		return resources.Record{}, false, nil
	}
	return resources.Record{}, false, err
}

func (h *ConnectedHandler) resolveModelSurfaceDestination(ctx context.Context, tenant, ref string, surfRec resources.Record) (clientplex.Destination, error) {
	if h.EnabledModules != nil && !h.EnabledModules["llmplex"] {
		return clientplex.Destination{}, fmt.Errorf("destination LLMPlex module is disabled")
	}
	var c ModelConnection
	if e := json.Unmarshal(surfRec.Spec, &c); e != nil {
		return clientplex.Destination{}, e
	}
	if c.Surface.ID != ref {
		return clientplex.Destination{}, fmt.Errorf("surface identity mismatch")
	}
	if e := h.validate(ctx, tenant, "model-surface", ref, surfRec.Spec); e != nil {
		return clientplex.Destination{}, e
	}
	if h.PublicURL == "" {
		return clientplex.Destination{}, fmt.Errorf("trusted public gateway URL not configured")
	}
	if !clientSurfaceReady(c.Surface) {
		return clientplex.Destination{}, fmt.Errorf("surface has no enabled inference operation for its client protocol")
	}
	protocols := []string{c.Surface.Protocol}
	if c.Surface.IsBusinessAICode() {
		protocols = []string{string(modelapi.ProtocolBusinessAICode), clientplex.GenAI}
	}
	return clientplex.Destination{
		ID:           ref,
		Provider:     "aiplex",
		Endpoint:     strings.TrimSuffix(h.PublicURL, "/") + "/api/v1/llm/gateway/" + ref,
		Protocols:    protocols,
		ProjectID:    c.Surface.Project,
		Location:     c.Surface.Location,
		Availability: "configured",
		ModelIDs:     c.Surface.Models,
	}, nil
}

func (h *ConnectedHandler) resolveAccessPointDestination(ctx context.Context, tenant, ref string, apRec resources.Record) (clientplex.Destination, error) {
	if h.EnabledModules != nil && !h.EnabledModules["llmplex"] {
		return clientplex.Destination{}, fmt.Errorf("destination LLMPlex module is disabled")
	}
	var ap AccessPoint
	if e := json.Unmarshal(apRec.Spec, &ap); e != nil {
		return clientplex.Destination{}, e
	}
	if ap.ID != "" && ap.ID != ref {
		return clientplex.Destination{}, fmt.Errorf("access point identity mismatch")
	}
	if h.PublicURL == "" {
		return clientplex.Destination{}, fmt.Errorf("trusted public gateway URL not configured")
	}
	protocols, modelIDs, err := h.resolveAccessPointDestinationCapabilities(ctx, tenant, ap)
	if err != nil {
		return clientplex.Destination{}, err
	}
	return clientplex.Destination{
		ID:           ref,
		Provider:     "aiplex",
		Endpoint:     strings.TrimSuffix(h.PublicURL, "/") + "/ap/" + ref,
		Protocols:    protocols,
		Availability: "configured",
		ModelIDs:     modelIDs,
	}, nil
}

func (h *ConnectedHandler) resolveAccessPointDestinationCapabilities(ctx context.Context, tenant string, ap AccessPoint) ([]string, []string, error) {
	protoSeen := map[string]bool{}
	modelSeen := map[string]bool{}
	var protocols, modelIDs []string
	addProto := func(p string) {
		if p != "" && !protoSeen[p] {
			protoSeen[p] = true
			protocols = append(protocols, p)
		}
	}
	for _, entry := range ap.Models {
		entryServed, err := h.collectAccessPointEntryCapabilities(ctx, tenant, entry, addProto)
		if err != nil {
			return nil, nil, err
		}
		if entryServed && entry.Name != "" && !modelSeen[entry.Name] {
			modelSeen[entry.Name] = true
			modelIDs = append(modelIDs, entry.Name)
		}
	}
	if len(protocols) == 0 {
		return nil, nil, fmt.Errorf("access point exposes no enabled inference operation for any client protocol")
	}
	return protocols, modelIDs, nil
}

func (h *ConnectedHandler) collectAccessPointEntryCapabilities(ctx context.Context, tenant string, entry AccessPointModel, addProto func(string)) (bool, error) {
	entryServed := false
	for _, backend := range entry.allBackends() {
		conn, err := h.accessPointSurface(ctx, tenant, backend.SurfaceRef)
		if err != nil {
			if !errors.Is(err, resources.ErrNotFound) {
				return false, err
			}
			continue
		}
		wires := filterAliasServedWires(entry.Name, accessPointServedWires(conn.Surface, backend.NativeModel))
		if len(wires) == 0 && !conn.Surface.IsBusinessAICode() {
			continue
		}
		entryServed = true
		if conn.Surface.IsBusinessAICode() {
			addProto(string(modelapi.ProtocolBusinessAICode))
		}
		for _, w := range wires {
			addProto(w)
		}
	}
	return entryServed, nil
}

func resolveClientDestination(ref string, destRec resources.Record) (clientplex.Destination, error) {
	var d clientplex.Destination
	if e := json.Unmarshal(destRec.Spec, &d); e != nil {
		return d, e
	}
	if d.ID != ref {
		return d, fmt.Errorf("destination id mismatch")
	}
	return d, nil
}
