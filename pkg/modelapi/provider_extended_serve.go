package modelapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// ErrBatchUsageIncomplete is returned by a BatchSettler whose protected
// meters are not all reported by the batch's results. The results are still
// delivered; the batch keeps its admitted exposure.
var ErrBatchUsageIncomplete = errors.New("batch results omit a protected meter")

const (
	maxBatchLineBytes   = 16 << 20
	batchFileAliasKind  = "openai-file"
	batchSaveAttempts   = 8
	batchDimensionValue = "true"
)

// ---- media ----

// mediaUsage is one parsed media observation.
type mediaUsage struct {
	counters   map[string]int64
	dimensions map[string]string
	terminal   bool
}

// transcriptionUsage reads the Transcription usage union: {type:"tokens",
// input_tokens, output_tokens, total_tokens, input_token_details{audio_tokens,
// text_tokens}} or {type:"duration", seconds}
// (https://developers.openai.com/api/reference/resources/audio/subresources/transcriptions/methods/create).
// Seconds become audio_input_milliseconds (rounded up); they are never mapped
// into tokens.
func mediaTranscriptionUsage(raw json.RawMessage) (map[string]int64, error) {
	var usage map[string]json.RawMessage
	if json.Unmarshal(raw, &usage) != nil || usage == nil {
		return nil, fmt.Errorf("invalid transcription usage")
	}
	var kind string
	_ = json.Unmarshal(usage["type"], &kind)
	counters := map[string]int64{}
	switch kind {
	case "duration":
		ms, err := secondsToMilliseconds(usage["seconds"])
		if err != nil {
			return nil, err
		}
		counters[CounterAudioInputMilliseconds] = ms
	case "tokens":
		for target, name := range map[string]string{"input_tokens": "input_tokens", "output_tokens": "output_tokens", "total_tokens": "total_tokens"} {
			n, known, err := nonNegativeCounter(usage[name])
			if err != nil {
				return nil, err
			}
			if known {
				counters[target] = n
			}
		}
		if err := modalityCounters(usage, counters); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unknown transcription usage type")
	}
	return counters, nil
}

// imageTokenUsage reads the GPT image models' usage object
// (https://developers.openai.com/api/reference/resources/images/methods/generate).
func imageTokenUsage(raw json.RawMessage, counters map[string]int64) error {
	if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	var usage map[string]json.RawMessage
	if json.Unmarshal(raw, &usage) != nil || usage == nil {
		return fmt.Errorf("invalid image usage")
	}
	for _, name := range []string{"input_tokens", "output_tokens", "total_tokens"} {
		n, known, err := nonNegativeCounter(usage[name])
		if err != nil {
			return err
		}
		if known {
			counters[name] = n
		}
	}
	return modalityCounters(usage, counters)
}

func imageDimensions(object map[string]json.RawMessage) map[string]string {
	out := map[string]string{}
	for key, target := range map[string]string{"size": DimensionImageSize, "quality": DimensionImageQuality} {
		var value string
		if raw := object[key]; raw != nil && json.Unmarshal(raw, &value) == nil && value != "" && len(value) <= 64 && validSegment(value) {
			out[target] = value
		}
	}
	return out
}

// mediaJSONUsage reads a complete JSON media response.
func mediaJSONUsage(format string, data []byte) (mediaUsage, error) {
	var root map[string]json.RawMessage
	if json.Unmarshal(data, &root) != nil || root == nil {
		return mediaUsage{}, fmt.Errorf("invalid media response")
	}
	out := mediaUsage{counters: map[string]int64{}}
	switch format {
	case FormatOpenAITranscription:
		if raw := root["usage"]; raw != nil && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			counters, err := mediaTranscriptionUsage(raw)
			if err != nil {
				return mediaUsage{}, err
			}
			out.counters, out.terminal = counters, true
		}
	case FormatOpenAIImages:
		var items []json.RawMessage
		if raw := root["data"]; raw != nil {
			if json.Unmarshal(raw, &items) != nil {
				return mediaUsage{}, fmt.Errorf("invalid image data")
			}
			out.counters[CounterGeneratedImages] = int64(len(items))
			out.terminal = true
		}
		if err := imageTokenUsage(root["usage"], out.counters); err != nil {
			return mediaUsage{}, err
		}
		out.dimensions = imageDimensions(root)
	}
	return out, nil
}

