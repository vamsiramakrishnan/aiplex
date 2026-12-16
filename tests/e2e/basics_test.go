//go:build e2e

package e2e

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
)

// 1. Health, readiness, doctor, whoami and CLI config/context commands.
func TestBasicsHealthDoctorWhoamiAndContexts(t *testing.T) {
	e := start(t)
	for _, path := range []string{"/healthz", "/readyz"} {
		if r := e.do("GET", path, ""); r.Status != 200 {
			t.Fatalf("%s: %d %s", path, r.Status, r.Body)
		}
	}

	t.Run("contexts", func(t *testing.T) {
		r := e.cliEnv(nil, "config", "set-context", "local", "--url", e.stack.APIURL)
		if r.Code != 0 {
			t.Fatal(r)
		}
		contains(t, r.Out, `Context "local" set and activated.`, "set-context")
		r = e.cliEnv(nil, "config", "current-context")
		contains(t, r.Out, "local", "current-context")
		r = e.cliEnv(nil, "config", "set-context", "other", "--url", "http://127.0.0.1:1")
		if r.Code != 0 {
			t.Fatal(r)
		}
		r = e.cliEnv(nil, "ctx", "local")
		if r.Code != 0 {
			t.Fatal(r)
		}
		r = e.cliEnv(nil, "config", "show")
		if r.Code != 0 {
			t.Fatal(r)
		}
		contains(t, r.Out, e.stack.APIURL, "config show")
		r = e.mustCLI("config", "check", "-o", "json")
		contains(t, r.Out, `"ok": true`, "config check")
		contains(t, r.Out, `"token_source": "AIPLEX_TOKEN"`, "config check source")
		notContains(t, r.Out+r.Err, e.stack.Token, "config check")
		r = e.cliEnv([]string{"AIPLEX_CONTEXT=missing"}, "config", "check", "-o", "json")
		if r.Code != 2 || !strings.Contains(r.Out, `"ok": false`) || !strings.Contains(r.Out, "unset AIPLEX_CONTEXT") {
			t.Fatalf("expected a stale context diagnostic with an actionable fix: %s", r)
		}
		r = e.cliEnv(nil, "config", "use-context", "missing")
		if r.Code == 0 {
			t.Fatalf("use-context of a missing context succeeded: %s", r)
		}
		contains(t, r.Err, `context "missing" not found`, "use-context missing")
		// Destructive commands need --yes when there is no terminal to ask on.
		r = e.cliEnv(nil, "config", "delete-context", "other")
		if r.Code != 2 || !strings.Contains(r.Err, "--yes") {
			t.Fatalf("delete-context without --yes and without a terminal: %s", r)
		}
		r = e.cliEnv(nil, "config", "delete-context", "other", "--yes")
		if r.Code != 0 {
			t.Fatal(r)
		}
	})

	t.Run("whoami", func(t *testing.T) {
		r := e.cliEnv(nil, "whoami")
		if r.Code != 0 {
			t.Fatal(r)
		}
		contains(t, r.Out, "Context:      local", "whoami")
		// The verified identity, through the server.
		r = e.cli("whoami", "--server", "-o", "json")
		if r.Code != 0 {
			t.Fatal(r)
		}
		contains(t, r.Out, `"admin"`, "whoami --server roles")
		contains(t, r.Out, "developer@localhost", "whoami --server email")
		// The tenant the request resolved to is part of the answer.
		contains(t, r.Out, `"tenant_id": "development"`, "whoami --server tenant")
		contains(t, r.Out, `"home_tenant": "development"`, "whoami --server home tenant")
	})

	t.Run("doctor", func(t *testing.T) {
		// A local context with a token: doctor must say the API is healthy and
		// authenticated, and must not fail the run on cloud tooling that a
		// local setup does not use.
		r := e.cli("doctor")
		if r.Code != 0 {
			t.Fatal(r)
		}
		contains(t, r.Out, "API healthy", "doctor")
		contains(t, r.Out, "Authenticated as developer@localhost", "doctor")
		notContains(t, r.Out, "[FAIL]", "doctor against a local API")
		r = e.mustCLI("doctor", "--client")
		contains(t, r.Out, "Authenticated as developer@localhost", "workstation identity")
		notContains(t, r.Out+r.Err, e.stack.Token, "workstation diagnostics")
	})

	t.Run("health", func(t *testing.T) {
		r := e.cli("health")
		if r.Code != 0 {
			t.Fatal(r)
		}
		contains(t, r.Out, "API Server", "health")
		// The signed-in probes carry the CLI's token: a local dev API must not FAIL them.
		contains(t, r.Out, "[pass] Catalog", "health with a token")
		notContains(t, r.Out, "[FAIL]", "health against a local API")
	})
}

// The development-mode loopback guard, against the real binary.
func TestDevelopmentModeRefusesNonLoopbackBind(t *testing.T) {
	for _, host := range []string{"0.0.0.0", "::", "192.0.2.1"} {
		cmd := exec.Command(apiBin, apiArgs...)
		cmd.Env = append(cleanEnv(), "AIPLEX_DEV_MODE=true", "HOST="+host, "PORT=0")
		done := make(chan struct{})
		var out []byte
		var err error
		go func() { out, err = cmd.CombinedOutput(); close(done) }()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatalf("HOST=%s: development API kept running on a non-loopback bind", host)
		}
		if err == nil {
			t.Fatalf("HOST=%s: development API exited cleanly instead of refusing", host)
		}
		contains(t, string(out), "AIPLEX_DEV_MODE requires a loopback HOST", "refusal for HOST="+host)
	}
	// With HOST unset, development mode binds loopback.
	port, err := devstack.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(apiBin, apiArgs...)
	cmd.Env = append(cleanEnvWithout("HOST", "PORT"), "AIPLEX_DEV_MODE=true", "PORT="+strconv.Itoa(port))
	stderr := &syncBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	defer func() { _ = cmd.Process.Kill(); <-exited }()
	wait.Until(t, 10*time.Second, "development API with HOST unset binds loopback", func() bool {
		select {
		case err := <-exited:
			exited <- err
			t.Fatalf("development API with HOST unset exited: %v\nstderr:\n%s", err, stderr.String())
		default:
		}
		out := stderr.String()
		return strings.Contains(out, "aiplex-api starting") && strings.Contains(out, "127.0.0.1")
	})
}

func cleanEnvWithout(names ...string) []string {
	var out []string
	for _, kv := range cleanEnv() {
		name, _, _ := strings.Cut(kv, "=")
		skip := false
		for _, n := range names {
			if n == name {
				skip = true
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	return out
}

var _ = os.Getenv
