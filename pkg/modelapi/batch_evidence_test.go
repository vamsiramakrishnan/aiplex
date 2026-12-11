package modelapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"testing"
)

func TestOpenAIBatchRequiresAnExplicitOutcome(t *testing.T) {
	for _, line := range []string{
		`{"custom_id":"a"}`,
		`{"custom_id":"a","response":null,"error":null}`,
		`{"custom_id":"a","response":{}}`,
		`{"custom_id":"a","response":{"status_code":0}}`,
		`{"custom_id":"a","response":{"status_code":200,"body":{}},"error":{"code":"batch_expired"}}`,
		`{"custom_id":"a","error":{}}`,
		`{"custom_id":"a","error":"bad"}`,
	} {
		if _, err := parseBatchLine(ProviderOpenAI, "output", []byte(line)); err == nil {
			t.Errorf("accepted uncertain batch outcome %s", line)
		}
	}
	for _, line := range []string{
		`{"custom_id":"a","response":{"status_code":429},"error":null}`,
		`{"custom_id":"a","response":null,"error":{"code":"batch_expired"}}`,
	} {
		if item, err := parseBatchLine(ProviderOpenAI, "error", []byte(line)); err != nil || item.succeeded {
			t.Errorf("rejected explicit failure %s: %v", line, err)
		}
	}
}

func TestOpenAIBatchDistinctEvidenceAcrossDownloads(t *testing.T) {
	for _, first := range []string{"output", "error"} {
		t.Run(first+" first", func(t *testing.T) {
			h := newBatchHarness(t, Provider{ID: ProviderOpenAI}, ProtocolOpenAIBatches, []string{"fixture-model-a"}, "openai.v1.files-content", "openai.v1.batches-get")
			ctx := context.Background()
			owner := Owner{"tenant", "alice", "native"}
			rec := BatchRecord{Owner: owner, Provider: ProviderOpenAI, BatchID: "batch_1", Expected: -1}
			if _, err := h.store.SaveBatch(ctx, rec, 0); err != nil {
				t.Fatal(err)
			}
			if err := h.ownership.Bind(ctx, owner, Resource{providerBatchResource, rec.BatchID}); err != nil {
				t.Fatal(err)
			}
			status := `{"id":"batch_1","status":"completed","request_counts":{"total":3,"completed":2,"failed":1},"output_file_id":"file-output","error_file_id":"file-error"}`
			h.route("GET", "/v1/batches/batch_1", 200, "application/json", []byte(status))
			if w := h.do(h.gateway(nil), "GET", "/v1/batches/batch_1", "", nil); w.Code != 200 {
				t.Fatalf("get: %d %s", w.Code, w.Body)
			}
			fetch := func(part string, body []byte) {
				t.Helper()
				path := "/v1/files/file-" + part + "/content"
				h.route("GET", path, 200, "application/octet-stream", body)
				w := h.do(h.gateway(nil), "GET", path, "", nil)
				if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), body) {
					t.Fatalf("fetch %s: %d %s", part, w.Code, w.Body)
				}
				saved, _, err := h.store.LoadBatch(ctx, owner, ProviderOpenAI, rec.BatchID)
				if err != nil {
					t.Fatal(err)
				}
				if saved.Settled {
					for _, p := range saved.Parts {
						if len(p.IDHashes) != 0 {
							t.Fatal("settled record retained item fingerprints")
						}
					}
				}
				raw, err := json.Marshal(saved)
				if err != nil || bytes.Contains(raw, []byte("request-")) {
					t.Fatalf("raw custom_id persisted: %v", err)
				}
			}
			out := fixture(t, "openai", "batch.output.jsonl")
			failures := fixture(t, "openai", "batch.errors.jsonl")
			overlap := bytes.Replace(failures, []byte("request-3"), []byte("request-1"), 1)
			if first == "output" {
				fetch("output", out)
				fetch("error", overlap)
			} else {
				fetch("error", overlap)
				fetch("output", out)
			}
			if calls, records := h.settler.counts(); calls != 0 || records != 0 {
				t.Fatal("overlap in output and error files released an unaccounted item")
			}
			fetch("error", failures)
			fetch("output", out)
			if calls, records := h.settler.counts(); calls != 1 || records != 1 {
				t.Fatalf("corrected download: settles=%d records=%d", calls, records)
			}
		})
	}
}

