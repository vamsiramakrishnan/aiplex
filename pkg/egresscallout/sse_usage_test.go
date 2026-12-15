package egresscallout

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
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

func TestGoogleThinkingCountersAcrossDeliveryPaths(t *testing.T) {
	const body = `{"response":{"usageMetadata":{"promptTokenCount":20,"cachedContentTokenCount":7,"candidatesTokenCount":3,"thoughtsTokenCount":81,"totalTokenCount":104}}}`
	const stream = "data: " + body + "\r\n\r\ndata: [DONE]\r\n\r\n"
	for _, wire := range []string{WireGenAI, WireBusinessAICode, WireCloudCodePA, WireAntigravityWeb} {
		unary, ok := ExtractUsageFromResponse(wire, json.RawMessage(body))
		if !ok || unary.UsageUnknown || unary.OutputTokens == nil || *unary.OutputTokens != 3 ||
			unary.ThoughtTokens == nil || *unary.ThoughtTokens != 81 || unary.TotalTokens == nil || *unary.TotalTokens != 104 {
			t.Fatalf("%s: incomplete unary usage: %+v", wire, unary)
		}
		for cut := 0; cut <= len(stream); cut++ {
			acc := NewSSEUsageAccumulator(wire)
			acc.Feed([]byte(stream[:cut]))
			acc.Feed([]byte(stream[cut:]))
			got, complete := acc.Finish(true)
			if !complete || got.UsageUnknown || !reflect.DeepEqual(got, unary) {
				t.Fatalf("%s cut %d: got %+v, want %+v", wire, cut, got, unary)
			}
		}
	}

	// The processor sends observed_usage. A direct caller can supply the
	// SSE response instead. Both must feed identical quota and ledger draws.
	for _, req := range []SettleRequest{
		{ObservedUsage: &ObservedUsage{InputTokens: int64Ptr(20), CachedTokens: int64Ptr(7), OutputTokens: int64Ptr(3), ThoughtTokens: int64Ptr(81), TotalTokens: int64Ptr(104)}},
		{ResponseContentType: "text/event-stream", ResponseText: stream},
	} {
		res := Reservation{Target: ExtractedTarget{WireFormat: WireBusinessAICode}}
		req.HTTPStatus = http.StatusOK
		u, unknown, conflict := resolveSettleUsage(res, req)
		if unknown || conflict {
			t.Fatalf("valid thinking usage lost during settlement: unknown=%v conflict=%v", unknown, conflict)
		}
		ledger := u.ToLedgerUsage()
		if ledger == nil || *ledger.InputTokens != 20 || *ledger.CacheReadTokens != 7 || *ledger.OutputTokens != 3 ||
			*ledger.ReasoningTokens != 81 || *ledger.TotalTokens != 104 || ledger.CacheWriteTokens != nil {
			t.Fatalf("wrong ledger counters: %+v", ledger)
		}
	}
}

func TestSSEReasoningFailsClosedOnInconsistentCounters(t *testing.T) {
	for _, tc := range []struct{ wire, first, last string }{
		// Reasoning tokens on OpenAI are already included in completion.
		{WireOpenAI, `{"usage":{"completion_tokens":3}}`, `{"usage":{"completion_tokens_details":{"reasoning_tokens":8}}}`},
		// Each event alone is valid but the merged total cannot cover all components.
		{WireBusinessAICode, `{"usageMetadata":{"promptTokenCount":20}}`, `{"usageMetadata":{"candidatesTokenCount":3,"thoughtsTokenCount":81,"totalTokenCount":103}}`},
		// A corrupt final usage report must not leave an earlier snapshot chargeable.
		{WireBusinessAICode, `{"usageMetadata":{"totalTokenCount":20}}`, `{"usageMetadata":{"thoughtsTokenCount":81,"totalTokenCount":20}}`},
		{WireBusinessAICode, `{"usageMetadata":{"totalTokenCount":20}}`, `{"usageMetadata":{"thoughtsTokenCount":-1}}`},
	} {
		acc := NewSSEUsageAccumulator(tc.wire)
		acc.Feed([]byte("data: " + tc.first + "\n\ndata: " + tc.last + "\n\n"))
		if u, complete := acc.Finish(true); complete || !u.UsageUnknown || u.Known() {
			t.Fatalf("%s accepted inconsistent usage after %s: %+v", tc.wire, tc.last, u)
		}
	}
}

