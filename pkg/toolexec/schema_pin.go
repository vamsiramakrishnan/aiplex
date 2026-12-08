package toolexec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// SchemaPinErrorCode is the error code returned and set in X-Aiplex-Error-Code
	// when enforced schema pin verification detects drift.
	SchemaPinErrorCode = "TOOL_SCHEMA_DRIFT"

	SchemaPinModeOff     = ""
	SchemaPinModeEnforce = "enforce"
	SchemaPinModeAudit   = "audit"

	SchemaDriftModified = "modified"
	SchemaDriftUnpinned = "unpinned"
)

var sha256DigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// SchemaPinPolicy pins expected SHA-256 digests of tool schemas per tool name
// to detect upstream schema rug-pulls or unexpected tool additions.
type SchemaPinPolicy struct {
	Mode string            `json:"mode,omitempty"`
	Pins map[string]string `json:"pins,omitempty"`
}

// Validate checks that Mode is "", "enforce", or "audit", and every entry in
// Pins maps a valid bounded non-wildcard tool name to a canonical sha256:<hex>
// digest. Enforce mode fails closed when Pins is empty.
func (p SchemaPinPolicy) Validate() error {
	switch p.Mode {
	case SchemaPinModeOff, SchemaPinModeEnforce, SchemaPinModeAudit:
	default:
		return fmt.Errorf("schema pin mode must be empty, %q, or %q", SchemaPinModeEnforce, SchemaPinModeAudit)
	}
	if len(p.Pins) > 4096 {
		return fmt.Errorf("schema pins are bounded to 4096 entries")
	}
	if p.Mode == SchemaPinModeEnforce && len(p.Pins) == 0 {
		return fmt.Errorf("schema pin enforce mode requires at least one pinned tool")
	}
	for name, digest := range p.Pins {
		if !validIdentifier(name) || len(name) > 128 || strings.Contains(name, "*") {
			return fmt.Errorf("schema pin tool name %q must be a bounded non-wildcard identifier", name)
		}
		if !sha256DigestPattern.MatchString(digest) {
			return fmt.Errorf("schema pin digest for %q must be canonical sha256:<64-hex>", name)
		}
	}
	return nil
}

// Clone returns a deep copy of p so caller mutations cannot affect a running gateway.
func (p *SchemaPinPolicy) Clone() *SchemaPinPolicy {
	if p == nil {
		return nil
	}
	cp := SchemaPinPolicy{Mode: p.Mode}
	if p.Pins != nil {
		cp.Pins = make(map[string]string, len(p.Pins))
		for k, v := range p.Pins {
			cp.Pins[k] = v
		}
	}
	return &cp
}

// SchemaDrift records a single discrepancy between an upstream tool schema
// returned by tools/list and the configured SchemaPinPolicy.
type SchemaDrift struct {
	ToolName       string `json:"tool_name"`
	ExpectedDigest string `json:"expected_digest,omitempty"`
	ActualDigest   string `json:"actual_digest,omitempty"`
	Kind           string `json:"kind"`
}

// SchemaDriftError is returned by VerifyToolList in "enforce" mode when one or
// more tools have modified schemas or are missing from non-empty Pins.
type SchemaDriftError struct {
	Code   string        `json:"code"`
	Drifts []SchemaDrift `json:"drifts"`
}

func (e *SchemaDriftError) Error() string {
	code := e.Code
	if code == "" {
		code = SchemaPinErrorCode
	}
	return fmt.Sprintf("%s: %d tool schema drift(s) detected", code, len(e.Drifts))
}

// ToolSchemaDigest computes a deterministic "sha256:<hex>" digest over the
// canonical key-sorted JSON of {name, description, inputSchema, annotations}.
// It rejects malformed JSON, duplicate JSON keys at any depth, and missing or
// invalid tool names.
func ToolSchemaDigest(rawTool json.RawMessage) (string, error) {
	_, digest, err := toolNameAndDigest(rawTool)
	return digest, err
}

