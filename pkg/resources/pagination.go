package resources

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/pagination"
)

const DefaultLimit = 100
const MaxLimit = 1000

var ErrInvalidQuery = errors.New("invalid resource page query")

type Query struct {
	Limit  int
	Cursor string
	Prefix string
}
type Page = pagination.Page[Record]

// PagedStore is an additive capability. Store.List remains available for callers
// and external adapters that require the legacy complete slice contract.
type PagedStore interface {
	ListPage(context.Context, string, string, Query) (Page, error)
}

type resourceCursor struct {
	Tenant string `json:"t"`
	Kind   string `json:"k"`
	Prefix string `json:"p,omitempty"`
	ID     string `json:"i"`
}

func EncodeCursor(tenant, kind, id string) string {
	return EncodeCursorWithPrefix(tenant, kind, "", id)
}

func EncodeCursorWithPrefix(tenant, kind, prefix, id string) string {
	raw, _ := json.Marshal(resourceCursor{Tenant: tenant, Kind: kind, Prefix: prefix, ID: id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// PrefixUpperBound computes the exclusive upper bound for a UTF-8 prefix range
// scan [prefix, upper) in lexicographical UTF-8 / byte order. It skips UTF-16
// surrogate codepoints (U+D800..U+DFFF -> U+E000) and returns ("", false) when
// prefix is empty, invalid UTF-8, or consists solely of U+10FFFF runes.
func PrefixUpperBound(prefix string) (string, bool) {
	if prefix == "" || !utf8.ValidString(prefix) {
		return "", false
	}
	b := []byte(prefix)
	for len(b) > 0 {
		r, size := utf8.DecodeLastRune(b)
		if r < utf8.MaxRune {
			next := r + 1
			if next >= 0xD800 && next <= 0xDFFF {
				next = 0xE000
			}
			var enc [utf8.UTFMax]byte
			n := utf8.EncodeRune(enc[:], next)
			return string(b[:len(b)-size]) + string(enc[:n]), true
		}
		b = b[:len(b)-size]
	}
	return "", false
}

// NormalizeQuery binds a cursor to the authenticated namespace, not to caller
// supplied tenant data, and returns the exclusive logical ID seek position.
func NormalizeQuery(tenant, kind string, q Query) (limit int, after string, err error) {
	if tenant == "" || kind == "" || q.Limit < 0 || q.Limit > MaxLimit || len(q.Prefix) > 512 || !utf8.ValidString(q.Prefix) {
		return 0, "", ErrInvalidQuery
	}
	limit = q.Limit
	if limit == 0 {
		limit = DefaultLimit
	}
	if q.Cursor == "" {
		return limit, "", nil
	}
	if len(q.Cursor) > 4096 {
		return 0, "", ErrInvalidQuery
	}
	raw, e := base64.RawURLEncoding.DecodeString(q.Cursor)
	var cursor resourceCursor
	if e != nil || json.Unmarshal(raw, &cursor) != nil || cursor.Tenant != tenant || cursor.Kind != kind || cursor.Prefix != q.Prefix || cursor.ID == "" || len(cursor.ID) > 512 {
		return 0, "", ErrInvalidQuery
	}
	return limit, cursor.ID, nil
}

// ListPage prefers bounded backend paging. The compatibility fallback materializes
// List for third-party legacy stores; all bundled adapters implement PagedStore.
func ListPage(ctx context.Context, store Store, tenant, kind string, q Query) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if paged, ok := store.(PagedStore); ok {
		return paged.ListPage(ctx, tenant, kind, q)
	}
	limit, after, err := NormalizeQuery(tenant, kind, q)
	if err != nil {
		return Page{}, err
	}
	records, err := store.List(ctx, tenant, kind)
	if err != nil {
		return Page{}, err
	}
	sort.Slice(records, func(i, j int) bool { return records[i].ID < records[j].ID })
	page := Page{Records: []Record{}, Scanned: len(records)}
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		if record.TenantID != tenant || record.Kind != kind {
			return Page{}, errors.New("resource namespace mismatch")
		}
		if q.Prefix != "" && !strings.HasPrefix(record.ID, q.Prefix) {
			continue
		}
		if record.ID <= after {
			continue
		}
		if len(page.Records) == limit {
			page.NextCursor = EncodeCursorWithPrefix(tenant, kind, q.Prefix, page.Records[len(page.Records)-1].ID)
			break
		}
		page.Records = append(page.Records, record)
	}
	return page, nil
}

func (s *MemoryStore) ListPage(ctx context.Context, tenant, kind string, q Query) (Page, error) {
	limit, after, err := NormalizeQuery(tenant, kind, q)
	if err != nil {
		return Page{}, err
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := make([]string, 0)
	for key, record := range s.records {
		if record.TenantID != tenant || record.Kind != kind || record.ID <= after || s.deleted[key] {
			continue
		}
		if q.Prefix != "" && !strings.HasPrefix(record.ID, q.Prefix) {
			continue
		}
		ids = append(ids, record.ID)
	}
	sort.Strings(ids)
	page := Page{Records: make([]Record, 0, min(limit, len(ids))), Scanned: len(ids)}
	for _, id := range ids[:min(limit, len(ids))] {
		page.Records = append(page.Records, clone(s.records[key{tenant, kind, id}]))
	}
	if len(ids) > limit {
		page.NextCursor = EncodeCursorWithPrefix(tenant, kind, q.Prefix, page.Records[len(page.Records)-1].ID)
	}
	return page, nil
}
