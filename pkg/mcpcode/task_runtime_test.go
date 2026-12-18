package mcpcode

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func taskFixture() (TaskSpec, []Tool) {
	spec := TaskSpec{
		Source:   `call("primary__lookup", {"id": input.id}).value`,
		Verify:   `call("archive__detail", {"id": input.input.id}).value == input.value`,
		Input:    map[string]any{"id": json.Number("9007199254740993")},
		MaxCalls: 3, VerifyCalls: 1,
	}
	tools := []Tool{
		{Name: lookup, InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer","enum":[9007199254740993]}}}`)},
		{Name: "archive__detail", InputSchema: json.RawMessage(`{"type":"object"}`), OutputSchema: json.RawMessage(`{"type":"object","properties":{"value":{"type":"string"}}}`)},
	}
	return spec, tools
}

func TestTaskContractPinsOnlyDependencies(t *testing.T) {
	spec, tools := taskFixture()
	spec.MaxUSD, spec.VerifyUSD = "0.20", "0.04"
	pin, err := PlanTask(spec, tools)
	// Existing reviewed procedures keep their v1 contract across upgrades.
	const want = "31031b942f480961ccc400c89002001d85ec463b55680687eb580f23891f6f6f"
	if err != nil || pin != want {
		t.Fatalf("plan = %q, %v", pin, err)
	}
	spec.Contract = pin
	spec.Input = map[string]any{"id": 99}
	reordered := []Tool{tools[1], tools[0], {Name: "unused__lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}}
	reordered[1].InputSchema = json.RawMessage(`{ "properties": { "id": {"enum":[9007199254740993], "type":"integer"} }, "type":"object" }`)
	if got, err := PlanTask(spec, reordered); err != nil || got != pin {
		t.Fatalf("unrelated change broke the contract: %q %v", got, err)
	}
	for name, edit := range map[string]func(*TaskSpec, []Tool){
		"source":       func(s *TaskSpec, _ []Tool) { s.Source += " " },
		"verify":       func(s *TaskSpec, _ []Tool) { s.Verify += " && true" },
		"max_calls":    func(s *TaskSpec, _ []Tool) { s.MaxCalls++ },
		"verify_calls": func(s *TaskSpec, _ []Tool) { s.VerifyCalls++ },
		"max_usd":      func(s *TaskSpec, _ []Tool) { s.MaxUSD = "0.21" },
		"verify_usd":   func(s *TaskSpec, _ []Tool) { s.VerifyUSD = "0.05" },
		"description":  func(_ *TaskSpec, ts []Tool) { ts[1].Description = "changed" },
		"input_schema": func(_ *TaskSpec, ts []Tool) {
			ts[0].InputSchema = json.RawMessage(strings.Replace(string(ts[0].InputSchema), "9007199254740993", "9007199254740992", 1))
		},
		"output_schema":  func(_ *TaskSpec, ts []Tool) { ts[1].OutputSchema = json.RawMessage(`{"type":"object"}`) },
		"output_removed": func(_ *TaskSpec, ts []Tool) { ts[1].OutputSchema = nil },
	} {
		t.Run(name, func(t *testing.T) {
			s, ts := spec, slices.Clone(tools)
			edit(&s, ts)
			if _, err := PlanTask(s, ts); !errors.Is(err, ErrTaskContract) {
				t.Fatalf("accepted changed task contract: %v", err)
			}
		})
	}
	// The digest must cover an unselected branch as well.
	spec.Contract = ""
	spec.Source = `false ? call("unused__lookup", {}) : ` + spec.Source
	spec.Contract, err = PlanTask(spec, reordered)
	if err != nil {
		t.Fatal(err)
	}
	reordered[2].Description = "changed"
	if _, err := PlanTask(spec, reordered); !errors.Is(err, ErrTaskContract) {
		t.Fatalf("unselected dependency was not pinned: %v", err)
	}
}

func TestTaskChecksBothProgramsBeforeDispatch(t *testing.T) {
	dispatch := func(context.Context, string, map[string]any) (any, error) {
		t.Fatal("dispatched before checking both programs")
		return nil, nil
	}
	for name, edit := range map[string]func(*TaskSpec, []Tool){
		"no_work_read":         func(s *TaskSpec, _ []Tool) { s.Source = "42" },
		"no_verification_read": func(s *TaskSpec, _ []Tool) { s.Verify = "true" },
		"unsupported_verifier": func(s *TaskSpec, _ []Tool) { s.Verify = `[call("archive__detail", {})]` },
		"unavailable":          func(s *TaskSpec, _ []Tool) { s.Verify = `true || call("private__secret", {})` },
		"dynamic":              func(s *TaskSpec, _ []Tool) { s.Verify = `call(input.value, {})` },
		"invalid":              func(s *TaskSpec, _ []Tool) { s.Verify = `call("secret"` },
		"input":                func(s *TaskSpec, _ []Tool) { s.Input = strings.Repeat("x", maxJSON) },
		"no_room_for_verifier": func(s *TaskSpec, _ []Tool) { s.Input = strings.Repeat("x", maxJSON-2) },
		"duplicate":            func(_ *TaskSpec, ts []Tool) { ts[1].Name = ts[0].Name },
		"missing_schema":       func(_ *TaskSpec, ts []Tool) { ts[0].InputSchema = nil },
		"invalid_schema":       func(_ *TaskSpec, ts []Tool) { ts[1].OutputSchema = json.RawMessage(`{"type":"object"}{}`) },
		"ambiguous_schema":     func(_ *TaskSpec, ts []Tool) { ts[1].OutputSchema = json.RawMessage(`{"type":"null","type":"object"}`) },
		"stale":                func(s *TaskSpec, _ []Tool) { s.Contract = strings.Repeat("a", 64) },
		"no_reserve":           func(s *TaskSpec, _ []Tool) { s.VerifyCalls = 0 },
		"no_work_allowance":    func(s *TaskSpec, _ []Tool) { s.VerifyCalls = s.MaxCalls },
	} {
		t.Run(name, func(t *testing.T) {
			spec, tools := taskFixture()
			edit(&spec, tools)
			if out, ok, err := ExecuteTask(t.Context(), spec, tools, dispatch, dispatch); err == nil || ok || out != nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("expected safe refusal, got %#v %v %v", out, ok, err)
			}
		})
	}
}

func TestTaskRequiresFreshEvidence(t *testing.T) {
	spec, tools := taskFixture()
	var calls []string
	invoke := func(want, result string) Invoke {
		return func(_ context.Context, name string, args map[string]any) (any, error) {
			if want != name || args["id"] != int64(9007199254740993) {
				t.Fatalf("wrong tool or input: %q %#v", name, args)
			}
			calls = append(calls, name)
			return map[string]any{"value": result}, nil
		}
	}
	for _, current := range []string{"verified", "different"} {
		calls = nil
		out, ok, err := ExecuteTask(t.Context(), spec, tools, invoke(lookup, "verified"), invoke("archive__detail", current))
		if err != nil || ok != (current == "verified") || out != "verified" || !slices.Equal(calls, []string{lookup, "archive__detail"}) {
			t.Fatalf("current=%q got %#v %v %v, calls %v", current, out, ok, err, calls)
		}
	}
	for _, expr := range []string{
		`true || call("archive__detail", {})`,
		`cel.bind(x, call("archive__detail", {}), true)`,
		`call("archive__detail", {"id": input.input.id}).value`,
	} {
		spec.Verify = expr
		if out, ok, err := ExecuteTask(t.Context(), spec, tools, invoke(lookup, "verified"), invoke("archive__detail", "true")); err == nil || ok || out != nil {
			t.Fatalf("missing evidence produced a verdict: %#v %v %v", out, ok, err)
		}
	}
}

func TestTaskPhaseLimitsAndFailures(t *testing.T) {
	t.Run("cancel_after_first_read", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		spec, tools := taskFixture()
		work := func(context.Context, string, map[string]any) (any, error) {
			cancel()
			return map[string]any{"value": "ok"}, nil
		}
		verify := func(context.Context, string, map[string]any) (any, error) {
			t.Fatal("started verification after cancellation")
			return nil, nil
		}
		if out, ok, err := ExecuteTask(ctx, spec, tools, work, verify); !errors.Is(err, context.Canceled) || out != nil || ok {
			t.Fatalf("unexpected canceled outcome: %#v %v %v", out, ok, err)
		}
	})
	denied := errors.New("budget refused")
	for _, tc := range []struct {
		name, source, verify string
		work, check          int
		refuse               string
	}{
		{"work_limit", `[1,2,3].map(x, call("primary__lookup", {}))`, "", 2, 0, ""},
		{"verify_limit", "", `[1,2].map(x, call("archive__detail", {})).size() == 2`, 1, 1, ""},
		{"work_no_read", `false && call("primary__lookup", {})`, "", 0, 0, ""},
		{"masked_work", `call("primary__lookup", {}) || true`, "", 1, 0, "work"},
		{"masked_verify", "", `call("archive__detail", {}) || true`, 1, 1, "verify"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ts := taskFixture()
			if tc.source != "" {
				s.Source = tc.source
			}
			if tc.verify != "" {
				s.Verify = tc.verify
			}
			count := map[string]int{}
			invoke := func(phase string) Invoke {
				return func(context.Context, string, map[string]any) (any, error) {
					count[phase]++
					if tc.refuse == phase {
						return nil, denied
					}
					return map[string]string{"value": "ok"}, nil
				}
			}
			out, ok, err := ExecuteTask(t.Context(), s, ts, invoke("work"), invoke("verify"))
			if err == nil || ok || out != nil || count["work"] != tc.work || count["verify"] != tc.check || errors.Is(err, denied) != (tc.refuse != "") {
				t.Fatalf("unexpected verdict or dispatches: %#v %v %v %v", out, ok, err, count)
			}
		})
	}
}
