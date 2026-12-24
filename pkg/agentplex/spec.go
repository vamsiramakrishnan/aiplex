// Package agentplex implements the tenant-scoped, content-addressed,
// versioned shared agent registry backed by pkg/resources.Store.
package agentplex

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

const (
	KindSharedAgent        = "shared-agent"
	KindSharedAgentVersion = "shared-agent-version"
	KindAgentConnection    = "agent-connection"

	MaxInstructionsBytes = 64 << 10 // 64 KiB
	MaxDescriptionBytes  = 2048
	MaxNotesBytes        = 2048
	MaxSchemaBytes       = 64 << 10
	MaxSkillRefs         = 32
	MaxToolRefs          = 64
	MaxSubagentRefs      = 16
	MaxDelegateChildren  = 4
	MaxTags              = 16
	MaxTokensUpperBound  = 10_000_000
)

var (
	ErrNotFound         = errors.New("shared agent not found")
	ErrVersionNotFound  = errors.New("shared agent version not found")
	ErrAlreadyExists    = errors.New("shared agent already exists")
	ErrConflict         = errors.New("shared agent revision conflict")
	ErrVersionImmutable = errors.New("shared agent version is immutable")
	ErrInvalid          = errors.New("invalid shared agent specification")
	ErrForbidden        = errors.New("shared agent access denied")
	ErrCycle            = errors.New("shared agent subagent cycle detected")

	slugPattern       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)
	resourceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	toolRefPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	modelRefPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$`)
	tagKeyPattern     = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,31}$`)

	forbiddenSchemaKeys = map[string]bool{
		"secret_ref":    true,
		"identity_ref":  true,
		"api_key":       true,
		"client_secret": true,
	}
)

// SkillPin binds an agent version to a skill in SkillsPlex, optionally pinned
// by version, digest, and minimum earned trust tier.
type SkillPin struct {
	SkillID      string `json:"skill_id"`
	Version      string `json:"version,omitempty"`
	Digest       string `json:"digest,omitempty"`
	MinTrustTier string `json:"min_trust_tier,omitempty"`
}

// AgentPin selects one immutable shared-agent target in the caller's tenant.
type AgentPin struct {
	AgentID string `json:"agent_id"`
	Digest  string `json:"digest"`
}

// Delegation runs the pinned children sequentially with the same input.
type Delegation struct {
	Children   []AgentPin `json:"children"`
	MaxCostUSD string     `json:"max_cost_usd,omitempty"`
}

// ChildInvocation records the identity of a managed child exchange.
type ChildInvocation struct {
	AgentPin
	RequestID string `json:"request_id"`
}

// AgentSpec is the declarative, secret-free specification of a shared agent version.
type AgentSpec struct {
	Name                 string            `json:"name"`
	Description          string            `json:"description,omitempty"`
	Instructions         string            `json:"instructions,omitempty"`
	Model                string            `json:"model,omitempty"`
	AccessPointID        string            `json:"access_point_id,omitempty"`
	DelegateConnectionID string            `json:"delegate_connection_id,omitempty"`
	Delegation           *Delegation       `json:"delegation,omitempty"`
	SkillRefs            []SkillPin        `json:"skill_refs,omitempty"`
	ToolRefs             []string          `json:"tool_refs,omitempty"`
	SubagentRefs         []string          `json:"subagent_refs,omitempty"`
	MaxTokens            int               `json:"max_tokens,omitempty"`
	Temperature          *float64          `json:"temperature,omitempty"`
	InputSchema          map[string]any    `json:"input_schema,omitempty"`
	OutputSchema         map[string]any    `json:"output_schema,omitempty"`
	Tags                 map[string]string `json:"tags,omitempty"`
}

// Clone returns a deep copy of AgentSpec.
func (s AgentSpec) Clone() AgentSpec {
	if s.Delegation != nil {
		d := *s.Delegation
		d.Children = append([]AgentPin(nil), d.Children...)
		s.Delegation = &d
	}
	s.SkillRefs = append([]SkillPin(nil), s.SkillRefs...)
	s.ToolRefs = append([]string(nil), s.ToolRefs...)
	s.SubagentRefs = append([]string(nil), s.SubagentRefs...)
	if s.Temperature != nil {
		t := *s.Temperature
		s.Temperature = &t
	}
	s.InputSchema = cloneJSONMap(s.InputSchema)
	s.OutputSchema = cloneJSONMap(s.OutputSchema)
	if len(s.Tags) > 0 {
		tags := make(map[string]string, len(s.Tags))
		for k, v := range s.Tags {
			tags[k] = v
		}
		s.Tags = tags
	} else {
		s.Tags = nil
	}
	return s
}

func cloneJSONMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil
	}
	return out
}

// ValidSlug checks whether s is a valid lowercase agent slug without "--".
func ValidSlug(s string) bool {
	return slugPattern.MatchString(s) && !strings.Contains(s, "--")
}

// DecodeAgentSpec strictly parses JSON into AgentSpec, rejecting unknown fields
// (such as raw secret_ref, identity_ref, or endpoint URLs) and trailing tokens.
func DecodeAgentSpec(raw []byte) (AgentSpec, error) {
	var spec AgentSpec
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(&spec); err != nil {
		return AgentSpec{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return AgentSpec{}, fmt.Errorf("%w: trailing JSON data", ErrInvalid)
	}
	return spec, nil
}

func looksLikeURL(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	return strings.Contains(lower, "://") || strings.HasPrefix(lower, "//")
}

func inspectSchemaValue(v any, depth int) error {
	if depth > 16 {
		return fmt.Errorf("%w: schema nesting depth exceeds limit", ErrInvalid)
	}
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			if forbiddenSchemaKeys[strings.ToLower(strings.TrimSpace(k))] {
				return fmt.Errorf("%w: forbidden credential reference key %q in schema", ErrInvalid, k)
			}
			if err := inspectSchemaValue(child, depth+1); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range x {
			if err := inspectSchemaValue(item, depth+1); err != nil {
				return err
			}
		}
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return fmt.Errorf("%w: non-finite number in schema", ErrInvalid)
		}
	}
	return nil
}

func validateSchema(name string, m map[string]any) (map[string]any, error) {
	if len(m) == 0 {
		return nil, nil
	}
	if err := inspectSchemaValue(m, 0); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("%w: %s is not valid JSON: %v", ErrInvalid, name, err)
	}
	if len(raw) > MaxSchemaBytes {
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", ErrInvalid, name, MaxSchemaBytes)
	}
	var canonical map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&canonical); err != nil {
		return nil, fmt.Errorf("%w: %s decode failed: %v", ErrInvalid, name, err)
	}
	return canonical, nil
}

