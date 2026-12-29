package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// A long prompt is read a few times on its way through AIPlex, not dozens. Each
// call used to allocate about 51 bytes per prompt byte (62 with -race): two validators copied the
// whole request into a json.Decoder, and the text profile check read it again just
// before dispatch. This budget, for the whole test process (client, AIPlex and the
// test upstream), keeps those copies from coming back.
func TestLongPromptIsNotCopiedOverAndOver(t *testing.T) {
	text := strings.Repeat("a long prompt ", 300_000) // ~4.2 MB
	prompt := `{"contents":[{"role":"user","parts":[{"text":"` + text + `"}]}],"generationConfig":{"maxOutputTokens":3}}`
	f := quotaHostModelNew(t, true, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+quotaHostModelTerminal+"\n\n")
	}, func(cfg *QuotaHostConfig) {
		policy := &cfg.Tenants[0].Policy
		for i := range policy.Budgets {
			policy.Budgets[i].Limit = 1_000_000_000
		}
		policy.PriceBooks[0].Match = quotaplex.Match{Plane: "llmplex"}
	})
	f.promptAccessPoint(t)
	_ = attachLedger(t, f.handler)
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(f.signedIn(r.Context())))
		})
	})
	f.handler.MountAccessPointEndpoints(router)
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	call := func() {
		answer, err := http.Post(srv.URL+"/ap/team/v1beta/models/gemini:streamGenerateContent?alt=sse", "application/json", strings.NewReader(prompt))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(answer.Body)
		answer.Body.Close()
		if answer.StatusCode != 200 {
			t.Fatalf("%d %s", answer.StatusCode, raw)
		}
	}
	call() // warm
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	const n = 5
	for range n {
		call()
	}
	runtime.ReadMemStats(&b)
	perByte := float64(b.TotalAlloc-a.TotalAlloc) / float64(n*len(prompt))
	// Measured: about 26 bytes, and 37 with -race; before, 51 and 62.
	budget := 32.0
	if raceDetector {
		budget = 45
	}
	t.Logf("prompt %d bytes: %.1f bytes allocated per prompt byte per call (budget %.0f)", len(prompt), perByte, budget)
	if perByte > budget {
		t.Fatalf("a call allocates %.1f bytes per prompt byte; the budget is %.0f", perByte, budget)
	}
}
