package apiserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/otlpingest"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// A replica that stops says which copies of its records got lost with it.
func TestServerSaysWhatItCouldNotHandOver(t *testing.T) {
	silence := make(chan struct{})
	receiver := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-silence }))
	defer receiver.Close()
	defer close(silence)
	t.Setenv("AIPLEX_OTLP_FORWARD", "true")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", receiver.URL)
	cfg := &config.Config{DevelopmentMode: true, TenantID: "t1", BigQueryProject: "p", BigQueryDataset: "d", BigQueryTable: "t",
		BigQueryEndpoint: receiver.URL, BigQueryFlushInterval: time.Hour}
	store, connected, s := registry.NewMemoryStore(), &api.ConnectedHandler{}, &server{}
	usage, err := configureUsageLedger(t.Context(), store, cfg, connected, &api.LLMHandler{}, s)
	if err != nil {
		t.Fatal(err)
	}
	otlp, err := configureUsageTelemetry(store, cfg, usage, connected, s)
	if err != nil {
		t.Fatal(err)
	}
	previous, logs := log.Logger, &syncLogBuffer{} // several goroutines write to it
	log.Logger = zerolog.New(logs)
	defer func() { log.Logger = previous }()
	at := time.Date(2026, 11, 9, 14, 0, 0, 0, time.UTC)
	for _, id := range []string{"one", "two"} {
		connected.Ledger.Submit(t.Context(), func(context.Context) (usageledger.Record, error) {
			return usageledger.Record{ID: id, TenantID: "t1", Plane: usageledger.PlaneLLM, Status: usageledger.StatusOK, Source: usageledger.SourceManaged,
				Cost: usageledger.Cost{Basis: usageledger.BasisUnknown}, StartedAt: at, FinishedAt: at.Add(time.Second)}, nil
		})
	}
	if !otlp.Forwarder.Forward(otlpingest.Sender{TenantID: "t1"}, otlpingest.SignalLogs, &collogs.ExportLogsServiceRequest{}) {
		t.Fatal("telemetry was not queued")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	for _, finish := range s.finish {
		finish(ctx)
	}
	for _, want := range []string{`"rows":2,"message":"usage records were not copied to BigQuery`, `"batches":1,"message":"telemetry was not forwarded`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("no %s in\n%s", want, logs)
		}
	}
}

func TestMemoryUsageLedgerHonorsConfiguredRetention(t *testing.T) {
	started := time.Now().Add(-2 * time.Hour)
	old := usageledger.Record{ID: "old", TenantID: "t1", Plane: usageledger.PlaneLLM, Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Cost: usageledger.Cost{Basis: usageledger.BasisUnknown}, StartedAt: started, FinishedAt: started.Add(time.Second)}
	cfg := &config.Config{UsageRetention: time.Hour}
	ledger := newMemoryUsageLedger(cfg)
	if err := ledger.Append(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Get(context.Background(), "t1", "old"); err == nil {
		t.Fatal("record older than the configured 1h window was retained")
	}
	// Default window keeps the same record.
	def := newMemoryUsageLedger(&config.Config{})
	if err := def.Append(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	if _, err := def.Get(context.Background(), "t1", "old"); err != nil {
		t.Fatalf("default window dropped a 2h-old record: %v", err)
	}
}
