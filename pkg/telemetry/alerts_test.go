package telemetry

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

// The bundled Prometheus rule AIPlexAlertDeliveryFailed uses this name and
// these labels.
func TestAlertDeliveriesAreServedToPrometheus(t *testing.T) {
	tel, err := Setup(context.Background(), Options{ServiceVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer tel.Shutdown(context.Background())
	Metrics().RecordAlertDelivery(context.Background(), "policy.denial", AlertFailed)
	w := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, line := range strings.Split(w.Body.String(), "\n") {
		if strings.HasPrefix(line, "aiplex_alerts_deliveries_total{") && strings.Contains(line, `aiplex_alert_event="policy.denial"`) && strings.Contains(line, `aiplex_alert_outcome="failed"`) {
			return
		}
	}
	t.Fatalf("the counter is missing:\n%s", w.Body)
}
