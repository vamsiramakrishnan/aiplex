package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"strconv"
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
		"audio": map[string]any{"mimeType": "audio/pcm;rate=" + strconv.Itoa(voiceCaptureRate), "data": pcm},
	}})
	return data
}

type voiceEvent struct {
	Type string
	Text string
	PCM  []byte
}

// Never forward raw provider messages, errors, session handles or tool calls.
var errVoiceReply = errors.New("unexpected Gemini Live response")

// parseVoiceReply reads a provider message through the gateway's own Live
// decoder (modelapi.LiveServerMessage), so the page and metering agree on
// what each message is. The voice relay is stricter than metering: it
// refuses any member it does not present.
func parseVoiceReply(data []byte, mode string) ([]voiceEvent, error) {
	if len(data) > voiceReplyBytes || !utf8.Valid(data) || modelapi.ValidateJSON(data) != nil {
		return nil, errVoiceReply
	}
	message, err := modelapi.ParseLiveServerMessage(data)
	if err != nil {
		return nil, errVoiceReply
	}
	// Vertex allows usage metadata alongside one message. Accounting
	// remains on the gateway. Never infer a completed turn from a snapshot.
	usage := message.Has(modelapi.LiveUsageMetadata)
	if usage && !message.IsObject(modelapi.LiveUsageMetadata) {
		return nil, errVoiceReply
	}
	kinds := message.Kinds()
	if len(kinds) == 0 && usage {
		return nil, nil
	}
	if len(kinds) != 1 || !message.IsObject(kinds[0]) {
		return nil, errVoiceReply
	}
	switch kinds[0] {
	case modelapi.LiveSetupComplete:
		return []voiceEvent{{Type: "ready"}}, nil
	case modelapi.LiveGoAway:
		return []voiceEvent{{Type: "goAway"}}, nil
	case modelapi.LiveVoiceActivity, modelapi.LiveSessionResumptionUpdate:
		return nil, nil
	case modelapi.LiveServerContentMember, modelapi.LiveInputTranscription, modelapi.LiveOutputTranscription:
		content, err := message.Content()
		if err != nil {
			return nil, errVoiceReply
		}
		return voiceContentEvents(&content, mode)
	default:
		return nil, errVoiceReply
	}
}

func voiceContentEvents(c *modelapi.LiveServerContent, mode string) ([]voiceEvent, error) {
	// A blocked or rejected response can include a terminal marker. Do
	// not present that frame or its partial content as a successful turn.
	switch c.TurnCompleteReason {
	case "", "TURN_COMPLETE_REASON_UNSPECIFIED", "NEED_MORE_INPUT":
	default:
		return nil, errVoiceReply
	}
	if len(c.ModelTurn.Parts) > 64 || len(c.InputTranscription.Text) > voiceCaptionBytes || len(c.OutputTranscription.Text) > voiceCaptionBytes {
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
		media, params, err := mime.ParseMediaType(blob.MIMEType)
		if err != nil || media != "audio/pcm" || params["rate"] != strconv.Itoa(voiceReplyRate) || (params["channels"] != "" && params["channels"] != "1") {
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
