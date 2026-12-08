package accesspolicy

import (
	"fmt"
	"net/url"
	"path"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
)

// Lower normalizes s to lowercase after enforcing MaxHelperString bounds.
func Lower(s string) (string, error) {
	if len(s) > MaxHelperString {
		return "", fmt.Errorf("string length %d exceeds max %d", len(s), MaxHelperString)
	}
	return strings.ToLower(s), nil
}

// PathUnder reports whether rawPath, after lexical normalization (".", ".." and
// repeated separators are resolved), is prefix or lies below it. Both must be
// absolute paths of at most 4096 bytes with no NUL bytes or backslashes.
func PathUnder(rawPath, prefix string) (bool, error) {
	for _, s := range []string{rawPath, prefix} {
		if len(s) > 4096 || strings.ContainsAny(s, "\x00\\") {
			return false, fmt.Errorf("path_under: path is too long or contains a NUL or backslash")
		}
		if !strings.HasPrefix(s, "/") {
			return false, fmt.Errorf("path_under: absolute paths are required")
		}
	}
	cleanedPath := path.Clean(rawPath)
	cleanedPrefix := path.Clean(prefix)
	if cleanedPrefix == "/" {
		return true, nil
	}
	return cleanedPath == cleanedPrefix || strings.HasPrefix(cleanedPath, cleanedPrefix+"/"), nil
}

// URLHost extracts the lowercased, trailing-dot-trimmed hostname from a strictly
// parsed http or https URL without credentials, control chars, or percent-encoded hosts.
func URLHost(rawURL string) (string, error) {
	if len(rawURL) == 0 || len(rawURL) > 2048 {
		return "", fmt.Errorf("url_host: url is empty or too long")
	}
	for _, c := range rawURL {
		if c <= 0x20 || c == 0x7f || c == '\\' || c > 0x7e {
			return "", fmt.Errorf("url_host: url contains a control, space, backslash or non-ASCII character")
		}
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Opaque != "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("url_host: not a plain http or https URL")
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(u.Host, "%") {
		return "", fmt.Errorf("url_host: url has no usable host")
	}
	return strings.TrimSuffix(strings.ToLower(host), "."), nil
}

// PolicyTierRank returns AIPlex's canonical total order for trust tiers:
// quarantined (-1) < unverified (0) < emerging (1) < trusted (2) < verified (3).
func PolicyTierRank(tier string) (int, bool) {
	switch tier {
	case "quarantined":
		return -1, true
	case "unverified":
		return 0, true
	case "emerging":
		return 1, true
	case "trusted":
		return 2, true
	case "verified":
		return 3, true
	default:
		return 0, false
	}
}

// TierAtLeast reports whether tier satisfies minTier. Quarantined and unknown tiers always return false.
func TierAtLeast(tier, minTier string) bool {
	tr, ok1 := PolicyTierRank(tier)
	mr, ok2 := PolicyTierRank(minTier)
	if !ok1 || !ok2 {
		return false
	}
	if tr < 0 || mr < 0 {
		return false
	}
	return tr >= mr
}

// AnyIn reports whether any string in values equals any string in candidates.
func AnyIn(values, candidates []string) bool {
	if len(values) == 0 || len(candidates) == 0 {
		return false
	}
	set := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		set[c] = struct{}{}
	}
	for _, v := range values {
		if _, ok := set[v]; ok {
			return true
		}
	}
	return false
}

// GlobMatch performs iterative wildcard matching supporting '*' and '?' without regex backtracking.
func GlobMatch(pattern, value string) bool {
	if pattern == "*" {
		return true
	}
	if !strings.ContainsAny(pattern, "*?") {
		return pattern == value
	}
	p := []rune(pattern)
	v := []rune(value)
	pi, vi := 0, 0
	starIdx, matchIdx := -1, 0
	for vi < len(v) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == v[vi]):
			pi++
			vi++
		case pi < len(p) && p[pi] == '*':
			starIdx = pi
			matchIdx = vi
			pi++
		case starIdx != -1:
			pi = starIdx + 1
			matchIdx++
			vi = matchIdx
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// CELCoreFunctions returns the shared pure CEL helper bindings reused across
// accesspolicy and toolpolicy environments.
func CELCoreFunctions() []cel.EnvOption {
	return []cel.EnvOption{
		cel.Function("lower",
			cel.Overload("lower_string",
				[]*cel.Type{cel.StringType}, cel.StringType,
				cel.UnaryBinding(func(arg ref.Val) ref.Val {
					s, ok := arg.(types.String)
					if !ok {
						return types.NewErr("lower expects string")
					}
					out, err := Lower(string(s))
					if err != nil {
						return types.NewErr("%v", err)
					}
					return types.String(out)
				}),
			),
		),
		cel.Function("path_under",
			cel.Overload("path_under_string_string",
				[]*cel.Type{cel.StringType, cel.StringType}, cel.BoolType,
				cel.BinaryBinding(func(lhs, rhs ref.Val) ref.Val {
					p, ok1 := lhs.(types.String)
					pref, ok2 := rhs.(types.String)
					if !ok1 || !ok2 {
						return types.NewErr("path_under expects (string, string)")
					}
					matched, err := PathUnder(string(p), string(pref))
					if err != nil {
						return types.NewErr("%v", err)
					}
					return types.Bool(matched)
				}),
			),
		),
		cel.Function("url_host",
			cel.Overload("url_host_string",
				[]*cel.Type{cel.StringType}, cel.StringType,
				cel.UnaryBinding(func(arg ref.Val) ref.Val {
					u, ok := arg.(types.String)
					if !ok {
						return types.NewErr("url_host expects string")
					}
					host, err := URLHost(string(u))
					if err != nil {
						return types.NewErr("%v", err)
					}
					return types.String(host)
				}),
			),
		),
		cel.Function("any_in",
			cel.Overload("any_in_list_list",
				[]*cel.Type{cel.ListType(cel.DynType), cel.ListType(cel.DynType)}, cel.BoolType,
				cel.BinaryBinding(anyInCEL),
			),
		),
		cel.Function("tier_at_least",
			cel.Overload("tier_at_least_string_string",
				[]*cel.Type{cel.StringType, cel.StringType}, cel.BoolType,
				cel.BinaryBinding(func(lhs, rhs ref.Val) ref.Val {
					tier, ok1 := lhs.(types.String)
					minTier, ok2 := rhs.(types.String)
					if !ok1 || !ok2 {
						return types.NewErr("tier_at_least expects (string, string)")
					}
					return types.Bool(TierAtLeast(string(tier), string(minTier)))
				}),
			),
		),
	}
}

