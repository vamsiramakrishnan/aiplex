package modelapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

func writeControlledStreamError(w http.ResponseWriter, err error) {
	var se *execution.StatusError
	if errors.As(err, &se) && se != nil {
		writeExecutionError(w, se)
		return
	}
	errorcode.Refuse(w, http.StatusBadGateway, "UPSTREAM_RESPONSE_UNACKNOWLEDGED", "upstream response could not be acknowledged")
}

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
	if value.modelVersion == "" {
		return nil
	}
	counters := map[string]int64{}
	if value.usage != nil && value.usage.Cumulative && len(value.usage.Counters) > 0 {
		counters = value.usage.Counters
	}
	return run.observe(UsageObservation{Source: "upstream", ModelVersion: value.modelVersion, Counters: counters, Cumulative: true})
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
	g                  *Gateway
	r                  *http.Request
	owner              Owner
	op                 Operation
	run                *executionRun
	status             int
	commitHeaders      func()
	headersCommitted   bool
	progress           sseProgress
	anthropic          bool
	validateCumulative bool
	unwrap             bool
	tail               bytes.Buffer
	latest             *UsageObservation
	modelVersion       string
	anthropicLatest    *UsageObservation
	cumulative         execution.CumulativeUsage
	deferredVersion    string
	writer             flushWriter
}

func (s *controlledSSEStream) ensureHeaders() {
	if !s.headersCommitted {
		s.commitHeaders()
		s.headersCommitted = true
	}
}

func (s *controlledSSEStream) emitPartial() {
	if s.latest != nil {
		s.latest.Terminal = false
		if s.run.observe(*s.latest) == nil {
			s.g.emitLegacy(s.run.ctx, s.owner, s.latest)
		}
	}
}

func (s *controlledSSEStream) finish(result execution.Result) error {
	if !result.ResponseComplete {
		result.Evidence.Protocol = execution.ProtocolIncomplete
	}
	if s.deferredVersion != "" {
		if err := s.run.observe(UsageObservation{Source: "upstream", ModelVersion: s.deferredVersion, Counters: map[string]int64{}, Cumulative: true}); err != nil {
			result.Err = errors.Join(result.Err, err)
		}
		s.deferredVersion = ""
	}
	result.StatusCode = s.status
	_ = s.run.finish(result)
	return result.Err
}

func (s *controlledSSEStream) failStream(result execution.Result) error {
	finalErr := s.finish(result)
	if !s.headersCommitted {
		return finalErr
	}
	if finalErr != nil && !errors.Is(finalErr, context.Canceled) && !errors.Is(finalErr, context.DeadlineExceeded) {
		if evt := s.g.formatControlledSSEError(finalErr); len(evt) > 0 {
			_, _ = s.writer.Write(evt)
		}
	}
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

func (s *controlledSSEStream) handlePayload(payload nativePayload, id string) (bool, error) {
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
			s.g.emitLegacy(s.run.ctx, s.owner, value.usage)
		}
		return true, s.failStream(execution.Result{Err: err})
	}
	if err := s.progress.observe(value); err != nil {
		return true, s.failStream(execution.Result{Err: err})
	}
	if value.modelVersion != "" {
		if s.modelVersion != "" && s.modelVersion != value.modelVersion {
			return true, s.failStream(execution.Result{Err: fmt.Errorf("native model version changed within stream")})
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
			return true, s.failStream(execution.Result{Err: err})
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
		return false, nil
	}
	value.usage.EventID = id
	value.usage.Terminal = false
	if s.progress.final {
		s.latest = value.usage
		return false, nil
	}
	if err := s.run.observe(*value.usage); err != nil {
		s.g.emitLegacy(s.run.ctx, s.owner, value.usage)
		return true, s.failStream(execution.Result{Err: err})
	}
	s.g.emitLegacy(s.run.ctx, s.owner, value.usage)
	return false, nil
}

func (s *controlledSSEStream) handleFrame(raw []byte) (bool, error) {
	data, id, event := sseFields(raw)
	payload, err := s.progress.frame(data, event)
	if err != nil {
		s.emitPartial()
		return true, s.failStream(execution.Result{Err: err})
	}
	if len(payload.data) > 0 {
		s.run.received(payload)
		if done, err := s.handlePayload(payload, id); done {
			return true, err
		}
	}
	outRaw := raw
	if s.unwrap {
		outRaw = unwrapBusinessAICodeSSEEvent(raw)
	}
	if s.progress.final {
		_, _ = s.tail.Write(outRaw)
		return false, nil
	}
	s.ensureHeaders()
	if _, err := s.writer.Write(outRaw); err != nil {
		_ = s.finish(execution.Result{Err: err})
		return true, nil
	}
	return false, nil
}

