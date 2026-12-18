package mcpcode

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

const lookup = "primary__lookup"

func TestProgramComposition(t *testing.T) {
	var calls []string
	input := map[string]any{"id": json.Number("9007199254740993")}
	out, err := Execute(t.Context(), `cel.bind(first, call("primary__lookup", {"id": input.id}),
	  {"first": first.content[0].text, "detail": first.items.filter(x, x.active).map(x,
	    call("archive__detail", {"id": x.id}).content[0].text)})`,
		input, []string{lookup, "archive__detail"}, 2,
		func(ctx context.Context, name string, args map[string]any) (any, error) {
			calls = append(calls, name)
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 30*time.Second {
				t.Fatal("missing evaluation deadline")
			}
			if name == lookup {
				if args["id"] != int64(9007199254740993) {
					t.Fatalf("lost precision: %#v", args)
				}
				return map[string]any{
					"content": []map[string]string{{"text": "ok"}},
					"items":   []map[string]any{{"active": false}, {"active": true, "id": int64(math.MaxInt64)}},
				}, nil
			}
			if args["id"] != int64(math.MaxInt64) {
				t.Fatalf("lost precision in tool result: %#v", args)
			}
			return map[string]any{"content": []any{map[string]any{"text": "detail"}}}, nil
		})
	if err != nil || !reflect.DeepEqual(calls, []string{lookup, "archive__detail"}) ||
		!reflect.DeepEqual(out, map[string]any{"first": "ok", "detail": []any{"detail"}}) {
		t.Fatalf("output=%#v calls=%v error=%v", out, calls, err)
	}
}

func TestProgramPreflight(t *testing.T) {
	for _, source := range []string{
		`call("primary__lookup", {}) == null ? 1 : call("private__secret", {})`,
		`cel.bind(x, call("private__secret", {}), call("primary__lookup", {}))`,
		`call("primary__lookup", {}) == null ? 1 : call(input.secret, {})`,
		`call("primary__lookup", {}) == null ? 1 : .call(input.secret, {})`,
		`call("primary__lookup", {}) == null ? 1 : call("primary__" + "lookup", {})`,
		`call("primary__lookup", {}) == null ? 1 : call(1, {})`,
		`call("primary__lookup", {}) == null ? 1 : missing_identifier_secret`,
		`call("primary__lookup", {"secret": 1}`,
		`call("primary__lookup", {"a": 1, "a": 2})`,
		`call("primary__lookup", {input.secret: 1})`,
		`call("primary__lookup", {}) == null ? 1 : call("primary__lookup", false)`,
		`call("primary__lookup", {"x": "a".matches("a")})`,
		`call("primary__lookup", {"value":timestamp("2026-01-01T00:00:00Z")})`,
		`input.map(k, call("primary__lookup", {"key": k}))`,
		`[1].map(a,[2].map(b,[3].map(c,[4].map(d,call("primary__lookup", {})))))`,
		strings.Repeat("1+", 4096) + "1",
		strings.Repeat("1+", 800) + "1",
	} {
		_, err := Execute(t.Context(), source, map[string]any{"secret": lookup}, []string{lookup}, 3, func(context.Context, string, map[string]any) (any, error) {
			t.Fatalf("unexpected dispatch: %s", source)
			return nil, nil
		})
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("expected safe error for %.140s, got %v", source, err)
		}
	}
}

func TestProgramStopsAfterFailure(t *testing.T) {
	denied := errors.New("quota exhausted")
	for _, source := range []string{
		`call("primary__lookup", {}) || true`,
		`call("primary__lookup", {}) || call("primary__lookup", {})`,
		`[1,2,3].map(x,call("primary__lookup",{"x":x}))`,
		`[1,2,3].exists(x,call("primary__lookup", {"x":x}) || x == 2)`,
		`call("primary__lookup", {"nested":call("primary__lookup", {})})`,
	} {
		calls := 0
		out, err := Execute(t.Context(), source, nil, []string{lookup}, 3, func(context.Context, string, map[string]any) (any, error) {
			calls++
			return nil, denied
		})
		if out != nil || !errors.Is(err, denied) || calls != 1 {
			t.Errorf("%s: output=%v err=%v calls=%d", source, out, err, calls)
		}
	}
}

