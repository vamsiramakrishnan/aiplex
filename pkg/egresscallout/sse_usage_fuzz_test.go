package egresscallout

import (
	"reflect"
	"testing"
)

// FuzzSSEUsageChunking checks that the usage the accumulator reports does not
// depend on how the network split the stream. Envoy hands ext_proc arbitrary
// body chunks, so a CR at the end of one chunk and LF at the start of the next,
// or a line split mid-UTF-8, must give the same result as one contiguous body.
func FuzzSSEUsageChunking(f *testing.F) {
	seeds := []string{
		"data: {\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":5,\"total_tokens\":8}}\n\ndata: [DONE]\n\n",
		"event: message_start\r\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":1}}}\r\n\r\n" +
			"event: message_delta\r\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":9}}\r\n\r\n",
		"data: {\"usageMetadata\":{\"promptTokenCount\":4,\"candidatesTokenCount\":6,\"totalTokenCount\":10}}\r\r",
		": comment\n\ndata: {\"response\":{\"usageMetadata\":{\"promptTokenCount\":2,\"candidatesTokenCount\":2,\"thoughtsTokenCount\":5}}}\n\n",
		"data: {\"usage\":\ndata: {\"prompt_tokens\":1}}\n\n",
	}
	wires := []string{WireOpenAI, WireAnthropic, WireGenAI, WireCloudCodePA, WireBusinessAICode, WireAntigravityWeb}
	for i, s := range seeds {
		f.Add([]byte(s), uint8(i), uint16(7), uint16(31), true)
	}
	f.Fuzz(func(t *testing.T, body []byte, wireSel uint8, cut1, cut2 uint16, eos bool) {
		if len(body) > 1<<16 {
			return
		}
		wire := wires[int(wireSel)%len(wires)]
		// Small bounds so the oversize paths are reachable from short inputs.
		opts := []SSEAccumulatorOption{WithMaxSSELineBytes(512), WithMaxSSEEventBytes(2048)}

		whole := NewSSEUsageAccumulator(wire, opts...)
		whole.Feed(body)
		wantUsage, wantComplete := whole.Finish(eos)

		a, b := int(cut1)%(len(body)+1), int(cut2)%(len(body)+1)
		if a > b {
			a, b = b, a
		}
		split := NewSSEUsageAccumulator(wire, opts...)
		split.Feed(body[:a])
		split.Feed(body[a:b])
		split.Feed(body[b:])
		gotUsage, gotComplete := split.Finish(eos)

		bytewise := NewSSEUsageAccumulator(wire, opts...)
		for i := range body {
			bytewise.Feed(body[i : i+1])
		}
		byteUsage, byteComplete := bytewise.Finish(eos)

		if gotComplete != wantComplete || !reflect.DeepEqual(gotUsage, wantUsage) {
			t.Fatalf("split at %d,%d changed usage: whole=(%+v,%v) split=(%+v,%v)", a, b, wantUsage, wantComplete, gotUsage, gotComplete)
		}
		if byteComplete != wantComplete || !reflect.DeepEqual(byteUsage, wantUsage) {
			t.Fatalf("byte-at-a-time changed usage: whole=(%+v,%v) bytes=(%+v,%v)", wantUsage, wantComplete, byteUsage, byteComplete)
		}
		if split.SawOversizedEvent() != whole.SawOversizedEvent() || bytewise.SawOversizedEvent() != whole.SawOversizedEvent() {
			t.Fatalf("oversize detection depends on chunking")
		}
		// Unknown is never zero: an incomplete result must not claim completeness.
		if wantComplete && wantUsage == nil {
			t.Fatalf("complete usage reported without a usage record")
		}
	})
}
