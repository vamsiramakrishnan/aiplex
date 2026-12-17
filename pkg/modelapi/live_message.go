package modelapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"sort"
)

// Gemini Live (BidiGenerateContent) server message members.
const (
	LiveSetupComplete           = "setupComplete"
	LiveServerContentMember     = "serverContent"
	LiveToolCall                = "toolCall"
	LiveToolCallCancellation    = "toolCallCancellation"
	LiveGoAway                  = "goAway"
	LiveSessionResumptionUpdate = "sessionResumptionUpdate"
	LiveVoiceActivity           = "voiceActivity"
	LiveUsageMetadata           = "usageMetadata"
	LiveInputTranscription      = "inputTranscription"
	LiveOutputTranscription     = "outputTranscription"
)

// ErrLiveServerMessage is returned for a Live server message, or a member
// of one, that does not have the documented shape.
var ErrLiveServerMessage = errors.New("invalid Gemini Live server message")

// LiveServerMessage is one Gemini Live server message split into its
// top-level members. It is the single decoder of these messages: the
// gateway's metering (liveAdapter) and the aiplex voice relay both read
// provider messages through it, so a schema change cannot make one of them
// see a turn, a transcript or a usage snapshot that the other does not.
//
// Top-level members are matched by their exact name. encoding/json matches
// struct fields case-insensitively, which would let a variant spelling be
// read as a known member by one reader and ignored by another. Members are
// decoded only when asked for, so a reader that ignores a member never
// fails on it.
type LiveServerMessage struct {
	members map[string]json.RawMessage
}

// ParseLiveServerMessage splits a Live server message into its members.
// Anything other than a JSON object, including empty input and null, is
// refused. It does not refuse duplicate or case-variant keys; a reader that
// must, validates the bytes first (ValidateJSON).
func ParseLiveServerMessage(data []byte) (LiveServerMessage, error) {
	var members map[string]json.RawMessage
	if !jsonObject(data) || json.Unmarshal(data, &members) != nil || members == nil {
		return LiveServerMessage{}, ErrLiveServerMessage
	}
	return LiveServerMessage{members: members}, nil
}

// jsonObject reports whether raw starts a JSON object. It never indexes
// empty input.
func jsonObject(raw []byte) bool {
	raw = bytes.TrimLeft(raw, " \t\r\n")
	return len(raw) > 0 && raw[0] == '{'
}

// Has reports whether the message has the member, even as null.
func (m LiveServerMessage) Has(member string) bool {
	_, ok := m.members[member]
	return ok
}

// IsObject reports whether the member is present and a JSON object.
func (m LiveServerMessage) IsObject(member string) bool {
	return jsonObject(m.members[member])
}

// Kinds returns the names of the members that carry the message, sorted:
// every member except usageMetadata, which Vertex may attach to any
// message. Unknown members are included.
func (m LiveServerMessage) Kinds() []string {
	kinds := make([]string, 0, len(m.members))
	for name := range m.members {
		if name != LiveUsageMetadata {
			kinds = append(kinds, name)
		}
	}
	sort.Strings(kinds)
	return kinds
}

// HasModelActivity reports whether the message carries model output, a
// turn signal, a tool call or a transcript: activity that a usage snapshot
// sent earlier in the session does not cover.
func (m LiveServerMessage) HasModelActivity() bool {
	for _, member := range []string{LiveServerContentMember, LiveToolCall, LiveOutputTranscription, LiveInputTranscription} {
		if m.Has(member) {
			return true
		}
	}
	return false
}

// ResumptionHandle returns the new session resumption handle, or "" when
// the message has none. A sessionResumptionUpdate that cannot be decoded is
// an error.
func (m LiveServerMessage) ResumptionHandle() (string, error) {
	raw, ok := m.members[LiveSessionResumptionUpdate]
	if !ok {
		return "", nil
	}
	var update struct {
		NewHandle string `json:"newHandle"`
	}
	if json.Unmarshal(raw, &update) != nil {
		return "", ErrLiveServerMessage
	}
	return update.NewHandle, nil
}

// Usage returns the usage snapshot's counters, and whether the message has
// a usageMetadata member. A snapshot that cannot be read is an error; a
// null member has no counters.
func (m LiveServerMessage) Usage() (map[string]int64, bool, error) {
	raw, ok := m.members[LiveUsageMetadata]
	if !ok {
		return nil, false, nil
	}
	counters, err := liveUsageCounters(raw)
	return counters, true, err
}

// LiveTranscription is an input or output audio transcription.
type LiveTranscription struct {
	Text string `json:"text"`
}

// LiveBlob is inline media in a model turn part.
type LiveBlob struct {
	MIMEType string `json:"mimeType"`
	Data     string `json:"data"`
}

// LivePart is one part of a model turn. Only the fields a reader of the
// relay needs are decoded.
type LivePart struct {
	Thought      bool            `json:"thought"`
	FunctionCall json.RawMessage `json:"functionCall"`
	InlineData   *LiveBlob       `json:"inlineData"`
}

// LiveServerContent is a serverContent member. Vertex can also deliver an
// inputTranscription or outputTranscription as a top-level member; Content
// folds those into the same shape.
type LiveServerContent struct {
	Interrupted         bool              `json:"interrupted"`
	TurnComplete        bool              `json:"turnComplete"`
	TurnCompleteReason  string            `json:"turnCompleteReason"`
	InteractionStatus   string            `json:"interactionStatus"`
	InputTranscription  LiveTranscription `json:"inputTranscription"`
	OutputTranscription LiveTranscription `json:"outputTranscription"`
	ModelTurn           struct {
		Parts []LivePart `json:"parts"`
	} `json:"modelTurn"`
}

// Content decodes the serverContent, inputTranscription and
// outputTranscription members into one LiveServerContent. Each member that
// is present must be a JSON object of the documented shape.
func (m LiveServerMessage) Content() (LiveServerContent, error) {
	var content LiveServerContent
	for _, member := range []struct {
		name   string
		target any
	}{
		{LiveServerContentMember, &content},
		{LiveInputTranscription, &content.InputTranscription},
		{LiveOutputTranscription, &content.OutputTranscription},
	} {
		raw, ok := m.members[member.name]
		if !ok {
			continue
		}
		if !jsonObject(raw) || json.Unmarshal(raw, member.target) != nil {
			return LiveServerContent{}, ErrLiveServerMessage
		}
	}
	return content, nil
}
