package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const testVoiceModel = "projects/demo/locations/us-central1/publishers/google/models/voice-v1"

func TestVoicePinnedModel(t *testing.T) {
	for _, pair := range [][2]string{{testVoiceModel, ""}, {"voice-v1", testVoiceModel}} {
		got, setup, err := voiceModels(pair[0], pair[1])
		if err != nil || got != "voice-v1" || setup != testVoiceModel {
			t.Fatalf("could not resolve %v", pair)
		}
	}
	for _, pair := range [][2]string{{"", ""}, {"voice-v1", ""}, {"other", testVoiceModel}, {testVoiceModel + "/../ignored", ""}, {strings.Replace(testVoiceModel, "demo", "..", 1), ""}, {strings.Replace(testVoiceModel, "google", "other", 1), ""}} {
		if _, _, err := voiceModels(pair[0], pair[1]); err == nil {
			t.Fatalf("accepted ambiguous model %v", pair)
		}
	}
}

func TestVoicePrivatePage(t *testing.T) {
	p := &voicePage{host: "127.0.0.1:33445", key: "private-key", token: "provider-credential"}
	get := func(path, origin, protocol string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = p.host
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if protocol != "" {
			r.Header.Set("Sec-WebSocket-Protocol", protocol)
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		return w
	}
	for _, path := range []string{"/", "/voice.css", "/app.js", "/worklet.js", "/audio.js"} {
		w := get(path, "", "")
		if w.Code != 200 || w.Body.Len() == 0 || strings.Contains(w.Body.String(), p.token) || strings.Contains(w.Body.String(), p.key) ||
			w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Fatalf("unsafe or missing embedded asset %s", path)
		}
	}
	for _, attempt := range [][2]string{{"", "aiplex." + p.key}, {"http://localhost:33445", "aiplex." + p.key}, {"http://" + p.host, "aiplex.foreign"}} {
		if w := get("/session?mode=live", attempt[0], attempt[1]); w.Code != 403 {
			t.Fatalf("accepted foreign page or key: %d", w.Code)
		}
	}
	if w := get("/session?mode=live&model=other", "http://"+p.host, "aiplex."+p.key); w.Code != 403 {
		t.Fatal("page attempted to change the selected model")
	}
}

func TestVoicePromptRequiresReview(t *testing.T) {
	p := &voicePage{host: "127.0.0.1:44444", key: "private-key", returned: make(chan string, 1)}
	submit := func(s string) int {
		r := httptest.NewRequest(http.MethodPost, "/prompt", strings.NewReader(s))
		r.Host = p.host
		r.Header.Set("Origin", "http://"+p.host)
		r.Header.Set("X-AIPlex-Voice", p.key)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		return w.Code
	}
	if submit("too soon") != 409 {
		t.Fatal("prompt accepted before finish")
	}
	p.reviewable = true
	for _, bad := range []string{"  ", "\x00", "\xff", strings.Repeat("é", 32769)} {
		if submit(bad) != 400 {
			t.Fatal("accepted invalid prompt")
		}
	}
	const prompt = "write a test\nwith Unicode 🎙"
	if submit(prompt) != 204 || <-p.returned != prompt || submit(prompt) != 409 {
		t.Fatal("prompt was changed or delivered twice")
	}
}

func TestVoiceTurnOrdering(t *testing.T) {
	s := voiceSession{deadline: time.NewTimer(time.Minute)}
	defer s.deadline.Stop()
	if s.observe(voiceEvent{Type: "turn"}) == "" || s.observe(voiceEvent{Type: "ready"}) != "" || s.observe(voiceEvent{Type: "ready"}) == "" {
		t.Fatal("setup must occur exactly once before content")
	}
	s.beginAudio()
	s.observe(voiceEvent{Type: "turn"})
	s.beginAudio()
	if !s.turnEnded {
		t.Fatal("continuous capture cleared a completed turn")
	}
	s.streaming = false // mute
	s.beginAudio()
	if s.turnEnded {
		t.Fatal("resumed microphone inherited the prior turn")
	}
	s.finishing = true
	s.observe(voiceEvent{Type: "turn"})
	before := s.drained
	s.observe(voiceEvent{Type: "input", Text: "late"})
	if before == nil || s.drained == nil || s.drained == before {
		t.Fatal("late input did not extend the drain")
	}
	s.observe(voiceEvent{Type: "interrupted"})
	if s.drained != nil {
		t.Fatal("interrupted turn marked complete")
	}
	s.captionBytes = 256 << 10
	if s.observe(voiceEvent{Type: "output", Text: "x"}) == "" {
		t.Fatal("caption memory should be bounded")
	}
}

