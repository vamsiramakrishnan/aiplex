package telemetry

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// With a real MeterProvider, RecordExchange keeps recording the same metrics
// and attributes, even though the default no-op path now skips them.
func TestRecordExchangeWithRealProviderStillRecordsAttributes(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	restore := UseMeterProviderForTest(mp)
	t.Cleanup(restore)

	if Metrics().noop {
		t.Fatal("instruments on a real MeterProvider must not be marked no-op")
	}
	Metrics().RecordExchange(context.Background(), Exchange{
		Plane: usageledger.PlaneLLM, Operation: "openai.v1.chat-completions", OperationName: OpChat,
		ProviderName: ProviderGCPVertexAI, RequestModel: "gpt-4o", Status: usageledger.StatusOK,
		Duration: 150 * time.Millisecond, Streaming: true, TimeToFirstChunk: 30 * time.Millisecond,
		Usage: &usageledger.Usage{InputTokens: usageledger.Int64(11), OutputTokens: usageledger.Int64(7)},
		Cost:  usageledger.UnknownCost(),
	})

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	found := map[string]map[string]string{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			var sets []attribute.Set
			switch data := m.Data.(type) {
			case metricdata.Histogram[float64]:
				for _, dp := range data.DataPoints {
					sets = append(sets, dp.Attributes)
				}
			case metricdata.Sum[int64]:
				for _, dp := range data.DataPoints {
					sets = append(sets, dp.Attributes)
				}
			}
			for _, set := range sets {
				got := map[string]string{}
				for _, kv := range set.ToSlice() {
					got[string(kv.Key)] = kv.Value.String()
				}
				found[m.Name] = got
			}
		}
	}
	want := map[string]string{MetricGenAIInferenceDuration: AttrGenAIRequestModel, MetricGenAIUsageInput: AttrGenAIRequestModel, MetricGenAITimeToFirstChunk: AttrGenAIRequestModel}
	for name, key := range want {
		attrs, ok := found[name]
		if !ok {
			t.Fatalf("metric %s not recorded; got %v", name, found)
		}
		if attrs[key] != "gpt-4o" || attrs[AttrPlane] != usageledger.PlaneLLM {
			t.Fatalf("metric %s attributes = %v, want %s=gpt-4o and plane=llm", name, attrs, key)
		}
	}
}

// No-op instruments skip building metric attributes; instruments built on a
// real provider are not marked no-op.
func TestRecordExchangeNoopDoesNotAllocate(t *testing.T) {
	in := newInstruments(metricnoop.NewMeterProvider().Meter(InstrumentationName))
	in.noop = true
	ex := noopPathExchange()
	ctx := context.Background()
	if n := testing.AllocsPerRun(100, func() { in.RecordExchange(ctx, ex) }); n != 0 {
		t.Fatalf("RecordExchange on no-op instruments allocates %v times, want 0", n)
	}

	mp := sdkmetric.NewMeterProvider()
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	if newInstruments(mp.Meter(InstrumentationName)).noop {
		t.Fatal("instruments on a real MeterProvider must not be marked no-op")
	}
}
