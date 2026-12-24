// Package execution defines acknowledged execution lifecycle hooks shared by
// model and tool transports. Implementations own their policy and persistence.
package execution

import (
	"context"
	"time"
)

const AttemptHeader = "X-Aiplex-Attempt-ID"

type Resource struct{ Kind, ID string }

// Observation contains provider-normalized facts, not estimates. A cumulative
// observation replaces prior values only under the adapter's declared semantics.
type Observation struct {
	Source       string
	EventID      string
	ResourceID   string
	ModelVersion string
	Counters     map[string]int64
	Cumulative   bool
	Terminal     bool
	// Bound qualifies a non-terminal observation that ends a session without
	// final usage evidence: BoundLowerBound (counters are a lower bound),
	// BoundAmbiguous (counter composition across a resumed session is not
	// established) or BoundPartial (non-token units were not captured).
	// Empty means no qualification.
	Bound string
	// Dimensions are provider-reported billing dimensions of the observed
	// units (for example image_size, image_quality) and the batch marker
	// ("batch": "true"). They never change a counter.
	Dimensions map[string]string
}

// Usage-bound labels for Observation.Bound.
const (
	BoundLowerBound = "lower_bound"
	BoundAmbiguous  = "ambiguous"
	BoundPartial    = "partial"
)

// ResponseComplete means the response body/protocol completed. Terminal also
// requires native finality and the operation's declared usage evidence.
type Result struct {
	// Evidence separates dispatch, protocol completion and usage finality.
	// Normalize accepts the legacy flags below and rejects conflicting facts.
	Evidence         ResultEvidence
	StatusCode       int
	ResponseComplete bool
	Terminal         bool
	// Rejected means the provider refused the request with a status its
	// documentation defines as not processed and not billed (rate limit,
	// overload, authentication/permission or request validation before
	// generation). The response body is complete. A receipt may settle it
	// as one request with zero consumption instead of retaining exposure.
	Rejected bool
	// NotSent means the request provably never left AIPlex: the connection
	// to the provider could not be established, so no request byte was
	// written. Nothing can have been processed or billed.
	NotSent bool
	// Cached means the response was served from the AIPlex response cache
	// (an exact earlier answer): no provider ran. It counts as one request
	// with zero provider consumption.
	Cached bool
	// OutputTextBytes is the size of the generated text that arrived in a response
	// without a usable report of its usage. It is no such report. It allows a receipt
	// to estimate the consumption of a call that will not get one.
	OutputTextBytes int64
	// CallerGone means that the caller had left when the exchange ended. Finish finds
	// that out by itself, but a WebSocket has to be told apart by its session.
	CallerGone bool
	Err        error
}

// Lease is prepared after authorization and payload validation. BeforeDispatch
// runs immediately before provider I/O. After that claim, failures use Finish
// with uncertainty, never Abort. Observe/Resource/Finish must acknowledge durable
// state before a transport exposes terminal data to its client.
type Lease interface {
	BeforeDispatch(context.Context) error
	Observe(context.Context, Observation) error
	Resource(context.Context, Resource) error
	Finish(context.Context, Result) error
	Abort(context.Context) error
}

// AttemptReceipt identifies a durable attempt without changing native payloads.
// It does not own an admission reservation or assert that usage has settled.
type AttemptReceipt interface{ AttemptID() string }

// Receipt is the original name of AttemptReceipt.
// Deprecated: use AttemptReceipt; enforcement.ReservationReceipt owns admission.
type Receipt = AttemptReceipt

// StatusError exposes a safe client-facing status without leaking native
// credentials or raw internal failures. Transports may use it before headers.
type StatusError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
	Headers    map[string]string
}

func (e *StatusError) Error() string { return e.Code + ": " + e.Message }
