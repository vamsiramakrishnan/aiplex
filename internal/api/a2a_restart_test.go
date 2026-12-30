package api

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
)

// A task keeps its owner across a restart of the SQLite store. AIPlex stores only who owns
// the task at an agent; the task state and result belong to the agent.
func TestA2ATaskOwnerSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a2a.db")
	alice := a2aprotocol.TaskOwner{
		TaskID:       "task-1",
		TenantID:     "tenant-a",
		PrincipalID:  "alice",
		ConnectionID: "conn",
		Endpoint:     "https://a.example",
	}
	bob := alice
	bob.PrincipalID = "bob"

	st, err := sqlstore.Open(t.Context(), sqlstore.DialectSQLite, path)
	if err != nil {
		t.Fatalf("open sqlstore: %v", err)
	}
	if err := a2aprotocol.NewResourceTaskStore(st.ModuleResources()).Bind(t.Context(), alice); err != nil {
		_ = st.Close()
		t.Fatalf("bind task: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close sqlstore: %v", err)
	}

	reopened, err := sqlstore.Open(t.Context(), sqlstore.DialectSQLite, path)
	if err != nil {
		t.Fatalf("reopen sqlstore: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	tasks := a2aprotocol.NewResourceTaskStore(reopened.ModuleResources())

	if err := tasks.VerifyOwner(t.Context(), alice); err != nil {
		t.Fatalf("owner after restart: got %v, want nil", err)
	}
	if err := tasks.VerifyOwner(t.Context(), bob); !errors.Is(err, a2aprotocol.ErrTaskForbidden) {
		t.Fatalf("other principal after restart: got %v, want ErrTaskForbidden", err)
	}
	if err := tasks.Bind(t.Context(), bob); !errors.Is(err, a2aprotocol.ErrTaskForbidden) {
		t.Fatalf("bind by other principal after restart: got %v, want ErrTaskForbidden", err)
	}

	otherTask := alice
	otherTask.TaskID = "task-2"
	if err := tasks.VerifyOwner(t.Context(), otherTask); !errors.Is(err, a2aprotocol.ErrTaskNotFound) {
		t.Fatalf("unknown task after restart: got %v, want ErrTaskNotFound", err)
	}

	otherTenant := alice
	otherTenant.TenantID = "tenant-b"
	if err := tasks.VerifyOwner(t.Context(), otherTenant); !errors.Is(err, a2aprotocol.ErrTaskNotFound) {
		t.Fatalf("task in another tenant after restart: got %v, want ErrTaskNotFound", err)
	}
}
