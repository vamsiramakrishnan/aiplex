package apiserver

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/sandboxplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

const (
	sandboxPath    = "/api/v1/sandboxes/"
	sandboxPolicy  = `{"providers":["container"],"max_concurrent":1,"max_cpu_millis":2000,"max_memory_mib":1024,"max_lifetime_seconds":1800}`
	sandboxAttempt = `{"attempt_id":"attempt-1","provider":"container","image_digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","egress_digest":"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","cpu_millis":1000,"memory_mib":256,"lifetime_seconds":900}`
)

func (s *authzServer) sandboxCall(t *testing.T, method, path string, who authzCaller, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	rec := s.do(t, method, sandboxPath+path, string(who), body)
	if rec.Code != status {
		t.Fatalf("%s %s as %s: got %d %s, want %d", method, path, who, rec.Code, rec.Body, status)
	}
	return rec
}

func TestSandboxPolicyAndIsolation(t *testing.T) {
	s := newAuthzServer(t)
	s.put(t, tenants.PlatformNamespace, tenants.Kind, authzForeign, `{"id":"other-tenant","status":"active","isolation_tier":"shared"}`)
	s.sandboxCall(t, "POST", "reserve", callerDeployer, sandboxAttempt, 403)
	s.sandboxCall(t, "PUT", "policy", callerDeployer, sandboxPolicy, 403)
	created := s.sandboxCall(t, "PUT", "policy", callerAdmin, sandboxPolicy, 200)
	s.sandboxCall(t, "GET", "policy", callerForeign, "", 404)
	s.sandboxCall(t, "POST", "reserve", callerForeign, sandboxAttempt, 403)
	s.sandboxCall(t, "PUT", "policy", callerAdmin, sandboxPolicy, 409)
	revision := created.Header().Get("ETag")
	if revision != `"1"` || s.sandboxCall(t, "GET", "policy", callerDeployer, "", 200).Header().Get("ETag") != revision {
		t.Fatalf("expected quoted policy revision 1, got %q", revision)
	}
	for i, want := range []int{200, 409} {
		req := authzRequest("PUT", sandboxPath+"policy", "admin", sandboxPolicy)
		req.Header.Set("If-Match", revision)
		if rec := s.do2(req); rec.Code != want {
			t.Fatalf("edit %d got %d %s, want %d", i, rec.Code, rec.Body, want)
		}
	}
	s.sandboxCall(t, "POST", "admit", callerDeployer, sandboxAttempt, 200)
	var lease sandboxplex.Lease
	if err := json.Unmarshal(s.sandboxCall(t, "POST", "reserve", callerAdmin, sandboxAttempt, 200).Body.Bytes(), &lease); err != nil || lease.Actor != principalOf(callerAdmin) || lease.PolicyRevision != 2 {
		t.Fatalf("admin reservation: %+v, %v", lease, err)
	}
	s.sandboxCall(t, "GET", "leases/"+lease.ID, callerForeign, "", 404)
	s.sandboxCall(t, "GET", "leases/"+lease.ID, callerDeployer, "", 404)
	cmd := fmt.Sprintf(`{"id":%q,"generation":%d}`, lease.ID, lease.Generation)
	s.sandboxCall(t, "POST", "cancel", callerDeployer, cmd, 404)
	if got := s.sandboxCall(t, "GET", "leases", callerDeployer, "", 200); strings.TrimSpace(got.Body.String()) != `{"leases":[]}` {
		t.Fatalf("another actor's holds were exposed or empty list was omitted: %s", got.Body)
	}
	s.sandboxCall(t, "POST", "reserve", callerDeployer, sandboxAttempt, 429)
	s.sandboxCall(t, "PUT", "policy", callerForeign, sandboxPolicy, 200)
	s.sandboxCall(t, "POST", "reserve", callerForeign, sandboxAttempt, 200)
}

func TestSandboxRejectsAmbiguousRequests(t *testing.T) {
	s := newAuthzServer(t)
	s.sandboxCall(t, "PUT", "policy", callerAdmin, sandboxPolicy, 200)
	for _, body := range []string{
		strings.Replace(sandboxAttempt, `"provider"`, `"actor":"admin","provider"`, 1),
		strings.Replace(sandboxAttempt, `"provider"`, `"tenant":"other","provider"`, 1),
		strings.Replace(sandboxAttempt, `"provider"`, `"provider":"outside","provider"`, 1),
		strings.Replace(sandboxAttempt, "lifetime_seconds", "lifetime_ſeconds", 1),
		strings.Replace(sandboxAttempt, "memory_mib", "Memory_mib", 1),
		sandboxAttempt + `{}`, "null",
	} {
		s.sandboxCall(t, "POST", "reserve", callerDeployer, body, 400)
	}
	s.sandboxCall(t, "POST", "reserve", callerDeployer, sandboxAttempt+strings.Repeat(" ", 64<<10), 413)
	for _, receipt := range []string{`"outcome":"destroyed","outcome":"unknown"`, `"Outcome":"unknown"`} {
		body := fmt.Sprintf(`{"id":"sbx-%s","generation":1,"receipt":{"id":"a",%s}}`, strings.Repeat("0", 64), receipt)
		s.sandboxCall(t, "POST", "settle", callerDeployer, body, 400)
	}
}

