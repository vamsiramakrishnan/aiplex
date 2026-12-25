package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// doctor's authenticated probe is whoami, which any signed-in identity may
// call. The admin-only dashboard must not decide whether the token works.
func TestDoctorUsesWhoamiAsAuthenticatedProbe(t *testing.T) {
	cases := []struct {
		name      string
		role      string
		status    int
		hangup    bool // the connection is dropped without an answer
		wantErr   bool // doctor exits non-zero
		wantLines []string
		forbid    []string
	}{
		{
			name:      "viewer identity is information, not a token problem",
			role:      "viewer",
			status:    200,
			wantLines: []string{"[pass] Authenticated as dev@localhost (roles: viewer)", "[INFO] Admin role not held"},
			forbid:    []string{"check your token", "Token rejected", "[FAIL]"},
		},
		{
			name:      "admin identity",
			role:      "admin",
			status:    200,
			wantLines: []string{"[pass] Authenticated as dev@localhost (roles: admin)"},
			forbid:    []string{"[INFO] Admin role not held", "check your token", "[FAIL]"},
		},
		{
			name:      "token rejected is a warning",
			role:      "viewer",
			status:    401,
			wantLines: []string{"Token rejected or not signed in"},
			forbid:    []string{"[FAIL]"},
		},
		{
			name:      "403 on whoami is information about roles",
			role:      "viewer",
			status:    403,
			wantLines: []string{"[INFO] Signed in, but this identity lacks the role"},
			forbid:    []string{"[FAIL]", "Token rejected"},
		},
		{
			name:      "500 on whoami is a failure",
			role:      "viewer",
			status:    500,
			wantErr:   true,
			wantLines: []string{"[FAIL] Identity check failed (aiplex: TEST (500)"},
		},
		{
			name:      "unreachable whoami is a failure",
			role:      "viewer",
			hangup:    true,
			wantErr:   true,
			wantLines: []string{"[FAIL] Identity check failed"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The handler runs on the server's goroutines; count with atomics.
			var dashboardHits, whoamiHits atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/healthz":
					w.WriteHeader(http.StatusOK)
				case "/api/v1/iam/whoami":
					whoamiHits.Add(1)
					if tc.hangup {
						hj, ok := w.(http.Hijacker)
						if !ok {
							t.Error("test server cannot hijack")
							return
						}
						conn, _, err := hj.Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						conn.Close()
						return
					}
					if tc.status != http.StatusOK {
						w.WriteHeader(tc.status)
						_, _ = w.Write([]byte(`{"code":"TEST","message":"no"}`))
						return
					}
					_, _ = w.Write([]byte(`{"identity":{"principal_id":"p","email":"dev@localhost","subject":"dev"},"roles":["` + tc.role + `"],"scopes":[],"group_scopes":[]}`))
				case "/api/v1/dashboard/stats":
					dashboardHits.Add(1)
					w.WriteHeader(http.StatusForbidden)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			healthEnv(t, server.URL, healthTestToken)

			cmd := doctorCmd()
			out, err := captureStdout(t, func() error { return cmd.RunE(cmd, nil) })
			if (err != nil) != tc.wantErr {
				t.Fatalf("exit error = %v, want failure %v\n%s", err, tc.wantErr, out)
			}
			if whoamiHits.Load() == 0 || dashboardHits.Load() != 0 {
				t.Fatalf("probe calls: whoami=%d dashboard=%d", whoamiHits.Load(), dashboardHits.Load())
			}
			for _, want := range tc.wantLines {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in:\n%s", want, out)
				}
			}
			for _, bad := range tc.forbid {
				if strings.Contains(out, bad) {
					t.Errorf("unexpected %q in:\n%s", bad, out)
				}
			}
			if strings.Contains(out, healthTestToken) {
				t.Errorf("the token was printed:\n%s", out)
			}
		})
	}
}

