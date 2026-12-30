package hooks

// WireCoverage describes the managed Model Armor adapter in this binary.
// An enabled policy, working scanner identity and closed egress are separate runtime facts.
type WireCoverage struct {
	Wire     string `json:"wire"`
	Request  string `json:"request"`
	Response string `json:"response"`
	Stream   string `json:"stream"`
}

type CoverageCatalog struct {
	Version string         `json:"version"`
	Adapter string         `json:"adapter"`
	Wires   []WireCoverage `json:"wires"`
}

func ModelArmorCoverage() CoverageCatalog {
	c := CoverageCatalog{Version: "v1", Adapter: TypeModelArmor}
	for _, wire := range supportedWireFormats {
		item := WireCoverage{Wire: wire, Request: "sanitizeUserPrompt", Response: "sanitizeModelResponse", Stream: "unsupported"}
		if StreamBufferable(wire) {
			item.Stream = "buffered"
		}
		if wire == FormatMCPToolCall {
			item.Response = "sanitizeUserPrompt"
			item.Stream = "single_terminal_event"
		}
		c.Wires = append(c.Wires, item)
	}
	for _, wire := range []string{"a2a", "websocket", "arbitrary-http"} {
		c.Wires = append(c.Wires, WireCoverage{Wire: wire, Request: "unsupported", Response: "unsupported", Stream: "unsupported"})
	}
	return c
}

// Preview describes the configured policy for a stored target. Only the
// controls required to understand the decision are returned.
type Preview struct {
	Plane               string        `json:"plane"`
	AccessPoint         string        `json:"access_point,omitempty"`
	AccessPointRevision uint64        `json:"access_point_revision,omitempty"`
	Surfaces            []string      `json:"surfaces,omitempty"`
	Connection          string        `json:"connection,omitempty"`
	Streaming           string        `json:"streaming"`
	NonText             string        `json:"non_text"`
	Hooks               []PreviewHook `json:"hooks"`
	// ShadowHooks are the hooks of shadow policies; they do not affect the
	// fields above.
	ShadowHooks []PreviewHook `json:"shadow_hooks,omitempty"`
}

type PreviewHook struct {
	Name            string   `json:"name"`
	Type            string   `json:"type"`
	Revision        uint64   `json:"policy_revision"`
	Scope           Scope    `json:"scope"`
	Phases          []string `json:"phases"`
	OnUninspectable string   `json:"on_uninspectable"`
	FailOpen        bool     `json:"fail_open"`
}

func PreviewTarget(policies []Policy, target Target) Preview {
	r := Resolve(policies, target)
	p := Preview{Plane: target.Plane, AccessPoint: target.AccessPointID, Connection: target.ToolConnection, Surfaces: target.ModelSurfaces,
		Streaming: r.Streaming, NonText: r.NonText, Hooks: []PreviewHook{}}
	if target.ModelSurface != "" {
		p.Surfaces = append([]string{target.ModelSurface}, p.Surfaces...)
	}
	byID := make(map[string]Policy, len(policies))
	for _, policy := range policies {
		byID[policy.ID] = policy
	}
	p.Hooks = append(p.Hooks, previewHooks(byID, r.Hooks)...)
	p.ShadowHooks = previewHooks(byID, r.Shadow)
	return p
}

func previewHooks(byID map[string]Policy, resolved []ResolvedHook) []PreviewHook {
	var out []PreviewHook
	for _, hook := range resolved {
		policy := byID[hook.PolicyID]
		onUninspectable := hook.OnUninspectable
		if onUninspectable == "" {
			onUninspectable = "deny"
		}
		out = append(out, PreviewHook{Name: hook.Name(), Type: hook.Type, Scope: policy.Scope, Revision: policy.Revision, Phases: hook.Phases,
			OnUninspectable: onUninspectable, FailOpen: hook.HTTP != nil && hook.HTTP.FailOpen})
	}
	return out
}