func TestVoiceDisconnectStopsUpstream(t *testing.T) {
	var dials atomic.Int32
	ended := make(chan int, 1)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dials.Add(1)
		if r.Header.Get("Authorization") != "Bearer cli-token" || r.Header.Get("Origin") != "" || r.Header.Get("Sec-WebSocket-Protocol") != "" {
			t.Error("incorrect upstream credential or browser data")
		}
		u := websocket.Upgrader{}
		c, err := u.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(4 * time.Second))
		_, setup, err := c.ReadMessage()
		if err != nil || !bytes.Equal(setup, voiceSetup(testVoiceModel, "live")) {
			t.Error("missing setup")
			return
		}
		_ = c.WriteJSON(map[string]any{"setupComplete": struct{}{}})
		_, _, err = c.ReadMessage()
		if ce, ok := err.(*websocket.CloseError); ok {
			ended <- ce.Code
		}
	}))
	defer gateway.Close()
	page := &voicePage{key: "private-key", token: "cli-token", model: testVoiceModel, endpoint: "ws" + strings.TrimPrefix(gateway.URL, "http")}
	srv := httptest.NewUnstartedServer(page)
	page.host = srv.Listener.Addr().String()
	srv.Start()
	defer srv.Close()
	d := websocket.Dialer{Subprotocols: []string{"aiplex." + page.key}}
	dial := func() (*websocket.Conn, *http.Response, error) {
		return d.Dial("ws://"+page.host+"/session?mode=live", http.Header{"Origin": {srv.URL}})
	}
	c, _, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(4 * time.Second))
	var notice struct{ Type string }
	if c.ReadJSON(&notice) != nil || notice.Type != "ready" {
		t.Fatal("setup not acknowledged")
	}
	second, resp, err := dial()
	if second != nil {
		second.Close()
	}
	if err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		t.Fatal("competing sessions reached the provider")
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	_ = c.Close()
	select {
	case code := <-ended:
		if code == websocket.CloseNormalClosure || dials.Load() != 1 {
			t.Fatal("disconnect marked successful or replayed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("provider remained open after browser disconnect")
	}
}

func TestVoiceRefusal(t *testing.T) {
	for _, code := range []int{400, 401, 403, 429, 503} {
		if msg := voiceProblem(code, &websocket.CloseError{Code: 1011, Text: "sensitive upstream detail"}); msg == "" || strings.Contains(msg, "sensitive") {
			t.Fatal("returned raw error")
		}
	}
	msg := voiceProblem(0, &websocket.CloseError{Code: 1013, Text: "QUOTA_BUDGET_EXHAUSTED"})
	if !strings.Contains(msg, "aiplex me budgets") {
		t.Fatal("no recovery action")
	}
}

func TestVoiceContinuousDictation(t *testing.T) {
	s := voiceSession{deadline: time.NewTimer(time.Minute)}
	defer s.deadline.Stop()
	s.observe(voiceEvent{Type: "ready"})
	s.beginAudio()
	s.observe(voiceEvent{Type: "turn"})
	s.beginAudio()
	s.observe(voiceEvent{Type: "input", Text: "A second sentence"})
	s.finishing = true
	s.drain()
	if s.drained != nil {
		t.Fatal("a previous turn allowed an unfinished second sentence to be returned")
	}
	s.observe(voiceEvent{Type: "turn"})
	if s.drained == nil {
		t.Fatal("the second turn did not allow review")
	}
}

func TestVoiceSecondTranscriptAfterFinish(t *testing.T) {
	s := voiceSession{ready: true}
	s.beginAudio()
	s.observe(voiceEvent{Type: "turn"})
	s.beginAudio() // Microphone continues while the next transcript is in flight.
	s.finishing, s.streaming = true, false
	s.drain()
	if s.drained == nil {
		t.Fatal("silence alone must not require a second turn")
	}
	s.observe(voiceEvent{Type: "input", Text: "A second"})
	if s.drained != nil || s.turnEnded {
		t.Fatal("previous turn still authorized Finish after new input")
	}
	s.observe(voiceEvent{Type: "input", Text: " sentence"})
	if s.drained != nil {
		t.Fatal("incomplete second turn allowed review")
	}
	s.observe(voiceEvent{Type: "turn"})
	final := s.drained
	s.observe(voiceEvent{Type: "input", Text: "."})
	if final == nil || s.drained == nil || s.drained == final {
		t.Fatal("trailing caption without new capture should extend the final drain")
	}
}

func TestVoiceCancelDuringGatewayUpgrade(t *testing.T) {
	connected := make(chan struct{})
	disconnected := make(chan struct{})
	release := make(chan struct{})
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(connected)
		select {
		case <-r.Context().Done():
			close(disconnected)
		case <-release:
			return
		}
	}))
	defer gateway.Close()
	defer close(release)
	p := &voicePage{key: "private-key", token: "cli-token", model: testVoiceModel, endpoint: "ws" + strings.TrimPrefix(gateway.URL, "http")}
	page := httptest.NewUnstartedServer(p)
	p.host = page.Listener.Addr().String()
	page.Start()
	defer page.Close()
	d := websocket.Dialer{Subprotocols: []string{"aiplex." + p.key}}
	c, _, err := d.Dial("ws://"+p.host+"/session?mode=dictate", http.Header{"Origin": {page.URL}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		t.Fatal("gateway handshake did not start")
	}
	_ = c.Close()
	select {
	case <-disconnected:
	case <-time.After(2 * time.Second):
		t.Fatal("gateway upgrade outlived cancellation and could still admit a session")
	}
}