// ValidateAndNormalizeSpec validates all fields, bounds, references, and self-cycle
// constraints on spec for agentID, returning a canonicalized copy.
func ValidateAndNormalizeSpec(agentID string, spec AgentSpec) (AgentSpec, error) {
	out := spec.Clone()
	if out.Name == "" {
		out.Name = agentID
	}
	if out.Name == "" || len(out.Name) > 128 || !utf8.ValidString(out.Name) || strings.TrimSpace(out.Name) != out.Name {
		return AgentSpec{}, fmt.Errorf("%w: name is required and must be printable text of at most 128 bytes", ErrInvalid)
	}
	for _, r := range out.Name {
		if r < 0x20 || r == 0x7f {
			return AgentSpec{}, fmt.Errorf("%w: name contains control characters", ErrInvalid)
		}
	}
	if len(out.Description) > MaxDescriptionBytes || !utf8.ValidString(out.Description) {
		return AgentSpec{}, fmt.Errorf("%w: description exceeds %d bytes or is invalid UTF-8", ErrInvalid, MaxDescriptionBytes)
	}
	for _, r := range out.Description {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return AgentSpec{}, fmt.Errorf("%w: description contains control characters", ErrInvalid)
		}
	}
	if len(out.Instructions) > MaxInstructionsBytes || !utf8.ValidString(out.Instructions) || strings.ContainsRune(out.Instructions, 0) {
		return AgentSpec{}, fmt.Errorf("%w: instructions must be valid UTF-8 up to %d bytes without NUL", ErrInvalid, MaxInstructionsBytes)
	}

	out.Model = strings.TrimSpace(out.Model)
	out.AccessPointID = strings.TrimSpace(out.AccessPointID)
	out.DelegateConnectionID = strings.TrimSpace(out.DelegateConnectionID)

	if d := out.Delegation; d != nil {
		if out.Model != "" || out.DelegateConnectionID != "" || len(out.SkillRefs) > 0 || out.Instructions != "" || out.MaxTokens != 0 || out.Temperature != nil {
			return AgentSpec{}, fmt.Errorf("%w: delegation is its own execution mode; set model options and skills on the children", ErrInvalid)
		}
		if len(d.Children) == 0 || len(d.Children) > MaxDelegateChildren {
			return AgentSpec{}, fmt.Errorf("%w: delegation requires 1..%d children", ErrInvalid, MaxDelegateChildren)
		}
		seen := make(map[string]bool, len(d.Children))
		for _, pin := range d.Children {
			if !ValidSlug(pin.AgentID) || pin.AgentID == agentID || seen[pin.AgentID] || !sharing.ValidDigest(pin.Digest) {
				return AgentSpec{}, fmt.Errorf("%w: each child needs a distinct agent id and canonical digest", ErrInvalid)
			}
			seen[pin.AgentID] = true
		}
		if d.MaxCostUSD != "" {
			if _, err := budgets.ParseAmount(d.MaxCostUSD, 6); err != nil {
				return AgentSpec{}, fmt.Errorf("%w: max_cost_usd requires an exact nonnegative USD amount with at most six decimal places", ErrInvalid)
			}
		}
	}
	if out.Delegation == nil && out.DelegateConnectionID == "" && out.Model == "" {
		return AgentSpec{}, fmt.Errorf("%w: model is required unless delegate_connection_id is set", ErrInvalid)
	}
	if out.Model != "" {
		if looksLikeURL(out.Model) || !modelRefPattern.MatchString(out.Model) {
			return AgentSpec{}, fmt.Errorf("%w: model %q must be a logical model identifier, never a URL", ErrInvalid, out.Model)
		}
	}
	if out.AccessPointID != "" {
		if looksLikeURL(out.AccessPointID) || !resourceIDPattern.MatchString(out.AccessPointID) {
			return AgentSpec{}, fmt.Errorf("%w: invalid access_point_id %q", ErrInvalid, out.AccessPointID)
		}
	}
	if out.DelegateConnectionID != "" {
		if looksLikeURL(out.DelegateConnectionID) || !resourceIDPattern.MatchString(out.DelegateConnectionID) {
			return AgentSpec{}, fmt.Errorf("%w: delegate_connection_id %q must be a saved agent-connection id, never a URL", ErrInvalid, out.DelegateConnectionID)
		}
	}

	if len(out.SkillRefs) > MaxSkillRefs {
		return AgentSpec{}, fmt.Errorf("%w: skill_refs bounded to %d entries", ErrInvalid, MaxSkillRefs)
	}
	seenSkills := make(map[string]bool, len(out.SkillRefs))
	for i, sr := range out.SkillRefs {
		if !ValidSlug(sr.SkillID) {
			return AgentSpec{}, fmt.Errorf("%w: skill_refs[%d] invalid skill_id %q", ErrInvalid, i, sr.SkillID)
		}
		if seenSkills[sr.SkillID] {
			return AgentSpec{}, fmt.Errorf("%w: duplicate skill_ref %q", ErrInvalid, sr.SkillID)
		}
		seenSkills[sr.SkillID] = true
		if sr.Version != "" && !sharing.ValidVersionLabel(sr.Version) {
			return AgentSpec{}, fmt.Errorf("%w: skill_refs[%d] invalid version %q", ErrInvalid, i, sr.Version)
		}
		if sr.Digest != "" && !sharing.ValidDigest(sr.Digest) {
			return AgentSpec{}, fmt.Errorf("%w: skill_refs[%d] invalid digest %q", ErrInvalid, i, sr.Digest)
		}
		if sr.MinTrustTier != "" {
			rank, ok := sharing.DefaultTierRank(sr.MinTrustTier)
			if !ok || rank < 0 {
				return AgentSpec{}, fmt.Errorf("%w: skill_refs[%d] invalid min_trust_tier %q", ErrInvalid, i, sr.MinTrustTier)
			}
		}
	}
	if len(out.SkillRefs) == 0 {
		out.SkillRefs = nil
	}

	if len(out.ToolRefs) > MaxToolRefs {
		return AgentSpec{}, fmt.Errorf("%w: tool_refs bounded to %d entries", ErrInvalid, MaxToolRefs)
	}
	seenTools := make(map[string]bool, len(out.ToolRefs))
	for i, tr := range out.ToolRefs {
		if looksLikeURL(tr) || !toolRefPattern.MatchString(tr) {
			return AgentSpec{}, fmt.Errorf("%w: tool_refs[%d] %q must be a bounded tool identifier, never a URL", ErrInvalid, i, tr)
		}
		if seenTools[tr] {
			return AgentSpec{}, fmt.Errorf("%w: duplicate tool_ref %q", ErrInvalid, tr)
		}
		seenTools[tr] = true
	}
	if len(out.ToolRefs) == 0 {
		out.ToolRefs = nil
	}

	if len(out.SubagentRefs) > MaxSubagentRefs {
		return AgentSpec{}, fmt.Errorf("%w: subagent_refs bounded to %d entries", ErrInvalid, MaxSubagentRefs)
	}
	seenSub := make(map[string]bool, len(out.SubagentRefs))
	for i, sub := range out.SubagentRefs {
		if !ValidSlug(sub) {
			return AgentSpec{}, fmt.Errorf("%w: subagent_refs[%d] invalid agent id %q", ErrInvalid, i, sub)
		}
		if agentID != "" && sub == agentID {
			return AgentSpec{}, fmt.Errorf("%w: agent %q cannot reference itself in subagent_refs", ErrCycle, agentID)
		}
		if seenSub[sub] {
			return AgentSpec{}, fmt.Errorf("%w: duplicate subagent_ref %q", ErrInvalid, sub)
		}
		seenSub[sub] = true
	}
	if len(out.SubagentRefs) == 0 {
		out.SubagentRefs = nil
	}

	if out.MaxTokens < 0 || out.MaxTokens > MaxTokensUpperBound {
		return AgentSpec{}, fmt.Errorf("%w: max_tokens must be between 0 and %d", ErrInvalid, MaxTokensUpperBound)
	}
	if out.Temperature != nil {
		t := *out.Temperature
		if math.IsNaN(t) || math.IsInf(t, 0) || t < 0 || t > 2 {
			return AgentSpec{}, fmt.Errorf("%w: temperature must be between 0 and 2", ErrInvalid)
		}
		// Normalize -0.0 to +0.0 for deterministic digesting.
		if t == 0 {
			z := 0.0
			out.Temperature = &z
		}
	}

	var err error
	if out.InputSchema, err = validateSchema("input_schema", out.InputSchema); err != nil {
		return AgentSpec{}, err
	}
	if out.OutputSchema, err = validateSchema("output_schema", out.OutputSchema); err != nil {
		return AgentSpec{}, err
	}

	if len(out.Tags) > MaxTags {
		return AgentSpec{}, fmt.Errorf("%w: tags bounded to %d entries", ErrInvalid, MaxTags)
	}
	for k, v := range out.Tags {
		if forbiddenSchemaKeys[k] || !tagKeyPattern.MatchString(k) {
			return AgentSpec{}, fmt.Errorf("%w: invalid or forbidden tag key %q", ErrInvalid, k)
		}
		if v == "" || len(v) > 128 || !utf8.ValidString(v) || strings.TrimSpace(v) != v || looksLikeURL(v) {
			return AgentSpec{}, fmt.Errorf("%w: invalid tag value for %q", ErrInvalid, k)
		}
		for _, r := range v {
			if r < 0x20 || r == 0x7f {
				return AgentSpec{}, fmt.Errorf("%w: tag value for %q contains control characters", ErrInvalid, k)
			}
		}
	}
	if len(out.Tags) == 0 {
		out.Tags = nil
	}
	return out, nil
}

