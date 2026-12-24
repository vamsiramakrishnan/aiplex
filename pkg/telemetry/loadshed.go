package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
)

// loadShedInstruments describe the API's process-wide concurrency limiter.
type loadShedInstruments struct {
	inFlight     metric.Int64UpDownCounter
	laneInFlight metric.Int64UpDownCounter
	queued       metric.Int64UpDownCounter
	shed         metric.Int64Counter
	queueWait    metric.Float64Histogram
	rateFallback metric.Int64Counter
}

// queueWaitBuckets cover an immediate admission up to the longest queue
// timeout the configuration accepts (60s).
var queueWaitBuckets = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

func newLoadShedInstruments(m metric.Meter, histogram func(name, unit, description string, buckets []float64) metric.Float64Histogram, counter func(name, unit, description string) metric.Int64Counter) loadShedInstruments {
	noop := metricnoop.NewMeterProvider().Meter(InstrumentationName)
	upDown := func(name, description string) metric.Int64UpDownCounter {
		c, err := m.Int64UpDownCounter(name, metric.WithUnit("{request}"), metric.WithDescription(description))
		if err != nil {
			c, _ = noop.Int64UpDownCounter(name)
		}
		return c
	}
	return loadShedInstruments{
		inFlight:     upDown(MetricHTTPRequestsInFlight, "API requests executing now under the process-wide concurrency limit (AIPLEX_MAX_IN_FLIGHT). Long-lived streams count while they run; operator probes are not counted."),
		laneInFlight: upDown(MetricHTTPRequestsLaneInFlight, "API requests executing now per load-shedding lane (gateway, admin, self_service)."),
		queued:       upDown(MetricHTTPRequestsQueued, "API requests waiting for an in-flight slot (bounded by AIPLEX_MAX_QUEUED)."),
		shed:         counter(MetricHTTPRequestsShed, "{request}", "API requests refused by the concurrency limiter, by lane (gateway, admin, self_service) and reason (queue_full, queue_timeout, caller_share)."),
		queueWait:    histogram(MetricHTTPQueueWait, "s", "Time a request waited for an in-flight slot, for requests that had to queue, by outcome (admitted, timeout, canceled).", queueWaitBuckets),
		rateFallback: counter(MetricHTTPRateLimitFallbacks, "{request}", "API requests one replica counted on its own because the shared caller rate limit failed, by reason (timeout, store_error)."),
	}
}

// AddHTTPInFlight moves the in-flight gauge by delta. A caller must use the
// same *Instruments for the matching decrement.
func (in *Instruments) AddHTTPInFlight(ctx context.Context, delta int64) {
	if in == nil || in.loadShed.inFlight == nil {
		return
	}
	in.loadShed.inFlight.Add(ctx, delta)
}

// AddHTTPLaneInFlight moves the per-lane in-flight gauge by delta.
func (in *Instruments) AddHTTPLaneInFlight(ctx context.Context, lane string, delta int64) {
	if in == nil || in.loadShed.laneInFlight == nil {
		return
	}
	in.loadShed.laneInFlight.Add(ctx, delta, metric.WithAttributes(attribute.String(AttrLoadShedLane, boundedLabel(lane, LaneGateway, LaneAdmin, LaneSelfService))))
}

// AddHTTPQueued moves the queued gauge by delta.
func (in *Instruments) AddHTTPQueued(ctx context.Context, delta int64) {
	if in == nil || in.loadShed.queued == nil {
		return
	}
	in.loadShed.queued.Add(ctx, delta)
}

// RecordHTTPShed counts one request the limiter refused. lane and reason are
// bounded enumerations.
func (in *Instruments) RecordHTTPShed(ctx context.Context, lane, reason string) {
	if in == nil || in.loadShed.shed == nil {
		return
	}
	in.loadShed.shed.Add(ctx, 1, metric.WithAttributes(
		attribute.String(AttrLoadShedLane, boundedLabel(lane, LaneGateway, LaneAdmin, LaneSelfService)),
		attribute.String(AttrShedReason, boundedLabel(reason, ShedQueueFull, ShedQueueTimeout, ShedCallerShare)),
	))
}

// RecordHTTPQueueWait records how long a queued request waited. outcome is
// bounded to admitted, timeout and canceled.
func (in *Instruments) RecordHTTPQueueWait(ctx context.Context, outcome string, seconds float64) {
	if in == nil || in.loadShed.queueWait == nil {
		return
	}
	in.loadShed.queueWait.Record(ctx, seconds, metric.WithAttributes(attribute.String(AttrQueueOutcome, boundedLabel(outcome, QueueAdmitted, QueueTimedOut, QueueCanceled))))
}

// RecordRateLimitFallback counts one request that the shared caller rate limit
// could not count. reason is bounded to timeout and store_error.
func (in *Instruments) RecordRateLimitFallback(ctx context.Context, reason string) {
	if in == nil || in.loadShed.rateFallback == nil {
		return
	}
	in.loadShed.rateFallback.Add(ctx, 1, metric.WithAttributes(attribute.String(AttrShedReason, boundedLabel(reason, RateLimitTimeout, RateLimitStoreError))))
}