func TestProgramCallLimit(t *testing.T) {
	for _, limit := range []int{-1, 0, 2, 33} {
		calls := 0
		out, err := Execute(t.Context(), `[1,2,3].map(x, call("primary__lookup", {"x":x}))`, nil, []string{lookup}, limit, func(_ context.Context, _ string, args map[string]any) (any, error) {
			calls++
			return args["x"], nil
		})
		want := 0
		if limit == 2 {
			want = 2
		}
		if err == nil || out != nil || calls != want {
			t.Fatalf("limit %d: output=%v err=%v calls=%d", limit, out, err, calls)
		}
	}
}

func TestProgramInvalidBoundaries(t *testing.T) {
	var deep any
	for range 35 {
		deep = []any{deep}
	}
	large := strings.Repeat("x", maxJSON)
	for _, v := range []any{large, deep, json.Number("9223372036854775808"), math.Inf(1), json.Number("1e500"), json.Number("1e-500"), json.Number("9007199254740993e0")} {
		calls := 0
		f := func(context.Context, string, map[string]any) (any, error) { calls++; return v, nil }
		_, err := Execute(t.Context(), `call("primary__lookup", {})`, v, []string{lookup}, 2, f)
		if err == nil || calls != 0 {
			t.Errorf("accepted invalid input %T", v)
		}
		_, err = Execute(t.Context(), `call("primary__lookup", {}) || true`, nil, []string{lookup}, 2, f)
		if err == nil || calls != 1 {
			t.Errorf("accepted invalid result %T (%d calls)", v, calls)
		}
	}
	for _, source := range []string{
		`{"x":input+input}`, `call("primary__lookup", {"x":input+input})`, `call("primary__lookup", {"x": b"abc"})`,
		`call("primary__lookup", {"x":input.secret}) || true`, `call("primary__lookup", {"x":{3:true}})`,
		`input.secret`, `1.0 / 0.0`, `b"x"`, `18446744073709551615u`, `9007199254740993.0`,
		`call("primary__lookup", input) || true`,
	} {
		out, err := Execute(t.Context(), source, large[:len(large)/2], []string{lookup}, 1, func(context.Context, string, map[string]any) (any, error) {
			t.Fatalf("malformed arguments passed to callback: %s", source)
			return nil, nil
		})
		if err == nil || out != nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("expected safe refusal for %s, err=%v", source, err)
		}
	}
}

