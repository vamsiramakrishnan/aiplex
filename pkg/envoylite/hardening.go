package envoylite

import (
	"fmt"

	clusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	overloadv3 "github.com/envoyproxy/go-control-plane/envoy/config/overload/v3"
	routev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	hcmv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	downstreamconnsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/resource_monitors/downstream_connections/v3"
	fixedheapv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/resource_monitors/fixed_heap/v3"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// Resource limits every generated bootstrap carries. Values follow Envoy's
// "Configuring Envoy as an edge proxy" guidance except where noted.
const (
	// connectionBufferBytes bounds each listener and cluster connection's
	// read/write buffers. Whole-body buffering (ext_proc BUFFERED) is bounded
	// per stream by the virtual host's request_body_buffer_limit instead, so
	// a large body limit no longer multiplies by every connection. 1 MiB is
	// Envoy's own default and stays above the 64 KiB ext_authz body bound.
	connectionBufferBytes = 1 << 20

	maxRequestHeadersKB       = 60 // Envoy's default, now explicit.
	requestHeadersTimeoutSecs = 10
	connectionIdleTimeoutSecs = 3600
	// defaultIngressStreamIdleSeconds matches the egress default: a long
	// non-streamed reasoning call can send no bytes for many minutes.
	defaultIngressStreamIdleSeconds = 1800

	http2MaxConcurrentStreams    = 100
	http2InitialStreamWindow     = 64 << 10
	http2InitialConnectionWindow = 1 << 20
	grpcKeepaliveIntervalSecs    = 30 // ≥ the bridge's 10s keepalive-min-time.
	grpcKeepaliveTimeoutSecs     = 10

	defaultMaxHeapBytes             = 1 << 30
	minMaxHeapBytes                 = 64 << 20
	maxMaxHeapBytes                 = 256 << 30
	defaultMaxDownstreamConnections = 10000
	maxMaxDownstreamConnections     = 1000000
	shrinkHeapThreshold             = 0.90
	stopAcceptingRequestsThreshold  = 0.95

	// Retries only cover failures where the upstream cannot have seen the
	// request, so metered, non-idempotent POSTs are never sent twice.
	safeRetryOn = "connect-failure,refused-stream,reset-before-request"
)

// Limits bounds the memory and connections one EnvoyLite proxy may use.
// Zero values take the defaults.
type Limits struct {
	// MaxHeapBytes is the fixed_heap overload monitor's ceiling. Envoy
	// shrinks its heap at 90% and stops accepting requests at 95% of it.
	// Set it to about 85% of the container memory limit. Default 1 GiB.
	MaxHeapBytes int64 `json:"max_heap_bytes,omitempty"`
	// MaxDownstreamConnections caps active downstream connections across all
	// listeners. Default 10000.
	MaxDownstreamConnections int64 `json:"max_downstream_connections,omitempty"`
}

func (l *Limits) normalized() (Limits, error) {
	var out Limits
	if l != nil {
		out = *l
	}
	if out.MaxHeapBytes == 0 {
		out.MaxHeapBytes = defaultMaxHeapBytes
	}
	if out.MaxHeapBytes < minMaxHeapBytes || out.MaxHeapBytes > maxMaxHeapBytes {
		return out, fmt.Errorf("limits.max_heap_bytes must be %d..%d", int64(minMaxHeapBytes), int64(maxMaxHeapBytes))
	}
	if out.MaxDownstreamConnections == 0 {
		out.MaxDownstreamConnections = defaultMaxDownstreamConnections
	}
	if out.MaxDownstreamConnections < 1 || out.MaxDownstreamConnections > maxMaxDownstreamConnections {
		return out, fmt.Errorf("limits.max_downstream_connections must be 1..%d", maxMaxDownstreamConnections)
	}
	return out, nil
}

// overloadManager builds the overload manager from normalized limits; nil
// (an internal caller that skipped Render's normalization) means defaults.
func overloadManager(limits *Limits) *overloadv3.OverloadManager {
	l := Limits{MaxHeapBytes: defaultMaxHeapBytes, MaxDownstreamConnections: defaultMaxDownstreamConnections}
	if limits != nil {
		l = *limits
	}
	const heap = "envoy.resource_monitors.fixed_heap"
	threshold := func(v float64) []*overloadv3.Trigger {
		return []*overloadv3.Trigger{{Name: heap, TriggerOneof: &overloadv3.Trigger_Threshold{Threshold: &overloadv3.ThresholdTrigger{Value: v}}}}
	}
	return &overloadv3.OverloadManager{
		RefreshInterval: durationpb.New(250e6),
		ResourceMonitors: []*overloadv3.ResourceMonitor{
			{Name: heap, ConfigType: &overloadv3.ResourceMonitor_TypedConfig{TypedConfig: typedConfig(&fixedheapv3.FixedHeapConfig{
				MaxHeapSizeBytes: uint64(l.MaxHeapBytes),
			})}},
			// A proactive monitor: Envoy refuses connections beyond the cap
			// itself, so it needs no action.
			{Name: "envoy.resource_monitors.global_downstream_max_connections", ConfigType: &overloadv3.ResourceMonitor_TypedConfig{TypedConfig: typedConfig(&downstreamconnsv3.DownstreamConnectionsConfig{
				MaxActiveDownstreamConnections: l.MaxDownstreamConnections,
			})}},
		},
		Actions: []*overloadv3.OverloadAction{
			{Name: "envoy.overload_actions.shrink_heap", Triggers: threshold(shrinkHeapThreshold)},
			{Name: "envoy.overload_actions.stop_accepting_requests", Triggers: threshold(stopAcceptingRequestsThreshold)},
		},
	}
}

// hardenHCM applies the downstream protocol limits shared by every listener.
func hardenHCM(hcm *hcmv3.HttpConnectionManager) {
	hcm.MaxRequestHeadersKb = wrapperspb.UInt32(maxRequestHeadersKB)
	hcm.RequestHeadersTimeout = seconds(requestHeadersTimeoutSecs)
	hcm.CommonHttpProtocolOptions = &corev3.HttpProtocolOptions{
		IdleTimeout:                  seconds(connectionIdleTimeoutSecs),
		HeadersWithUnderscoresAction: corev3.HttpProtocolOptions_REJECT_REQUEST,
	}
	hcm.Http2ProtocolOptions = http2Limits()
}

func http2Limits() *corev3.Http2ProtocolOptions {
	return &corev3.Http2ProtocolOptions{
		MaxConcurrentStreams:        wrapperspb.UInt32(http2MaxConcurrentStreams),
		InitialStreamWindowSize:     wrapperspb.UInt32(http2InitialStreamWindow),
		InitialConnectionWindowSize: wrapperspb.UInt32(http2InitialConnectionWindow),
	}
}

func upstreamHTTP2Options() *corev3.Http2ProtocolOptions {
	opts := http2Limits()
	opts.ConnectionKeepalive = &corev3.KeepaliveSettings{
		Interval: seconds(grpcKeepaliveIntervalSecs),
		Timeout:  seconds(grpcKeepaliveTimeoutSecs),
	}
	return opts
}

func safeRetryPolicy() *routev3.RetryPolicy {
	return &routev3.RetryPolicy{RetryOn: safeRetryOn, NumRetries: wrapperspb.UInt32(1)}
}

// outlierDetection ejects a host after consecutive gateway failures (502,
// 503, 504 and connection errors) but never for application 5xx answers such
// as a provider's overload response, and never more than half the cluster.
func outlierDetection() *clusterv3.OutlierDetection {
	return &clusterv3.OutlierDetection{
		Consecutive_5Xx:                    wrapperspb.UInt32(5),
		EnforcingConsecutive_5Xx:           wrapperspb.UInt32(0),
		ConsecutiveGatewayFailure:          wrapperspb.UInt32(5),
		EnforcingConsecutiveGatewayFailure: wrapperspb.UInt32(100),
		EnforcingSuccessRate:               wrapperspb.UInt32(0),
		Interval:                           seconds(10),
		BaseEjectionTime:                   seconds(30),
		MaxEjectionTime:                    seconds(300),
		MaxEjectionPercent:                 wrapperspb.UInt32(50),
	}
}

func bodyBufferLimit(n int) *wrapperspb.UInt64Value { return wrapperspb.UInt64(uint64(n)) }
