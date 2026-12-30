package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func checkSurface(id, protocol string) aiplex.ModelSurfaceRecord {
	return aiplex.ModelSurfaceRecord{ID: id, Spec: aiplex.ModelSurfaceSpec{Surface: aiplex.ModelSurface{ID: id, Protocol: protocol}}}
}

func checkPoint(id string, models ...aiplex.AccessPointModel) aiplex.AccessPointRecord {
	return aiplex.AccessPointRecord{ID: id, Spec: aiplex.AccessPoint{ID: id, Models: models}}
}

func checkModel(name, surface string) aiplex.AccessPointModel {
	return aiplex.AccessPointModel{Name: name, SurfaceRef: surface, NativeModel: name}
}

func TestLLMCheckPlanOneProbePerSurface(t *testing.T) {
	surfaces := []aiplex.ModelSurfaceRecord{checkSurface("b", "openai-chat"), checkSurface("a", "openai-chat")}
	points := []aiplex.AccessPointRecord{
		checkPoint("second-id", checkModel("b1", "b"), checkModel("b2", "b")),
		checkPoint("first-id", checkModel("a1", "a"), checkModel("b3", "b")),
	}
	probes, err := llmCheckPlan(points, surfaces, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got [][3]string
	for _, p := range probes {
		got = append(got, [3]string{p.Surface, p.AccessPoint, p.Model})
	}
	want := [][3]string{{"a", "first-id", "a1"}, {"b", "second-id", "b1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("probes = %v, want %v", got, want)
	}

	probes, err = llmCheckPlan(points, surfaces, []string{"b", "b"})
	if err != nil || len(probes) != 1 || probes[0].Surface != "b" {
		t.Fatalf("narrowed probes = %+v, %v", probes, err)
	}
}

func TestLLMCheckPlanSkipsRoutedCachedAndBridged(t *testing.T) {
	backends := []aiplex.RoutingBackend{{SurfaceRef: "s", NativeModel: "m"}}
	for name, mutate := range map[string]func(*aiplex.AccessPointModel){
		"backends": func(m *aiplex.AccessPointModel) { m.Backends = backends },
		"routing":  func(m *aiplex.AccessPointModel) { m.Routing = &aiplex.RoutingPolicy{} },
		"cache":    func(m *aiplex.AccessPointModel) { m.Cache = &aiplex.ResponseCacheSet{} },
		"bridge":   func(m *aiplex.AccessPointModel) { m.Bridge = "some-bridge" },
	} {
		t.Run(name, func(t *testing.T) {
			model := checkModel("m", "s")
			mutate(&model)
			surfaces := []aiplex.ModelSurfaceRecord{checkSurface("s", "openai-chat")}
			probes, err := llmCheckPlan([]aiplex.AccessPointRecord{checkPoint("ap", model)}, surfaces, nil)
			if err != nil || len(probes) != 1 {
				t.Fatalf("probes = %+v, %v", probes, err)
			}
			if p := probes[0]; p.Skip == "" || p.Path != "" || p.Body != nil {
				t.Fatalf("%s entry was planned: %+v", name, p)
			}
			// A later direct entry is still used.
			probes, err = llmCheckPlan([]aiplex.AccessPointRecord{checkPoint("ap", model, checkModel("direct", "s"))}, surfaces, nil)
			if err != nil || len(probes) != 1 || probes[0].Model != "direct" || probes[0].Skip != "" {
				t.Fatalf("probes = %+v, %v", probes, err)
			}
		})
	}
}

func TestLLMCheckPlanPathsAndBodies(t *testing.T) {
	for _, tc := range []struct{ protocol, model, path, body string }{
		{"openai-chat", "m", "/ap/team%20a/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"Hi"}],"max_completion_tokens":16}`},
		{"openai-responses", "m", "/ap/team%20a/v1/responses", `{"model":"m","input":"Hi","max_output_tokens":16,"store":false}`},
		{"anthropic-messages", "m", "/ap/team%20a/v1/messages", `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":"Hi"}]}`},
		{"google-genai", "pub/m", "/ap/team%20a/v1beta/models/pub%2Fm:generateContent", `{"contents":[{"role":"user","parts":[{"text":"Hi"}]}],"generationConfig":{"maxOutputTokens":16}}`},
		{"bedrock-converse", "v/m-v1:0", "/ap/team%20a/model/v%2Fm-v1:0/converse", `{"messages":[{"role":"user","content":[{"text":"Hi"}]}],"inferenceConfig":{"maxTokens":16}}`},
		{"openai-embeddings", "m", "/ap/team%20a/v1/embeddings", `{"model":"m","input":"Hi"}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			probes, err := llmCheckPlan(
				[]aiplex.AccessPointRecord{checkPoint("team a", checkModel(tc.model, "s"))},
				[]aiplex.ModelSurfaceRecord{checkSurface("s", tc.protocol)}, nil)
			if err != nil || len(probes) != 1 {
				t.Fatalf("probes = %+v, %v", probes, err)
			}
			if p := probes[0]; p.Path != tc.path || p.Protocol != tc.protocol || p.Skip != "" {
				t.Fatalf("probe = %+v, want path %s", p, tc.path)
			}
			var got, want any
			if err := json.Unmarshal(probes[0].Body, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.body), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("body = %s, want %s", probes[0].Body, tc.body)
			}
		})
	}
}

func TestLLMCheckPlanUnsupportedAndUncovered(t *testing.T) {
	probes, err := llmCheckPlan(
		[]aiplex.AccessPointRecord{checkPoint("ap", checkModel("m", "realtime"))},
		[]aiplex.ModelSurfaceRecord{checkSurface("realtime", "openai-realtime"), checkSurface("uncovered", "openai-chat")}, nil)
	if err != nil || len(probes) != 2 {
		t.Fatalf("probes = %+v, %v", probes, err)
	}
	for _, p := range probes {
		if p.Skip == "" || p.Path != "" || p.Body != nil {
			t.Fatalf("surface %s was planned: %+v", p.Surface, p)
		}
	}
}

func TestLLMCheckPlanUnknownSurfaceFlag(t *testing.T) {
	probes, err := llmCheckPlan(nil, []aiplex.ModelSurfaceRecord{checkSurface("s", "openai-chat")}, []string{"s", "typo"})
	if err == nil || probes != nil {
		t.Fatalf("probes = %+v, %v; want an error", probes, err)
	}
}

func TestLLMCheckStatus(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	record := func(input, output *int64, bound string) *usageledger.Record {
		return &usageledger.Record{Usage: &usageledger.Usage{InputTokens: input, OutputTokens: output}, UsageBound: bound}
	}
	for _, tc := range []struct {
		name, protocol string
		httpStatus     int
		record         *usageledger.Record
		status, detail string
	}{
		{"all known", "openai-chat", 200, record(n(3), n(5), ""), llmCheckOK, ""},
		{"reported zeros", "openai-chat", 200, record(n(0), n(0), ""), llmCheckOK, ""},
		{"no usage", "openai-chat", 200, &usageledger.Record{}, llmCheckUnknown, "usage unknown"},
		{"no output", "openai-chat", 200, record(n(3), nil, ""), llmCheckUnknown, "output_tokens unknown"},
		{"embeddings no output", "openai-embeddings", 200, record(n(3), nil, ""), llmCheckOK, ""},
		{"no input", "openai-chat", 200, record(nil, n(5), ""), llmCheckUnknown, "input_tokens unknown"},
		{"embeddings no input", "openai-embeddings", 200, record(nil, nil, ""), llmCheckUnknown, "input_tokens unknown"},
		{"usage bound", "openai-chat", 200, record(n(3), n(5), usageledger.UsageLowerBound), llmCheckUnknown, "usage_bound lower_bound"},
		{"server error", "openai-chat", 500, record(n(3), n(5), ""), llmCheckFailed, "HTTP 500"},
		{"redirect", "openai-chat", 302, record(n(3), n(5), ""), llmCheckFailed, "HTTP 302"},
		{"no record", "openai-chat", 200, nil, llmCheckFailed, "no usage record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, detail := llmCheckStatus(tc.protocol, tc.httpStatus, tc.record)
			if status != tc.status || detail != tc.detail {
				t.Fatalf("status = %q, %q; want %q, %q", status, detail, tc.status, tc.detail)
			}
		})
	}
}
