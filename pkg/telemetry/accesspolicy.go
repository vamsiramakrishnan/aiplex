package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type accessPolicyInstruments struct {
	decisions metric.Int64Counter
}

func newAccessPolicyInstruments(counter func(name, unit, description string) metric.Int64Counter) accessPolicyInstruments {
	return accessPolicyInstruments{
		decisions: counter(MetricAccessPolicyDecisions, "{decision}", "Access-policy evaluations by plane, mode, and outcome."),
	}
}

// RecordAccessPolicy counts one access policy evaluation with strictly bounded labels
// (plane, mode, decision); never emits high-cardinality policy or rule IDs on metrics.
func (in *Instruments) RecordAccessPolicy(ctx context.Context, plane, mode, decision string) {
	if in == nil || in.accessPolicy.decisions == nil {
		return
	}
	in.accessPolicy.decisions.Add(ctx, 1, metric.WithAttributes(
		attribute.String(AttrAccessPolicyPlane, boundedLabel(plane, "model", "tool", "skill", "agent")),
		attribute.String(AttrAccessPolicyMode, boundedLabel(mode, "enforce", "audit")),
		attribute.String(AttrAccessPolicyDecision, boundedLabel(decision, "allow", "deny", "error")),
	))
}