func TestBAICLaterPayloadSupersedesPriceEvidence(t *testing.T) {
	const complete = `{"usageMetadata":{"promptTokenCount":20,"cachedContentTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":21}}`
	const content = `{"response":{"candidates":[{"finishReason":"STOP"}]}}`
	const terminal = `{"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":8,"totalTokenCount":28}}`
	const partial = `{"usageMetadata":{"promptTokenCount":20,"cachedContentTokenCount":10}}`
	const totalOnly = `{"usageMetadata":{"totalTokenCount":28}}`
	const noTotal = `{"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":8}}`
	for _, pair := range [][2]string{{complete, content}, {complete, terminal}, {partial, terminal}, {totalOnly, noTotal}} {
		early, last := pair[0], pair[1]
		stream := "data: " + early + "\n\ndata: " + last + "\n\ndata: [DONE]\n\n"
		sse, _ := extractUsageFromSSE(WireBusinessAICode, []byte(stream))
		array, _ := ExtractUsageFromResponse(WireBusinessAICode, []byte("["+early+","+last+"]"))
		for _, u := range []*ObservedUsage{sse, array} {
			if last == content && u.Known() {
				t.Fatalf("stale counters %+v", u)
			}
			if last == noTotal && u != nil && u.TotalTokens != nil {
				t.Fatalf("stale total %+v", u)
			}
			if last == terminal && (!u.CompleteBAICTokens() || u.CachedTokens != nil || *u.TotalTokens != 28) {
				t.Fatalf("stale discount %+v", u)
			}
		}
	}
}

func TestBAICSSEPromptPrefixSuppliesOnlyInput(t *testing.T) {
	const stream = `data: {"usageMetadata":{"promptTokenCount":20,"cachedContentTokenCount":10}}

data: {"usageMetadata":{"candidatesTokenCount":8,"totalTokenCount":28}}

`
	for _, wire := range []string{WireBusinessAICode, WireAntigravityWeb} {
		u, ok := extractUsageFromSSE(wire, []byte(stream))
		if !ok || !u.CompleteBAICTokens() || *u.InputTokens != 20 || u.CachedTokens != nil {
			t.Fatalf("%s: wrong split usage %+v", wire, u)
		}
	}
}

func TestBAICUnsupportedUsageSurvivesLaterSnapshots(t *testing.T) {
	const terminal = `{"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":8,"totalTokenCount":28}}`
	for _, wire := range []string{WireBusinessAICode, WireAntigravityWeb} {
		for _, field := range []string{
			"cache_write_tokens", "cache_creation_input_tokens", "cache_write_input_tokens", "cache_creation_tokens", "cache_write_token_count",
			"toolUsePromptTokenCount", "tool_use_prompt_token_count", "tool_use_prompt_tokens", "tool_use_tokens", "totalToolUseTokens", "total_tool_use_tokens",
		} {
			t.Run(wire+"/"+field, func(t *testing.T) {
				prefix := `{"usageMetadata":{"promptTokenCount":20,"` + field + `":1}}`
				stream := "data: " + prefix + "\n\ndata: " + terminal + "\n\n"
				sse, _ := extractUsageFromSSE(wire, []byte(stream))
				array, _ := ExtractUsageFromResponse(wire, []byte("["+prefix+","+terminal+"]"))
				if sse.CompleteBAICTokens() || array.CompleteBAICTokens() {
					t.Fatalf("unsupported usage lost: stream %+v, array %+v", sse, array)
				}
			})
		}
	}
}

func TestBAICOversizedEventCannotBeClearedByTerminalUsage(t *testing.T) {
	acc := NewSSEUsageAccumulator(WireBusinessAICode, WithMaxSSELineBytes(128))
	acc.Feed([]byte("data: " + strings.Repeat("x", 130) + "\n\n"))
	acc.Feed([]byte(`data: {"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":8,"totalTokenCount":28}}` + "\n\n"))
	if u, complete := acc.Finish(true); complete || !u.UsageUnknown || !u.Known() {
		t.Fatalf("expected uncertain terminal usage, got %+v (complete=%v)", u, complete)
	}
}
