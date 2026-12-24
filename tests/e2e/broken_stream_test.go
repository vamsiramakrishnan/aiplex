//go:build e2e

package e2e

import (
	"bufio"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// startTokenProxy runs `aiplex auth token-proxy` for the access point and returns
// the address it serves.
func startTokenProxy(t *testing.T, e *env, ap string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), e.cliPath, "auth", "token-proxy", ap, "--listen", "127.0.0.1:0")
	cmd.Env = append(cleanEnv(), "HOME="+e.home, "AIPLEX_URL="+e.stack.APIURL, "AIPLEX_TOKEN="+e.stack.Token)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The test's context stops the process before its cleanups run.
	t.Cleanup(func() { _ = cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	url, listening := strings.CutPrefix(strings.TrimSpace(line), "Listening on ")
	if err != nil || !listening {
		t.Fatalf("token proxy said %q: %v", line, err)
	}
	return strings.TrimSuffix(url, "/ap/"+ap)
}

// A client must be able to tell a stream that broke at the provider from a finished
// one, also behind the local token proxy: the last event says so, and the transfer
// does not end properly.
func TestBrokenStreamThroughBinary(t *testing.T) {
	e := start(t)
	e.mustCLI("llm", "surfaces", "apply", "-f", writeFile(t, "surface.yaml", `surface:
  id: streams
  protocol: openai-chat
  origin: `+e.stack.ModelsURL+`
  models: [whole, cut-fault-dropafter]
  operations: [compat.chat-completions]
  provider: {id: openai-compatible, usage_semantics: openai, stream_usage: inject}
auth: {type: none}
`))
	e.mustCLI("access-points", "apply", "-f", writeFile(t, "ap.yaml", `id: streams
caller_kinds: [user, agent, client]
models:
  - {name: whole, surface_ref: streams, native_model: whole}
  - {name: cut, surface_ref: streams, native_model: cut-fault-dropafter}
`))
	stream := func(base, model string) (string, error) {
		t.Helper()
		r, err := http.NewRequest(http.MethodPost, base+"/ap/streams/v1/chat/completions", strings.NewReader(`{"model":"`+model+`","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+e.stack.Token)
		response, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if response.StatusCode != 200 {
			t.Fatalf("%d %s", response.StatusCode, body)
		}
		return string(body), err
	}
	for via, base := range map[string]string{"direct": e.stack.APIURL, "token proxy": startTokenProxy(t, e, "streams")} {
		t.Run(via, func(t *testing.T) {
			body, broken := stream(base, "whole")
			if events := sseData(body); broken != nil || len(events) == 0 || events[len(events)-1] != "[DONE]" || strings.Contains(body, `"error"`) {
				t.Fatalf("a finished stream ended with %v:\n%s", broken, body)
			}
			body, broken = stream(base, "cut")
			events := sseData(body)
			if broken == nil || len(events) != 2 || !strings.Contains(events[0], "partial") || !strings.Contains(events[1], `"upstream_response_incomplete"`) {
				t.Fatalf("a broken stream ended with %v:\n%s", broken, body)
			}
		})
	}
	classes := map[string]int{}
	for _, record := range waitRecords(t, e, "streams", 4) {
		classes[record.ModelID+" "+record.ErrorClass]++
		if (record.Status == usageledger.StatusOK) != (record.ErrorClass == "") {
			t.Errorf("%s: %s %q", record.ModelID, record.Status, record.ErrorClass)
		}
	}
	if len(classes) != 2 || classes["whole "] != 2 || classes["cut-fault-dropafter stream_aborted"] != 2 {
		t.Errorf("ledger: %v", classes)
	}
}
