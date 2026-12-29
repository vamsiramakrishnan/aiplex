package modelapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

func TestBillingLabelValueSanitizes(t *testing.T) {
	long := strings.Repeat("a", 70)
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"team-a", "team-a", true},
		{"Team.A", "team_a", true},
		{"ap_01", "ap_01", true},
		{"a b/c", "a_b_c", true},
		{"équipe", "_quipe", true},
		{long, long[:63], true},
		{"", "", false},
		{"...", "", false},
		{"日本", "", false},
		{"__--", "", false},
	} {
		got, ok := BillingLabelValue(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("BillingLabelValue(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
		if ok && len(got) > 63 {
			t.Errorf("value %q longer than 63", got)
		}
	}
}

func TestBillingAttributionLabelsOmitUnrepresentableAndEmail(t *testing.T) {
	got := BillingAttribution{TenantID: "alice@example.com", AccessPointID: "", SurfaceID: "Vertex.Prod"}.Labels()
	want := map[string]string{BillingLabelSurface: "vertex_prod"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("labels = %v, want %v", got, want)
	}
}

func TestBillingLabelsEnabledOnlyForVertexSurfaces(t *testing.T) {
	off := false
	for name, s := range map[string]Surface{
		"business ai code": {Protocol: ProtocolBusinessAICode, Publisher: "google"},
		"cloud code pa":    {Protocol: ProtocolCloudCodePA},
		"gemini developer": {Protocol: ProtocolGoogleGenAI, Provider: &Provider{ID: ProviderGeminiDeveloper}},
		"opted out":        {Protocol: "google-native", Publisher: "google", BillingLabels: &off},
	} {
		if s.BillingLabelsEnabled() {
			t.Errorf("%s: billing labels enabled", name)
		}
	}
	if !(Surface{Protocol: "google-native", Publisher: "google"}).BillingLabelsEnabled() {
		t.Fatal("Vertex surface should stamp billing labels by default")
	}
	on := true
	if err := (Surface{ID: "dev", Protocol: ProtocolGoogleGenAI, Provider: &Provider{ID: ProviderGeminiDeveloper}, BillingLabels: &on}).Validate(); err == nil || !strings.Contains(err.Error(), "billing_labels") {
		t.Fatalf("billing_labels on a provider surface: %v", err)
	}
}

func TestBillingLabelModeByOperation(t *testing.T) {
	ops, err := SelectOperations("models.generateContent", "models.streamGenerateContent", "models.countTokens", "models.rawPredict")
	if err != nil {
		t.Fatal(err)
	}
	g := &Gateway{surface: Surface{Protocol: "google-native", Publisher: "google"}}
	want := map[string]billingLabelMode{"models.generateContent": billingLabelsBody, "models.streamGenerateContent": billingLabelsBody, "models.countTokens": billingLabelsNone, "models.rawPredict": billingLabelsNone}
	for _, op := range ops {
		if got := g.billingLabelMode(op); got != want[op.ID] {
			t.Errorf("google %s: mode %v, want %v", op.ID, got, want[op.ID])
		}
	}
	for _, other := range []Surface{
		{Protocol: ProtocolBusinessAICode, Publisher: "google"},
		{Protocol: ProtocolCloudCodePA, Publisher: "google"},
		{Protocol: ProtocolGoogleGenAI, Publisher: "google", Provider: &Provider{ID: ProviderGeminiDeveloper}},
	} {
		for _, op := range ops {
			if got := (&Gateway{surface: other}).billingLabelMode(op); got != billingLabelsNone {
				t.Errorf("%s %s: mode %v, want none", other.Protocol, op.ID, got)
			}
		}
	}
	g.surface.Publisher = "anthropic"
	for _, op := range ops {
		wantMode := billingLabelsNone
		if op.ID == "models.rawPredict" {
			wantMode = billingLabelsHeader
		}
		if got := g.billingLabelMode(op); got != wantMode {
			t.Errorf("anthropic %s: mode %v, want %v", op.ID, got, wantMode)
		}
	}
}

type capturedUpstream struct {
	body   []byte
	header http.Header
	calls  int
}

func billingUpstream(t *testing.T, response string) (*httptest.Server, *capturedUpstream) {
	t.Helper()
	got := &capturedUpstream{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.calls++
		got.body, _ = io.ReadAll(r.Body)
		got.header = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func upstreamLabels(t *testing.T, body []byte) (map[string]string, map[string]json.RawMessage) {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("upstream body %s: %v", body, err)
	}
	var labels map[string]string
	if raw := doc["labels"]; raw != nil {
		if err := json.Unmarshal(raw, &labels); err != nil {
			t.Fatal(err)
		}
	}
	return labels, doc
}

func TestGenerateContentStampsBillingLabelsAndReplacesReservedCallerLabels(t *testing.T) {
	upstream, got := billingUpstream(t, controlledResponse)
	opts := options(t, upstream.URL, nil)
	opts.BillingAccessPoint = func(context.Context) string { return "AP.One" }
	var leased []byte
	opts.Execution = ExecutionPreparerFunc(func(_ context.Context, request ExecutionRequest) (execution.Lease, error) {
		leased = append([]byte(nil), request.Body...)
		return &modelLease{}, nil
	})
	g, err := NewGateway(surface(t, upstream.URL, "models.generateContent"), opts)
	if err != nil {
		t.Fatal(err)
	}
	caller := `{"contents":[{"role":"user","parts":[{"text":"<b>hi</b>"}]}],"labels":{"aiplex_access_point":"other-team","AIPLEX_surface":"x","team":"research"}}`
	w := serve(t, g, "POST", controlledPath, caller, "alice")
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	labels, doc := upstreamLabels(t, got.body)
	want := map[string]string{"aiplex_access_point": "ap_one", "aiplex_surface": "native", "aiplex_tenant": "tenant", "team": "research"}
	if !reflect.DeepEqual(labels, want) {
		t.Fatalf("upstream labels = %v, want %v", labels, want)
	}
	if string(doc["contents"]) != `[{"role":"user","parts":[{"text":"<b>hi</b>"}]}]` {
		t.Fatalf("contents changed: %s", doc["contents"])
	}
	if strings.Contains(string(got.body), "alice") {
		t.Fatal("principal reached a label")
	}
	// Admission and the quota lease see the caller's body; only the
	// dispatched bytes carry the labels.
	if string(leased) != caller {
		t.Fatalf("lease saw %s", leased)
	}
}

func TestGenerateContentWithoutCallerLabelsGetsOnlyServerLabels(t *testing.T) {
	upstream, got := billingUpstream(t, controlledResponse)
	g, err := NewGateway(surface(t, upstream.URL, "models.generateContent"), options(t, upstream.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	if w := serve(t, g, "POST", controlledPath, `{"contents":[],"labels":null}`, "alice"); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	labels, _ := upstreamLabels(t, got.body)
	if want := (map[string]string{"aiplex_surface": "native", "aiplex_tenant": "tenant"}); !reflect.DeepEqual(labels, want) {
		t.Fatalf("labels = %v, want %v (no access point: label omitted)", labels, want)
	}
}

func TestBillingLabelsRefusedBeforeDispatch(t *testing.T) {
	many := map[string]string{}
	for i := 0; i < 63; i++ {
		many["k"+strings.Repeat("x", i)] = "v"
	}
	raw, _ := json.Marshal(map[string]any{"contents": []any{}, "labels": many})
	for name, body := range map[string]string{
		"too many":   string(raw),
		"not string": `{"contents":[],"labels":{"team":1}}`,
	} {
		t.Run(name, func(t *testing.T) {
			upstream, got := billingUpstream(t, controlledResponse)
			opts := options(t, upstream.URL, nil)
			prepared := false
			opts.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
				prepared = true
				return &modelLease{}, nil
			})
			g, err := NewGateway(surface(t, upstream.URL, "models.generateContent"), opts)
			if err != nil {
				t.Fatal(err)
			}
			w := serve(t, g, "POST", controlledPath, body, "alice")
			if w.Code != http.StatusBadRequest || got.calls != 0 || prepared {
				t.Fatalf("status %d, upstream calls %d, lease prepared %v: %s", w.Code, got.calls, prepared, w.Body.String())
			}
		})
	}
}

func TestBillingLabelsOptOutLeavesBodyUnchanged(t *testing.T) {
	upstream, got := billingUpstream(t, controlledResponse)
	s := surface(t, upstream.URL, "models.generateContent")
	off := false
	s.BillingLabels = &off
	g, err := NewGateway(s, options(t, upstream.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	caller := `{"contents":[],"labels":{"team":"research"}}`
	if w := serve(t, g, "POST", controlledPath, caller, "alice"); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if string(got.body) != caller {
		t.Fatalf("opted-out surface rewrote the body: %s", got.body)
	}
	// A caller still cannot set a reserved label on an opted-out surface.
	if w := serve(t, g, "POST", controlledPath, `{"contents":[],"labels":{"aiplex_surface":"caller-set","team":"research"}}`, "alice"); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if labels, _ := upstreamLabels(t, got.body); !reflect.DeepEqual(labels, map[string]string{"team": "research"}) {
		t.Fatalf("opted-out surface labels = %v", labels)
	}
}

func TestAnthropicRawPredictCarriesBillingLabelsHeader(t *testing.T) {
	upstream, got := billingUpstream(t, `{"id":"msg","type":"message","role":"assistant","model":"model-a","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`)
	s := surface(t, upstream.URL, "models.rawPredict")
	s.Publisher = "anthropic"
	opts := options(t, upstream.URL, nil)
	opts.BillingAccessPoint = func(context.Context) string { return "team-a" }
	g, err := NewGateway(s, opts)
	if err != nil {
		t.Fatal(err)
	}
	caller := `{"anthropic_version":"vertex-2023-10-16","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`
	r := httptest.NewRequest("POST", "/v1/projects/test-project/locations/global/publishers/anthropic/models/model-a:rawPredict", strings.NewReader(caller))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(VertexLabelsHeader, "Zm9yZ2Vk")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if string(got.body) != caller {
		t.Fatalf("anthropic body changed: %s", got.body)
	}
	decoded, err := base64.StdEncoding.DecodeString(got.header.Get(VertexLabelsHeader))
	if err != nil {
		t.Fatal(err)
	}
	var labels map[string]string
	if err := json.Unmarshal(decoded, &labels); err != nil {
		t.Fatal(err)
	}
	if want := (map[string]string{"aiplex_access_point": "team-a", "aiplex_surface": "native", "aiplex_tenant": "tenant"}); !reflect.DeepEqual(labels, want) {
		t.Fatalf("header labels = %v, want %v", labels, want)
	}
}

// reconcileForm is the rule the billing reconciliation applies to ledger ids:
// lowercase, every character other than a-z, 0-9, '_' and '-' becomes '_',
// cut at 63 characters. For every valid surface or access point id (ASCII,
// starting with a letter or digit) BillingLabelValue must give the same.
func reconcileForm(id string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(id) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			b.WriteRune(c)
		} else {
			b.WriteRune('_')
		}
	}
	out := b.String()
	if len(out) > 63 {
		out = out[:63]
	}
	return out
}

func TestBillingLabelValueMatchesReconciliationForValidIDs(t *testing.T) {
	for _, id := range []string{"ide", "Team.A", "ap-01_x", "Vertex.Prod.us-central1", "a@b", "0", strings.Repeat("Ab.", 43)} {
		got, ok := BillingLabelValue(id)
		if !ok || got != reconcileForm(id) {
			t.Errorf("BillingLabelValue(%q) = %q, %v; reconciliation form %q", id, got, ok, reconcileForm(id))
		}
	}
}
