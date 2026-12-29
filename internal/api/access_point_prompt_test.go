package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// closeCounter counts the request bodies that the handlers close.
type closeCounter struct {
	io.ReadCloser
	closed *atomic.Int32
}

func (c closeCounter) Close() error {
	c.closed.Add(1)
	return c.ReadCloser.Close()
}

// A model can take minutes to finish an answer. Once it has begun one, nothing can need the
// prompt again, so an open call must not keep it in memory. What follows the answer must
// still work.
func TestAnsweredModelCallLetsGoOfItsPrompt(t *testing.T) {
	const calls = 2
	text := strings.Repeat("a long prompt ", 1<<15)
	for _, tc := range []struct{ name, path, body, attempts string }{
		{"one surface", "v1beta/models/gemini", `{%s}`, ""},
		{"after a failover", "v1beta/models/routed", `{%s}`, "busy:unavailable,surface:ok"},
		{"translated", "v1beta/models/code", `{%s}`, ""},
		{"Business AI Code", "v1beta/projects/any/locations/global", `{"aicode":{"experience":"code"},%s}`, ""},
		{"Cloud Code", "v1internal", `{"model":"assist","request":{%s}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompt := fmt.Sprintf(tc.body, `"contents":[{"role":"user","parts":[{"text":"`+text+`"}]}],"generationConfig":{"maxOutputTokens":3}`)
			var begun, closed atomic.Int32
			release := make(chan struct{})
			f := quotaHostModelNew(t, true, func(w http.ResponseWriter, r *http.Request) {
				if n, err := io.Copy(io.Discard, r.Body); n < int64(len(text)) || err != nil {
					t.Errorf("the model got %d bytes, %v", n, err)
				}
				if closed.Load() != begun.Load() {
					t.Error("the caller's request is closed before the model has answered")
				}
				if strings.Contains(r.URL.Path, "/busy/") {
					http.Error(w, `{"error":{"code":503,"message":"busy","status":"UNAVAILABLE"}}`, http.StatusServiceUnavailable)
					return
				}
				event := func(data string) {
					if !strings.Contains(r.URL.Path, "/publishers/") {
						data = `{"response":` + data + `}`
					}
					_, _ = io.WriteString(w, "data: "+data+"\n\n")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				event(`{"modelVersion":"model-v1","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"first words"}]}}]}`)
				w.(http.Flusher).Flush()
				<-release
				event(quotaHostModelTerminal)
			}, func(cfg *QuotaHostConfig) {
				policy, stream := &cfg.Tenants[0].Policy, cfg.Bindings[1]
				policy.Concurrency[0].Limit = 2 * calls // the attempts at the busy model count too
				for i := range policy.Budgets {
					policy.Budgets[i].Limit = 1_000_000
				}
				busy, code := stream, stream
				busy.ID, busy.ResourceID = "busy", "busy"
				code.ID, code.ResourceID, code.OperationID = "code", "code", modelapi.BusinessAICodeStreamGenerateOperation
				code.Provider, code.Region, code.Profile = modelapi.ProviderBusinessAICode, "global", quotaProfileGeminiAgentic
				assist := code
				assist.ID, assist.ResourceID, assist.OperationID = "assist", "assist", modelapi.CloudCodePAStreamGenerateOperation
				assist.Provider = modelapi.ProviderCloudCodePA
				policy.PriceBooks[0].Match = quotaplex.Match{Plane: "llmplex"}
				cfg.Bindings = append(cfg.Bindings, busy, code, assist)
			})
			finish := sync.OnceFunc(func() { close(release) })
			t.Cleanup(finish) // before the servers close
			f.promptAccessPoint(t)
			ledger := attachLedger(t, f.handler)
			router := chi.NewRouter()
			router.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					r = r.WithContext(f.signedIn(r.Context()))
					r.Body = closeCounter{r.Body, &closed}
					next.ServeHTTP(w, r)
				})
			})
			f.handler.MountAccessPointEndpoints(router)
			api := httptest.NewServer(router)
			t.Cleanup(api.Close)
			t.Cleanup(finish)

			before := liveHeap()
			var answers []*http.Response
			for range calls {
				answer, err := http.Post(api.URL+"/ap/team/"+tc.path+":streamGenerateContent?alt=sse", "application/json", strings.NewReader(prompt))
				if err != nil {
					t.Fatal(err)
				}
				defer answer.Body.Close()
				if answer.StatusCode != http.StatusOK {
					raw, _ := io.ReadAll(answer.Body)
					t.Fatalf("%d %s", answer.StatusCode, raw)
				}
				answers = append(answers, answer)
				if begun.Add(1) != closed.Load() {
					t.Errorf("%d answers have begun and %d requests are closed", begun.Load(), closed.Load())
				}
			}
			wait.Until(t, 5*time.Second, "the open calls to let go of their prompts", func() bool {
				return liveHeap()-before < int64(calls*len(text)*3/4)
			})

			finish()
			for _, answer := range answers {
				if raw, err := io.ReadAll(answer.Body); err != nil || !strings.Contains(string(raw), `"totalTokenCount":6`) {
					t.Errorf("the answer broke off: %v %s", err, raw)
				}
				if state := quotaHostModelAttempt(t, f, answer.Header.Get(execution.AttemptHeader)).Decision.State; state != "settled" {
					t.Errorf("the budget is %s", state)
				}
			}
			records := ledger()
			if len(records) != calls {
				t.Fatalf("%d usage records for %d calls", len(records), calls)
			}
			for _, r := range records {
				if r.Status != usageledger.StatusOK || r.Usage == nil || *r.Usage.InputTokens != 3 || outcomes(r) != tc.attempts {
					t.Errorf("recorded %+v, attempts %s", r, outcomes(r))
				}
			}
		})
	}
}

