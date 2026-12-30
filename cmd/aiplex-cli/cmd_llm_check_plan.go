package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"

	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// llmCheckMaxOutputTokens bounds the output of every probe.
const llmCheckMaxOutputTokens = 16

const llmCheckPrompt = "Hi"

// Statuses of a checked model surface.
const (
	llmCheckOK         = "ok"
	llmCheckUnknown    = "unknown"
	llmCheckFailed     = "failed"
	llmCheckNotChecked = "not_checked"
)

// llmProbe is the one request planned for a model surface. When Skip is set the
// surface cannot be checked and Path and Body are empty.
type llmProbe struct {
	Surface     string
	AccessPoint string
	Model       string
	Protocol    string
	Path        string
	Body        []byte
	Skip        string
}

// llmCheckPlan plans one probe for each model surface, sorted by surface id.
// A surface is probed through the first usable model entry in the order of
// points and their models. A non-empty only narrows the set to those surfaces.
func llmCheckPlan(points []aiplex.AccessPointRecord, surfaces []aiplex.ModelSurfaceRecord, only []string) ([]llmProbe, error) {
	saved := make(map[string]bool, len(surfaces))
	for _, s := range surfaces {
		saved[s.ID] = true
	}
	for _, id := range only {
		if !saved[id] {
			return nil, fmt.Errorf("model surface %q is not saved", id)
		}
	}
	var probes []llmProbe
	for _, s := range surfaces {
		if len(only) > 0 && !slices.Contains(only, s.ID) {
			continue
		}
		probe, err := llmSurfaceProbe(points, s)
		if err != nil {
			return nil, err
		}
		probes = append(probes, probe)
	}
	slices.SortFunc(probes, func(a, b llmProbe) int { return cmp.Compare(a.Surface, b.Surface) })
	return probes, nil
}

func llmSurfaceProbe(points []aiplex.AccessPointRecord, surface aiplex.ModelSurfaceRecord) (llmProbe, error) {
	probe := llmProbe{Surface: surface.ID, Protocol: surface.Spec.Surface.Protocol}
	if _, _, ok := llmProbeRequest(probe.Protocol, ""); !ok {
		probe.Skip = fmt.Sprintf("protocol %q is not checked", probe.Protocol)
		return probe, nil
	}
	point, model, ok := llmProbeEntry(points, surface.ID)
	if !ok {
		probe.Skip = "no direct model entry in the selected access points"
		return probe, nil
	}
	path, body, _ := llmProbeRequest(probe.Protocol, model)
	raw, err := json.Marshal(body)
	if err != nil {
		return llmProbe{}, fmt.Errorf("encode probe for model surface %q: %w", surface.ID, err)
	}
	probe.AccessPoint, probe.Model, probe.Body = point, model, raw
	probe.Path = "/ap/" + url.PathEscape(point) + path
	return probe, nil
}

// llmProbeEntry finds a model entry whose answer can only come from the
// surface: routed, cached and bridged entries are not usable.
func llmProbeEntry(points []aiplex.AccessPointRecord, surfaceID string) (point, model string, ok bool) {
	for _, p := range points {
		for _, m := range p.Spec.Models {
			direct := len(m.Backends) == 0 && m.Routing == nil && m.Cache == nil && m.Bridge == ""
			if direct && m.SurfaceRef == surfaceID {
				return p.ID, m.Name, true
			}
		}
	}
	return "", "", false
}

// llmProbeRequest is the smallest request of a surface protocol: its path under
// the access point and its body. ok is false for a protocol that is not checked.
func llmProbeRequest(protocol, model string) (path string, body map[string]any, ok bool) {
	messages := []map[string]any{{"role": "user", "content": llmCheckPrompt}}
	parts := []map[string]any{{"text": llmCheckPrompt}}
	switch protocol {
	case clientplex.OpenAIChat:
		return "/v1/chat/completions", map[string]any{"model": model, "messages": messages, "max_completion_tokens": llmCheckMaxOutputTokens}, true
	case clientplex.Responses:
		return "/v1/responses", map[string]any{"model": model, "input": llmCheckPrompt, "max_output_tokens": llmCheckMaxOutputTokens, "store": false}, true
	case clientplex.Messages:
		return "/v1/messages", map[string]any{"model": model, "max_tokens": llmCheckMaxOutputTokens, "messages": messages}, true
	case clientplex.GenAI:
		return "/v1beta/models/" + url.PathEscape(model) + ":generateContent", map[string]any{
			"contents":         []map[string]any{{"role": "user", "parts": parts}},
			"generationConfig": map[string]any{"maxOutputTokens": llmCheckMaxOutputTokens},
		}, true
	case modelapi.ProtocolBedrockConverse:
		return "/model/" + url.PathEscape(model) + "/converse", map[string]any{
			"messages":        []map[string]any{{"role": "user", "content": parts}},
			"inferenceConfig": map[string]any{"maxTokens": llmCheckMaxOutputTokens},
		}, true
	case modelapi.ProtocolOpenAIEmbeddings:
		return "/v1/embeddings", map[string]any{"model": model, "input": llmCheckPrompt}, true
	}
	return "", nil, false
}

// llmCheckStatus classifies a sent probe from its HTTP status and ledger record
// (nil when none was found). A nil counter is unknown; a reported zero is known.
func llmCheckStatus(protocol string, httpStatus int, record *usageledger.Record) (status, detail string) {
	switch {
	case httpStatus < 200 || httpStatus > 299:
		return llmCheckFailed, fmt.Sprintf("HTTP %d", httpStatus)
	case record == nil:
		return llmCheckFailed, "no usage record"
	case record.Usage == nil:
		return llmCheckUnknown, "usage unknown"
	case record.UsageBound != "":
		return llmCheckUnknown, "usage_bound " + record.UsageBound
	case record.Usage.InputTokens == nil:
		return llmCheckUnknown, "input_tokens unknown"
	case protocol != modelapi.ProtocolOpenAIEmbeddings && record.Usage.OutputTokens == nil:
		return llmCheckUnknown, "output_tokens unknown"
	}
	return llmCheckOK, ""
}
