package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestRequestTextIsWhatTheModelReads(t *testing.T) {
	word := strings.Repeat("iVBORw0KGgo", 200)
	for _, tc := range []struct {
		name, body string
		want       int64
	}{
		{"empty", ``, 0},
		{"names and values", `{"role":"user","text":"hello"}`, 17},
		{"numbers and literals", "{\n\t\"n\": [1, -2.5, true, null]\r\n}", 14},
		{"escapes count as one byte", `["a\"b\\c\nd"]`, 7},
		{"escaped characters", `["\u00e9\u4e2d"]`, 4},
		{"UTF-8", `["héllo"]`, 6},
		{"text without spaces", `["` + word + `"]`, int64(len(word))},
		{"text that looks like media", `["data:;base64,hello"]`, 18},
		{"unfinished string", `["hello`, 5},
		{"unfinished escape", `["hello\`, 6},
	} {
		if got := quotaRequestText([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: %d bytes, want %d", tc.name, got, tc.want)
		}
	}
}

func TestPartialUsageFollowsTheProviderFormat(t *testing.T) {
	request := []byte(`["` + strings.Repeat("word ", 80) + `"]`) // 400 bytes, 100 tokens
	ttlPair := map[string]string{"cache_write_5m_tokens": "a", "cache_write_1h_tokens": "b"}
	scalar := map[string]string{"cache_write_tokens": "a"}
	type counters = map[string]int64
	for _, tc := range []struct {
		name, profile       string
		meters              map[string]string
		interim             counters
		text                int64
		observed, estimated counters
	}{
		{"nothing reported", quotaProfileGemini, nil, nil, 30,
			counters{}, counters{"uncached_input_tokens": 100, "cached_tokens": 0, "output_tokens": 8}},
		{"no text either", quotaProfileGemini, nil, nil, 0,
			counters{}, counters{"uncached_input_tokens": 100, "cached_tokens": 0}},
		{"cache writes are estimated as ordinary input", quotaProfileAnthropic, ttlPair, nil, 0,
			counters{}, counters{"uncached_input_tokens": 100, "cached_tokens": 0, "cache_write_5m_tokens": 0, "cache_write_1h_tokens": 0}},
		{"gemini, nothing cached", quotaProfileGemini, nil, counters{"input_tokens": 80, "output_tokens": 5}, 40,
			counters{"uncached_input_tokens": 80, "cached_tokens": 0, "output_tokens": 5},
			counters{"uncached_input_tokens": 80, "cached_tokens": 0, "output_tokens": 10}},
		{"gemini, partly cached", quotaProfileGeminiAgentic, nil, counters{"input_tokens": 80, "cached_tokens": 60}, 0,
			counters{"uncached_input_tokens": 20, "cached_tokens": 60}, counters{"uncached_input_tokens": 20, "cached_tokens": 60}},
		{"anthropic input leaves the cache out", quotaProfileAnthropic, scalar, counters{"input_tokens": 20, "cached_tokens": 60, "cache_write_tokens": 7}, 0,
			counters{"uncached_input_tokens": 20, "cached_tokens": 60, "cache_write_tokens": 7},
			counters{"uncached_input_tokens": 20, "cached_tokens": 60, "cache_write_tokens": 7}},
		{"anthropic without cache activity", quotaProfileAnthropicAgentic, ttlPair, counters{"input_tokens": 20}, 0,
			counters{"uncached_input_tokens": 20, "cached_tokens": 0, "cache_write_5m_tokens": 0, "cache_write_1h_tokens": 0},
			counters{"uncached_input_tokens": 20, "cached_tokens": 0, "cache_write_5m_tokens": 0, "cache_write_1h_tokens": 0}},
		{"openai with a cache report", quotaProfileOpenAI, scalar, counters{"input_tokens": 80, "cached_tokens": 30, "cache_write_tokens": 10}, 0,
			counters{"uncached_input_tokens": 40, "cached_tokens": 30, "cache_write_tokens": 10},
			counters{"uncached_input_tokens": 40, "cached_tokens": 30, "cache_write_tokens": 10}},
		{"openai without one: the split is an estimate", quotaProfileOpenAIAgentic, nil, counters{"input_tokens": 80, "output_tokens": 3}, 0,
			counters{"output_tokens": 3}, counters{"uncached_input_tokens": 80, "cached_tokens": 0}},
		{"a report that contradicts itself", quotaProfileGemini, nil, counters{"input_tokens": 10, "cached_tokens": 60}, 0,
			counters{"cached_tokens": 60}, counters{"uncached_input_tokens": 0, "cached_tokens": 60}},
		{"total input", quotaProfileVertexOpenAI, nil, counters{"input_tokens": 80}, 12,
			counters{"input_tokens": 80}, counters{"input_tokens": 80, "output_tokens": 3}},
		{"embedding", quotaProfileEmbedding, nil, nil, 0,
			counters{}, counters{"input_tokens": 100}},
		{"embedding that is answered with text", quotaProfileEmbedding, nil, nil, 30,
			counters{}, counters{"input_tokens": 100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binding := QuotaBinding{Profile: tc.profile, Meters: map[string]string{"requests": "requests"}}
			maps.Copy(binding.Meters, tc.meters)
			for _, counter := range quotaProfileCounters(tc.profile) {
				binding.Meters[counter] = counter
			}
			before := maps.Clone(tc.interim)
			observed, estimated := quotaPartialUsage(binding, request)(tc.interim, tc.text)
			metered := func(all counters) counters {
				out := counters{}
				for counter, value := range all {
					if binding.Meters[counter] != "" {
						out[counter] = value
					}
				}
				return out
			}
			if !maps.Equal(metered(observed), tc.observed) || !maps.Equal(estimated, tc.estimated) {
				t.Errorf("observed %v, want %v; estimated %v, want %v", metered(observed), tc.observed, estimated, tc.estimated)
			}
			if !maps.Equal(before, tc.interim) {
				t.Errorf("the provider's report was changed: %v", tc.interim)
			}
		})
	}
}

// The reported case: usage comes with the last event only and the client leaves
// before it. The call must cost what the request and the received text cost.
func TestCancelledStreamIsBooked(t *testing.T) {
	const frame = "data: {\"responseId\":\"native-response\",\"modelVersion\":\"model-v1\",\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"text\":\"%s\"}]}}]%s}\r\n\r\n"
	body := `{"contents":[{"role":"user","parts":[{"text":"` + strings.Repeat("word ", 30) + `"}]}],"generationConfig":{"maxOutputTokens":8}}`
	// A model reads 207 bytes of the body, and the received text is 10.
	estimatedInput, estimatedOutput := int64(52), int64(3)

	for _, tc := range []struct {
		name, usage string
		actual      quotaplex.Vector
		basis       map[string]string
	}{
		{"no usage reported", "",
			quotaplex.Vector{"uncached_input_tokens": estimatedInput, "cached_tokens": 0, "output_tokens": estimatedOutput, "thought_tokens": 0, "usd": 2*estimatedInput + 3*estimatedOutput},
			map[string]string{"uncached_input_tokens": quotaplex.UsageEstimated, "cached_tokens": quotaplex.UsageEstimated, "output_tokens": quotaplex.UsageEstimated, "thought_tokens": quotaplex.UsageUnknown}},
		{"input reported", `,"usageMetadata":{"promptTokenCount":40,"cachedContentTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":41}`,
			quotaplex.Vector{"uncached_input_tokens": 30, "cached_tokens": 10, "output_tokens": estimatedOutput, "thought_tokens": 0, "usd": 2*30 + 10 + 3*estimatedOutput},
			map[string]string{"uncached_input_tokens": quotaplex.UsageObserved, "cached_tokens": quotaplex.UsageObserved, "output_tokens": quotaplex.UsageEstimated, "thought_tokens": quotaplex.UsageUnknown}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := quotaHostModelNew(t, true, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, frame, "hello", tc.usage)
				_, _ = fmt.Fprintf(w, frame, " worl", tc.usage)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}, nil)
			r := f.request("streamGenerateContent", "cancelled-stream", body, false)
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			rec := &quotaHostModelInspectWriter{ResponseRecorder: httptest.NewRecorder()}
			rec.beforeWrite = func(body []byte) {
				if strings.Contains(string(body), `" worl"`) {
					cancel()
				}
			}
			f.handler.NativeModel(rec, r.WithContext(ctx))

			attempt := rec.Header().Get(execution.AttemptHeader)
			info := quotaHostModelAttempt(t, f, attempt)
			if info.Decision.State != "unknown" || info.UnknownReason != "client_disconnected" {
				t.Fatalf("%+v", info)
			}
			engine := f.host.Engines()["tenant"]
			worker, err := quotaplex.NewRecovery(engine, nil)
			if err != nil {
				t.Fatal(err)
			}
			worker.SetAutoResolution(time.Minute, 0, nil)
			f.now = f.now.Add(2 * time.Minute)
			if report, err := worker.RecoverAttempts(t.Context(), quotaplex.RecoveryPage{TenantID: "tenant", Limit: 10}); err != nil || report.Settled != 1 {
				t.Fatalf("%+v %v", report, err)
			}
			info = quotaHostModelAttempt(t, f, attempt)
			for meter, want := range tc.actual {
				if info.Actual[meter] != want {
					t.Errorf("%s: booked %d, want %d", meter, info.Actual[meter], want)
				}
			}
			if info.Decision.State != "settled" || !maps.Equal(info.UsageBasis, tc.basis) {
				t.Errorf("state %s, basis %v, want %v", info.Decision.State, info.UsageBasis, tc.basis)
			}
			for _, limit := range info.Plan.Budgets {
				balance, err := engine.BudgetBalance(t.Context(), "tenant", limit.Key)
				if err != nil || balance.Held != 0 || limit.MeterID == "usd" && (balance.Consumed != tc.actual["usd"] || balance.Estimated != 1) {
					t.Errorf("%s: %+v %v", limit.MeterID, balance, err)
				}
			}
		})
	}
}

// In a fast stream a write to the caller often fails before anything else shows that
// the caller has gone.
func TestFailedWriteMeansThatTheCallerLeft(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("HTTP2 %t", http2), func(t *testing.T) {
			received, served := make(chan struct{}), make(chan struct{})
			var caller *http.ResponseController
			f := quotaHostModelNew(t, true, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				event := func() {
					_, _ = io.WriteString(w, quotaHostModelSSEFirst)
					w.(http.Flusher).Flush()
				}
				event()
				<-received
				if err := caller.SetWriteDeadline(time.Unix(1, 0)); err != nil {
					t.Error(err)
				}
				event()
				<-r.Context().Done()
			}, nil)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(served)
				caller = http.NewResponseController(w)
				f.handler.NativeModel(w, f.request("streamGenerateContent", "failed-write", quotaHostModelBody, false).WithContext(f.signedIn(r.Context())))
			}))
			server.EnableHTTP2 = http2
			server.StartTLS()
			defer server.Close()

			response, err := server.Client().Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			close(received)
			<-served
			if info := quotaHostModelAttempt(t, f, response.Header.Get(execution.AttemptHeader)); info.Decision.State != "unknown" || info.UnknownReason != quotaplex.UnknownClientDisconnected {
				t.Fatalf("%s, %s", info.Decision.State, info.UnknownReason)
			}
		})
	}
}

// The egress processor reports from outside. If it never does, the attempt ends
// with the estimate that was stored at the claim.
func TestUnreportedEgressCallIsBooked(t *testing.T) {
	now := apQuotaNow
	clock := func() time.Time { return now }
	cfg := baicNativeTariffConfig()
	f := nativeEgressFixture(t, cfg, "0.20")
	host, err := NewQuotaHost(t.Context(), cfg, quotaplex.NewMemoryStore(), clock, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = host
	f.h.AttachBudgets()
	engine := host.Engines()["tenant"]
	worker, err := quotaplex.NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	worker.SetAutoResolution(0, time.Minute, nil)
	sweep := func() quotaplex.RecoveryReport {
		t.Helper()
		report, err := worker.RecoverAttempts(t.Context(), quotaplex.RecoveryPage{TenantID: "tenant", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return report
	}

	out := baicEvaluate(t, f, strictBAICBody())
	if !out.BAICTokenBudget {
		t.Fatalf("%+v", out)
	}
	open, err := engine.InventoryOpen(t.Context(), "tenant", "dispatching", 0, "", 10)
	if err != nil || len(open.Records) != 1 {
		t.Fatalf("%+v %v", open, err)
	}
	attempt := open.Records[0].ID

	now = now.Add(15 * time.Minute) // the last moment at which a report can arrive
	if report := sweep(); report.Abandoned != 0 {
		t.Fatalf("given up while the processor can still report: %+v", report)
	}
	now = now.Add(egressReportGrace + time.Second)
	if report := sweep(); report.Abandoned != 1 {
		t.Fatalf("%+v", report)
	}
	now = now.Add(2 * time.Minute)
	if report := sweep(); report.Settled != 1 {
		t.Fatalf("%+v", report)
	}
	info, err := engine.GetAttempt(t.Context(), "tenant", attempt)
	if err != nil || info.Decision.State != "settled" {
		t.Fatalf("%+v %v", info, err)
	}
	if info.Actual["uncached_input_tokens"] == 0 || info.UsageBasis["uncached_input_tokens"] != quotaplex.UsageEstimated || info.UsageBasis["output_tokens"] != quotaplex.UsageUnknown || info.Actual["usd"] != 4*info.Actual["uncached_input_tokens"] {
		t.Fatalf("booked %v on the basis of %v", info.Actual, info.UsageBasis)
	}

	var spec budgets.Budget
	record, err := f.store.Get(t.Context(), "tenant", BudgetKind, "paid")
	if err != nil || json.Unmarshal(record.Spec, &spec) != nil {
		t.Fatal(err)
	}
	tree, err := budgets.NewTree([]budgets.Budget{spec})
	if err != nil {
		t.Fatal(err)
	}
	for _, operator := range []bool{true, false} {
		status, _, _, err := f.h.budgetStatusForModelImpl(t.Context(), "tenant", tree, spec, "", "", operator, false)
		if err != nil || status.Spent != budgets.FormatAmount(info.Actual["usd"], 6) {
			t.Fatalf("%+v %v", status, err)
		}
		if shown := status.EstimatedRequests != nil && *status.EstimatedRequests == 1; shown != operator {
			t.Fatalf("operator %t: %+v", operator, status)
		}
	}
}

// An incomplete breakdown settles nothing, but what it says is kept and replaces
// the estimate made from the request.
func TestIncompleteEgressReportIsKept(t *testing.T) {
	f := nativeEgressFixture(t, baicNativeTariffConfig(), "0.20")
	out := baicEvaluate(t, f, strictBAICBody())
	w := f.call(http.MethodPost, "/api/v1/egress/settle", fmt.Sprintf(`{"reservation_id":%q,"http_status":200,"observed_usage":{"input_tokens":20,"cached_tokens":5,"output_tokens":3,"total_tokens":99}}`, out.ReservationID))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	engine := f.h.Quota.Engines()["tenant"]
	open, err := engine.InventoryOpen(t.Context(), "tenant", "unknown", 0, "", 10)
	if err != nil || len(open.Records) != 1 {
		t.Fatalf("%+v %v", open, err)
	}
	info, err := engine.GetAttempt(t.Context(), "tenant", open.Records[0].ID)
	want := quotaplex.Vector{"uncached_input_tokens": 15, "cached_tokens": 5, "output_tokens": 3}
	if err != nil || !maps.Equal(info.ObservedUsage, want) || !maps.Equal(info.EstimatedUsage, want) {
		t.Fatalf("observed %v, estimated %v, want %v (%v)", info.ObservedUsage, info.EstimatedUsage, want, err)
	}
}
