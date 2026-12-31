package sqlstore

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestSQLiteReadDSN(t *testing.T) {
	const added = "_busy_timeout=5000&_query_only=1"
	for name, tc := range map[string]struct{ dsn, want string }{
		"path":               {"a.db?_txlock=immediate", "a.db?_txlock=immediate&" + added},
		"path without query": {"a.db", "a.db?" + added},
		"path with mode":     {"a.db?mode=memory", "a.db?mode=memory&" + added}, // a disk file
		"file URI":           {"file:a.db?mode=rwc", "file:a.db?mode=rwc&" + added},
		"replaced options": {
			"a.db?_timeout=1&_query_only=0&_journal_mode=DELETE&_pragma=busy_timeout(1)&_pragma=Journal_Mode%3DDELETE&_pragma=cache_size(9)",
			"a.db?_pragma=cache_size(9)&" + added,
		},
		"memory":            {":memory:?_txlock=immediate", ""},
		"memory URI":        {"file::memory:?cache=shared", ""},
		"named memory URI":  {"file:x?mode=memory&cache=shared", ""},
		"temporary":         {"file:?_txlock=immediate", ""},
		"shared cache file": {"file:a.db?cache=shared", ""},
		"literal question":  {"?a.db", ""},
	} {
		got, err := sqliteReadDSN(tc.dsn)
		if err != nil || got != tc.want {
			t.Errorf("%s: sqliteReadDSN(%q) = %q, %v; want %q", name, tc.dsn, got, err, tc.want)
		}
	}
}

func TestSQLiteReadConnectionsOnlyForFiles(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.db")
	// nolock keeps the database out of WAL mode.
	noWAL := sqliteTestFileURI(filepath.Join(t.TempDir(), "nowal.db"))
	noWAL.RawQuery = "nolock=1"
	// The writer of an exclusive database keeps the file to itself.
	exclusive := filepath.Join(t.TempDir(), "exclusive.db") + "?_pragma=locking_mode(EXCLUSIVE)"
	for _, tc := range []struct {
		dsn  string
		want bool
	}{
		{file, true},
		{sqliteTestFileURI(file).String(), true},
		{":memory:", false},
		{"file::memory:?cache=shared", false},
		{"file:reads-named?mode=memory&cache=shared", false},
		{noWAL.String(), false},
		{exclusive, false},
	} {
		s, err := Open(context.Background(), DialectSQLite, tc.dsn)
		if err != nil {
			t.Fatalf("%s: %v", tc.dsn, err)
		}
		if got := s.reader != nil; got != tc.want {
			t.Errorf("%s: read pool = %v, want %v", tc.dsn, got, tc.want)
		}
		if err := s.Close(); err != nil {
			t.Errorf("%s: close: %v", tc.dsn, err)
		}
		if tc.want && s.reader.Ping() == nil {
			t.Errorf("%s: Close left the read pool open", tc.dsn)
		}
	}
}

func TestSQLiteReadConnectionsRefuseWrites(t *testing.T) {
	ctx := context.Background()
	// The caller's options must not reopen a reader for writing.
	uri := sqliteTestFileURI(filepath.Join(t.TempDir(), "a.db"))
	uri.RawQuery = "_query_only=0&_pragma=query_only(0)&_timeout=1"
	s, err := Open(ctx, DialectSQLite, uri.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	// Hold every connection of the pool, so that each one is checked.
	for range maxReadConns {
		conn, err := s.reader.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_, err = conn.ExecContext(ctx, `DELETE FROM module_resources`)
		if err == nil || !strings.Contains(err.Error(), "readonly") {
			t.Fatalf("a read connection accepted a write: %v", err)
		}
		var queryOnly, busy int
		if err := conn.QueryRowContext(ctx, `PRAGMA query_only`).Scan(&queryOnly); err != nil || queryOnly != 1 {
			t.Fatalf("query_only = %d, %v", queryOnly, err)
		}
		if err := conn.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busy); err != nil || busy != 5000 {
			t.Fatalf("busy_timeout = %d, %v", busy, err)
		}
	}
}

// Resource reads must not wait for the writer's connection.
func TestSQLiteResourceReadsRunBesideAnOpenWrite(t *testing.T) {
	ctx := context.Background()
	s := openStatementStore(t)
	rec := resources.Record{TenantID: "acme", Kind: "model-surface", ID: "a", Spec: json.RawMessage(`{"n":1}`)}
	saved, err := s.ModuleResources().Put(ctx, rec, 0)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE module_resources SET revision = 99`); err != nil {
		t.Fatal(err)
	}
	// A read on the writer's connection would fail here with a deadline error.
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := readBack(readCtx, s.ModuleResources(), saved); err != nil {
		t.Fatal(err)
	}
}

// readBack checks that Get, List, a prefix page and KindFingerprints all see
// want as the latest write.
func readBack(ctx context.Context, store resources.Store, want resources.Record) error {
	got, err := store.Get(ctx, want.TenantID, want.Kind, want.ID)
	if err != nil || got.Revision != want.Revision {
		return fmt.Errorf("get: revision %d, want %d: %v", got.Revision, want.Revision, err)
	}
	list, err := store.List(ctx, want.TenantID, want.Kind)
	if err != nil {
		return fmt.Errorf("list: %w", err)
	}
	page, err := store.(resources.PagedStore).ListPage(ctx, want.TenantID, want.Kind, resources.Query{Prefix: want.ID})
	if err != nil {
		return fmt.Errorf("prefix page: %w", err)
	}
	for _, records := range [][]resources.Record{list, page.Records} {
		found := false
		for _, r := range records {
			found = found || (r.ID == want.ID && r.Revision == want.Revision)
		}
		if !found {
			return fmt.Errorf("%s revision %d missing from a list", want.ID, want.Revision)
		}
	}
	prints, err := store.(resources.KindFingerprinter).KindFingerprints(ctx, want.TenantID)
	if err != nil || prints[want.Kind] == "none" {
		return fmt.Errorf("fingerprints: %q %v", prints[want.Kind], err)
	}
	return nil
}

func TestSQLiteReadsSeeCommittedWrites(t *testing.T) {
	ctx := context.Background()
	s := openStatementStore(t)
	store := s.ModuleResources()
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			rec := resources.Record{TenantID: "acme", Kind: "model-surface", ID: fmt.Sprintf("w%d", w), Spec: json.RawMessage(`{}`)}
			revision := uint64(0)
			last := "none"
			for range 50 {
				saved, err := store.Put(ctx, rec, revision)
				if err == nil {
					revision = saved.Revision
					err = readBack(ctx, store, saved)
				}
				if err != nil {
					t.Error(err)
					return
				}
				prints, err := store.(resources.KindFingerprinter).KindFingerprints(ctx, "acme")
				if err != nil || prints[rec.Kind] == last {
					t.Errorf("fingerprint did not move past %q: %v", last, err)
					return
				}
				last = prints[rec.Kind]
			}
		})
	}
	wg.Wait()
}
