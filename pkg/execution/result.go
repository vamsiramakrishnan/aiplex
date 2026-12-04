package execution

import (
	"errors"
	"fmt"
)

// DispatchState describes what is established about this attempt's provider I/O.
// A claim authorizes dispatch; it does not establish that bytes reached a provider.
type DispatchState string

const (
	DispatchUnknown   DispatchState = ""
	DispatchNotSent   DispatchState = "not_sent"
	DispatchPossible  DispatchState = "possibly_sent"
	DispatchResponded DispatchState = "responded"
	DispatchCached    DispatchState = "cached"
)

type ProtocolState string

const (
	ProtocolUnknown    ProtocolState = ""
	ProtocolIncomplete ProtocolState = "incomplete"
	ProtocolComplete   ProtocolState = "complete"
)

type UsageFinality string

const (
	UsageUnknown UsageFinality = ""
	UsagePartial UsageFinality = "partial"
	UsageFinal   UsageFinality = "final"
)

// ResultEvidence contains independent facts. In particular, a complete protocol
// can omit final usage, and final usage can survive a later delivery failure.
// UsageFinal does not replace an acknowledged terminal Observation. Rejected and
// Cached remain separate facts: both may complete a protocol without consumption.
type ResultEvidence struct {
	Dispatch DispatchState
	Protocol ProtocolState
	Usage    UsageFinality
}

var ErrContradictoryResult = errors.New("execution result contains contradictory evidence")

// Normalize fills either representation from established facts in the other.
// False legacy flags carry no assertion, so explicitly typed evidence can be
// adopted incrementally. Err is independent of finality: a client write or an
// acknowledgement may fail after the provider supplied complete evidence.
func (r Result) Normalize() (Result, error) {
	invalid := func(reason string) (Result, error) {
		return Result{}, fmt.Errorf("%w: %s", ErrContradictoryResult, reason)
	}
	if r.StatusCode != 0 && (r.StatusCode < 100 || r.StatusCode > 599) {
		return invalid("invalid response status")
	}
	switch r.Evidence.Dispatch {
	case DispatchUnknown, DispatchNotSent, DispatchPossible, DispatchResponded, DispatchCached:
	default:
		return invalid("unknown dispatch evidence")
	}
	switch r.Evidence.Protocol {
	case ProtocolUnknown, ProtocolIncomplete, ProtocolComplete:
	default:
		return invalid("unknown protocol evidence")
	}
	switch r.Evidence.Usage {
	case UsageUnknown, UsagePartial, UsageFinal:
	default:
		return invalid("unknown usage evidence")
	}
	if r.Terminal && !r.ResponseComplete && r.Evidence.Protocol != ProtocolComplete {
		return invalid("terminal completion requires a complete protocol")
	}
	if r.ResponseComplete {
		if r.Evidence.Protocol == ProtocolIncomplete {
			return invalid("protocol is both complete and incomplete")
		}
		r.Evidence.Protocol = ProtocolComplete
	}
	if r.Terminal {
		if r.Evidence.Usage == UsagePartial {
			return invalid("terminal completion has partial usage")
		}
		r.Evidence.Usage = UsageFinal
	}
	if r.NotSent {
		if r.Evidence.Dispatch != DispatchUnknown && r.Evidence.Dispatch != DispatchNotSent {
			return invalid("unsent attempt has other dispatch evidence")
		}
		r.Evidence.Dispatch = DispatchNotSent
	}
	if r.Cached {
		if r.Evidence.Dispatch != DispatchUnknown && r.Evidence.Dispatch != DispatchCached {
			return invalid("cache hit has provider dispatch evidence")
		}
		r.Evidence.Dispatch = DispatchCached
	}
	r.NotSent = r.Evidence.Dispatch == DispatchNotSent
	r.Cached = r.Evidence.Dispatch == DispatchCached
	r.ResponseComplete = r.Evidence.Protocol == ProtocolComplete
	r.Terminal = r.ResponseComplete && r.Evidence.Usage == UsageFinal
	if r.NotSent && (r.StatusCode != 0 || r.ResponseComplete || r.Evidence.Usage != UsageUnknown || r.Rejected) {
		return invalid("unsent attempt has provider response or usage evidence")
	}
	if r.Rejected && (!r.ResponseComplete || r.Cached) {
		return invalid("provider rejection requires a complete provider response")
	}
	if r.Evidence.Dispatch == DispatchUnknown && (r.StatusCode != 0 || r.ResponseComplete) {
		r.Evidence.Dispatch = DispatchResponded
	}
	return r, nil
}

func (r Result) Validate() error {
	_, err := r.Normalize()
	return err
}