func TestBatchRejectsConflictingUsage(t *testing.T) {
	for _, tc := range []struct{ provider, body string }{
		{ProviderAnthropic, `{"usage":{"input_tokens":10,"cache_creation_input_tokens":9,"cache_creation":{"ephemeral_5m_input_tokens":7}}}`},
		{ProviderAnthropic, `{"usage":{"cache_creation":{"future_bucket":7}}}`},
		{ProviderOpenAI, `{"usage":{"input_tokens_details":{"cached_tokens":2},"prompt_tokens_details":{"cached_tokens":7}}}`},
		{ProviderOpenAI, `{"usage":{"input_tokens_details":{"cache_write_tokens":-2}}}`},
		{ProviderOpenAI, `{"usage":{"output_tokens_details":{"reasoning_tokens":1,"thinking_tokens":2}}}`},
		{ProviderOpenAI, `{"usage":{"input_tokens_details":{"cache_write_tokens":5,"cache_write_tokens_details":{"ttl_30m_tokens":4}}}}`},
		{ProviderOpenAI, `{"usage":{"input_tokens":7},"usageMetadata":{"input_tokens":2}}`},
		{ProviderOpenAI, `{"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":8}}`},
		{ProviderOpenAI, `{"usage":{"input_tokens":7,"input_tokens_details":{"cached_tokens":6,"cache_write_tokens":2}}}`},
		{ProviderGeminiDeveloper, `{"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"thoughtsTokenCount":3,"totalTokenCount":6}}`},
	} {
		if c, _, err := nativeBodyCounters(tc.provider, []byte(tc.body)); err == nil {
			t.Errorf("accepted conflicting usage %s: %v", tc.body, c)
		}
	}
}

func FuzzBatchUsageParity(f *testing.F) {
	f.Add(int64(5), int64(2), int64(3))
	f.Add(int64(5), int64(3), int64(3))
	f.Add(int64(-1), int64(0), int64(0))
	f.Add(int64(0), int64(0), int64(0))
	f.Fuzz(func(t *testing.T, scalar, short, long int64) {
		body := []byte(fmt.Sprintf(`{"usage":{"input_tokens":3,"cache_read_input_tokens":2,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":%d}}}`, scalar, short, long))
		valid := short >= 0 && short <= 1<<53 && long >= 0 && long <= 1<<53 && scalar == short+long && scalar <= 1<<53
		c, _, err := nativeBodyCounters(ProviderAnthropic, body)
		if (err == nil) != valid {
			t.Fatalf("batch %s: valid=%v counters=%v err=%v", body, valid, c, err)
		}
		sync, err := (&Gateway{}).inspectJSON(context.Background(), Owner{}, Operation{ID: "anthropic.messages"}, body, true, true)
		if (err == nil && sync.usage != nil) != valid {
			t.Fatalf("synchronous usage: valid=%v, error=%v", valid, err)
		}
		if !valid {
			return
		}
		if n, ok := c["cache_write_tokens"]; !ok || n != scalar || n != sync.usage.Counters["cache_write_tokens"] || c["input_tokens"] != scalar+5 || c["uncached_input_tokens"] != 3 {
			t.Fatalf("wrong normalized counters: %v", c)
		}
	})
}

func TestAnthropicBatchCountDisagreementSurvivesRefresh(t *testing.T) {
	item := aggregateBatchLines([]batchLine{{id: "a", succeeded: true}})
	record := BatchRecord{Provider: ProviderAnthropic, Expected: 2, Parts: map[string]BatchPart{"results": item}}
	status := map[string]json.RawMessage{"processing_status": []byte(`"ended"`), "request_counts": []byte(`{"succeeded":1,"processing":0,"canceled":0,"errored":0,"expired":0}`)}
	for i := 0; i < 2; i++ {
		applyBatchObject(ProviderAnthropic, status, &record)
		if _, ok, err := batchSettlement(record); err != nil || ok {
			t.Fatalf("partial evidence settled after refresh %d: %+v (%v)", i, record, err)
		}
	}
}