func (x *extendedExchange) serveMedia() *fault {
	media := x.mediaType()
	switch {
	case media == "text/event-stream":
		return x.serveMediaSSE()
	case media != "application/json" || x.spec.kind == kindSpeech:
		// Raw audio, srt/vtt/text transcripts: no usage is documented in these
		// bodies; relayed without buffering, counted as one exchange.
		return x.relayRaw()
	}
	data, broken := x.readBody()
	if broken != nil {
		return broken
	}
	usage, err := mediaJSONUsage(x.spec.format, data)
	if err != nil && x.run != nil {
		return x.fail(execution.ProtocolComplete, err)
	}
	if usage.terminal {
		if err = x.emit(UsageObservation{Counters: usage.counters, Dimensions: usage.dimensions, Terminal: true, Cumulative: true}); err != nil {
			return x.fail(execution.ProtocolComplete, err)
		}
	}
	return x.release(data, usage.terminal)
}

// mediaStream reads the evidence of a transcription, image or speech event stream.
// Its terminal event is transcript.text.done, or the n-th image_generation.completed
// / image_edit.completed. Partial-image events carry no usage. With more than one
// completed image event the token usage of each is not established as per-image or
// cumulative (UNCONFIRMED), so tokens stay unknown and only the image count is
// observed.
type mediaStream struct {
	*extendedExchange
	progress    sseProgress
	usage       mediaUsage
	completed   int64
	tokenEvents int
}

// serveMediaSSE relays the event stream. Under a lease the terminal event and what
// follows are held until the stream ends cleanly and its usage is acknowledged.
func (x *extendedExchange) serveMediaSSE() *fault {
	stream := &mediaStream{
		extendedExchange: x, progress: x.g.newSSEProgress(x.op),
		usage: mediaUsage{counters: map[string]int64{}, dimensions: map[string]string{}},
	}
	events := x.events(&stream.progress)
	if x.run != nil {
		return x.relayLeased(events, stream)
	}
	readable := true
	ended, broken := x.relayOpen(events, func(raw []byte) *fault {
		if _, err := stream.handleFrame(raw); err != nil {
			readable = false
			x.noteProviderError(err)
		}
		return nil
	})
	if readable && (ended && stream.progress.closed() || x.gone() && stream.complete()) {
		return stream.handleEOF()
	}
	_ = stream.observe(false) // only a lease refuses
	return broken
}

func (s *mediaStream) complete() bool { return s.usage.terminal && s.progress.closed() }

func (s *mediaStream) fail(protocol execution.ProtocolState, err error) *fault {
	return s.extendedExchange.fail(protocol, errors.Join(err, s.observe(false)))
}

// observe reports the usage of the completion events, once.
func (s *mediaStream) observe(final bool) error {
	usage := s.usage
	s.usage = mediaUsage{}
	if !usage.terminal {
		return nil
	}
	if s.spec.format == FormatOpenAIImages {
		usage.counters[CounterGeneratedImages] = s.completed
		if s.tokenEvents > 1 {
			for _, key := range []string{"input_tokens", "output_tokens", "total_tokens", CounterInputTextTokens, CounterInputImageTokens, CounterOutputTextTokens, CounterOutputImageTokens} {
				delete(usage.counters, key)
			}
		}
	}
	return s.emit(UsageObservation{Counters: usage.counters, Dimensions: usage.dimensions, Terminal: final, Cumulative: true})
}

func (s *mediaStream) handleFrame(raw []byte) (withhold bool, err error) {
	payload, _, err := s.progress.frame(raw)
	if err != nil {
		return false, err
	}
	if len(payload.data) > 0 && s.spec.kind != kindSpeech {
		err = s.handleEvent(payload)
	}
	return s.progress.final, err
}