// promptAccessPoint exposes the fixture's surface alone and behind one that is busy, and
// the same model of Business AI Code and of Cloud Code.
func (f *quotaHostModelFixture) promptAccessPoint(t *testing.T) {
	t.Helper()
	record, err := f.resources.Get(t.Context(), "tenant", "model-surface", "surface")
	if err != nil {
		t.Fatal(err)
	}
	var busy ModelConnection
	if err = json.Unmarshal(record.Spec, &busy); err != nil {
		t.Fatal(err)
	}
	busy.Surface.ID, busy.Surface.Project = "busy", "busy"
	putProviderSurface(t, f.resources, busy)
	code := modelapi.Surface{ID: "code", Protocol: modelapi.ProtocolBusinessAICode, Origin: busy.Surface.Origin, APIVersion: "v1beta",
		Project: "project", Location: "global", Models: busy.Surface.Models, BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"}}
	assist := code
	assist.ID, assist.Protocol, assist.APIVersion, assist.BusinessAICode = "assist", modelapi.ProtocolCloudCodePA, "v1internal", nil
	for op, surface := range map[string]modelapi.Surface{modelapi.BusinessAICodeStreamGenerateOperation: code, modelapi.CloudCodePAStreamGenerateOperation: assist} {
		if surface.Operations, err = modelapi.SelectOperations(op); err != nil {
			t.Fatal(err)
		}
		putProviderSurface(t, f.resources, ModelConnection{IdentityRef: "host", BillingProject: "billing-project", Surface: surface})
	}
	cohesionRecord(t, f.resources, AccessPointKind, "team", AccessPoint{ID: "team", CallerKinds: []string{CallerUser}, Models: []AccessPointModel{
		{Name: "gemini", SurfaceRef: "surface", NativeModel: "model-v1"},
		{Name: "routed", Backends: backends("busy/model-v1", "surface/model-v1")},
		{Name: "code", SurfaceRef: "code", NativeModel: "model-v1"},
		{Name: "assist", SurfaceRef: "assist", NativeModel: "model-v1"},
	}})
	f.scopes = []string{"llm:surface:surface:*", "llm:surface:busy:*", "llm:surface:code:*", "llm:surface:assist:*", "llm:model:model-v1"}
}

func liveHeap() int64 {
	runtime.GC()
	runtime.GC() // a sync.Pool keeps its content for one collection
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}