func TestGeminiBatchRequiresFailureEvidence(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"code":0}`, `{"code":-1}`, `"unavailable"`} {
		rec := BatchRecord{Provider: ProviderGeminiDeveloper, Expected: -1}
		object := map[string]json.RawMessage{
			"state": []byte(`"BATCH_STATE_SUCCEEDED"`), "batchStats": []byte(`{"requestCount":"1"}`),
			"output": []byte(`{"inlinedResponses":{"inlinedResponses":[{"error":` + raw + `}]}}`),
		}
		applyGeminiBatchObject(object, &rec)
		if _, ok, err := batchSettlement(rec); err != nil || ok {
			t.Errorf("accepted invalid failure %s: %+v (%v)", raw, rec, err)
		}
	}
}

func TestOpenAIBatchEvidenceMigrationAndReplacement(t *testing.T) {
	output := aggregateBatchLines([]batchLine{{id: "a", succeeded: true}})
	failure := aggregateBatchLines([]batchLine{{id: "b"}})
	rec := BatchRecord{Provider: ProviderOpenAI, BatchID: "b", Ended: true, OutputFileID: "out", ErrorFileID: "err", Expected: 2, Parts: map[string]BatchPart{"output": output, "error": failure}}
	// Simulate an already stored v0.6.1 part with no ID fingerprints.
	output.IDs = nil
	rec.Parts["output"] = output
	check := func(complete bool) {
		t.Helper()
		if _, ok, err := batchSettlement(rec); err != nil || ok != complete {
			t.Fatalf("complete=%v, want %v, err=%v", ok, complete, err)
		}
	}
	check(false)
	output.IDHashes = []byte("bad")
	rec.Parts["output"] = output
	check(false)
	rec.Parts["output"] = aggregateBatchLines([]batchLine{{id: "a", succeeded: true}})
	check(true)
	status := map[string]json.RawMessage{"status": []byte(`"completed"`), "output_file_id": []byte(`"new-output"`), "request_counts": []byte(`{"total":2}`)}
	applyBatchObject(ProviderOpenAI, status, &rec)
	check(false)
	rec.Parts["output"] = aggregateBatchLines([]batchLine{{id: "a", succeeded: true}})
	status["usage"] = []byte(`{"input_tokens":-1}`)
	applyBatchObject(ProviderOpenAI, status, &rec)
	check(false)
	status["usage"] = []byte(`{"input_tokens":0}`)
	applyBatchObject(ProviderOpenAI, status, &rec)
	check(true)
}

func TestNestedUsageDoesNotOverwriteEnvelope(t *testing.T) {
	body := []byte(`{"usage":{"input_tokens":34},"response":{"usage":{"input_tokens":1}}}`)
	if _, err := (&Gateway{}).inspectJSON(context.Background(), Owner{}, Operation{ID: "openai.v1.responses"}, body, true, true); err == nil {
		t.Fatal("contradictory envelope and nested usage accepted")
	}
}

func TestBatchCompositionCannotWrapToZero(t *testing.T) {
	counters := map[string]int64{"input_tokens": math.MaxInt64, "output_tokens": math.MaxInt64, "thought_tokens": 1, "tool_use_tokens": 1, "total_tokens": 0}
	if batchTokenCompositionAgrees(ProviderGeminiDeveloper, counters) {
		t.Fatal("oversized token components reconciled to zero")
	}
	counters = map[string]int64{"input_tokens": 0, "cached_tokens": math.MaxInt64, "cache_write_tokens": math.MaxInt64}
	if batchTokenCompositionAgrees(ProviderOpenAI, counters) {
		t.Fatal("oversized cache components reconciled to zero")
	}
}

func TestOpenAIBatchFileRemovalDropsPriorEvidence(t *testing.T) {
	for _, part := range []string{"output", "error"} {
		t.Run(part, func(t *testing.T) {
			rec := BatchRecord{Provider: ProviderOpenAI, BatchID: "batch", OutputFileID: "out", ErrorFileID: "err", Expected: 2,
				Parts: map[string]BatchPart{part: aggregateBatchLines([]batchLine{{id: "old", succeeded: part == "output"}})}}
			// The corrected count would match the *removed* file by itself.
			status := map[string]json.RawMessage{
				"status": []byte(`"completed"`), "request_counts": []byte(`{"total":1}`),
				"output_file_id": []byte(`null`), "error_file_id": []byte(`null`),
			}
			applyBatchObject(ProviderOpenAI, status, &rec)
			if rec.OutputFileID != "" || rec.ErrorFileID != "" || len(rec.Parts) != 0 {
				t.Fatalf("removed file retained: %+v", rec)
			}
			if _, ok, err := batchSettlement(rec); err != nil || ok {
				t.Fatalf("removed file settled: %v %v", ok, err)
			}
		})
	}
}

func TestOpenAIBatchMalformedFileBlocksSettlementUntilCorrected(t *testing.T) {
	for _, raw := range []string{`""`, `"bad/file"`, `42`, `{}`} {
		rec := BatchRecord{Provider: ProviderOpenAI, BatchID: "batch", Expected: 2, OutputFileID: "out", ErrorFileID: "err",
			Parts: map[string]BatchPart{"output": aggregateBatchLines([]batchLine{{id: "ok", succeeded: true}}), "error": aggregateBatchLines([]batchLine{{id: "bad"}})}}
		status := map[string]json.RawMessage{"status": []byte(`"completed"`), "request_counts": []byte(`{"total":1}`), "error_file_id": []byte(raw)}
		applyBatchObject(ProviderOpenAI, status, &rec)
		if rec.ErrorFileID != "" || len(rec.Parts) != 1 {
			t.Fatalf("retained malformed %s: %+v", raw, rec)
		}
		// A sparse refresh supplies no correction. The remaining file alone
		// covers the new total but must not release a hold yet.
		delete(status, "error_file_id")
		applyBatchObject(ProviderOpenAI, status, &rec)
		if _, ok, err := batchSettlement(rec); err != nil || ok {
			t.Fatalf("missing correction after %s: %v %v", raw, ok, err)
		}
		status["error_file_id"] = []byte(`null`)
		applyBatchObject(ProviderOpenAI, status, &rec)
		if result, ok, err := batchSettlement(rec); err != nil || !ok || result.Succeeded != 1 {
			t.Fatalf("corrected %s: %v %v", raw, ok, err)
		}
	}
}
