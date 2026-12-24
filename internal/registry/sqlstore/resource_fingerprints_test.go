package sqlstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func fingerprintStores(t *testing.T) map[string]func(t *testing.T) (a, b *Store) {
	open := func(dialect Dialect, dsn string) (a, b *Store) {
		for _, s := range []**Store{&a, &b} {
			v, err := Open(t.Context(), dialect, dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = v.Close() })
			*s = v
		}
		return a, b
	}
	return map[string]func(t *testing.T) (a, b *Store){
		"sqlite":   func(t *testing.T) (a, b *Store) { return open(DialectSQLite, filepath.Join(t.TempDir(), "f.db")) },
		"postgres": func(t *testing.T) (a, b *Store) { return open(DialectPostgres, postgresTestDSN(t)) },
	}
}

func TestResourceFingerprintChangesWithEveryCommittedWrite(t *testing.T) {
	for name, open := range fingerprintStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			writer, reader := open(t)
			w := writer.ModuleResources()
			read := func() string {
				t.Helper()
				fps, err := reader.ModuleResources().(resources.KindFingerprinter).KindFingerprints(ctx, "acme")
				if err != nil || len(fps) != len(fingerprintedKinds) {
					t.Fatal(fps, err)
				}
				return fps["access-point"]
			}
			seen := map[string]bool{read(): true}
			changed := func(step string, err error) {
				t.Helper()
				now := read()
				if err != nil || seen[now] {
					t.Fatalf("%s: err=%v repeated=%v", step, err, seen[now])
				}
				seen[now] = true
			}
			same := func(step string) {
				t.Helper()
				before := read()
				if !seen[before] {
					t.Fatalf("%s changed the fingerprint", step)
				}
			}
			rec := func(kind, id string) resources.Record {
				return resources.Record{TenantID: "acme", Kind: kind, ID: id, Spec: json.RawMessage(`{}`)}
			}
			saved, err := w.Put(ctx, rec("access-point", "one"), 0)
			changed("create", err)
			saved, err = w.Put(ctx, saved, saved.Revision)
			changed("update with equal content", err)
			if _, err = w.Put(ctx, saved, 99); !errors.Is(err, resources.ErrConflict) {
				t.Fatal(err)
			}
			same("conflict")
			_, err = w.(resources.BatchPutter).PutBatch(ctx, []resources.BatchPutItem{{Record: rec("access-point", "two")}})
			changed("batch put", err)
			_, err = w.(resources.BatchStore).ApplyBatch(ctx, "acme", "access-point", []resources.BatchOp{{Record: rec("access-point", "three")}})
			changed("batch apply", err)
			changed("delete", w.Delete(ctx, "acme", "access-point", "one", saved.Revision))
			if _, err = w.Put(ctx, rec("budget-adjustment", "x"), 0); err != nil {
				t.Fatal(err)
			}
			if _, err = w.Put(ctx, rec("hook-policy", "x"), 0); err != nil {
				t.Fatal(err)
			}
			other := rec("access-point", "x")
			other.TenantID = "globex"
			if _, err = w.Put(ctx, other, 0); err != nil {
				t.Fatal(err)
			}
			same("another kind or tenant")
			// The statements of release 2.2.0, of an import and of an operator.
			_, err = writer.db.Exec(`INSERT INTO module_resources (tenant_id, kind, id, revision, deleted, spec_json, updated_at_ns) VALUES ('acme', 'access-point', 'raw', 1, 0, '{}', 1)`)
			changed("plain insert", err)
			_, err = writer.db.Exec(`UPDATE module_resources SET revision = 2 WHERE id = 'raw'`)
			changed("plain update", err)
			_, err = writer.db.Exec(`DELETE FROM module_resources WHERE id = 'raw'`)
			changed("plain delete", err)
			tx, err := writer.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(`UPDATE module_resources SET revision = revision + 1 WHERE tenant_id = 'acme'`); err != nil {
				t.Fatal(err)
			}
			if err = tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			same("rollback")
		})
	}
}

func TestFingerprintedKindsMatchTheMigrations(t *testing.T) {
	list := regexp.MustCompile(`IN \(([^)]*)\)`)
	files, err := fs.Glob(migrationFiles, "migrations/*/00007_resource_fingerprints.sql")
	if err != nil || len(files) != 2 {
		t.Fatal(files, err)
	}
	for _, file := range files {
		raw, _ := migrationFiles.ReadFile(file)
		found := list.FindAllStringSubmatch(string(raw), -1)
		if len(found) < 3 {
			t.Fatal(file, len(found))
		}
		for _, m := range found {
			if got := strings.Split(strings.ReplaceAll(m[1], "'", ""), ","); !slices.Equal(got, fingerprintedKinds) {
				t.Errorf("%s: %v", file, got)
			}
		}
	}
}

