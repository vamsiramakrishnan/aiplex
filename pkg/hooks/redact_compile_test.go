package hooks

import (
	"testing"
)

func TestCustomRedactRegexpCacheAndPrecompilation(t *testing.T) {
	p := Policy{
		ID:      "p-cache",
		Scope:   Scope{Kind: ScopeTenant},
		NonText: "allow",
		Hooks: []Hook{{
			ID:     "custom-secret",
			Type:   TypeRedact,
			Phases: []string{PhaseRequest, PhaseResponse},
			Redact: &RedactConfig{
				Rules: []RedactRule{{
					ID:      "tok",
					Pattern: `tok_[a-z0-9]{6}`,
					Action:  ActionMask,
				}},
			},
		}},
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	resolved := Resolve([]Policy{p}, Target{Plane: PlaneModels})
	if len(resolved.Hooks) != 1 || !resolved.Hooks[0].redactCompiled || len(resolved.Hooks[0].compiledRedact) != 1 {
		t.Fatalf("expected precompiled redact rules on ResolvedHook, got %+v", resolved.Hooks)
	}
	dry := p.Resolved()
	if len(dry.Hooks) != 1 || !dry.Hooks[0].redactCompiled {
		t.Fatalf("expected precompiled redact rules on dry Policy.Resolved, got %+v", dry.Hooks)
	}
	if resolved.Hooks[0].compiledRedact[0].re != dry.Hooks[0].compiledRedact[0].re {
		t.Fatalf("expected cached *regexp.Regexp pointer to be shared across resolutions")
	}

	out := Run(t.Context(), Runtime{}, resolved, Meta{Plane: PlaneModels}, PhaseRequest, PlainText([]string{"header tok_abc123 footer"}), nil)
	if out.Action != Transform || string(out.Body) == "" {
		t.Fatalf("expected Transform from precompiled redact rule, got %+v", out)
	}
	outResp := Run(t.Context(), Runtime{}, resolved, Meta{Plane: PlaneModels}, PhaseResponse, PlainText([]string{"response tok_xyz789"}), nil)
	if outResp.Action != Transform {
		t.Fatalf("expected Transform on response phase, got %+v", outResp)
	}
}
