//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const voiceResource = "projects/qual-proj/locations/us-central1/publishers/google/models/gemini-live-test"

// Only the provider is simulated. The CLI, access point, credentials, session
// admission, ledger and budget all run in their normal processes.
func voiceProvider(t *testing.T, calls *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n > 2 {
			t.Error("gateway dialed the provider after budget exhaustion")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if r.URL.RequestURI() != "/ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent" ||
			r.Header.Get("Authorization") != "Bearer test-live-credential" || r.Header.Get("Sec-WebSocket-Protocol") != "" {
			t.Error("provider received incorrect route, credential or browser subprotocol")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.Close()
		_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
		var setup struct{ Setup struct{ Model string } }
		if err := ws.ReadJSON(&setup); err != nil || setup.Setup.Model != voiceResource {
			t.Errorf("wrong setup model or invalid setup: %v", err)
			return
		}
		kind := websocket.TextMessage
		if n == 2 {
			// Gemini Live can transport JSON in binary frames. Both variants
			// must reach the browser and the gateway's usage observer.
			kind = websocket.BinaryMessage
		}
		reply := func(msg string) {
			if err := ws.WriteMessage(kind, []byte(msg)); err != nil {
				t.Errorf("provider reply: %v", err)
			}
		}
		reply(`{"setupComplete":{}}`)
		var input struct {
			RealtimeInput struct {
				Audio struct {
					Data     []byte
					MimeType string
				}
				AudioStreamEnd bool
			}
		}
		if err := ws.ReadJSON(&input); err != nil || !bytes.Equal(input.RealtimeInput.Audio.Data, []byte{1, 2, 3, 4}) ||
			input.RealtimeInput.Audio.MimeType != "audio/pcm;rate=16000" {
			t.Errorf("wrong microphone format or samples: %v", err)
			return
		}
		reply(`{"serverContent":{"inputTranscription":{"text":"draft a test"}}}`)
		reply(`{"serverContent":{"outputTranscription":{"text":"test is ready"}}}`)
		reply(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"BQYHCA=="}}]}}}`)
		// A live turn may end only after input stops. On the second session
		// the user presses Finish after the turn has already ended.
		const turn = `{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":3,"totalTokenCount":7}}`
		if n == 2 {
			reply(turn)
		}
		if err := ws.ReadJSON(&input); err != nil || !input.RealtimeInput.AudioStreamEnd {
			t.Errorf("missing audioStreamEnd: %v", err)
			return
		}
		if n == 1 {
			reply(turn)
		} else {
			reply(`{"serverContent":{"inputTranscription":{"text":" please"}}}`)
		}
		// Let the companion end the session. No further turn will arrive.
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}
}

func voiceStack(t *testing.T, calls *atomic.Int32) *env {
	t.Helper()
	provider := httptest.NewServer(voiceProvider(t, calls))
	t.Cleanup(provider.Close)
	connections := writeFile(t, "connections.json", map[string]any{
		"network": map[string]any{"allow_loopback": true, "allowed_origins": []string{provider.URL}},
		"identities": []map[string]any{{
			"id": "live-cred", "tenant_id": devstack.DevTenant, "type": "bearer-env",
			"token_env": "QUAL_LIVE_TOKEN", "allowed_origins": []string{provider.URL},
		}},
	})
	quota := buildBAICVertexQuotaDoc(devstack.DevTenant)
	quota["host"].(map[string]any)["bindings"] = []map[string]any{{
		"id": "live", "tenant_id": devstack.DevTenant, "plane": "llmplex", "resource_id": "vertex-payg",
		"operation_id": "live.connect", "provider": "google", "billing_account": "qual-proj", "region": "us-central1",
		"model": "gemini-live-test", "profile": "request-count", "funding_account_id": "dev",
		"meters": map[string]string{"requests": "requests"},
	}}
	e := start(t, func(o *devstack.Options) {
		o.Quota = true
		o.Env = []string{"AIPLEX_CONNECTIONS_FILE=" + connections, "QUAL_LIVE_TOKEN=test-live-credential",
			"AIPLEX_QUOTA_FILE=" + writeFile(t, "quota.json", quota)}
	})
	e.mustCLI("llm", "surfaces", "apply", "-f", writeFile(t, "surface.yaml", `identity_ref: live-cred
surface:
  id: vertex-payg
  protocol: google-genai
  origin: `+provider.URL+`
  api_version: v1
  project: qual-proj
  location: us-central1
  publisher: google
  models: [gemini-live-test]
  operations: [live.connect]
`))
	e.mustCLI("access-points", "apply", "-f", writeFile(t, "ap.yaml", `id: talk
caller_kinds: [user]
models:
  - {name: gemini-live-test, surface_ref: vertex-payg, native_model: gemini-live-test}
`))
	e.mustCLI("budgets", "create", "calls", "--unit", "requests", "--amount", "2", "--window", "day", "--access-point", "talk")
	return e
}

