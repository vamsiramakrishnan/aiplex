//go:build e2e

package e2e

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

// useReplicas lets every stack of this run have E2E_REPLICAS API processes on
// one PostgreSQL database (see replicas/main.go). cleanup removes their data.
func useReplicas() (cleanup func() error, err error) {
	database := os.Getenv("AIPLEX_TEST_POSTGRES_DSN")
	if database == "" {
		return nil, errors.New("E2E_REPLICAS needs AIPLEX_TEST_POSTGRES_DSN, the URL of a disposable PostgreSQL database")
	}
	front := filepath.Join(binDir, "replicas")
	cmd := exec.Command("go", "build", "-tags", "e2e", "-o", front, "./tests/e2e/replicas")
	cmd.Dir, cmd.Stdout, cmd.Stderr = repoDir, os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("build the replicas: %w", err)
	}
	schema := fmt.Sprintf("e2e_%d", os.Getpid())
	// The CLI passes these on to the API that `aiplex dev` starts.
	for name, value := range map[string]string{"E2E_REPLICA_BINARY": apiBin, "E2E_DATABASE_URL": database, "E2E_SCHEMA": schema} {
		if err := os.Setenv(name, value); err != nil {
			return nil, err
		}
	}
	apiBin = front
	return func() error { return dropSchemas(database, schema) }, nil
}

func dropSchemas(database, prefix string) error {
	db, err := sql.Open("pgx", database)
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.Query("SELECT nspname FROM pg_namespace WHERE starts_with(nspname, $1)", prefix+"_")
	if err != nil {
		return err
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, name := range names {
		if _, err := db.Exec("DROP SCHEMA " + name + " CASCADE"); err != nil {
			return err
		}
	}
	return nil
}

// oneProcess is for a test of what one API process keeps for itself, such as
// circuit breakers, cached answers and everything in the memory store.
func oneProcess(o *devstack.Options) {
	o.Env = append(o.Env, "AIPLEX_STORAGE_BACKEND=memory")
}

// emptySchema returns the address of an empty schema in the PostgreSQL test database.
func emptySchema(t *testing.T) string {
	t.Helper()
	address, err := url.Parse(os.Getenv("AIPLEX_TEST_POSTGRES_DSN"))
	if err != nil || address.Host == "" {
		t.Fatal("set AIPLEX_TEST_POSTGRES_DSN to the URL of a disposable PostgreSQL database")
	}
	db, err := sql.Open("pgx", address.String())
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("e2e_%d_%s", os.Getpid(), strings.ToLower(t.Name()))
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
		_ = db.Close()
	})
	query := address.Query()
	query.Set("search_path", schema)
	query.Set("application_name", schema)
	address.RawQuery = query.Encode()
	return address.String()
}

// startReplica starts another API process of the same installation. stop sends it a
// signal and waits until it has ended: SIGTERM ends it the way a cluster does.
func startReplica(e *env, binary string, args ...string) (address string, stop func(os.Signal)) {
	e.t.Helper()
	port, err := devstack.FreePort()
	if err != nil {
		e.t.Fatal(err)
	}
	cmd := exec.Command(binary, args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = e.stack.Dir, e.log, e.log
	cmd.Env = append(e.stack.Environment(), "PORT="+strconv.Itoa(port))
	if err := cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	var once sync.Once
	stop = func(how os.Signal) {
		once.Do(func() {
			_ = cmd.Process.Signal(how)
			_ = cmd.Wait()
		})
	}
	e.t.Cleanup(func() { stop(syscall.SIGTERM) })
	return "http://127.0.0.1:" + strconv.Itoa(port), stop
}
