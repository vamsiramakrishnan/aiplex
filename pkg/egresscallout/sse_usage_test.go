package egresscallout

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"testing"
)

func TestSSEUsageAccumulatorChunkBoundariesAndWires(t *testing.T) {
	t.Run("anthropic_1byte_crlf_comments_multiline", func(t *testing.T) {
		stream := "\xef\xbb\xbf: keepalive\r\n" +
			"event: message_start\r\n" +
			"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100,\r\n" +
			"data: \"cache_read_input_tokens\":20,\"cache_creation_input_tokens\":5,\"output_tokens\":1}}}\r\n\r\n" +
			"event: content_block_delta\r" +
			"data: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hello\"}}\r\r" +
			"event: message_delta\r\n" +
			"data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":42,\"output_tokens_details\":{\"thinking_tokens\":11}}}\r\n\r\n" +
			"event: message_stop\n" +
			"data: {\"type\":\"message_stop\"}"

		acc := NewSSEUsageAccumulator(WireAnthropic, WithMaxSSELineBytes(0), WithMaxSSEEventBytes(-5))
		raw := []byte(stream)
		for i := range raw {
			acc.Feed(raw[i : i+1])
		}
		u, complete := acc.Finish(true)
		if !complete || u == nil || u.UsageUnknown {
			t.Fatalf("expected complete anthropic usage, got u=%+v complete=%v", u, complete)
		}
		if u.InputTokens == nil || *u.InputTokens != 125 ||
			u.CachedTokens == nil || *u.CachedTokens != 20 ||
			u.CacheWriteTokens == nil || *u.CacheWriteTokens != 5 ||
			u.OutputTokens == nil || *u.OutputTokens != 42 ||
			u.ThoughtTokens == nil || *u.ThoughtTokens != 11 {
			t.Fatalf("unexpected anthropic usage: %+v", u)
		}
	})

	t.Run("openai_chat_and_responses_api", func(t *testing.T) {
		chatSSE := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":null}\r\n\r\n" +
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":80,\"completion_tokens\":20,\"total_tokens\":100,\"prompt_tokens_details\":{\"cached_tokens\":16},\"completion_tokens_details\":{\"reasoning_tokens\":4}}}\r\n\r\n" +
			"data: [DONE]\r\n\r\n"
		accChat := NewSSEUsageAccumulator(WireOpenAI)
		accChat.Feed([]byte(chatSSE[:17]))
		accChat.Feed([]byte(chatSSE[17:]))
		u, complete := accChat.Finish(true)
		if !complete || u == nil || u.UsageUnknown || *u.InputTokens != 80 || *u.OutputTokens != 20 || *u.TotalTokens != 100 || *u.CachedTokens != 16 || *u.ThoughtTokens != 4 {
			t.Fatalf("unexpected openai chat usage: u=%+v complete=%v", u, complete)
		}

		respSSE := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"usage\":null}}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":311,\"input_tokens_details\":{\"cached_tokens\":256},\"output_tokens\":88,\"output_tokens_details\":{\"reasoning_tokens\":12},\"total_tokens\":399}}}\n\n"
		accResp := NewSSEUsageAccumulator(WireOpenAI)
		for i := 0; i < len(respSSE); i += 7 {
			end := min(i+7, len(respSSE))
			accResp.Feed([]byte(respSSE[i:end]))
		}
		u2, complete2 := accResp.Finish(true)
		if !complete2 || u2 == nil || u2.UsageUnknown || *u2.InputTokens != 311 || *u2.CachedTokens != 256 || *u2.OutputTokens != 88 || *u2.ThoughtTokens != 12 || *u2.TotalTokens != 399 {
			t.Fatalf("unexpected openai responses usage: u=%+v complete=%v", u2, complete2)
		}
	})

	t.Run("google_family_wires", func(t *testing.T) {
		for _, tc := range []struct {
			wire    string
			payload string
		}{
			{WireGenAI, "data: {\"usageMetadata\":{\"promptTokenCount\":30,\"candidatesTokenCount\":12,\"totalTokenCount\":42}}\n\n"},
			{WireBusinessAICode, "data: {\"response\":{\"usageMetadata\":{\"promptTokenCount\":30,\"candidatesTokenCount\":12,\"totalTokenCount\":42}}}\n\n"},
			{WireCloudCodePA, "data: {\"response\":{\"usageMetadata\":{\"promptTokenCount\":30,\"candidatesTokenCount\":12,\"totalTokenCount\":42}}}\n\n"},
			{WireAntigravityWeb, "data: [{\"response\":{\"usageMetadata\":{\"promptTokenCount\":30,\"candidatesTokenCount\":12,\"totalTokenCount\":42}}}]\n\n"},
		} {
			acc := NewSSEUsageAccumulator(tc.wire)
			acc.Feed([]byte(tc.payload))
			u, complete := acc.Finish(true)
			if !complete || u == nil || u.UsageUnknown || *u.InputTokens != 30 || *u.OutputTokens != 12 || *u.TotalTokens != 42 {
				t.Fatalf("%s: got u=%+v complete=%v", tc.wire, u, complete)
			}
		}
	})
}

