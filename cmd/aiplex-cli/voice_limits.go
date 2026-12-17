package main

import (
	"bytes"
	"encoding/json"
	"html/template"
	"sync"
	"time"
)

// Every timeout and size the voice relay and its page share is defined
// here. The page receives them in index.html (voicePageLimits) and has no
// copies of its own, so the browser and the CLI cannot drift apart.
const (
	// Relay (voice_session.go).
	voiceWriteTimeout    = 4 * time.Second
	voiceDialTimeout     = 10 * time.Second // gateway WebSocket handshake
	voiceSetupTimeout    = 12 * time.Second // Gemini Live setupComplete
	voiceIdleTimeout     = 2 * time.Minute  // no microphone audio
	voiceSessionTimeout  = 20 * time.Minute
	voiceFinishTimeout   = 9 * time.Second
	voiceTranscriptGrace = 900 * time.Millisecond
	voiceServerRead      = 10 * time.Second // local page HTTP read timeout

	// voicePageSlack is added to each relay timeout the page waits on, so
	// the relay's specific error reaches the page before the page's own
	// timer gives a generic one.
	voicePageSlack = 3 * time.Second

	// Sizes.
	voiceMicFrameBytes   = 8 << 10   // read limit for one browser audio packet
	voiceReplyBytes      = 2 << 20   // read limit for one provider message
	voiceCaptionBytes    = 64 << 10  // one transcription in one message
	voiceTranscriptBytes = 256 << 10 // all captions in one session
	voicePromptBytes     = 64 << 10  // a prompt returned with --print

	// Audio. Capture is mono PCM16 at voiceCaptureRate. Replies are mono
	// PCM16 at voiceReplyRate (Gemini Live's output format).
	voiceCaptureRate       = 16000
	voiceReplyRate         = 24000
	voiceCaptureFrameBytes = 1024 // 32 ms of capture per packet
	voiceCaptureBacklog    = 32   // unacknowledged packets in the page, about 1 s
	voiceSendBacklogBytes  = 2 * voiceCaptureRate
	voicePlaybackSeconds   = 20  // reply audio queued ahead of the speaker
	voicePlaybackBuffers   = 512 // reply buffers queued ahead of the speaker
)

// voiceLimits is what the page receives. Durations are milliseconds.
type voiceLimits struct {
	ConnectMS         int64 `json:"connectMs"`
	FinishMS          int64 `json:"finishMs"`
	ReturnMS          int64 `json:"returnMs"`
	PromptBytes       int   `json:"promptBytes"`
	SendBacklogBytes  int   `json:"sendBacklogBytes"`
	CaptureRate       int   `json:"captureRate"`
	CaptureFrameBytes int   `json:"captureFrameBytes"`
	CaptureBacklog    int   `json:"captureBacklog"`
	ReplyRate         int   `json:"replyRate"`
	PlaybackSeconds   int   `json:"playbackSeconds"`
	PlaybackBuffers   int   `json:"playbackBuffers"`
}

func voicePageLimits() voiceLimits {
	return voiceLimits{
		ConnectMS:         (voiceDialTimeout + voiceSetupTimeout + voicePageSlack).Milliseconds(),
		FinishMS:          (voiceFinishTimeout + voicePageSlack).Milliseconds(),
		ReturnMS:          (voiceServerRead + voicePageSlack).Milliseconds(),
		PromptBytes:       voicePromptBytes,
		SendBacklogBytes:  voiceSendBacklogBytes,
		CaptureRate:       voiceCaptureRate,
		CaptureFrameBytes: voiceCaptureFrameBytes,
		CaptureBacklog:    voiceCaptureBacklog,
		ReplyRate:         voiceReplyRate,
		PlaybackSeconds:   voicePlaybackSeconds,
		PlaybackBuffers:   voicePlaybackBuffers,
	}
}

// voiceIndex renders index.html once with the limits in a meta element.
// The page's CSP forbids inline script, so the values travel as data.
var voiceIndex = sync.OnceValues(func() ([]byte, error) {
	page, err := template.ParseFS(voiceAssets, "voice/index.html")
	if err != nil {
		return nil, err
	}
	limits, err := json.Marshal(voicePageLimits())
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := page.Execute(&out, string(limits)); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
})
