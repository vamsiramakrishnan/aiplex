package modelapi

import (
	"bytes"
	"errors"
	"strings"
)

// A final usage snapshot and a closed stream are separate facts. Both SSE
// paths apply the same protocol rules. An advisory relay keeps forwarding
// bytes on invalid evidence, whereas a controlled relay withholds the tail.
type sseProgress struct {
	op       Operation
	messages bool
	// opaque marks a stream whose last event no documentation names: speech, and
	// raw predictions of publishers other than Anthropic.
	opaque bool
	messageProgress
	final, done bool
}

func (g *Gateway) newSSEProgress(op Operation) sseProgress {
	messages := g.anthropicWire(op)
	return sseProgress{op: op, messages: messages, opaque: op.ID == "openai.v1.audio-speech" || rawPrediction(op) && !messages}
}

// rawPrediction reports an operation whose body is the business of the model.
func rawPrediction(op Operation) bool {
	return strings.HasSuffix(op.ID, ".rawPredict") || strings.HasSuffix(op.ID, ".streamRawPredict")
}

// ended reports that the provider has sent the last event of its protocol, if AIPlex
// knows it.
func (s *sseProgress) ended() bool {
	switch {
	case s.opaque:
		return false
	case s.messages:
		return s.phase == messageStopped
	case chatCompletionsOperation(s.op):
		return s.done
	}
	return s.final
}

// closed reports, at the end of the transport, that the provider had ended its
// protocol, whether or not it reported usage. For an opaque stream the end of the
// transport is all there is.
func (s *sseProgress) closed() bool { return s.opaque || s.ended() }

// complete reports a closed stream that had every part of its usage report.
func (s *sseProgress) complete() bool {
	if s.messages {
		return s.messageProgress.complete()
	}
	return s.closed()
}

// Check the frame before interpreting its data. In particular, late data
// must not bind a new resource after the provider closed its stream.
func (s *sseProgress) frame(raw []byte) (payload nativePayload, id string, err error) {
	data, id, event := sseFields(raw)
	payload = nativePayload{data: data}
	done := bytes.Equal(data, []byte("[DONE]"))
	// Non-objects (including Gemini arrays) are left for the provider
	// reducer. Strict validation still runs against the original bytes.
	if event == "error" || (len(data) != 0 && !done && payload.decodeRoot() == nil && payload.hasTopLevelSSEError()) {
		return nativePayload{}, id, &providerError{code: StreamErrorCode(data), event: raw}
	}
	if len(data) == 0 {
		return nativePayload{}, id, nil
	}
	if s.done || s.phase == messageStopped {
		return nativePayload{}, id, errors.New("native data followed stream completion")
	}
	if done {
		if !s.opaque {
			if !chatCompletionsOperation(s.op) && !s.final {
				return nativePayload{}, id, errors.New("missing provider completion before stream end")
			}
			s.final = true
		}
		s.done = true
		return nativePayload{}, id, nil
	}
	return payload, id, nil
}

func (s *sseProgress) observe(value jsonObservation) error {
	if s.messages {
		if err := s.messageProgress.observe(value); err != nil {
			return err
		}
	}
	if s.final && geminiGeneration(s.op) && value.candidateCount > 0 && !value.nativeTerminal {
		return errors.New("native generation continued after final marker")
	}
	s.final = s.final || value.nativeTerminal
	return nil
}

// The same Messages sequence can be carried by SSE or Bedrock InvokeModel.
// A stop reason ends generation, but only message_stop closes the message.
type messagePhase uint8

const (
	messageIdle messagePhase = iota
	messageStarted
	messageFinal
	messageStopped
)

type messageProgress struct {
	phase                  messagePhase
	startUsage, finalUsage bool
}

func (m messageProgress) complete() bool {
	return m.phase == messageStopped && m.startUsage && m.finalUsage
}

func (m *messageProgress) observe(value jsonObservation) error {
	if m.phase == messageStopped {
		return errors.New("native data followed stream completion")
	}
	switch value.eventType {
	case "message_start":
		if m.phase != messageIdle || value.resource.ID == "" {
			return errors.New("invalid native message start")
		}
		m.phase = messageStarted
		m.startUsage = value.usage != nil
	case "message_delta":
		if m.phase != messageStarted {
			return errors.New("invalid native message delta")
		}
		if value.nativeTerminal {
			m.phase = messageFinal
			if value.usage != nil {
				_, m.finalUsage = value.usage.Counters["output_tokens"]
			}
		}
	case "content_block_start", "content_block_delta", "content_block_stop":
		if m.phase != messageStarted {
			return errors.New("unexpected native content block")
		}
	case "message_stop":
		if m.phase != messageFinal {
			return errors.New("native message stopped without a stop reason")
		}
		m.phase = messageStopped
	case "error":
		return errors.New("upstream message error")
	}
	return nil
}
