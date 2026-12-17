package main

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

var voiceLimitsMeta = regexp.MustCompile(`<meta name="aiplex-voice-limits" content="([^"]*)">`)

// The page's only source of limits is the meta element the CLI renders.
// Each value must equal the relay's constant, so the two cannot drift.
func TestVoicePageLimits(t *testing.T) {
	p := &voicePage{host: "127.0.0.1:33445", key: "private-key"}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host = p.host
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	body := w.Body.String()
	match := voiceLimitsMeta.FindStringSubmatch(body)
	if w.Code != http.StatusOK || match == nil {
		t.Fatalf("page has no limits: %d", w.Code)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.HasPrefix(csp, "default-src 'none'") || strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("CSP weakened: %s", csp)
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, "{{") {
		t.Fatal("page carries inline script or an unrendered template")
	}
	var got map[string]int64
	if err := json.Unmarshal([]byte(html.UnescapeString(match[1])), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{
		"connectMs":         (voiceDialTimeout + voiceSetupTimeout + voicePageSlack).Milliseconds(),
		"finishMs":          (voiceFinishTimeout + voicePageSlack).Milliseconds(),
		"returnMs":          (voiceServerRead + voicePageSlack).Milliseconds(),
		"promptBytes":       voicePromptBytes,
		"sendBacklogBytes":  voiceSendBacklogBytes,
		"captureRate":       voiceCaptureRate,
		"captureFrameBytes": voiceCaptureFrameBytes,
		"captureBacklog":    voiceCaptureBacklog,
		"replyRate":         voiceReplyRate,
		"playbackSeconds":   voicePlaybackSeconds,
		"playbackBuffers":   voicePlaybackBuffers,
	}
	if len(got) != len(want) {
		t.Fatalf("page limits %v, want %v", got, want)
	}
	for name, value := range want {
		if got[name] != value {
			t.Errorf("page limit %s = %d, relay constant = %d", name, got[name], value)
		}
	}
	// The page's timers back up the relay's own, which must fire first.
	if got["connectMs"] <= (voiceDialTimeout+voiceSetupTimeout).Milliseconds() || got["finishMs"] <= voiceFinishTimeout.Milliseconds() {
		t.Error("the page would time out before the relay reports why")
	}
	// A capture packet must fit the relay's read limit and be whole samples.
	if voiceCaptureFrameBytes > voiceMicFrameBytes || voiceCaptureFrameBytes%2 != 0 {
		t.Error("capture packets exceed the relay's read limit")
	}
}

// A gateway that stops answering pings is closed by the relay's heartbeat,
// well before the two-minute idle timer, and the page is told.
func TestVoiceClosesSilentGateway(t *testing.T) {
	closed := make(chan struct{})
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		if _, _, err = c.ReadMessage(); err != nil {
			return
		}
		_ = c.WriteJSON(map[string]any{"setupComplete": struct{}{}})
		c.SetPingHandler(func(string) error { return nil }) // half-open: never answer
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				close(closed)
				return
			}
		}
	}))
	defer gateway.Close()
	page := &voicePage{key: "private-key", token: "cli-token", model: testVoiceModel, endpoint: "ws" + strings.TrimPrefix(gateway.URL, "http"),
		upstreamLiveness: modelapi.WebSocketLiveness{PingInterval: 5 * time.Millisecond, PongWait: 100 * time.Millisecond}}
	srv := httptest.NewUnstartedServer(page)
	page.host = srv.Listener.Addr().String()
	srv.Start()
	defer srv.Close()
	d := websocket.Dialer{Subprotocols: []string{"aiplex." + page.key}}
	c, _, err := d.Dial("ws://"+page.host+"/session?mode=dictate", http.Header{"Origin": {srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var notice struct{ Type, Text string }
	if err := c.ReadJSON(&notice); err != nil || notice.Type != "ready" {
		t.Fatalf("setup not acknowledged: %+v %v", notice, err)
	}
	if err := c.ReadJSON(&notice); err != nil || notice.Type != "error" || notice.Text != voiceProblem(0, nil) {
		t.Fatalf("silent gateway not reported: %+v %v", notice, err)
	}
	<-closed // the relay closed the silent gateway
}