// CELFunctions returns all CEL helper functions available inside accesspolicy expressions.
func CELFunctions() []cel.EnvOption {
	opts := CELCoreFunctions()
	opts = append(opts,
		cel.Function("glob_match",
			cel.Overload("glob_match_string_string",
				[]*cel.Type{cel.StringType, cel.StringType}, cel.BoolType,
				cel.BinaryBinding(func(lhs, rhs ref.Val) ref.Val {
					val, ok1 := lhs.(types.String)
					pat, ok2 := rhs.(types.String)
					if !ok1 || !ok2 {
						return types.NewErr("glob_match expects (value, pattern)")
					}
					if len(pat) > MaxPatternBytes || len(val) > MaxHelperString {
						return types.NewErr("glob_match argument exceeds size limit")
					}
					return types.Bool(GlobMatch(string(pat), string(val)))
				}),
			),
		),
		InGroupFunction(),
	)
	return opts
}

// InGroupFunction returns the CEL in_group helper option checking source-qualified caller.group_refs.
func InGroupFunction() cel.EnvOption {
	return cel.Function("in_group",
		cel.Overload("in_group_refs_id",
			[]*cel.Type{cel.ListType(cel.DynType), cel.StringType}, cel.BoolType,
			cel.BinaryBinding(func(lhs, rhs ref.Val) ref.Val {
				id, ok := rhs.(types.String)
				if !ok {
					return types.NewErr("in_group expects (group_refs, id)")
				}
				return matchCELGroupRef(lhs, "", string(id))
			}),
		),
		cel.Overload("in_group_refs_source_id",
			[]*cel.Type{cel.ListType(cel.DynType), cel.StringType, cel.StringType}, cel.BoolType,
			cel.FunctionBinding(func(args ...ref.Val) ref.Val {
				if len(args) != 3 {
					return types.NewErr("in_group expects (group_refs, source, id)")
				}
				src, ok1 := args[1].(types.String)
				id, ok2 := args[2].(types.String)
				if !ok1 || !ok2 {
					return types.NewErr("in_group expects (group_refs, source, id)")
				}
				return matchCELGroupRef(args[0], string(src), string(id))
			}),
		),
	)
}

func anyInCEL(lhs, rhs ref.Val) ref.Val {
	lList, ok1 := lhs.(traits.Lister)
	rList, ok2 := rhs.(traits.Lister)
	if !ok1 || !ok2 {
		return types.NewErr("any_in expects (list, list)")
	}
	rLen := int(rList.Size().(types.Int))
	lLen := int(lList.Size().(types.Int))
	if rLen > MaxSelectorItems*4 || lLen > MaxSelectorItems*4 {
		return types.NewErr("any_in list exceeds bounded size")
	}
	set := make(map[string]struct{}, rLen)
	itR := rList.Iterator()
	for itR.HasNext() == types.True {
		item := itR.Next()
		s, ok := item.(types.String)
		if !ok {
			set[fmt.Sprint(item.Value())] = struct{}{}
			continue
		}
		if len(s) > MaxHelperString {
			return types.NewErr("any_in string exceeds max length")
		}
		set[string(s)] = struct{}{}
	}
	itL := lList.Iterator()
	for itL.HasNext() == types.True {
		item := itL.Next()
		key := fmt.Sprint(item.Value())
		if s, ok := item.(types.String); ok {
			if len(s) > MaxHelperString {
				return types.NewErr("any_in string exceeds max length")
			}
			key = string(s)
		}
		if _, found := set[key]; found {
			return types.True
		}
	}
	return types.False
}

func matchCELGroupRef(listVal ref.Val, source, id string) ref.Val {
	if id == "" || len(source) > MaxPatternBytes || len(id) > MaxPatternBytes {
		return types.NewErr("in_group invalid group reference")
	}
	l, ok := listVal.(traits.Lister)
	if !ok {
		return types.NewErr("in_group expects caller.group_refs list")
	}
	it := l.Iterator()
	for it.HasNext() == types.True {
		elem := it.Next()
		m, ok := elem.(traits.Mapper)
		if !ok {
			continue
		}
		idVal := m.Get(types.String("id"))
		idStr, ok := idVal.(types.String)
		if !ok || string(idStr) != id {
			continue
		}
		if source == "" {
			return types.True
		}
		srcVal := m.Get(types.String("source"))
		srcStr, ok := srcVal.(types.String)
		if ok && string(srcStr) == source {
			return types.True
		}
	}
	return types.False
}
