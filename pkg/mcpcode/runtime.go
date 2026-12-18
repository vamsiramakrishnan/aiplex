package mcpcode

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"cel.dev/cel-go/ext"
	"cel.dev/cel-go/interpreter"
)

// Invoke dispatches one request through the caller's access point. It must
// honor ctx, enforce the current policy and return only caller-safe errors.
type Invoke func(ctx context.Context, name string, args map[string]any) (any, error)

// MaxCalls is the absolute dispatch limit for a single program.
const MaxCalls = 32

// Execute evaluates one CEL expression. The only external operation is
// call("connection__tool", args). A failed invocation invalidates the entire
// result, even when a CEL boolean operator could otherwise suppress the error.
// Already dispatched operations are never rolled back or retried.
func Execute(ctx context.Context, source string, input any, tools []string, maxCalls int, invoke Invoke) (any, error) {
	if maxCalls < 1 || maxCalls > MaxCalls || invoke == nil {
		return nil, fmt.Errorf("code mode requires an invoker and a call limit from 1 to %d", MaxCalls)
	}
	if len(source) > 8192 || !utf8.ValidString(source) || strings.TrimSpace(source) == "" {
		return nil, errors.New("provide a UTF-8 CEL expression of 1–8192 bytes")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := jsonData(input)
	if err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	run := &execution{ctx: ctx, cancel: cancel, invoke: invoke, remaining: maxCalls, allowed: make(map[string]bool, len(tools))}
	for _, name := range tools {
		if name != "" {
			run.allowed[name] = true
		}
	}
	program, err := run.compile(source)
	if err != nil {
		return nil, err
	}
	return run.evaluate(program, data)
}

func (run *execution) evaluate(program cel.Program, data any) (any, error) {
	out, _, err := program.ContextEval(run.ctx, map[string]any{"input": data})
	switch {
	case run.failed != nil:
		return nil, run.failed
	case run.ctx.Err() != nil:
		return nil, run.ctx.Err()
	case err != nil:
		// CEL diagnostics can include data from a response or from input.
		var stopped interpreter.EvalCancelledError
		if errors.As(err, &stopped) {
			return nil, errors.New("CEL evaluation limit exceeded: reduce the input or number of iterations")
		}
		return nil, errors.New("CEL evaluation failed: check field names and argument types")
	}
	return jsonResult(out)
}

type execution struct {
	ctx        context.Context
	cancel     context.CancelFunc
	invoke     Invoke
	remaining  int
	allowed    map[string]bool
	failed     error
	referenced map[string]bool // optional dependency set collected during preflight
	verifier   bool
}

func (run *execution) compile(source string) (cel.Program, error) {
	env, err := cel.NewEnv(
		cel.ParserRecursionLimit(64), cel.ParserErrorRecoveryLimit(2), cel.ExpressionNodeLimit(1024),
		cel.ASTValidators(cel.ValidateComprehensionNestingLimit(3), cel.ValidateBindNestingLimit(12)),
		cel.ClearMacros(), cel.Macros(listMacros()...), ext.Bindings(ext.BindingsVersion(0)),
		cel.Variable("input", cel.DynType),
		cel.Function("@items", cel.Overload("items", []*cel.Type{cel.ListType(cel.DynType)}, cel.ListType(cel.DynType),
			cel.UnaryBinding(func(v ref.Val) ref.Val {
				if _, ok := v.(traits.Lister); !ok {
					return run.fail(errors.New("CEL iteration requires a list"))
				}
				return v
			}))),
		// Validate the dynamic second argument in the binding so a wrong
		// type cannot skip the binding and be masked by CEL's || or &&.
		cel.Function("call", cel.Overload("mcp_call", []*cel.Type{cel.StringType, cel.DynType}, cel.DynType,
			cel.OverloadIsNonStrict(), cel.BinaryBinding(run.call))),
	)
	if err != nil {
		return nil, errors.New("cannot initialize CEL")
	}
	checked, issues := env.Compile(source)
	if issues != nil && issues.Err() != nil {
		issue := issues.Errors()[0]
		return nil, fmt.Errorf("invalid CEL at line %d, column %d: check syntax, types and call(\"connection__tool\", {...})", issue.Location.Line(), issue.Location.Column()+1)
	}
	if kind := checked.OutputType().Kind(); run.verifier && kind != types.BoolKind && kind != types.DynKind {
		return nil, errors.New("verification must return a boolean")
	}
	// Check every branch, including unused bindings and short-circuited code.
	tree := checked.NativeRep()
	ast.PreOrderVisit(tree.Expr(), ast.NewExprVisitor(func(e ast.Expr) {
		if err != nil {
			return
		}
		err = run.validate(tree, e)
		if err != nil {
			loc := tree.SourceInfo().GetStartLocation(e.ID())
			err = fmt.Errorf("line %d, column %d: %w", loc.Line(), loc.Column()+1, err)
		}
	}))
	if err != nil {
		return nil, err
	}
	// CEL measures aggregate elements, not bytes. Count each string byte as
	// an element, and cap encoded JSON separately at every I/O boundary.
	sizer := types.NewSizeCalculator(types.SizeCalculatorMaxDepth(64),
		types.SizeCalculatorMaxTraversal(1<<16), types.SizeCalculatorStringUnitLength(1))
	program, err := env.Program(checked, cel.CostLimit(100000), cel.InterruptCheckFrequency(16),
		cel.MemoryTracking(types.MemoryTrackerSizeCalculator(sizer)), cel.MemoryLimit(1<<20))
	if err != nil {
		return nil, errors.New("cannot plan CEL expression")
	}
	return program, nil
}

func literal(e ast.Expr) (string, bool) {
	if e.Kind() != ast.LiteralKind {
		return "", false
	}
	value, ok := e.AsLiteral().(types.String)
	return string(value), ok
}

func (run *execution) validate(tree *ast.AST, e ast.Expr) error {
	switch e.Kind() {
	case ast.MapKind:
		// CEL silently keeps the last value of a duplicate key. A tool
		// payload must not change between review and dispatch.
		seen := make(map[string]bool)
		for _, entry := range e.AsMap().Entries() {
			key, ok := literal(entry.AsMapEntry().Key())
			if !ok || seen[key] {
				return errors.New("object keys must be distinct string literals")
			}
			seen[key] = true
		}
	case ast.CallKind:
		call := e.AsCall()
		switch strings.TrimPrefix(call.FunctionName(), ".") {
		case "call":
			args := call.Args()
			name, ok := literal(args[0])
			if !ok {
				return errors.New("call requires a literal tool name")
			}
			if !run.allowed[name] {
				return errors.New("tool is unavailable: search for its exact name in the current catalog")
			}
			if run.referenced != nil {
				run.referenced[name] = true
			}
			if kind := tree.GetType(args[1].ID()).Kind(); kind != types.MapKind && kind != types.DynKind {
				return errors.New("tool arguments must be an object")
			}
		case "timestamp", "duration", "matches":
			return errors.New("code mode does not support time or regular expression functions")
		}
	}
	return nil
}

// Restrict iteration to ordered arrays. Iterating JSON object keys could
// otherwise change dispatch order and which calls consume the budget.
func listMacros() []cel.Macro {
	macros := []cel.Macro{cel.HasMacro}
	for _, m := range cel.StandardMacros {
		if m.IsReceiverStyle() {
			macros = append(macros, cel.ReceiverMacro(m.Function(), m.ArgCount(),
				func(eh cel.MacroExprFactory, target ast.Expr, args []ast.Expr) (ast.Expr, *cel.Error) {
					return m.Expander()(eh, eh.NewCall("@items", target), args)
				}))
		}
	}
	return macros
}

func (run *execution) fail(err error) ref.Val {
	if run.failed == nil {
		run.failed = err
		run.cancel()
	}
	return types.NewErr("invocation aborted")
}

func (run *execution) call(tool, args ref.Val) ref.Val {
	if err := run.ctx.Err(); err != nil {
		return run.fail(err)
	}
	if run.remaining == 0 {
		return run.fail(errors.New("program call limit reached"))
	}
	name, ok := tool.(types.String)
	if !ok || !run.allowed[string(name)] {
		return run.fail(errors.New("tool unavailable"))
	}
	raw, err := jsonResult(args)
	if err != nil {
		return run.fail(fmt.Errorf("tool arguments: %w", err))
	}
	payload, ok := raw.(map[string]any)
	if !ok {
		return run.fail(errors.New("tool arguments must be an object"))
	}
	if err := run.ctx.Err(); err != nil {
		return run.fail(err)
	}
	run.remaining--
	resp, err := run.invoke(run.ctx, string(name), payload)
	if err != nil {
		return run.fail(err)
	}
	result, err := jsonData(resp)
	if err != nil {
		return run.fail(fmt.Errorf("tool response: %w", err))
	}
	return types.DefaultTypeAdapter.NativeToValue(result)
}
