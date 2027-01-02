package modelapi

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math/bits"
	"strings"
	"unicode/utf8"
)

// JSONDocument is a body that ValidateJSON accepts, with the place of each
// member of its top-level object. It is made by one pass over the bytes, and
// whoever holds it need not pass over them again: a model request can be
// megabytes, and the whole conversation is sent again on every turn. The bytes
// must not change while a JSONDocument of them is in use.
type JSONDocument struct {
	raw     []byte
	rules   JSONFieldRules
	object  bool
	members []jsonMember
}

// jsonMember holds offsets into the document: the key with its quotes, and the value.
type jsonMember struct{ key, keyEnd, value, end int }

// ParseJSONDocument accepts exactly what ValidateJSON accepts, and refuses
// everything else with the same error. The document keeps body, not a copy.
func ParseJSONDocument(body []byte) (*JSONDocument, error) {
	if doc, ok := ScanJSON(body, strictJSON); ok {
		return doc, nil
	}
	return nil, refusedJSON(body)
}

// ScanJSON is ParseJSONDocument with other rules. It does not say what is wrong
// with a body it refuses: json.Valid and CheckJSONFields do.
func ScanJSON(body []byte, rules JSONFieldRules) (*JSONDocument, bool) {
	s := jsonScan{b: body, rules: rules, keys: make([][]byte, 0, usualKeys), top: make([]jsonMember, 0, usualKeys)}
	if !s.document() {
		return nil, false
	}
	return &JSONDocument{raw: body, rules: rules, object: s.object, members: s.top}, true
}

// Bytes is the document as it was given. It must not be changed.
func (d *JSONDocument) Bytes() []byte { return d.raw }

// Object is what decoding the document into a map[string]json.RawMessage gives,
// except that the values share the document's bytes. It reports false for a
// document that is not an object.
func (d *JSONDocument) Object() (map[string]json.RawMessage, bool) {
	if !d.object {
		return nil, false
	}
	fields := make(map[string]json.RawMessage, len(d.members))
	for _, m := range d.members {
		fields[d.key(m)] = d.raw[m.value:m.end:m.end]
	}
	return fields, true
}

// Member is the value of the top-level member with exactly this name.
func (d *JSONDocument) Member(name string) (json.RawMessage, bool) {
	if i := d.find(name); i >= 0 {
		m := d.members[i]
		return d.raw[m.value:m.end:m.end], true
	}
	return nil, false
}

// IsObject reports whether the document is an object.
func (d *JSONDocument) IsObject() bool { return d.object }

// isNull reports a null document, which decodes into a map without an error.
func (d *JSONDocument) isNull() bool { return string(bytes.TrimSpace(d.raw)) == "null" }

// MemberFold is Member without regard to case, as encoding/json finds the field
// of a struct: the exact name is preferred.
func (d *JSONDocument) MemberFold(name string) (json.RawMessage, bool) {
	if value, ok := d.Member(name); ok {
		return value, true
	}
	for _, m := range d.members {
		if strings.EqualFold(d.key(m), name) {
			return d.raw[m.value:m.end:m.end], true
		}
	}
	return nil, false
}

// eachStringOrNumber visits every number of the document and every string that is
// not a key, with its quotes and escapes, until visit returns an error.
func (d *JSONDocument) eachStringOrNumber(visit func(raw []byte) error) error {
	s := jsonScan{b: d.raw}
	for s.i < len(s.b) {
		start := s.i
		if c := s.b[start]; c == '-' || '0' <= c && c <= '9' {
			if !s.number() {
				return errJSONMemberValue // not in a document
			}
			if err := visit(s.b[start:s.i]); err != nil {
				return err
			}
			continue
		} else if c != '"' {
			s.i++
			continue
		}
		if _, ok := s.str(); !ok {
			return errJSONMemberValue // not in a document
		}
		raw := s.b[start:s.i]
		if s.space(); s.i < len(s.b) && s.b[s.i] == ':' {
			continue
		}
		if err := visit(raw); err != nil {
			return err
		}
	}
	return nil
}

