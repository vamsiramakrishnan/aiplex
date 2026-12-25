//go:build e2e

package e2e

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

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
