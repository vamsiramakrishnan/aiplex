package tenants_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

// Exercise independent adapter instances over the same durable database. The
// gate must observe the other instance's committed changes without invalidation
// messages, positive caches or process-local knowledge of a suspension.
func TestLifecycleSQLiteReplicasAndRestartKeepRevisionFence(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "tenant-directory.db")
	open := func() *sqlstore.Store {
		t.Helper()
		store, err := sqlstore.Open(ctx, sqlstore.DialectSQLite, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		return store
	}
	first, second := open(), open()
	firstResources, secondResources := first.ModuleResources(), second.ModuleResources()
	gateA := newTestGate(t, firstResources, tenants.Config{HomeTenantID: "home"})
	gateB := newTestGate(t, secondResources, tenants.Config{HomeTenantID: "home"})
	created := writeTenant(t, firstResources, "team", tenants.StatusActive, 0)
	proofA, err := gateA.Admit(ctx, "team")
	if err != nil {
		t.Fatal(err)
	}
	proofB, err := gateB.Admit(ctx, "team")
	if err != nil {
		t.Fatal(err)
	}
	suspended := writeTenant(t, secondResources, "team", tenants.StatusSuspended, created.Revision)
	expectTenantCode(t, gateA.Recheck(ctx, "team", proofA), tenants.CodeSuspended)
	_, err = gateA.Admit(ctx, "team")
	expectTenantCode(t, err, tenants.CodeSuspended)
	reactivated := writeTenant(t, secondResources, "team", tenants.StatusActive, suspended.Revision)
	expectTenantCode(t, gateA.Recheck(ctx, "team", proofA), tenants.CodeChanged)
	// This replica did not read the suspended state. The persisted revision,
	// rather than a local memory of observing suspension, invalidates its work.
	expectTenantCode(t, gateB.Recheck(ctx, "team", proofB), tenants.CodeChanged)
	fresh, err := gateA.Admit(ctx, "team")
	if err != nil || fresh.Revision() != reactivated.Revision {
		t.Fatalf("reactivated admission: revision=%d, err=%v", fresh.Revision(), err)
	}
	if err := gateA.Recheck(ctx, "team", fresh); err != nil {
		t.Fatal(err)
	}

	// Metadata edits are conservatively fenced too; suspension cannot be hidden
	// by a later active specification carrying otherwise identical fields.
	var metadata tenants.Spec
	if err := json.Unmarshal(reactivated.Spec, &metadata); err != nil {
		t.Fatal(err)
	}
	metadata.DisplayName = "Updated team name"
	updated := reactivated
	updated.Spec, err = json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	updated, err = secondResources.Put(ctx, updated, reactivated.Revision)
	if err != nil {
		t.Fatal(err)
	}
	expectTenantCode(t, gateA.Recheck(ctx, "team", fresh), tenants.CodeChanged)
	beforeDelete, err := gateA.Admit(ctx, "team")
	if err != nil {
		t.Fatal(err)
	}
	if err := secondResources.Delete(ctx, tenants.PlatformNamespace, tenants.Kind, "team", updated.Revision); err != nil {
		t.Fatal(err)
	}
	expectTenantCode(t, gateA.Recheck(ctx, "team", beforeDelete), tenants.CodeNotRegistered)
	_, err = gateA.Admit(ctx, "team")
	expectTenantCode(t, err, tenants.CodeNotRegistered)
	recreated := writeTenant(t, secondResources, "team", tenants.StatusActive, 0)
	if recreated.Revision <= updated.Revision {
		t.Fatalf("recreation reused an older revision: %d <= %d", recreated.Revision, updated.Revision)
	}
	expectTenantCode(t, gateA.Recheck(ctx, "team", beforeDelete), tenants.CodeChanged)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	// A closed or failed store cannot be treated as an absent legacy home.
	_, err = gateA.Admit(ctx, "home")
	expectTenantCode(t, err, tenants.CodeUnavailable)

	reopened := open()
	reopenedGate := newTestGate(t, reopened.ModuleResources(), tenants.Config{RequireRegistered: true})
	afterRestart, err := reopenedGate.Admit(ctx, "team")
	if err != nil || afterRestart.Revision() != recreated.Revision {
		t.Fatalf("restart lost the directory generation: %d, %v", afterRestart.Revision(), err)
	}
	if err := reopenedGate.Recheck(ctx, "team", afterRestart); err != nil {
		t.Fatal(err)
	}
	writeTenant(t, reopened.ModuleResources(), "team", tenants.StatusSuspended, recreated.Revision)
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	restartedSuspended := open()
	suspendedGate := newTestGate(t, restartedSuspended.ModuleResources(), tenants.Config{RequireRegistered: true})
	_, err = suspendedGate.Admit(ctx, "team")
	expectTenantCode(t, err, tenants.CodeSuspended)
}
