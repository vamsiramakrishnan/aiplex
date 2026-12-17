package modelapi

import (
	"bytes"
	"reflect"
	"slices"
	"testing"
)

func TestParseLiveServerMessageRefusesNonObjects(t *testing.T) {
	for _, input := range []string{"", " ", "\n", "null", "[]", "1", `"setupComplete"`, "{", `{"a":}`, "true"} {
		if _, err := ParseLiveServerMessage([]byte(input)); err != ErrLiveServerMessage {
			t.Errorf("%q: got %v, want ErrLiveServerMessage", input, err)
		}
	}
	if _, err := ParseLiveServerMessage(nil); err != ErrLiveServerMessage {
		t.Error("nil input accepted")
	}
}

// Top-level members match exactly. A case variant is an unknown member, so
// no reader can treat it as the documented one.
func TestLiveServerMessageMembersMatchExactly(t *testing.T) {
	m, err := ParseLiveServerMessage([]byte(`{"SetupComplete":{},"UsageMetadata":{"totalTokenCount":5}}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.Has(LiveSetupComplete) || m.HasModelActivity() {
		t.Fatal("case variant read as a known member")
	}
	if _, present, _ := m.Usage(); present {
		t.Fatal("case-variant usage read as usage")
	}
	if got := m.Kinds(); !slices.Equal(got, []string{"SetupComplete", "UsageMetadata"}) {
		t.Fatalf("kinds %v", got)
	}
}

func TestLiveServerMessageReaders(t *testing.T) {
	m, err := ParseLiveServerMessage([]byte(`{
		"serverContent":{"turnComplete":true,"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"AIA="}}]}},
		"usageMetadata":{"promptTokenCount":3,"responseTokenCount":2,"totalTokenCount":5}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Kinds(), []string{LiveServerContentMember}) || !m.HasModelActivity() || !m.IsObject(LiveUsageMetadata) {
		t.Fatalf("members %v", m.Kinds())
	}
	content, err := m.Content()
	if err != nil || !content.TurnComplete || len(content.ModelTurn.Parts) != 1 || content.ModelTurn.Parts[0].InlineData.Data != "AIA=" {
		t.Fatalf("content %+v %v", content, err)
	}
	counters, present, err := m.Usage()
	if !present || err != nil || counters["total_tokens"] != 5 || counters["output_tokens"] != 2 {
		t.Fatalf("usage %v %v %v", counters, present, err)
	}

	// Vertex can send transcriptions as top-level members.
	m, _ = ParseLiveServerMessage([]byte(`{"inputTranscription":{"text":"hi"}}`))
	if content, err = m.Content(); err != nil || content.InputTranscription.Text != "hi" || !m.HasModelActivity() {
		t.Fatalf("top-level transcription %+v %v", content, err)
	}
	for _, bad := range []string{
		`{"serverContent":"x"}`,
		`{"serverContent":{"inputTranscription":{"text":false}}}`,
		`{"outputTranscription":[]}`,
	} {
		m, _ = ParseLiveServerMessage([]byte(bad))
		if _, err = m.Content(); err != ErrLiveServerMessage {
			t.Errorf("%s: content accepted", bad)
		}
	}

	m, _ = ParseLiveServerMessage([]byte(`{"sessionResumptionUpdate":{"newHandle":"h","resumable":true}}`))
	if handle, err := m.ResumptionHandle(); handle != "h" || err != nil || m.HasModelActivity() {
		t.Fatalf("handle %q %v", handle, err)
	}
	m, _ = ParseLiveServerMessage([]byte(`{"sessionResumptionUpdate":"h"}`))
	if _, err := m.ResumptionHandle(); err == nil {
		t.Fatal("malformed resumption update accepted")
	}
}

// FuzzLiveServerMessage checks the Live decoder shared by gateway metering
// and aiplex voice: no input panics, only objects parse, usageMetadata never
// counts as the message kind, and a reader of an absent member sees nothing.
func FuzzLiveServerMessage(f *testing.F) {
	for _, seed := range []string{
		``, `{}`, `null`, `[]`, `{"setupComplete":{}}`, `{"goAway":{"timeLeft":"1s"}}`,
		`{"usageMetadata":{"totalTokenCount":1}}`, `{"usageMetadata":1}`,
		`{"serverContent":{"turnComplete":true,"inputTranscription":{"text":"a"}},"usageMetadata":{}}`,
		`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"AIA="}}]}}}`,
		`{"sessionResumptionUpdate":{"newHandle":"h"}}`, `{"inputTranscription":{"text":false}}`,
		`{"SetupComplete":{}}`, ` {"toolCall":{}}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		m, err := ParseLiveServerMessage(data)
		if err != nil {
			return
		}
		if trimmed := bytes.TrimLeft(data, " \t\r\n"); len(trimmed) == 0 || trimmed[0] != '{' {
			t.Fatalf("non-object parsed: %q", data)
		}
		if slices.Contains(m.Kinds(), LiveUsageMetadata) {
			t.Fatal("usageMetadata reported as the message kind")
		}
		content, err := m.Content()
		if !m.Has(LiveServerContentMember) && !m.Has(LiveInputTranscription) && !m.Has(LiveOutputTranscription) &&
			(err != nil || !reflect.DeepEqual(content, LiveServerContent{})) {
			t.Fatalf("content without a content member: %+v %v", content, err)
		}
		if counters, present, _ := m.Usage(); !present && counters != nil {
			t.Fatal("usage without a usageMetadata member")
		}
		if handle, err := m.ResumptionHandle(); !m.Has(LiveSessionResumptionUpdate) && (handle != "" || err != nil) {
			t.Fatal("handle without a sessionResumptionUpdate member")
		}
		for _, kind := range m.Kinds() {
			_ = m.IsObject(kind)
		}
	})
}