// ReplaceMember is the document with another value, which must be valid JSON,
// for a top-level member that it has. Every other byte stays as it was, so only
// the value is checked and only the places behind it move.
func (d *JSONDocument) ReplaceMember(name string, value []byte) (*JSONDocument, error) {
	i := d.find(name)
	if i < 0 {
		return nil, errJSONNoMember
	}
	value = bytes.TrimSpace(value)
	// The value sits inside one container of the document.
	if s := (jsonScan{b: value, rules: d.rules, depth: 1}); !s.document() {
		return nil, errJSONMemberValue
	}
	at := d.members[i]
	return d.splice(at.value, at.end, value, d.members, i), nil
}

// PrependMember is the document with one more member in front of the others. It
// must be an object that does not have the member, whatever the case of its name.
func (d *JSONDocument) PrependMember(name string, value []byte) (*JSONDocument, error) {
	if !d.object {
		return nil, errJSONNoMember
	}
	// Lower case, as jsonScan compares keys. strings.EqualFold differs: the lower
	// case of U+0130 is "i", and it does not fold to it.
	lower := strings.ToLower(name)
	for _, m := range d.members {
		if key := strings.ToLower(d.key(m)); key == lower {
			return nil, errJSONDuplicateField
		}
	}
	value = bytes.TrimSpace(value)
	if s := (jsonScan{b: value, rules: d.rules, depth: 1}); !s.document() {
		return nil, errJSONMemberValue
	}
	key, err := json.Marshal(name)
	if err != nil {
		return nil, err
	}
	insert := make([]byte, 0, len(key)+len(value)+2)
	insert = append(append(append(insert, key...), ':'), value...)
	if len(d.members) > 0 {
		insert = append(insert, ',')
	}
	open := bytes.IndexByte(d.raw, '{') + 1
	out := d.splice(open, open, insert, d.members, -1)
	first := jsonMember{key: open, keyEnd: open + len(key), value: open + len(key) + 1, end: open + len(key) + 1 + len(value)}
	out.members = append([]jsonMember{first}, out.members...)
	return out, nil
}

// splice puts with in the place of raw[from:to]. Member changed is the one
// whose value is replaced; the members behind it move.
func (d *JSONDocument) splice(from, to int, with []byte, members []jsonMember, changed int) *JSONDocument {
	// Join does not clear the memory first, which would cost as much as the copy.
	raw := bytes.Join([][]byte{d.raw[:from], with, d.raw[to:]}, nil)
	moved := make([]jsonMember, len(members))
	shift := len(with) - (to - from)
	for i, m := range members {
		if i > changed {
			m.key, m.keyEnd, m.value = m.key+shift, m.keyEnd+shift, m.value+shift
		}
		if i >= changed {
			m.end += shift
		}
		moved[i] = m
	}
	return &JSONDocument{raw: raw, rules: d.rules, object: d.object, members: moved}
}

func (d *JSONDocument) find(name string) int {
	for i, m := range d.members {
		if d.key(m) == name {
			return i
		}
	}
	return -1
}

func (d *JSONDocument) key(m jsonMember) string {
	raw := d.raw[m.key:m.keyEnd]
	return decodedJSONKey(raw, bytes.IndexByte(raw, '\\') >= 0)
}

// decodedJSONKey is a valid JSON string as a decoder returns it.
func decodedJSONKey(raw []byte, escaped bool) string {
	if !escaped && utf8.Valid(raw) {
		return string(raw[1 : len(raw)-1])
	}
	var key string
	_ = json.Unmarshal(raw, &key) // raw is a valid string
	return key
}

var strictJSON = JSONFieldRules{MaxDepth: MaxJSONDepth, FoldCase: true}

