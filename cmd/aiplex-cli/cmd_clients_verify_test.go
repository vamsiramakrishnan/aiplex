package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

type clientsVerifyStub struct {
	// Set before the command runs.
	registration  clientplex.Registration
	modelStatus   int
	redirectTo    string
	notFoundFirst int
	result        string

	mu             sync.Mutex
	url            string
	modelAuth      []string
	apiAuth        []string
	verifyRequests []map[string]any
}

func clientsVerifyServer(t *testing.T) *clientsVerifyStub {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLIENT_TOK", "client-secret")
	s := &clientsVerifyStub{
		registration: clientplex.Registration{ID: "dev", Mode: "gateway", Protocol: clientplex.Messages, DestinationRef: "models", ModelID: "mock-claude"},
		modelStatus:  http.StatusOK,
		result:       clientplex.VerificationVerified,
	}
	server := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	s.url = server.URL
	return s
}

func (s *clientsVerifyStub) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if strings.HasPrefix(r.URL.Path, "/api/v1/") {
		s.apiAuth = append(s.apiAuth, r.Header.Get("Authorization"))
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/modules":
		_, _ = io.WriteString(w, `[{"name":"clientplex","contract_version":"v1"}]`)
	case "GET /api/v1/clients/registrations/dev":
		spec, _ := json.Marshal(s.registration)
		_ = json.NewEncoder(w).Encode(resources.Record{ID: "dev", Revision: 7, Spec: spec})
	case "GET /api/v1/overview/access-points/models/connect":
		_ = json.NewEncoder(w).Encode(aiplex.AccessPointConnect{AccessPointID: "models", BaseURLs: map[string]string{"anthropic": s.url + "/ap/models"}})
	case "POST /ap/models/v1/messages":
		s.modelAuth = append(s.modelAuth, r.Header.Get("Authorization"))
		if s.redirectTo != "" {
			http.Redirect(w, r, s.redirectTo, http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("X-Aiplex-Request-Id", "req-1")
		w.WriteHeader(s.modelStatus)
		_, _ = io.WriteString(w, `{}`)
	case "POST /api/v1/clients/registrations/dev/verification":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.verifyRequests = append(s.verifyRequests, body)
		if len(s.verifyRequests) <= s.notFoundFirst {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"code":"VERIFICATION_REQUEST_NOT_FOUND","message":"not yet"}`)
			return
		}
		v := clientplex.Verification{Status: s.result, RequestID: "req-1", RegistrationRevision: 7}
		if s.result == clientplex.VerificationFailed {
			v.Reason = "request_not_successful"
		}
		_ = json.NewEncoder(w).Encode(v)
	default:
		http.NotFound(w, r)
	}
}

// clientsVerifyRun runs the command and fails if the client token is printed.
func clientsVerifyRun(t *testing.T, s *clientsVerifyStub, args ...string) (string, error) {
	t.Helper()
	stdout, stderr, err := runCLI(t, append([]string{"clients", "verify", "dev", "--url", s.url, "--token", "operator-tok"}, args...)...)
	if strings.Contains(stdout+stderr, "client-secret") {
		t.Errorf("output holds the client token:\n%s%s", stdout, stderr)
	}
	return stdout, err
}

func TestClientsVerifySendsOneRequestAndReportsVerified(t *testing.T) {
	s := clientsVerifyServer(t)
	s.notFoundFirst = 1
	stdout, err := clientsVerifyRun(t, s, "--credential-env", "CLIENT_TOK")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.modelAuth) != 1 || s.modelAuth[0] != "Bearer client-secret" {
		t.Fatalf("model requests = %d, want 1 with the client token", len(s.modelAuth))
	}
	for _, auth := range s.apiAuth {
		if auth != "Bearer operator-tok" {
			t.Fatal("an API call did not use the operator token")
		}
	}
	if len(s.verifyRequests) != 2 {
		t.Fatalf("verification calls = %d, want 2", len(s.verifyRequests))
	}
	for _, body := range s.verifyRequests {
		if body["request_id"] != "req-1" || body["registration_revision"] != float64(7) {
			t.Fatalf("verification body = %v", body)
		}
	}
	for _, want := range []string{"verified", "req-1", "Registration revision: 7", "Proves one request"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, stdout)
		}
	}
}

func TestClientsVerifyFailedExitsConflict(t *testing.T) {
	s := clientsVerifyServer(t)
	s.result = clientplex.VerificationFailed
	stdout, err := clientsVerifyRun(t, s, "--credential-env", "CLIENT_TOK", "-o", "json")
	if exitCodeOf(err) != exitConflict {
		t.Fatalf("err = %v, want exit %d", err, exitConflict)
	}
	var got clientplex.Verification
	if e := json.NewDecoder(strings.NewReader(stdout)).Decode(&got); e != nil || got.Status != clientplex.VerificationFailed {
		t.Fatalf("json output = %q: %v", stdout, e)
	}
}

func TestClientsVerifyRecordsFailureOnModelError(t *testing.T) {
	s := clientsVerifyServer(t)
	s.modelStatus = http.StatusForbidden
	s.result = clientplex.VerificationFailed
	_, err := clientsVerifyRun(t, s, "--credential-env", "CLIENT_TOK")
	if exitCodeOf(err) != exitConflict || len(s.modelAuth) != 1 || len(s.verifyRequests) != 1 {
		t.Fatalf("err = %v, model = %d, verifications = %d", err, len(s.modelAuth), len(s.verifyRequests))
	}
}

func TestClientsVerifyRefusesWithoutCredential(t *testing.T) {
	s := clientsVerifyServer(t)
	for _, args := range [][]string{nil, {"--credential-env", "CLIENT_TOK_UNSET"}} {
		if _, err := clientsVerifyRun(t, s, args...); exitCodeOf(err) != exitUsage {
			t.Fatalf("%v: err = %v, want a usage error", args, err)
		}
	}
	if len(s.modelAuth) != 0 || len(s.verifyRequests) != 0 {
		t.Fatal("a request was sent without a credential")
	}
}

func TestClientsVerifyNeverRunsTokenHelper(t *testing.T) {
	s := clientsVerifyServer(t)
	marker := filepath.Join(t.TempDir(), "ran")
	t.Setenv("OTHER_SECRET", "other-secret")
	s.registration.CredentialEnv = "OTHER_SECRET"
	s.registration.TokenHelper = &clientplex.TokenHelper{Command: "/usr/bin/touch", Args: []string{marker}}
	if _, err := clientsVerifyRun(t, s); err == nil {
		t.Fatal("verified without a named credential")
	}
	if len(s.modelAuth) != 0 {
		t.Fatal("a request was sent without a named credential")
	}
	if _, err := clientsVerifyRun(t, s, "--credential-env", "CLIENT_TOK"); err != nil {
		t.Fatal(err)
	}
	if len(s.modelAuth) != 1 || s.modelAuth[0] != "Bearer client-secret" {
		t.Fatal("the model request did not carry only the named credential")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("token helper ran: %v", err)
	}
}

func TestClientsVerifyRefusesRedirect(t *testing.T) {
	var hits atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer elsewhere.Close()
	s := clientsVerifyServer(t)
	s.redirectTo = elsewhere.URL + "/x"
	_, err := clientsVerifyRun(t, s, "--credential-env", "CLIENT_TOK")
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("err = %v, want a redirect refusal", err)
	}
	if hits.Load() != 0 || len(s.modelAuth) != 1 || len(s.verifyRequests) != 0 {
		t.Fatalf("location hits = %d, model = %d, verifications = %d", hits.Load(), len(s.modelAuth), len(s.verifyRequests))
	}
}
