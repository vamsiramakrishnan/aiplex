package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

const (
	voiceWriteTimeout    = 4 * time.Second
	voiceFinishTimeout   = 9 * time.Second
	voiceTranscriptGrace = 900 * time.Millisecond
)

// Keep only one reader per peer. The caller owns both writers and the
// state machine. No unbounded audio channels or replay on reconnect.
type voiceFrame struct {
	kind int
	data []byte
	err  error
}

func readVoiceFrames(ctx context.Context, c *websocket.Conn, limit int64) <-chan voiceFrame {
	out := make(chan voiceFrame)
	c.SetReadLimit(limit)
	go func() {
		for {
			kind, data, err := c.ReadMessage()
			select {
			case <-ctx.Done():
				return
			case out <- voiceFrame{kind, data, err}:
			}
			if err != nil {
				return
			}
		}
	}()
	return out
}

func sendVoice(c *websocket.Conn, kind int, data []byte) error {
	_ = c.SetWriteDeadline(time.Now().Add(voiceWriteTimeout))
	return c.WriteMessage(kind, data)
}

func voiceMessage(c *websocket.Conn, kind, text string) error {
	_ = c.SetWriteDeadline(time.Now().Add(voiceWriteTimeout))
	return c.WriteJSON(struct {
		Type string `json:"type"`
		Text string `json:"text,omitempty"`
	}{kind, text})
}

// The provider may include sensitive or untrusted content in close reasons.
// Use only stable gateway classifications for the browser.
func voiceProblem(status int, err error) string {
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		switch closeErr.Text {
		case "QUOTA_BUDGET_EXHAUSTED", "QUOTA_RATE_LIMITED", "session token allowance or admission denied":
			status = 429
		case "setup denied":
			status = 400
		default:
			if closeErr.Code == websocket.ClosePolicyViolation {
				status = 403
			}
		}
	}
	switch status {
	case 400, 404:
		return "Check the access point, Live model and full Vertex setup model."
	case 401:
		return "Sign in with aiplex login and restart aiplex voice."
	case 403:
		return "Voice was denied. Check your access to this model and access point."
	case 429:
		return "Voice limit reached. Check aiplex me budgets before starting another session."
	default:
		return "The live connection ended unexpectedly. Review any partial text before starting again."
	}
}

func (p *voicePage) relay(parent context.Context, client *websocket.Conn, mode string) (completed bool) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Minute)
	defer cancel()
	fail := func(reason string) bool { _ = voiceMessage(client, "error", reason); return false }
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	upstream, response, err := dialer.DialContext(ctx, p.endpoint, http.Header{"Authorization": {"Bearer " + p.token}})
	if err != nil {
		var status int
		if response != nil {
			status = response.StatusCode
			_ = response.Body.Close()
		}
		return fail(voiceProblem(status, err))
	}
	defer func() { _ = upstream.Close() }()
	defer func() {
		// An aborted UI or protocol error cannot certify a clean end.
		code := websocket.CloseInternalServerErr
		if completed {
			code = websocket.CloseNormalClosure
		}
		_ = upstream.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, ""), time.Now().Add(time.Second))
	}()
	if err := sendVoice(upstream, websocket.TextMessage, voiceSetup(p.model, mode)); err != nil {
		return fail(voiceProblem(0, err))
	}

	mic := readVoiceFrames(ctx, client, 8192)
	provider := readVoiceFrames(ctx, upstream, 2<<20)
	deadline := time.NewTimer(12 * time.Second)
	defer deadline.Stop()
	state := voiceSession{deadline: deadline}
	for {
		select {
		case <-ctx.Done():
			return fail("Voice session ended. Start a new session to continue.")
		case <-deadline.C:
			return fail(state.timeoutMessage())
		case <-state.drained:
			// The prompt is ready for review. Only the gateway decides whether
			// it has enough evidence to settle usage.
			return true
		case f := <-mic:
			if f.err != nil {
				return false
			}
			if msg := state.microphone(f, upstream); msg != "" {
				return fail(msg)
			}
		case f := <-provider:
			if f.err != nil {
				return fail(voiceProblem(0, f.err))
			}
			events, err := parseVoiceReply(f.data, mode)
			if err != nil {
				return fail("Unexpected Gemini Live response. Check the model and audio format.")
			}
			for _, event := range events {
				if msg := state.observe(event); msg != "" {
					return fail(msg)
				}
				if event.Type == "audio" {
					err = sendVoice(client, websocket.BinaryMessage, event.PCM)
				} else {
					err = voiceMessage(client, event.Type, event.Text)
				}
				if err != nil {
					return false
				}
			}
		}
	}
}

type voiceSession struct {
	deadline                               *time.Timer
	drained                                <-chan time.Time
	ready, streaming, finishing, turnEnded bool
	captionBytes                           int
}

func (s *voiceSession) timeoutMessage() string {
	switch {
	case s.finishing:
		return "No final turn received. Your transcript may be incomplete."
	case s.ready:
		return "Microphone idle for two minutes. Start a new session to continue."
	default:
		return "Timed out waiting for Gemini Live setup."
	}
}

// A new stream after mute cannot finish on the previous stream's turn.
// Continuous silence packets within one stream do not start a new turn.
func (s *voiceSession) beginAudio() {
	if !s.streaming {
		s.turnEnded = false
		s.streaming = true
	}
}

func (s *voiceSession) microphone(f voiceFrame, upstream *websocket.Conn) string {
	if !s.ready || s.finishing {
		return "Unexpected audio outside the recording window."
	}
	if f.kind == websocket.BinaryMessage && len(f.data) > 0 && len(f.data)%2 == 0 {
		s.beginAudio()
		if err := sendVoice(upstream, websocket.TextMessage, voicePCM(f.data)); err != nil {
			return voiceProblem(0, err)
		}
		s.deadline.Reset(2 * time.Minute)
		return ""
	}
	if f.kind != websocket.TextMessage || (string(f.data) != "pause" && string(f.data) != "finish") {
		return "Invalid microphone message."
	}
	if s.streaming {
		if err := sendVoice(upstream, websocket.TextMessage, []byte(voiceStreamEnd)); err != nil {
			return voiceProblem(0, err)
		}
		s.streaming = false
	}
	if string(f.data) == "finish" {
		s.finishing = true
		s.deadline.Reset(voiceFinishTimeout)
		s.drain()
	}
	return ""
}

// A completed turn can precede Finish or arrive after audioStreamEnd.
// Transcription is asynchronous. Allow late captions, bounded by the
// original finish deadline, even when there is no further model turn.
func (s *voiceSession) drain() {
	if s.finishing && s.turnEnded {
		s.drained = time.After(voiceTranscriptGrace)
	}
}

func (s *voiceSession) observe(event voiceEvent) string {
	if event.Type == "goAway" {
		return "Gemini Live ended this session. Review your text and start a new session."
	}
	if !s.ready {
		if event.Type != "ready" {
			return "Gemini Live sent data before setup."
		}
		s.ready = true
		s.deadline.Reset(2 * time.Minute)
		return ""
	}
	switch event.Type {
	case "ready":
		return "Gemini Live repeated the session setup."
	case "interrupted", "audio":
		s.turnEnded = false
		s.drained = nil
	case "turn":
		s.turnEnded = true
	case "input", "output":
		s.captionBytes += len(event.Text)
		if s.captionBytes > 256<<10 {
			return "Transcript limit reached. Copy your text before starting again."
		}
	}
	s.drain()
	return ""
}