// Start the local companion and connect the way a browser does.
func voiceDialer(t *testing.T, e *env) func(string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	cmd := exec.CommandContext(ctx, e.cliPath, "voice", "talk", "--model", "gemini-live-test", "--setup-model", voiceResource, "--no-open")
	cmd.Env = append(cleanEnv(), "HOME="+e.home, "AIPLEX_URL="+e.stack.APIURL, "AIPLEX_TOKEN="+e.stack.Token)
	log := &syncBuffer{}
	cmd.Stderr = log
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	scanner := bufio.NewScanner(out)
	if !scanner.Scan() {
		t.Fatalf("no local link: %s", log.String())
	}
	link, err := url.Parse(scanner.Text())
	if err != nil || link.Scheme != "http" || link.Hostname() != "127.0.0.1" || link.RawQuery != "" || strings.Contains(scanner.Text(), e.stack.Token) {
		t.Fatal("expected a local link without the caller token")
	}
	options, err := url.ParseQuery(link.Fragment)
	if err != nil || options.Get("key") == "" || options.Get("point") != "talk" || options.Get("model") != "gemini-live-test" || options.Get("mode") != "dictate" {
		t.Fatal("incomplete local voice settings")
	}
	dial := websocket.Dialer{Subprotocols: []string{"aiplex." + options.Get("key")}}
	return func(mode string) *websocket.Conn {
		t.Helper()
		ws, _, err := dial.DialContext(ctx, "ws://"+link.Host+"/session?mode="+mode,
			http.Header{"Origin": {"http://" + link.Host}})
		if err != nil {
			t.Fatalf("voice socket: %v", err)
		}
		_ = ws.SetReadDeadline(time.Now().Add(8 * time.Second))
		t.Cleanup(func() { ws.Close() })
		return ws
	}
}

func checkVoiceLedger(t *testing.T, e *env) {
	t.Helper()
	doc := e.mustCLI("usage", "records", "--budget", "calls", "-o", "json").Out
	for _, private := range []string{"draft a test", "test is ready", "AQIDBA==", "BQYHCA==", "test-live-credential", e.stack.Token} {
		if strings.Contains(doc, private) {
			t.Fatal("private session data reached the ledger")
		}
	}
	var page struct{ Records []usageledger.Record }
	if err := json.Unmarshal([]byte(doc), &page); err != nil || len(page.Records) != 2 {
		t.Fatalf("expected two voice sessions, got %d: %v", len(page.Records), err)
	}
	for _, r := range page.Records {
		if r.PrincipalDisplay != devstack.DevEmail || r.AccessPointID != "talk" || r.Operation != "live.connect" ||
			r.ModelID != "gemini-live-test" || !r.Session || r.Requests != 1 || r.Source != usageledger.SourceManaged ||
			r.Usage == nil || r.Usage.TotalTokens == nil || *r.Usage.TotalTokens != 7 ||
			r.Usage.InputTokens == nil || *r.Usage.InputTokens != 4 || r.Usage.OutputTokens == nil || *r.Usage.OutputTokens != 3 {
			usage, _ := json.Marshal(r.Usage)
			t.Fatalf("unexpected session attribution or usage for %s on %s/%s: %s", r.PrincipalDisplay, r.AccessPointID, r.ModelID, usage)
		}
	}
	// The second session had activity after its last usage snapshot. Its
	// counts are still observable, but cannot be presented as final.
	first, second := page.Records[0], page.Records[1]
	if second.StartedAt.Before(first.StartedAt) {
		first, second = second, first
	}
	if first.Status != usageledger.StatusOK || first.UsageBound != "" || second.UsageBound != usageledger.UsageLowerBound {
		t.Fatalf("unexpected usage status/bounds: %s %q then %s %q", first.Status, first.UsageBound, second.Status, second.UsageBound)
	}
}

func receiveVoice(t *testing.T, ws *websocket.Conn) (string, string) {
	t.Helper()
	kind, data, err := ws.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if kind == websocket.BinaryMessage {
		return "audio", string(data)
	}
	var message struct{ Type, Text string }
	if err := json.Unmarshal(data, &message); err != nil {
		t.Fatal(err)
	}
	return message.Type, message.Text
}

func TestVoiceLiveSessionThroughAccessPoint(t *testing.T) {
	var calls atomic.Int32
	e := voiceStack(t, &calls)
	dial := voiceDialer(t, e)
	for i, mode := range []string{"live", "dictate"} {
		ws := dial(mode)
		expect := func(want, payload string) {
			t.Helper()
			event, detail := receiveVoice(t, ws)
			if event != want || detail != payload {
				t.Fatalf("%s: want %s %q, got %s %q", mode, want, payload, event, detail)
			}
		}
		expect("ready", "")
		if err := ws.WriteMessage(websocket.BinaryMessage, []byte{1, 2, 3, 4}); err != nil {
			t.Fatal(err)
		}
		expect("input", "draft a test")
		if mode == "live" {
			expect("output", "test is ready")
			expect("audio", "\x05\x06\x07\x08")
		} else {
			// Dictation must drop both model speech and output captions.
			expect("turn", "")
		}
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		if err := ws.WriteMessage(websocket.TextMessage, []byte("finish")); err != nil {
			t.Fatal(err)
		}
		if mode == "live" {
			expect("turn", "")
		} else {
			expect("input", " please")
		}
		expect("done", "")
		ws.Close()
		eventually(t, 5*time.Second, func() error {
			status := budgetStatusOf(t, e.mustCLI("budgets", "status", "calls", "-o", "json"))
			if status["spent"] != fmt.Sprint(i+1) || status["reserved"] != "0" {
				return fmt.Errorf("session budget did not settle once: %v", status)
			}
			return nil
		})
	}
	event, detail := receiveVoice(t, dial("live"))
	if event != "error" || !strings.Contains(detail, "budget") || calls.Load() != 2 {
		t.Fatalf("expected quota refusal without provider dial, got %s %q and %d dials", event, detail, calls.Load())
	}
	checkVoiceLedger(t, e)
}
