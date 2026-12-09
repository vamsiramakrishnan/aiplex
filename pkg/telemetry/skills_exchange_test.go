package telemetry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestSkillsPlaneExchangeSpanAttributesAndMetrics(t *testing.T) {
	tel := setup(t, nil)
	ex := Exchange{
		Plane:           usageledger.PlaneSkills,
		SkillName:       "code-review",
		ResourceID:      "code-review",
		ResourceVersion: "v2",
		ResourceDigest:  "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		AccessPointID:   "team",
		CallerKind:      "user",
		PrincipalID:     "p-alice",
		Status:          usageledger.StatusOK,
		Duration:        25 * time.Millisecond,
		Cost:            usageledger.UnknownCost(),
	}
	if got := ex.SpanName(); got != "invoke_skill code-review" {
		t.Fatalf("SpanName() = %q, want %q", got, "invoke_skill code-review")
	}
	attrs := map[string]string{}
	for _, kv := range ex.Attributes() {
		attrs[string(kv.Key)] = kv.Value.String()
	}
	if attrs[AttrPlane] != usageledger.PlaneSkills || attrs[AttrSkillName] != "code-review" || attrs[AttrResourceVersion] != "v2" || attrs[AttrResourceDigest] == "" {
		t.Fatalf("missing skill attributes: %v", attrs)
	}

	Metrics().RecordExchange(context.Background(), ex)
	rec := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(body), "aiplex_skills_operation_duration_seconds") {
		t.Fatalf("expected skills duration histogram in metrics:\n%s", body)
	}
}
