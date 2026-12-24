package sqlstore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseAddress(t *testing.T) {
	t.Setenv("PGHOST", "")
	t.Setenv("PGUSER", "")
	cwd, _ := os.Getwd()
	const secret = "pa ss=w0rd"
	for _, tc := range []struct {
		in, want string
		dialect  Dialect
	}{
		{"/var/lib/aiplex/a.db", "/var/lib/aiplex/a.db", DialectSQLite},
		{"a.db", filepath.Join(cwd, "a.db"), DialectSQLite},
		{"sqlite:///tmp/a.db", "/tmp/a.db", DialectSQLite},
		{"sqlite:/tmp/a=b.db", "/tmp/a=b.db", DialectSQLite},
		{"file:/tmp/a%20b.db", "/tmp/a b.db", DialectSQLite},
		{"file:///tmp/a.db", "/tmp/a.db", DialectSQLite},
		{"postgres://u:" + "pa%20ss%3Dw0rd" + "@db.example:5432/aiplex?sslmode=disable", "postgres://u@db.example:5432/aiplex", DialectPostgres},
		{"PostgreSQL://u@db.example/aiplex?sslmode=disable&search_path=blue", "postgres://u@db.example:5432/aiplex?search_path=blue", DialectPostgres},
		{"host=db.example port=6432 dbname=aiplex user=u password='" + secret + "' sslmode=disable", "postgres://u@db.example:6432/aiplex", DialectPostgres},
		{"user=u password='" + secret + "' dbname=aiplex host=/run/pg sslmode=disable", "postgres://u@/aiplex?host=%2Frun%2Fpg", DialectPostgres},
		{"postgres://u:w0?rd#@db.example/aiplex", "postgres://u@db.example:5432/aiplex", DialectPostgres},
		{"postgres:///aiplex?host=/run/pg&user=a@b.example&password=w0@rd", "postgres://a%40b.example@/aiplex?host=%2Frun%2Fpg", DialectPostgres},
	} {
		got, err := ParseAddress(tc.in)
		if err != nil || got.Dialect != tc.dialect || got.String() != tc.want {
			t.Errorf("ParseAddress(%q) = %q %q, %v; want %q %q", tc.in, got.Dialect, got, err, tc.dialect, tc.want)
		}
		if strings.Contains(got.String(), "w0rd") {
			t.Errorf("ParseAddress(%q) shows the password: %s", tc.in, got)
		}
	}
	for _, in := range []string{
		"", "  ", ":memory:", "file::memory:", "file:x.db?mode=memory", "a.db?_pragma=x",
		"mysql://u:w0rd@db/x", "mysql:x", "backup:2026.db", "backup=2026.db", "user=u password=w0rd",
		"postgres:5432/db", "postgres://u:w0/rd@db.example/x", "postgres://u:w0rd@db.example:x/y", "sqlite:", "host=x port=no",
		"postgres://u:pass@w0rd@db.example/x", "postgres://u:pass@w0,rd@db.example/x", "POSTGRESQL://u:123/w0rd@db.example/x",
		"postgres://u:?@w0rd@db.example/x", "postgres://u:pass@w0?r=d@db.example/x",
	} {
		if got, err := ParseAddress(in); err == nil {
			t.Errorf("ParseAddress(%q) = %q, want a refusal", in, got)
		} else if strings.Contains(err.Error(), "w0") {
			t.Errorf("ParseAddress(%q) error shows the password: %v", in, err)
		}
	}
}

// The driver ends the user and password of a URL at the first @. It takes what
// follows for the host, and would name it in its errors.
func TestOpenPostgresKeepsAMisreadPasswordToItself(t *testing.T) {
	_, err := Open(t.Context(), DialectPostgres, "postgres://u:pass@w0rd@127.0.0.1:1/x")
	if err == nil || strings.Contains(err.Error(), "w0rd") || !strings.Contains(err.Error(), "%40") {
		t.Errorf("got %v", err)
	}
	// Another address that cannot be reached is reported as before, also a socket in
	// a directory with an @.
	for _, dsn := range []string{"postgres://u:w0rd@127.0.0.1:1/x", "postgres:///x?host=/none/pg@17&user=u"} {
		if _, err := Open(t.Context(), DialectPostgres, dsn); err == nil || !strings.Contains(err.Error(), "ping postgres store") || strings.Contains(err.Error(), "w0rd") {
			t.Errorf("%s: %v", dsn, err)
		}
	}
}

// AIPLEX_SQLITE_PATH and AIPLEX_DATABASE_URL are easy to swap. A SQLite store
// must not create a file named after a PostgreSQL address.
func TestOpenSQLiteRefusesPostgresAddress(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, dsn := range []string{"postgres://u:w0rd@db.example/x", "host=db.example dbname=x password=w0rd"} {
		s, err := Open(context.Background(), DialectSQLite, dsn)
		if err == nil {
			_ = s.Close()
			t.Fatalf("Open(sqlite, %q) succeeded", dsn)
		}
		if strings.Contains(err.Error(), "w0rd") {
			t.Fatalf("error shows the password: %v", err)
		}
	}
	if left, _ := os.ReadDir("."); len(left) != 0 {
		t.Fatalf("left %v behind", left)
	}
}
