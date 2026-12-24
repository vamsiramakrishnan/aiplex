package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

// Keep only one reader per peer. The caller owns both writers and the
// state machine. No unbounded audio channels or replay on reconnect.
type voiceFrame struct {
	kind int
	data []byte
	err  error
}

// The heartbeat must be started before the reader. Every message read
// extends the peer's rolling read deadline; a peer that sends nothing and
// answers no ping fails the read once the deadline passes.
func readVoiceFrames(ctx context.Context, c *websocket.Conn, beat *modelapi.Heartbeat, limit int64, onDisconnect context.CancelFunc) <-chan voiceFrame {
	out := make(chan voiceFrame)
	c.SetReadLimit(limit)
	go func() {
		for {
			kind, data, err := c.ReadMessage()
			if err != nil && onDisconnect != nil {
				onDisconnect()
				return
			}
			if err == nil {
				beat.Alive()
			}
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
		reason, _, _ := strings.Cut(closeErr.Text, ":")
		switch reason {
		case "QUOTA_BUDGET_EXHAUSTED", "QUOTA_RATE_LIMITED", "session token allowance or admission denied":
			status = 429
		case "DELEGATED_OAUTH_REQUIRED":
			return "This model calls its provider as you. Sign in there with aiplex identity authorize and restart aiplex voice."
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

// DialContext honors cancellation while opening TCP, but the WebSocket
// upgrade can still be waiting for HTTP 101. Close the socket in that gap.
// Setup is the admission boundary, so never send it after observed cancellation.
func (p *voicePage) dialVoice(ctx context.Context) (*websocket.Conn, *http.Response, error) {
	var stop func() bool
	dialer := websocket.Dialer{
		HandshakeTimeout: voiceDialTimeout,
		NetDialContext: func(dialCtx context.Context, network, addr string) (net.Conn, error) {
			c, err := new(net.Dialer).DialContext(dialCtx, network, addr)
			if err == nil {
				stop = context.AfterFunc(ctx, func() { _ = c.Close() })
			}
			return c, err
		},
	}
	c, res, err := dialer.DialContext(ctx, p.endpoint, http.Header{"Authorization": {"Bearer " + p.token}})
	if stop != nil {
		stop()
	}
	return c, res, err
}

func (p *voicePage) relay(parent context.Context, client *websocket.Conn, mode string) (completed bool) {
	ctx, cancel := context.WithTimeout(parent, voiceSessionTimeout)
	defer cancel()
	fail := func(reason string) bool { _ = voiceMessage(client, "error", reason); return false }
	// An upgraded browser request is hijacked. Only a reader observes
	// cancellation while the gateway handshake is pending. A browser that
	// stops answering pings (a sleeping laptop) ends the session as a
	// disconnect does.
	browserBeat := p.browserLiveness.Start(client)
	defer browserBeat.Stop()
	mic := readVoiceFrames(ctx, client, browserBeat, voiceMicFrameBytes, cancel)
	upstream, response, err := p.dialVoice(ctx)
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
	if ctx.Err() != nil {
		return false
	}
	if err := sendVoice(upstream, websocket.TextMessage, voiceSetup(p.model, mode)); err != nil {
		return fail(voiceProblem(0, err))
	}

	// A gateway that stops answering pings fails the provider read, which
	// ends the session before the idle timer would.
	upstreamBeat := p.upstreamLiveness.Start(upstream)
	defer upstreamBeat.Stop()
	provider := readVoiceFrames(ctx, upstream, upstreamBeat, voiceReplyBytes, nil)
	deadline := time.NewTimer(voiceSetupTimeout)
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
	capturedAfterTurn                      bool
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
	s.capturedAfterTurn = s.turnEnded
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
		s.deadline.Reset(voiceIdleTimeout)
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
	// Only the current turn can authorize review. Disarm any previous
	// timer before checking the evidence for this event.
	s.drained = nil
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
		s.deadline.Reset(voiceIdleTimeout)
		return ""
	}
	switch event.Type {
	case "ready":
		return "Gemini Live repeated the session setup."
	case "interrupted", "audio":
		s.turnEnded = false
	case "turn":
		s.turnEnded = true
		s.capturedAfterTurn = false
	case "input", "output":
		// Capture precedes transcription. New input after more audio
		// opens a turn even if Finish has already stopped the microphone.
		// Without more capture, a trailing caption only extends the drain.
		if event.Type == "input" && s.capturedAfterTurn {
			s.turnEnded = false
		}
		s.captionBytes += len(event.Text)
		if s.captionBytes > voiceTranscriptBytes {
			return "Transcript limit reached. Copy your text before starting again."
		}
	}
	s.drain()
	return ""
}