func TestSSEUsageAccumulatorFailClosedCompleteness(t *testing.T) {
	t.Run("anthropic_truncated_after_message_start", func(t *testing.T) {
		stream := "event: message_start\n" +
			"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":55,\"output_tokens\":1}}}\n\n" +
			"event: content_block_delta\n" +
			"data: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"partial\"}}\n\n"
		acc := NewSSEUsageAccumulator(WireAnthropic)
		acc.Feed([]byte(stream))
		u, complete := acc.Finish(true)
		if complete || u == nil || !u.UsageUnknown {
			t.Fatalf("expected incomplete UsageUnknown=true for truncated anthropic stream, got u=%+v complete=%v", u, complete)
		}
		if u.InputTokens == nil || *u.InputTokens != 55 || u.OutputTokens != nil {
			t.Fatalf("expected preserved InputTokens=55 and nil OutputTokens, got %+v", u)
		}
	})

	t.Run("google_prompt_only_chunk_is_incomplete", func(t *testing.T) {
		for _, wf := range []string{WireGenAI, WireBusinessAICode, WireCloudCodePA, WireAntigravityWeb} {
			acc := NewSSEUsageAccumulator(wf)
			acc.Feed([]byte("data: {\"usageMetadata\":{\"promptTokenCount\":99}}\n\n"))
			u, complete := acc.Finish(true)
			if complete || u == nil || !u.UsageUnknown || u.InputTokens == nil || *u.InputTokens != 99 {
				t.Fatalf("%s: expected incomplete prompt-only usage, got u=%+v complete=%v", wf, u, complete)
			}
		}
	})

	t.Run("end_of_stream_false_never_flushes_and_marks_unknown", func(t *testing.T) {
		acc := NewSSEUsageAccumulator(WireOpenAI)
		acc.Feed([]byte("data: {\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n"))
		acc.Feed([]byte("data: {\"usage\":{\"prompt_tokens\":99,\"completion_tokens\":99}}")) // unterminated trailing event
		u, complete := acc.Finish(false)
		if complete || u == nil || !u.UsageUnknown {
			t.Fatalf("expected complete=false and UsageUnknown=true when endOfStream=false, got u=%+v complete=%v", u, complete)
		}
		if *u.InputTokens != 10 {
			t.Fatalf("expected unterminated trailing event not to flush when endOfStream=false, got %+v", u)
		}

		accEmpty := NewSSEUsageAccumulator(WireOpenAI)
		uEmpty, completeEmpty := accEmpty.Finish(false)
		if completeEmpty || uEmpty == nil || !uEmpty.UsageUnknown || uEmpty.Known() {
			t.Fatalf("expected non-nil empty UsageUnknown=true, got %+v complete=%v", uEmpty, completeEmpty)
		}
	})

	t.Run("engine_settle_marks_truncated_anthropic_sse_unknown_exposure", func(t *testing.T) {
		eng := NewEngine(NewReservationStore(), EngineOptions{})
		id := Identity{TenantID: "t1", PrincipalID: "alice"}
		evalResp, err := eng.Evaluate(context.Background(), id, EvaluateRequest{
			ProxyID:         "extproc-1",
			DestinationHost: "api.anthropic.com",
			DestinationPath: "/v1/messages",
			Method:          http.MethodPost,
			WireFormat:      WireAnthropic,
			Body:            json.RawMessage(`{"model":"claude-sonnet-4-6","stream":true,"messages":[]}`),
		})
		if err != nil || evalResp.Decision != DecisionAllow {
			t.Fatalf("Evaluate failed: resp=%+v err=%v", evalResp, err)
		}
		sr, err := eng.Settle(context.Background(), id, SettleRequest{
			ReservationID:       evalResp.ReservationID,
			HTTPStatus:          http.StatusOK,
			ResponseContentType: "text/event-stream",
			ResponseText:        "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":42,\"output_tokens\":1}}}\n\n",
		})
		if err != nil || !sr.Settled || !sr.UnknownExposure {
			t.Fatalf("expected UnknownExposure=true for truncated anthropic SSE, got %+v err=%v", sr, err)
		}
	})
}