func TestProgramResourceLimits(t *testing.T) {
	in := make([]int, 1000)
	for _, source := range []string{
		`input.map(x,input.map(y,x+y))`,
		`input.map(x,input)`,
		`input.map(x,[input,input]).size()`,
	} {
		_, err := Execute(t.Context(), source, in, nil, 1, func(context.Context, string, map[string]any) (any, error) { return nil, nil })
		if err == nil {
			t.Errorf("did not limit %s", source)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Execute(ctx, `call("primary__lookup", {})`, nil, []string{lookup}, 1, func(context.Context, string, map[string]any) (any, error) {
		t.Fatal("cancelled program dispatched")
		return nil, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestProgramIntermediateGrowth(t *testing.T) {
	// The result and arguments are tiny. Excessive intermediate values
	// must stop evaluation before a caller can consume them.
	const source = `cel.bind(a, input + input, cel.bind(b, a + a, cel.bind(c, b + b,
		cel.bind(d, c + c, cel.bind(e, d + d, cel.bind(f, e + e,
		call("primary__lookup", {"size": f.size()})))))))`
	for _, input := range []any{"x", []string{"x"}} {
		calls := 0
		invoke := func(_ context.Context, _ string, args map[string]any) (any, error) {
			calls++
			return args["size"], nil
		}
		out, err := Execute(t.Context(), source, input, []string{lookup}, 1, invoke)
		if err != nil || out != int64(64) || calls != 1 {
			t.Fatalf("small %T: output=%v calls=%d error=%v", input, out, calls, err)
		}
		large := strings.Repeat("x", 32<<10)
		if _, ok := input.(string); ok {
			input = large
		} else {
			input = []string{large}
		}
		out, err = Execute(t.Context(), source, input, []string{lookup}, 1, invoke)
		if err == nil || out != nil || calls != 1 {
			t.Fatalf("amplified %T: output=%v calls=%d error=%v", input, out, calls, err)
		}
	}
}

func TestProgramJSONPreflight(t *testing.T) {
	var shared any = strings.Repeat("x", 1<<10)
	for range 12 {
		shared = []any{shared, shared}
	}
	cycle := map[string]any{}
	cycle["self"] = cycle
	for _, data := range []any{cycle, shared, json.RawMessage(strings.Repeat(" ", maxJSON) + "1"),
		map[string]any{"invalid": "\xff"}, math.MaxFloat64} {
		left := maxJSON
		if boundedData(reflect.ValueOf(data), 0, &left) {
			t.Fatalf("accepted %T before encoding", data)
		}
		if _, err := jsonData(data); !errors.Is(err, errJSON) {
			t.Fatalf("expected JSON error for %T, got %v", data, err)
		}
	}
	for _, v := range []any{strings.Repeat("x", maxJSON-2), json.RawMessage(`{"id":9007199254740993}`)} {
		if _, err := jsonData(v); err != nil {
			t.Fatalf("valid %T: %v", v, err)
		}
	}
}

func TestProgramJSONAndLazyBinding(t *testing.T) {
	calls := 0
	out, err := Execute(t.Context(),
		`cel.bind(unused, call("primary__lookup", {}), cel.bind(active, call("primary__lookup", input), [active, active]))`,
		map[string]any{"list": []any{nil, "hello", 3.5, int64(-1), true, map[string]any{}, []any{}}}, []string{lookup}, 1,
		func(_ context.Context, _ string, args map[string]any) (any, error) {
			calls++
			return args["list"], nil
		})
	want := []any{nil, "hello", 3.5, int64(-1), true, map[string]any{}, []any{}}
	if err != nil || calls != 1 || !reflect.DeepEqual(out, []any{want, want}) {
		t.Fatalf("result=%#v err=%v calls=%d", out, err, calls)
	}
}

func TestProgramCancelledDuringDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	out, err := Execute(ctx, `[1,2].map(x, call("primary__lookup", {}))`, nil, []string{lookup}, 2,
		func(context.Context, string, map[string]any) (any, error) {
			calls++
			cancel()
			return true, nil
		})
	if !errors.Is(err, context.Canceled) || calls != 1 || out != nil {
		t.Fatalf("out=%v err=%v calls=%d", out, err, calls)
	}
}

func FuzzProgramDispatch(f *testing.F) {
	for _, src := range []string{`call("primary__lookup", {})`, `call(input.name, {})`, `call("unknown", {})`, `[1,2,3].map(id, call("primary__lookup", {"id":id}))`, `cel.bind(x,1,x+1)`, `call()`, `{`, ""} {
		f.Add(src)
	}
	f.Fuzz(func(t *testing.T, src string) {
		calls := 0
		_, _ = Execute(t.Context(), src, map[string]any{"name": lookup}, []string{lookup}, 2,
			func(_ context.Context, name string, args map[string]any) (any, error) {
				calls++
				if calls > 2 || name != lookup || args == nil {
					t.Fatalf("invalid dispatch %d (%s)", calls, name)
				}
				return args, nil
			})
	})
}