func toolNameAndDigest(rawTool json.RawMessage) (string, string, error) {
	if err := validateJSON(rawTool); err != nil {
		return "", "", fmt.Errorf("invalid tool schema JSON: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(rawTool))
	decoder.UseNumber()
	var obj map[string]any
	if err := decoder.Decode(&obj); err != nil {
		return "", "", fmt.Errorf("invalid tool schema object: %w", err)
	}
	rawName, hasName := obj["name"]
	if !hasName {
		return "", "", fmt.Errorf("tool schema missing name")
	}
	name, ok := rawName.(string)
	if !ok || !validToolSchemaName(name) {
		return "", "", fmt.Errorf("tool schema name must be a non-empty bounded identifier")
	}

	canonical := map[string]any{
		"name": name,
	}
	if rawDesc, exists := obj["description"]; exists && rawDesc != nil {
		desc, ok := rawDesc.(string)
		if !ok {
			return "", "", fmt.Errorf("tool schema description must be a string")
		}
		if desc != "" {
			canonical["description"] = desc
		}
	}
	if rawSchema, exists := obj["inputSchema"]; exists && rawSchema != nil {
		schemaObj, ok := rawSchema.(map[string]any)
		if !ok {
			return "", "", fmt.Errorf("tool schema inputSchema must be an object")
		}
		canonical["inputSchema"] = schemaObj
	}
	if rawAnn, exists := obj["annotations"]; exists && rawAnn != nil {
		annObj, ok := rawAnn.(map[string]any)
		if !ok {
			return "", "", fmt.Errorf("tool schema annotations must be an object")
		}
		canonical["annotations"] = annObj
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(canonical); err != nil {
		return "", "", fmt.Errorf("canonical tool schema encoding failed: %w", err)
	}
	encoded := bytes.TrimRight(buf.Bytes(), "\n")
	sum := sha256.Sum256(encoded)
	return name, "sha256:" + hex.EncodeToString(sum[:]), nil
}

func validToolSchemaName(name string) bool {
	if name == "" || len(name) > 1024 || !utf8.ValidString(name) || strings.TrimSpace(name) == "" {
		return false
	}
	for _, ch := range name {
		if ch < 0x20 || ch == 0x7f {
			return false
		}
	}
	return true
}

// VerifyToolList verifies every tool entry in tools against policy.Pins.
// It records "modified" drifts on digest mismatch and "unpinned" drifts when
// len(policy.Pins) > 0 and a tool is absent from Pins.
// In "enforce" mode, non-empty drift returns both drifts and *SchemaDriftError.
// In "audit" mode, it returns (drifts, nil) so callers can emit telemetry/alerts.
func VerifyToolList(tools []json.RawMessage, policy SchemaPinPolicy) ([]SchemaDrift, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	if policy.Mode == SchemaPinModeOff {
		return nil, nil
	}
	if len(tools) > 4096 {
		return nil, fmt.Errorf("tool list exceeds 4096 entries")
	}

	var drifts []SchemaDrift
	for _, rawTool := range tools {
		name, actual, err := toolNameAndDigest(rawTool)
		if err != nil {
			return nil, err
		}
		if len(policy.Pins) == 0 {
			continue
		}
		expected, pinned := policy.Pins[name]
		if !pinned {
			drifts = append(drifts, SchemaDrift{
				ToolName:     name,
				ActualDigest: actual,
				Kind:         SchemaDriftUnpinned,
			})
			continue
		}
		if actual != expected {
			drifts = append(drifts, SchemaDrift{
				ToolName:       name,
				ExpectedDigest: expected,
				ActualDigest:   actual,
				Kind:           SchemaDriftModified,
			})
		}
	}
	if len(drifts) > 0 && policy.Mode == SchemaPinModeEnforce {
		return drifts, &SchemaDriftError{
			Code:   SchemaPinErrorCode,
			Drifts: drifts,
		}
	}
	return drifts, nil
}
