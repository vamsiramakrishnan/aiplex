package modelapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConsumptionValidation(t *testing.T) {
	vertex := surface(t, "https://aiplatform.googleapis.com", "models.generateContent")
	for _, mode := range []string{"", ConsumptionDedicated, ConsumptionShared} {
		s := vertex
		s.Consumption = mode
		if e := s.Validate(); e != nil {
			t.Fatalf("consumption %q refused on a Vertex surface: %v", mode, e)
		}
	}
	for _, mode := range []string{"Dedicated", "provisioned", "paygo", " shared"} {
		s := vertex
		s.Consumption = mode
		if e := s.Validate(); e == nil || !strings.Contains(e.Error(), "invalid surface consumption") {
			t.Fatalf("consumption %q accepted: %v", mode, e)
		}
	}
	cases := map[string]Surface{
		"gemini developer": daSurface(t, "https://generativelanguage.googleapis.com", "gemini.models.generateContent"),
		"provider":         {ID: "p", Protocol: ProtocolOpenAIChat, Provider: &Provider{ID: ProviderOpenAI}},
		"business ai code": {ID: "b", Protocol: ProtocolBusinessAICode},
		"cloud code pa":    {ID: "c", Protocol: ProtocolCloudCodePA},
	}
	for name, s := range cases {
		s.Consumption = ConsumptionDedicated
		if e := s.Validate(); e == nil || !strings.Contains(e.Error(), "only supported on Google Cloud Vertex AI surfaces") {
			t.Fatalf("%s: consumption accepted or wrong error: %v", name, e)
		}
	}
}

func TestConsumptionJSONRoundTrip(t *testing.T) {
	var s Surface
	if e := json.Unmarshal([]byte(`{"id":"v","consumption":"dedicated"}`), &s); e != nil || s.Consumption != ConsumptionDedicated {
		t.Fatal(s.Consumption, e)
	}
	b, _ := json.Marshal(cloneSurface(s))
	if !strings.Contains(string(b), `"consumption":"dedicated"`) {
		t.Fatal(string(b))
	}
	b, _ = json.Marshal(Surface{ID: "v"})
	if strings.Contains(string(b), "consumption") {
		t.Fatal("empty consumption serialized", string(b))
	}
}

// The operator's consumption is the only value Vertex sees; a caller cannot
// pick the billing track, with or without a configured consumption.
func TestConsumptionHeaderPinnedByOperator(t *testing.T) {
	for _, mode := range []string{"", ConsumptionDedicated, ConsumptionShared} {
		var got []string
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Values(VertexRequestTypeHeader)
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		}))
		s := surface(t, upstream.URL, "models.generateContent", "models.streamGenerateContent")
		s.Consumption = mode
		g, e := NewGateway(s, options(t, upstream.URL, nil))
		if e != nil {
			t.Fatal(e)
		}
		for _, path := range []string{":generateContent", ":streamGenerateContent"} {
			for _, sent := range []string{"", "shared", "dedicated"} {
				got = nil
				r := httptest.NewRequest("POST", "/v1/projects/test-project/locations/global/publishers/google/models/model-a"+path, strings.NewReader(`{}`))
				r.Header.Set("Content-Type", "application/json")
				if sent != "" {
					r.Header.Set(VertexRequestTypeHeader, sent)
				}
				w := httptest.NewRecorder()
				g.ServeHTTP(w, r)
				if w.Code != 200 {
					t.Fatal(mode, path, w.Code, w.Body)
				}
				want := []string(nil)
				if mode != "" {
					want = []string{mode}
				}
				if strings.Join(got, ",") != strings.Join(want, ",") {
					t.Fatalf("consumption %q, caller %q, %s: upstream saw %q", mode, sent, path, got)
				}
			}
		}
		upstream.Close()
	}
}

func TestConsumptionHeaderOnLiveUpgrade(t *testing.T) {
	s := surface(t, "https://aiplatform.googleapis.com", "models.generateContent")
	s.Consumption = ConsumptionDedicated
	g, e := NewGateway(s, options(t, s.Origin, nil))
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("GET", "/ws", nil)
	r.Header.Set(VertexRequestTypeHeader, ConsumptionShared)
	h, e := g.liveUpstreamHeaders(r)
	if e != nil {
		t.Fatal(e)
	}
	if got := h.Values(VertexRequestTypeHeader); len(got) != 1 || got[0] != ConsumptionDedicated {
		t.Fatal(got)
	}
}
