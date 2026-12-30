package modelapi

import (
	"maps"
	"slices"
)

// Clone returns a deep copy of c: no slice, map or pointer is shared with it.
// A nil slice or map stays nil and an empty one stays empty, so the copy reads
// and encodes exactly as c does.
func (c Connection) Clone() Connection {
	c.Surface = c.Surface.clone()
	c.Auth = clonePointer(c.Auth)
	if c.Auth != nil {
		c.Auth.Scopes = slices.Clone(c.Auth.Scopes)
	}
	c.CapacityPolicy = clonePointer(c.CapacityPolicy)
	return c
}

// clone differs from cloneSurface, which drops empty slices and maps.
func (s Surface) clone() Surface {
	s.DataPrefixes = slices.Clone(s.DataPrefixes)
	s.Models = slices.Clone(s.Models)
	s.Agents = slices.Clone(s.Agents)
	s.Operations = slices.Clone(s.Operations)
	s.ModelLabels = maps.Clone(s.ModelLabels)
	for model, labels := range s.ModelLabels {
		s.ModelLabels[model] = maps.Clone(labels)
	}
	s.ModelCapabilities = maps.Clone(s.ModelCapabilities)
	for model, c := range s.ModelCapabilities {
		c.InputTokenLimit = clonePointer(c.InputTokenLimit)
		c.OutputTokenLimit = clonePointer(c.OutputTokenLimit)
		c.ThinkingSupported = clonePointer(c.ThinkingSupported)
		s.ModelCapabilities[model] = c
	}
	s.Provider = clonePointer(s.Provider)
	if s.Provider != nil {
		s.Provider.AnthropicBetas = slices.Clone(s.Provider.AnthropicBetas)
	}
	s.BusinessAICode = clonePointer(s.BusinessAICode)
	if s.BusinessAICode != nil {
		s.BusinessAICode.AllowedUserTiers = slices.Clone(s.BusinessAICode.AllowedUserTiers)
	}
	s.WebSocket = clonePointer(s.WebSocket)
	s.CloudCodePA = clonePointer(s.CloudCodePA)
	s.Limits = clonePointer(s.Limits)
	s.BillingLabels = clonePointer(s.BillingLabels)
	return s
}

func clonePointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