func (s *mediaStream) handleEvent(payload nativePayload) error {
	if s.progress.final {
		return errors.New("media data followed completion")
	}
	if payload.decodeRoot() != nil {
		return errors.New("invalid media event")
	}
	event := payload.root
	switch payload.eventType {
	case "transcript.text.done":
		if s.spec.format != FormatOpenAITranscription {
			return errors.New("unexpected transcription completion")
		}
		if raw := event["usage"]; raw != nil {
			counters, err := mediaTranscriptionUsage(raw)
			if err != nil {
				return err
			}
			s.usage.counters, s.usage.terminal = counters, true
		}
		s.progress.final = true
	case "image_generation.completed", "image_edit.completed":
		if s.spec.format != FormatOpenAIImages {
			return errors.New("unexpected image completion")
		}
		s.completed++
		s.usage.terminal = true
		if event["usage"] != nil {
			s.tokenEvents++
			if err := imageTokenUsage(event["usage"], s.usage.counters); err != nil {
				return err
			}
		}
		for key, value := range imageDimensions(event) {
			if prior, ok := s.usage.dimensions[key]; ok && prior != value {
				s.usage.dimensions[key] = "mixed"
			} else {
				s.usage.dimensions[key] = value
			}
		}
		s.progress.final = s.completed == s.images
	}
	return nil
}

func (s *mediaStream) handleEOF() *fault {
	if !s.progress.closed() {
		return s.fail(execution.ProtocolIncomplete, s.endedEarly(errNoLastEvent))
	}
	terminal := s.usage.terminal
	if err := s.observe(true); err != nil {
		return s.fail(execution.ProtocolComplete, err)
	}
	return s.settleStream(terminal)
}

// ---- files and batches ----

func (x *extendedExchange) batchMarker() error {
	return x.emit(UsageObservation{Dimensions: map[string]string{DimensionBatch: batchDimensionValue}, Cumulative: true})
}

func objectID(data []byte) (string, map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil || object == nil {
		return "", nil, fmt.Errorf("invalid resource response")
	}
	var id string
	if json.Unmarshal(object["id"], &id) != nil || !validSegment(id) {
		return "", nil, fmt.Errorf("resource response omitted a valid id")
	}
	return id, object, nil
}

// serveFileUpload binds an uploaded batch input file and the models that it
// names to its owner before the caller learns its id.
func (x *extendedExchange) serveFileUpload() *fault {
	data, broken := x.readBody()
	if broken != nil {
		return broken
	}
	id, _, err := objectID(data)
	if err == nil {
		err = x.g.options.Ownership.(BatchFiles).BindFile(x.r.Context(), x.owner, Resource{openAIBatchFileResource, id}, x.metadata.Models)
	}
	if err != nil {
		return x.refuseAnswer(err, afterResponse("OWNERSHIP_UNAVAILABLE", "resource ownership could not be persisted"))
	}
	if err = x.batchMarker(); err != nil {
		return x.fail(execution.ProtocolComplete, err)
	}
	return x.release(data, false)
}

