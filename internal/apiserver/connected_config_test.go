package apiserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func connectionsFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "connections.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A bad file stops the start. The message has to be enough to correct it.
func TestLoadConnectedConfigNamesFileAndKey(t *testing.T) {
	for file, want := range map[string]string{
		`{"network": {"timeout": 300}}`:                           `network.timeout is 300ns; it must be between 100ms and 24h (a bare number is nanoseconds; write "300s" for 300 seconds)`,
		`{"network": {"response_header_timeout": "300"}}`:         `network.response_header_timeout is not a duration; write "300s" for 300 seconds, or a whole number of nanoseconds`,
		`{"network": {"response_header_timeuot": "300s"}}`:        `unknown field "response_header_timeuot"`,
		`{"token_cache": {"refresh_lead": true}}`:                 `token_cache.refresh_lead is not a duration; write "300s" for 300 seconds, or a whole number of nanoseconds`,
		`{"network": {"allow_loopback": true}, "identities": []}`: `loopback upstreams require development mode`,
	} {
		path := connectionsFile(t, file)
		_, err := loadConnectedConfig(path, false)
		if err == nil || !strings.HasPrefix(err.Error(), "connections file "+path+": ") || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%s\n got %v\nwant %s", file, err, want)
		}
	}
	missing := filepath.Join(t.TempDir(), "absent.json")
	if _, err := loadConnectedConfig(missing, false); err == nil || !strings.HasPrefix(err.Error(), "connections file "+missing+": ") {
		t.Errorf("missing file: %v", err)
	}
}

func TestStartLogsUpstreamLimits(t *testing.T) {
	logs := captureLog(t)
	start := func(file string) string {
		logs.Reset()
		deps := connectedDeps{Store: resources.NewMemoryStore(), Config: &config.Config{DevelopmentMode: true, ConnectionsFile: connectionsFile(t, file)}}
		if _, _, err := connectedHandlers(deps); err != nil {
			t.Fatal(err)
		}
		return logs.String()
	}
	got := start(`{"network": {"allowed_origins": ["https://example.com"], "response_header_timeout": "10m"}, "identities": []}`)
	if want := `{"level":"info","connect_timeout_ms":10000,"response_header_timeout_ms":600000,"request_timeout_ms":15000,"message":"upstream limits"}`; !strings.Contains(got, want) {
		t.Errorf("got %s\nwant %s", got, want)
	}
	// Without an approved origin there are no upstream calls to limit.
	if got := start(`{"network": {"allowed_origins": []}, "identities": []}`); strings.Contains(got, "upstream limits") {
		t.Errorf("limits logged without an endpoint policy: %s", got)
	}
}
