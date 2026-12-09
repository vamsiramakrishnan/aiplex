package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
)

func TestAccessPointRoutingAdminSerializesBridgeAndAffinity(t *testing.T) {
	f := newAPFixture(t)
	f.put(AccessPointKind, "routed-ap", AccessPoint{
		ID:          "routed-ap",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{
				Name:   "bridged-aff",
				Bridge: "genai-to-anthropic",
				Backends: []routing.Backend{
					{
						SurfaceRef:  "chat",
						NativeModel: "chat-model",
						Bridge:      "openai-chat-to-anthropic",
						Priority:    1,
					},
					{
						SurfaceRef:  "genai",
						NativeModel: "gemini-2.5-pro",
						Priority:    2,
					},
				},
				Routing: &routing.Routing{
					Strategy: routing.StrategyPriority,
					Affinity: &routing.Affinity{
						Mode:           routing.AffinityPrefixHash,
						MaxPrefixBytes: 2048,
					},
				},
			},
		},
	})

	w := f.do(http.MethodGet, "/api/v1/access-points/routed-ap/routing", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /routing = %d %s", w.Code, w.Body.String())
	}

	var view AccessPointRoutingView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode AccessPointRoutingView: %v", err)
	}
	if len(view.Models) != 1 {
		t.Fatalf("expected 1 routed model, got %+v", view.Models)
	}
	m := view.Models[0]
	if m.Bridge != "genai-to-anthropic" {
		t.Fatalf("model.Bridge = %q, want genai-to-anthropic", m.Bridge)
	}
	if m.Affinity == nil || m.Affinity.Mode != routing.AffinityPrefixHash || m.Affinity.MaxPrefixBytes != 2048 {
		t.Fatalf("model.Affinity = %+v, want prefix_hash/2048", m.Affinity)
	}
	if len(m.Backends) != 2 {
		t.Fatalf("expected 2 backends, got %+v", m.Backends)
	}
	if m.Backends[0].Bridge != "openai-chat-to-anthropic" {
		t.Fatalf("backends[0].Bridge = %q, want openai-chat-to-anthropic", m.Backends[0].Bridge)
	}
	if m.Backends[1].Bridge != "" {
		t.Fatalf("backends[1].Bridge = %q, want empty", m.Backends[1].Bridge)
	}

	// Verify JSON wire field names match schema expectations.
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	modelsList := raw["models"].([]any)
	rawModel := modelsList[0].(map[string]any)
	if rawModel["bridge"] != "genai-to-anthropic" {
		t.Fatalf("JSON bridge = %v", rawModel["bridge"])
	}
	rawAff := rawModel["affinity"].(map[string]any)
	if rawAff["mode"] != routing.AffinityPrefixHash || rawAff["max_prefix_bytes"] != float64(2048) {
		t.Fatalf("JSON affinity = %v", rawAff)
	}
	rawBackends := rawModel["backends"].([]any)
	if rawBackends[0].(map[string]any)["bridge"] != "openai-chat-to-anthropic" {
		t.Fatalf("JSON backend[0].bridge = %v", rawBackends[0])
	}
	if _, hasBridge := rawBackends[1].(map[string]any)["bridge"]; hasBridge {
		t.Fatalf("empty backend bridge must be omitted in JSON: %v", rawBackends[1])
	}
}