func TestDoctorSurfacesDelegatedActorAndH14Fields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.WriteHeader(http.StatusOK)
		case "/api/v1/iam/whoami":
			_, _ = w.Write([]byte(`{
				"identity": {
					"principal_id": "principal-user",
					"email": "alice@example.com",
					"subject": "alice",
					"actor_id": "principal-agent",
					"actor_subject": "agent-7",
					"authorized_party": "harness-cli",
					"groups": [],
					"groups_known": false
				},
				"roles": ["viewer"],
				"scopes": ["llm:model:mock-gpt"],
				"tenant_unresolved_reason": "ambiguous_grants",
				"token_expires_at": "2035-01-02T03:04:05Z"
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	healthEnv(t, server.URL, healthTestToken)

	cmd := doctorCmd()
	out, err := captureStdout(t, func() error { return cmd.RunE(cmd, nil) })
	if err != nil {
		t.Fatalf("doctor returned error: %v\n%s", err, out)
	}
	for _, want := range []string{
		"[pass] Authenticated as alice@example.com",
		"principal_id: principal-user",
		"actor_id: principal-agent [subject: agent-7]",
		"oauth_client_id: harness-cli",
		"[WARN] Tenant unresolved: ambiguous tenant grants: ambiguous_grants",
		"[WARN] Groups unknown: group membership was not verified for this token",
		"[pass] Verified token expiry: 2035-01-02T03:04:05Z",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestDoctorOperatorDiagnostics(t *testing.T) {
	cases := []struct {
		name           string
		roles          string
		diagStatus     int
		diagBody       string
		wantDiagHits   int64
		wantSubstrings []string
		forbidSubstr   []string
	}{
		{
			name:         "admin renders BAIC guardrail warnings",
			roles:        `["admin"]`,
			diagStatus:   http.StatusOK,
			diagBody:     `{"warnings":[{"code":"BAIC_SHARED_SA_WITH_PER_PRINCIPAL_BUDGET","severity":"warning","surface_id":"baic-1","identity_ref":"id-adc","budget_id":"seat-1","message":"shared sa cannot isolate quota","remediation":"use delegated-oauth"}]}`,
			wantDiagHits: 1,
			wantSubstrings: []string{
				"[WARN] BAIC_SHARED_SA_WITH_PER_PRINCIPAL_BUDGET: shared sa cannot isolate quota (use delegated-oauth)",
				"warning(s)",
			},
		},
		{
			name:         "deployer ignores 404 from older server silently",
			roles:        `["deployer"]`,
			diagStatus:   http.StatusNotFound,
			diagBody:     `{"code":"NOT_FOUND","message":"unknown route"}`,
			wantDiagHits: 1,
			forbidSubstr: []string{
				"Operator diagnostics unavailable",
				"BAIC_SHARED_SA_WITH_PER_PRINCIPAL_BUDGET",
			},
		},
		{
			name:         "deployer ignores 501 from older server silently",
			roles:        `["deployer"]`,
			diagStatus:   http.StatusNotImplemented,
			diagBody:     `{"code":"NOT_IMPLEMENTED","message":"not implemented"}`,
			wantDiagHits: 1,
			forbidSubstr: []string{
				"Operator diagnostics unavailable",
			},
		},
		{
			name:         "admin warns cleanly on 500 error",
			roles:        `["admin"]`,
			diagStatus:   http.StatusInternalServerError,
			diagBody:     `{"code":"INTERNAL","message":"boom"}`,
			wantDiagHits: 1,
			wantSubstrings: []string{
				"[WARN] Operator diagnostics unavailable",
			},
		},
		{
			name:         "viewer does not query diagnostics",
			roles:        `["viewer"]`,
			diagStatus:   http.StatusOK,
			diagBody:     `{"warnings":[]}`,
			wantDiagHits: 0,
			forbidSubstr: []string{
				"Operator diagnostics unavailable",
				"BAIC_SHARED_SA_WITH_PER_PRINCIPAL_BUDGET",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var diagHits atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/healthz":
					w.WriteHeader(http.StatusOK)
				case "/api/v1/iam/whoami":
					_, _ = w.Write([]byte(`{"identity":{"principal_id":"u1","email":"op@example.com","groups":[]},"roles":` + tc.roles + `,"scopes":[]}`))
				case "/api/v1/overview/diagnostics":
					diagHits.Add(1)
					w.WriteHeader(tc.diagStatus)
					_, _ = w.Write([]byte(tc.diagBody))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			healthEnv(t, server.URL, healthTestToken)

			cmd := doctorCmd()
			out, err := captureStdout(t, func() error { return cmd.RunE(cmd, nil) })
			if err != nil {
				t.Fatalf("doctor failed: %v\n%s", err, out)
			}
			if got := diagHits.Load(); got != tc.wantDiagHits {
				t.Fatalf("diagnostics hits = %d, want %d\n%s", got, tc.wantDiagHits, out)
			}
			for _, want := range tc.wantSubstrings {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in:\n%s", want, out)
				}
			}
			for _, forbid := range tc.forbidSubstr {
				if strings.Contains(out, forbid) {
					t.Errorf("unexpected %q in:\n%s", forbid, out)
				}
			}
		})
	}
}

func TestDoctorNativeVoiceOffline(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_CONTEXT", "not-yet-enrolled")
	t.Setenv("AIPLEX_URL", server.URL)
	t.Setenv("AGY_LLM_GATEWAY_URL", server.URL+"/private-url")
	t.Setenv("AGY_LLM_GATEWAY_API_KEY", "private-marker")
	defer func() { output = "table" }()
	root := newTestRootCmd(t)
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs([]string{"doctor", "--voice", "-o", "json"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Native string `json:"native_voice"`
		Source string `json:"source"`
		Mode   string `json:"mode"`
		Next   string `json:"next"`
	}
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 || strings.Contains(buf.String(), "private-") || strings.Contains(buf.String(), server.URL) {
		t.Fatal("offline voice inventory contacted a service or disclosed settings")
	}
	if report.Next == "" || (report.Native != "unknown" && report.Native != "unsupported") {
		t.Fatal("settings alone cannot verify native voice")
	}
	// An actual machine-wide policy takes precedence over the test shell.
	if report.Source != "admin" && (report.Source != "environment" || report.Mode != "gateway" || report.Native != "unsupported") {
		t.Fatal("missed the shell gateway")
	}
	if _, err := os.Stat(filepath.Join(home, ".aiplex")); !os.IsNotExist(err) {
		t.Fatal("voice inventory should not initialize a CLI home")
	}
}