// checkJSON reports whether body is one valid JSON document that nests no deeper
// than the rules allow and repeats no key within an object, in one pass over the
// bytes that copies no value. It does not say what is wrong with a body it
// refuses: json.Valid and CheckJSONFields do.
func checkJSON(body []byte, rules JSONFieldRules) bool {
	s := jsonScan{b: body, rules: rules, keys: make([][]byte, 0, usualKeys)}
	return s.document()
}

// jsonScan is the pass: the grammar that json.Valid accepts and the rules of
// CheckJSONFields at once.
type jsonScan struct {
	b     []byte
	i     int
	depth int // containers around the document itself
	rules JSONFieldRules

	// keys are the keys seen so far in every object that is still open, the
	// innermost last. Objects are small, so a key is compared with those before
	// it; an object with more than maxListedKeys uses a set.
	keys [][]byte

	top    []jsonMember // filled when it is not nil
	object bool         // the document is an object
}

const (
	maxListedKeys = 16
	usualKeys     = 8 // room made at first; an append makes more
)

func (s *jsonScan) document() bool {
	s.space()
	s.object = s.i < len(s.b) && s.b[s.i] == '{'
	if !s.value(s.depth) {
		return false
	}
	s.space()
	return s.i == len(s.b)
}

func (s *jsonScan) space() {
	for s.i < len(s.b) {
		if c := s.b[s.i]; c > ' ' || c != ' ' && c != '\n' && c != '\t' && c != '\r' {
			return
		}
		s.i++
	}
}

func (s *jsonScan) value(depth int) bool {
	if s.i >= len(s.b) || s.rules.ScalarsCount && depth > s.rules.MaxDepth {
		return false
	}
	switch c := s.b[s.i]; c {
	case '{', '[':
		if !s.rules.ScalarsCount && depth >= s.rules.MaxDepth {
			return false
		}
		if c == '{' {
			return s.members(depth)
		}
		return s.array(depth)
	case '"':
		_, ok := s.str()
		return ok
	case 't':
		return s.literal("true")
	case 'f':
		return s.literal("false")
	case 'n':
		return s.literal("null")
	default:
		return s.number()
	}
}

func (s *jsonScan) array(depth int) bool {
	s.i++ // '['
	s.space()
	if s.i < len(s.b) && s.b[s.i] == ']' {
		s.i++
		return true
	}
	for {
		s.space()
		if !s.value(depth + 1) {
			return false
		}
		s.space()
		if s.i >= len(s.b) {
			return false
		}
		c := s.b[s.i]
		s.i++
		if c == ']' {
			return true
		}
		if c != ',' {
			return false
		}
	}
}

func (s *jsonScan) members(depth int) bool {
	s.i++ // '{'
	s.space()
	if s.i < len(s.b) && s.b[s.i] == '}' {
		s.i++
		return true
	}
	first := len(s.keys)
	var set map[string]struct{}
	index := s.top != nil && depth == s.depth
	for {
		s.space()
		if s.i >= len(s.b) || s.b[s.i] != '"' {
			return false
		}
		start := s.i
		escaped, ok := s.str()
		if !ok {
			return false
		}
		keyEnd := s.i
		key := s.compared(s.b[start:keyEnd], escaped)
		if set == nil {
			for _, seen := range s.keys[first:] {
				if bytes.Equal(seen, key) {
					return false
				}
			}
			s.keys = append(s.keys, key)
			if len(s.keys)-first > maxListedKeys {
				set = make(map[string]struct{}, 2*maxListedKeys)
				for _, seen := range s.keys[first:] {
					set[string(seen)] = struct{}{}
				}
			}
		} else {
			if _, dup := set[string(key)]; dup {
				return false
			}
			set[string(key)] = struct{}{}
		}
		s.space()
		if s.i >= len(s.b) || s.b[s.i] != ':' {
			return false
		}
		s.i++
		s.space()
		value := s.i
		if !s.value(depth + 1) {
			return false
		}
		if index {
			s.top = append(s.top, jsonMember{key: start, keyEnd: keyEnd, value: value, end: s.i})
		}
		s.space()
		if s.i >= len(s.b) {
			return false
		}
		c := s.b[s.i]
		s.i++
		if c == '}' {
			s.keys = s.keys[:first]
			return true
		}
		if c != ',' {
			return false
		}
	}
}

