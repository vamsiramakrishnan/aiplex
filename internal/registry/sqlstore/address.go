package sqlstore

import (
	"errors"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Address names one AIPlex database. String never holds a password, so an
// Address may be printed, logged and quoted in errors. The text it was parsed
// from may not.
type Address struct {
	Dialect Dialect
	dsn     string // PostgreSQL: as given. SQLite: the file name.
	display string
}

func (a Address) String() string { return a.display }

var (
	// Two characters at least, so that C:\aiplex.db stays a path.
	addressScheme = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]+):`)
	// libpq keywords. An address that names no host, database or service is not
	// recognized: every missing keyword would silently take a local default.
	keywordAddress = regexp.MustCompile(`(?s)^\s*([a-z_]+\s*=.*\s)?(host|hostaddr|dbname|service)\s*=`)
	// The parser ends the user and password of a URL at the first @, and looks for
	// none after a /. With another @ the URL can be read in two ways, and part of a
	// password could be shown as the host or the database.
	ambiguousURL = regexp.MustCompile(`(?s)^[a-z]+://[^@/]*(@.*|/[^?]*)@`)

	errAddressForm = errors.New("not a database address this command knows: use a file path, sqlite:<path>, postgres://user@host:5432/database, or host=... dbname=...")
)

// namesPostgres reports whether v is written as a PostgreSQL address.
func namesPostgres(v string) bool {
	scheme := ""
	if m := addressScheme.FindStringSubmatch(strings.TrimSpace(v)); m != nil {
		scheme = strings.ToLower(m[1])
	}
	return scheme == "postgres" || scheme == "postgresql" || keywordAddress.MatchString(v)
}

// ParseAddress decides which database a string names. It is the only place
// that does. A string that could be read two ways is refused, never taken for
// the name of a new SQLite file.
func ParseAddress(raw string) (Address, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return Address{}, errors.New("a database address is required")
	}
	if namesPostgres(v) {
		return postgresAddress(v)
	}
	scheme := ""
	if m := addressScheme.FindStringSubmatch(v); m != nil {
		scheme = strings.ToLower(m[1])
	}
	switch {
	case scheme == "sqlite":
		return sqliteAddress(strings.TrimPrefix(v[len("sqlite:"):], "//"))
	case scheme == "file":
		return sqliteAddress("file:" + v[len("file:"):])
	case scheme != "" || strings.Contains(v, "="):
		return Address{}, errAddressForm
	default:
		return sqliteAddress(v)
	}
}

func postgresAddress(v string) (Address, error) {
	if m := addressScheme.FindStringSubmatch(v); m != nil {
		// pgx compares the scheme case-sensitively. It would read POSTGRES://db/x
		// as keywords and connect to the local default server.
		v = strings.ToLower(m[1]) + v[len(m[1]):]
	}
	cfg, err := pgconn.ParseConfig(v)
	if err != nil || ambiguousURL.MatchString(v) {
		// The parser's own message can quote part of an unescaped password.
		return Address{}, errors.New("not a valid PostgreSQL address: use postgres://user@host:5432/database or host=... dbname=... (percent-encode special characters in a URL, or set PGPASSWORD)")
	}
	shown := url.URL{Scheme: "postgres", User: url.User(cfg.User), Path: "/" + cfg.Database}
	query := url.Values{}
	if strings.HasPrefix(cfg.Host, "/") {
		query.Set("host", cfg.Host)
	} else {
		shown.Host = net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port)))
	}
	if path := cfg.RuntimeParams["search_path"]; path != "" {
		query.Set("search_path", path)
	}
	shown.RawQuery = query.Encode()
	return Address{Dialect: DialectPostgres, dsn: v, display: shown.String()}, nil
}

func sqliteAddress(v string) (Address, error) {
	if strings.Contains(v, "?") {
		return Address{}, errors.New("give the path of the SQLite file without options after ?")
	}
	name, err := sqliteFilename(v)
	if err != nil {
		return Address{}, err
	}
	if name == "" {
		return Address{}, errors.New("give the path of a SQLite file. An in-memory database cannot be copied")
	}
	shown, err := filepath.Abs(name)
	if err != nil {
		return Address{}, err
	}
	return Address{Dialect: DialectSQLite, dsn: name, display: shown}, nil
}
