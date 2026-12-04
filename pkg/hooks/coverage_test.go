package hooks

import "testing"

func TestCoverageReflectsRuntimeExtractorAndStreamingSupport(t *testing.T) {
	c := ModelArmorCoverage()
	index := map[string]WireCoverage{}
	for _, row := range c.Wires {
		if _, exists := index[row.Wire]; exists {
			t.Fatalf("duplicate wire %s", row.Wire)
		}
		index[row.Wire] = row
	}
	for _, wire := range supportedWireFormats {
		row, ok := index[wire]
		if !ok || row.Request != "sanitizeUserPrompt" {
			t.Fatalf("wire %s missing prompt inspection", wire)
		}
		if (row.Stream == "buffered") != StreamBufferable(wire) {
			t.Fatalf("wire %s buffer mismatch", wire)
		}
		if wire == FormatMCPToolCall {
			if row.Response != "sanitizeUserPrompt" || row.Stream != "single_terminal_event" {
				t.Fatalf("tool result %+v", row)
			}
		} else if row.Response != "sanitizeModelResponse" {
			t.Fatalf("model result %+v", row)
		}
	}
	for _, wire := range []string{"a2a", "websocket", "arbitrary-http"} {
		row := index[wire]
		if row.Request != "unsupported" || row.Response != "unsupported" || row.Stream != "unsupported" {
			t.Fatalf("generic route %+v", row)
		}
	}
}
