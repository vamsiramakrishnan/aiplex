package sqlstore

import (
	"database/sql"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

// Roles, grants and the generation that change together are read together: a
// caller must not keep an old grant next to a new role.
func TestIdentityAccessIsOneSnapshot(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, operator, replica *Store) {
		ctx := t.Context()
		scopes := []string{"llm:model:old", "llm:model:new"}
		if err := operator.PutRoleBinding(ctx, &models.RoleBinding{ID: "team", Group: "team", Role: models.RoleViewer, Scopes: scopes[:1]}); err != nil {
			t.Fatal(err)
		}
		if err := operator.SetUserScopes(ctx, "dev", scopes[:1]); err != nil {
			t.Fatal(err)
		}
		_, _, first, err := replica.ReadIdentityAccess(ctx, "dev")
		if err != nil {
			t.Fatal(err)
		}
		changed := make(chan error, 1)
		go func() {
			var err error
			for i := 0; i < 300 && err == nil; i++ {
				err = operator.withWriteTx(ctx, false, func(tx *sql.Tx) error {
					if _, err := tx.ExecContext(ctx, `UPDATE configuration_head SET generation = generation + 1`); err != nil {
						return err
					}
					_, err := tx.ExecContext(ctx, operator.rebind(`UPDATE legacy_entities SET payload_json = REPLACE(payload_json, ?, ?)`), scopes[i%2], scopes[(i+1)%2])
					return err
				})
			}
			changed <- err
		}()
		for {
			select {
			case err := <-changed:
				if err != nil {
					t.Fatal(err)
				}
				return
			default:
			}
			bindings, grants, generation, err := replica.ReadIdentityAccess(ctx, "dev")
			if err != nil || len(bindings) != 1 || len(grants) != 1 {
				t.Fatal(bindings, grants, err)
			}
			if want := scopes[(generation-first)%2]; bindings[0].Scopes[0] != want || grants[0] != want {
				t.Fatalf("change %d: the role allows %s and the grant %s", generation-first, bindings[0].Scopes[0], grants[0])
			}
		}
	})
}
