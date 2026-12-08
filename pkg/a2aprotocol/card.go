// Package a2aprotocol implements strict validation, JSON-RPC 2.0 parsing,
// bounded finite SSE stream validation, and tenant-scoped task ownership for
// the Agent-to-Agent (A2A) protocol.
package a2aprotocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
)

const (
	MaxCardBytes            = 256 << 10 // 256 KiB
	MaxCardNameBytes        = 128
	MaxCardDescriptionBytes = 2048
	MaxCardVersionBytes     = 64
	MaxCardURLBytes         = 2048
	MaxCardSkills           = 64
	MaxSkillIDBytes         = 128
	MaxSkillNameBytes       = 128
	MaxSkillTags            = 32
	MaxSkillTagBytes        = 64
	MaxCardModes            = 16
	MaxCardModeBytes        = 128
)

var (
	ErrInvalidCard = errors.New("invalid a2a agent card")

	apIDPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	skillIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	versionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	modePattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+/_-]{0,127}$`)
)

// AgentCapabilities declares optional A2A transport capabilities.
type AgentCapabilities struct {
	Streaming bool `json:"streaming"`
}

// AgentSkill describes one discrete skill advertised by an AgentCard.
type AgentSkill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
}

// AgentCard describes an A2A agent at /.well-known/agent.json without
// embedding credentials, tokens, or authentication secrets.
type AgentCard struct {
	Name               string            `json:"name"`
	Description        string            `json:"description,omitempty"`
	URL                string            `json:"url"`
	Version            string            `json:"version"`
	Capabilities       AgentCapabilities `json:"capabilities"`
	Skills             []AgentSkill      `json:"skills"`
	DefaultInputModes  []string          `json:"defaultInputModes,omitempty"`
	DefaultOutputModes []string          `json:"defaultOutputModes,omitempty"`
}

// Validate checks the AgentCard against the production rule: pinned HTTPS URL,
// bounded safe characters, unique skills/tags/modes, and no credential data.
func (c AgentCard) Validate() error {
	return c.ValidateWith(false)
}

// ValidateWith checks the AgentCard using allowLoopback for development-only
// loopback HTTP URLs, matching endpointpolicy's literal loopback rules.
func (c AgentCard) ValidateWith(allowLoopback bool) error {
	if !validSingleLineText(c.Name, MaxCardNameBytes) {
		return fmt.Errorf("%w: name must be 1..%d printable UTF-8 bytes without control characters", ErrInvalidCard, MaxCardNameBytes)
	}
	if !validMultiLineText(c.Description, MaxCardDescriptionBytes) {
		return fmt.Errorf("%w: description exceeds %d bytes or contains control characters", ErrInvalidCard, MaxCardDescriptionBytes)
	}
	if !versionPattern.MatchString(c.Version) || strings.Contains(c.Version, "..") {
		return fmt.Errorf("%w: invalid version %q", ErrInvalidCard, c.Version)
	}
	if err := validateA2AURL(c.URL, allowLoopback); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidCard, err)
	}
	if len(c.Skills) > MaxCardSkills {
		return fmt.Errorf("%w: skills bounded to %d entries", ErrInvalidCard, MaxCardSkills)
	}
	seenSkills := make(map[string]struct{}, len(c.Skills))
	for i, s := range c.Skills {
		if !skillIDPattern.MatchString(s.ID) || strings.Contains(s.ID, "..") {
			return fmt.Errorf("%w: skills[%d] invalid id %q", ErrInvalidCard, i, s.ID)
		}
		if _, dup := seenSkills[s.ID]; dup {
			return fmt.Errorf("%w: duplicate skill id %q", ErrInvalidCard, s.ID)
		}
		seenSkills[s.ID] = struct{}{}
		if !validSingleLineText(s.Name, MaxSkillNameBytes) {
			return fmt.Errorf("%w: skills[%d] invalid name", ErrInvalidCard, i)
		}
		if !validMultiLineText(s.Description, MaxCardDescriptionBytes) {
			return fmt.Errorf("%w: skills[%d] invalid description", ErrInvalidCard, i)
		}
		if len(s.Tags) > MaxSkillTags {
			return fmt.Errorf("%w: skills[%d] tags bounded to %d entries", ErrInvalidCard, i, MaxSkillTags)
		}
		seenTags := make(map[string]struct{}, len(s.Tags))
		for j, tag := range s.Tags {
			if !validSingleLineText(tag, MaxSkillTagBytes) {
				return fmt.Errorf("%w: skills[%d].tags[%d] invalid tag", ErrInvalidCard, i, j)
			}
			if _, dup := seenTags[tag]; dup {
				return fmt.Errorf("%w: skills[%d] duplicate tag %q", ErrInvalidCard, i, tag)
			}
			seenTags[tag] = struct{}{}
		}
	}
	if err := validateModes("defaultInputModes", c.DefaultInputModes); err != nil {
		return err
	}
	if err := validateModes("defaultOutputModes", c.DefaultOutputModes); err != nil {
		return err
	}
	return nil
}

// Canonical returns a deep-cloned AgentCard with Skills, Tags,
// DefaultInputModes, and DefaultOutputModes deterministically sorted.
func (c AgentCard) Canonical() AgentCard {
	out := c
	if len(c.Skills) == 0 {
		out.Skills = []AgentSkill{}
	} else {
		out.Skills = make([]AgentSkill, len(c.Skills))
		for i, s := range c.Skills {
			cloned := s
			if len(s.Tags) > 0 {
				cloned.Tags = append([]string(nil), s.Tags...)
				sort.Strings(cloned.Tags)
			} else {
				cloned.Tags = nil
			}
			out.Skills[i] = cloned
		}
		sort.Slice(out.Skills, func(i, j int) bool {
			if out.Skills[i].ID != out.Skills[j].ID {
				return out.Skills[i].ID < out.Skills[j].ID
			}
			if out.Skills[i].Name != out.Skills[j].Name {
				return out.Skills[i].Name < out.Skills[j].Name
			}
			return out.Skills[i].Description < out.Skills[j].Description
		})
	}
	out.DefaultInputModes = sortedCloneStrings(c.DefaultInputModes)
	out.DefaultOutputModes = sortedCloneStrings(c.DefaultOutputModes)
	return out
}

// BuildAccessPointCard builds and validates clean /.well-known/agent.json
// metadata for an access point with URL <publicBaseURL>/ap/<apID>/a2a.
func BuildAccessPointCard(publicBaseURL, apID string, skills []AgentSkill) (AgentCard, error) {
	return BuildAccessPointCardWith(publicBaseURL, apID, skills, false)
}

// BuildAccessPointCardWith is BuildAccessPointCard with explicit loopback
// control for development environments.
func BuildAccessPointCardWith(publicBaseURL, apID string, skills []AgentSkill, allowLoopback bool) (AgentCard, error) {
	if err := validateA2AURL(publicBaseURL, allowLoopback); err != nil {
		return AgentCard{}, fmt.Errorf("%w: invalid publicBaseURL: %v", ErrInvalidCard, err)
	}
	if !apIDPattern.MatchString(apID) || strings.Contains(apID, "..") {
		return AgentCard{}, fmt.Errorf("%w: invalid access point id %q", ErrInvalidCard, apID)
	}
	base := strings.TrimRight(publicBaseURL, "/")
	card := AgentCard{
		Name:               apID,
		Description:        "AIPlex A2A access point " + apID,
		URL:                base + "/ap/" + url.PathEscape(apID) + "/a2a",
		Version:            "1.0.0",
		Capabilities:       AgentCapabilities{Streaming: true},
		Skills:             skills,
		DefaultInputModes:  []string{"application/json", "text/plain"},
		DefaultOutputModes: []string{"application/json", "text/plain"},
	}
	canon := card.Canonical()
	if err := canon.ValidateWith(allowLoopback); err != nil {
		return AgentCard{}, err
	}
	return canon, nil
}

// ParseAgentCard strictly parses and validates a JSON-encoded AgentCard,
// rejecting duplicate/escaped keys, trailing tokens, and unknown/secret fields.
func ParseAgentCard(body []byte) (AgentCard, error) {
	return ParseAgentCardWith(body, false)
}

// ParseAgentCardWith is ParseAgentCard with explicit loopback control.
func ParseAgentCardWith(body []byte, allowLoopback bool) (AgentCard, error) {
	if len(body) > MaxCardBytes {
		return AgentCard{}, fmt.Errorf("%w: card exceeds %d bytes", ErrInvalidCard, MaxCardBytes)
	}
	if err := validateStrictJSON(body); err != nil {
		return AgentCard{}, fmt.Errorf("%w: %v", ErrInvalidCard, err)
	}
	if err := checkExactCardKeys(body); err != nil {
		return AgentCard{}, fmt.Errorf("%w: %v", ErrInvalidCard, err)
	}
	var card AgentCard
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&card); err != nil {
		return AgentCard{}, fmt.Errorf("%w: %v", ErrInvalidCard, err)
	}
	if _, err := dec.Token(); err == nil {
		return AgentCard{}, fmt.Errorf("%w: trailing JSON data", ErrInvalidCard)
	}
	if err := card.ValidateWith(allowLoopback); err != nil {
		return AgentCard{}, err
	}
	return card.Canonical(), nil
}

func checkExactCardKeys(body []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return err
	}
	for k := range top {
		switch k {
		case "name", "description", "url", "version", "capabilities", "skills", "defaultInputModes", "defaultOutputModes":
		default:
			return fmt.Errorf("unsupported agent card field %q", k)
		}
	}
	if rawCaps, ok := top["capabilities"]; ok {
		var caps map[string]json.RawMessage
		if err := json.Unmarshal(rawCaps, &caps); err != nil {
			return fmt.Errorf("capabilities must be an object")
		}
		for k := range caps {
			if k != "streaming" {
				return fmt.Errorf("unsupported capabilities field %q", k)
			}
		}
	}
	if rawSkills, ok := top["skills"]; ok && !bytes.Equal(bytes.TrimSpace(rawSkills), []byte("null")) {
		var skills []json.RawMessage
		if err := json.Unmarshal(rawSkills, &skills); err != nil {
			return fmt.Errorf("skills must be an array")
		}
		for i, rawSkill := range skills {
			var sm map[string]json.RawMessage
			if err := json.Unmarshal(rawSkill, &sm); err != nil {
				return fmt.Errorf("skills[%d] must be an object", i)
			}
			for k := range sm {
				switch k {
				case "id", "name", "description", "tags":
				default:
					return fmt.Errorf("unsupported skill field %q", k)
				}
			}
		}
	}
	return nil
}

func validateModes(field string, modes []string) error {
	if len(modes) > MaxCardModes {
		return fmt.Errorf("%w: %s bounded to %d entries", ErrInvalidCard, field, MaxCardModes)
	}
	seen := make(map[string]struct{}, len(modes))
	for i, m := range modes {
		if len(m) == 0 || len(m) > MaxCardModeBytes || !modePattern.MatchString(m) || strings.Contains(m, "..") {
			return fmt.Errorf("%w: %s[%d] invalid mode %q", ErrInvalidCard, field, i, m)
		}
		if _, dup := seen[m]; dup {
			return fmt.Errorf("%w: %s duplicate mode %q", ErrInvalidCard, field, m)
		}
		seen[m] = struct{}{}
	}
	return nil
}

func validateA2AURL(raw string, allowLoopback bool) error {
	if raw == "" || len(raw) > MaxCardURLBytes || !utf8.ValidString(raw) || strings.ContainsAny(raw, "\\\x00\r\n?#") {
		return fmt.Errorf("endpoint must be a canonical HTTPS URL without query, fragment, or control characters")
	}
	if strings.TrimSpace(raw) != raw {
		return fmt.Errorf("endpoint must not contain leading or trailing whitespace")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return fmt.Errorf("endpoint must be a canonical HTTPS URL without credentials, query, or fragment")
	}
	if !strings.HasPrefix(raw, "https://") && !(allowLoopback && strings.HasPrefix(raw, "http://")) {
		return fmt.Errorf("endpoint scheme must be canonical lowercase https (or loopback http in dev mode)")
	}
	if strings.Contains(u.Hostname(), "%") {
		return fmt.Errorf("scoped IPv6 addresses are unsupported")
	}
	if ip, ipErr := netip.ParseAddr(u.Hostname()); ipErr == nil {
		ip = ip.Unmap()
		if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return fmt.Errorf("disallowed IP literal in endpoint")
		}
		for _, blocked := range []string{"169.254.0.0/16", "100.100.100.200/32", "168.63.129.16/32", "fd00:ec2::254/128", "fd20:ce::254/128"} {
			if netip.MustParsePrefix(blocked).Contains(ip) {
				return fmt.Errorf("metadata or reserved IP address disallowed")
			}
		}
	}
	origin := u.Scheme + "://" + u.Host
	if _, err := endpointpolicy.New(endpointpolicy.Config{AllowedOrigins: []string{origin}, AllowLoopback: allowLoopback}); err != nil {
		return err
	}
	if strings.Contains(u.EscapedPath(), "%") {
		return fmt.Errorf("endpoint path must not contain percent-encoded escapes")
	}
	if u.Path != "" && u.Path != "/" {
		if strings.Contains(u.Path, "//") || path.Clean(u.Path) != u.Path {
			return fmt.Errorf("endpoint path is not canonical")
		}
	}
	return nil
}

func validSingleLineText(s string, maxBytes int) bool {
	if s == "" || len(s) > maxBytes || !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validMultiLineText(s string, maxBytes int) bool {
	if len(s) > maxBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return false
		}
	}
	return true
}

func sortedCloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
