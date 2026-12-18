package mcpcode

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"cel.dev/cel-go/cel"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

// ErrTaskContract means the reviewed procedure or a dependency changed.
var ErrTaskContract = errors.New("task contract changed: review the plan before running again")

// CanonicalSchema sorts object keys without rounding large enum values.
// A repeated key or trailing data cannot change a reviewed descriptor.
func CanonicalSchema(raw json.RawMessage) json.RawMessage {
	var obj map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if toolexec.ValidateStrictJSON(raw) != nil || d.Decode(&obj) != nil || obj["type"] != "object" {
		return nil
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	return data
}

type taskPhase struct {
	run     *execution
	program cel.Program
}

type taskPlan struct {
	work, verify taskPhase
	input        any
	contract     string
}

// PlanTask checks both programs without invoking tools. The pin is portable
// across input values and identities. It grants no authority to run either.
func PlanTask(spec TaskSpec, tools []Tool) (string, error) {
	plan, err := prepareTask(spec, tools)
	if err != nil {
		return "", err
	}
	return plan.contract, nil
}

func prepareTask(spec TaskSpec, tools []Tool) (*taskPlan, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	// Check the smallest possible verification envelope before spending
	// anything. After work completes, check it again with the actual result.
	data, err := jsonData(map[string]any{"input": spec.Input, "value": 0})
	if err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	allowed := make(map[string]bool, len(tools))
	for _, t := range tools {
		if t.Name == "" || allowed[t.Name] {
			return nil, errors.New("missing or ambiguous task tool")
		}
		allowed[t.Name] = true
	}
	plan := &taskPlan{input: data.(map[string]any)["input"]}
	plan.work, err = compilePhase(spec.Source, allowed, false)
	if err != nil {
		return nil, fmt.Errorf("work: %w", err)
	}
	plan.verify, err = compilePhase(spec.Verify, allowed, true)
	if err != nil {
		return nil, fmt.Errorf("verify: %w", err)
	}
	plan.contract, err = plan.digest(spec, tools)
	if err != nil {
		return nil, err
	}
	if spec.Contract != "" && spec.Contract != plan.contract {
		return nil, ErrTaskContract
	}
	return plan, nil
}

func compilePhase(source string, allowed map[string]bool, verifier bool) (taskPhase, error) {
	run := &execution{allowed: allowed, referenced: make(map[string]bool), verifier: verifier}
	program, err := run.compile(source)
	if err != nil {
		return taskPhase{}, err
	}
	if len(run.referenced) == 0 {
		return taskPhase{}, errors.New("a task phase must read at least one tool")
	}
	return taskPhase{run, program}, nil
}

// Pin all literal references, including branches not taken by this input.
// Catalog order and unrelated additions must not invalidate a reviewed task.
func (p *taskPlan) digest(spec TaskSpec, tools []Tool) (string, error) {
	var dependencies []Tool
	for _, t := range tools {
		if !p.work.run.referenced[t.Name] && !p.verify.run.referenced[t.Name] {
			continue
		}
		t.InputSchema = CanonicalSchema(t.InputSchema)
		if t.InputSchema == nil {
			return "", errors.New("invalid task tool input schema")
		}
		if t.OutputSchema != nil {
			t.OutputSchema = CanonicalSchema(t.OutputSchema)
			if t.OutputSchema == nil {
				return "", errors.New("invalid task tool output schema")
			}
		}
		dependencies = append(dependencies, t)
	}
	slices.SortFunc(dependencies, func(a, b Tool) int { return cmp.Compare(a.Name, b.Name) })
	spec.Input, spec.Contract = nil, ""
	raw, err := json.Marshal([]any{"aiplex/mcp-task/v1", spec, dependencies})
	if err != nil {
		return "", errors.New("cannot encode task contract")
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// ExecuteTask checks both phases before any dispatch. Only a completed
// verification can yield a verdict. A false verdict differs from missing
// evidence, which returns an error and no value.
func ExecuteTask(ctx context.Context, spec TaskSpec, tools []Tool, work, verify Invoke) (any, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if work == nil || verify == nil {
		return nil, false, errors.New("task requires both work and verification invokers")
	}
	plan, err := prepareTask(spec, tools)
	if err != nil {
		return nil, false, err
	}
	value, err := plan.work.execute(ctx, plan.input, spec.MaxCalls-spec.VerifyCalls, work)
	if err != nil {
		return nil, false, fmt.Errorf("work: %w", err)
	}
	data, err := jsonData(map[string]any{"input": plan.input, "value": value})
	if err != nil {
		return nil, false, fmt.Errorf("verification input: %w", err)
	}
	verdict, err := plan.verify.execute(ctx, data, spec.VerifyCalls, verify)
	if err != nil {
		return nil, false, fmt.Errorf("verify: %w", err)
	}
	passed, ok := verdict.(bool)
	if !ok {
		return nil, false, errors.New("verification must return a boolean")
	}
	return value, passed, nil
}

func (phase taskPhase) execute(ctx context.Context, input any, limit int, invoke Invoke) (any, error) {
	run := phase.run
	run.ctx, run.cancel = context.WithTimeout(ctx, 30*time.Second)
	defer run.cancel()
	run.remaining, run.invoke = limit, invoke
	out, err := run.evaluate(phase.program, input)
	if err != nil {
		return nil, err
	}
	if run.remaining == limit {
		return nil, errors.New("task phase completed without reading evidence")
	}
	return out, nil
}