func anthropicBatchItems(body []byte) int64 {
	var doc struct {
		Requests []json.RawMessage `json:"requests"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return -1
	}
	return int64(len(doc.Requests))
}

// serveBatchCreate binds and pins the new batch, records it durably with its
// admitted attempt, and only then releases the batch id to the caller.
func (x *extendedExchange) serveBatchCreate() *fault {
	data, broken := x.readBody()
	if broken != nil {
		return broken
	}
	id, object, err := batchObjectID(x.spec.provider, data)
	if err == nil {
		err = x.g.options.Ownership.Bind(x.r.Context(), x.owner, Resource{providerBatchResource, id})
	}
	if err == nil {
		err = x.run.resource(Resource{providerBatchResource, id})
	}
	if err == nil && x.g.options.Batches != nil {
		record := BatchRecord{Owner: x.owner, Provider: x.spec.provider, BatchID: id, CreateOperation: x.op.ID, Model: x.metadata.Model, Expected: -1, CreatedAt: x.g.batchNow()}
		if x.run != nil {
			if receipt, ok := x.run.lease.(execution.AttemptReceipt); ok {
				record.AttemptID = receipt.AttemptID()
			}
		}
		if x.spec.provider == ProviderAnthropic {
			record.Expected = anthropicBatchItems(x.batch)
		}
		applyBatchObject(x.spec.provider, object, &record)
		ctx, cancel := executionContext(x.r.Context())
		_, err = x.g.options.Batches.SaveBatch(ctx, record, 0)
		cancel()
	}
	if err != nil {
		return x.refuseAnswer(err, afterResponse("BATCH_UNAVAILABLE", "batch could not be durably tracked"))
	}
	if err = x.batchMarker(); err != nil {
		return x.fail(execution.ProtocolComplete, err)
	}
	return x.release(x.ownResultsURL(data, id, object), false)
}

// applyBatchObject folds a provider batch object into the record.
func applyBatchObject(provider string, object map[string]json.RawMessage, record *BatchRecord) {
	switch provider {
	case ProviderOpenAI:
		var status string
		_ = json.Unmarshal(object["status"], &status)
		record.Status = status
		switch status {
		case "completed", "expired", "cancelled", "failed":
			if record.Settled {
				return
			}
			updateOpenAIBatchEvidence(object, record)
			record.Ended = true
		}
	case ProviderGeminiDeveloper:
		applyGeminiBatchObject(object, record)
	case ProviderAnthropic:
		var status string
		_ = json.Unmarshal(object["processing_status"], &status)
		record.Status = status
		if status != "ended" {
			return
		}
		if raw := object["request_counts"]; raw != nil {
			record.CountMismatch = !anthropicCountsAgree(raw, record.Expected)
		}
		record.Ended = true
	}
}

func updateOpenAIBatchEvidence(object map[string]json.RawMessage, record *BatchRecord) {
	var counts struct {
		Total *int64 `json:"total"`
	}
	record.Expected = -1
	if json.Unmarshal(object["request_counts"], &counts) == nil && counts.Total != nil && *counts.Total >= 0 {
		record.Expected = *counts.Total
	}
	for part, target := range map[string]*string{"output": &record.OutputFileID, "error": &record.ErrorFileID} {
		raw, present := object[part+"_file_id"]
		if !present {
			continue
		}
		// An explicit null withdraws a file. An unreadable ID also invalidates
		// the old aggregate, but cannot prove that no file is required.
		var value string
		if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) && (json.Unmarshal(raw, &value) != nil || !validSegment(value)) {
			if record.InvalidFileIDs == nil {
				record.InvalidFileIDs = make(map[string]bool)
			}
			record.InvalidFileIDs[part] = true
			value = ""
		} else {
			delete(record.InvalidFileIDs, part)
		}
		if value == "" || *target != value {
			delete(record.Parts, part)
			*target = value
		}
	}
	if raw := object["usage"]; raw != nil && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		record.CrossCheck = openAIBatchObjectUsage(raw)
		// Invalid usage cannot be treated as an absent cross-check.
		record.CrossCheckMismatch = record.CrossCheck == nil
	}
}

func anthropicCountsAgree(raw json.RawMessage, expected int64) bool {
	var counts map[string]*int64
	if json.Unmarshal(raw, &counts) != nil || counts == nil || expected < 0 {
		return false
	}
	remaining := expected
	for _, key := range []string{"processing", "succeeded", "errored", "canceled", "expired"} {
		n, exists := counts[key]
		if !exists {
			continue
		}
		if n == nil || *n < 0 || *n > remaining || (key == "processing" && *n != 0) {
			return false
		}
		remaining -= *n
	}
	return remaining == 0
}

// servePrediction binds a long-running prediction operation to its owner
// before the caller learns its name. The operation reports no usage.
func (x *extendedExchange) servePrediction() *fault {
	data, broken := x.readBody()
	if broken != nil {
		return broken
	}
	id, err := operationID(data, x.metadata.Model)
	if err == nil {
		err = x.g.options.Ownership.Bind(x.r.Context(), x.owner, Resource{x.op.ResourceKind, id})
	}
	if err == nil {
		err = x.run.resource(Resource{x.op.ResourceKind, id})
	}
	if err != nil {
		return x.refuseAnswer(err, afterResponse("OWNERSHIP_UNAVAILABLE", "resource ownership could not be persisted"))
	}
	return x.release(data, false)
}

// serveBatchRead relays a batch object (retrieve or cancel), records its
// status, and binds its results files to the batch owner.
func (x *extendedExchange) serveBatchRead() *fault {
	data, broken := x.readBody()
	if broken != nil {
		return broken
	}
	id, object, err := batchObjectID(x.spec.provider, data)
	if err != nil || id != x.metadata.Resource.ID {
		return x.refuseAnswer(fmt.Errorf("batch object identity mismatch"), afterResponse("UPSTREAM_RESPONSE_INVALID", "upstream batch object is invalid"))
	}
	var files []Resource
	err = x.g.advanceBatch(x.r.Context(), x.owner, x.spec.provider, id, func(record *BatchRecord) {
		applyBatchObject(x.spec.provider, object, record)
		for _, file := range []struct{ id, part string }{{record.OutputFileID, "output"}, {record.ErrorFileID, "error"}} {
			if file.id != "" {
				files = append(files, Resource{file.part, file.id})
			}
		}
	})
	for _, file := range files {
		if err != nil {
			break
		}
		err = x.g.options.Ownership.Bind(x.r.Context(), x.owner, Resource{openAIBatchFileResource, file.ID})
		if err == nil && x.g.options.Batches != nil {
			alias := BatchRecord{Owner: x.owner, Provider: batchFileAliasKind, BatchID: file.ID, AliasOf: id, AliasPart: file.Kind, Expected: -1}
			ctx, cancel := executionContext(x.r.Context())
			if _, saveErr := x.g.options.Batches.SaveBatch(ctx, alias, 0); saveErr != nil && !errors.Is(saveErr, ErrBatchConflict) {
				err = saveErr
			}
			cancel()
		}
	}
	if err != nil {
		return x.refuseAnswer(err, afterResponse("UPSTREAM_RESPONSE_UNACKNOWLEDGED", "batch state could not be acknowledged"))
	}
	if err = x.batchMarker(); err != nil {
		return x.fail(execution.ProtocolComplete, err)
	}
	return x.release(x.ownResultsURL(data, id, object), false)
}

// serveBatchList relays a page of Anthropic batches.
func (x *extendedExchange) serveBatchList() *fault {
	data, broken := x.readBody()
	if broken != nil {
		return broken
	}
	refusal := afterResponse("UPSTREAM_RESPONSE_INVALID", "upstream batch list is invalid")
	var page map[string]json.RawMessage
	var batches []json.RawMessage
	if json.Unmarshal(data, &page) != nil || json.Unmarshal(page["data"], &batches) != nil {
		return x.refuseAnswer(fmt.Errorf("invalid batch list"), refusal)
	}
	for i, batch := range batches {
		id, object, err := objectID(batch)
		if err != nil {
			return x.refuseAnswer(err, refusal)
		}
		batches[i] = x.ownResultsURL(batch, id, object)
	}
	page["data"], _ = json.Marshal(batches)
	data, _ = json.Marshal(page)
	return x.release(data, false)
}

// ownResultsURL replaces the results_url of an Anthropic batch. The official SDKs
// call it with the client's own credential, so the provider's address would hand
// the provider the caller's token. They add a path to their base URL, so the path
// alone leads them back to this gateway under any address by which they reach it.
// The provider's value is not read: anything but null is replaced.
func (x *extendedExchange) ownResultsURL(data []byte, id string, object map[string]json.RawMessage) []byte {
	value, ok := object["results_url"]
	if x.spec.provider != ProviderAnthropic || !ok || string(value) == "null" {
		return data
	}
	object["results_url"], _ = json.Marshal("/v1/messages/batches/" + id + "/results")
	data, _ = json.Marshal(object)
	return data
}

// serveFileContent relays a file; an output or error file of a tracked batch
// is also aggregated for settlement.
func (x *extendedExchange) serveFileContent() *fault {
	if x.g.options.Batches != nil {
		ctx, cancel := executionContext(x.r.Context())
		alias, _, err := x.g.options.Batches.LoadBatch(ctx, x.owner, batchFileAliasKind, x.metadata.Resource.ID)
		cancel()
		if err == nil && alias.AliasOf != "" {
			return x.serveResults(alias.AliasOf, alias.AliasPart)
		}
	}
	return x.relayRaw()
}

// serveResults relays a JSONL results body line by line, holding back the
// last line. Only a body that ends cleanly and parses completely contributes
// a results part; settlement (when the record becomes complete) is
// acknowledged before the held line is released.
func (x *extendedExchange) serveResults(batchID, part string) *fault {
	input := newBatchLines(x.response.Body, maxBatchLineBytes)
	var held bytes.Buffer
	var lines []batchLine
	parseErr := error(nil)
	flushHeld := func() error {
		if held.Len() == 0 {
			return nil
		}
		_, err := x.Write(held.Bytes())
		held.Reset()
		return err
	}
	for {
		raw, err := input.next(x.r.Context())
		if err == io.EOF {
			break
		}
		if err != nil {
			// Interrupted: nothing is aggregated, the held line is dropped.
			return x.fail(execution.ProtocolIncomplete, err)
		}
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && parseErr == nil {
			parsed, err := parseBatchLine(x.spec.provider, part, trimmed)
			if err != nil {
				parseErr = err
			} else {
				lines = append(lines, parsed)
			}
		}
		if err := flushHeld(); err != nil {
			return x.undelivered(err)
		}
		_, _ = held.Write(raw)
	}
	if parseErr == nil {
		if err := x.recordResults(batchID, part, lines); err != nil {
			return x.fail(execution.ProtocolComplete, err)
		}
	}
	if err := x.batchMarker(); err != nil {
		return x.fail(execution.ProtocolComplete, err)
	}
	if broken := x.settleComplete(false); broken != nil {
		return broken
	}
	x.start() // the body may be empty
	if err := flushHeld(); err != nil {
		return x.undelivered(err)
	}
	return nil
}

// recordResults adds the lines of a whole results body to the record of its
// batch. A body that names an item twice contributes nothing.
func (x *extendedExchange) recordResults(batchID, part string, lines []batchLine) error {
	seen := map[string]bool{}
	for _, item := range lines {
		if seen[item.id] {
			return nil
		}
		seen[item.id] = true
	}
	aggregate := aggregateBatchLines(lines)
	return x.g.advanceBatch(x.r.Context(), x.owner, x.spec.provider, batchID, func(record *BatchRecord) {
		if record.Settled {
			return
		}
		if record.Provider == ProviderOpenAI {
			// Old file aliases can outlive a corrected batch status.
			if (part == "output" && x.metadata.Resource.ID != record.OutputFileID) || (part == "error" && x.metadata.Resource.ID != record.ErrorFileID) {
				return
			}
			if record.OutputFileID != "" && record.ErrorFileID != "" {
				aggregate.IDHashes = aggregate.fingerprints(batchID)
			}
		}
		if record.Parts == nil {
			record.Parts = map[string]BatchPart{}
		}
		record.Parts[part] = aggregate
	})
}

// advanceBatch applies mutate to the durable record and settles it exactly
// once when it becomes complete (see batch.go). A batch not created through
// this gateway has no record and is not settled here.
func (g *Gateway) advanceBatch(parent context.Context, owner Owner, provider, batchID string, mutate func(*BatchRecord)) error {
	if g.options.Batches == nil {
		return nil
	}
	ctx, cancel := executionContext(parent)
	defer cancel()
	for attempt := 0; attempt < batchSaveAttempts; attempt++ {
		record, revision, err := g.options.Batches.LoadBatch(ctx, owner, provider, batchID)
		if errors.Is(err, ErrBatchNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if record.Owner != owner || record.Provider != provider || record.BatchID != batchID {
			return fmt.Errorf("batch record identity mismatch")
		}
		mutate(&record)
		settlement, complete, err := batchSettlement(record)
		if err != nil {
			return err
		}
		if complete && record.CrossCheck != nil {
			record.CrossCheckMismatch = !crossCheckAgrees(record.CrossCheck, settlement.Counters)
			complete = !record.CrossCheckMismatch
		}
		if complete && g.options.BatchSettler != nil {
			if err := g.options.BatchSettler.SettleBatch(ctx, owner, settlement); err != nil {
				if !errors.Is(err, ErrBatchUsageIncomplete) {
					return err
				}
				complete = false
			}
		}
		if complete {
			record.Settled, record.Usage = true, settlement.Counters
			for name, part := range record.Parts {
				part.IDHashes = nil
				record.Parts[name] = part
			}
			if record.SettledAt.IsZero() {
				record.SettledAt = g.batchNow()
			}
		}
		if _, err = g.options.Batches.SaveBatch(ctx, record, revision); errors.Is(err, ErrBatchConflict) {
			continue
		} else if err != nil {
			return err
		}
		if complete && g.options.BatchSettler != nil {
			g.options.BatchSettler.RecordBatch(ctx, owner, settlement)
		}
		return nil
	}
	return ErrBatchConflict
}
