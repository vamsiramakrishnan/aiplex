package usageledger

import "testing"

func TestExchangeFactsDerivesDispatchFromRecordedNotSent(t *testing.T) {
	cases := []struct {
		name         string
		record       Record
		wantDispatch string
	}{
		{
			name:         "recorded not_sent with no upstream status",
			record:       Record{NotSent: true, HTTPStatus: 502, ErrorClass: "UPSTREAM_UNAVAILABLE"},
			wantDispatch: "not_sent",
		},
		{
			name:         "legacy or connected failure without not_sent stays unknown",
			record:       Record{HTTPStatus: 502, ErrorClass: "UPSTREAM_UNAVAILABLE"},
			wantDispatch: "unknown",
		},
		{
			name:         "upstream provider status overrides to responded",
			record:       Record{NotSent: true, ProviderStatus: 500, HTTPStatus: 502},
			wantDispatch: "responded",
		},
		{
			name:         "routed attempt status overrides to responded",
			record:       Record{NotSent: true, Attempts: []Attempt{{Outcome: "http_5xx", UpstreamStatus: 502}}},
			wantDispatch: "responded",
		},
		{
			name:         "cache hit yields cached",
			record:       Record{Cache: &CacheInfo{Status: CacheHit}},
			wantDispatch: "cached",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExchangeFacts(tc.record).Dispatch; got != tc.wantDispatch {
				t.Fatalf("Dispatch = %q, want %q", got, tc.wantDispatch)
			}
		})
	}
}