func TestSSEUsageAccumulatorOversizedRecoveryAndO1Memory(t *testing.T) {
	t.Run("discards_oversized_line_and_event_then_recovers", func(t *testing.T) {
		acc := NewSSEUsageAccumulator(
			WireOpenAI,
			WithMaxSSELineBytes(128),
			WithMaxSSEEventBytes(256),
		)
		// Oversized single line (>128B) inside event 1.
		acc.Feed([]byte("data: " + strings.Repeat("x", 300) + "\ndata: trailing-same-event\n\n"))
		// Oversized multi-line event (each line <=128B, combined event >256B).
		for i := 0; i < 4; i++ {
			acc.Feed([]byte("data: " + strings.Repeat("y", 80) + "\n"))
		}
		acc.Feed([]byte("\n"))
		// Later valid terminal usage event.
		acc.Feed([]byte("data: {\"usage\":{\"prompt_tokens\":19,\"completion_tokens\":7,\"total_tokens\":26}}\n\n"))

		if !acc.SawOversizedEvent() {
			t.Fatal("expected SawOversizedEvent() == true")
		}
		u, complete := acc.Finish(true)
		if !complete || u == nil || u.UsageUnknown || *u.InputTokens != 19 || *u.OutputTokens != 7 || *u.TotalTokens != 26 {
			t.Fatalf("expected clean recovery after oversized events, got u=%+v complete=%v", u, complete)
		}
	})

	t.Run("bounded_memory_across_6mib_stream", func(t *testing.T) {
		acc := NewSSEUsageAccumulator(WireOpenAI)
		deltaChunk := []byte("data: {\"choices\":[{\"delta\":{\"content\":\"" + strings.Repeat("a", 4000) + "\"}}]}\n\n")
		batch := bytes.Repeat(deltaChunk, 8) // ~32 KiB per Feed call

		runtime.GC()
		var before runtime.MemStats
		runtime.ReadMemStats(&before)

		const totalTarget = 6 << 20
		for sent := 0; sent < totalTarget; sent += len(batch) {
			acc.Feed(batch)
		}
		acc.Feed([]byte("data: {\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":50,\"total_tokens\":150}}\n\ndata: [DONE]\n\n"))

		runtime.GC()
		var after runtime.MemStats
		runtime.ReadMemStats(&after)

		u, complete := acc.Finish(true)
		if !complete || u == nil || *u.TotalTokens != 150 || acc.SawOversizedEvent() {
			t.Fatalf("unexpected 6MiB stream result: u=%+v complete=%v oversized=%v", u, complete, acc.SawOversizedEvent())
		}
		if after.HeapAlloc > before.HeapAlloc+(2<<20) {
			t.Fatalf("heap grew unexpectedly on 6MiB SSE stream: before=%d after=%d", before.HeapAlloc, after.HeapAlloc)
		}
	})

	t.Run("openai_input_only_stream_is_incomplete", func(t *testing.T) {
		acc := NewSSEUsageAccumulator(WireOpenAI)
		acc.Feed([]byte("data: {\"type\":\"response.in_progress\",\"response\":{\"usage\":{\"input_tokens\":120}}}\n\n"))
		acc.Feed([]byte("data: [DONE]\n\n"))
		u, complete := acc.Finish(true)
		if complete || u == nil || !u.UsageUnknown {
			t.Fatalf("input-only OpenAI SSE stream must stay UsageUnknown (complete=false), got complete=%v u=%+v", complete, u)
		}
	})

	t.Run("cross_event_invalid_usage_falls_back_to_unknown", func(t *testing.T) {
		acc := NewSSEUsageAccumulator(WireOpenAI)
		// Event 1 sets input=100, cached=90; Event 2 overwrites input=50 without cached_tokens.
		acc.Feed([]byte("data: {\"usage\":{\"prompt_tokens\":100,\"prompt_tokens_details\":{\"cached_tokens\":90}}}\n\n"))
		acc.Feed([]byte("data: {\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":10,\"total_tokens\":60}}\n\ndata: [DONE]\n\n"))
		u, complete := acc.Finish(true)
		if complete || u == nil || !u.UsageUnknown {
			t.Fatalf("inconsistent cross-event counters must fall back to UsageUnknown, got complete=%v u=%+v", complete, u)
		}
		if err := u.Validate(); err == nil {
			// Merged unknown usage must either clear invalid counters or remain valid for settlement.
		} else {
			t.Fatalf("merged UsageUnknown fallback must still pass ObservedUsage.Validate(), got %v (%+v)", err, u)
		}
	})
}