// compared is a key in the form in which CheckJSONFields compares keys. Nearly
// every key is lower-case ASCII without escapes and is compared where it lies.
func (s *jsonScan) compared(raw []byte, escaped bool) []byte {
	inner := raw[1 : len(raw)-1]
	if !escaped {
		if !s.rules.FoldCase {
			return inner
		}
		plain := true
		for _, c := range inner {
			if c >= utf8.RuneSelf || 'A' <= c && c <= 'Z' {
				plain = false
				break
			}
		}
		if plain {
			return inner
		}
	}
	key := string(inner)
	if escaped {
		key = decodedJSONKey(raw, true)
	}
	if s.rules.FoldCase {
		key = strings.ToLower(key)
	}
	return []byte(key)
}

const (
	everyByte = 0x0101010101010101
	highBits  = 0x8080808080808080
)

// str moves past a string and reports whether it holds an escape. Prompts are
// almost all string, so it looks at eight bytes at a time for the three things
// that matter inside one: a quote, a backslash and a control character. As with
// json.Valid, bytes that are not UTF-8 pass.
func (s *jsonScan) str() (escaped, ok bool) {
	b, i := s.b, s.i+1
	for {
		for i+8 <= len(b) {
			x := binary.LittleEndian.Uint64(b[i:])
			quote, slash := x^('"'*everyByte), x^('\\'*everyByte)
			// The lowest high bit set marks the first byte that is one of the
			// three. A borrow can set bits above it, never below.
			found := ((x-' '*everyByte)&^x | (quote-everyByte)&^quote | (slash-everyByte)&^slash) & highBits
			if found != 0 {
				i += bits.TrailingZeros64(found) >> 3
				break
			}
			i += 8
		}
		if i >= len(b) {
			return escaped, false
		}
		c := b[i]
		if c == '\\' && i+1 < len(b) {
			escaped = true
			if shortEscape[b[i+1]] {
				i += 2
				continue
			}
			if b[i+1] != 'u' || i+6 > len(b) || !isHex(b[i+2]) || !isHex(b[i+3]) || !isHex(b[i+4]) || !isHex(b[i+5]) {
				return escaped, false
			}
			i += 6
			continue
		}
		if c == '"' {
			s.i = i + 1
			return escaped, true
		}
		if c == '\\' || c < ' ' {
			return escaped, false
		}
		i++ // one of the last seven bytes of the document
	}
}

// shortEscape holds the characters that make an escape with the backslash before them.
var shortEscape = [256]bool{'"': true, '\\': true, '/': true, 'b': true, 'f': true, 'n': true, 'r': true, 't': true}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func (s *jsonScan) literal(word string) bool {
	if len(s.b)-s.i < len(word) || string(s.b[s.i:s.i+len(word)]) != word {
		return false
	}
	s.i += len(word)
	return true
}

func (s *jsonScan) number() bool {
	if s.b[s.i] == '-' {
		s.i++
	}
	if s.i < len(s.b) && s.b[s.i] == '0' {
		s.i++
	} else if !s.digits() {
		return false
	}
	if s.i < len(s.b) && s.b[s.i] == '.' {
		s.i++
		if !s.digits() {
			return false
		}
	}
	if s.i < len(s.b) && (s.b[s.i] == 'e' || s.b[s.i] == 'E') {
		s.i++
		if s.i < len(s.b) && (s.b[s.i] == '+' || s.b[s.i] == '-') {
			s.i++
		}
		return s.digits()
	}
	return true
}

// digits moves past one or more digits.
func (s *jsonScan) digits() bool {
	start := s.i
	for s.i < len(s.b) && '0' <= s.b[s.i] && s.b[s.i] <= '9' {
		s.i++
	}
	return s.i > start
}
