package toolpolicy

import (
	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
)

// The helper functions are pure: no network, no clock, no files. Every one of
// them refuses (returns an error, which denies the call) rather than guessing
// when its input is out of bounds or ambiguous.

const maxHelperList = 256

func stringArg(v ref.Val, name string) (string, ref.Val) {
	s, ok := v.Value().(string)
	if !ok {
		return "", types.NewErr("%s: string argument required", name)
	}
	if len(s) > MaxHelperString {
		return "", types.NewErr("%s: string is longer than %d bytes", name, MaxHelperString)
	}
	return s, nil
}

func lowerBinding(v ref.Val) ref.Val {
	s, ok := v.Value().(string)
	if !ok {
		return types.NewErr("lower: string argument required")
	}
	out, err := accesspolicy.Lower(s)
	if err != nil {
		return types.NewErr("%v", err)
	}
	return types.String(out)
}

func pathUnderBinding(p, root ref.Val) ref.Val {
	a, ok1 := p.Value().(string)
	b, ok2 := root.Value().(string)
	if !ok1 || !ok2 {
		return types.NewErr("path_under: string arguments required")
	}
	under, err := accesspolicy.PathUnder(a, b)
	if err != nil {
		return types.NewErr("%s", err.Error())
	}
	return types.Bool(under)
}

func urlHostBinding(v ref.Val) ref.Val {
	s, ok := v.Value().(string)
	if !ok {
		return types.NewErr("url_host: string argument required")
	}
	host, err := accesspolicy.URLHost(s)
	if err != nil {
		return types.NewErr("%s", err.Error())
	}
	return types.String(host)
}

func anyInBinding(a, b ref.Val) ref.Val {
	left, ok1 := a.(traits.Lister)
	right, ok2 := b.(traits.Lister)
	if !ok1 || !ok2 {
		return types.NewErr("any_in: list arguments required")
	}
	if n, _ := left.Size().(types.Int); n > maxHelperList {
		return types.NewErr("any_in: lists are bounded to %d entries", maxHelperList)
	}
	if n, _ := right.Size().(types.Int); n > maxHelperList {
		return types.NewErr("any_in: lists are bounded to %d entries", maxHelperList)
	}
	for i := left.Iterator(); i.HasNext() == types.True; {
		item := i.Next()
		for j := right.Iterator(); j.HasNext() == types.True; {
			if item.Equal(j.Next()) == types.True {
				return types.True
			}
		}
	}
	return types.False
}

func tierAtLeastBinding(actual, required ref.Val) ref.Val {
	aStr, e1 := stringArg(actual, "tier_at_least")
	if e1 != nil {
		return e1
	}
	rStr, e2 := stringArg(required, "tier_at_least")
	if e2 != nil {
		return e2
	}
	aRank, okA := accesspolicy.PolicyTierRank(aStr)
	rRank, okR := accesspolicy.PolicyTierRank(rStr)
	if !okA || !okR || rRank < 0 {
		return types.NewErr("tier_at_least: invalid trust tier")
	}
	if aRank < 0 {
		return types.False
	}
	return types.Bool(accesspolicy.TierAtLeast(aStr, rStr))
}

// functions returns the environment options that declare the helpers. The
// standard matches (RE2) is kept; inspect requires its pattern to be a string
// literal of at most MaxPatternBytes.
func functions() []cel.EnvOption {
	str, dyn := cel.StringType, cel.DynType
	return []cel.EnvOption{
		cel.Function("lower", cel.Overload("lower_string", []*cel.Type{str}, str, cel.UnaryBinding(lowerBinding))),
		cel.Function("path_under", cel.Overload("path_under_string_string", []*cel.Type{str, str}, cel.BoolType, cel.BinaryBinding(pathUnderBinding))),
		cel.Function("url_host", cel.Overload("url_host_string", []*cel.Type{str}, str, cel.UnaryBinding(urlHostBinding))),
		cel.Function("any_in", cel.Overload("any_in_list_list", []*cel.Type{cel.ListType(dyn), cel.ListType(dyn)}, cel.BoolType, cel.BinaryBinding(anyInBinding))),
		cel.Function("tier_at_least", cel.Overload("tier_at_least_string_string", []*cel.Type{str, str}, cel.BoolType, cel.BinaryBinding(tierAtLeastBinding))),
		accesspolicy.InGroupFunction(),
	}
}
