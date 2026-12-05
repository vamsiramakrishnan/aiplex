package fleet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Console shows the rollback notice before an admin confirms a rollback,
// when it has no server response yet, so it keeps its own copy. That copy
// must stay the server's exact text.
func TestConsoleRollbackNoticeMatchesServer(t *testing.T) {
	path := filepath.Join("..", "..", "console", "src", "api", "fleet.ts")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	want := "export const ROLLBACK_NOTICE = '" + RollbackNotice + "'"
	if !strings.Contains(string(src), want) {
		t.Fatalf("%s: ROLLBACK_NOTICE must be exactly fleet.RollbackNotice:\n%s", path, RollbackNotice)
	}
}
