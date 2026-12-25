// Package memplex implements tenant-scoped, ACL-controlled, bounded,
// hook-screened agent memory namespaces and entries backed by pkg/resources.Store.
package memplex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

const (
	// KindNamespace is the resources.Store kind for memory namespace metadata.
	KindNamespace = "memory-namespace"
	// KindEntry is the resources.Store kind for individual memory entries.
	KindEntry = "memory-entry"

	DefaultMaxEntries    = 500
	MaxEntriesLimit      = 5000
	DefaultMaxValueBytes = 64 << 10  // 64 KiB
	MaxValueBytesLimit   = 256 << 10 // 256 KiB
	DefaultMaxTTLSeconds = 30 * 86400
	MaxTTLSecondsLimit   = 100 * 365 * 86400

	MaxKeyLength            = 256
	MaxEmbeddingDims        = 1536
	DefaultListLimit        = 100
	MaxListLimit            = 500
	DefaultSearchLimit      = 20
	MaxSearchLimit          = 50
	MaxTags                 = 16
	MaxDisplayNameBytes     = 256
	MaxDescriptionBytes     = 2048
	MaxSourceRequestIDBytes = 256

	entryDigestPrefix = "aiplex-memplex-entry-v1\x00"
)

var (
	ErrNotFound         = errors.New("memplex: not found")
	ErrAlreadyExists    = errors.New("memplex: already exists")
	ErrConflict         = errors.New("memplex: revision conflict")
	ErrInvalid          = errors.New("memplex: invalid input")
	ErrUnauthorized     = errors.New("memplex: unauthorized")
	ErrForbidden        = errors.New("memplex: forbidden")
	ErrHookDenied       = errors.New("memplex: content denied by hook")
	ErrCapacityExceeded = errors.New("memplex: namespace entry limit exceeded")

	namespaceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	tagKeyPattern      = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,31}$`)
)

// HookFunc screens a text before an entry is stored, and returns what to store instead or
// "" to leave it as it is. It gets the text of the entry and each string in its JSON value.
// The names of members and the numbers in a value come together, a line each, and can be
// refused but not replaced. Returning denied=true or a non-nil err fails closed without
// writing.
type HookFunc func(ctx context.Context, text string) (redacted string, denied bool, reason string, err error)

// NamespaceSpec configures a tenant-scoped memory namespace, its bounds, TTLs, and ACLs.
type NamespaceSpec struct {
	ID                string             `json:"id"`
	TenantID          string             `json:"tenant_id,omitempty"`
	DisplayName       string             `json:"display_name,omitempty"`
	Description       string             `json:"description,omitempty"`
	Visibility        sharing.Visibility `json:"visibility"`
	Owner             sharing.Owner      `json:"owner"`
	Grants            []sharing.Grant    `json:"grants,omitempty"`
	Provenance        sharing.Provenance `json:"provenance,omitempty"`
	MaxEntries        int                `json:"max_entries"`
	MaxValueBytes     int                `json:"max_value_bytes"`
	DefaultTTLSeconds int                `json:"default_ttl_seconds,omitempty"`
	MaxTTLSeconds     int                `json:"max_ttl_seconds"`
	Tags              map[string]string  `json:"tags,omitempty"`
	EnableHooks       *bool              `json:"enable_hooks,omitempty"`
	Revision          uint64             `json:"revision"`
	CreatedAt         time.Time          `json:"created_at"`
	UpdatedAt         time.Time          `json:"updated_at"`
}

// HooksEnabled reports whether pre-write content screening hooks are active for this namespace.
func (n NamespaceSpec) HooksEnabled() bool {
	return n.EnableHooks == nil || *n.EnableHooks
}

// Clone returns a deep copy of NamespaceSpec.
func (n *NamespaceSpec) Clone() *NamespaceSpec {
	if n == nil {
		return nil
	}
	cp := *n
	cp.Grants = sharing.CloneGrants(n.Grants)
	cp.Provenance = n.Provenance.Clone()
	if len(n.Tags) > 0 {
		cp.Tags = make(map[string]string, len(n.Tags))
		for k, v := range n.Tags {
			cp.Tags[k] = v
		}
	}
	if n.EnableHooks != nil {
		b := *n.EnableHooks
		cp.EnableHooks = &b
	}
	return &cp
}

// Entry represents a single stored memory record within a namespace.
type Entry struct {
	TenantID           string            `json:"tenant_id,omitempty"`
	Namespace          string            `json:"namespace"`
	Key                string            `json:"key"`
	Value              json.RawMessage   `json:"value,omitempty"`
	Text               string            `json:"text,omitempty"`
	Tags               map[string]string `json:"tags,omitempty"`
	Embedding          []float32         `json:"embedding,omitempty"`
	ContentDigest      string            `json:"content_digest"`
	WrittenByPrincipal string            `json:"written_by_principal,omitempty"`
	WrittenByActor     string            `json:"written_by_actor,omitempty"`
	WrittenByKind      string            `json:"written_by_kind,omitempty"`
	SourceRequestID    string            `json:"source_request_id,omitempty"`
	CreatedAt          time.Time         `json:"created_at"`
	UpdatedAt          time.Time         `json:"updated_at"`
	ExpiresAt          *time.Time        `json:"expires_at,omitempty"`
	Revision           uint64            `json:"revision"`
}

// IsExpired reports whether the entry has expired at time now.
func (e *Entry) IsExpired(now time.Time) bool {
	return e != nil && e.ExpiresAt != nil && !now.Before(*e.ExpiresAt)
}

// Clone returns a deep copy of Entry.
func (e *Entry) Clone() *Entry {
	if e == nil {
		return nil
	}
	cp := *e
	if e.Value != nil {
		cp.Value = append(json.RawMessage(nil), e.Value...)
	}
	if len(e.Tags) > 0 {
		cp.Tags = make(map[string]string, len(e.Tags))
		for k, v := range e.Tags {
			cp.Tags[k] = v
		}
	}
	if e.Embedding != nil {
		cp.Embedding = append([]float32(nil), e.Embedding...)
	}
	if e.ExpiresAt != nil {
		t := e.ExpiresAt.UTC()
		cp.ExpiresAt = &t
	}
	return &cp
}

// ListNamespacesFilter narrows ListNamespaces results within a tenant.
type ListNamespacesFilter struct {
	OwnerPrincipalID string
	OwnerGroup       string
	Visibility       sharing.Visibility
	Tags             map[string]string
	Query            string
}

// UpdateNamespaceInput specifies fields to modify on an existing namespace.
type UpdateNamespaceInput struct {
	DisplayName       *string           `json:"display_name,omitempty"`
	Description       *string           `json:"description,omitempty"`
	MaxEntries        *int              `json:"max_entries,omitempty"`
	MaxValueBytes     *int              `json:"max_value_bytes,omitempty"`
	DefaultTTLSeconds *int              `json:"default_ttl_seconds,omitempty"`
	MaxTTLSeconds     *int              `json:"max_ttl_seconds,omitempty"`
	Tags              map[string]string `json:"tags,omitempty"`
	ClearTags         bool              `json:"clear_tags,omitempty"`
	EnableHooks       *bool             `json:"enable_hooks,omitempty"`
	ExpectedRevision  uint64            `json:"expected_revision,omitempty"`
}

// PutEntryInput specifies a memory entry write.
type PutEntryInput struct {
	Namespace        string            `json:"namespace"`
	Key              string            `json:"key"`
	Value            json.RawMessage   `json:"value,omitempty"`
	Text             string            `json:"text,omitempty"`
	Tags             map[string]string `json:"tags,omitempty"`
	Embedding        []float32         `json:"embedding,omitempty"`
	TTLSeconds       int               `json:"ttl_seconds,omitempty"`
	ExpiresAt        *time.Time        `json:"expires_at,omitempty"`
	SourceRequestID  string            `json:"source_request_id,omitempty"`
	ExpectedRevision *uint64           `json:"expected_revision,omitempty"`
}

// ListEntriesQuery filters and paginates live entries within a namespace.
type ListEntriesQuery struct {
	Namespace string
	Prefix    string
	Tag       string
	Tags      map[string]string
	Limit     int
	Cursor    string
}

// EntryPage holds one bounded page of sorted live entries.
type EntryPage struct {
	Entries    []*Entry `json:"entries"`
	NextCursor string   `json:"next_cursor,omitempty"`
}

// SearchQuery ranks live entries within a namespace using lexical overlap and
// optional normalized cosine similarity.
type SearchQuery struct {
	Namespace      string            `json:"namespace"`
	Query          string            `json:"query,omitempty"`
	QueryEmbedding []float32         `json:"query_embedding,omitempty"`
	Prefix         string            `json:"prefix,omitempty"`
	Tag            string            `json:"tag,omitempty"`
	Tags           map[string]string `json:"tags,omitempty"`
	Limit          int               `json:"limit,omitempty"`
}

// SearchResult pairs a relevance score in [0, 1] with a matching live Entry.
type SearchResult struct {
	Score float64 `json:"score"`
	Entry *Entry  `json:"entry"`
}

// ValidNamespaceID reports whether id is a valid, delimiter-safe namespace identifier.
func ValidNamespaceID(id string) bool {
	return id != "." && id != ".." && !strings.Contains(id, "..") && namespaceIDPattern.MatchString(id)
}

// ValidateKey checks that key is 1..256 bytes of valid relative '/' segments
// over [A-Za-z0-9._/-] with no '..', no leading/trailing '/', no '//', and no control/NUL bytes.
func ValidateKey(key string) error {
	if key == "" || len(key) > MaxKeyLength {
		return fmt.Errorf("%w: key must be 1..%d bytes", ErrInvalid, MaxKeyLength)
	}
	if !utf8.ValidString(key) {
		return fmt.Errorf("%w: key must be valid UTF-8", ErrInvalid)
	}
	if strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") {
		return fmt.Errorf("%w: key %q must not have leading or trailing '/'", ErrInvalid, key)
	}
	if strings.Contains(key, "..") {
		return fmt.Errorf("%w: key %q must not contain '..'", ErrInvalid, key)
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		ok := (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '/' || c == '-'
		if !ok {
			return fmt.Errorf("%w: key contains invalid character", ErrInvalid)
		}
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: key %q contains invalid segment %q", ErrInvalid, key, seg)
		}
	}
	return nil
}

// EntryRecordID returns the canonical resources.Store record ID for (namespace, key):
// "<namespace>/<sha256(key)>".
func EntryRecordID(namespace, key string) string {
	sum := sha256.Sum256([]byte(key))
	return namespace + "/" + hex.EncodeToString(sum[:])
}

// ValidateEmbedding validates embedding dimension bounds (<= 1536) and rejects NaN/Inf.
func ValidateEmbedding(emb []float32) ([]float32, error) {
	if len(emb) == 0 {
		return nil, nil
	}
	if len(emb) > MaxEmbeddingDims {
		return nil, fmt.Errorf("%w: embedding dimensions %d exceed maximum %d", ErrInvalid, len(emb), MaxEmbeddingDims)
	}
	out := make([]float32, len(emb))
	for i, v := range emb {
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("%w: embedding contains NaN or Inf at index %d", ErrInvalid, i)
		}
		if v == 0 {
			out[i] = 0
		} else {
			out[i] = v
		}
	}
	return out, nil
}

// ComputeContentDigest returns the canonical "sha256:<hex>" digest over value and text.
func ComputeContentDigest(value json.RawMessage, text string) (string, error) {
	var canonicalVal []byte
	if len(bytes.TrimSpace(value)) > 0 {
		var err error
		canonicalVal, err = canonicalizeJSONBytes(value)
		if err != nil {
			return "", fmt.Errorf("%w: invalid json value: %v", ErrInvalid, err)
		}
	}
	h := sha256.New()
	_, _ = h.Write([]byte(entryDigestPrefix))
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(canonicalVal)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(canonicalVal)
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(text)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(text))
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func canonicalizeJSONBytes(raw []byte) ([]byte, error) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		return nil, errors.New("trailing JSON data")
	}
	var buf bytes.Buffer
	if err := writeCanonicalJSON(&buf, v); err != nil {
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
		buf.WriteString(x.String())
	case string:
		enc := json.NewEncoder(buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(x); err != nil {
			return err
		}
		if b := buf.Bytes(); len(b) > 0 && b[len(b)-1] == '\n' {
			buf.Truncate(len(b) - 1)
		}
	case []any:
		buf.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonicalJSON(buf, item); err != nil {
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

func validateBoundedText(s string, maxBytes int, field string, allowNewline bool) error {
	if s == "" {
		return nil
	}
	if len(s) > maxBytes || !utf8.ValidString(s) {
		return fmt.Errorf("%w: %s exceeds %d bytes or is invalid UTF-8", ErrInvalid, field, maxBytes)
	}
	for _, r := range s {
		if r == 0 || r == 0x7f || (r < 0x20 && (!allowNewline || (r != '\n' && r != '\t'))) {
			return fmt.Errorf("%w: %s contains control characters", ErrInvalid, field)
		}
	}
	return nil
}

func validateTags(tags map[string]string) (map[string]string, error) {
	if len(tags) == 0 {
		return nil, nil
	}
	if len(tags) > MaxTags {
		return nil, fmt.Errorf("%w: tags bounded to %d entries", ErrInvalid, MaxTags)
	}
	out := make(map[string]string, len(tags))
	for k, v := range tags {
		if !tagKeyPattern.MatchString(k) {
			return nil, fmt.Errorf("%w: invalid tag key %q", ErrInvalid, k)
		}
		if v == "" || len(v) > 128 || !utf8.ValidString(v) || strings.TrimSpace(v) != v {
			return nil, fmt.Errorf("%w: invalid tag value for %q", ErrInvalid, k)
		}
		for _, r := range v {
			if r < 0x20 || r == 0x7f {
				return nil, fmt.Errorf("%w: tag value for %q contains control characters", ErrInvalid, k)
			}
		}
		out[k] = v
	}
	return out, nil
}
