package telemetry

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// routingInstruments count routed attempts, retries, fallbacks, breaker
// transitions and cache lookups. Every label is a bounded set.
type routingInstruments struct {
	meter           metric.Meter
	attempts        metric.Int64Counter
	retries         metric.Int64Counter
	fallbacks       metric.Int64Counter
	transitions     metric.Int64Counter
	refusals        metric.Int64Counter
	sharedFallbacks metric.Int64Counter
	cache           metric.Int64Counter
	once            *sync.Once
	breakersMu      *sync.Mutex
	breakers        *[]func() map[string]int64
}

func newRoutingInstruments(m metric.Meter, counter func(name, unit, description string) metric.Int64Counter) routingInstruments {
	return routingInstruments{
		meter:           m,
		attempts:        counter(MetricRoutingAttempts, "{attempt}", "Attempts of routed access-point model exchanges, by outcome class."),
		retries:         counter(MetricRoutingRetries, "{retry}", "Retries on the same backend, by the outcome class that caused them."),
		fallbacks:       counter(MetricRoutingFallbacks, "{fallback}", "Moves to the next backend, by the outcome class that caused them."),
		transitions:     counter(MetricBreakerTransition, "{transition}", "Circuit-breaker state changes, by new state."),
		refusals:        counter(MetricBreakerRefusals, "{call}", "Calls of access-point models with one backend that AIPlex refused before anything was sent, because the backend's circuit breaker was open or half open, by breaker state."),
		sharedFallbacks: counter(MetricBreakerSharedFallbacks, "{fallback}", "Breaker checks that used only this replica's own state because the shared store timed out or failed, by reason."),
		cache:           counter(MetricCacheLookups, "{lookup}", "Response-cache decisions: hit, miss or bypass."),
		once:            &sync.Once{},
		breakersMu:      &sync.Mutex{},
		breakers:        &[]func() map[string]int64{},
	}
}

// routingOutcomes is the label set of outcome classes (pkg/routing).
var routingOutcomes = []string{"ok", "connect_error", "transport_error", "stream_aborted", "client_disconnected", "rate_limited", "overloaded", "unavailable", "server_error", "bad_gateway", "gateway_timeout", "request_timeout", "upstream_error", "capacity_refused", "quota_denied", "not_granted", "breaker_open", "refused", "body_mismatch", "deadline_exceeded", "backend_unavailable", "cache_hit"}

func outcomeLabel(v string) attribute.KeyValue {
	return attribute.String(AttrRoutingOutcome, boundedLabel(v, routingOutcomes...))
}

// RecordRoutingAttempt counts one attempt by outcome class.
func (in *Instruments) RecordRoutingAttempt(ctx context.Context, outcome string) {
	if in == nil || in.routing.attempts == nil {
		return
	}
	in.routing.attempts.Add(ctx, 1, metric.WithAttributes(outcomeLabel(outcome)))
}

// RecordRoutingRetry counts a retry on the same backend.
func (in *Instruments) RecordRoutingRetry(ctx context.Context, outcome string) {
	if in == nil || in.routing.retries == nil {
		return
	}
	in.routing.retries.Add(ctx, 1, metric.WithAttributes(outcomeLabel(outcome)))
}

// RecordRoutingFallback counts a move to the next backend.
func (in *Instruments) RecordRoutingFallback(ctx context.Context, outcome string) {
	if in == nil || in.routing.fallbacks == nil {
		return
	}
	in.routing.fallbacks.Add(ctx, 1, metric.WithAttributes(outcomeLabel(outcome)))
}

// RecordBreakerTransition counts a breaker entering state.
func (in *Instruments) RecordBreakerTransition(ctx context.Context, state string) {
	if in == nil || in.routing.transitions == nil {
		return
	}
	in.routing.transitions.Add(ctx, 1, metric.WithAttributes(attribute.String(AttrRoutingBreakerState, boundedLabel(state, "closed", "open", "half_open"))))
}

// RecordBreakerRefusal counts a call that an open breaker refused before quota
// admission and dispatch.
func (in *Instruments) RecordBreakerRefusal(ctx context.Context, state string) {
	if in == nil || in.routing.refusals == nil {
		return
	}
	in.routing.refusals.Add(ctx, 1, metric.WithAttributes(attribute.String(AttrRoutingBreakerState, boundedLabel(state, "open", "half_open"))))
}

// RecordBreakerSharedFallback counts one breaker check that used only this
// replica's state because the shared breaker store timed out or failed.
func (in *Instruments) RecordBreakerSharedFallback(ctx context.Context, reason string) {
	if in == nil || in.routing.sharedFallbacks == nil {
		return
	}
	in.routing.sharedFallbacks.Add(ctx, 1, metric.WithAttributes(attribute.String(AttrShedReason, boundedLabel(reason, RateLimitTimeout, RateLimitStoreError))))
}

// RecordCacheLookup counts one cache decision.
func (in *Instruments) RecordCacheLookup(ctx context.Context, result string) {
	if in == nil || in.routing.cache == nil {
		return
	}
	in.routing.cache.Add(ctx, 1, metric.WithAttributes(attribute.String(AttrCacheStatus, boundedLabel(result, "hit", "miss", "bypass"))))
}

func collectBreakerCounts(mu *sync.Mutex, list *[]func() map[string]int64) map[string]int64 {
	mu.Lock()
	observers := append([]func() map[string]int64(nil), *list...)
	mu.Unlock()
	totals := map[string]int64{"closed": 0, "open": 0, "half_open": 0}
	for _, fn := range observers {
		if fn == nil {
			continue
		}
		for state, n := range fn() {
			totals[boundedLabel(state, "closed", "open", "half_open")] += n
		}
	}
	return totals
}

// ObserveBreakers registers a breaker-state counts callback on this instrument
// set's process-wide observable gauge, registering the gauge itself once.
func (in *Instruments) ObserveBreakers(counts func() map[string]int64) {
	if in == nil || in.routing.meter == nil || in.routing.once == nil || in.routing.breakersMu == nil || in.routing.breakers == nil || counts == nil {
		return
	}
	mu := in.routing.breakersMu
	list := in.routing.breakers
	mu.Lock()
	*list = append(*list, counts)
	mu.Unlock()
	in.routing.once.Do(func() {
		_, _ = in.routing.meter.Int64ObservableGauge(MetricBreakers, metric.WithUnit("{backend}"), metric.WithDescription("Backends of routed models by circuit-breaker state (this process)."),
			metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
				for state, n := range collectBreakerCounts(mu, list) {
					o.Observe(n, metric.WithAttributes(attribute.String(AttrRoutingBreakerState, state)))
				}
				return nil
			}))
	})
}
