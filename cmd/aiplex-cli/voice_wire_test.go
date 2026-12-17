package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestVoiceSetupAndAudio(t *testing.T) {
	assertJSON := func(got []byte, want string) {
		t.Helper()
		var actual, expected any
		if json.Unmarshal(got, &actual) != nil || json.Unmarshal([]byte(want), &expected) != nil || !reflect.DeepEqual(actual, expected) {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	const resource = "projects/p/locations/us-central1/publishers/google/models/selected"
	assertJSON(voiceSetup(resource, "live"), `{"setup":{
		"model":"projects/p/locations/us-central1/publishers/google/models/selected",
		"generationConfig":{"responseModalities":["AUDIO"]},
		"inputAudioTranscription":{}, "outputAudioTranscription":{}
	}}`)
	assertJSON(voiceSetup(resource, "dictate"), `{"setup":{
		"model":"projects/p/locations/us-central1/publishers/google/models/selected",
		"generationConfig":{"responseModalities":["AUDIO"],"maxOutputTokens":1},
		"inputAudioTranscription":{}
	}}`)
	assertJSON(voicePCM([]byte{0, 128, 255, 127}), `{"realtimeInput":{"audio":{"mimeType":"audio/pcm;rate=16000","data":"AID/fw=="}}}`)
	assertJSON([]byte(voiceStreamEnd), `{"realtimeInput":{"audioStreamEnd":true}}`)
}

func TestVoiceReplyEvents(t *testing.T) {
	const lastFrame = `{"serverContent":{
		"inputTranscription":{"text":" Test"},
		"outputTranscription":{"text":" Response."},
		"modelTurn":{"parts":[
			{"text":"never use model text as a transcript"},
			{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"AIA="}},
			{"thought":true,"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"AQI="}},
			{"inlineData":{"mimeType":"audio/pcm; rate=24000; channels=1","data":"/38="}}
		]},
		"turnComplete":true
	},"usageMetadata":{"totalTokenCount":10}}`
	for _, tc := range []struct {
		name, mode, wire string
		want             []voiceEvent
	}{
		{"setup", "live", `{"setupComplete":{"sessionId":"private"}}`, []voiceEvent{{Type: "ready"}}},
		{"shutdown", "live", `{"goAway":{"timeLeft":"10s"}}`, []voiceEvent{{Type: "goAway"}}},
		{"accounting stays on gateway", "live", `{"usageMetadata":{"totalTokenCount":10}}`, nil},
		{"no handle", "live", `{"sessionResumptionUpdate":{"newHandle":"private"}}`, nil},
		{"interim is not final", "dictate", `{"serverContent":{"interimInputTranscription":{"text":"draft"}}}`, nil},
		{"generation only", "live", `{"serverContent":{"generationComplete":true}}`, nil},
		{"turn still running", "live", `{"serverContent":{"turnComplete":true,"interactionStatus":"IN_PROGRESS"}}`, nil},
		{"standalone input", "live", `{"inputTranscription":{"text":"👋"}}`, []voiceEvent{{Type: "input", Text: "👋"}}},
		{"standalone output", "live", `{"outputTranscription":{"text":"Hi"}}`, []voiceEvent{{Type: "output", Text: "Hi"}}},
		{"audio before turn", "live", lastFrame, []voiceEvent{
			{Type: "input", Text: " Test"}, {Type: "output", Text: " Response."},
			{Type: "audio", PCM: []byte{0, 128}}, {Type: "audio", PCM: []byte{255, 127}}, {Type: "turn"},
		}},
		{"dictate drops reply", "dictate", lastFrame, []voiceEvent{{Type: "input", Text: " Test"}, {Type: "turn"}}},
		{"barge in", "live", strings.Replace(lastFrame, `"turnComplete":true`, `"interrupted":true`, 1),
			[]voiceEvent{{Type: "interrupted"}, {Type: "input", Text: " Test"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseVoiceReply([]byte(tc.wire), tc.mode)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestVoiceReplyRefusesInvalidFrames(t *testing.T) {
	// If any part is invalid, deliver neither a partial reply nor its turn marker.
	const prefix = `{"serverContent":{"turnComplete":true,"inputTranscription":{"text":"partial"},"modelTurn":{"parts":[`
	const suffix = `]}}}`
	for _, frame := range []string{
		``, ` `, `{`, `{}`, `null`, `[]`, `"setupComplete"`,
		`{"usageMetadata":1}`, `{"usageMetadata":[]}`, `{"usageMetadata":{},"setupComplete":[]}`,
		`{"SetupComplete":{}}`, `{"setupComplete":{},"SetupComplete":{}}`, `{"setupComplete":null}`, `{"setupComplete":"private"}`,
		`{"setupComplete":{},"serverContent":{}}`,
		`{"setupComplete":{},"setupComplete":{}}`,
		`{"error":{"message":"private"}}`,
		`{"serverContent":{"turnComplete":true,"turnCompleteReason":"RESPONSE_REJECTED","outputTranscription":{"text":"private"}}}`,
		`{"serverContent":{"turnComplete":true,"turnCompleteReason":"GENERATED_AUDIO_SAFETY"}}`,
		`{"toolCall":{"functionCalls":[{"name":"private"}]}}`,
		`{"serverContent":{"inputTranscription":{"text":false}}}`,
		`{"serverContent":{"inputTranscription":{"text":"` + "\xff" + `"}}}`,
		`{"serverContent":{"inputTranscription":{"text":"` + strings.Repeat("a", (64<<10)+1) + `"}}}`,
		prefix + strings.Repeat(`{},`, 64) + `{}` + suffix,
		prefix + `{"functionCall":{"name":"private"}}` + suffix,
		prefix + `{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"%%"}}` + suffix,
		prefix + `{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"AQ=="}}` + suffix,
		prefix + `{"inlineData":{"mimeType":"audio/pcm;rate=16000","data":"AQI="}}` + suffix,
		prefix + `{"inlineData":{"mimeType":"audio/pcm;rate=24000;channels=2","data":"AQI="}}` + suffix,
		prefix + `{"inlineData":{"mimeType":"image/png","data":"AQI="}}` + suffix,
	} {
		got, err := parseVoiceReply([]byte(frame), "live")
		if err != errVoiceReply || len(got) != 0 {
			t.Errorf("expected refusal with no content for %.80s, got %+v, %v", frame, got, err)
		}
	}
}

// The relay must refuse, not panic on, a message too short to index.
func TestVoiceReplyEmptyInput(t *testing.T) {
	for _, data := range [][]byte{nil, {}, []byte(" ")} {
		if got, err := parseVoiceReply(data, "live"); err != errVoiceReply || got != nil {
			t.Fatalf("%q: %+v %v", data, got, err)
		}
	}
}