// CanonicalDigest computes "sha256:" + hex(SHA256(canonicalJSON(spec))) over
// the validated, normalized deterministic JSON representation of spec.
func CanonicalDigest(spec AgentSpec) (string, error) {
	norm, err := ValidateAndNormalizeSpec("", spec)
	if err != nil {
		return "", err
	}
	canonicalBytes, err := marshalCanonicalValue(norm)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonicalBytes)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func marshalCanonicalValue(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var generic any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&generic); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := writeCanonicalJSON(&buf, generic); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeCanonicalJSON(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if x {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		// Normalize integral numbers (e.g. 2.0 vs 2) to canonical shortest representation.
		if f, err := x.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			if i, iErr := x.Int64(); iErr == nil {
				fmt.Fprintf(buf, "%d", i)
				return nil
			}
			b, _ := json.Marshal(f)
			buf.Write(b)
			return nil
		}
		buf.WriteString(x.String())
	case string:
		enc := json.NewEncoder(buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(x); err != nil {
			return err
		}
		// Trim trailing newline added by json.Encoder.Encode.
		if b := buf.Bytes(); len(b) > 0 && b[len(b)-1] == '\n' {
			buf.Truncate(len(b) - 1)
		}
	case []any:
		buf.WriteByte('[')
		for i, elem := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonicalJSON(buf, elem); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonicalJSON(buf, k); err != nil {
				return err
			}
			buf.WriteByte(':')
			if err := writeCanonicalJSON(buf, x[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		buf.Write(b)
	}
	return nil
}
