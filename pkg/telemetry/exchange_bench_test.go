package telemetry

import (
	"context"
	"testing"
	"time"

	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// BenchmarkRecordExchangeNoop measures RecordExchange on no-op instruments,
// as before telemetry.Setup: tests and embedders that never call it. A server
// calls Setup, which installs real instruments, so this is not its path.
func BenchmarkRecordExchangeNoop(b *testing.B) {
	ex := noopPathExchange()
	ctx := context.Background()
	in := newInstruments(metricnoop.NewMeterProvider().Meter(InstrumentationName))
	in.noop = true
	if !in.noop {
		b.Fatal("instruments must be no-op")
	}
	b.ReportAllocs()
	for b.Loop() {
		in.RecordExchange(ctx, ex)
	}
}

// noopPathExchange is a model exchange with every metric attribute set.
func noopPathExchange() Exchange {
	return Exchange{
		Plane: usageledger.PlaneLLM, Operation: "openai.v1.chat-completions", OperationName: OpChat,
		ProviderName: ProviderGCPVertexAI, Provider: "vertex", RequestModel: "gpt-4o", ResponseModel: "gpt-4o-2024",
		ResourceID: "res-1", AccessPointID: "team", CallerKind: "user", PrincipalID: "p-alice", ClientID: "c-1",
		RequestID: "req-1", RecordID: "rec-1", Status: usageledger.StatusOK, HTTPStatus: 200,
		Duration: 120 * time.Millisecond, TimeToFirstChunk: 40 * time.Millisecond, Streaming: true,
		Usage: &usageledger.Usage{InputTokens: usageledger.Int64(11), OutputTokens: usageledger.Int64(7)},
		Cost:  usageledger.UnknownCost(),
	}
}
