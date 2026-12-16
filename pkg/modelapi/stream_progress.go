package modelapi

import (
	"bytes"
	"errors"
)

// A final usage snapshot and a closed stream are separate facts. Both SSE
// paths apply the same protocol rules. An advisory relay keeps forwarding
// bytes on invalid evidence, whereas a controlled relay withholds the tail.
type sseProgress struct {
	op       Operation
	messages bool
	messageProgress
	final, done bool
}

func (g *Gateway) newSSEProgress(op Operation) sseProgress {
	return sseProgress{op: op, messages: g.anthropicWire(op)}
}

func (s *sseProgress) complete() bool {
	if s.messages {
		return s.messageProgress.complete()
	}
	if chatCompletionsOperation(s.op) {
		return s.done
	}
	return s.final
}

// Check the frame before interpreting its data. In particular, late data
// must not bind a new resource after the provider closed its stream.
func (s *sseProgress) frame(data []byte, event string) (nativePayload, error) {
	payload := nativePayload{data: data}
	done := bytes.Equal(data, []byte("[DONE]"))
	// Non-objects (including Gemini arrays) are left for the provider
	// reducer. Strict validation still runs against the original bytes.
	if event == "error" || (len(data) != 0 && !done && payload.decodeRoot() == nil && payload.hasTopLevelSSEError()) {
		return nativePayload{}, errors.New("upstream SSE error frame")
	}
	if len(data) == 0 {
		return nativePayload{}, nil
	}
	if s.done || s.phase == messageStopped {
		return nativePayload{}, errors.New("native data followed stream completion")
	}
	if done {
		if s.op.ID == "openai.v1.audio-speech" {
			// Speech has no metered tail. Its optional sentinel is relayed.
			s.done = true
			return nativePayload{}, nil
		}
		if !chatCompletionsOperation(s.op) && !s.final {
			return nativePayload{}, errors.New("missing provider completion before stream end")
		}
		s.done = true
		s.final = true
		return nativePayload{}, nil
	}
	return payload, nil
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
		if m.phase == messageIdle {
			return errors.New("missing native message start")
		}
		m.phase = messageStopped
	case "error":
		return errors.New("upstream message error")
	}
	return nil
}
