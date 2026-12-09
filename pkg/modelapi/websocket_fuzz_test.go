package modelapi

import (
	"testing"
)

func FuzzWebSocketUsageExtractors(f *testing.F) {
	seeds := [][]byte{
		[]byte(`{}`),
		[]byte(`null`),
		[]byte(`{"input_tokens":null,"output_tokens":null,"total_tokens":null}`),
		[]byte(`{"input_tokens":null,"output_tokens":0}`),
		[]byte(`{"input_tokens":10,"output_tokens":5,"input_token_details":{"cached_tokens":null}}`),
		[]byte(`{"input_tokens":-1,"output_tokens":5}`),
		[]byte(`{"input_tokens":0,"output_tokens":0,"total_tokens":0}`),
		[]byte(`{"type":"tokens","input_tokens":null,"output_tokens":12}`),
		[]byte(`{"type":"tokens","input_tokens":-5}`),
		[]byte(`{"type":"duration","seconds":1.25}`),
		[]byte(`{"type":"duration","seconds":null}`),
		[]byte(`{"type":"duration","seconds":-5}`),
		[]byte(`{"type":"duration","seconds":1e300}`),
		[]byte(`[]`),
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 32<<10 {
			return
		}
		if rt := openAIRealtimeUsage(raw); rt != nil {
			if len(rt) == 0 {
				t.Fatalf("openAIRealtimeUsage returned empty non-nil map for %q", raw)
			}
			for k, v := range rt {
				if v < 0 || v > 1<<53 {
					t.Fatalf("openAIRealtimeUsage[%q] out of bounds (%d) for %q", k, v, raw)
				}
			}
		}
		if tr, nonToken := transcriptionUsage(raw); tr != nil {
			if len(tr) == 0 {
				t.Fatalf("transcriptionUsage returned empty non-nil map for %q", raw)
			}
			for k, v := range tr {
				if v < 0 || (!nonToken && v > 1<<53) {
					t.Fatalf("transcriptionUsage[%q] out of bounds (%d, nonToken=%v) for %q", k, v, nonToken, raw)
				}
			}
		}
	})
}

func TestWebSocketUsageNullValuesStayUnknown(t *testing.T) {
	if got := openAIRealtimeUsage([]byte(`{"input_tokens":null,"output_tokens":null}`)); got != nil {
		t.Fatalf("expected nil for null realtime usage fields, got %v", got)
	}
	partial := openAIRealtimeUsage([]byte(`{"input_tokens":null,"output_tokens":7}`))
	if _, ok := partial["input_tokens"]; ok {
		t.Fatalf("null input_tokens became %v", partial)
	}
	if partial["output_tokens"] != 7 {
		t.Fatalf("unexpected output_tokens: %v", partial)
	}
	if got, _ := transcriptionUsage([]byte(`{"type":"tokens","input_tokens":null}`)); got != nil {
		t.Fatalf("expected nil for null transcription tokens, got %v", got)
	}
}