func TestConcurrentResourceWritersAllSucceed(t *testing.T) {
	for name, open := range fingerprintStores(t) {
		t.Run(name, func(t *testing.T) {
			a, b := open(t)
			for _, kind := range []string{"access-point", "budget-adjustment", "model-resource-owner"} {
				var wg sync.WaitGroup
				for w := range 12 {
					wg.Go(func() {
						store := []*Store{a, b}[w%2].ModuleResources()
						for i := range 10 {
							if _, err := store.Put(t.Context(), resources.Record{TenantID: "acme", Kind: kind, ID: fmt.Sprintf("%d-%d", w, i), Spec: json.RawMessage(`{}`)}, 0); err != nil {
								t.Errorf("%s: %v", kind, err)
							}
						}
					})
				}
				wg.Wait()
			}
			// One identity, many creators: one wins, the others conflict.
			var wg sync.WaitGroup
			var mu sync.Mutex
			won := 0
			for w := range 12 {
				wg.Go(func() {
					_, err := []*Store{a, b}[w%2].ModuleResources().Put(t.Context(), resources.Record{TenantID: "acme", Kind: "access-point", ID: "same", Spec: json.RawMessage(`{}`)}, 0)
					mu.Lock()
					defer mu.Unlock()
					if err == nil {
						won++
					} else if !errors.Is(err, resources.ErrConflict) {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			if won != 1 {
				t.Errorf("%d creators of one identity succeeded", won)
			}
			// An unconditional batch has no revision to conflict with.
			for round := range 5 {
				ops := make([]resources.BatchOp, 20)
				for i := range ops {
					ops[i] = resources.BatchOp{Unconditional: true, Record: resources.Record{TenantID: "acme", Kind: "licensed-seat", ID: fmt.Sprintf("%d-%d", round, i), Spec: json.RawMessage(`{}`)}}
				}
				for w := range 4 {
					wg.Go(func() {
						if _, err := []*Store{a, b}[w%2].ModuleResources().(resources.BatchStore).ApplyBatch(t.Context(), "acme", "licensed-seat", ops); err != nil {
							t.Errorf("unconditional batch: %v", err)
						}
					})
				}
				wg.Wait()
			}
		})
	}
}

func TestPostgresResourceWriterThatDisappearsReleasesItsRows(t *testing.T) {
	a, b := fingerprintStores(t)["postgres"](t)
	hang, stuck := make(chan struct{}), make(chan error, 1)
	rec := resources.Record{TenantID: "acme", Kind: "access-point", ID: "one", Spec: json.RawMessage(`{}`)}
	lost := a.ModuleResources().(*resourceAdapter)
	locked := make(chan struct{})
	go func() {
		stuck <- lost.writeTx(t.Context(), func(tx *sql.Tx) error {
			_, err := lost.putResourceInTx(t.Context(), tx, rec, 0, false, 1)
			close(locked)
			<-hang // the replica is gone: nothing more is sent
			return err
		})
	}()
	<-locked
	if fps, err := b.ModuleResources().(resources.KindFingerprinter).KindFingerprints(t.Context(), "acme"); err != nil || fps["access-point"] != "none" {
		t.Fatal("readers wait for a writer", fps, err)
	}
	// The first try gives up after the lock timeout, before the lost writer's
	// idle timeout. The caller's next one gets through.
	other := rec
	other.ID = "two"
	var err error
	for tries := 1; tries <= 3; tries++ {
		if _, err = b.ModuleResources().Put(t.Context(), other, 0); err == nil {
			break
		}
		t.Logf("try %d: %v", tries, err)
	}
	if err != nil {
		t.Error(err)
	}
	close(hang)
	if err := <-stuck; err == nil {
		t.Error("the lost writer committed")
	}
}

// pg_restore --data-only runs the triggers with an empty search path.
func TestPostgresFingerprintFollowsADataOnlyRestore(t *testing.T) {
	store, _ := fingerprintStores(t)["postgres"](t)
	tx, err := store.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var table, fingerprints string
	if err = tx.QueryRow(`SELECT format('%I.module_resources', current_schema()), format('%I.module_resource_fingerprints', current_schema())`).Scan(&table, &fingerprints); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`SELECT set_config('search_path', '', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO ` + table + ` (tenant_id, kind, id, revision, deleted, spec_json, updated_at_ns) VALUES ('acme', 'access-point', 'restored', 1, 0, '{}', 1)`); err != nil {
		t.Fatal(err)
	}
	var changed int
	if err = tx.QueryRow(`SELECT count(*) FROM ` + fingerprints + ` WHERE tenant_id = 'acme' AND kind = 'access-point'`).Scan(&changed); err != nil || changed != 1 {
		t.Fatal(changed, err)
	}
}
