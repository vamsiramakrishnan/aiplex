package modelapi

import (
	"errors"
	"fmt"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

func geminiGeneration(op Operation) bool {
	return strings.HasSuffix(op.ID, ".generateContent") || strings.HasSuffix(op.ID, ".streamGenerateContent") ||
		op.ID == CloudCodePACompleteCodeOperation || op.ID == CloudCodePAGenerateCodeOperation
}

// Gemini's documented total is prompt + candidates + thoughts; cached input is
// a subset of prompt. Normalize once for a complete final observation, never by
// summing overlapping totals or individually rounded stream chunks.
func normalizeGeminiFinal(value *UsageObservation) error {
	input, inputOK := value.Counters["input_tokens"]
	output, outputOK := value.Counters["output_tokens"]
	total, totalOK := value.Counters["total_tokens"]
	thoughts := value.Counters["thought_tokens"]
	if inputOK && totalOK && !outputOK && input >= 0 && thoughts >= 0 && total >= input && thoughts == total-input {
		output, outputOK = 0, true
		value.Counters["output_tokens"] = 0
	}
	if !inputOK || !outputOK || !totalOK || input < 0 || output < 0 || total < input || total-input < output {
		return fmt.Errorf("complete consistent Gemini usage is required")
	}
	thought := total - input - output
	if explicit, exists := value.Counters["thought_tokens"]; exists && explicit != thought {
		return fmt.Errorf("Gemini thought usage conflicts with total")
	}
	// An omitted cachedContentTokenCount is 0. Google's REST pages state no
	// default, but both service definitions declare it as a plain proto3
	// scalar without field presence: `int32 cached_content_token_count = 5`
	// (google/cloud/aiplatform/v1/prediction_service.proto, UsageMetadata) and
	// `int32 cached_content_token_count = 4`
	// (google/ai/generativelanguage/v1beta/generative_service.proto), and the
	// proto3 JSON mapping omits fields holding their default value
	// (https://protobuf.dev/programming-guides/json/). Absence therefore
	// encodes 0, never "not reported".
	cached := value.Counters["cached_tokens"]
	if cached < 0 || cached > input || value.Counters["tool_use_tokens"] != 0 || value.Counters["server_tool_calls"] != 0 {
		return fmt.Errorf("unsupported Gemini usage composition")
	}
	value.Counters["thought_tokens"] = thought
	value.Counters["cached_tokens"] = cached
	value.Counters["uncached_input_tokens"] = input - cached
	value.Cumulative = true
	return nil
}

func observeVersionMetadata(run *executionRun, value jsonObservation) error {
	metadata := UsageObservation{Source: "upstream", ModelVersion: value.modelVersion, Counters: map[string]int64{}, Cumulative: true}
	run.modelIdentity(&metadata)
	if metadata.ModelVersion == "" {
		return nil
	}
	if value.usage != nil && value.usage.Cumulative && len(value.usage.Counters) > 0 {
		metadata.Counters = value.usage.Counters
	}
	return run.observe(metadata)
}

func (g *Gateway) inspectControlled(owner Owner, op Operation, payload nativePayload, run *executionRun, metadataFirst bool) (jsonObservation, error) {
	if err := validateJSON(payload.data); err != nil {
		return jsonObservation{}, err
	}
	ctx, cancel := executionContext(run.ctx)
	defer cancel()
	value, err := g.inspectPayload(ctx, owner, op, payload, false, true)
	if metadataFirst {
		value.deferredVersion = err == nil && value.nativeTerminal && value.usage != nil
		if value.deferredVersion {
			value.deferredVersion = normalizeForRun(op, value.usage, run) == nil
		}
		if !value.deferredVersion {
			if observeErr := observeVersionMetadata(run, value); observeErr != nil {
				return value, observeErr
			}
		}
	}
	if err != nil {
		return value, err
	}
	if geminiGeneration(op) && (value.candidateCount > 1 || value.foreignCandidate) {
		return value, fmt.Errorf("controlled Gemini generation requires one candidate")
	}
	if err = run.resource(value.resource); err != nil {
		return value, err
	}
	return value, nil
}

func (g *Gateway) observeControlledJSON(owner Owner, op Operation, data []byte, run *executionRun) (bool, error) {
	value, err := g.inspectControlled(owner, op, nativePayload{data: data}, run, false)
	if err != nil {
		if observeErr := observeVersionMetadata(run, value); observeErr != nil {
			return false, observeErr
		}
		return false, err
	}
	if value.advisory && !requestCountRun(run) {
		// Advisory family usage never settles a token-metered lease: the
		// lease stays unsettled, as for any body it cannot read.
		value.usage = nil
	}
	if value.usage == nil || !value.nativeTerminal {
		if observeErr := observeVersionMetadata(run, value); observeErr != nil {
			return false, observeErr
		}
	}
	if value.usage == nil {
		return false, nil
	}
	value.usage.Terminal = value.nativeTerminal
	run.modelIdentity(value.usage)
	if value.nativeTerminal {
		if err = normalizeForRun(op, value.usage, run); err != nil {
			if observeErr := observeVersionMetadata(run, value); observeErr != nil {
				return false, observeErr
			}
			return false, err
		}
	}
	if err = run.observe(*value.usage); err != nil {
		return false, err
	}
	g.emitLegacy(run.ctx, owner, value.usage)
	return value.usage.Terminal, nil
}

type controlledSSEStream struct {
	*exchange
	progress           sseProgress
	anthropic          bool
	validateCumulative bool
	latest             *UsageObservation
	modelVersion       string
	anthropicLatest    *UsageObservation
	cumulative         execution.CumulativeUsage
	deferredVersion    string
}

// fail gives the lease the model version of a withheld final event first: it can
// speak against the model, whatever else went wrong.
func (s *controlledSSEStream) fail(protocol execution.ProtocolState, err error) *fault {
	if refused := s.observeDeferredVersion(); refused != nil {
		err = errors.Join(err, refused)
	}
	return s.exchange.fail(protocol, err)
}

func (s *controlledSSEStream) observeDeferredVersion() error {
	version := s.deferredVersion
	if version == "" {
		return nil
	}
	s.deferredVersion = ""
	return s.run.observe(UsageObservation{Source: "upstream", ModelVersion: version, Counters: map[string]int64{}, Cumulative: true})
}

// observePartial reports the usage of a final event that does not count as final.
func (s *controlledSSEStream) observePartial() error {
	if s.latest == nil {
		return nil
	}
	s.latest.Terminal = false
	if err := s.run.observe(*s.latest); err != nil {
		return err
	}
	s.g.emitLegacy(s.r.Context(), s.owner, s.latest)
	return nil
}

func (s *controlledSSEStream) mergeAnthropicUsage(usage *UsageObservation) *UsageObservation {
	if s.anthropicLatest == nil {
		copied := *usage
		copied.Counters = map[string]int64{}
		s.anthropicLatest = &copied
	}
	for key, n := range usage.Counters {
		s.anthropicLatest.Counters[key] = n
	}
	if usage.ModelVersion != "" {
		s.anthropicLatest.ModelVersion = usage.ModelVersion
	}
	if usage.ResourceID != "" {
		s.anthropicLatest.ResourceID = usage.ResourceID
	}
	copied := *s.anthropicLatest
	copied.Counters = map[string]int64{}
	for key, n := range s.anthropicLatest.Counters {
		copied.Counters[key] = n
	}
	return &copied
}

func (s *controlledSSEStream) handlePayload(payload nativePayload, id string) error {
	value, err := s.g.inspectControlled(s.owner, s.op, payload, s.run, true)
	if value.deferredVersion && value.modelVersion != "" {
		s.deferredVersion = value.modelVersion
	} else if value.modelVersion != "" {
		s.deferredVersion = ""
	}
	if err != nil {
		// Preserve any usage counters carried on the triggering frame
		// so usage logs reflect provider-billed activity on drift.
		if value.usage != nil {
			value.usage.EventID = id
			value.usage.Terminal = false
			s.g.emitLegacy(s.r.Context(), s.owner, value.usage)
		}
		return err
	}
	if err := s.progress.observe(value); err != nil {
		return err
	}
	if value.modelVersion != "" {
		if s.modelVersion != "" && s.modelVersion != value.modelVersion {
			return fmt.Errorf("native model version changed within stream")
		}
		if !value.deferredVersion && s.deferredVersion == value.modelVersion {
			s.deferredVersion = ""
		}
		s.modelVersion = value.modelVersion
	}
	// Validate every cumulative update, including the withheld final
	// tail. Replacing latest must not erase higher observed usage.
	if value.usage != nil && value.usage.Cumulative && s.validateCumulative {
		if err := s.cumulative.Observe(value.usage.Counters); err != nil {
			return err
		}
	}
	if s.anthropic && value.usage != nil {
		value.usage = s.mergeAnthropicUsage(value.usage)
	}
	if value.nativeTerminal && s.anthropic && value.usage == nil && s.anthropicLatest != nil {
		copied := *s.anthropicLatest
		value.usage = &copied
	}
	if value.usage == nil {
		return nil
	}
	value.usage.EventID = id
	value.usage.Terminal = false
	if s.progress.final {
		s.latest = value.usage
		return nil
	}
	err = s.run.observe(*value.usage)
	s.g.emitLegacy(s.r.Context(), s.owner, value.usage)
	return err
}

func (s *controlledSSEStream) handleFrame(raw []byte) (withhold bool, err error) {
	payload, id, err := s.progress.frame(raw)
	if err != nil {
		// Only a lower bound is lost if the lease does not take it.
		_ = s.observePartial()
		return false, err
	}
	if len(payload.data) > 0 {
		s.run.received(payload)
		err = s.handlePayload(payload, id)
	}
	return s.progress.final, err
}

// observeFinal gives the lease the final usage and returns true, or false if the
// provider closed its stream without a usable report.
func (s *controlledSSEStream) observeFinal() (bool, error) {
	if s.latest == nil || !s.progress.complete() {
		return false, s.observePartial()
	}
	s.latest.Terminal = true
	if s.latest.ModelVersion == "" {
		s.latest.ModelVersion = s.modelVersion
	}
	s.run.modelIdentity(s.latest)
	if err := normalizeForRun(s.op, s.latest, s.run); err != nil {
		return false, err
	}
	if s.latest.Cumulative && s.validateCumulative {
		if err := s.cumulative.Observe(s.latest.Counters); err != nil {
			return false, err
		}
	}
	// A complete terminal observation carries the version and counters
	// together, so a rejecting host can retain all trusted final facts.
	s.deferredVersion = ""
	err := s.run.observe(*s.latest)
	s.g.emitLegacy(s.r.Context(), s.owner, s.latest)
	return err == nil, err
}

func (s *controlledSSEStream) handleEOF() *fault {
	if !s.progress.closed() {
		// A transport EOF alone does not close the provider protocol.
		_ = s.observePartial()
		return s.fail(execution.ProtocolIncomplete, s.endedEarly(errNoLastEvent))
	}
	terminal, err := s.observeFinal()
	if err != nil {
		return s.fail(execution.ProtocolComplete, err)
	}
	return s.settleStream(terminal)
}

// copyControlledSSE relays a stream whose lease settles by the provider's usage.
func (x *exchange) copyControlledSSE() *fault {
	progress := x.g.newSSEProgress(x.op)
	return x.relayLeased(&controlledSSEStream{
		exchange:           x,
		progress:           progress,
		anthropic:          progress.messages,
		validateCumulative: progress.messages || !requestCountRun(x.run),
	})
}
