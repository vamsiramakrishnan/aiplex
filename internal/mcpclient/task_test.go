package mcpclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestTaskRefusalPreservesStatusAndRedactsProvider(t *testing.T) {
	for code, status := range map[string]int{
		"TASK_KEY_CONFLICT": 409, "TASK_CONTRACT_CHANGED": 409, "TASK_NOT_FOUND": 404,
		"INVALID_PARAMS": 400, "QUOTA_UNAVAILABLE": 503,
	} {
		t.Run(code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				errorcode.Refuse(w, status, code, "NEVER-ECHO")
			}))
			defer server.Close()
			_, err := Task(t.Context(), server.URL, "team", "private", mcpcode.TaskRequest{Key: "x"})
			var refusal *aiplex.Error
			if !errors.As(err, &refusal) || refusal.StatusCode != status || refusal.Code != code || strings.Contains(err.Error(), "NEVER-ECHO") {
				t.Fatalf("lost refusal code or exposed a response: %v", err)
			}
		})
	}
}
