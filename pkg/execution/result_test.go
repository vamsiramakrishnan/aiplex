package execution

import (
	"errors"
	"testing"
)

func TestResultNormalizesLegacyEvidence(t *testing.T) {
	for _, test := range []struct {
		name string
		in   Result
		want ResultEvidence
	}{
		{"unknown", Result{}, ResultEvidence{}},
		{"not sent", Result{NotSent: true}, ResultEvidence{Dispatch: DispatchNotSent}},
		{"headers only", Result{StatusCode: 200}, ResultEvidence{Dispatch: DispatchResponded}},
		{"protocol without usage", Result{StatusCode: 200, ResponseComplete: true}, ResultEvidence{Dispatch: DispatchResponded, Protocol: ProtocolComplete}},
		{"terminal", Result{StatusCode: 200, ResponseComplete: true, Terminal: true}, ResultEvidence{Dispatch: DispatchResponded, Protocol: ProtocolComplete, Usage: UsageFinal}},
		{"rejected", Result{StatusCode: 429, ResponseComplete: true, Rejected: true}, ResultEvidence{Dispatch: DispatchResponded, Protocol: ProtocolComplete}},
		{"cached", Result{StatusCode: 200, ResponseComplete: true, Cached: true}, ResultEvidence{Dispatch: DispatchCached, Protocol: ProtocolComplete}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := test.in.Normalize()
			if err != nil || got.Evidence != test.want {
				t.Fatalf("evidence=%+v err=%v, want %+v", got.Evidence, err, test.want)
			}
			again, err := got.Normalize()
			if err != nil || again != got {
				t.Fatalf("normalization is not stable: %+v %v", again, err)
			}
		})
	}
}

func TestResultRejectsContradictoryEvidence(t *testing.T) {
	for name, result := range map[string]Result{
		"terminal without protocol": {Terminal: true},
		"unsent with headers":       {NotSent: true, StatusCode: 200},
		"unsent with complete body": {NotSent: true, ResponseComplete: true},
		"unsent cache hit":          {NotSent: true, Cached: true},
		"unsent partial usage":      {NotSent: true, Evidence: ResultEvidence{Usage: UsagePartial}},
		"unsent response evidence":  {NotSent: true, Evidence: ResultEvidence{Dispatch: DispatchResponded}},
		"complete and incomplete":   {ResponseComplete: true, Evidence: ResultEvidence{Protocol: ProtocolIncomplete}},
		"terminal partial usage":    {ResponseComplete: true, Terminal: true, Evidence: ResultEvidence{Usage: UsagePartial}},
		"incomplete rejection":      {Rejected: true},
		"cached provider rejection": {Cached: true, ResponseComplete: true, Rejected: true},
		"invalid status":            {StatusCode: -1},
		"invalid dispatch":          {Evidence: ResultEvidence{Dispatch: "invented"}},
		"invalid protocol":          {Evidence: ResultEvidence{Protocol: "invented"}},
		"invalid finality":          {Evidence: ResultEvidence{Usage: "invented"}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := result.Validate(); !errors.Is(err, ErrContradictoryResult) {
				t.Fatalf("contradictory result accepted: %+v, err=%v", result, err)
			}
		})
	}
}

func TestResultPreservesOrthogonalEvidence(t *testing.T) {
	cause := errors.New("downstream delivery failed")
	for _, evidence := range []ResultEvidence{
		{Dispatch: DispatchResponded, Protocol: ProtocolComplete, Usage: UsagePartial},
		{Dispatch: DispatchResponded, Protocol: ProtocolIncomplete, Usage: UsageFinal},
		{Dispatch: DispatchResponded, Protocol: ProtocolComplete, Usage: UsageFinal},
		{Dispatch: DispatchCached, Protocol: ProtocolComplete, Usage: UsageFinal},
	} {
		got, err := (Result{Evidence: evidence, Err: cause}).Normalize()
		if err != nil || got.Evidence != evidence || got.Err != cause {
			t.Fatalf("independent evidence was lost: %+v %v", got, err)
		}
		if got.Terminal != (evidence.Protocol == ProtocolComplete && evidence.Usage == UsageFinal) {
			t.Fatalf("legacy terminal does not reflect complete final evidence: %+v", got)
		}
	}
}
