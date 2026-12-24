package sqlstore

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// unstorableListed is how many rows a report names. Its count covers all.
const unstorableListed = 100

// UnstorableRow names a source row with text that PostgreSQL cannot store: a
// zero byte or bytes that are not UTF-8. SQLite takes any bytes as text.
type UnstorableRow struct {
	Table    string `json:"table"`
	TenantID string `json:"tenant_id,omitempty"`
	// Key holds the other key columns, joined by a slash.
	Key     string   `json:"key"`
	Columns []string `json:"columns"`
}

// unstorableRows checks every text that a copy would read. It returns the
// first rows that PostgreSQL would refuse, and the number of all of them.
func unstorableRows(ctx context.Context, src *Store, snap querier, tables []migrateTableSpec, nowUS int64) ([]UnstorableRow, int64, error) {
	var listed []UnstorableRow
	var total int64
	for _, spec := range tables {
		_, _, err := readTable(ctx, src, snap, spec, nowUS, func(vals []any) error {
			var columns []string
			for i, c := range spec.cols {
				if text, ok := vals[i].(string); ok && !storableText(text) {
					columns = append(columns, c.name)
				}
			}
			if len(columns) == 0 {
				return nil
			}
			if total++; total <= unstorableListed {
				tenant, key := rowKey(spec, vals)
				listed = append(listed, UnstorableRow{Table: spec.name, TenantID: tenant, Key: key, Columns: columns})
			}
			return nil
		})
		if err != nil {
			return nil, 0, fmt.Errorf("read %s: %w", spec.name, err)
		}
	}
	return listed, total, nil
}

func rowKey(spec migrateTableSpec, vals []any) (tenant, key string) {
	var parts []string
	for _, name := range strings.Split(spec.orderBy, ", ") {
		i := slices.IndexFunc(spec.cols, func(c migrateCol) bool { return c.name == name })
		text := escapeText(fmt.Sprint(vals[i]), false)
		if name == "tenant_id" {
			tenant = text
		} else {
			parts = append(parts, text)
		}
	}
	return tenant, strings.Join(parts, "/")
}

func storableText(s string) bool { return utf8.ValidString(s) && !strings.Contains(s, "\x00") }

// escapeText writes each byte that PostgreSQL cannot store as \x and two hex
// digits. In a JSON document the backslash is doubled: the document stays
// valid, and its reader finds the same text as in any other column.
func escapeText(s string, inJSON bool) string {
	if storableText(s) {
		return s
	}
	format := `\x%02x`
	if inJSON {
		format = `\\x%02x`
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == 0 || r == utf8.RuneError && size == 1 {
			fmt.Fprintf(&b, format, s[i])
		} else {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}