func TestSandboxRestartAndReconciliation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sandbox.db")
	var db *sqlstore.Store
	var s *authzServer
	start := func() {
		t.Helper()
		if db != nil {
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		db, err = sqlstore.Open(t.Context(), sqlstore.DialectSQLite, path)
		if err != nil {
			t.Fatal(err)
		}
		s = newAuthzServerWithResources(t, db.ModuleResources())
	}
	start()
	t.Cleanup(func() { _ = db.Close() })
	s.sandboxCall(t, "PUT", "policy", callerAdmin, sandboxPolicy, 200)
	post := func(action string, who authzCaller, body, state string) sandboxplex.Lease {
		t.Helper()
		var lease sandboxplex.Lease
		rec := s.sandboxCall(t, "POST", action, who, body, 200)
		if err := json.Unmarshal(rec.Body.Bytes(), &lease); err != nil || lease.State != state || lease.Actor != principalOf(callerDeployer) {
			t.Fatalf("%s: unexpected lease %s, %v", action, rec.Body, err)
		}
		return lease
	}
	l := post("reserve", callerDeployer, sandboxAttempt, "reserved")
	if l.ID == "" || l.Generation == 0 {
		t.Fatal("missing lease identity")
	}
	start()
	if replay := post("reserve", callerDeployer, sandboxAttempt, "reserved"); replay.ID != l.ID || replay.Generation != l.Generation {
		t.Fatal("reserve changed on replay")
	}
	cmd := func(fields string) string {
		return fmt.Sprintf(`{"id":%q,"generation":%d,%s}`, l.ID, l.Generation, fields)
	}
	activate := cmd(`"runtime_id":"runner-1"`)
	s.sandboxCall(t, "POST", "activate", callerAdmin, activate, 404)
	post("activate", callerDeployer, activate, "active")
	l = post("renew", callerDeployer, cmd(`"lifetime_seconds":1200`), "active")
	s.sandboxCall(t, "POST", "activate", callerDeployer, activate, 409)
	post("settle", callerDeployer, cmd(`"receipt":{"id":"lost","runtime_id":"runner-1","outcome":"unknown"}`), "unknown")
	start()
	next := strings.Replace(sandboxAttempt, "attempt-1", "attempt-2", 1)
	s.sandboxCall(t, "POST", "reserve", callerDeployer, next, 429)
	if list := s.sandboxCall(t, "GET", "leases", callerAdmin, "", 200); !strings.Contains(list.Body.String(), l.ID) {
		t.Fatal("outstanding lease missing after restart")
	}
	evidence := cmd(`"receipt":{"id":"terminal","runtime_id":"runner-1","outcome":"destroyed"}`)
	s.sandboxCall(t, "POST", "reconcile", callerDeployer, evidence, 403)
	terminal := post("reconcile", callerAdmin, evidence, "settled")
	if terminal.UnknownReceipt == nil || terminal.UnknownReceipt.ID != "lost" || terminal.Receipt == nil || terminal.Receipt.ID != "terminal" || terminal.Receipt.CPUMillisSeconds != nil {
		t.Fatal("missing evidence or fabricated usage")
	}
	start()
	post("reconcile", callerAdmin, evidence, "settled")
	if rec := s.sandboxCall(t, "GET", "leases/"+l.ID, callerDeployer, "", 200); !strings.Contains(rec.Body.String(), `"terminal"`) {
		t.Fatal("missing terminal receipt after restart")
	}
	post("reserve", callerDeployer, next, "reserved")
}

func TestSandboxDevelopmentRequiresPolicy(t *testing.T) {
	s := newAuthzServer(t, func(c *config.Config) { c.DevelopmentMode = true })
	s.sandboxCall(t, "POST", "reserve", "", sandboxAttempt, 403)
	s.sandboxCall(t, "PUT", "policy", "", sandboxPolicy, 200)
	s.sandboxCall(t, "POST", "reserve", "", sandboxAttempt, 200)
}
