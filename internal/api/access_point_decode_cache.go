package api

import (
	"maps"
	"slices"
	"sync"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
)

const (
	// apDecodeCacheEntries and apDecodeCacheMaxSpec bound the cache: at most
	// this many access points, each decoded from at most this many bytes of
	// specification (256 MiB of specification text in the worst case). A full
	// cache drops one arbitrary entry; a larger specification is not cached
	// and is decoded on every read.
	apDecodeCacheEntries = 4096
	apDecodeCacheMaxSpec = 64 << 10
)

// apDecodeCache keeps decoded access points, so an unchanged record is not
// decoded again on every request. The record is still read on every request.
// An entry is used only when the record's specification is byte for byte the
// one it was decoded from, and decodeAccessPoint depends on nothing but the id
// and those bytes. Failed decodes are not kept. The zero value is ready.
type apDecodeCache struct {
	mu      sync.RWMutex
	entries map[apValidationKey]apDecodeEntry
}

type apDecodeEntry struct {
	spec string
	ap   AccessPoint // never handed out; callers get a clone
}

// decode is decodeAccessPoint through the cache. The caller owns the result.
func (c *apDecodeCache) decode(tenant, id string, spec []byte) (AccessPoint, error) {
	key := apValidationKey{tenant: tenant, id: id}
	c.mu.RLock()
	entry, hit := c.entries[key]
	c.mu.RUnlock()
	if hit && entry.spec == string(spec) {
		return entry.ap.clone(), nil
	}
	ap, err := decodeAccessPoint(id, spec)
	if err != nil || len(spec) > apDecodeCacheMaxSpec {
		return ap, err
	}
	c.put(key, apDecodeEntry{spec: string(spec), ap: ap.clone()})
	return ap, nil
}

func (c *apDecodeCache) put(key apValidationKey, entry apDecodeEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[apValidationKey]apDecodeEntry)
	}
	if _, ok := c.entries[key]; !ok && len(c.entries) >= apDecodeCacheEntries {
		for victim := range c.entries {
			delete(c.entries, victim)
			break
		}
	}
	c.entries[key] = entry
}

// clone returns a copy of ap that shares no slice, map or pointer with it. It
// keeps nil and empty slices apart. TestAccessPointCloneSharesNothing fails
// when a new field is shared.
func (ap AccessPoint) clone() AccessPoint {
	ap.CallerKinds = slices.Clone(ap.CallerKinds)
	ap.Subjects.Groups = slices.Clone(ap.Subjects.Groups)
	ap.Subjects.Principals = slices.Clone(ap.Subjects.Principals)
	ap.Subjects.Agents = slices.Clone(ap.Subjects.Agents)
	ap.Subjects.ClientRegistrations = slices.Clone(ap.Subjects.ClientRegistrations)
	ap.Models = slices.Clone(ap.Models)
	for i := range ap.Models {
		ap.Models[i] = ap.Models[i].clone()
	}
	ap.Tools = slices.Clone(ap.Tools)
	for i := range ap.Tools {
		ap.Tools[i].Expose = slices.Clone(ap.Tools[i].Expose)
		ap.Tools[i].Rules = slices.Clone(ap.Tools[i].Rules)
	}
	ap.Skills = slices.Clone(ap.Skills)
	ap.Agents = slices.Clone(ap.Agents)
	ap.MemoryNamespaces = slices.Clone(ap.MemoryNamespaces)
	ap.SkillRules = slices.Clone(ap.SkillRules)
	ap.AgentRules = slices.Clone(ap.AgentRules)
	if ap.QoS != nil {
		qos := *ap.QoS
		qos.Limits = clonePointer(qos.Limits)
		qos.BudgetRefs = slices.Clone(qos.BudgetRefs)
		ap.QoS = &qos
	}
	ap.Labels = maps.Clone(ap.Labels)
	ap.TelemetryAckVerbs = slices.Clone(ap.TelemetryAckVerbs)
	if ap.BrowserPolicy != nil {
		policy := *ap.BrowserPolicy
		policy.AllowedOrigins = slices.Clone(policy.AllowedOrigins)
		ap.BrowserPolicy = &policy
	}
	return ap
}

func (m AccessPointModel) clone() AccessPointModel {
	m.Capabilities = modelapi.CloneModelCapabilities(m.Capabilities)
	m.Backends = slices.Clone(m.Backends)
	for i := range m.Backends {
		m.Backends[i].Weight = clonePointer(m.Backends[i].Weight)
	}
	m.Routing = cloneRouting(m.Routing)
	m.Cache = clonePointer(m.Cache)
	return m
}

func cloneRouting(in *routing.Routing) *routing.Routing {
	out := clonePointer(in)
	if out == nil {
		return nil
	}
	out.Retry = clonePointer(out.Retry)
	if out.Retry != nil {
		out.Retry.On = slices.Clone(out.Retry.On)
	}
	out.Fallback = clonePointer(out.Fallback)
	if out.Fallback != nil {
		out.Fallback.On = slices.Clone(out.Fallback.On)
	}
	out.Breaker = clonePointer(out.Breaker)
	out.LowestCost = clonePointer(out.LowestCost)
	out.Affinity = clonePointer(out.Affinity)
	return out
}

// clonePointer copies the value p points to; the value itself is shallow.
func clonePointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