func (s *controlledSSEStream) handleEOF() error {
	if s.r.Context().Err() != nil {
		_ = s.finish(execution.Result{Err: s.r.Context().Err()})
		return nil
	}
	markerComplete := s.progress.complete()
	if markerComplete && s.latest == nil {
		// Counter-only policies can acknowledge a complete native response
		// without token usage. Strict metering leases reject this result.
		if err := s.run.finish(execution.Result{StatusCode: s.status, ResponseComplete: true}); err == nil {
			s.ensureHeaders()
			_, _ = s.writer.Write(s.tail.Bytes())
			return nil
		} else if !s.headersCommitted {
			return err
		}
		return nil
	}
	if !markerComplete || s.latest == nil {
		// A transport EOF alone does not close the provider protocol.
		s.emitPartial()
		return s.failStream(execution.Result{Err: errors.New("native terminal usage unavailable")})
	}
	s.latest.Terminal = true
	if s.latest.ModelVersion == "" {
		s.latest.ModelVersion = s.modelVersion
	}
	s.run.modelIdentity(s.latest)
	if err := normalizeForRun(s.op, s.latest, s.run); err != nil {
		return s.failStream(execution.Result{ResponseComplete: true, Err: err})
	}
	if s.latest.Cumulative && s.validateCumulative {
		if err := s.cumulative.Observe(s.latest.Counters); err != nil {
			return s.failStream(execution.Result{ResponseComplete: true, Err: err})
		}
	}
	// A complete terminal observation carries the version and counters
	// together, so a rejecting host can retain all trusted final facts.
	s.deferredVersion = ""
	if err := s.run.observe(*s.latest); err != nil {
		s.g.emitLegacy(s.run.ctx, s.owner, s.latest)
		return s.failStream(execution.Result{ResponseComplete: true, Err: err})
	}
	if err := s.run.finish(execution.Result{StatusCode: s.status, ResponseComplete: true, Terminal: true}); err != nil {
		if !s.headersCommitted {
			return err
		}
		if evt := s.g.formatControlledSSEError(err); len(evt) > 0 {
			_, _ = s.writer.Write(evt)
		}
		return nil
	}
	s.g.emitLegacy(s.run.ctx, s.owner, s.latest)
	s.ensureHeaders()
	_, _ = s.writer.Write(s.tail.Bytes())
	return nil
}

// copyControlledSSE forwards ordinary frames immediately after validating the
// first frame before HTTP 200 headers are committed. If model-version drift or
// a control error occurs before any bytes are written, the error is returned
// without committing HTTP 200 so the caller can return a proper HTTP 502/503
// status. If a control error occurs after bytes have already been flushed, a
// protocol-native SSE error event is emitted before closing the stream.
func (g *Gateway) copyControlledSSE(w http.ResponseWriter, r *http.Request, reader io.Reader, owner Owner, op Operation, run *executionRun, status int, commitHeaders func()) error {
	input := newSSEFrameReader(reader, g.maxSSEFrameBytes())
	progress := g.newSSEProgress(op)
	stream := &controlledSSEStream{
		g:                  g,
		r:                  r,
		owner:              owner,
		op:                 op,
		run:                run,
		status:             status,
		commitHeaders:      commitHeaders,
		headersCommitted:   commitHeaders == nil,
		progress:           progress,
		anthropic:          progress.messages,
		validateCumulative: progress.messages || !requestCountRun(run),
		unwrap:             shouldUnwrapEnvelopeResponse(r.Context(), g.surface),
		writer:             flushWriter{w},
	}
	for {
		raw, readErr := input.Next(r.Context(), stream.tail.Len())
		if readErr == nil {
			if done, err := stream.handleFrame(raw); done {
				return err
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				return stream.failStream(execution.Result{Err: readErr})
			}
			return stream.handleEOF()
		}
		if r.Context().Err() != nil {
			_ = stream.finish(execution.Result{Err: r.Context().Err()})
			return nil
		}
	}
}

func (g *Gateway) formatControlledSSEError(err error) []byte {
	var se *execution.StatusError
	if !errors.As(err, &se) || se == nil {
		return nil
	}
	status := se.Status
	if status == 0 {
		status = http.StatusBadGateway
	}
	code := se.Code
	if code == "" {
		code = "UPSTREAM_RESPONSE_UNACKNOWLEDGED"
	}
	msg := se.Message
	if msg == "" {
		msg = "stream terminated by gateway control"
	}
	provider := ""
	if g.surface.Provider != nil {
		provider = g.surface.Provider.ID
	}
	if g.surface.BedrockMantle() || g.surface.hasOperation(AzureAnthropicMessagesOperation) {
		provider = ProviderAnthropic
	}
	var payload any
	switch provider {
	case ProviderAnthropic:
		payload = map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    "api_error",
				"code":    strings.ToLower(code),
				"message": msg,
			},
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil
		}
		return append(append([]byte("event: error\ndata: "), raw...), '\n', '\n')
	case ProviderGeminiDeveloper, ProviderBusinessAICode, ProviderCloudCodePA, "":
		payload = map[string]any{
			"error": map[string]any{
				"code":    status,
				"message": msg,
				"status":  "UNAVAILABLE",
				"details": []any{map[string]any{
					"@type":  "type.googleapis.com/google.rpc.ErrorInfo",
					"reason": code,
					"domain": "aiplex",
					"metadata": map[string]string{
						"retryable": "false",
					},
				}},
			},
		}
	default:
		payload = map[string]any{
			"error": map[string]any{
				"message": msg,
				"type":    "server_error",
				"code":    strings.ToLower(code),
			},
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	return append(append([]byte("data: "), raw...), '\n', '\n')
}
