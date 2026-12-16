package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

// Gemini Live uses automatic activity detection. End each microphone stream
// on mute or finish. A later audio frame reopens it on the same session.
const voiceStreamEnd = `{"realtimeInput":{"audioStreamEnd":true}}`

func voiceSetup(model, mode string) []byte {
	generation := map[string]any{"responseModalities": []string{"AUDIO"}}
	setup := map[string]any{
		"model":                   model,
		"generationConfig":        generation,
		"inputAudioTranscription": struct{}{},
	}
	if mode == "live" {
		setup["outputAudioTranscription"] = struct{}{}
	} else {
		// Dictation uses the input transcript. Minimise unwanted generation
		// on an audio model. This request is not a billing guarantee.
		generation["maxOutputTokens"] = 1
	}
	data, _ := json.Marshal(map[string]any{"setup": setup})
	return data
}

func voicePCM(pcm []byte) []byte {
	// The only data supplied by the page is a PCM16LE sample buffer.
	// encoding/json handles the Blob's base64 encoding.
	data, _ := json.Marshal(map[string]any{"realtimeInput": map[string]any{
		"audio": map[string]any{"mimeType": "audio/pcm;rate=16000", "data": pcm},
	}})
	return data
}

type voiceEvent struct {
	Type string
	Text string
	PCM  []byte
}

type voiceTranscription struct {
	Text string `json:"text"`
}

type voiceServerContent struct {
	Interrupted         bool               `json:"interrupted"`
	TurnComplete        bool               `json:"turnComplete"`
	TurnCompleteReason  string             `json:"turnCompleteReason"`
	InteractionStatus   string             `json:"interactionStatus"`
	InputTranscription  voiceTranscription `json:"inputTranscription"`
	OutputTranscription voiceTranscription `json:"outputTranscription"`
	ModelTurn           struct {
		Parts []struct {
			Thought      bool            `json:"thought"`
			FunctionCall json.RawMessage `json:"functionCall"`
			InlineData   *struct {
				MIME string `json:"mimeType"`
				Data string `json:"data"`
			} `json:"inlineData"`
		} `json:"parts"`
	} `json:"modelTurn"`
}

// Never forward raw provider messages, errors, session handles or tool calls.
var errVoiceReply = errors.New("unexpected Gemini Live response")

func parseVoiceReply(data []byte, mode string) ([]voiceEvent, error) {
	if len(data) > 2<<20 || !utf8.Valid(data) || modelapi.ValidateJSON(data) != nil {
		return nil, errVoiceReply
	}
	var frame map[string]json.RawMessage
	if json.Unmarshal(data, &frame) != nil || len(frame) == 0 {
		return nil, errVoiceReply
	}
	// Vertex allows usage metadata alongside one message. Accounting
	// remains on the gateway. Never infer a completed turn from a snapshot.
	if usage, ok := frame["usageMetadata"]; ok {
		if usage[0] != '{' {
			return nil, errVoiceReply
		}
		delete(frame, "usageMetadata")
		if len(frame) == 0 {
			return nil, nil
		}
	}
	if len(frame) != 1 {
		return nil, errVoiceReply
	}
	var content voiceServerContent
	for kind, raw := range frame {
		if raw[0] != '{' {
			return nil, errVoiceReply
		}
		var target any
		switch kind {
		case "setupComplete":
			return []voiceEvent{{Type: "ready"}}, nil
		case "goAway":
			return []voiceEvent{{Type: "goAway"}}, nil
		case "voiceActivity", "sessionResumptionUpdate":
			return nil, nil
		case "serverContent":
			target = &content
		case "inputTranscription":
			target = &content.InputTranscription
		case "outputTranscription":
			target = &content.OutputTranscription
		default:
			return nil, errVoiceReply
		}
		if json.Unmarshal(raw, target) != nil {
			return nil, errVoiceReply
		}
	}
	return content.events(mode)
}

func (c *voiceServerContent) events(mode string) ([]voiceEvent, error) {
	// A blocked or rejected response can include a terminal marker. Do
	// not present that frame or its partial content as a successful turn.
	switch c.TurnCompleteReason {
	case "", "TURN_COMPLETE_REASON_UNSPECIFIED", "NEED_MORE_INPUT":
	default:
		return nil, errVoiceReply
	}
	if len(c.ModelTurn.Parts) > 64 || len(c.InputTranscription.Text) > 64<<10 || len(c.OutputTranscription.Text) > 64<<10 {
		return nil, errVoiceReply
	}
	var events []voiceEvent
	// Interruptions invalidate queued playback, not the user's speech.
	if c.Interrupted {
		events = append(events, voiceEvent{Type: "interrupted"})
	}
	if text := c.InputTranscription.Text; text != "" {
		events = append(events, voiceEvent{Type: "input", Text: text})
	}
	play := mode == "live" && !c.Interrupted
	if text := c.OutputTranscription.Text; play && text != "" {
		events = append(events, voiceEvent{Type: "output", Text: text})
	}
	for _, part := range c.ModelTurn.Parts {
		if part.FunctionCall != nil {
			return nil, errVoiceReply
		}
		// Only transcription fields supply captions. Other parts may
		// contain private reasoning or duplicate the spoken answer.
		blob := part.InlineData
		if !play || part.Thought || blob == nil {
			continue
		}
		media, params, err := mime.ParseMediaType(blob.MIME)
		if err != nil || media != "audio/pcm" || params["rate"] != "24000" || (params["channels"] != "" && params["channels"] != "1") {
			return nil, errVoiceReply
		}
		pcm, err := base64.StdEncoding.Strict().DecodeString(blob.Data)
		if err != nil || len(pcm) == 0 || len(pcm)%2 != 0 {
			return nil, errVoiceReply
		}
		events = append(events, voiceEvent{Type: "audio", PCM: pcm})
	}
	// The last audio and turn marker can share a frame. A transcript can
	// arrive independently, even after the turn marker.
	if c.TurnComplete && c.InteractionStatus != "IN_PROGRESS" {
		events = append(events, voiceEvent{Type: "turn"})
	}
	return events, nil
}
