package modelapi

import "testing"

// Only a Google model on Vertex is documented as free when it answers with an error.
// Partner models there, the Developer API and Business AI Code keep their holds.
func TestServerErrorIsFreeOnlyWhereDocumented(t *testing.T) {
	for _, tc := range []struct {
		name    string
		surface Surface
		free    bool
	}{
		{"Google model on Vertex", Surface{Publisher: "google"}, true},
		{"partner model on Vertex", Surface{Publisher: "anthropic"}, false},
		{"tuned model on Vertex", Surface{Endpoint: "123"}, false},
		{"Business AI Code", Surface{Protocol: ProtocolBusinessAICode}, false},
		{"Gemini Developer API", Surface{Provider: &Provider{ID: ProviderGeminiDeveloper}}, false},
		{"OpenAI", Surface{Provider: &Provider{ID: ProviderOpenAI}}, false},
	} {
		g := &Gateway{surface: tc.surface}
		for _, status := range []int{500, 503, 504} {
			if got := g.rejectedBeforeProcessing(status); got != tc.free {
				t.Errorf("%s, %d: released %v, want %v", tc.name, status, got, tc.free)
			}
		}
		if g.rejectedBeforeProcessing(502) || g.rejectedBeforeProcessing(200) || !g.rejectedBeforeProcessing(429) {
			t.Errorf("%s: a gateway error, an answer or a rate limit is judged wrongly", tc.name)
		}
	}
}
